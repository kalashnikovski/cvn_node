package node

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	mathrand "math/rand"
	"net"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// MaxPeerMapCapacity is how many other nodes a node keeps track of.
	MaxPeerMapCapacity = 200
	// MaxPayloadFrameSize is the largest message a node will read: 2 MB,
	// several times the largest block.
	MaxPayloadFrameSize = 2048 * 1024
	// DefaultReadTimeout is how long an inbound connection may say nothing
	// before it is closed.
	DefaultReadTimeout = 30 * time.Second
)

var (
	ActivePeerMap = make(map[string]time.Time)
	PeerMapMutex  sync.RWMutex
	// MaxMeshConnectionPool is how many connections from nodes that are not
	// seeds are served at once. Most are connections that stay open to
	// receive blocks, and an open connection that only hears announcements
	// costs little.
	MaxMeshConnectionPool = make(chan struct{}, 600)

	// Connections open from each address, addresses refused for a while,
	// and how many malformed messages each address has sent.
	IPConnectionRegistry = make(map[string]int)
	IPRegistryMutex      sync.Mutex
	MaliciousIPBlacklist = make(map[string]time.Time)
	BlacklistMutex       sync.Mutex
	IPMalformedTrack     = make(map[string]int)
)

// ROOM FOR LARGE MESSAGES
//
// A message is read whole before anything is done with it, and may be 2 MB.
// Hundreds of connections may be open at once, and a large block waits its
// turn to be decoded (largeBlockDecodes) with its message still held. 600
// connections each sending a 2 MB message together came to more than a
// gigabyte, on seeds that run with a memory cap of 800 MB, and the signature
// on a message does not keep strangers out while the network's key is the
// one written in the program (security audit, November 2026, finding 1).
//
// So the large messages held at one time share a fixed amount of room. A
// message of frameCountedOverBytes or less is not counted: nearly every
// message is that small, and all the connections there can be, each holding
// one, come to a few megabytes. A larger one takes room as its bytes arrive,
// so that room is held only by what has really been sent. If the room runs
// out, the message is taken off the connection without being kept, the
// connection stays open, and the block it carried reaches this node another
// way: from another node, or when the node next compares chains.
//
// The room counts a message's bytes as they were sent. While a message is
// being decoded the node holds several times that (the message, a copy or
// two of it, and what it decodes to), so the rooms are small beside the
// memory a seed is allowed.
//
// The seeds have room of their own. Whoever keeps the strangers' room full
// (it takes eight connections sending 2 MB each, over and over) stops this
// node taking large blocks from strangers for as long as they keep it up,
// and no more than that: small blocks pass, and the seeds still deliver.
//
// Two things now make that harder to keep up, and narrower in what it stops
// (see roomShare). One address holds at most one largest message's worth of
// the strangers' room, whatever the number of connections it has. And half
// of that room is kept for addresses with a good record, those that
// delivered a block this node placed on its chain in the last day (see
// peer_standing.go): whoever fills the other half with messages that lead
// nowhere no longer stops a large block arriving from a node that has
// delivered blocks before.
type frameRoom struct {
	sync.Mutex
	most int64 // bytes
	held int64
	// For a room that is shared out among addresses (the strangers' room):
	// the most one address may hold, the most that addresses without a good
	// record may hold between them, and what each holds now. Nought means no
	// such limit.
	share         int64
	newcomersMost int64
	newcomersHeld int64
	byAddress     map[string]int64
}

// roomTaker is where a connection counts the large message it is reading:
// a room as a whole, or one address's share of a room.
type roomTaker interface {
	take(bytes int64) bool
	give(bytes int64)
}

// take sets aside room for a message of so many bytes, or reports that
// there is none.
func (r *frameRoom) take(bytes int64) bool {
	r.Lock()
	defer r.Unlock()
	if bytes < 0 || r.held+bytes > r.most {
		return false
	}
	r.held += bytes
	return true
}

// give returns room that take set aside.
func (r *frameRoom) give(bytes int64) {
	if bytes <= 0 {
		return
	}
	r.Lock()
	defer r.Unlock()
	if r.held -= bytes; r.held < 0 {
		r.held = 0
	}
}

// takeFor is take for an address that has a share of the room. `newcomer`
// says the address has no good record.
func (r *frameRoom) takeFor(key string, newcomer bool, bytes int64) bool {
	r.Lock()
	defer r.Unlock()
	if bytes < 0 || r.held+bytes > r.most {
		return false
	}
	if r.share > 0 && r.byAddress[key]+bytes > r.share {
		return false
	}
	if newcomer && r.newcomersMost > 0 && r.newcomersHeld+bytes > r.newcomersMost {
		return false
	}
	r.held += bytes
	if r.byAddress == nil {
		r.byAddress = make(map[string]int64)
	}
	r.byAddress[key] += bytes
	if newcomer {
		r.newcomersHeld += bytes
	}
	return true
}

// giveFor returns room that takeFor set aside for the same address, counted
// the same way.
func (r *frameRoom) giveFor(key string, newcomer bool, bytes int64) {
	if bytes <= 0 {
		return
	}
	r.Lock()
	defer r.Unlock()
	if r.held -= bytes; r.held < 0 {
		r.held = 0
	}
	if left := r.byAddress[key] - bytes; left > 0 {
		r.byAddress[key] = left
	} else {
		delete(r.byAddress, key)
	}
	if newcomer {
		if r.newcomersHeld -= bytes; r.newcomersHeld < 0 {
			r.newcomersHeld = 0
		}
	}
}

