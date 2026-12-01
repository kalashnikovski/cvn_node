package node

import (
	"encoding/json"
	"strings"
	"testing"

	"go.etcd.io/bbolt"
)

// These tests are of what a node does when something in its OWN file is
// damaged (own_damage.go). The block is sound and nobody sent it wrongly.
// The node must say so, blame nobody and keep its chain.

// aBlockSpendingACoinOfMine starts a test chain, gives a key the test holds
// one coin, and returns a sound block (not stored) that spends that coin,
// together with the key of the coin in the database.
func aBlockSpendingACoinOfMine(t *testing.T) (block Block, coinKey []byte) {
	t.Helper()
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
	block = mineTestBlock(t, timestamp+45, testAddress("miner"), []Transaction{transfer}, 0)
	if judgeBlock(block) != blockSound {
		t.Fatal("set-up: the block that spends the coin is not sound before anything is damaged")
	}
	return block, []byte(utxoKey(first.Transactions[0].ID, 0))
}

// keepTheTerminalLines puts the miner window's lines back as they were when
// the test ends.
func keepTheTerminalLines(t *testing.T) {
	t.Helper()
	logMutex.Lock()
	saved := append([]string(nil), liveTerminalEventLogs...)
	logMutex.Unlock()
	t.Cleanup(func() {
		logMutex.Lock()
		liveTerminalEventLogs = saved
		logMutex.Unlock()
	})
}

// A coin that is in the file and cannot be read is the node's own trouble,
// not the block's. Before, it was taken for "no coin" and the block was
// called invalid. A coin that really is not there is still the block's fault.
func TestACoinThisNodeCannotReadIsNotHeldAgainstTheBlockThatSpendsIt(t *testing.T) {
	t.Run("a record that is not JSON is the node's own damage", func(t *testing.T) {
		block, coinKey := aBlockSpendingACoinOfMine(t)
		updateDB(t, func(dbTx *bbolt.Tx) error {
			return dbTx.Bucket(utxoBucket).Put(coinKey, []byte("{corrupt"))
		})
		if got := judgeBlock(block); got != blockOwnDamage {
			t.Errorf("a block that spends a coin the node cannot read was judged %d; want blockOwnDamage (%d)", got, blockOwnDamage)
		}
		if ValidateBlockSignatures(block) {
			t.Error("a block that spends a coin the node cannot read was accepted; want it not accepted")
		}
	})
	t.Run("a coin that is not there is the block's fault", func(t *testing.T) {
		block, coinKey := aBlockSpendingACoinOfMine(t)
		updateDB(t, func(dbTx *bbolt.Tx) error {
			return dbTx.Bucket(utxoBucket).Delete(coinKey)
		})
		if got := judgeBlock(block); got != blockBreaksARule {
			t.Errorf("a block that spends a coin that is not there was judged %d; want blockBreaksARule (%d)", got, blockBreaksARule)
		}
		if ValidateBlockSignatures(block) {
			t.Error("a block that spends a coin that is not there was accepted; want it not accepted")
		}
	})
	t.Run("a record with an amount no coin can have is the node's own damage", func(t *testing.T) {
		block, coinKey := aBlockSpendingACoinOfMine(t)
		updateDB(t, func(dbTx *bbolt.Tx) error {
			var record UTXORecord
			if err := json.Unmarshal(dbTx.Bucket(utxoBucket).Get(coinKey), &record); err != nil {
				t.Fatalf("set-up: the coin cannot be read before it is damaged: %v", err)
			}
			record.HeldUnits = -1
			raw, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			return dbTx.Bucket(utxoBucket).Put(coinKey, raw)
		})
		if got := judgeBlock(block); got != blockOwnDamage {
			t.Errorf("a block that spends a coin holding -1 units was judged %d; want blockOwnDamage (%d)", got, blockOwnDamage)
		}
		if ValidateBlockSignatures(block) {
			t.Error("a block that spends a coin holding -1 units was accepted; want it not accepted")
		}
	})
}

// Whoever sent a block that this node could not check did nothing wrong, so
// the address is not refused. The chain stays as it was, and the node
// remembers that it cannot check blocks on top of its newest block.
func TestTheSenderOfABlockThisNodeCouldNotCheckIsNotRefused(t *testing.T) {
	block, coinKey := aBlockSpendingACoinOfMine(t)
	keepTheTerminalLines(t)
	updateDB(t, func(dbTx *bbolt.Tx) error {
		return dbTx.Bucket(utxoBucket).Put(coinKey, []byte("{corrupt"))
	})
	const sender = "203.0.113.9"
	t.Cleanup(func() { forgetSenderStanding(sender) })
	tipBefore := GetLatestBlockInternal()

	placeWireBlock(block, sender)

	if peerIsBanned(sender) {
		t.Error("the sender of a block this node could not check was refused; want nobody blamed")
	}
	if tipAfter := GetLatestBlockInternal(); tipAfter.Hash != tipBefore.Hash {
		t.Errorf("the newest block changed from #%d to #%d; want it unchanged", tipBefore.Index, tipAfter.Index)
	}
	if !blockCheckHeldOff(tipBefore.Hash) {
		t.Error("the node did not note that it cannot check blocks on its newest block; want the next pass held off")
	}
}

