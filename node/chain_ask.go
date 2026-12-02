package node

import (
	"encoding/json"
	"math/big"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// QUESTIONS DOWN AN OPEN CONNECTION
//
// A node catches up, and changes to a better branch, by downloading blocks
// from another node (sync_pass.go). It used to do that in one way only: by
// calling the other node's download port. A private miner opens no port, and
// neither does any miner behind a router that lets nothing in. So a block of
// theirs that the seeds missed could only be mended while it stood directly
// on a seed's newest block. If a seed held a rival of that block, or was a
// long way behind, or was changing its chain at the moment the block came,
// nothing could fetch what was missing: the seed stayed where it was, and the
// miner went on building a branch nobody else would ever hold (outside
// review, round 12, findings 1, 3 and 4).
//
// The miner cannot be called, but it has a connection open to the seed, which
// it opened itself. So the same three questions a pass asks over the download
// port can now be put down that connection:
//
//	CHAIN_ASK:<number>:tip              how high is your chain, and how much work?
//	CHAIN_ASK:<number>:hash:<height>    which block do you hold at this height?
//	CHAIN_ASK:<number>:blocks:<height>  send me blocks from this height on
//
// and each is answered with CHAIN_ANSWER:<number>: and the answer.
//
// A node answers these down a connection it opened itself, and down no
// other. That is all the purpose needs: the miner opened the connection,
// and the seed at the far end asks. It also means that nobody who merely
// connects to a node can have it read its chain out, half a megabyte at a
// time. A node that will answer says so when it opens the connection
// ("ask", beside "announce"); a node of an older version does not say so
// and is never asked.
//
// Nothing else changes. A node that sent a block this one did not hold is
// remembered as one that may be asked this way, and is offered to the pass as
// the last kind of source, after the seeds, the nodes that have delivered
// before, and the nodes that can be called. The pass treats what comes back
// exactly as it treats blocks from the download port: it measures the work
// before it gives up a block of its own, checks every block in full, and sets
// aside a source that claimed a better chain and did not deliver one.
//
// None of this is a rule of the chain.

const (
	// relayFeatureAsk is what a node says to tell the other end that it
	// answers these questions.
	relayFeatureAsk = "ask"
	// relayFeaturesSaid is everything this node says it understands.
	relayFeaturesSaid = relayFeatureAnnounce + "," + relayFeatureAsk

	// wireSourcePrefix begins the name of a source that is asked down an
	// open connection, in place of the "http://" of one that is called.
	wireSourcePrefix = "wire://"
	// wireSourcesKept is how many such sources are remembered at once.
	wireSourcesKept = 8
	// wireAnswerWait is how long a short answer is waited for.
	wireAnswerWait = 4 * time.Second
	// wireBlocksAnswerBytes is about how long an answer full of blocks may
	// be, as it is sent; at least one block is always sent. It is kept well
	// under what one message may hold. A message must be written within
	// five seconds, and at a megabyte and a half a miner on a slow home line
	// could not send its answer at all (review of the round 12 mends).
	wireBlocksAnswerBytes = 512 * 1024
	// wireQuestionBytes is the longest question that is read.
	wireQuestionBytes = 64
	// wireBusy is the answer of a node that is changing its own chain, or
	// has its hands full, and wireLost is what a waiting question is told
	// when its answer came and found no room here. Neither says anything
	// about the chain of the node that was asked.
	wireBusy = "busy"
	wireLost = "lost"
	// wireBlocksAtOnce is how many answers full of blocks a node builds and
	// sends at one time, over all its connections. One more is told "busy".
	wireBlocksAtOnce = 2
	// wireBlocksEvery is the least time between two answers full of blocks
	// down one connection.
	wireBlocksEvery = 250 * time.Millisecond
)

type chainAsk struct {
	conn   net.Conn
	answer chan string
}

type chainAskTable struct {
	sync.Mutex
	next       uint64
	waiting    map[uint64]*chainAsk
	answers    map[net.Conn]bool      // connections whose other end answers questions
	sources    map[string]net.Conn    // a source's name -> the connection it is asked down
	order      []string               // the names, oldest first
	lastBlocks map[net.Conn]time.Time // when blocks were last sent down a connection
	tried      map[string]time.Time   // a source's name -> when a pass last chose it
	unanswered map[string]bool        // sources that gave no answer since a pass last chose them
}

var chainAsks = chainAskTable{
	waiting:    make(map[uint64]*chainAsk),
	answers:    make(map[net.Conn]bool),
	sources:    make(map[string]net.Conn),
	lastBlocks: make(map[net.Conn]time.Time),
	tried:      make(map[string]time.Time),
	unanswered: make(map[string]bool),
}

// wireBlocksPlaces holds the places for answers full of blocks.
var wireBlocksPlaces = make(chan struct{}, wireBlocksAtOnce)

// noteConnectionAnswersQuestions records that the other end of a connection
// said it answers questions about its chain.
func noteConnectionAnswersQuestions(conn net.Conn) {
	chainAsks.Lock()
	chainAsks.answers[conn] = true
	chainAsks.Unlock()
}

// wireSourceName is the name of the source that is the node at a host, asked
// down an open connection.
func wireSourceName(host string) string {
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return wireSourcePrefix + host
}

func isWireSource(source string) bool { return strings.HasPrefix(source, wireSourcePrefix) }

// wireSourceHost is the address in such a source's name, as the limits on
// an address are kept by.
func wireSourceHost(source string) string {
	return strings.Trim(strings.TrimPrefix(source, wireSourcePrefix), "[]")
}

// answerAwaitedOn reports whether this node has put a question down a
// connection and is waiting for the answer.
func answerAwaitedOn(conn net.Conn) bool {
	chainAsks.Lock()
	defer chainAsks.Unlock()
	for _, ask := range chainAsks.waiting {
		if ask.conn == conn {
			return true
		}
	}
	return false
}

// noteBlockSender is told of every block that comes down a connection. If
// this node did not hold the block, and the other end answers questions, the
// other end becomes a source a pass may ask: it holds something this node
// does not. The seeds are left out; they are asked first in any case, over
// their own port.
func noteBlockSender(conn net.Conn, host string, block Block) {
	if host == "" || isSeedHost(host) {
		return
	}
	chainAsks.Lock()
	answers := chainAsks.answers[conn]
	chainAsks.Unlock()
	// "Did not hold" means: it is not the block of this node's chain at that
	// height. A block this node passed on once and has since given up for
	// another is not held.
	if !answers || GetBlockByHeightFromDB(block.Index).Hash == block.Hash {
		return
	}
	// The source is known by the name the limits on its address are kept by
	// (see limitKey), so that one set aside for claiming a chain it did not
	// deliver cannot come back as another by taking the next IPv6 address.
	name := wireSourceName(limitKey(host))
	hasRecord := peerHasGoodRecord(host)
	chainAsks.Lock()
	defer chainAsks.Unlock()
	if !chainAsks.answers[conn] {
		return // the connection closed meanwhile
	}
	if _, known := chainAsks.sources[name]; known {
		chainAsks.forgetNameLocked(name)
	}
	for len(chainAsks.order) >= wireSourcesKept {
		// Who makes way: the one kept longest among those without a good
		// record. One with a good record makes way only for another that
		// has one. The oldest of all used to make way for anybody, and a
		// block costs nothing to send when it need not stand on this
		// node's newest block: eight of them from eight addresses put out
		// the miner that had the real chain (outside review, round 13,
		// finding 3). A miner that has delivered a block to this node in
		// the last day can no longer be put out that way.
		makesWay := ""
		for _, other := range chainAsks.order {
			if !peerHasGoodRecord(wireSourceHost(other)) {
				makesWay = other
				break
			}
		}
		if makesWay == "" {
			if !hasRecord {
				return
			}
			makesWay = chainAsks.order[0]
		}
		chainAsks.forgetNameLocked(makesWay)
	}
	chainAsks.sources[name] = conn
	chainAsks.order = append(chainAsks.order, name)
}

// forgetNameLocked drops one source. chainAsks must be locked.
func (asks *chainAskTable) forgetNameLocked(name string) {
	delete(asks.sources, name)
	delete(asks.tried, name)
	delete(asks.unanswered, name)
	for i, other := range asks.order {
		if other == name {
			asks.order = append(asks.order[:i:i], asks.order[i+1:]...)
			break
		}
	}
}

// forgetWireSource drops a source that did not answer.
func forgetWireSource(source string) {
	chainAsks.Lock()
	chainAsks.forgetNameLocked(source)
	chainAsks.Unlock()
}

// forgetWireConnection is called when a connection closes.
func forgetWireConnection(conn net.Conn) {
	chainAsks.Lock()
	defer chainAsks.Unlock()
	delete(chainAsks.answers, conn)
	delete(chainAsks.lastBlocks, conn)
	for name, other := range chainAsks.sources {
		if other == conn {
			chainAsks.forgetNameLocked(name)
		}
	}
	// Whoever is waiting on this connection is told at once that no answer
	// will come.
	for _, ask := range chainAsks.waiting {
		if ask.conn == conn {
			select {
			case ask.answer <- "":
			default:
			}
		}
	}
}

// failAsksOn tells whoever is waiting for an answer down a connection that
// it came and was not kept: a large message from a stranger is let go when
// too many are held at once (see frameRoom). Without this the question
// waited its whole time out, with the chain perhaps already taken back.
func failAsksOn(conn net.Conn) {
	chainAsks.Lock()
	defer chainAsks.Unlock()
	for _, ask := range chainAsks.waiting {
		if ask.conn == conn {
			select {
			case ask.answer <- wireLost:
			default:
			}
		}
	}
}

// saysFeature reports whether a RELAY_FEATURES message names a feature, as
// a whole word between commas.
func saysFeature(message, feature string) bool {
	for _, word := range strings.Split(strings.TrimPrefix(message, "RELAY_FEATURES:"), ",") {
		if strings.TrimSpace(word) == feature {
			return true
		}
	}
	return false
}

// wireSources lists the sources that may be asked down an open connection,
// in the order of whose turn it is: one no pass has chosen yet first, then
// the one a pass chose longest ago. Among those never chosen, the one heard
// from last comes first.
//
// They take turns because saying "my chain is better" costs nothing. Were
// the best claim to win, one node could claim the most every time, deliver
// nothing, and keep the node that has the blocks from ever being asked
// (review of the round 12 mends).
func wireSources() []string {
	chainAsks.Lock()
	defer chainAsks.Unlock()
	names := make([]string, 0, len(chainAsks.order))
	for i := len(chainAsks.order) - 1; i >= 0; i-- {
		names = append(names, chainAsks.order[i])
	}
	sort.SliceStable(names, func(a, b int) bool {
		return chainAsks.tried[names[a]].Before(chainAsks.tried[names[b]])
	})
	// Those with a good record come before those without, each kind in the
	// order above. A good record cost a block delivered; a claim costs
	// nothing.
	hasRecord := make(map[string]bool, len(names))
	for _, name := range names {
		hasRecord[name] = peerHasGoodRecord(wireSourceHost(name))
	}
	sort.SliceStable(names, func(a, b int) bool { return hasRecord[names[a]] && !hasRecord[names[b]] })
	return names
}

// noteWireSourceChosen records that a pass chose a source, which puts it at
// the back of the turns.
func noteWireSourceChosen(source string) {
	if !isWireSource(source) {
		return
	}
	chainAsks.Lock()
	if _, known := chainAsks.sources[source]; known {
		chainAsks.tried[source] = time.Now()
	}
	delete(chainAsks.unanswered, source)
	chainAsks.Unlock()
}

// noteWireUnanswered records that a source gave no answer to a question.
func noteWireUnanswered(source string) {
	chainAsks.Lock()
	if len(chainAsks.unanswered) > 8*wireSourcesKept {
		chainAsks.unanswered = make(map[string]bool)
	}
	chainAsks.unanswered[source] = true
	chainAsks.Unlock()
}

// wireSourceGaveNoAnswer reports whether a source asked down a connection
// gave no answer to some question since a pass chose it: it was busy, the
// answer was lost on the way, or nothing came. None of these says that its
// chain is not what it claimed, so the pass does not set it aside for them.
// It has had its turn, and the next pass asks the next node.
//
// (For a short while a source was set aside for ten minutes at its first
// silence. A lost answer is an ordinary thing: the reviewer who read that
// mend showed four ways an honest miner would have been shut out by it.)
func wireSourceGaveNoAnswer(source string) bool {
	if !isWireSource(source) {
		return false
	}
	chainAsks.Lock()
	defer chainAsks.Unlock()
	return chainAsks.unanswered[source]
}

// wireSourceIsBeingAsked reports whether another question is waiting on a
// source's connection at this moment.
func wireSourceIsBeingAsked(source string) bool {
	chainAsks.Lock()
	defer chainAsks.Unlock()
	conn := chainAsks.sources[source]
	if conn == nil {
		return false
	}
	for _, ask := range chainAsks.waiting {
		if ask.conn == conn {
			return true
		}
	}
	return false
}

// askDownConnection puts one question to a source and waits for the answer.
func askDownConnection(source, question string, wait time.Duration) (answer string, answered bool) {
	chainAsks.Lock()
	conn := chainAsks.sources[source]
	if conn == nil {
		chainAsks.Unlock()
		return "", false
	}
	chainAsks.next++
	number := chainAsks.next
	ask := &chainAsk{conn: conn, answer: make(chan string, 1)}
	chainAsks.waiting[number] = ask
	chainAsks.Unlock()
	defer func() {
		chainAsks.Lock()
		delete(chainAsks.waiting, number)
		chainAsks.Unlock()
	}()

	writeFrame(conn, "CHAIN_ASK:"+strconv.FormatUint(number, 10)+":"+question)
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case answer = <-ask.answer:
		return answer, answer != ""
	case <-timer.C:
		return "", false
	}
}

