package node

import (
	"encoding/json"
	"fmt"
	"log"
	"net"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// WHAT A NODE REMEMBERS OF THE ADDRESSES IT DEALS WITH
//
// Everything here is kept by the name the limits on an address go by (see
// limitKey). None of it is a rule of the chain: it decides whom a node
// listens to, never which block is valid.
//
// FAULTS. An address is given points for sending what no honest node sends:
// one for a malformed message, two for a transfer that fails the checks
// every node makes before it passes a transfer on (its shape, its
// identifier, its signature). At ten points nothing is taken from it for
// five minutes. The points are forgotten every ten minutes (see
// pruneNetworkTables), so an accident of the network never adds up.
//
// A block is another matter, because checking one costs real time. An
// address that sends a block with false proof of work is refused for ten
// minutes at once (see blockCarriesBadWork). So, now, is one that sends a
// block which stands on this node's newest block and breaks any other rule
// (see holdSenderToBlock). Before, such a block was refused and its sender
// could send it again, and again, each time a full check.
//
// A seed, and a node this node's owner named, are not shut out for points
// or for such a block (see isNeverRefused). They pass on only what they have
// checked, so the likelier reason is that this node and they read the rules
// differently, and a miner that shut its seeds out would be left with nobody
// to talk to. Its owner is told.
//
// Only what is certain counts. A block from another branch, a block dated
// ahead of this node's clock, a block this node could not check because its
// own file is damaged, a transfer that spends a coin this node does not
// know: none of these is held against anyone. An honest node can send every
// one of them.
//
// REFUSALS are written to a file beside the list of known nodes, so that
// stopping and starting a node does not let back in at once whoever it had
// just shut out. They are never longer than ten minutes, read from the file
// or not.
//
// A GOOD RECORD. An address that delivered a block this node placed on its
// chain has a good record for a day. Two things turn on it, both for the
// case where there is not room for everyone:
//
//   - When every place for a node that connects is taken, an address with a
//     good record is given the place of one without (see takePooledPlace).
//     Whoever came first used to keep a place for as long as it kept
//     talking, so that six hundred idle connections shut out every miner.
//   - Half the room for large messages from strangers is kept for addresses
//     with a good record (see roomShare in gossip_mesh.go).
//
// A good record costs a real block, delivered before anyone else delivered
// it. It can be earned by passing blocks on quickly, which is itself the
// work a node is there to do.

const (
	// The points a fault costs, and how many it takes.
	faultMalformedMessage = 1
	faultBadTransfer      = 2
	faultsBeforeRefusal   = 10
	// faultRefusalLasts is how long an address that reached that many is
	// refused.
	faultRefusalLasts = 5 * time.Minute
	// goodRecordLasts is how long delivering a block counts for an address.
	goodRecordLasts = 24 * time.Hour
	// goodRecordsKept and refusalsKept are how many addresses are
	// remembered either way.
	goodRecordsKept = 4096
	refusalsKept    = 4096
	// refusedPeersFileLimit is the most read of the file of refusals.
	refusedPeersFileLimit = 1 << 20
	// refusedPeersSaveEvery is how often the file is written, if anything
	// has changed.
	refusedPeersSaveEvery = 5 * time.Second
	// placeTakingEvery is how often one address may be given another's
	// place (see takePooledPlace).
	placeTakingEvery = 2 * time.Minute
)

// notePeerFault gives an address points for something no honest node sends,
// and refuses it for a while when it has too many.
func notePeerFault(ip string, points int, what string) {
	key := limitKey(ip)
	if key == "" || points <= 0 {
		return
	}
	IPRegistryMutex.Lock()
	IPMalformedTrack[key] += points
	tooMany := IPMalformedTrack[key] >= faultsBeforeRefusal
	if tooMany {
		// It starts from nothing again when it is let back in.
		delete(IPMalformedTrack, key)
	}
	IPRegistryMutex.Unlock()
	if tooMany {
		if isNeverRefused(key) {
			log.Printf("⚠️ [NETWORK] %s, a seed or a node this node's owner named, has sent too much that no honest node sends (the last: %s). Such a node is not shut out.\n", key, what)
			return
		}
		refusePeer(key, faultRefusalLasts)
		log.Printf("🚫 [NETWORK] %s has sent too much that no honest node sends (the last: %s). Nothing is taken from it for %d minutes.\n", key, what, int(faultRefusalLasts/time.Minute))
	}
}

// isNeverRefused reports whether an address, by the name its limits are
// kept under, is a seed's or that of a node this node's owner named. Such a
// node is not shut out by notePeerFault or holdSenderToBlock.
func isNeverRefused(key string) bool {
	for _, seed := range Params.SeedHosts {
		if limitKey(seed) == key {
			return true
		}
	}
	for _, named := range ownerNamedNodes() {
		if host := hostOfAddress(named); host != "" && limitKey(host) == key {
			return true
		}
	}
	return false
}

// saidTrustedNodeDisagrees is when the owner was last told that a seed sent
// a block this node reads as breaking a rule (seconds since 1970).
var saidTrustedNodeDisagrees int64

// sayTrustedNodeDisagrees tells the owner, at most once in ten minutes, that
// a seed or a node they named sent a block this node reads as breaking a
// rule. The usual reason is not a bad seed. It is that this node runs a
// release that reads the rules differently from the network.
func sayTrustedNodeDisagrees(key string, block Block) {
	now := time.Now().Unix()
	last := atomic.LoadInt64(&saidTrustedNodeDisagrees)
	if now-last < int64(peerBanDuration/time.Second) || !atomic.CompareAndSwapInt64(&saidTrustedNodeDisagrees, last, now) {
		return
	}
	announceNetworkStatus(fmt.Sprintf("⚠️ [PEERS] %s, a seed or a node this node's owner named, sent block #%d, and this node reads it as breaking a rule of the chain. Such a node is not shut out. If this goes on, this node and the network read the rules differently: check that it runs the release the network runs.", key, block.Index))
}

// refusePeer shuts an address out until `lasts` from now, unless it is
// already shut out for longer.
func refusePeer(key string, lasts time.Duration) {
	until := time.Now().Add(lasts)
	BlacklistMutex.Lock()
	if _, known := MaliciousIPBlacklist[key]; !known && len(MaliciousIPBlacklist) >= refusalsKept {
		// The table is full: the refusal that ends soonest gives way.
		soonest := ""
		for other, ends := range MaliciousIPBlacklist {
			if soonest == "" || ends.Before(MaliciousIPBlacklist[soonest]) {
				soonest = other
			}
		}
		delete(MaliciousIPBlacklist, soonest)
	}
	if until.After(MaliciousIPBlacklist[key]) {
		MaliciousIPBlacklist[key] = until
	}
	BlacklistMutex.Unlock()
	atomic.StoreInt32(&refusedPeersChanged, 1)
}

// holdSenderToBlock is called with what came of a block that `from` sent.
// A block that was placed on the chain gives its sender a good record. A
// block that stands on this node's newest block and breaks a rule gets its
// sender refused: no honest node passes such a block on, since every node
// checks a block before it does. Any other outcome says nothing of the
// sender.
//
// (Some rules are checked before the proof of work, so a block refused here
// need not carry its work. It is refused all the same: checking it was
// cheap, so was making it, and nobody honest sent it.)
func holdSenderToBlock(from string, block Block, placed bool, verdict blockVerdict) {
	if from == "" {
		return
	}
	switch {
	case placed:
		noteGoodBlockFrom(from)
	case verdict == blockBreaksARule:
		if isNeverRefused(limitKey(from)) {
			sayTrustedNodeDisagrees(limitKey(from), block)
			return
		}
		banPeer(from, fmt.Sprintf("sent block #%d, which stands on this node's newest block and breaks a rule of the chain", block.Index))
	}
}

// holdSenderToTransfer is called for a transfer from `from` that was not
// taken. Most of those are nobody's fault: the transfer is already held, or
// spends a coin this node does not have yet, or has already seen spent. It
// is held against the sender only if it fails the checks that need nothing
// but the transfer itself, which every node makes before it passes one on.
func holdSenderToTransfer(from string, tx Transaction, refusal error) {
	if from == "" || refusal == nil || refusal.Error() == "already known" {
		return
	}
	if _, err := CheckTransferStandalone(tx); err != nil {
		notePeerFault(from, faultBadTransfer, "a transfer that is not sound in itself")
	}
}

var peerGood = struct {
	sync.Mutex
	at map[string]time.Time // address -> when it last delivered a block that was placed
}{at: make(map[string]time.Time)}

// noteGoodBlockFrom records that an address delivered a block this node
// placed on its chain.
func noteGoodBlockFrom(ip string) {
	key := limitKey(ip)
	if key == "" {
		return
	}
	peerGood.Lock()
	defer peerGood.Unlock()
	if _, known := peerGood.at[key]; !known && len(peerGood.at) >= goodRecordsKept {
		oldest := ""
		for other, at := range peerGood.at {
			if oldest == "" || at.Before(peerGood.at[oldest]) {
				oldest = other
			}
		}
		delete(peerGood.at, oldest)
	}
	peerGood.at[key] = time.Now()
}

// peerHasGoodRecord reports whether an address delivered a block this node
// placed within goodRecordLasts.
func peerHasGoodRecord(ip string) bool {
	key := limitKey(ip)
	peerGood.Lock()
	defer peerGood.Unlock()
	at, known := peerGood.at[key]
	return known && time.Since(at) < goodRecordLasts
}

// forgetGoodRecord takes an address's good record away. An address that is
// refused for a block that breaks a rule has none.
func forgetGoodRecord(ip string) {
	key := limitKey(ip)
	peerGood.Lock()
	delete(peerGood.at, key)
	peerGood.Unlock()
}

// pruneGoodRecords forgets the records that have run out.
func pruneGoodRecords(now time.Time) {
	peerGood.Lock()
	for key, at := range peerGood.at {
		if now.Sub(at) >= goodRecordLasts {
			delete(peerGood.at, key)
		}
	}
	peerGood.Unlock()
}

// ---------------------------------------------------------------------------
// Refusals kept over a restart
// ---------------------------------------------------------------------------

// savedRefusal is one line of the file of refusals.
type savedRefusal struct {
	Address string `json:"address"`
	Until   int64  `json:"until"` // seconds since 1970
}

var (
	refusedPeersChanged int32 // 1 when the file no longer says what the table holds
	refusedPeersOnce    sync.Once
)

// refusedPeersFile is where refusals are kept: beside the list of known
// nodes, and named after it.
func refusedPeersFile() string {
	if Params.PeerCacheFile == "" {
		return ""
	}
	return strings.TrimSuffix(Params.PeerCacheFile, ".json") + "_refused.json"
}

// looksLikeLimitKey reports whether a name is one limitKey gives: an IPv4
// address, or the first 64 bits of an IPv6 address.
func looksLikeLimitKey(key string) bool {
	if key == "" || limitKey(key) != key {
		return false
	}
	if ip := net.ParseIP(key); ip != nil {
		return ip.To4() != nil
	}
	_, network, err := net.ParseCIDR(key)
	if err != nil {
		return false
	}
	ones, bits := network.Mask.Size()
	return ones == 64 && bits == 128 && network.String() == key
}

// loadRefusedPeers reads the file of refusals into the table and reports
// how many it took. The file is this node's own, but it is read as
// carefully as anything else: only so much of it, only names that are
// addresses, and no refusal longer than the longest this program gives. A
// clock that was wrong when the file was written, or a file somebody
// altered, cannot shut an address out for good.
func loadRefusedPeers() int {
	path := refusedPeersFile()
	if path == "" {
		return 0
	}
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	if info.Size() > refusedPeersFileLimit {
		log.Printf("⚠️ [PEERS] %s is larger than this program ever writes it; starting with nobody refused.\n", path)
		return 0
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	var stored []savedRefusal
	if json.Unmarshal(raw, &stored) != nil {
		log.Printf("⚠️ [PEERS] %s is unreadable; starting with nobody refused.\n", path)
		return 0
	}
	now := time.Now()
	longest := now.Add(peerBanDuration)
	taken := 0
	BlacklistMutex.Lock()
	for _, entry := range stored {
		if taken >= refusalsKept {
			break
		}
		if !looksLikeLimitKey(entry.Address) {
			continue
		}
		until := time.Unix(entry.Until, 0)
		if !until.After(now) {
			continue
		}
		if until.After(longest) {
			until = longest
		}
		if until.After(MaliciousIPBlacklist[entry.Address]) {
			MaliciousIPBlacklist[entry.Address] = until
		}
		taken++
	}
	BlacklistMutex.Unlock()
	return taken
}

// saveRefusedPeers writes the refusals still running to the file, and
// reports whether it could.
func saveRefusedPeers() bool {
	path := refusedPeersFile()
	if path == "" {
		return true
	}
	now := time.Now()
	BlacklistMutex.Lock()
	stored := make([]savedRefusal, 0, len(MaliciousIPBlacklist))
	for key, until := range MaliciousIPBlacklist {
		if until.After(now) {
			stored = append(stored, savedRefusal{Address: key, Until: until.Unix()})
		}
	}
	BlacklistMutex.Unlock()
	sort.Slice(stored, func(i, j int) bool { return stored[i].Address < stored[j].Address })
	data, err := json.MarshalIndent(stored, "", "  ")
	if err != nil {
		return false
	}
	// Written beside the file first, so that a crash never leaves half a file.
	temporary := path + ".tmp"
	if err := os.WriteFile(temporary, data, 0644); err != nil {
		return false
	}
	if err := os.Rename(temporary, path); err != nil {
		_ = os.Remove(temporary)
		return false
	}
	return true
}

// startRefusedPeers reads the file of refusals and keeps it up to date. It
// is started with the network and by nothing else, so that a test which
// refuses an address writes no file.
func startRefusedPeers() {
	refusedPeersOnce.Do(func() {
		if taken := loadRefusedPeers(); taken > 0 {
			announceNetworkStatus(fmt.Sprintf("🚫 [PEERS] %d address(es) this node had shut out when it was stopped are still shut out, for ten minutes at most.", taken))
		}
		go func() {
			failing := false
			for {
				time.Sleep(refusedPeersSaveEvery)
				if !atomic.CompareAndSwapInt32(&refusedPeersChanged, 1, 0) {
					continue
				}
				if saveRefusedPeers() {
					failing = false
					continue
				}
				// It is tried again at the next round, and said once: a
				// refusal that is not written is forgotten at a restart.
				atomic.StoreInt32(&refusedPeersChanged, 1)
				if !failing {
					failing = true
					log.Printf("⚠️ [PEERS] %s could not be written. The addresses this node has shut out are let back in if it is restarted. Trying again.\n", refusedPeersFile())
				}
			}
		}()
	})
}

// ---------------------------------------------------------------------------
// Places for nodes that connect
// ---------------------------------------------------------------------------

// pooledPlace is one of the shared places for nodes that connect (see
// MaxMeshConnectionPool), and who holds it.
type pooledPlace struct {
	who   string
	since time.Time
}

var pooledPlaces = struct {
	sync.Mutex
	held map[net.Conn]*pooledPlace
	// When each address was last given another's place.
	tookAt map[string]time.Time
}{held: make(map[net.Conn]*pooledPlace), tookAt: make(map[string]time.Time)}

// takePooledPlace gives a connection one of the shared places, and reports
// whether it did.
//
// While there are places free, whoever comes gets one. When all are taken,
// an address with a good record is given the place of one without: the
// connection opened last among those, on the reckoning that whoever fills
// the places to shut others out arrives after the nodes that were already
// there. That connection is closed. An address without a good record is
// turned away, as it always was, and so cannot push anybody out.
//
// One address is given another's place at most once in placeTakingEvery.
// Without that, an address with a good record could come and go and push
// out whoever connected last each time it came back.
func takePooledPlace(conn net.Conn, who string) bool {
	select {
	case MaxMeshConnectionPool <- struct{}{}:
		pooledPlaces.Lock()
		pooledPlaces.held[conn] = &pooledPlace{who: who, since: time.Now()}
		pooledPlaces.Unlock()
		return true
	default:
	}
	if !peerHasGoodRecord(who) {
		return false
	}
	pooledPlaces.Lock()
	if time.Since(pooledPlaces.tookAt[who]) < placeTakingEvery {
		pooledPlaces.Unlock()
		return false
	}
	var makesWay net.Conn
	var makesWayPlace *pooledPlace
	for other, place := range pooledPlaces.held {
		if peerHasGoodRecord(place.who) {
			continue
		}
		if makesWay == nil || place.since.After(makesWayPlace.since) {
			makesWay, makesWayPlace = other, place
		}
	}
	if makesWay == nil {
		pooledPlaces.Unlock()
		return false
	}
	// The place passes straight to the newcomer: the connection that made
	// way no longer holds one, and gives none back when it ends.
	delete(pooledPlaces.held, makesWay)
	pooledPlaces.held[conn] = &pooledPlace{who: who, since: time.Now()}
	for other, at := range pooledPlaces.tookAt {
		if time.Since(at) >= placeTakingEvery {
			delete(pooledPlaces.tookAt, other)
		}
	}
	pooledPlaces.tookAt[who] = time.Now()
	pooledPlaces.Unlock()
	noteNetworkEvent(fmt.Sprintf("🔁 [PEERS] Every place for a node that connects was taken. %s has delivered a block in the last day and is given the place of %s, which has not.", who, makesWayPlace.who))
	makesWay.Close()
	return true
}

// givePooledPlaceBack is called when a connection that was given a place
// ends. If its place was passed to another meanwhile, there is nothing to
// give back.
func givePooledPlaceBack(conn net.Conn) {
	pooledPlaces.Lock()
	_, holds := pooledPlaces.held[conn]
	delete(pooledPlaces.held, conn)
	pooledPlaces.Unlock()
	if holds {
		<-MaxMeshConnectionPool
	}
}
