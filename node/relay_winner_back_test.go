package node

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// When a copy of an announced block came, those still waiting to be asked
// for it were dropped, and the block stayed marked as arrived whatever
// became of the copy. If the copy was no good (a copy changed where the
// identifier does not look keeps the identifier and breaks a rule), nobody
// was left to ask: each of the others had announced the block once and
// would not announce it again (number 90 of the odd things the Rust port
// wrote down; the second outside review of the Rust program, part 1, F-01).
// Now they are kept, and asked in their turn when the copy is refused.
func TestThoseWhoAnnouncedABlockAreStillAskedWhenTheCopyThatCameWasNoGood(t *testing.T) {
	startTestChain(t, "devnet")
	freshBlockRelay(t)
	timestamp := Params.GenesisTimestamp + 100
	for i := 0; i < 3; i++ {
		timestamp += 45
		extendTestChain(t, timestamp, testAddress("miner"), nil)
	}
	// A block on the newest block that pays its miner more than it may: it
	// has its own identifier and its proof, and every node refuses it.
	bad := mineTestBlock(t, timestamp+45, testAddress("other"), nil, cvn("51"))
	announced := blockAnnouncement{Height: bad.Index, Hash: bad.Hash}

	firstNear, firstFar := connectedPair(t)
	secondNear, secondFar := connectedPair(t)
	followAnnouncedBlock(firstNear, "10.0.0.1", announced)
	if got, ok := readRelayFrame(t, firstFar, 2*time.Second); !ok || !strings.HasPrefix(got, "BLOCK_REQUEST:") {
		t.Fatalf("the first to announce the block was sent %q", got)
	}
	followAnnouncedBlock(secondNear, "10.0.0.2", announced)

	// The first sends its copy, and the copy is refused.
	processWireBlockFrom(bad, "")
	if _, tip := latestTipID(); tip == bad.Hash {
		t.Fatal("the block that pays too much was placed")
	}
	got, ok := readRelayFrame(t, secondFar, blockFetchPatience+3*time.Second)
	if !ok || !strings.HasPrefix(got, "BLOCK_REQUEST:") || !strings.Contains(got, bad.Hash) {
		t.Errorf("the second to announce the block was asked %q (%v) after the copy that came was refused", got, ok)
	}
}

// Two blocks found on one parent at nearly the same moment: every node
// keeps one by the same rule. A node that held the winner dropped the loser
// sent to it and said nothing, and a block is passed on only once, so the
// node on the losing block heard nothing more until the next block was
// found. (Seen on the development network on 6 December 2026: a node sat on
// the losing block for 50 seconds.) Now the winner is sent back to whoever
// sent the loser, once.
func TestTheWinningBlockIsSentBackToWhoeverSentTheLosingOne(t *testing.T) {
	startTestChain(t, "devnet")
	freshBlockRelay(t)
	timestamp := Params.GenesisTimestamp + 100
	for i := 0; i < 3; i++ {
		timestamp += 45
		extendTestChain(t, timestamp, testAddress("miner"), nil)
	}
	one := mineTestBlock(t, timestamp+45, testAddress("one"), nil, 0)
	two := mineTestBlock(t, timestamp+45, testAddress("two"), nil, 0)
	winner, loser := one, two
	if siblingWins(two, one) {
		winner, loser = two, one
	}
	if !placeOnTip(winner) {
		t.Fatal("the winning block was not placed")
	}

	near, far := connectedPair(t)
	registerRelaySubscriber(near, "10.0.0.9")
	otherNear, otherFar := connectedPair(t)
	registerRelaySubscriber(otherNear, "10.0.0.10")

	processWireBlockFrom(loser, limitKey("10.0.0.9"))
	got, ok := readRelayFrame(t, far, 3*time.Second)
	if !ok || !strings.HasPrefix(got, "BLOCK_BROADCAST:") {
		t.Fatalf("whoever sent the losing block was sent %q (%v)", got, ok)
	}
	var sent Block
	if err := json.Unmarshal([]byte(strings.TrimPrefix(got, "BLOCK_BROADCAST:")), &sent); err != nil || sent.Hash != winner.Hash {
		t.Errorf("the block sent back is %.16s, want the winner %.16s (%v)", sent.Hash, winner.Hash, err)
	}
	if _, tip := latestTipID(); tip != winner.Hash {
		t.Error("the node left the winning block")
	}
	// Nobody else is sent anything, and the same sender is not answered a
	// second time for the same pair of blocks.
	if got, ok := readRelayFrame(t, otherFar, 500*time.Millisecond); ok {
		t.Errorf("a node that sent nothing was sent %q", got)
	}
	processWireBlockFrom(loser, limitKey("10.0.0.9"))
	if got, ok := readRelayFrame(t, far, 700*time.Millisecond); ok {
		t.Errorf("the sender of the losing block was answered a second time: %q", got)
	}
	// A loser that came from nobody known is answered to nobody.
	processWireBlockFrom(loser, "")
}