// roomShare is one connection's use of a room that is shared out among
// addresses. What it takes is counted against its address, together with
// whatever the address's other connections hold.
//
// Whether the address has a good record is looked up when a message begins,
// and the whole message is counted that way, so that what is given back is
// taken off the same count it was put on. A connection reads one message at
// a time, in one place, so a roomShare needs no lock of its own.
type roomShare struct {
	room     *frameRoom
	key      string
	held     int64
	newcomer bool
	// conn is the connection, where it is one this node may be waiting on
	// for an answer (see take).
	conn net.Conn
}

func (s *roomShare) take(bytes int64) bool {
	if s.held == 0 {
		s.newcomer = !peerHasGoodRecord(s.key)
		// An answer this node asked for is not held to the newcomers'
		// half. It is the one large message of that address this node
		// wants, and at most one question waits at a time. A few addresses
		// could fill the newcomers' half, and a seed that had just been
		// restarted then let go of every answer from the miner it was
		// asking for its chain (outside review, round 13, finding 6).
		if s.newcomer && s.conn != nil && answerAwaitedOn(s.conn) {
			s.newcomer = false
		}
	}
	if !s.room.takeFor(s.key, s.newcomer, bytes) {
		return false
	}
	s.held += bytes
	return true
}

func (s *roomShare) give(bytes int64) {
	if bytes > s.held {
		bytes = s.held
	}
	if bytes <= 0 {
		return
	}
	s.room.giveFor(s.key, s.newcomer, bytes)
	s.held -= bytes
}

// frameCountedOverBytes is the size above which a message needs room.
const frameCountedOverBytes = 16 << 10

const (
	// strangerShareBytes is the most of the strangers' room one address may
	// hold. It is the largest message there can be, and must never be
	// less: a message larger than its sender's share could not be read.
	strangerShareBytes = MaxPayloadFrameSize
	// newcomersRoomBytes is the most of the strangers' room that addresses
	// without a good record may hold between them. The rest is for those
	// with one.
	newcomersRoomBytes = 8 << 20
)

var (
	strangersFrameRoom = &frameRoom{most: 16 << 20, share: strangerShareBytes, newcomersMost: newcomersRoomBytes}
	seedsFrameRoom     = &frameRoom{most: 16 << 20}
)

const (
	// frameReadPieceBytes is how much of a large message is read at a time.
	frameReadPieceBytes = 32 << 10
	// framesWithoutRoomAtMost is how many large messages one connection may
	// send that find no room before it is closed. It may call again.
	framesWithoutRoomAtMost = 8
	// smallAnswerBytes is the most read of an answer that is always short:
	// a list of peers, or a word about what the other node understands.
	smallAnswerBytes = 64 << 10
)

// frameRoomFor is the room a connection with this address draws on.
func frameRoomFor(host string) *frameRoom {
	if isSeedHost(host) {
		return seedsFrameRoom
	}
	return strangersFrameRoom
}

// roomShareFor is what a connection with this address counts its large
// messages against: the seeds' room for a seed, and for anyone else that
// address's share of the strangers' room.
func roomShareFor(host string) roomTaker {
	room := frameRoomFor(host)
	if room != strangersFrameRoom {
		return room
	}
	return &roomShare{room: room, key: limitKey(host)}
}

// errNoRoomForFrame is returned by readFrameWithin for a large message that
// was taken off the connection and not kept. The connection is still good.
var errNoRoomForFrame = errors.New("no room for a message this large just now")

// framesWithoutRoom counts the messages not kept, and lastSaidNoRoom is when
// the log last said so (it says so at most once a minute).
var framesWithoutRoom, lastSaidNoRoom int64

func noteFrameWithoutRoom(host string) {
	dropped := atomic.AddInt64(&framesWithoutRoom, 1)
	now := time.Now().Unix()
	if last := atomic.LoadInt64(&lastSaidNoRoom); now-last >= 60 && atomic.CompareAndSwapInt64(&lastSaidNoRoom, last, now) {
		log.Printf("⚠️ [NETWORK] A large message from %s was not kept: too many large messages are being held at once, or that address already holds its share (%d not kept since this node started). The block it carried will come another way.\n", host, dropped)
	}
}

// TokenBucket is an allowance of messages for one address: so many at once,
// refilled at a steady rate. A message beyond the allowance is dropped.
type TokenBucket struct {
	tokens     float64
	maxTokens  float64
	refillRate float64
	lastRefill time.Time
	sync.Mutex
}

var IPTokensMap = make(map[string]*TokenBucket)
var IPTokensMutex sync.Mutex

// ipLimitersKept is how many allowances are kept at once. Each address that
// sends anything has one or two. The table had no limit between one clearing
// out and the next, and whoever could come from very many addresses could
// make it as large as they liked (outside review, round 13, finding 5).
const ipLimitersKept = 16384

var (
	// limitersSweptAt is when a full table was last gone through.
	limitersSweptAt time.Time
	// sharedLimiter is the one allowance for every address that came when
	// the table was full, so that none of them is without a limit.
	sharedLimiter = &TokenBucket{tokens: 50, maxTokens: 50, refillRate: 20, lastRefill: time.Now()}
	// sharedCoinListLimiter is the same for lists of coins (see
	// coinListAllowance).
	sharedCoinListLimiter = &TokenBucket{tokens: 10, maxTokens: 10, refillRate: 0.5, lastRefill: time.Now()}
)