// deliverChainAnswer hands an answer that came down a connection to whoever
// asked. An answer nobody is waiting for, or one that came down another
// connection than the question went, is let go.
func deliverChainAnswer(conn net.Conn, body string) {
	cut := strings.IndexByte(body, ':')
	if cut <= 0 || cut > 20 {
		return
	}
	number, err := strconv.ParseUint(body[:cut], 10, 64)
	if err != nil {
		return
	}
	chainAsks.Lock()
	ask := chainAsks.waiting[number]
	chainAsks.Unlock()
	if ask == nil || ask.conn != conn {
		return
	}
	select {
	case ask.answer <- body[cut+1:]:
	default:
	}
}

// answerChainQuestion answers one question that came down a connection this
// node opened (relay_uplink.go calls it, and nothing else does). It says what
// the download port says to the same question (http_api.go), and no more.
// While this node is changing its own chain it says "busy" to which block it
// holds at a height and to a request for blocks: what it holds at that moment
// is half one chain and half another. The chain is held still while it is
// read, as it is for a single block (handleBlockRequest).
func answerChainQuestion(conn net.Conn, body string) {
	if len(body) > wireQuestionBytes {
		return
	}
	parts := strings.SplitN(body, ":", 3)
	if len(parts) < 2 || len(parts[0]) == 0 || len(parts[0]) > 20 {
		return
	}
	if _, err := strconv.ParseUint(parts[0], 10, 64); err != nil {
		return
	}
	reply := func(text string) { writeFrame(conn, "CHAIN_ANSWER:"+parts[0]+":"+text) }
	height := int64(-1)
	if len(parts) == 3 {
		if parsed, err := strconv.ParseInt(parts[2], 10, 64); err == nil {
			height = parsed
		}
	}
	switch parts[1] {
	case "tip":
		latest := GetLatestBlockInternal()
		if encoded, err := json.Marshal(map[string]interface{}{
			"current_height": latest.Index,
			"block_hash":     latest.Hash,
			"total_work":     chainWorkThrough(latest.Index).String(),
		}); err == nil {
			reply(string(encoded))
		}
	case "hash":
		if height < 0 {
			return
		}
		StateMutex.RLock()
		busy := atomic.LoadInt32(&IsSyncingActive) == 1
		var block Block
		if !busy {
			block = GetBlockByHeightFromDB(height)
		}
		StateMutex.RUnlock()
		switch {
		case busy:
			reply(wireBusy)
		case block.Hash == "" || block.Index != height:
			reply("none")
		default:
			reply(block.Hash)
		}
	case "blocks":
		if height < 0 {
			return
		}
		// One answer full of blocks at a time, and not one straight after
		// another, whoever asks and whatever it said when the connection
		// opened. (The pause used to be kept only for a far end that had
		// said it answers questions itself, which the one asking need not
		// have: review of the round 12 mends.)
		chainAsks.Lock()
		wait := wireBlocksEvery - time.Since(chainAsks.lastBlocks[conn])
		chainAsks.Unlock()
		if wait > 0 {
			time.Sleep(wait)
		}
		// And only so many at once over all connections. A node that calls
		// other nodes answers them too, and several asking together, or not
		// reading what they asked for, must not have it do nothing else.
		select {
		case wireBlocksPlaces <- struct{}{}:
		default:
			reply(wireBusy)
			return
		}
		defer func() { <-wireBlocksPlaces }()
		answer := wireBusy
		StateMutex.RLock()
		if atomic.LoadInt32(&IsSyncingActive) == 0 {
			answer = blocksForWire(height, GetLatestBlockInternal().Index)
		}
		StateMutex.RUnlock()
		// This runs on the connection's own reader, which clears the entry
		// when the connection closes, so none is left behind.
		chainAsks.Lock()
		chainAsks.lastBlocks[conn] = time.Now()
		chainAsks.Unlock()
		reply(answer)
	}
}

