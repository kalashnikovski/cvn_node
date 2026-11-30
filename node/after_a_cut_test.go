package node

import (
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

// WHAT A MINER AND A SEED DO IN THE FIRST MINUTE AFTER A CUT
//
// On 30 November 2026 a private miner on the development network was cut
// off for about eight minutes with its miner running, and found nine blocks
// alone. The seeds ended on its chain, as they should. But they took two
// minutes over it, and the walk for parents one at a time, which is there
// for exactly this, did not run on any of them. The seeds' own logs showed
// why, and these tests hold the three mends.

// waitForNobodyLeftToAsk waits until no announced block has a node still
// waiting to be asked for it. Whatever waits to ask the next node looks at
// this node's chain when it wakes, and a test must not put the chain back
// while it does.
func waitForNobodyLeftToAsk(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(4 * blockFetchPatience)
	for {
		busy := false
		blockRelay.Lock()
		for _, fetch := range blockRelay.fetching {
			busy = busy || fetch.following
		}
		blockRelay.Unlock()
		if !busy {
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("a node was still waiting to be asked for a block %s after the test", 4*blockFetchPatience)
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// A block asked for down a line that has since closed is asked for again
// when the same address offers it down another line.
//
// The miner, with no connection open, called each seed afresh, handed over
// its newest block and hung up. The seed asked for that block's parent down
// the same line, which was closed. A moment later the miner's own connection
// was back and its next block came down it. The seed wanted the parent
// again, found it had asked that address already, and asked nobody.
func TestABlockAskedForDownAClosedLineIsAskedForAgainDownALiveOne(t *testing.T) {
	onNetwork(t, "devnet")
	freshBlockRelay(t)
	savedEngine := GlobalBoltEngine
	GlobalBoltEngine = nil // this node holds no blocks
	t.Cleanup(func() { GlobalBoltEngine = savedEngine })
	t.Cleanup(func() { waitForNobodyLeftToAsk(t) })

	const miner = "10.0.0.66"
	parent := blockAnnouncement{Height: 5, Hash: fmt.Sprintf("%064x", 77)}
	body, _ := json.Marshal(parent)

	// The line the miner called on, and closed.
	deadNear, deadFar := connectedPair(t)
	askedOnDead := requestsOn(deadFar)
	handleBlockAnnouncement(deadNear, miner, string(body))
	if got, _ := howManyAsked(askedOnDead, 300*time.Millisecond); got != 1 {
		t.Fatalf("set-up: the block was asked for %d times down the first line; want once", got)
	}
	deadNear.Close()
	deadFar.Close()

	// The miner's own connection, open again. The same address, another line.
	liveNear, liveFar := connectedPair(t)
	askedOnLive := requestsOn(liveFar)
	handleBlockAnnouncement(liveNear, miner, string(body))
	got, last := howManyAsked(askedOnLive, blockFetchPatience+6*time.Second)
	if got != 1 || last.Hash != parent.Hash {
		t.Fatalf("the block was asked for %d times down the live line; want once. The request that went down the closed line stood in its way", got)
	}

	// Offering it again down the same line brings no further request. Nor
	// does a third line: an address gets one further request for a block,
	// or it could have the block followed for good by offering it down one
	// line and then another.
	handleBlockAnnouncement(liveNear, miner, string(body))
	thirdNear, thirdFar := connectedPair(t)
	askedOnThird := requestsOn(thirdFar)
	handleBlockAnnouncement(thirdNear, miner, string(body))
	if got, _ := howManyAsked(askedOnLive, blockFetchPatience+time.Second); got != 0 {
		t.Errorf("the same block offered again down the same line was asked for %d more times; want none", got)
	}
	if got, _ := howManyAsked(askedOnThird, time.Second); got != 0 {
		t.Errorf("the same block offered down a third line was asked for %d times; want none", got)
	}
}

// One address holds one place among those that can be asked for a block,
// however many lines it offers the block down. Were each line a place, a
// node with sixteen lines open would hold every place for a block, and the
// honest neighbour that has the block would never be asked.
func TestAnAddressWithManyLinesHoldsOnePlaceForABlock(t *testing.T) {
	onNetwork(t, "devnet")
	freshBlockRelay(t)
	savedEngine := GlobalBoltEngine
	GlobalBoltEngine = nil
	t.Cleanup(func() { GlobalBoltEngine = savedEngine })
	t.Cleanup(func() { waitForNobodyLeftToAsk(t) })

	const crowd = "10.0.0.99"
	wanted := blockAnnouncement{Height: 5, Hash: fmt.Sprintf("%064x", 78)}
	body, _ := json.Marshal(wanted)
	for i := 0; i < blockAnnouncersKept+4; i++ {
		near, far := connectedPair(t)
		go func() { // whatever is asked down these lines is never answered
			for {
				if _, _, err := readFrame(far); err != nil {
					return
				}
			}
		}()
		handleBlockAnnouncement(near, crowd, string(body))
	}
	blockRelay.Lock()
	fetch := blockRelay.fetching[wanted.Hash]
	places := -1
	if fetch != nil {
		places = len(fetch.waiting)
	}
	blockRelay.Unlock()
	if places < 0 || places > 1 {
		t.Fatalf("one address offering a block down %d lines holds %d places to be asked; want at most 1", blockAnnouncersKept+4, places)
	}

	// An honest neighbour that offers the same block still finds a place.
	honestNear, honestFar := connectedPair(t)
	askedOfHonest := requestsOn(honestFar)
	handleBlockAnnouncement(honestNear, "10.0.0.7", string(body))
	if got, _ := howManyAsked(askedOfHonest, 3*blockFetchPatience); got != 1 {
		t.Errorf("the honest neighbour was asked %d times; want once", got)
	}
}

// listenAsANode accepts calls on this machine and hands each connection
// to the test.
func listenAsANode(t *testing.T) (address string, calls chan net.Conn) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("set-up: %v", err)
	}
	calls = make(chan net.Conn, 4)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			calls <- conn
		}
	}()
	t.Cleanup(func() { listener.Close() })
	return listener.Addr().String(), calls
}