// roomForALimiterLocked reports whether one more allowance may be kept.
// When the table is full it first lets go of those not used for a minute,
// at most once a second. IPTokensMutex must be held.
func roomForALimiterLocked() bool {
	if len(IPTokensMap) < ipLimitersKept {
		return true
	}
	if now := time.Now(); now.Sub(limitersSweptAt) >= time.Second {
		limitersSweptAt = now
		for other, kept := range IPTokensMap {
			kept.Lock()
			idle := now.Sub(kept.lastRefill) > time.Minute
			kept.Unlock()
			if idle {
				delete(IPTokensMap, other)
			}
		}
	}
	return len(IPTokensMap) < ipLimitersKept
}

func GetIPRateLimiter(ip string) *TokenBucket {
	IPTokensMutex.Lock()
	defer IPTokensMutex.Unlock()
	limiter, exists := IPTokensMap[ip]
	if !exists {
		if !roomForALimiterLocked() {
			return sharedLimiter
		}
		limiter = &TokenBucket{
			tokens:     50,
			maxTokens:  50,
			refillRate: 20,
			lastRefill: time.Now(),
		}
		IPTokensMap[ip] = limiter
	}
	return limiter
}

func (tb *TokenBucket) Allow() bool {
	tb.Lock()
	defer tb.Unlock()
	now := time.Now()
	elapsed := now.Sub(tb.lastRefill).Seconds()
	tb.lastRefill = now
	tb.tokens += elapsed * tb.refillRate
	if tb.tokens > tb.maxTokens {
		tb.tokens = tb.maxTokens
	}
	if tb.tokens >= 1.0 {
		tb.tokens -= 1.0
		return true
	}
	return false
}

func StartMeshNetwork() {
	fmt.Println("====================================================================")
	fmt.Printf("📡 Listening for other nodes on port %d...\n", Params.GossipPort)
	fmt.Println("====================================================================")

	listener8080, err := net.Listen("tcp", listenAddress(Params.GossipPort))
	if err != nil {
		// Without this port the node has no connections at all: it neither
		// hears of blocks nor passes its own on. It used to carry on like
		// that, showing "Running" and mining blocks nobody would ever see.
		fmt.Printf("\n🚨 This node cannot use port %d: %v\n", Params.GossipPort, err)
		fmt.Println("   Another copy of the node is probably running on this computer, or another program holds the port.")
		fmt.Println("   Close it and start again. The node has stopped; nothing was changed.")
		log.Printf("🚨 Could not listen for other nodes on port %d: %v. Stopping.\n", Params.GossipPort, err)
		stopBecausePortIsTaken()
		return
	}
	defer listener8080.Close()

	StartPeerCache()
	startRefusedPeers()
	go runPeerDiscovery()
	go runRelayUplinkManager()
	SetupAutomatedPortMapping()

	for {
		conn, err := listener8080.Accept()
		if err != nil {
			continue
		}

		remoteIP, _, _ := net.SplitHostPort(conn.RemoteAddr().String())
		// The name the limits on this address are kept by (see limitKey).
		who := limitKey(remoteIP)

		BlacklistMutex.Lock()
		bannedUntil, isBanned := MaliciousIPBlacklist[who]
		if isBanned && time.Now().Before(bannedUntil) {
			BlacklistMutex.Unlock()
			conn.Close()
			continue
		}
		BlacklistMutex.Unlock()

		IPRegistryMutex.Lock()
		currentActiveSlots := IPConnectionRegistry[who]
		if currentActiveSlots >= maxConnectionsPerAddress {
			IPRegistryMutex.Unlock()
			conn.Close()
			continue
		}
		IPConnectionRegistry[who] = currentActiveSlots + 1
		IPRegistryMutex.Unlock()

		// A seed is always let in. The other places are first come, first
		// kept, and anyone can hold them for as long as they keep talking,
		// so the seeds must not depend on finding one free.
		if isSeedHost(remoteIP) {
			go serveInboundConnection(conn, false)
			continue
		}
		// When every place is taken, an address that has delivered blocks
		// is given the place of one that has not (see takePooledPlace).
		if takePooledPlace(conn, who) {
			go serveInboundConnection(conn, true)
		} else {
			decrementIPConnection(who)
			conn.Close()
		}
	}
}

// stopBecausePortIsTaken ends the program. Tests put something else here.
var stopBecausePortIsTaken = func() { os.Exit(1) }

// backgroundWork counts the sends that were started and left to finish by
// themselves, so that tests can wait for them before they put the network
// settings back.
var backgroundWork sync.WaitGroup

// inBackground runs something without waiting for it.
func inBackground(work func()) {
	backgroundWork.Add(1)
	go func() {
		defer backgroundWork.Done()
		work()
	}()
}

func decrementIPConnection(ip string) {
	IPRegistryMutex.Lock()
	if slots := IPConnectionRegistry[ip]; slots > 1 {
		IPConnectionRegistry[ip] = slots - 1
	} else {
		delete(IPConnectionRegistry, ip)
	}
	IPRegistryMutex.Unlock()
}

// flagMalformedIP counts a malformed message against an address. One can be
// an accident of the network. Ten are not (see notePeerFault).
func flagMalformedIP(ip string) {
	notePeerFault(ip, faultMalformedMessage, "a malformed message")
}

// limitKey is the name the limits on an address are kept by: how many
// connections it holds, how many messages it may send, how many blocks it
// may announce, whether it is refused. An IPv4 address is itself. An IPv6
// address is its first 64 bits: whoever has one such address has all the
// others that share those bits, and could step round every limit by taking
// the next address (outside review, round 12, finding 8).
func limitKey(host string) string { return minerAddressKey(host) }

