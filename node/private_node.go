package node

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// PRIVATE AND PUBLIC NODES
//
// A node that others can connect to has an address that others must know.
// That is the price of keeping a network together without its seeds, and
// somebody has to pay it. It need not be everybody. A miner at home receives
// blocks down a connection it opens itself (relay_uplink.go) and sends its
// own blocks up the same connection, so nobody ever needs to call it, and
// nobody needs its address.
//
// Until November 2026 every node was treated alike. Each asked its router to
// open the network's ports, and each node that said hello to a seed was put
// on the seed's list and handed to every node that asked, whether or not it
// could be reached. So the address of every miner at home was given to
// anyone who ran the program, or a few lines that speak like it.
//
// Now a node is one of two things, decided when it starts.
//
// A PRIVATE node, which a miner is unless told otherwise:
//   - does not ask its router to open any port;
//   - says, each time it says hello, that it is not to be passed on, and a
//     node of this version then keeps no note of it and names it to nobody;
//   - opens connections to the seeds and to nodes its owner named, and to no
//     other node, so that no stranger's node learns its address by being
//     connected to. If no seed has answered for a minute and a half it
//     connects to the public nodes it knows of as well, and says so on the
//     screen: staying on the network comes before staying unseen. (A miner
//     that is cut off waits two minutes before it mines alone, so it is
//     back in touch before it would.)
//
// A PUBLIC node, which a seed or a pool is unless told otherwise, and a miner
// started with --public:
//   - asks its router to open the ports, as every node used to;
//   - is passed on to others, but only once a node has called it back and had
//     an answer. An address that cannot be reached is of no use on a list.
//
// What a private node's address is still known to: the seeds it connects to,
// and whoever can watch its connection. A seed that runs an older version
// still lists it. None of this is a rule of the chain, and nodes of the two
// versions work together.

const (
	// peerPingText is what a node says to another to be told of others.
	peerPingText = "PEER_PING:DISCOVERY_REQUEST"
	// peerPingPrivateMark follows it when the sender is not to be passed on.
	// A node of an older version reads the whole as an ordinary hello.
	peerPingPrivateMark = ":PRIVATE"
	// peerListPrivateMark is the first entry of the list a private node
	// answers with, for the case that it was called: it says the same. It is
	// not an address, and a node of an older version passes it over.
	peerListPrivateMark = "do-not-list"

	// A node that answered a call is passed on for this long before it must
	// answer another.
	peerProofLasts = 30 * time.Minute
	// An address is called back to see whether it answers at most this often.
	peerCallBackEvery = 10 * time.Minute
	// How many such calls may be under way at once.
	peerCallBacksAtOnce = 8
	// A private node connects to other public nodes once no seed has
	// answered for this long.
	privateFallbackAfter = 90 * time.Second
)

// nodePrivate is 1 on a private node. It is set once, when the program
// starts (see Run); in the wallets and the tools it stays 0 and changes
// nothing.
var nodePrivate int32

func nodeIsPrivate() bool { return atomic.LoadInt32(&nodePrivate) == 1 }

// nodeServes is 1 on a node that serves the network: a seed or a pool. It
// only changes what the node says of itself on the screen.
var nodeServes int32

func setNodeServes(serves bool) {
	value := int32(0)
	if serves {
		value = 1
	}
	atomic.StoreInt32(&nodeServes, value)
}

func setNodePrivate(private bool) {
	value := int32(0)
	if private {
		value = 1
	}
	atomic.StoreInt32(&nodePrivate, value)
	atomic.StoreInt64(&lastSeedAnswer, time.Now().Unix())
}

// privacyRequested decides whether this node is private. A node that serves
// the network (a seed, a pool) is public unless started with --private; any
// other is private unless started with --public.
func privacyRequested(args []string, servesTheNetwork bool) (bool, error) {
	public, private := hasArgument(args, "--public"), hasArgument(args, "--private")
	if public && private {
		return false, fmt.Errorf("--public and --private were both given. Give one of the two")
	}
	if public {
		return false, nil
	}
	return private || !servesTheNetwork, nil
}

