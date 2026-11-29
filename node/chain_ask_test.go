package node

import (
	"encoding/json"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A NODE THAT CANNOT BE CALLED IS ASKED DOWN ITS OWN CONNECTION (chain_ask.go)
//
// A private miner opens no port, so nobody can download from it. What it
// holds and the seeds do not can only come down the connection it opened.
// These tests put a stand-in for such a miner at the far end of a connection
// and see that this node gets its chain from it.

// farNode stands in for a node at the far end of a connection: it holds a
// chain of its own and answers what it is asked about it.
type farNode struct {
	conn     net.Conn
	blocks   []Block // the block at each height, from the first
	asks     int32   // questions about its chain it was asked
	requests int32   // single blocks it was asked for
}

func startFarNode(t *testing.T, conn net.Conn, blocks []Block) *farNode {
	t.Helper()
	node := &farNode{conn: conn, blocks: blocks}
	done := make(chan struct{})
	t.Cleanup(func() {
		conn.Close()
		<-done
	})
	go func() {
		defer close(done)
		for {
			_ = conn.SetReadDeadline(time.Now().Add(60 * time.Second))
			payload, signature, err := readFrame(conn)
			if err != nil || !VerifyPayloadHMAC(payload, signature) {
				return
			}
			text := string(payload)
			switch {
			case strings.HasPrefix(text, "CHAIN_ASK:"):
				atomic.AddInt32(&node.asks, 1)
				node.answer(strings.TrimPrefix(text, "CHAIN_ASK:"))
			case strings.HasPrefix(text, "BLOCK_REQUEST:"):
				atomic.AddInt32(&node.requests, 1)
				var wanted blockAnnouncement
				if json.Unmarshal([]byte(strings.TrimPrefix(text, "BLOCK_REQUEST:")), &wanted) == nil &&
					wanted.Height >= 0 && wanted.Height < int64(len(node.blocks)) && node.blocks[wanted.Height].Hash == wanted.Hash {
					node.send(node.blocks[wanted.Height])
				}
			}
		}
	}()
	return node
}

func (node *farNode) answer(question string) {
	parts := strings.SplitN(question, ":", 3)
	if len(parts) < 2 {
		return
	}
	reply := func(text string) { writeFrame(node.conn, "CHAIN_ANSWER:"+parts[0]+":"+text) }
	height := int64(-1)
	if len(parts) == 3 {
		height, _ = strconv.ParseInt(parts[2], 10, 64)
	}
	switch parts[1] {
	case "tip":
		encoded, _ := json.Marshal(map[string]interface{}{
			"current_height": len(node.blocks) - 1,
			"total_work":     sumBlockWork(node.blocks).String(),
		})
		reply(string(encoded))
	case "hash":
		if height < 0 || height >= int64(len(node.blocks)) {
			reply("none")
			return
		}
		reply(node.blocks[height].Hash)
	case "blocks":
		batch := []Block{}
		for h := height; h >= 0 && h < int64(len(node.blocks)) && len(batch) < 200; h++ {
			batch = append(batch, node.blocks[h])
		}
		encoded, _ := json.Marshal(batch)
		reply(string(encoded))
	}
}

// hello is what a private miner says when it opens a connection.
func (node *farNode) hello() {
	writeFrame(node.conn, "RELAY_SUBSCRIBE:a-miner-that-cannot-be-called")
	writeFrame(node.conn, "RELAY_FEATURES:"+relayFeaturesSaid)
	writeFrame(node.conn, peerPingText+peerPingPrivateMark)
}

func (node *farNode) send(block Block) {
	encoded, _ := json.Marshal(block)
	writeFrame(node.conn, "BLOCK_BROADCAST:"+string(encoded))
}

// forgetWhoMayBeAsked clears what this node keeps of the nodes it may ask
// down a connection, and of passes started lately, before and after a test.
func forgetWhoMayBeAsked(t *testing.T) {
	t.Helper()
	clear := func() {
		chainAsks.Lock()
		chainAsks.answers = make(map[net.Conn]bool)
		chainAsks.sources = make(map[string]net.Conn)
		chainAsks.order = nil
		chainAsks.lastBlocks = make(map[net.Conn]time.Time)
		chainAsks.tried = make(map[string]time.Time)
		chainAsks.unanswered = make(map[string]bool)
		chainAsks.Unlock()
		syncSetAside.Lock()
		syncSetAside.until = make(map[string]time.Time)
		syncSetAside.Unlock()
		syncDelivered.Lock()
		syncDelivered.at = make(map[string]time.Time)
		syncDelivered.Unlock()
		atomic.StoreInt64(&lastPassFromBlock, 0)
		atomic.StoreInt64(&lastPassAfterMiss, 0)
		atomic.StoreInt32(&blockMissedDuringPass, 0)
	}
	clear()
	t.Cleanup(clear)
}

// aNodeNobodyElseCanHelp starts a test chain on a network with no seeds and
// no node to call, so that whatever this node learns it learns down the
// connection under test.
func aNodeNobodyElseCanHelp(t *testing.T) {
	t.Helper()
	startTestChain(t, "devnet")
	Params.SeedHosts, Params.ExtraSyncURLs = nil, nil
	freshBlockRelay(t)
	asAPrivateNode(t, false)
	forgetWhoMayBeAsked(t)
	forgetTheLoopbackStranger()
	t.Cleanup(forgetTheLoopbackStranger)
	// No pass is left running when the chain is closed.
	t.Cleanup(func() { waitForPassesToEnd(t) })
}

// aConnectionToThisNode opens a connection that this node serves the way
// a node does, and returns the far end of it. It is opened only when the
// test has made its chains: a connection nothing is said on is closed after
// half a minute, and making sixty blocks can take longer than that.
func aConnectionToThisNode(t *testing.T) (far net.Conn) {
	t.Helper()
	near, far := connectedPair(t)
	var served sync.WaitGroup
	served.Add(1)
	go func() {
		defer served.Done()
		serveInboundConnection(near, false)
	}()
	t.Cleanup(func() {
		near.Close()
		far.Close()
		served.Wait()
	})
	return far
}

// waitForTip waits until this node's newest block is the one wanted.
func waitForTip(t *testing.T, wanted Block, within time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if GetLatestBlockInternal().Hash == wanted.Hash {
			return true
		}
		time.Sleep(25 * time.Millisecond)
	}
	return false
}