// blocksForWire is blocksForBatch for an answer that must fit one message:
// the blocks from `start` on, as a list, until the answer is about as long
// as it may be.
func blocksForWire(start, tipHeight int64) string {
	var list strings.Builder
	list.WriteByte('[')
	count := 0
	for h := start; h <= tipHeight && count < syncBatchMaxBlocks; h++ {
		block := GetBlockByHeightFromDB(h)
		if block.Hash == "" {
			break
		}
		encoded, err := json.Marshal(block)
		if err != nil || (count > 0 && list.Len()+len(encoded) > wireBlocksAnswerBytes) {
			break
		}
		if count > 0 {
			list.WriteByte(',')
		}
		list.Write(encoded)
		count++
	}
	list.WriteByte(']')
	return list.String()
}

// wireChainStatus is peerChainStatus for a source asked down a connection. A
// source that does not answer is asked no more until it sends another block.
func wireChainStatus(source string) (height int64, work *big.Int) {
	answer, answered := askDownConnection(source, "tip", wireAnswerWait)
	if !answered || len(answer) > 4096 {
		// Unless it is in the middle of answering another question: a node
		// sending a long answer down a slow line answers nothing else
		// meanwhile, and is not to be forgotten for that.
		if !wireSourceIsBeingAsked(source) {
			forgetWireSource(source)
		}
		return 0, nil
	}
	var data struct {
		Height    int64  `json:"current_height"`
		TotalWork string `json:"total_work"`
	}
	if json.Unmarshal([]byte(answer), &data) != nil {
		forgetWireSource(source)
		return 0, nil
	}
	if text := data.TotalWork; len(text) > 0 && len(text) <= 80 {
		if parsed, valid := new(big.Int).SetString(text, 10); valid && parsed.Sign() > 0 {
			work = parsed
		}
	}
	return data.Height, work
}