// privacyLine says on the screen which of the two this node is.
func privacyLine() string {
	if nodeIsPrivate() {
		calls := "connects only to the seeds and to any node its owner named"
		if !nodeHasTrustedNodes() {
			calls = "would connect to the seeds only, but this network has none and its owner named no node, so it connects to whichever nodes it knows of"
		}
		return "🔒 [PRIVATE] This node is private. It does not ask the router to open ports, asks other nodes not to pass its address on, and " + calls + ". To let other nodes connect to it and help the network, start it with --public (on Windows: LaunchMinerPublic.bat)."
	}
	if atomic.LoadInt32(&nodeServes) == 1 {
		// A seed's address is in the program, and a pool's is given to its
		// miners: neither is told how to hide.
		return "🌍 [PUBLIC] This node is public. Other nodes may connect to it and are told its address."
	}
	return "🌍 [PUBLIC] This node is public. Other nodes may connect to it and are told its address. To keep its address to the seeds, start it with --private."
}

// peerPing is this node's hello.
func peerPing() string {
	if nodeIsPrivate() {
		return peerPingText + peerPingPrivateMark
	}
	return peerPingText
}

// pingAsksNotToBeListed reports whether a hello carries the private mark.
func pingAsksNotToBeListed(message string) bool {
	return strings.HasSuffix(strings.TrimSpace(message), peerPingPrivateMark)
}

// listAsksNotToBeListed reports whether a peer list is a private node's.
func listAsksNotToBeListed(listed []string) bool {
	return len(listed) > 0 && strings.TrimSpace(listed[0]) == peerListPrivateMark
}

// peerProofs is what this node knows of which nodes accept connections.
var peerProofs = struct {
	sync.Mutex
	answered map[string]time.Time // address -> when it last answered a call from this node
	called   map[string]time.Time // address -> when it was last called back to see
}{answered: map[string]time.Time{}, called: map[string]time.Time{}}

var peerCallBackPlaces = make(chan struct{}, peerCallBacksAtOnce)

// notePeerAnswered records that a node answered a call from this node and
// did not ask to be left off the list: it accepts connections.
func notePeerAnswered(address string) {
	peerProofs.Lock()
	defer peerProofs.Unlock()
	if _, known := peerProofs.answered[address]; !known && len(peerProofs.answered) >= 2*MaxPeerMapCapacity {
		dropOldestLocked(peerProofs.answered)
	}
	peerProofs.answered[address] = time.Now()
}

// forgetPeerAnswered drops what was known of a node that now asks not to be
// passed on.
func forgetPeerAnswered(address string) {
	peerProofs.Lock()
	delete(peerProofs.answered, address)
	peerProofs.Unlock()
}

// peerHasAnswered reports whether a node answered a call recently enough to
// be passed on.
func peerHasAnswered(address string) bool {
	peerProofs.Lock()
	defer peerProofs.Unlock()
	at, known := peerProofs.answered[address]
	return known && time.Since(at) <= peerProofLasts
}

func dropOldestLocked(table map[string]time.Time) {
	oldest, oldestAt := "", time.Now()
	for address, at := range table {
		if at.Before(oldestAt) {
			oldest, oldestAt = address, at
		}
	}
	delete(table, oldest)
}

// peersToPassOn is the list this node gives a node that asks for others: the
// seeds, and the nodes it has heard from lately that have answered a call. A
// private node keeps no such list; it gives the seeds, under the mark that
// says it is not to be passed on itself.
func peersToPassOn() []string {
	seeds := seedGossipAddresses()
	if nodeIsPrivate() {
		return append([]string{peerListPrivateMark}, seeds...)
	}
	listed := make(map[string]bool, len(seeds))
	for _, seed := range seeds {
		listed[seed] = true
	}
	PeerMapMutex.RLock()
	heardFrom := make([]string, 0, len(ActivePeerMap))
	for address := range ActivePeerMap {
		heardFrom = append(heardFrom, address)
	}
	PeerMapMutex.RUnlock()
	var others []string
	for _, address := range heardFrom {
		if !listed[address] && peerHasAnswered(address) {
			listed[address] = true
			others = append(others, address)
		}
	}
	// In a fixed order, so that the list does not depend on the order a map
	// happens to be read in.
	sort.Strings(others)
	if len(others) > MaxPeerMapCapacity {
		others = others[:MaxPeerMapCapacity]
	}
	return append(seeds, others...)
}