// minedAfter mines `count` blocks on this node's chain, 45 seconds apart.
func minedAfter(t *testing.T, timestamp int64, count int, miner string) (last Block, lastTimestamp int64) {
	t.Helper()
	for i := 0; i < count; i++ {
		timestamp += 45
		last = extendTestChain(t, timestamp, testAddress(miner), nil)
	}
	return last, timestamp
}

func rollBackTo(t *testing.T, height int64) {
	t.Helper()
	backgroundWork.Wait()
	StateMutex.Lock()
	rollbackChainToHeightLocked(height)
	StateMutex.Unlock()
	if at := GetLatestBlockInternal().Index; at != height {
		t.Fatalf("set-up: after going back the chain is at block %d, want %d", at, height)
	}
}

// A seed holds block 5 of one miner. A private miner holds a rival block 5
// and has built two more on it, so its branch holds more work. The miner
// cannot be called, and its block 6 does not fit on the seed's block 5. The
// seed asks the miner down the miner's own connection, finds where the two
// chains part, and changes to the miner's branch.
//
// Before this the seed asked only nodes it could call, none of which had the
// branch, and stayed on its own block for good while the miner built on
// (outside review, round 12, finding 1).
func TestANodeTakesABetterBranchFromAMinerThatCannotBeCalled(t *testing.T) {
	aNodeNobodyElseCanHelp(t)
	_, timestamp := minedAfter(t, Params.GenesisTimestamp+100, 4, "everyone")
	minersTip, _ := minedAfter(t, timestamp, 3, "private-miner")
	minersChain := localChain()

	rollBackTo(t, 4)
	ours := extendTestChain(t, timestamp+50, testAddress("other-miner"), nil)
	if ours.Hash == minersChain[5].Hash || sumBlockWork(minersChain).Cmp(TotalChainWork()) <= 0 {
		t.Fatal("set-up: the miner's branch must differ from ours at block 5 and hold more work")
	}

	miner := startFarNode(t, aConnectionToThisNode(t), minersChain)
	miner.hello()
	miner.send(minersChain[6]) // stands on the miner's block 5, which this node does not hold

	if !waitForTip(t, minersTip, 15*time.Second) {
		tip := GetLatestBlockInternal()
		t.Fatalf("the node stayed at block %d (%.12s) and did not change to the miner's branch, block %d (%.12s); the miner was asked %d question(s)",
			tip.Index, tip.Hash, minersTip.Index, minersTip.Hash, atomic.LoadInt32(&miner.asks))
	}
	for height := int64(5); height <= 7; height++ {
		if got := GetBlockByHeightFromDB(height).Hash; got != minersChain[height].Hash {
			t.Errorf("block %d is %.12s, want the miner's %.12s", height, got, minersChain[height].Hash)
		}
	}
	if atomic.LoadInt32(&miner.asks) == 0 {
		t.Error("the node changed branch without asking the miner anything down its connection")
	}
}

