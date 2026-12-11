package node

import (
	"encoding/json"
	"log"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// HOW A BLOCK TRAVELS
//
// A node passes a new block to the nodes it is in touch with, and each of
// them passes it on. Three things keep that cheap as a network grows.
//
// Connections that are already open are used. A node keeps a few
// connections open to other nodes (relay_uplink.go) and other nodes keep
// some open to it. A block goes down every one of them, in whichever
// direction it was opened. Only a handful of nodes that are not connected
// either way are also called up afresh, so that an older node, or one this
// node has only just heard of, is not left out. The number called is fixed;
// it does not grow with the network.
//
// A large block is announced first. A block of ordinary size is simply sent:
// it is smaller than the conversation about it would be. A block near the
// size limit is 300,000 bytes, and a node connected to ten others would be
// sent it ten times. So for a large block a node sends two lines, its height
// and its identifier, and sends the block itself only to those that ask.
// A node asks the first that told it, and asks another if nothing has come
// after a moment. Only a node that has said it understands announcements is
// sent one; any other is sent the block as before, so nodes running older
// versions miss nothing.
//
// A block is passed on once. The same block used to leave a node twice.
//
// None of this is a rule of the chain: it decides how a block reaches a
// node, not whether the block is valid.

const (
	// announceBlocksOverBytes is the size above which a block is announced
	// and fetched. Below it the block itself is sent.
	announceBlocksOverBytes = 16 * 1024
	// blockFetchPatience is how long a node waits for a block it asked for
	// before asking someone else who announced it. A full block of 300,000
	// bytes over a connection that has been idle takes about six trips there
	// and back; between Australia and Europe that is a little over two
	// seconds. At two seconds a far-away node asked a second and a third
	// node for a block that was already on its way, and each sent a whole
	// copy. The wait only comes into play when the first node asked does not
	// deliver, so a longer one does not slow a block down otherwise.
	blockFetchPatience = 4 * time.Second
	// recentBlocksKept is how many blocks last passed on are kept ready to
	// hand to a node that asks.
	recentBlocksKept = 32
	// freshCallsPerMessage is how many nodes with no open connection either
	// way are called up for each block or transfer.
	freshCallsPerMessage = 8
	// relayFeatureAnnounce is what a node says to tell the other end that it
	// understands announcements.
	relayFeatureAnnounce = "announce"
)

// blockAnnouncement is what is sent in place of a large block.
type blockAnnouncement struct {
	Height int64  `json:"height"`
	Hash   string `json:"hash"`
}

var blockRelay = struct {
	sync.Mutex
	recent      map[string]string // identifier -> the block as it is sent
	recentOrder []string
	uplinks     map[net.Conn]string // connections this node opened -> the other end's address
	announces   map[net.Conn]bool   // connections whose other end understands announcements
	identities  map[net.Conn]string // connections -> the name the node at the other end gave itself
	fetching    map[string]*blockFetch
	// address -> the winning block last sent back to it (see sendWinnerBack).
	wonAgainst map[string]string
	// How many blocks are waiting for each parent to come, and how many in
	// all (see placeAfterItsParent).
	kept      map[string]int
	keptInAll int
}{
	recent:     make(map[string]string),
	uplinks:    make(map[net.Conn]string),
	announces:  make(map[net.Conn]bool),
	identities: make(map[net.Conn]string),
	fetching:   make(map[string]*blockFetch),
}

// blockFetch is what is known about one block that was announced and asked
// for: when it was last asked for, and which other nodes have announced it
// since and can be asked next.
type blockFetch struct {
	began     time.Time // when it was first asked for
	lastAsked time.Time
	arrived   time.Time // when a copy of the block came in; zero until then
	first     string    // the address whose announcement began it
	// The addresses that have announced it, each with the connection it
	// last announced it down.
	heard map[string]net.Conn
	// The addresses that have been given their one further request, down
	// another connection (see followAnnouncedBlock).
	again     map[string]bool
	waiting   []blockAnnouncer
	following bool // a goroutine is waiting to ask the next one
}

type blockAnnouncer struct {
	conn net.Conn
	from string
}

const (
	// blockFetchesKept is how many announced blocks are followed at once.
	blockFetchesKept = 256
	// blockFetchesPerAddress is how many of those one address may have
	// begun. Announcing a block that does not exist costs nothing, so one
	// address must not be able to fill the table.
	blockFetchesPerAddress = 8
	// blockAnnouncersKept is how many nodes are remembered, for one block,
	// as able to supply it.
	blockAnnouncersKept = 16
	// blockFetchKept is how long an announced block is followed.
	blockFetchKept = 30 * time.Second
	// winnersSentBackKept is how many addresses are remembered as having
	// been sent the winning block (see sendWinnerBack). Past it the memory
	// is begun afresh.
	winnersSentBackKept = 1024
)

// rememberBlockPassedOn keeps a block ready for nodes that ask for it. It
// reports whether this is the first time the block is being passed on.
func rememberBlockPassedOn(hash, payload string) (first bool) {
	blockRelay.Lock()
	defer blockRelay.Unlock()
	if _, already := blockRelay.recent[hash]; already {
		return false
	}
	blockRelay.recent[hash] = payload
	blockRelay.recentOrder = append(blockRelay.recentOrder, hash)
	if len(blockRelay.recentOrder) > recentBlocksKept {
		delete(blockRelay.recent, blockRelay.recentOrder[0])
		blockRelay.recentOrder = blockRelay.recentOrder[1:]
	}
	return true
}

func recentBlockPayload(hash string) (string, bool) {
	blockRelay.Lock()
	defer blockRelay.Unlock()
	payload, kept := blockRelay.recent[hash]
	return payload, kept
}

func registerUplinkConnection(conn net.Conn, host string) {
	blockRelay.Lock()
	blockRelay.uplinks[conn] = host
	blockRelay.Unlock()
}

// forgetRelayConnection is called when a connection of either kind closes.
func forgetRelayConnection(conn net.Conn) {
	blockRelay.Lock()
	delete(blockRelay.uplinks, conn)
	delete(blockRelay.announces, conn)
	delete(blockRelay.identities, conn)
	blockRelay.Unlock()
	forgetWireConnection(conn)
}

// noteConnectionAnnounces records that the other end of a connection said
// it understands announcements. It reports whether that is news.
func noteConnectionAnnounces(conn net.Conn) (news bool) {
	blockRelay.Lock()
	defer blockRelay.Unlock()
	news = !blockRelay.announces[conn]
	blockRelay.announces[conn] = true
	return news
}

// noteRelayIdentity records the name the node at the other end of a
// connection gave itself (a random name each node makes up when it starts).
func noteRelayIdentity(conn net.Conn, identity string) {
	if identity == "" || len(identity) > 64 {
		return
	}
	blockRelay.Lock()
	blockRelay.identities[conn] = identity
	blockRelay.Unlock()
}

// sendOverOpenConnections sends a block or transfer down every open
// connection, once to each node. Where announcement is not empty, the
// ends that understand announcements are sent that and the others the
// payload. It returns the addresses reached.
//
// Two connections are taken to be with one node only when they are with the
// same address and the far end gave the same name on both: that is this node
// and another having each opened a connection to the other. The address alone
// is not enough. Two nodes in one house, one office, or behind one address
// shared by a mobile carrier look alike from outside, and when the address
// alone was used each block went to only one of them.
func sendOverOpenConnections(payload, announcement string) map[string]bool {
	type open struct {
		conn net.Conn
		host string
	}
	var connections []open
	relaySubscribersMutex.RLock()
	for conn, host := range relaySubscribers {
		connections = append(connections, open{conn, host})
	}
	relaySubscribersMutex.RUnlock()

	reached := make(map[string]bool)
	blockRelay.Lock()
	for conn, host := range blockRelay.uplinks {
		connections = append(connections, open{conn, host})
	}
	messages := make([]string, len(connections))
	sent := make(map[string]bool)
	for i, connection := range connections {
		if identity := blockRelay.identities[connection.conn]; identity != "" {
			node := connection.host + "|" + identity
			if sent[node] {
				continue
			}
			sent[node] = true
		}
		reached[connection.host] = true
		messages[i] = payload
		if announcement != "" && blockRelay.announces[connection.conn] {
			messages[i] = announcement
		}
	}
	blockRelay.Unlock()

	for i, connection := range connections {
		// Nothing is sent to an address that is shut out. Its connection
		// is closed when it next speaks; until then it used to be sent
		// every block and transfer all the same.
		if messages[i] != "" && !peerIsBanned(connection.host) {
			// Counted with the other sends left to finish by themselves, so
			// that a test can wait for it before it puts the settings back.
			conn, message := connection.conn, messages[i]
			inBackground(func() { writeFrame(conn, message) })
		}
	}
	return reached
}

// haveBlock reports whether this node already holds the block announced.
func haveBlock(announced blockAnnouncement) bool {
	if _, kept := recentBlockPayload(announced.Hash); kept {
		return true
	}
	return GetBlockByHeightFromDB(announced.Height).Hash == announced.Hash
}

// handleBlockAnnouncement answers "I have block H" from the other end of a
// connection. If the block is not held here it is asked for: from this
// connection now, when nobody has been asked yet, and otherwise from this one
// in its turn if the block still has not come.
//
// Each address is asked once for a block, and those that announced it are
// asked in the order they did. When the turns were drawn for instead, a node
// that announced a block over and over and never sent it held nearly every
// turn, and the node that would have sent it was never asked.
func handleBlockAnnouncement(conn net.Conn, from, body string) {
	var announced blockAnnouncement
	if json.Unmarshal([]byte(body), &announced) != nil || announced.Height <= 0 || !isLowerHex(announced.Hash, 64) {
		return
	}
	followAnnouncedBlock(conn, from, announced)
}

// askForMissingParent deals with a block that came down a connection when
// this node does not hold the block it stands on. Whoever sent the child
// has the parent, so the parent is asked for down the same connection, as
// if it had been announced there. The child is then kept until the parent is
// in place (see placeAfterItsParent), and a parent that comes without its
// own parent is dealt with the same way, a block at a time, back to a block
// this node holds.
//
// Without this, a block that was missed could only be downloaded from a
// node that accepts connections. A private miner, and any miner behind a
// router that lets nothing in, accepts none: if the seeds missed one of its
// blocks, every later block of its arrived without a parent and could not
// be placed, and nobody could fetch what was missing.
//
// It asks only for a parent above this node's own newest block and within
// missingParentWalk of it. A block from another branch, or from further
// ahead, is left to the comparison of chains, which can ask the sender for
// its blocks down the same connection (see chain_ask.go). The same limits
// hold as for any announced block (see followAnnouncedBlock).
func askForMissingParent(conn net.Conn, from string, block Block) {
	height, _ := latestTipID()
	if block.Index < height+2 || block.Index > height+1+missingParentWalk || !isLowerHex(block.PrevHash, 64) {
		return
	}
	followAnnouncedBlock(conn, from, blockAnnouncement{Height: block.Index - 1, Hash: block.PrevHash})
}

// followAnnouncedBlock is handleBlockAnnouncement once the announcement has
// been read.
func followAnnouncedBlock(conn net.Conn, from string, announced blockAnnouncement) {
	if haveBlock(announced) {
		return
	}
	// A seed, and an address that has delivered a block to this node in the
	// last day, are asked before the others (worked out before the lock).
	preferred := peerHasGoodRecord(from) || isSeedKey(from)
	blockRelay.Lock()
	fetch := blockRelay.fetching[announced.Hash]
	if fetch != nil && fetch.arrived.IsZero() && time.Since(fetch.lastAsked) > blockFetchKept {
		// Asked for long ago, and it never came. It is followed no longer,
		// so this is a block nobody has announced. (Such an entry used to
		// stay until some other new block was announced, and until then the
		// node that had been asked was not asked again.)
		delete(blockRelay.fetching, announced.Hash)
		fetch = nil
	}
	if fetch != nil {
		// Those who announce a block are written down also while a copy of
		// it is being looked at: if the copy proves no good they are asked
		// in their turn (see announcedBlockWasNoGood). Nobody is asked while
		// the copy is looked at.
		{
			line, heard := fetch.heard[from]
			switch {
			case !heard && preferred:
				// It goes to the front, and when the list is full the last
				// one on it gives way. Sixteen addresses that announced a
				// block and never sent it used to fill the list, and the
				// honest node that came seventeenth was not asked at all,
				// for as long as others went on announcing (outside
				// review, round 13, finding 9).
				fetch.heard[from] = conn
				fetch.waiting = append([]blockAnnouncer{{conn, from}}, fetch.waiting...)
				if len(fetch.waiting) > blockAnnouncersKept {
					fetch.waiting = fetch.waiting[:blockAnnouncersKept]
				}
			case !heard && len(fetch.waiting) < blockAnnouncersKept:
				fetch.heard[from] = conn
				fetch.waiting = append(fetch.waiting, blockAnnouncer{conn, from})
			case heard && line != conn && !fetch.again[from]:
				// The same address, down another connection. The one it
				// was asked on may be closed: a miner back from a cut
				// called with a block and hung up, the request for the
				// block below went down that closed line, and when the
				// miner's own connection was open again the block could
				// not be asked for there, because its address had been
				// asked already (seen on the development network, 30
				// November 2026). So the address is asked once more, down
				// the newer connection, when the wait for the first request
				// has run out. It still holds one place among those waiting
				// to be asked, however many connections it uses.
				//
				// Once, and no more. Each request renews the time a block
				// is followed for, so an address that went on offering the
				// same block down one connection and then another would be
				// asked every few seconds and the block followed for good.
				if fetch.again == nil {
					fetch.again = make(map[string]bool)
				}
				fetch.again[from] = true
				fetch.heard[from] = conn
				placed := false
				for i := range fetch.waiting {
					if fetch.waiting[i].from == from {
						fetch.waiting[i].conn = conn
						placed = true
					}
				}
				if !placed && len(fetch.waiting) < blockAnnouncersKept {
					fetch.waiting = append(fetch.waiting, blockAnnouncer{conn, from})
				}
			}
			if fetch.arrived.IsZero() && len(fetch.waiting) > 0 && !fetch.following {
				fetch.following = true
				go askNextAnnouncer(announced)
			}
		}
		blockRelay.Unlock()
		return
	}
	// A block nobody has announced before. Old entries are cleared, and the
	// announcement is let pass if this address has begun its share already.
	//
	// Only blocks that have not come count against an address. The share is
	// there because announcing a block that does not exist costs nothing; a
	// block that came was real, and its sender did what it said. When those
	// counted too, a miner that found more than eight large blocks in half a
	// minute had the ninth passed over by every node it told.
	begun := make(map[string]int)
	for hash, other := range blockRelay.fetching {
		if time.Since(other.lastAsked) > blockFetchKept {
			delete(blockRelay.fetching, hash)
		} else if other.arrived.IsZero() {
			begun[other.first]++
		}
	}
	if begun[from] >= blockFetchesPerAddress {
		blockRelay.Unlock()
		return
	}
	if len(blockRelay.fetching) >= blockFetchesKept {
		// The table is full. A block that has come needs its place no longer
		// and gives it up first, the one that came longest ago. (Only blocks
		// that have not come count against an address. Were none of those
		// that came to give way, a table full of them would leave nobody to
		// take a place from, and a new block would be passed over.)
		done := ""
		for hash, other := range blockRelay.fetching {
			if !other.arrived.IsZero() && (done == "" || other.arrived.Before(blockRelay.fetching[done].arrived)) {
				done = hash
			}
		}
		if done != "" {
			delete(blockRelay.fetching, done)
		}
	}
	if len(blockRelay.fetching) >= blockFetchesKept {
		// The table is full. Thirty-two addresses, each announcing its eight
		// blocks that do not exist, used to fill it, and a real block
		// announced by an honest neighbour was then not asked for (review
		// round 7, new finding 3). So room is made at the cost of whoever
		// holds the most places: the oldest block begun by the address with
		// the most gives way. Addresses that fill the table lose places
		// to those that hardly use it, never the other way about.
		most := ""
		for address, places := range begun {
			if places > begun[most] || (places == begun[most] && address < most) {
				most = address
			}
		}
		// "More places than the announcer" was not enough: with the table
		// full of addresses holding one place each, a new address holding
		// none pushed one of them out, and that one might be the honest
		// neighbour whose block was on its way (the review of the round 7
		// fixes, finding 2). So the address that gives way must still hold
		// at least as many places afterwards as the one announcing now.
		// Between two that would end up level, the one already being
		// fetched from stays.
		if begun[most] < begun[from]+2 {
			blockRelay.Unlock()
			return
		}
		oldest := ""
		for hash, other := range blockRelay.fetching {
			if other.first == most && (oldest == "" || other.began.Before(blockRelay.fetching[oldest].began)) {
				oldest = hash
			}
		}
		delete(blockRelay.fetching, oldest)
	}
	now := time.Now()
	blockRelay.fetching[announced.Hash] = &blockFetch{began: now, lastAsked: now, first: from, heard: map[string]net.Conn{from: conn}}
	blockRelay.Unlock()
	askForAnnouncedBlock(blockAnnouncer{conn, from}, announced)
}

// noteAnnouncedBlockArrived records that a copy of a block has come in. If
// the block is one this node asked for after an announcement, it returns how
// long ago it was first asked for. From then on nobody else is asked for it,
// unless the copy proves no good (see announcedBlockWasNoGood): those still
// waiting to be asked are kept for that.
func noteAnnouncedBlockArrived(hash string) (sinceAsked time.Duration, asked bool) {
	blockRelay.Lock()
	defer blockRelay.Unlock()
	fetch := blockRelay.fetching[hash]
	if fetch == nil || !fetch.arrived.IsZero() {
		return 0, false
	}
	fetch.arrived = time.Now()
	return fetch.arrived.Sub(fetch.began), true
}

// announcedBlockWasNoGood is called when the copy of an announced block
// that came was checked and refused. A block is known by its identifier,
// and the identifier does not look at everything in a block: a copy changed
// where it does not look keeps the identifier and the proof and breaks a
// rule. Such a copy used to end the matter. The block stayed marked as
// arrived and those waiting to be asked had been dropped, and each of them
// had announced the block once and would not announce it again, so one
// neighbour sending a spoiled copy first kept a node from a good block until
// the next one was found (number 90 in the Rust port's PARITY.md; the second
// outside review of the Rust program, part 1, F-01).
//
// The block is marked as not yet come, and the next of those who announced
// it is asked, as if the one who sent the copy had sent nothing.
func announcedBlockWasNoGood(announced blockAnnouncement) {
	blockRelay.Lock()
	fetch := blockRelay.fetching[announced.Hash]
	if fetch == nil || fetch.arrived.IsZero() {
		blockRelay.Unlock()
		return
	}
	fetch.arrived = time.Time{}
	follow := len(fetch.waiting) > 0 && !fetch.following
	if follow {
		fetch.following = true
	}
	blockRelay.Unlock()
	if follow {
		go askNextAnnouncer(announced)
	}
}

// sendWinnerBack sends this node's newest block to whoever sent it a block
// that loses to it by the rule of rivals. The loser is dropped, and until
// this was added nothing more was said: a block is passed on only once, so
// a node that held the losing block went on holding it, and mining on it,
// until the next block was found (seen on the development network on 6
// December 2026, where a node sat on the losing block for 50 seconds).
//
// It goes down the connections open with that address, and nowhere else: a
// node that sent a block and hung up is told by the next block. An address
// is answered once for one winner, so that sending the same loser over and
// over earns nothing.
func sendWinnerBack(from string, winner Block) {
	if from == "" {
		return
	}
	raw, err := json.Marshal(winner)
	if err != nil {
		return
	}
	payload := "BLOCK_BROADCAST:" + string(raw)
	announcement := ""
	if len(payload) > announceBlocksOverBytes {
		if short, err := json.Marshal(blockAnnouncement{Height: winner.Index, Hash: winner.Hash}); err == nil {
			announcement = "BLOCK_ANNOUNCE:" + string(short)
		}
	}

	type open struct {
		conn net.Conn
		host string
	}
	var connections []open
	relaySubscribersMutex.RLock()
	for conn, host := range relaySubscribers {
		if limitKey(host) == from {
			connections = append(connections, open{conn, host})
		}
	}
	relaySubscribersMutex.RUnlock()

	blockRelay.Lock()
	if blockRelay.wonAgainst == nil || len(blockRelay.wonAgainst) >= winnersSentBackKept {
		blockRelay.wonAgainst = make(map[string]string)
	}
	if blockRelay.wonAgainst[from] == winner.Hash {
		blockRelay.Unlock()
		return
	}
	blockRelay.wonAgainst[from] = winner.Hash
	for conn, host := range blockRelay.uplinks {
		if limitKey(host) == from {
			connections = append(connections, open{conn, host})
		}
	}
	messages := make([]string, len(connections))
	sent := make(map[string]bool)
	for i, connection := range connections {
		// Two connections with one node carry it once (see
		// sendOverOpenConnections).
		if identity := blockRelay.identities[connection.conn]; identity != "" {
			if sent[connection.host+"|"+identity] {
				continue
			}
			sent[connection.host+"|"+identity] = true
		}
		messages[i] = payload
		if announcement != "" && blockRelay.announces[connection.conn] {
			messages[i] = announcement
		}
	}
	blockRelay.Unlock()
	for i, connection := range connections {
		if messages[i] != "" && !peerIsBanned(connection.host) {
			conn, message := connection.conn, messages[i]
			inBackground(func() { writeFrame(conn, message) })
		}
	}
}

func askForAnnouncedBlock(announcer blockAnnouncer, announced blockAnnouncement) {
	request, _ := json.Marshal(announced)
	log.Printf("📦 [RELAY] Block #%d was announced by %s; asking for it.\n", announced.Height, announcer.from)
	writeFrame(announcer.conn, "BLOCK_REQUEST:"+string(request))
}

// askNextAnnouncer waits out the patience allowed to whoever was asked last
// and, if the block has still not come, asks the next node that announced it.
// It ends when the block is here or nobody is left to ask.
func askNextAnnouncer(announced blockAnnouncement) {
	for {
		blockRelay.Lock()
		fetch := blockRelay.fetching[announced.Hash]
		if fetch == nil {
			blockRelay.Unlock()
			return
		}
		wait := blockFetchPatience - time.Since(fetch.lastAsked)
		blockRelay.Unlock()
		if wait > 0 {
			time.Sleep(wait)
		}
		held := haveBlock(announced)

		blockRelay.Lock()
		fetch = blockRelay.fetching[announced.Hash]
		if fetch == nil {
			blockRelay.Unlock()
			return
		}
		// A copy that has come in and is being checked is enough: asking
		// another node now would only bring a second copy of the same block.
		if held || !fetch.arrived.IsZero() || len(fetch.waiting) == 0 {
			fetch.following = false
			if held || fetch.arrived.IsZero() {
				fetch.waiting = nil
			}
			// (While a copy is being looked at, those waiting are kept:
			// see announcedBlockWasNoGood.)
			blockRelay.Unlock()
			return
		}
		if time.Since(fetch.lastAsked) < blockFetchPatience {
			blockRelay.Unlock()
			continue
		}
		next := fetch.waiting[0]
		fetch.waiting = fetch.waiting[1:]
		fetch.lastAsked = time.Now()
		blockRelay.Unlock()
		askForAnnouncedBlock(next, announced)
	}
}

// Transfers that arrive from other nodes are checked away from the
// connection they came in on. Checking one takes a little time, a transfer
// that spends 200 coins a good deal more, and blocks now arrive on the same
// connections. Were each transfer checked before the next message is read, a
// burst of transfers would hold up the block behind them, for seconds if the
// burst is large. So a transfer is put in a queue and the connection goes
// straight on to its next message. A transfer that finds the queue full is
// let go: whoever sent it still has it, and it reaches this node again in
// the block that carries it.
var (
	incomingTransfers     = make(chan transferFrom, 1024)
	incomingTransferStart sync.Once
)

// transferFrom is a transfer waiting to be checked, and the address it came
// from, which is held to it if the transfer is one no node would pass on
// (see holdSenderToTransfer).
type transferFrom struct {
	tx   Transaction
	from string
}

const incomingTransferCheckers = 2

func queueIncomingTransfer(tx Transaction, from string) {
	incomingTransferStart.Do(func() {
		for checker := 0; checker < incomingTransferCheckers; checker++ {
			go func() {
				for waiting := range incomingTransfers {
					// Only transfers that pass the full checks are stored
					// and passed on; one already held is not passed on again.
					if err := AdmitTransactionToMempool(waiting.tx); err == nil {
						BroadcastNewTransaction(waiting.tx)
					} else {
						holdSenderToTransfer(waiting.from, waiting.tx, err)
					}
				}
			}()
		}
	})
	select {
	case incomingTransfers <- transferFrom{tx: tx, from: from}:
	default:
	}
}

// placeAfterItsParent deals with a block that has overtaken its parent. A
// large block is announced and then fetched, which takes one exchange longer
// than a small block that is simply sent. So when a small block follows a
// large one closely, the small one can arrive first. It cannot be placed
// without its parent, and treating that as having fallen behind would start
// a comparison of whole chains for nothing.
//
// If the block's parent is one this node asked for a moment ago, the block
// is kept until the parent is in place, or until the wait for the parent
// has run out, and is then placed in the ordinary way. It reports whether it
// took the block.
func placeAfterItsParent(block Block) bool {
	return placeAfterItsParentFrom(block, "")
}

// placeAfterItsParentFrom is placeAfterItsParent for a block whose sender is
// known (see processWireBlockFrom).
func placeAfterItsParentFrom(block Block, from string) bool {
	blockRelay.Lock()
	fetch, pending := blockRelay.fetching[block.PrevHash]
	var asked time.Time
	if pending {
		asked = fetch.lastAsked
	}
	blockRelay.Unlock()
	until := asked.Add(2 * blockFetchPatience)
	// The wait is for the parent to be held, not for it to be the newest
	// block. A rival of the newest block has a parent that is held and is not
	// the newest, and it used to be kept waiting here for nothing, for up to
	// twice the wait, when that parent had been fetched a moment before.
	parentIsHeld := func() bool {
		height, tip := latestTipID()
		return tip == block.PrevHash || height >= block.Index
	}
	if !pending || time.Now().After(until) || parentIsHeld() {
		return false
	}
	// Only so many blocks are kept waiting: two for one parent, which is a
	// block and its rival, and a fixed number in all. A block that is kept is
	// held in memory after the room its message took has been given back,
	// and a stranger could send any number of them, each naming the same
	// parent that never came (outside review, round 12, finding 2). One that
	// finds no place is dealt with at once, like any block without its parent.
	blockRelay.Lock()
	if blockRelay.kept == nil {
		blockRelay.kept = make(map[string]int)
	}
	if blockRelay.kept[block.PrevHash] >= childrenKeptPerParent || blockRelay.keptInAll >= childrenKeptInAll {
		blockRelay.Unlock()
		return false
	}
	blockRelay.kept[block.PrevHash]++
	blockRelay.keptInAll++
	blockRelay.Unlock()
	// Counted with the other work left to finish by itself, so that a test
	// can wait for it before it puts the chain away.
	inBackground(func() {
		for time.Now().Before(until) && !parentIsHeld() {
			time.Sleep(25 * time.Millisecond)
		}
		blockRelay.Lock()
		if blockRelay.kept[block.PrevHash] > 1 {
			blockRelay.kept[block.PrevHash]--
		} else {
			delete(blockRelay.kept, block.PrevHash)
		}
		if blockRelay.keptInAll > 0 {
			blockRelay.keptInAll--
		}
		blockRelay.Unlock()
		placeWireBlock(block, from)
	})
	return true
}

// missingParentReach is how far back in its own chain a node hands a block
// over when asked for it by its identifier (handleBlockRequest). It is the
// number of its own blocks a node may be asked to replace.
const missingParentReach = 100

// missingParentWalk is how far above its own newest block a node mends a gap
// by asking for parents one at a time (askForMissingParent). It is kept
// short. Each parent is one message there and one back, and both ends hold
// every address to an allowance of messages: on a fast line a walk of more
// than fifty blocks ran through the allowance, the next parent was dropped
// unread, and the gap was never closed (outside review, round 12, finding
// 3). A longer gap is closed the way a node catches up, in whole batches
// (see chain_ask.go).
const missingParentWalk = 16

const (
	// childrenKeptPerParent is how many blocks are kept waiting for one
	// parent to come (see placeAfterItsParent).
	childrenKeptPerParent = 2
	// childrenKeptInAll is how many are kept waiting at once, whatever
	// their parents. Each is at most one block of the largest size.
	childrenKeptInAll = 64
)

// handleBlockRequest answers "send me block H" with the block, if it is one
// of those this node passed on lately, or one of the newest blocks of its own
// chain. The second is for a node that missed a block and has no other way
// to get it: a miner that accepts no connections cannot be downloaded from,
// but it can be asked down the connection it opened (askForMissingParent).
// What is handed over is one block of the chain per request, named by both
// its height and its identifier, and requests are held to the same allowance
// as every other message.
func handleBlockRequest(conn net.Conn, body string) (handedOver bool) {
	var wanted blockAnnouncement
	if json.Unmarshal([]byte(body), &wanted) != nil || !isLowerHex(wanted.Hash, 64) {
		return false
	}
	if payload, kept := recentBlockPayload(wanted.Hash); kept {
		writeFrame(conn, payload)
		return true
	}
	// Not while this node is changing its own chain. What it holds at that
	// moment is half one chain and half another, and a block of a branch it
	// is about to give up again was handed over as one of its own (outside
	// review, round 12, finding 11). The chain is held still for the read.
	if atomic.LoadInt32(&IsSyncingActive) == 1 {
		return false
	}
	var block Block
	StateMutex.RLock()
	height, _ := latestTipID()
	if atomic.LoadInt32(&IsSyncingActive) == 0 && wanted.Height >= 1 && wanted.Height <= height && wanted.Height >= height-missingParentReach {
		block = GetBlockByHeightFromDB(wanted.Height)
	}
	StateMutex.RUnlock()
	if block.Hash == "" || block.Hash != wanted.Hash {
		return false
	}
	encoded, err := json.Marshal(block)
	if err != nil {
		return false
	}
	writeFrame(conn, "BLOCK_BROADCAST:"+string(encoded))
	return true
}

// announceTipDown tells the other end of a connection which block this node
// has on top.
func announceTipDown(conn net.Conn) {
	height, hash := latestTipID()
	if height <= 0 || !isLowerHex(hash, 64) {
		return
	}
	if short, err := json.Marshal(blockAnnouncement{Height: height, Hash: hash}); err == nil {
		writeFrame(conn, "BLOCK_ANNOUNCE:"+string(short))
	}
}