// readBlockFrom reads messages until a whole block comes, and returns it.
func readBlockFrom(conn net.Conn, within time.Duration) (Block, bool) {
	_ = conn.SetReadDeadline(time.Now().Add(within))
	for {
		payload, _, err := readFrame(conn)
		if err != nil {
			return Block{}, false
		}
		if text := string(payload); strings.HasPrefix(text, "BLOCK_BROADCAST:") {
			var block Block
			if json.Unmarshal([]byte(strings.TrimPrefix(text, "BLOCK_BROADCAST:")), &block) == nil {
				return block, true
			}
		}
	}
}

// A node that calls another up to hand over a block stays on the line for
// a moment, and hands over the blocks below it if it is asked. It used to
// hang up at once, so the request for the parent went to nobody.
func TestANodeThatCallsWithABlockStaysToHandOverItsParents(t *testing.T) {
	startTestChain(t, "devnet")
	freshBlockRelay(t)
	timestamp := Params.GenesisTimestamp + 100
	var chain []Block
	for i := 0; i < 4; i++ {
		timestamp += 45
		chain = append(chain, extendTestChain(t, timestamp, testAddress("miner"), nil))
	}
	newest := chain[len(chain)-1]
	encoded, _ := json.Marshal(newest)
	address, calls := listenAsANode(t)

	done := make(chan struct{})
	go func() {
		callAndSend(address, "BLOCK_BROADCAST:"+string(encoded), "")
		close(done)
	}()
	var far net.Conn
	select {
	case far = <-calls:
	case <-time.After(5 * time.Second):
		t.Fatal("set-up: the node did not call")
	}
	defer far.Close()
	if got, ok := readBlockFrom(far, 5*time.Second); !ok || got.Hash != newest.Hash {
		t.Fatalf("the newest block did not come down the call")
	}
	// The far end asks for each block below, one at a time, as a node does
	// that is missing them.
	for i := len(chain) - 2; i >= 0; i-- {
		request, _ := json.Marshal(blockAnnouncement{Height: chain[i].Index, Hash: chain[i].Hash})
		writeFrame(far, "BLOCK_REQUEST:"+string(request))
		got, ok := readBlockFrom(far, 3*time.Second)
		if !ok || got.Hash != chain[i].Hash {
			t.Fatalf("block #%d was asked for down the call and did not come: the caller had hung up", chain[i].Index)
		}
	}
	// A block asked for a second time is not handed over again, and the
	// call ends: nobody mending a gap asks twice.
	request, _ := json.Marshal(blockAnnouncement{Height: chain[0].Index, Hash: chain[0].Hash})
	writeFrame(far, "BLOCK_REQUEST:"+string(request))
	if _, ok := readBlockFrom(far, 2*time.Second); ok {
		t.Errorf("a block asked for twice down one call was handed over twice")
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Errorf("the call was still open after a block was asked for twice")
	}
}