// A node that is sixty blocks behind a miner that cannot be called catches
// up from it in whole batches, down the miner's connection. It does not ask
// for the sixty one at a time: both ends hold an address to an allowance of
// messages, and a walk that long ran through it on a fast line and never
// closed the gap (outside review, round 12, finding 3).
func TestANodeFarBehindCatchesUpFromAMinerThatCannotBeCalled(t *testing.T) {
	aNodeNobodyElseCanHelp(t)
	const ahead = 60
	minersTip, _ := minedAfter(t, Params.GenesisTimestamp+100, ahead, "private-miner")
	minersChain := localChain()
	rollBackTo(t, 0)

	miner := startFarNode(t, aConnectionToThisNode(t), minersChain)
	miner.hello()
	miner.send(minersTip)

	if !waitForTip(t, minersTip, 30*time.Second) {
		t.Fatalf("the node is at block %d, want the miner's block %d; the miner was asked %d question(s) and for %d single block(s)",
			GetLatestBlockInternal().Index, minersTip.Index, atomic.LoadInt32(&miner.asks), atomic.LoadInt32(&miner.requests))
	}
	if got := atomic.LoadInt32(&miner.requests); got != 0 {
		t.Errorf("a gap of %d blocks was mended by asking for %d block(s) one at a time; want none, it is longer than %d", ahead, got, missingParentWalk)
	}
}

// A block that comes while this node is changing its chain cannot be placed
// and is let go, and the pass that follows fetches what was missed. When the
// only node that holds the block is a miner that cannot be called, that pass
// asks the miner down its connection. It used to ask only nodes it could
// call, and the block was lost until the miner found another (outside
// review, round 12, finding 4).
func TestABlockThatCameDuringAChangeOfChainIsFetchedFromAMinerThatCannotBeCalled(t *testing.T) {
	aNodeNobodyElseCanHelp(t)
	minersTip, _ := minedAfter(t, Params.GenesisTimestamp+100, 1, "private-miner")
	minersChain := localChain()
	rollBackTo(t, 0)

	miner := startFarNode(t, aConnectionToThisNode(t), minersChain)
	miner.hello()
	atomic.StoreInt32(&IsSyncingActive, 1) // a pass is changing the chain
	miner.send(minersTip)
	deadline := time.Now().Add(5 * time.Second)
	for atomic.LoadInt32(&blockMissedDuringPass) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if atomic.LoadInt32(&blockMissedDuringPass) == 0 || GetLatestBlockInternal().Index != 0 {
		atomic.StoreInt32(&IsSyncingActive, 0)
		t.Fatalf("set-up: the block was not let go as one that came during a change (missed %d, chain at block %d)",
			atomic.LoadInt32(&blockMissedDuringPass), GetLatestBlockInternal().Index)
	}
	// The pass ends, as TriggerActiveReSyncPass ends it.
	atomic.StoreInt32(&IsSyncingActive, 0)
	catchUpAfterMissedBlock()

	if !waitForTip(t, minersTip, 15*time.Second) {
		t.Fatalf("the block that came during the change was not fetched afterwards: the chain is at block %d; the miner was asked %d question(s)",
			GetLatestBlockInternal().Index, atomic.LoadInt32(&miner.asks))
	}
}