// noteHeardFrom records that a node was heard from just now. When the list
// is full, the node heard from longest ago gives way, but never a seed. A
// seed used to give way like any other, and a node that this one had called
// and had an answer from was not put on a full list at all, so that two
// hundred hellos from strangers left a node without its seeds on the list
// (outside review, round 12, finding 7).
func noteHeardFrom(address string) {
	PeerMapMutex.Lock()
	defer PeerMapMutex.Unlock()
	if _, known := ActivePeerMap[address]; !known && len(ActivePeerMap) >= MaxPeerMapCapacity {
		oldest, oldestAt := "", time.Now()
		for other, at := range ActivePeerMap {
			if host, _, err := net.SplitHostPort(other); err == nil && isSeedHost(host) {
				continue
			}
			if oldest == "" || at.Before(oldestAt) {
				oldest, oldestAt = other, at
			}
		}
		if oldest == "" {
			return
		}
		delete(ActivePeerMap, oldest)
	}
	ActivePeerMap[address] = time.Now()
}

// maxConnectionsPerAddress is how many connections one address may hold.
const maxConnectionsPerAddress = 2

// isSeedHost reports whether an address is one of this network's seeds.
// isSeedKey reports whether an address, by the name its limits are kept
// under, is a seed's.
func isSeedKey(key string) bool {
	for _, seed := range Params.SeedHosts {
		if limitKey(seed) == key {
			return true
		}
	}
	return false
}

func isSeedHost(host string) bool {
	for _, seed := range Params.SeedHosts {
		if seed == host {
			return true
		}
	}
	return false
}