// The owner is told once, not at every block. A line at every block would
// fill the miner window and bury everything else.
func TestTheOwnerIsToldOfADamagedFileOnceAndNotAtEveryBlock(t *testing.T) {
	keepTheTerminalLines(t)
	forgetOwnDamage()
	t.Cleanup(forgetOwnDamage)
	logMutex.Lock()
	before := len(liveTerminalEventLogs)
	logMutex.Unlock()

	for i := 0; i < 3; i++ {
		sayOwnDamage("block", "x")
	}

	logMutex.Lock()
	added := append([]string(nil), liveTerminalEventLogs[before:]...)
	logMutex.Unlock()
	if len(added) != 1 {
		t.Fatalf("three calls added %d lines to the miner window; want exactly 1", len(added))
	}
	if !strings.Contains(added[0], Params.DatabaseFile) {
		t.Errorf("the line does not name the database file %q: %s", Params.DatabaseFile, added[0])
	}
	if !strings.Contains(added[0], "--restore-backup") {
		t.Errorf("the line does not say how to put back a backup (--restore-backup): %s", added[0])
	}
}

// After a rollback is refused, the same switch is not tried again for a
// while, and neither is a deeper one, since it would pass the same damage.
// A shallower one is still tried.
func TestAfterARefusedRollbackTheSameSwitchWaitsAndAShallowerOneDoesNot(t *testing.T) {
	forgetOwnDamage()
	t.Cleanup(forgetOwnDamage)

	noteRollbackRefused(10)
	if !rollbackHeldOff(10) {
		t.Error("a rollback to block 10 was refused, and trying it again is not held off; want it held off")
	}
	if !rollbackHeldOff(5) {
		t.Error("a rollback to block 10 was refused, and a deeper one to block 5 is not held off; want it held off")
	}
	if rollbackHeldOff(11) {
		t.Error("a rollback to block 11 is held off; want it tried, since it takes off fewer blocks")
	}

	noteBlockNotCheckable("aa")
	if !blockCheckHeldOff("aa") {
		t.Error("a block on top of tip aa could not be checked, and the next try is not held off; want it held off")
	}
	if blockCheckHeldOff("bb") {
		t.Error("a block on top of tip bb is held off; want only tip aa held off")
	}

	forgetOwnDamage()
	if rollbackHeldOff(10) || rollbackHeldOff(5) || blockCheckHeldOff("aa") {
		t.Error("after the node forgets its damage something is still held off; want nothing held off")
	}
}

// A node that begins a switch to a branch with more work, meets a coin it
// cannot read part of the way along that branch, and puts its own blocks
// back, waits before it tries again. The wait is counted against the block it
// has on top when the pass is over, which is its own newest block again. (It
// was first counted against the block it had on top in the middle of the
// switch. The wait then never applied, and the node took its own blocks off
// and put them back at every pass. Two reviewers of this change found that.)
func TestAfterASwitchThatMetDamageTheNodeWaitsOnTheBlockItEndedOn(t *testing.T) {
	startTestChain(t, "devnet")
	privateKey, publicKey, owner, err := GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	timestamp := Params.GenesisTimestamp + 100
	first := extendTestChain(t, timestamp, owner, nil)
	for i := 0; i < 2; i++ {
		timestamp += 45
		extendTestChain(t, timestamp, testAddress("early"), nil)
	}
	shared := GetLatestBlockInternal()

	// The source's branch: three blocks, the first of which spends the coin.
	transfer, err := BuildSignedTransfer(privateKey, publicKey, testAddress("dest"), cvn("49"), cvn("1"), ListSpendableCoins(owner))
	if err != nil {
		t.Fatal(err)
	}
	branchTime := timestamp + 45
	extendTestChain(t, branchTime, testAddress("heavy"), []Transaction{transfer})
	for i := 0; i < 2; i++ {
		branchTime += 45
		extendTestChain(t, branchTime, testAddress("heavy"), nil)
	}
	var sourceChain []Block
	for height := int64(0); height <= GetLatestBlockInternal().Index; height++ {
		sourceChain = append(sourceChain, GetBlockByHeightFromDB(height))
	}

	// This node's own branch: two blocks from the shared block.
	rollBackTo(t, shared.Index)
	ownTime := timestamp
	var own []Block
	for i := 0; i < 2; i++ {
		ownTime += 45
		own = append(own, extendTestChain(t, ownTime, testAddress("own"), nil))
	}
	ownTip := GetLatestBlockInternal()
	if sumBlockWork(sourceChain[shared.Index+1:]).Cmp(sumBlockWork(own)) <= 0 {
		t.Fatal("set-up: the source's branch must hold more work than this node's own")
	}
	coinKey := []byte(utxoKey(first.Transactions[0].ID, 0))
	updateDB(t, func(dbTx *bbolt.Tx) error {
		return dbTx.Bucket(utxoBucket).Put(coinKey, []byte("{corrupt"))
	})
	keepTheTerminalLines(t)
	source := aSourceForPassesToAsk(t, sourceChain)

	TriggerActiveReSyncPass()

	if tip := GetLatestBlockInternal(); tip.Hash != ownTip.Hash {
		t.Fatalf("after the pass the newest block is #%d %.12s; want this node's own blocks put back, #%d %.12s", tip.Index, tip.Hash, ownTip.Index, ownTip.Hash)
	}
	if syncSourceIsSetAside(source) {
		t.Error("the source was set aside for a block this node could not check because of its own file; want nobody blamed")
	}
	if !blockCheckHeldOff(ownTip.Hash) {
		t.Error("the next try is not held off on the block the node ended on; want the wait counted against its own newest block, or it takes its blocks off and puts them back at every pass")
	}
}