// A node that opens a connection tells the other end which block it has on
// top, and answers the other end's questions about its chain down that
// connection: how high it is, which block it holds at a height, and the
// blocks themselves. This is the miner's side of the three tests above.
func TestANodeTellsWhatItHoldsAndAnswersDownAConnectionItOpened(t *testing.T) {
	startTestChain(t, "devnet")
	freshBlockRelay(t)
	asAPrivateNode(t, false)
	forgetWhoMayBeAsked(t)
	forgetTheLoopbackStranger()
	t.Cleanup(forgetTheLoopbackStranger)
	tip, _ := minedAfter(t, Params.GenesisTimestamp+100, 3, "this-node")
	chain := localChain()
	backgroundWork.Wait()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		runRelayUplink(listener.Addr().String(), "this-node-for-the-test")
	}()
	seed, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		seed.Close()
		<-closed
	})
	next := func(prefix string) string {
		t.Helper()
		for {
			_ = seed.SetReadDeadline(time.Now().Add(5 * time.Second))
			payload, signature, err := readFrame(seed)
			if err != nil || !VerifyPayloadHMAC(payload, signature) {
				t.Fatalf("waiting for a message that begins %q: %v", prefix, err)
			}
			if text := string(payload); strings.HasPrefix(text, prefix) {
				return strings.TrimPrefix(text, prefix)
			}
		}
	}

	if said := next("RELAY_FEATURES:"); !strings.Contains(said, relayFeatureAnnounce) || !strings.Contains(said, relayFeatureAsk) {
		t.Fatalf("the node says it understands %q; want both %q and %q", said, relayFeatureAnnounce, relayFeatureAsk)
	}
	writeFrame(seed, "RELAY_FEATURES:"+relayFeatureAnnounce)
	var announced blockAnnouncement
	if err := json.Unmarshal([]byte(next("BLOCK_ANNOUNCE:")), &announced); err != nil || announced.Height != tip.Index || announced.Hash != tip.Hash {
		t.Fatalf("on opening the connection the node announced block %d %.12s (%v); want its newest, block %d %.12s", announced.Height, announced.Hash, err, tip.Index, tip.Hash)
	}

	writeFrame(seed, "CHAIN_ASK:7:tip")
	var status struct {
		Height    int64  `json:"current_height"`
		TotalWork string `json:"total_work"`
	}
	if err := json.Unmarshal([]byte(next("CHAIN_ANSWER:7:")), &status); err != nil || status.Height != tip.Index || status.TotalWork != TotalChainWork().String() {
		t.Errorf("asked how high its chain is the node answered %+v (%v); want block %d and work %s", status, err, tip.Index, TotalChainWork())
	}
	writeFrame(seed, "CHAIN_ASK:8:hash:2")
	if got := next("CHAIN_ANSWER:8:"); got != chain[2].Hash {
		t.Errorf("asked for its block 2 the node answered %q, want %s", got, chain[2].Hash)
	}
	writeFrame(seed, "CHAIN_ASK:9:hash:44")
	if got := next("CHAIN_ANSWER:9:"); got != "none" {
		t.Errorf("asked for a block above its own the node answered %q, want none", got)
	}
	writeFrame(seed, "CHAIN_ASK:10:blocks:2")
	var batch []Block
	if err := decodeBlockBatchFromPeer([]byte(next("CHAIN_ANSWER:10:")), &batch); err != nil || len(batch) != 2 || batch[0].Hash != chain[2].Hash || batch[1].Hash != chain[3].Hash {
		t.Errorf("asked for its blocks from 2 on the node sent %d block(s) (%v); want blocks 2 and 3", len(batch), err)
	}

	// A question that is not one, or is far too long, is not answered. The
	// next one is.
	writeFrame(seed, "CHAIN_ASK:abc:tip")
	writeFrame(seed, "CHAIN_ASK:20:hash:"+strings.Repeat("0", 200)+"2")
	writeFrame(seed, "CHAIN_ASK:21:hash:2")
	for {
		_ = seed.SetReadDeadline(time.Now().Add(5 * time.Second))
		payload, _, err := readFrame(seed)
		if err != nil {
			t.Fatalf("waiting for the answer to the question after two bad ones: %v", err)
		}
		text := string(payload)
		if strings.HasPrefix(text, "CHAIN_ANSWER:abc:") || strings.HasPrefix(text, "CHAIN_ANSWER:20:") {
			t.Errorf("a question that is not one was answered: %.50q", text)
		}
		if strings.HasPrefix(text, "CHAIN_ANSWER:21:") {
			break
		}
	}

	// Answers full of blocks do not follow one straight after another.
	writeFrame(seed, "CHAIN_ASK:22:blocks:1")
	writeFrame(seed, "CHAIN_ASK:23:blocks:1")
	next("CHAIN_ANSWER:22:")
	began := time.Now()
	next("CHAIN_ANSWER:23:")
	if gap := time.Since(began); gap < wireBlocksEvery/2 {
		t.Errorf("two answers full of blocks came %v apart; want about %v between them", gap, wireBlocksEvery)
	}

	// While it is changing its own chain it says how high it is, and says
	// "busy" to which block it holds at a height and to a request for blocks.
	atomic.StoreInt32(&IsSyncingActive, 1)
	defer atomic.StoreInt32(&IsSyncingActive, 0)
	writeFrame(seed, "CHAIN_ASK:11:hash:2")
	if got := next("CHAIN_ANSWER:11:"); got != wireBusy {
		t.Errorf("while changing its chain the node answered %.40q to which block it holds, want %q", got, wireBusy)
	}
	writeFrame(seed, "CHAIN_ASK:12:blocks:2")
	if got := next("CHAIN_ANSWER:12:"); got != wireBusy {
		t.Errorf("while changing its chain the node answered %.40q to a request for blocks, want %q", got, wireBusy)
	}
	writeFrame(seed, "CHAIN_ASK:13:tip")
	if got := next("CHAIN_ANSWER:13:"); !strings.Contains(got, "current_height") {
		t.Errorf("while changing its chain the node answered %.40q to how high it is", got)
	}
}