// serveInboundConnection serves one inbound connection. pooled says
// whether it holds one of the shared places, which it gives back at the end.
func serveInboundConnection(conn net.Conn, pooled bool) {
	remoteAddr := conn.RemoteAddr().String()
	remoteIP, _, _ := net.SplitHostPort(remoteAddr)
	// The name the limits on this address are kept by (see limitKey).
	who := limitKey(remoteIP)
	rateLimiter := GetIPRateLimiter(who)

	// Transfers have an allowance of their own. When they shared one with
	// everything else, a node that passed on a burst of transfers could have
	// its next block ignored by the receiver.
	transferLimiter := GetIPRateLimiter("transfers|" + who)

	// The room this connection's present message takes (see frameRoom): a
	// seed's from the seeds' room, anyone else's from that address's share
	// of the strangers' room.
	room := roomShareFor(remoteIP)
	if share, shared := room.(*roomShare); shared {
		share.conn = conn
	}
	var held int64
	withoutRoom := 0

	defer func() {
		room.give(held)
		unregisterRelaySubscriber(conn)
		forgetRelayConnection(conn)
		conn.Close()
		decrementIPConnection(who)
		if pooled {
			givePooledPlaceBack(conn)
		}
	}()

	for {
		// The last message has been dealt with: whatever was made from it
		// is its own copy, and its room is given back.
		room.give(held)
		held = 0
		_ = conn.SetReadDeadline(time.Now().Add(DefaultReadTimeout))
		payloadBuffer, signature, taken, err := readFrameWithin(conn, room)
		held = taken
		if err == errNoRoomForFrame {
			noteFrameWithoutRoom(remoteIP)
			// It may have been the answer to a question this node asked.
			failAsksOn(conn)
			if withoutRoom++; withoutRoom >= framesWithoutRoomAtMost {
				return
			}
			continue
		}
		if err != nil {
			var tooLarge frameTooLarge
			if errors.As(err, &tooLarge) {
				// Name the sender and say what the first four bytes look
				// like. This port is scanned constantly, and a web request
				// or TLS hello read as a length gives an absurd size; a real
				// node doing this is a different matter.
				log.Printf("🚨 [NETWORK] %s sent something that is not a CVN message: its first four bytes, %q, read as a length give %d bytes (%s). Closing the connection.\n", remoteIP, tooLarge.header[:], tooLarge.length, tooLarge.looksLike())
				flagMalformedIP(remoteIP)
			}
			return
		}
		// A message that is not signed for this network is dropped unread.
		if !VerifyPayloadHMAC(payloadBuffer, signature) {
			log.Printf("🚫 [NETWORK] %s sent a message that is not signed for this network. Closing the connection.\n", remoteIP)
			flagMalformedIP(remoteIP)
			return
		}
		// An address that has been shut out since this connection was opened
		// is heard no further on it. A refusal used to stop new connections
		// only, and whatever was already open went on being read.
		if peerIsBanned(remoteIP) {
			return
		}
		// A message came whole and is signed for this network, so the
		// count of large messages that found no room starts again. It
		// counted over the whole life of a connection, and one that had
		// been open for days was closed at its eighth, however many good
		// messages lay between (outside review, round 13, finding 6).
		withoutRoom = 0
		msg := string(payloadBuffer)
		msg = strings.TrimSpace(msg)
		if msg == "" {
			continue
		}
		if strings.HasPrefix(msg, "TX_BROADCAST:") {
			if !transferLimiter.Allow() {
				continue
			}
		} else if !rateLimiter.Allow() {
			continue
		}

		if strings.HasPrefix(msg, "RELAY_FEATURES:") {
			// The other end says what it understands. It is told the same
			// about this node, once.
			if saysFeature(msg, relayFeatureAsk) {
				noteConnectionAnswersQuestions(conn)
			}
			if strings.Contains(msg, relayFeatureAnnounce) && noteConnectionAnnounces(conn) {
				writeFrame(conn, "RELAY_FEATURES:"+relayFeatureAnnounce)
			}
			continue
		}
		// An answer to a question this node put down this connection (see
		// chain_ask.go). Questions are not answered here. A node answers only
		// down a connection it opened itself, so nobody who merely connects
		// can have it read its chain out.
		if strings.HasPrefix(msg, "CHAIN_ANSWER:") {
			deliverChainAnswer(conn, strings.TrimPrefix(msg, "CHAIN_ANSWER:"))
			continue
		}
		if strings.HasPrefix(msg, "BLOCK_ANNOUNCE:") {
			handleBlockAnnouncement(conn, who, strings.TrimPrefix(msg, "BLOCK_ANNOUNCE:"))
			continue
		}
		if strings.HasPrefix(msg, "BLOCK_REQUEST:") {
			handleBlockRequest(conn, strings.TrimPrefix(msg, "BLOCK_REQUEST:"))
			continue
		}

		if strings.HasPrefix(msg, "RELAY_SUBSCRIBE:") {
			// The peer asks us to push new blocks and transactions back down this
			// connection, which it opened itself. That reaches nodes whose router
			// accepts no inbound connections. Our own ID means we dialed ourselves.
			subscriberID := strings.TrimSpace(strings.TrimPrefix(msg, "RELAY_SUBSCRIBE:"))
			if subscriberID != localNodeInstanceID {
				registerRelaySubscriber(conn, remoteIP)
				noteRelayIdentity(conn, subscriberID)
			}
			writeFrame(conn, "RELAY_ACK:"+localNodeInstanceID)
			continue
		}

		if strings.HasPrefix(msg, "PEER_PING:") {
			canonicalPeerKey := Params.gossipAddress(remoteIP)
			// A hello that asks not to be listed is a private node's. No note
			// is made of it and it is not called back (see private_node.go).
			// What it sends still arrives, and what this node sends still goes
			// down its connection.
			//
			// What is already known of its address is left as it is. It used
			// to be struck out, and two nodes can share one address: a public
			// node and a private miner in one house or one office. Each hello
			// of the miner then took the public node off the list, and it was
			// not called again for ten minutes (outside review, round 12,
			// finding 7). A node that was public and is private now drops off
			// by itself: nothing plain is heard from it any more, and a call
			// to it is answered with the private mark.
			//
			// (A ping from one of this machine's own addresses is this node
			// talking to itself; it is answered, and not kept.)
			if !pingAsksNotToBeListed(msg) && !isOwnHost(remoteIP) {
				noteHeardFrom(canonicalPeerKey)
				// It is passed on to others only once it has answered a call.
				considerCallingBack(canonicalPeerKey)
			}

			// The seeds, and the nodes heard from that accept connections.
			listBytes, _ := json.Marshal(peersToPassOn())
			writeFrame(conn, fmt.Sprintf("PEER_LIST:%s", string(listBytes)))
			continue
		}

		if strings.HasPrefix(msg, "TX_BROADCAST:") {
			txPayload := strings.TrimPrefix(msg, "TX_BROADCAST:")
			var incomingTx Transaction
			if err := decodeTransferFromPeer([]byte(txPayload), &incomingTx); err != nil {
				flagMalformedIP(remoteIP)
				continue
			}
			// Only transfers that pass the full checks are stored and passed
			// on; a transfer we already hold is not relayed again.
			queueIncomingTransfer(incomingTx, who)
			continue
		}

		if strings.HasPrefix(msg, "BLOCK_BROADCAST:") {
			blockPayload := strings.TrimPrefix(msg, "BLOCK_BROADCAST:")
			var incomingBlock Block
			if err := decodeBlockFromPeer([]byte(blockPayload), &incomingBlock); err != nil {
				flagMalformedIP(remoteIP)
				continue
			}
			if !VerifyIncomingWireBlock(incomingBlock) {
				// Under the heartbeat rule this check is the same for every
				// node (the identifier must be the block's own and its
				// difficulty at least the minimum), so a block that fails it
				// is malformed, and counts against the sender.
				if IsHeartbeatHeight(incomingBlock.Index) {
					flagMalformedIP(remoteIP)
				}
				continue
			}
			if blockCarriesBadWork(incomingBlock) {
				// Checking a proof costs real time. A peer that makes us do it
				// for nothing is cut off before it can do so again.
				banPeer(remoteIP, "sent a block with invalid proof of work")
				return
			}
			// A node that sends a block this one does not hold may be asked for
			// the rest of its chain down this connection (see chain_ask.go).
			noteBlockSender(conn, remoteIP, incomingBlock)
			// If it came without the block it stands on, the sender is asked
			// for that one down this connection (see askForMissingParent).
			askForMissingParent(conn, who, incomingBlock)
			go processWireBlockFrom(incomingBlock, who)
			continue
		}

	}
}

// A MESSAGE ON THE WIRE
//
// Every message between nodes is one frame: four bytes giving the length of
// the payload, 32 bytes of signature over the payload (see
// getNetworkAuthSecret), and the payload, which is a word, a colon, and what
// the word is about ("BLOCK_BROADCAST:" and a block, for example).

// frameTooLarge is the error for a frame whose stated length is over the
// limit. Whatever sent it is almost never a CVN node.
type frameTooLarge struct {
	header [4]byte
	length uint32
}

func (e frameTooLarge) Error() string {
	return fmt.Sprintf("a frame of %d bytes is over the limit", e.length)
}

// looksLike guesses what sent the four bytes that were read as a length.
func (e frameTooLarge) looksLike() string {
	switch first := string(e.header[:]); {
	case first == "GET " || first == "POST" || first == "HEAD" || first == "PUT " || first == "OPTI" || first == "CONN":
		return "an HTTP request"
	case e.header[0] == 0x16 && e.header[1] == 0x03:
		return "a TLS handshake"
	case first[:3] == "SSH":
		return "an SSH client"
	}
	return "unknown"
}