// considerCallingBack calls a node that said hello, once in a while, to see
// whether it accepts connections. Only a node that does is passed on. The
// address is the one the hello really came from, at the network's port, so a
// stranger can have this node call nobody but the stranger.
func considerCallingBack(address string) {
	if nodeIsPrivate() {
		return // a private node passes nobody on, so it has nothing to find out
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil || isSeedHost(host) || isOwnGossipAddress(address) {
		return
	}
	// A program on this same machine is not a node to pass on to the world.
	// (A node given one loopback address to live at is one of several on a
	// machine, as in the tests with real nodes, and there they are called.)
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() && Params.ListenHost == "" {
		return
	}
	// How lately it was called is kept by the name the limits on an address
	// are kept by (see limitKey), so that one owner of many IPv6 addresses is
	// called once in a while and not once for each of them.
	callKey := address
	if key := limitKey(host); key != host {
		callKey = key
	}
	peerProofs.Lock()
	if at, called := peerProofs.called[callKey]; called && time.Since(at) < peerCallBackEvery {
		peerProofs.Unlock()
		return
	}
	if at, answered := peerProofs.answered[address]; answered && time.Since(at) < peerCallBackEvery {
		peerProofs.Unlock()
		return
	}
	select {
	case peerCallBackPlaces <- struct{}{}:
	default:
		peerProofs.Unlock()
		return // enough calls are under way; its next hello will do
	}
	if _, known := peerProofs.called[callKey]; !known && len(peerProofs.called) >= 2*MaxPeerMapCapacity {
		dropOldestLocked(peerProofs.called)
	}
	peerProofs.called[callKey] = time.Now()
	peerProofs.Unlock()
	inBackground(func() {
		defer func() { <-peerCallBackPlaces }()
		callPeerBack(address)
	})
}

// callPeerBack makes the call. Tests put something else here.
var callPeerBack = func(address string) { askPeer(address) }

// nodeAsksItsRouter reports whether this node asks its router to open the
// network's ports. A private node does not: it is not to be reached.
func nodeAsksItsRouter() bool { return !nodeIsPrivate() }

// lastSeedAnswer is when a seed, or a node the owner named, last answered
// this node (Unix seconds). A private node goes by it.
var lastSeedAnswer int64

// countSeedSilenceFromNow starts the count of how long the seeds have been
// quiet. It is called when the node is about to ask its first node. The
// count used to start when the program read its settings; a node that then
// waited more than a minute and a half for its first block's Bitcoin block,
// or to open a large chain file, began as if the seeds had gone quiet and
// called every node it remembered (review of the round 12 mends).
func countSeedSilenceFromNow() {
	atomic.StoreInt64(&lastSeedAnswer, time.Now().Unix())
}

// noteAnswerFrom records an answer from a node this one called.
func noteAnswerFrom(address string) {
	if isTrustedAddress(address) {
		atomic.StoreInt64(&lastSeedAnswer, time.Now().Unix())
	}
}

// seedsHaveGoneQuiet reports whether no seed has answered for so long that a
// private node may connect to other nodes as well.
func seedsHaveGoneQuiet() bool {
	return time.Since(time.Unix(atomic.LoadInt64(&lastSeedAnswer), 0)) > privateFallbackAfter
}

// isTrustedAddress reports whether an address (host and port, or a URL) is a
// seed's or one this node's owner named: with --connect, in miner_config.json,
// or among the network's own extra download addresses.
func isTrustedAddress(address string) bool {
	address = strings.TrimSpace(address)
	host := hostOfAddress(address)
	if host == "" {
		return false
	}
	// A node-to-node address is trusted at the network's own ports, or
	// exactly as this node's owner wrote it. A list from a stranger can name
	// any port of a seed's machine, and that used to pass for the seed
	// (outside review, round 12, finding 6).
	offPort := false
	if !strings.Contains(address, "://") {
		if _, port, err := net.SplitHostPort(address); err == nil && port != Params.gossipPortText() && port != Params.syncPortText() {
			offPort = true
		}
	}
	// The seeds first: they are the usual answer, and need no list read.
	if !offPort && isSeedHost(host) {
		return true
	}
	for _, other := range ownerNamedNodes() {
		if offPort {
			if strings.TrimSpace(other) == address {
				return true
			}
		} else if hostOfAddress(other) == host {
			return true
		}
	}
	return false
}

// ownerNamedNodes lists the nodes this node's owner named: in
// miner_config.json, with --connect, and the network's own extra download
// addresses. (With nothing named in miner_config.json, the first of these
// is the seeds themselves.)
func ownerNamedNodes() []string {
	named := append(append([]string{}, staticMeshSeeds()...), operatorSyncSources...)
	return append(named, Params.ExtraSyncURLs...)
}

// nodeHasTrustedNodes reports whether there is any node a private node
// keeps to: a seed, or one its owner named.
func nodeHasTrustedNodes() bool {
	return len(Params.SeedHosts) > 0 || len(ownerNamedNodes()) > 0
}

var staticMeshSeedsKept struct {
	sync.Mutex
	stamp string
	list  []string
}

// staticMeshSeeds is loadStaticMeshSeeds without reading miner_config.json
// each time: the file is read again only when it has changed. Whether a
// node may be called is asked many times a second.
func staticMeshSeeds() []string {
	stamp := "none"
	if info, err := os.Stat("miner_config.json"); err == nil {
		stamp = info.ModTime().String() + "|" + strconv.FormatInt(info.Size(), 10)
	}
	stamp += "|" + strings.Join(Params.SeedHosts, ",") + "|" + Params.gossipPortText()
	staticMeshSeedsKept.Lock()
	defer staticMeshSeedsKept.Unlock()
	if staticMeshSeedsKept.stamp != stamp {
		staticMeshSeedsKept.stamp, staticMeshSeedsKept.list = stamp, loadStaticMeshSeeds()
	}
	return staticMeshSeedsKept.list
}

// hostOfAddress takes the host out of "host:port", a URL, or a bare host.
func hostOfAddress(address string) string {
	address = strings.TrimSpace(address)
	if strings.Contains(address, "://") {
		if parsed, err := url.Parse(address); err == nil {
			return parsed.Hostname()
		}
		return ""
	}
	if host, _, err := net.SplitHostPort(address); err == nil {
		return host
	}
	return address
}

// mayCall reports whether this node may open a connection to an address. A
// public node may call anyone. A private node calls the seeds and the nodes
// its owner named; a node it calls learns its address, so it calls no other,
// unless the seeds have gone quiet. On a network with no seeds, where its
// owner named no node either, there is nobody else to call, and it calls
// whom it knows. (It used to do so on any network with no seeds, also when
// its owner had named the nodes to keep to: outside review, round 12,
// finding 5.)
func mayCall(address string) bool {
	if !nodeIsPrivate() || !nodeHasTrustedNodes() {
		return true
	}
	return isTrustedAddress(address) || seedsHaveGoneQuiet()
}

// onlyThoseThisNodeMayCall leaves out the addresses a private node does not
// connect to.
func onlyThoseThisNodeMayCall(addresses []string) []string {
	var kept []string
	for _, address := range addresses {
		if mayCall(address) {
			kept = append(kept, address)
		}
	}
	return kept
}

// errPrivateNodeDoesNotCall is why a private node did not open a connection.
var errPrivateNodeDoesNotCall = fmt.Errorf("this node is private and connects to the seeds only")

// runPrivacyWatch says on the screen when a private node begins to connect to
// other nodes because the seeds have gone quiet, and when it stops.
func runPrivacyWatch() {
	widened := false
	for {
		time.Sleep(20 * time.Second)
		if !nodeIsPrivate() || !nodeHasTrustedNodes() {
			continue
		}
		quiet := seedsHaveGoneQuiet()
		switch {
		case quiet && !widened:
			widened = true
			announceNetworkStatus("🔓 [PRIVATE] No seed has answered for a minute and a half. Until one does, this node also connects to the other public nodes it knows of, and those see its address.")
		case !quiet && widened:
			widened = false
			announceNetworkStatus("🔒 [PRIVATE] A seed answers again. This node connects to the seeds only.")
		}
	}
}