// Only so many nodes are remembered as ones to ask down a connection, the
// one heard from last first. A seed is not among them, nor a node that did
// not say it answers, nor one that sent a block this node already held. A
// node whose connection closes, and one that does not answer, are asked no
// more.
func TestWhoMayBeAskedDownAConnection(t *testing.T) {
	startTestChain(t, "devnet")
	Params.SeedHosts = []string{"203.0.113.5"}
	freshBlockRelay(t)
	forgetWhoMayBeAsked(t)
	held := extendTestChain(t, Params.GenesisTimestamp+145, testAddress("miner"), nil)
	backgroundWork.Wait()
	unknown := func(i int) Block {
		return Block{Index: 9, Hash: strings.Repeat(strconv.FormatInt(int64(i%16), 16), 64)}
	}
	// One end of a connection whose other end reads and never answers.
	pipe := func() net.Conn {
		near, far := net.Pipe()
		go func() { _, _ = io.Copy(io.Discard, far) }()
		t.Cleanup(func() { near.Close(); far.Close() })
		return near
	}

	silent, seed, known := pipe(), pipe(), pipe()
	noteBlockSender(silent, "198.51.100.1", unknown(1)) // never said it answers
	noteConnectionAnswersQuestions(seed)
	noteBlockSender(seed, "203.0.113.5", unknown(2))
	noteConnectionAnswersQuestions(known)
	noteBlockSender(known, "198.51.100.2", held)
	if got := wireSources(); len(got) != 0 {
		t.Fatalf("a node that did not say it answers, a seed, and a node that sent a block already held are to be asked: %v", got)
	}

	var conns []net.Conn
	for i := 0; i < wireSourcesKept+2; i++ {
		conn := pipe()
		conns = append(conns, conn)
		noteConnectionAnswersQuestions(conn)
		noteBlockSender(conn, "198.51.100."+strconv.Itoa(10+i), unknown(3+i))
	}
	newestName := "wire://198.51.100." + strconv.Itoa(10+wireSourcesKept+1)
	got := wireSources()
	if len(got) != wireSourcesKept || got[0] != newestName {
		t.Fatalf("of %d nodes that sent a new block the ones to ask are %v; want the last %d, newest first", wireSourcesKept+2, got, wireSourcesKept)
	}
	// Two IPv6 addresses that share their first 64 bits are one name.
	six := pipe()
	noteConnectionAnswersQuestions(six)
	noteBlockSender(six, "2001:db8:1:2::7", unknown(14))
	noteBlockSender(six, "2001:db8:1:2:ffff::9", unknown(15))
	if got = wireSources(); got[0] != "wire://[2001:db8:1:2::/64]" || got[1] != newestName {
		t.Errorf("two addresses that share their first 64 bits are known as %v; want one name for both", got[:2])
	}

	// Its connection closes.
	forgetWireConnection(conns[len(conns)-1])
	for _, name := range wireSources() {
		if name == newestName {
			t.Errorf("a node whose connection closed is still to be asked: %v", wireSources())
		}
	}
	// One that does not answer is asked once, and then no more.
	quiet := wireSources()[1]
	if height, _ := wireChainStatus(quiet); height != 0 {
		t.Errorf("a node that does not answer reported block %d", height)
	}
	for _, name := range wireSources() {
		if name == quiet {
			t.Errorf("a node that did not answer is still to be asked: %v", wireSources())
		}
	}
	if _, answered := askDownConnection("wire://198.51.100.99", "tip", time.Second); answered {
		t.Error("a node this one has no connection to answered")
	}
}

