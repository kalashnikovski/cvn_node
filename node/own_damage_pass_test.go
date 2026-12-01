package node

import (
	"testing"

	"go.etcd.io/bbolt"
)

// These tests are of a pass that compares chains when the trouble is in this
// node's OWN file. They use only what the program had before the change that
// made a node tell its own damage from a bad block, so that the same file can
// be run against the earlier program, which blamed the source.

// aSourceForPassesToAsk makes the node ask one source, which serves `chain`,
// and puts everything back when the test ends. It returns the source's name.
func aSourceForPassesToAsk(t *testing.T, chain []Block) string {
	t.Helper()
	srv := serveMockSyncPeer(t, chain)
	Params.ExtraSyncURLs = []string{srv.URL}
	// No other node is asked: Params is put back when the test chain ends.
	Params.SeedHosts = nil
	t.Cleanup(func() {
		syncSetAside.Lock()
		delete(syncSetAside.until, srv.URL)
		syncSetAside.Unlock()
		syncExcused.Lock()
		delete(syncExcused.at, srv.URL)
		syncExcused.Unlock()
		syncDelivered.Lock()
		delete(syncDelivered.at, srv.URL)
		syncDelivered.Unlock()
	})
	return srv.URL
}

// The source offers a longer chain whose first new block spends a coin that
// this node cannot read. The block is sound, and the source did nothing
// wrong. Before, the block was called invalid and the source was set aside
// for ten minutes. The node's own file is what is at fault.
func TestAPassThatMeetsACoinItCannotReadDoesNotSetItsSourceAside(t *testing.T) {
	startTestChain(t, "devnet")
	privateKey, publicKey, owner, err := GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	timestamp := Params.GenesisTimestamp + 100
	first := extendTestChain(t, timestamp, owner, nil)
	transfer, err := BuildSignedTransfer(privateKey, publicKey, testAddress("dest"), cvn("49"), cvn("1"), ListSpendableCoins(owner))
	if err != nil {
		t.Fatal(err)
	}
	timestamp += 45
	extendTestChain(t, timestamp, testAddress("miner"), []Transaction{transfer})
	for i := 0; i < 2; i++ {
		timestamp += 45
		extendTestChain(t, timestamp, testAddress("miner"), nil)
	}
	var sourceChain []Block
	for height := int64(0); height <= GetLatestBlockInternal().Index; height++ {
		sourceChain = append(sourceChain, GetBlockByHeightFromDB(height))
	}
	if len(sourceChain) != 5 {
		t.Fatalf("set-up: the source's chain has %d blocks, want 5", len(sourceChain))
	}

	// This node goes back to block 1, so that the coin is there to be spent
	// again, and then the coin's record is spoilt in its file.
	rollBackTo(t, 1)
	coinKey := []byte(utxoKey(first.Transactions[0].ID, 0))
	updateDB(t, func(dbTx *bbolt.Tx) error {
		return dbTx.Bucket(utxoBucket).Put(coinKey, []byte("{corrupt"))
	})
	source := aSourceForPassesToAsk(t, sourceChain)
	tipBefore := GetLatestBlockInternal()

	TriggerActiveReSyncPass()

	if tip := GetLatestBlockInternal(); tip.Hash != tipBefore.Hash {
		t.Errorf("the newest block changed from #%d to #%d; want it unchanged, since a coin cannot be read", tipBefore.Index, tip.Index)
	}
	if syncSourceIsSetAside(source) {
		t.Error("the source was set aside for a block this node could not check because of its own file; want nobody blamed")
	}
}

// The source holds more work on another branch. To switch, this node must
// take its own newest block off, and the record it needs for that is gone.
// Before, it went on to fetch the other branch anyway, called the blocks
// invalid because they did not fit, set the source aside, and did it all
// again at the next pass. Now it keeps its chain and blames nobody.
func TestARollbackThisNodeCannotMakeDoesNotGetItsSourceSetAside(t *testing.T) {
	startTestChain(t, "devnet")
	b := buildCompetingBranches(t)
	var sourceChain []Block
	for height := int64(0); height <= b.ancestor.Index; height++ {
		sourceChain = append(sourceChain, GetBlockByHeightFromDB(height))
	}
	sourceChain = append(sourceChain, b.heavy...)
	if sumBlockWork(b.heavy).Cmp(sumBlockWork(b.light)) <= 0 {
		t.Fatal("set-up: the source's branch must hold more work than this node's own")
	}
	putBranchInPlace(b.light, b.ancestor)
	ownTip := GetLatestBlockInternal()
	// What is needed to take the newest block off is gone.
	updateDB(t, func(dbTx *bbolt.Tx) error {
		return dbTx.Bucket(sweepBucket).Delete(chainWorkKey(ownTip.Index))
	})
	wantRollbackRefused(t, b.ancestor.Index, "set-up: with the newest block's record gone")
	source := aSourceForPassesToAsk(t, sourceChain)

	for pass := 1; pass <= 2; pass++ {
		TriggerActiveReSyncPass()
		if tip := GetLatestBlockInternal(); tip.Hash != ownTip.Hash {
			t.Fatalf("after pass %d the newest block is #%d %.12s; want it unchanged at #%d %.12s", pass, tip.Index, tip.Hash, ownTip.Index, ownTip.Hash)
		}
		if syncSourceIsSetAside(source) {
			t.Fatalf("after pass %d the source was set aside for a rollback this node could not make; want nobody blamed", pass)
		}
	}
}