// The call is not kept open by a far end that only talks. Each request
// answered earns a little more time; anything else earns none.
func TestACallWithABlockIsNotKeptOpenByChatter(t *testing.T) {
	startTestChain(t, "devnet")
	freshBlockRelay(t)
	newest := extendTestChain(t, Params.GenesisTimestamp+145, testAddress("miner"), nil)
	encoded, _ := json.Marshal(newest)
	address, calls := listenAsANode(t)

	done := make(chan struct{})
	go func() {
		callAndSend(address, "BLOCK_BROADCAST:"+string(encoded), "")
		close(done)
	}()
	far := <-calls
	defer far.Close()
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(200 * time.Millisecond):
				writeFrame(far, peerPing())
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(blockFetchPatience + 3*time.Second):
		t.Fatalf("a far end that sent a hello five times a second kept the call open past %s", blockFetchPatience+3*time.Second)
	}
}

// A transfer is handed over and the call ends at once: there is nothing
// below a transfer to ask for.
func TestACallWithATransferEndsAtOnce(t *testing.T) {
	onNetwork(t, "devnet")
	address, calls := listenAsANode(t)
	began := time.Now()
	done := make(chan struct{})
	go func() {
		callAndSend(address, "TX_BROADCAST:{}", "")
		close(done)
	}()
	far := <-calls
	defer far.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("a call that carried a transfer was still open after %s", time.Since(began).Round(time.Millisecond))
	}
}

// A seed that could not be called is tried again after twenty seconds. A
// stranger that could not be called is most likely behind a router and is
// left alone for two minutes. The seeds used to wait the two minutes too:
// a miner whose line had been down sat out the rest of them after the line
// came back, with no connection to any seed.
func TestASeedThatCouldNotBeCalledIsTriedAgainSoonerThanAStranger(t *testing.T) {
	onNetwork(t, "devnet")
	Params.SeedHosts = []string{"203.0.113.5"}
	seed := net.JoinHostPort("203.0.113.5", Params.gossipPortText())
	if got := relayRetryWait(seed); got != relayRetryASeed {
		t.Errorf("a seed that could not be called is tried again after %s; want %s", got, relayRetryASeed)
	}
	if got := relayRetryWait("198.51.100.9:" + Params.gossipPortText()); got != relayRetryAfterFailure {
		t.Errorf("a stranger that could not be called is tried again after %s; want %s", got, relayRetryAfterFailure)
	}
	// A seed's machine at another port is not the seed.
	if got := relayRetryWait("203.0.113.5:1"); got != relayRetryAfterFailure {
		t.Errorf("another port of a seed's machine is tried again after %s; want %s", got, relayRetryAfterFailure)
	}
	if relayRetryASeed >= relayRetryAfterFailure || relayRetryASeed < 10*time.Second {
		t.Errorf("the wait for a seed is %s; want well under %s and no shorter than the manager's own round of 10s", relayRetryASeed, relayRetryAfterFailure)
	}
}