// An answer that comes down another connection than the question went, or
// under a number nobody is waiting on, is let go.
func TestAnAnswerIsTakenOnlyFromTheConnectionThatWasAsked(t *testing.T) {
	onNetwork(t, "devnet")
	forgetWhoMayBeAsked(t)
	near, far := connectedPair(t)
	other, _ := connectedPair(t)
	chainAsks.Lock()
	chainAsks.answers[near] = true
	chainAsks.sources["wire://198.51.100.7"] = near
	chainAsks.order = []string{"wire://198.51.100.7"}
	chainAsks.Unlock()

	go func() {
		_ = far.SetReadDeadline(time.Now().Add(5 * time.Second))
		payload, _, err := readFrame(far)
		if err != nil {
			return
		}
		number := strings.SplitN(strings.TrimPrefix(string(payload), "CHAIN_ASK:"), ":", 2)[0]
		deliverChainAnswer(other, number+":from another connection")
		deliverChainAnswer(near, "999999:nobody asked this")
		deliverChainAnswer(near, "not a number:x")
		time.Sleep(50 * time.Millisecond)
		deliverChainAnswer(near, number+":the answer")
	}()
	answer, answered := askDownConnection("wire://198.51.100.7", "hash:3", 5*time.Second)
	if !answered || answer != "the answer" {
		t.Errorf("the question was answered %v with %q; want the answer from the connection it went down", answered, answer)
	}
}