// readFrame takes one frame off a connection. It checks the length against
// the limit and nothing else: whether the signature is good is for the
// caller to decide, with VerifyPayloadHMAC.
func readFrame(conn net.Conn) (payload, signature []byte, err error) {
	payload, signature, _, err = readFrameWithin(conn, nil)
	return payload, signature, err
}

// readSmallFrame is readFrame where the answer expected is always short. A
// longer one is taken off the connection without being kept, and is an
// error.
func readSmallFrame(conn net.Conn) (payload, signature []byte, err error) {
	payload, signature, _, err = readFrameWithin(conn, &frameRoom{most: smallAnswerBytes})
	return payload, signature, err
}

// readFrameWithin is readFrame for a connection that stays open and may be
// sent large messages by a stranger. A message over frameCountedOverBytes
// takes room from `room` as its bytes arrive; `held` is the room it took,
// which the caller gives back when it has done with the message. If the
// room runs out the message is taken off the connection without being kept
// and errNoRoomForFrame is returned: the next message can be read as usual.
// With no room given, every message is read.
func readFrameWithin(conn net.Conn, room roomTaker) (payload, signature []byte, held int64, err error) {
	var header [4]byte
	if _, err = io.ReadFull(conn, header[:]); err != nil {
		return nil, nil, 0, err
	}
	length := binary.BigEndian.Uint32(header[:])
	if length > MaxPayloadFrameSize {
		return nil, nil, 0, frameTooLarge{header: header, length: length}
	}
	signature = make([]byte, 32)
	if _, err = io.ReadFull(conn, signature); err != nil {
		return nil, nil, 0, err
	}
	if room != nil && length > frameCountedOverBytes {
		payload, held, err = readLargePayload(conn, room, int(length))
		if err != nil {
			return nil, nil, 0, err
		}
		return payload, signature, held, nil
	}
	// The space for the payload grows with what arrives, instead of being
	// set aside in full on the word of the first four bytes: a stranger who
	// states the largest size and then sends nothing holds almost nothing.
	payload, err = io.ReadAll(io.LimitReader(conn, int64(length)))
	if err == nil && len(payload) != int(length) {
		err = io.ErrUnexpectedEOF
	}
	if err != nil {
		return nil, nil, 0, err
	}
	return payload, signature, 0, nil
}

// readLargePayload reads a large message's payload a piece at a time, taking
// room for each piece once it has arrived. Room is never held on the word of
// the first four bytes: a stranger who states the largest size and then
// sends nothing, or sends slowly, holds only what it has sent. On any error
// the room taken is given back.
func readLargePayload(conn net.Conn, room roomTaker, length int) (payload []byte, held int64, err error) {
	piece := make([]byte, frameReadPieceBytes)
	for len(payload) < length {
		want := length - len(payload)
		if want > len(piece) {
			want = len(piece)
		}
		n, readErr := conn.Read(piece[:want])
		if n > 0 {
			if !room.take(int64(n)) {
				room.give(held)
				if _, err = io.CopyN(io.Discard, conn, int64(length-len(payload)-n)); err != nil {
					return nil, 0, err
				}
				return nil, 0, errNoRoomForFrame
			}
			held += int64(n)
			payload = append(payload, piece[:n]...)
		}
		if readErr != nil && len(payload) < length {
			room.give(held)
			if readErr == io.EOF {
				readErr = io.ErrUnexpectedEOF
			}
			return nil, 0, readErr
		}
	}
	return payload, held, nil
}

// writeFrame sends one frame.
func writeFrame(w io.Writer, payload string) {
	payloadBytes := []byte(payload)
	if len(payloadBytes) > MaxPayloadFrameSize {
		// No node would read it: readFrame refuses anything larger, and
		// counts it against the sender. Nothing this program builds is
		// near the limit, so this is a fault here, not something to send.
		log.Printf("🚨 A message of %d bytes was not sent: the largest a node reads is %d.\n", len(payloadBytes), MaxPayloadFrameSize)
		return
	}
	signature := ComputePayloadHMAC(payloadBytes)
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(payloadBytes)))

	// One Write call per frame. A connection is written to from several
	// places at once (answers to pings, blocks, transfers), and three
	// separate writes could interleave two frames into nonsense.
	frame := make([]byte, 0, 4+len(signature)+len(payloadBytes))
	frame = append(frame, length[:]...)
	frame = append(frame, signature...)
	frame = append(frame, payloadBytes...)
	conn, isConn := w.(net.Conn)
	if isConn {
		// A node that stops reading must not be able to hang the sender.
		_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	}
	if _, err := w.Write(frame); err != nil && isConn {
		// Part of the frame may have gone. Connections stay open now, and
		// whatever was written next would be read as the rest of this frame:
		// nonsense, counted against this node as a malformed message. The
		// connection is closed, and whoever holds it opens another.
		conn.Close()
	}
}

func BroadcastNewBlock(b Block) {
	jsonBytes, err := json.Marshal(b)
	if err != nil {
		return
	}
	payload := fmt.Sprintf("BLOCK_BROADCAST:%s", string(jsonBytes))
	// A block is passed on once, however many parts of the program ask.
	if !rememberBlockPassedOn(b.Hash, payload) {
		return
	}
	// A large block is announced to the nodes that understand that, and
	// sent whole only to those that ask (see block_relay.go).
	announcement := ""
	if len(payload) > announceBlocksOverBytes {
		if short, err := json.Marshal(blockAnnouncement{Height: b.Index, Hash: b.Hash}); err == nil {
			announcement = "BLOCK_ANNOUNCE:" + string(short)
		}
	}
	sendToNetwork(payload, announcement)
}

