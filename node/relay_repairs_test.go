package node

import (
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// THREE THINGS A PRIVATE MINER NEEDS OF THE RELAY (block_relay.go)
//
// A private miner accepts no connections, so nobody can download a block
// from it. Everything of its that reaches the network goes up the
// connections it opened itself. These tests hold what that rests on.

// requestsOn reads the far end of a connection and hands over each block
// that is asked for there.
func requestsOn(far net.Conn) chan blockAnnouncement {
	asked := make(chan blockAnnouncement, 256)
	go func() {
		for {
			_ = far.SetReadDeadline(time.Now().Add(10 * time.Second))
			payload, _, err := readFrame(far)
			if err != nil {
				return
			}
			if text := string(payload); strings.HasPrefix(text, "BLOCK_REQUEST:") {
				var wanted blockAnnouncement
				if json.Unmarshal([]byte(strings.TrimPrefix(text, "BLOCK_REQUEST:")), &wanted) == nil {
					asked <- wanted
				}
			}
		}
	}()
	return asked
}

// howManyAsked counts the requests that come within a moment.
func howManyAsked(asked chan blockAnnouncement, wait time.Duration) (count int, last blockAnnouncement) {
	deadline := time.After(wait)
	for {
		select {
		case last = <-asked:
			count++
		case <-deadline:
			return count, last
		}
	}
}

// One address may have eight announced blocks on their way at once, because
// announcing a block that does not exist costs nothing. Blocks that came do
// not count: their sender did what it said. A miner that finds more than
// eight large blocks in half a minute is asked for every one of them. (They
// used to count, and every node it told passed the ninth over.)
func TestAnAddressIsHeldOnlyToAnnouncedBlocksThatHaveNotCome(t *testing.T) {
	onNetwork(t, "devnet")
	freshBlockRelay(t)
	savedEngine := GlobalBoltEngine
	GlobalBoltEngine = nil // this node holds no blocks
	t.Cleanup(func() { GlobalBoltEngine = savedEngine })
	near, far := connectedPair(t)
	asked := requestsOn(far)
	const miner = "10.0.0.66"
	hashOf := func(i int) string { return fmt.Sprintf("%064x", i+1) }
	announce := func(i int) {
		body, _ := json.Marshal(blockAnnouncement{Height: 5, Hash: hashOf(i)})
		handleBlockAnnouncement(near, miner, string(body))
	}

	for i := 0; i < blockFetchesPerAddress+3; i++ {
		announce(i)
	}
	if got, _ := howManyAsked(asked, 300*time.Millisecond); got != blockFetchesPerAddress {
		t.Fatalf("of %d blocks announced and not yet come, %d were asked for; the limit is %d", blockFetchesPerAddress+3, got, blockFetchesPerAddress)
	}
	// The eight come, and so does every block announced after them.
	for i := 0; i < blockFetchesPerAddress; i++ {
		if _, was := noteAnnouncedBlockArrived(hashOf(i)); !was {
			t.Fatalf("set-up: block %d was not one that had been asked for", i)
		}
	}
	const more = 20
	for i := 100; i < 100+more; i++ {
		announce(i)
		noteAnnouncedBlockArrived(hashOf(i))
	}
	if got, _ := howManyAsked(asked, 300*time.Millisecond); got != more {
		t.Errorf("a miner that delivered every block was asked for %d of its next %d; want all of them", got, more)
	}
	// And one that stops delivering is held to eight again.
	for i := 200; i < 230; i++ {
		announce(i)
	}
	if got, _ := howManyAsked(asked, 300*time.Millisecond); got != blockFetchesPerAddress {
		t.Errorf("of 30 more blocks that did not come, %d were asked for; the limit is %d", got, blockFetchesPerAddress)
	}
}

// A block that comes down a connection without the block it stands on is
// taken as word that its sender has that one, and it is asked for down the
// same connection. Not for the next block (nothing is missing), not for a
// block at or below this node's own height (that is another branch), and
// not for one further ahead than a gap is mended this way.
func TestABlockWithoutItsParentHasTheParentAskedForDownTheSameConnection(t *testing.T) {
	startTestChain(t, "devnet")
	freshBlockRelay(t)
	timestamp := Params.GenesisTimestamp + 100
	var tip Block
	for i := 0; i < 3; i++ {
		timestamp += 45
		tip = extendTestChain(t, timestamp, testAddress("miner"), nil)
	}
	near, far := connectedPair(t)
	asked := requestsOn(far)
	const sender = "10.0.0.7"

	for _, block := range []Block{
		{Index: 4, PrevHash: tip.Hash, Hash: testHash("a")},                               // the next block
		{Index: 3, PrevHash: testHash("b"), Hash: testHash("c")},                          // a rival of the newest
		{Index: 2, PrevHash: testHash("b"), Hash: testHash("c")},                          // below it
		{Index: 3 + 2 + missingParentReach, PrevHash: testHash("d"), Hash: testHash("e")}, // too far ahead
		{Index: 5, PrevHash: "not an identifier", Hash: testHash("f")},
	} {
		askForMissingParent(near, sender, block)
	}
	if got, last := howManyAsked(asked, 300*time.Millisecond); got != 0 {
		t.Fatalf("blocks that are not just ahead of this node led to %d request(s), the last for block %d", got, last.Height)
	}

	// Two ahead: block 4 is missing.
	child := Block{Index: 5, PrevHash: testHash("9"), Hash: testHash("8")}
	askForMissingParent(near, sender, child)
	got, last := howManyAsked(asked, 300*time.Millisecond)
	if got != 1 || last.Height != 4 || last.Hash != child.PrevHash {
		t.Fatalf("a block two ahead led to %d request(s), the last for block %d %s; want one for block 4, its parent", got, last.Height, last.Hash)
	}
	// The parent is on its way, which is what keeps the child (placeAfterItsParent).
	blockRelay.Lock()
	_, pending := blockRelay.fetching[child.PrevHash]
	blockRelay.Unlock()
	if !pending {
		t.Error("the parent is not noted as asked for, so the child would not be kept for it")
	}
	// The same child again: its parent is not asked for twice.
	askForMissingParent(near, sender, child)
	if got, _ := howManyAsked(asked, 300*time.Millisecond); got != 0 {
		t.Errorf("the same parent was asked for %d more time(s)", got)
	}
	// As far ahead as a gap is mended this way.
	farthest := Block{Index: 3 + 1 + missingParentReach, PrevHash: testHash("7"), Hash: testHash("6")}
	askForMissingParent(near, sender, farthest)
	if got, last := howManyAsked(asked, 300*time.Millisecond); got != 1 || last.Height != farthest.Index-1 {
		t.Errorf("a block %d ahead led to %d request(s), the last for block %d; want one for its parent", missingParentReach+1, got, last.Height)
	}
}

// A node hands over a block of its own chain when it is asked for it by
// height and identifier: any of its newest hundred, and no other. A wrong
// identifier, the first block, a height above its own and a block further
// back are not answered.
func TestANodeHandsOverABlockOfItsOwnChainWhenAskedByItsIdentifier(t *testing.T) {
	startTestChain(t, "devnet")
	freshBlockRelay(t)
	const height = missingParentReach + 5
	if tip := storePlainBlocks(t, height, 10000); tip.Index != height {
		t.Fatalf("set-up: the chain is at block %d, want %d", tip.Index, height)
	}
	// (Blocks written straight into the file, as these are, do not move the
	// height the node goes by.)
	heightBefore := atomic.LoadInt64(&localHeightState)
	atomic.StoreInt64(&localHeightState, height)
	t.Cleanup(func() { atomic.StoreInt64(&localHeightState, heightBefore) })
	blocks := map[int64]Block{}
	for h := int64(1); h <= height; h++ {
		blocks[h] = GetBlockByHeightFromDB(h)
	}
	near, far := connectedPair(t)
	ask := func(wantedHeight int64, hash string) (Block, bool) {
		body, _ := json.Marshal(blockAnnouncement{Height: wantedHeight, Hash: hash})
		handleBlockRequest(near, string(body))
		_ = far.SetReadDeadline(time.Now().Add(400 * time.Millisecond))
		payload, signature, err := readFrame(far)
		if err != nil || !VerifyPayloadHMAC(payload, signature) || !strings.HasPrefix(string(payload), "BLOCK_BROADCAST:") {
			return Block{}, false
		}
		var block Block
		if decodeBlockFromPeer([]byte(strings.TrimPrefix(string(payload), "BLOCK_BROADCAST:")), &block) != nil {
			return Block{}, false
		}
		return block, true
	}

	oldest := int64(height - missingParentReach)
	for _, wanted := range []int64{height, height - 1, height - 50, oldest} {
		got, answered := ask(wanted, blocks[wanted].Hash)
		if !answered || got.Hash != blocks[wanted].Hash || got.Index != wanted {
			t.Errorf("asked for block %d by its identifier: answered %v with block %d %s", wanted, answered, got.Index, got.Hash)
		}
	}
	for name, c := range map[string]struct {
		height int64
		hash   string
	}{
		"a block with another identifier at that height": {height - 1, testHash("a")},
		"a block one further back than is handed over":   {oldest - 1, blocks[oldest-1].Hash},
		"the first block":                          {0, GetBlockByHeightFromDB(0).Hash},
		"a height above this node's own":           {height + 1, testHash("b")},
		"a block's identifier at the wrong height": {50, blocks[49].Hash},
	} {
		if got, answered := ask(c.height, c.hash); answered {
			t.Errorf("asked for %s, the node handed over block %d", name, got.Index)
		}
	}
}

// When the table of announced blocks is full of blocks that have come, a new
// block is still asked for: one that came gives up its place. (Blocks that
// came do not count against the address that announced them, so without this
// a full table would have had nobody to take a place from.)
func TestATableFullOfBlocksThatCameStillTakesANewOne(t *testing.T) {
	onNetwork(t, "devnet")
	freshBlockRelay(t)
	savedEngine := GlobalBoltEngine
	GlobalBoltEngine = nil // this node holds no blocks
	t.Cleanup(func() { GlobalBoltEngine = savedEngine })
	near, far := connectedPair(t)
	asked := requestsOn(far)
	hashOf := func(i int) string { return fmt.Sprintf("%064x", i+1) }
	announce := func(i int, from string) {
		body, _ := json.Marshal(blockAnnouncement{Height: 5, Hash: hashOf(i)})
		handleBlockAnnouncement(near, from, string(body))
	}
	tableHolds := func(hash string) (held bool, size int) {
		blockRelay.Lock()
		defer blockRelay.Unlock()
		_, held = blockRelay.fetching[hash]
		return held, len(blockRelay.fetching)
	}

	// Every place taken by a block that came, each announced by another address.
	for i := 0; i < blockFetchesKept; i++ {
		announce(i, fmt.Sprintf("10.1.%d.%d", i/200, i%200))
		noteAnnouncedBlockArrived(hashOf(i))
	}
	if got, _ := howManyAsked(asked, 500*time.Millisecond); got != blockFetchesKept {
		t.Fatalf("set-up: %d of %d blocks were asked for", got, blockFetchesKept)
	}
	if _, size := tableHolds(hashOf(0)); size != blockFetchesKept {
		t.Fatalf("set-up: the table holds %d entries, want it full at %d", size, blockFetchesKept)
	}

	announce(1000, "10.9.9.9")
	if got, last := howManyAsked(asked, 300*time.Millisecond); got != 1 || last.Hash != hashOf(1000) {
		t.Errorf("a new block announced to a full table led to %d request(s); want it asked for", got)
	}
	held, size := tableHolds(hashOf(1000))
	if !held || size != blockFetchesKept {
		t.Errorf("the new block is in the table: %v; the table holds %d entries, want %d", held, size, blockFetchesKept)
	}
}