// A node answers questions about its chain only down a connection it opened
// itself. One that merely connects to it is not answered: it could otherwise
// have the node read its chain out, half a megabyte at a time, and not even
// read the answers (review of the round 12 mends). Its other messages are
// answered as before.
func TestAQuestionFromANodeThatMerelyConnectedIsNotAnswered(t *testing.T) {
	aNodeNobodyElseCanHelp(t)
	minedAfter(t, Params.GenesisTimestamp+100, 2, "this-node")
	backgroundWork.Wait()
	stranger := aConnectionToThisNode(t)
	writeFrame(stranger, "CHAIN_ASK:1:blocks:0")
	writeFrame(stranger, "CHAIN_ASK:2:hash:1")
	writeFrame(stranger, "CHAIN_ASK:3:tip")
	writeFrame(stranger, peerPingText)
	for {
		_ = stranger.SetReadDeadline(time.Now().Add(5 * time.Second))
		payload, _, err := readFrame(stranger)
		if err != nil {
			t.Fatalf("waiting for the answer to the hello: %v", err)
		}
		text := string(payload)
		if strings.HasPrefix(text, "CHAIN_ANSWER:") {
			t.Errorf("a node that merely connected was answered: %.60q", text)
		}
		if strings.HasPrefix(text, "PEER_LIST:") {
			return
		}
	}
}

// A feature is named as a whole word. A node that names some other feature
// with "ask" inside it has not said that it answers questions.
func TestAFeatureIsNamedAsAWholeWord(t *testing.T) {
	for message, want := range map[string]bool{
		"RELAY_FEATURES:announce,ask":  true,
		"RELAY_FEATURES:ask":           true,
		"RELAY_FEATURES:announce, ask": true,
		"RELAY_FEATURES:announce":      false,
		"RELAY_FEATURES:announce,task": false,
		"RELAY_FEATURES:asking":        false,
		"RELAY_FEATURES:":              false,
	} {
		if got := saysFeature(message, relayFeatureAsk); got != want {
			t.Errorf("%q names the feature %q: %v, want %v", message, relayFeatureAsk, got, want)
		}
	}
}

// aSourceAnsweredBy makes the far end of a connection a source this node may
// ask, and has it answer each question with what `answers` gives for it
// (nothing, when that is empty).
func aSourceAnsweredBy(t *testing.T, name string, answers func(question string) string) {
	t.Helper()
	near, far := connectedPair(t)
	chainAsks.Lock()
	chainAsks.answers[near] = true
	chainAsks.sources[name] = near
	chainAsks.order = append(chainAsks.order, name)
	chainAsks.Unlock()
	go func() {
		for {
			_ = far.SetReadDeadline(time.Now().Add(30 * time.Second))
			payload, _, err := readFrame(far)
			if err != nil {
				return
			}
			parts := strings.SplitN(strings.TrimPrefix(string(payload), "CHAIN_ASK:"), ":", 2)
			if len(parts) == 2 {
				if answer := answers(parts[1]); answer != "" {
					deliverChainAnswer(near, parts[0]+":"+answer)
				}
			}
		}
	}()
}