func BroadcastNewTransaction(tx Transaction) {
	jsonBytes, err := json.Marshal(tx)
	if err != nil {
		return
	}
	payload := fmt.Sprintf("TX_BROADCAST:%s", string(jsonBytes))
	sendToNetwork(payload, "")
}

// sendToNetwork passes a block or a transfer on: down
// every connection already open, and to a few nodes with no open connection
// by calling them up. announcement, when not empty, is sent in place of the
// payload to the open connections whose other end understands it.
func sendToNetwork(payload, announcement string) {
	PeerMapMutex.RLock()
	var targets []string
	for peer := range ActivePeerMap {
		targets = append(targets, peer)
	}
	PeerMapMutex.RUnlock()
	if nodeIsPrivate() {
		// A private node calls the seeds and nobody else, so the seeds are
		// always among those it may call up afresh, heard from or not.
		for _, seed := range seedGossipAddresses() {
			listed := isOwnGossipAddress(seed)
			for _, target := range targets {
				listed = listed || target == seed
			}
			if !listed {
				targets = append(targets, seed)
			}
		}
	}

	localBypassIP := os.Getenv("CVN_BYPASS_SEED_IP")
	if localBypassIP == "" {
		localBypassIP = Params.WindowsSelfSkipHost
	}

	// Nodes with a connection open to us, or that we have one open to, get
	// it down that connection. Calling them up as well would only deliver it
	// twice (or time out against their firewall).
	reached := sendOverOpenConnections(payload, announcement)

	// Of the others, a fixed number are called up, chosen afresh each time.
	// Every node that takes the block does the same, so it still reaches
	// them all, and the work per node no longer grows with the network.
	mathrand.Shuffle(len(targets), func(a, b int) { targets[a], targets[b] = targets[b], targets[a] })
	called := 0
	for _, address := range targets {
		if localBypassIP != "" && strings.Contains(address, localBypassIP) && runtime.GOOS == "windows" {
			continue
		}
		if host, _, splitErr := net.SplitHostPort(address); splitErr == nil && reached[host] {
			continue
		}
		// A node this one may not call is passed over before the count, not
		// after. A private node used to count the eight it would call and
		// be refused each of them afterwards, so that its block went to
		// nobody when no connection was open (outside review, round 12,
		// finding 12).
		if !mayCall(address) {
			continue
		}
		// Nor one that is shut out for what it sent (see peer_standing.go).
		if host, _, splitErr := net.SplitHostPort(address); splitErr == nil && peerIsBanned(host) {
			continue
		}
		if called++; called > freshCallsPerMessage {
			break
		}
		// Counted with the other sends left to finish by themselves, so
		// that a test can wait for it before it puts the settings back.
		inBackground(func() { callAndSend(address, payload, announcement) })
	}
}

// freshCallFeatureWait is how long a node called up afresh is given to say
// that it understands announcements, before it is sent a large block whole.
const freshCallFeatureWait = time.Second

// callAndSend calls a node up and gives it a block or a transfer.
//
// A large block is not sent whole to a node that can ask for it. The caller
// says it understands announcements; a node of this version says the same
// back, is sent the announcement, and is handed the block if it asks, which
// it does only if it has not got the block another way. A node of an older
// version says nothing back, and after a moment is sent the whole block, as
// it always was. Large blocks used to be sent whole on every one of these
// calls, up to eight times by every node.
//
// After a block the call is kept for a moment, and the blocks below it are
// handed over if they are asked for (see answerBlockRequestsOn). The call
// used to end as soon as the block was sent. A node that did not hold the
// block's parent asked for it down this line and was asking nobody: a miner
// that came back from a cut called each seed with its newest block, and no
// seed could fetch the ones before it (seen on the development network, 30
// November 2026).
func callAndSend(address, payload, announcement string) {
	conn, err := dialPeer(address, 3*time.Second)
	if err != nil {
		return
	}
	defer conn.Close()
	if announcement == "" {
		writeFrame(conn, payload)
		if strings.HasPrefix(payload, "BLOCK_BROADCAST:") {
			answerBlockRequestsOn(conn, blockFetchPatience)
		}
		return
	}
	writeFrame(conn, "RELAY_FEATURES:"+relayFeatureAnnounce)
	_ = conn.SetReadDeadline(time.Now().Add(freshCallFeatureWait))
	answer, signature, err := readSmallFrame(conn)
	if err != nil || !VerifyPayloadHMAC(answer, signature) ||
		!strings.HasPrefix(string(answer), "RELAY_FEATURES:") || !strings.Contains(string(answer), relayFeatureAnnounce) {
		writeFrame(conn, payload)
		answerBlockRequestsOn(conn, blockFetchPatience)
		return
	}
	writeFrame(conn, announcement)
	// The other node may ask at once, or only after waiting on someone it
	// asked first. The call is kept for as long as that can take.
	answerBlockRequestsOn(conn, 3*blockFetchPatience)
}