// wireBlockHash is fetchBlockHash for a source asked down a connection.
func wireBlockHash(source string, height int64) (string, bool) {
	answer, answered := askDownConnection(source, "hash:"+strconv.FormatInt(height, 10), wireAnswerWait)
	if !answered || answer == wireBusy || answer == wireLost {
		noteWireUnanswered(source)
		return "", false
	}
	if answer == "none" {
		// It answered, and has no block at that height: a real answer, and
		// one that differs from any block of ours.
		return "none", true
	}
	if !isLowerHex(answer, 64) {
		noteWireUnanswered(source)
		return "", false
	}
	return answer, true
}

// wireBlockBatch is fetchBlockBatchChecked for a source asked down a
// connection.
func wireBlockBatch(source string, start int64) (batch []Block, answered bool) {
	answer, answered := askDownConnection(source, "blocks:"+strconv.FormatInt(start, 10), syncBatchTimeout)
	if !answered || answer == wireBusy || answer == wireLost {
		noteWireUnanswered(source)
		return nil, false
	}
	if decodeBlockBatchFromPeer([]byte(answer), &batch) != nil {
		return nil, false
	}
	if len(batch) > syncBatchMaxBlocks {
		batch = batch[:syncBatchMaxBlocks]
	}
	return batch, true
}