// The nodes that may be asked down a connection take turns. Saying "my chain
// is better" costs nothing, so the best claim does not win among them: each
// stands by itself among the kinds of source, the one a pass chose longest
// ago first. A node that is busy, or whose answer is no answer, has given no
// answer; it is not set aside for that, and it has had its turn (review of
// the round 12 mends).
func TestNodesAskedDownAConnectionTakeTurns(t *testing.T) {
	startTestChain(t, "devnet")
	t.Chdir(t.TempDir())
	Params.SeedHosts, Params.ExtraSyncURLs = nil, nil
	asAPrivateNode(t, false)
	forgetWhoMayBeAsked(t)
	const first, second, third = "wire://198.51.100.7", "wire://198.51.100.8", "wire://198.51.100.9"
	aSourceAnsweredBy(t, first, func(string) string { return wireBusy })
	aSourceAnsweredBy(t, second, func(string) string { return "not an identifier" })
	aSourceAnsweredBy(t, third, func(string) string { return strings.Repeat("a", 64) })

	// None has been chosen yet: the one heard from last comes first.
	if got := wireSources(); len(got) != 3 || got[0] != third || got[2] != first {
		t.Fatalf("before any pass the turns are %v; want the one heard from last first", got)
	}
	// Each stands by itself among the kinds of source.
	tiers := syncSourceTiers()
	if len(tiers) != 6 || len(tiers[3]) != 1 || tiers[3][0] != third || tiers[5][0] != first {
		t.Fatalf("the sources come as %v; want three kinds that are called and then each of the three by itself", tiers)
	}
	// A pass chooses one, and it goes to the back.
	noteWireSourceChosen(third)
	if got := wireSources(); got[2] != third || got[0] != second {
		t.Errorf("after a pass chose %s the turns are %v; want it last", third, got)
	}
	time.Sleep(5 * time.Millisecond)
	noteWireSourceChosen(second)
	if got := wireSources(); got[0] != first || got[1] != third || got[2] != second {
		t.Errorf("after two passes the turns are %v", got)
	}

	// Busy, and an answer that is no answer: no answer, and nobody set aside.
	for _, source := range []string{first, second} {
		noteWireSourceChosen(source)
		if wireSourceGaveNoAnswer(source) {
			t.Errorf("%s is noted as having given no answer before it was asked", source)
		}
		if hash, answered := wireBlockHash(source, 3); answered || hash != "" {
			t.Errorf("%s was taken to have answered with %q", source, hash)
		}
		if !wireSourceGaveNoAnswer(source) || syncSourceIsSetAside(source) {
			t.Errorf("%s: noted as having given no answer %v, set aside %v; want true and false", source, wireSourceGaveNoAnswer(source), syncSourceIsSetAside(source))
		}
	}
	noteWireSourceChosen(third)
	if hash, answered := wireBlockHash(third, 3); !answered || hash != strings.Repeat("a", 64) || wireSourceGaveNoAnswer(third) {
		t.Errorf("a source that answered: answered %v with %q, noted as having given no answer %v", answered, hash, wireSourceGaveNoAnswer(third))
	}
}

// A question is let go at once when its connection closes, and when its
// answer came and found no room: it does not wait its whole time out, and
// nobody is set aside for it.
func TestAQuestionIsLetGoWhenItsConnectionClosesOrItsAnswerFindsNoRoom(t *testing.T) {
	onNetwork(t, "devnet")
	forgetWhoMayBeAsked(t)
	const closing, crowded = "wire://198.51.100.7", "wire://198.51.100.8"
	aSourceAnsweredBy(t, closing, func(string) string { return "" })
	aSourceAnsweredBy(t, crowded, func(string) string { return "" })
	connOf := func(name string) net.Conn {
		chainAsks.Lock()
		defer chainAsks.Unlock()
		return chainAsks.sources[name]
	}

	closes, noRoom := connOf(closing), connOf(crowded)
	go func() {
		time.Sleep(150 * time.Millisecond)
		forgetWireConnection(closes)
	}()
	began := time.Now()
	if _, answered := askDownConnection(closing, "hash:3", 20*time.Second); answered || time.Since(began) > 5*time.Second {
		t.Errorf("a question down a connection that closed: answered %v after %v; want it let go at once", answered, time.Since(began))
	}
	chainAsks.Lock()
	stillWaiting := len(chainAsks.waiting)
	chainAsks.Unlock()
	if stillWaiting != 0 {
		t.Errorf("%d question(s) are still noted as waiting", stillWaiting)
	}

	go func() {
		time.Sleep(150 * time.Millisecond)
		failAsksOn(noRoom)
	}()
	began = time.Now()
	if _, answered := wireBlockHash(crowded, 3); answered || time.Since(began) > 3*time.Second {
		t.Errorf("a question whose answer found no room: answered %v after %v; want it let go at once", answered, time.Since(began))
	}
	if syncSourceIsSetAside(crowded) {
		t.Error("a source whose answer found no room here was set aside for it")
	}
}