// answerBlockRequestsOn keeps a call this node made open for a moment and
// hands over the blocks asked for down it: the block that was announced,
// and the blocks below the one that was sent, a block at a time, for a node
// that is missing them (see askForMissingParent at the other end).
//
// The first request is waited for as long as the caller says. Each request
// answered earns the wait for one block more, and nothing else earns any
// time, so a far end that only talks cannot hold the call open. No more
// blocks are handed over than a gap is mended this way, each is one that
// handleBlockRequest would hand to anyone who asked, and none is handed
// over twice: a far end that asks for a block it has just been sent is not
// mending a gap, and the call ends.
func answerBlockRequestsOn(conn net.Conn, firstWait time.Duration) {
	until := time.Now().Add(firstWait)
	asked := make(map[string]bool)
	for answered := 0; answered <= missingParentWalk; {
		_ = conn.SetReadDeadline(until)
		request, signature, err := readSmallFrame(conn)
		if err != nil || !VerifyPayloadHMAC(request, signature) {
			return
		}
		if msg := string(request); strings.HasPrefix(msg, "BLOCK_REQUEST:") {
			body := strings.TrimPrefix(msg, "BLOCK_REQUEST:")
			var wanted blockAnnouncement
			if json.Unmarshal([]byte(body), &wanted) != nil || asked[wanted.Hash] {
				return
			}
			asked[wanted.Hash] = true
			if !handleBlockRequest(conn, body) {
				// Asked for a block this node does not hand over. That is
				// not the mending of a gap, and it earns no time: the call
				// ends. It used to earn four seconds like a request that
				// was answered, so a far end could hold a call open for
				// over a minute by asking for blocks that do not exist
				// (outside review, round 13, finding 10).
				return
			}
			answered++
			until = time.Now().Add(blockFetchPatience)
		}
	}
}

func loadStaticMeshSeeds() []string {
	staticMeshSeeds := seedGossipAddresses()

	configFileBytes, err := os.ReadFile("miner_config.json")
	if err == nil {
		var parsedConfig map[string]interface{}
		if json.Unmarshal(configFileBytes, &parsedConfig) == nil {
			if seedInterface, exists := parsedConfig["static_mesh_seeds"]; exists {
				if sliceArray, ok := seedInterface.([]interface{}); ok && len(sliceArray) > 0 {
					var parsedSeeds []string
					for _, val := range sliceArray {
						if strSeed, ok := val.(string); ok && strSeed != "" {
							parsedSeeds = append(parsedSeeds, strings.TrimSpace(strSeed))
						}
					}
					if len(parsedSeeds) > 0 {
						staticMeshSeeds = parsedSeeds
					}
				}
			}
		}
	}
	return staticMeshSeeds
}

// runPeerDiscovery keeps the list of other nodes fresh. Every fifteen
// seconds it asks the seeds, and the nodes remembered from earlier runs, which
// nodes they know of, and it forgets any node not heard from for a minute and
// a half.
func runPeerDiscovery() {
	for {
		for _, address := range seedsAndCachedPeers() {
			go askForPeers(address)
		}
		time.Sleep(15 * time.Second)
		PeerMapMutex.Lock()
		for peer, lastSeen := range ActivePeerMap {
			if time.Since(lastSeen) > (90 * time.Second) {
				delete(ActivePeerMap, peer)
				log.Printf("🔌 [NETWORK] Nothing heard from %s for 90 seconds; no longer sending to it until it is heard from again.\n", peer)
			}
		}
		PeerMapMutex.Unlock()
	}
}

// askPeer calls one node, says hello and reads the list it answers with. It
// reports the list, and whether the node answered with one signed for this
// network.
func askPeer(address string) (listed []string, answered bool) {
	// Not a node that is shut out for what it sent (see peer_standing.go).
	if host, _, splitErr := net.SplitHostPort(address); splitErr == nil && peerIsBanned(host) {
		return nil, false
	}
	conn, err := dialPeer(address, 2*time.Second)
	if err != nil {
		return nil, false
	}
	defer conn.Close()
	writeFrame(conn, peerPing())
	_ = conn.SetReadDeadline(time.Now().Add(4 * time.Second))
	payload, signature, err := readSmallFrame(conn)
	if err != nil {
		return nil, false
	}
	response := string(payload)
	if !strings.HasPrefix(response, "PEER_LIST:") {
		return nil, false
	}
	// A node that answered with a correctly signed list is alive, so it is
	// listed now. Until this was added a node only learned of another when
	// that one pinged it, and for up to fifteen seconds after starting its
	// blocks were sent to nobody. A list that is not signed for this network
	// is not read at all.
	if !VerifyPayloadHMAC(payload, signature) {
		return nil, false
	}
	noteHeardFrom(address)
	noteAnswerFrom(address)
	listed, err = decodePeerList([]byte(strings.TrimPrefix(response, "PEER_LIST:")))
	if err != nil {
		return nil, true
	}
	// It answered a call, so it accepts connections and may be passed on to
	// others, unless it is a private node that happened to be within reach.
	if listAsksNotToBeListed(listed) {
		forgetPeerAnswered(address)
	} else {
		notePeerAnswered(address)
	}
	return listed, true
}

// askForPeers asks one node which nodes it knows of, and says hello to each
// of those this node has not met.
func askForPeers(address string) {
	listed, answered := askPeer(address)
	if !answered {
		return
	}
	greeted := make(map[string]bool)
	for _, entry := range listed {
		if len(greeted) >= peerListDialsAtMost {
			break
		}
		// Only an address at the network's own port is greeted, and each is
		// written one way (see listedPeerAddress).
		other, wellFormed := listedPeerAddress(entry)
		if !wellFormed || greeted[other] || strings.HasPrefix(other, "127.0.0.1") || isOwnGossipAddress(other) {
			continue
		}
		PeerMapMutex.RLock()
		_, met := ActivePeerMap[other]
		PeerMapMutex.RUnlock()
		if met {
			continue
		}
		greeted[other] = true
		// A ping is how the other node comes to list this one.
		go func(other string) {
			if hello, err := dialPeer(other, 2*time.Second); err == nil {
				writeFrame(hello, peerPing())
				hello.Close()
			}
		}(other)
	}
}
