package node

import (
	"path/filepath"
	"strings"
	"testing"

	"go.etcd.io/bbolt"
)

// THE SMALLEST COIN IS SET ASIDE WHOLE, AND THEN TAKEN
//
// A coin too small to lose a fifth and still be a coin is not left to lie in
// the coin set for ever. At its date all of it is set aside for its owner:
// its amount becomes nought and it is still the owner's to spend. One date
// later, if nobody came for it, all of it goes to the vault and the record
// of the coin is gone. So the smallest coin has the same two dates as any
// other, and no coin of a lost key stays in every node for good.
//
// These tests run on the chain of sweep_test.go, where a coin's date is five
// blocks after it was made or last swept.

// aSmallCoin starts that chain and pays `units` to a new address in block 2,
// so the coin's first date is the end of block 7 and its second the end of
// block 12. It returns the keys of the coin's owner.
func aSmallCoin(t *testing.T, units int64) (timestamp *int64, privateKey, publicKey, owner string) {
	t.Helper()
	timestamp = startSweepChain(t)
	payerPrivate, payerPublic, payer, err := GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	privateKey, publicKey, owner, err = GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	mineNext(t, timestamp, payer) // block 1
	pay, err := BuildSignedTransfer(payerPrivate, payerPublic, owner, units, 0, ListSpendableCoins(payer))
	if err != nil {
		t.Fatal(err)
	}
	mineNext(t, timestamp, testAddress("other"), pay) // block 2
	wantCoin(t, "when made", owner, units, 0, 2)
	return timestamp, privateKey, publicKey, owner
}

// sweepRecordOf is what the sweep of the block at `height` recorded of the
// coin: whether it recorded it at all, and whether it kept it.
func sweepRecordOf(height int64, key string) (recorded, kept bool) {
	_ = GlobalBoltEngine.View(func(dbTx *bbolt.Tx) error {
		for _, record := range mustLoadSweepRecords(dbTx, height) {
			if record.Key == key {
				recorded, kept = true, record.Kept
			}
		}
		return nil
	})
	return recorded, kept
}

// setAsideOnOtherCoinsOfAge adds up what is set aside on every other coin
// last swept at `age`: what the vault will receive from them at their next
// date, which is the same block as this coin's.
func setAsideOnOtherCoinsOfAge(t *testing.T, key string, age int64) int64 {
	t.Helper()
	var units int64
	for k, coin := range everyStoredCoin(t) {
		if k != key && coin.Age == age {
			units += coin.Held
		}
	}
	return units
}

func TestACoinTooSmallToLoseAFifthIsSetAsideWholeAndThenTaken(t *testing.T) {
	timestamp, _, _, owner := aSmallCoin(t, 10000) // 0.0001 CVN, the smallest coin there is
	key, _ := theCoinOf(t, owner)

	mineTo(t, timestamp, 6, testAddress("other"))
	wantCoin(t, "one block before its date", owner, 10000, 0, 2)
	// The wallet is told that date, as for any other coin: the smallest
	// coin is no longer one the sweep never comes to.
	if coins := ListSpendableCoins(owner); len(coins) != 1 || coins[0].SweepAt != 7 {
		t.Fatalf("before its first date the wallet is offered %+v; want the one coin with block 7 as its date", coins)
	}

	// Its first date. A fifth cannot be taken, so all of it is set aside.
	// It is still its owner's: the address shows it, and the wallet is
	// offered it whole with the block by which it must be spent.
	mineNext(t, timestamp, testAddress("other")) // block 7
	wantCoin(t, "after its first date", owner, 0, 10000, 7)
	if got := balanceOf(owner); got != 10000 {
		t.Errorf("after its first date the address shows %s CVN; want 0.0001, which is still its owner's", FormatUnits(got))
	}
	if got := vaultRecord(t); got != 0 {
		t.Errorf("the vault holds %s after the small coin's first date; nothing is taken yet", FormatUnits(got))
	}
	coins := ListSpendableCoins(owner)
	if len(coins) != 1 || coins[0].Amount.Units() != 10000 || coins[0].HeldUnits != 10000 || coins[0].SweepAt != 12 {
		t.Fatalf("between its dates the wallet is offered %+v; want the coin at 0.0001 CVN, all of it set aside, and block 12 as its date", coins)
	}
	if groups := planRenewal(coins, 7, renewHorizonBlocks); len(groups) != 1 || len(groups[0]) != 1 {
		t.Errorf("renewing would not take in a small coin set aside whole: %+v", groups)
	}
	if recorded, kept := sweepRecordOf(7, key); !recorded || !kept {
		t.Errorf("block 7's sweep recorded the coin: %v, as kept: %v; want both, or it is not looked at again at block 12", recorded, kept)
	}
	nothingCreatedOrLost(t, "after the small coin's first date")

	// Its second date. Nobody came: all of it goes to the vault, and the
	// coin is gone from the coin set.
	mineTo(t, timestamp, 11, testAddress("other"))
	wantCoin(t, "one block before its second date", owner, 0, 10000, 7)
	vaultBefore, fromOthers := vaultRecord(t), setAsideOnOtherCoinsOfAge(t, key, 7)
	mineNext(t, timestamp, testAddress("other")) // block 12
	if _, still := everyStoredCoin(t)[key]; still {
		t.Fatal("after its second date the small coin is still in the coin set")
	}
	if got := balanceOf(owner); got != 0 {
		t.Errorf("after its second date the address shows %s CVN; want nothing", FormatUnits(got))
	}
	if coins := ListSpendableCoins(owner); len(coins) != 0 {
		t.Errorf("after its second date the wallet is offered %+v; want no coin", coins)
	}
	if got := vaultRecord(t) - vaultBefore - fromOthers; got != 10000 {
		t.Errorf("the vault received %d units from the small coin at its second date; want all 10000", got)
	}
	if recorded, kept := sweepRecordOf(12, key); !recorded || kept {
		t.Errorf("block 12's sweep recorded the coin: %v, as kept: %v; want recorded and not kept, so that removing the block puts it back and no later sweep looks for it", recorded, kept)
	}
	nothingCreatedOrLost(t, "after the small coin's second date")

	// Later dates find nothing of it.
	mineTo(t, timestamp, 22, testAddress("other"))
	for _, height := range []int64{17, 22} {
		if recorded, _ := sweepRecordOf(height, key); recorded {
			t.Errorf("block %d's sweep names a coin that was taken at block 12", height)
		}
	}
	nothingCreatedOrLost(t, "at the end")
}

// A coin that can lose one fifth and not a second. At its first date a fifth
// is set aside, like any other coin. At its second that fifth goes to the
// vault and the rest is set aside whole. At its third the rest goes too.
func TestASmallCoinLosesAFifthAndThenIsSetAsideWhole(t *testing.T) {
	// 0.00015 CVN. A fifth is 0.00003, leaving 0.00012, which is still a
	// coin; a fifth of that would leave 0.000096, which is not.
	timestamp, _, _, owner := aSmallCoin(t, 15000)
	key, _ := theCoinOf(t, owner)

	mineTo(t, timestamp, 7, testAddress("other"))
	wantCoin(t, "after its first date", owner, 12000, 3000, 7)

	mineTo(t, timestamp, 11, testAddress("other"))
	vaultBefore, fromOthers := vaultRecord(t), setAsideOnOtherCoinsOfAge(t, key, 7)
	mineNext(t, timestamp, testAddress("other")) // block 12
	wantCoin(t, "after its second date", owner, 0, 12000, 12)
	if got := vaultRecord(t) - vaultBefore - fromOthers; got != 3000 {
		t.Errorf("the vault received %d units from the small coin at its second date; want the 3000 set aside at its first, and nothing of what is set aside now", got)
	}
	if coins := ListSpendableCoins(owner); len(coins) != 1 || coins[0].Amount.Units() != 12000 || coins[0].HeldUnits != 12000 || coins[0].SweepAt != 17 {
		t.Errorf("after its second date the wallet is offered %+v; want the coin at 0.00012 CVN, all of it set aside, and block 17 as its date", coins)
	}
	nothingCreatedOrLost(t, "after the small coin's second date")

	mineTo(t, timestamp, 16, testAddress("other"))
	vaultBefore, fromOthers = vaultRecord(t), setAsideOnOtherCoinsOfAge(t, key, 12)
	mineNext(t, timestamp, testAddress("other")) // block 17
	if _, still := everyStoredCoin(t)[key]; still {
		t.Fatal("after its third date the small coin is still in the coin set")
	}
	if got := vaultRecord(t) - vaultBefore - fromOthers; got != 12000 {
		t.Errorf("the vault received %d units from the small coin at its third date; want the 12000 that were left", got)
	}
	nothingCreatedOrLost(t, "after the small coin's third date")
}

// The owner of a small coin loses nothing by coming back between its dates,
// and nothing by coming back in the very block of the second.
func TestTheOwnerOfASmallCoinSetAsideWholeTakesItBack(t *testing.T) {
	timestamp, privateKey, publicKey, owner := aSmallCoin(t, 10000)
	mineTo(t, timestamp, 7, testAddress("other"))
	wantCoin(t, "after its first date", owner, 0, 10000, 7)

	// A transfer must state what the coin gives: all of what is set aside.
	if verdict := verdictOnTransfer(t, spendStating(t, privateKey, publicKey, owner, 10000)); verdict != nil {
		t.Fatalf("a transfer spending the small coin for the 0.0001 CVN set aside on it was refused: %v", verdict)
	}
	if verdict := verdictOnTransfer(t, spendStating(t, privateKey, publicKey, owner, 10001)); verdict == nil {
		t.Error("a transfer stating one unit more than is set aside on the small coin was accepted")
	}

	// The wallet's own renewal, with no fee, sends it back to its address.
	renewal, err := BuildSignedRenewal(privateKey, publicKey, 0, ListSpendableCoins(owner))
	if err != nil {
		t.Fatalf("the wallet could not renew a small coin set aside whole: %v", err)
	}
	oldKey, _ := theCoinOf(t, owner)
	mineNext(t, timestamp, testAddress("other"), renewal) // block 8
	wantCoin(t, "after its owner renewed it", owner, 10000, 0, 8)

	// The old coin's second date passes and takes nothing.
	mineTo(t, timestamp, 12, testAddress("other"))
	wantCoin(t, "after the old coin's second date", owner, 10000, 0, 8)
	newKey, _ := theCoinOf(t, owner)
	for _, key := range []string{oldKey, newKey} {
		if recorded, _ := sweepRecordOf(12, key); recorded {
			t.Errorf("block 12's sweep recorded coin %s; the old coin was spent at block 8 and the new one is not due", key)
		}
	}
	if oldKey == newKey {
		t.Fatal("the renewal did not make a new coin")
	}
	nothingCreatedOrLost(t, "after the old coin's second date")

	// The new coin is set aside whole at its own first date, block 13. Its
	// owner comes back in block 18 itself, the block of its second date,
	// and still loses nothing: the sweep is the last thing a block does.
	mineTo(t, timestamp, 13, testAddress("other"))
	wantCoin(t, "after the new coin's first date", owner, 0, 10000, 13)
	mineTo(t, timestamp, 17, testAddress("other"))
	renewal, err = BuildSignedRenewal(privateKey, publicKey, 0, ListSpendableCoins(owner))
	if err != nil {
		t.Fatal(err)
	}
	mineNext(t, timestamp, testAddress("other"), renewal) // block 18
	wantCoin(t, "renewed in the block of its second date", owner, 10000, 0, 18)
	if got := balanceOf(owner); got != 10000 {
		t.Errorf("the owner has %s CVN after coming back in time twice; want all 0.0001", FormatUnits(got))
	}
	nothingCreatedOrLost(t, "at the end")
}

// Removing the block that took a small coin puts the coin back exactly as it
// was, with all of it set aside. A rival for that block's place is judged
// against the coins as they were before it, so it may still spend the coin.
func TestTakingASmallCoinIsUndoneWithItsBlock(t *testing.T) {
	timestamp, privateKey, publicKey, owner := aSmallCoin(t, 10000)
	key, _ := theCoinOf(t, owner)
	fingerprints := map[int64]string{2: coinSetFingerprint()}
	for height := int64(3); height <= 11; height++ {
		mineNext(t, timestamp, testAddress("other"))
		fingerprints[height] = coinSetFingerprint()
	}
	// Signed while the coin is still there, for a rival of block 12.
	rescue := spendStating(t, privateKey, publicKey, owner, 10000)
	mineNext(t, timestamp, testAddress("other")) // block 12 takes the coin
	fingerprints[12] = coinSetFingerprint()
	tip := GetLatestBlockInternal()
	if _, still := everyStoredCoin(t)[key]; still {
		t.Fatal("set-up: block 12 should have taken the small coin")
	}

	if verdict := verdictOnTransfer(t, rescue); verdict == nil {
		t.Error("a transfer spending a coin the sweep has taken was accepted")
	}
	_ = GlobalBoltEngine.View(func(dbTx *bbolt.Tx) error {
		lookup := mustLookupWithBlockUndone(dbTx, dbTx.Bucket(utxoBucket), tip)
		record, found := lookup(key)
		if !found || record.Amount.Units() != 0 || record.HeldUnits != 10000 || record.Age != 7 {
			t.Errorf("with block 12 undone the small coin reads %+v (found %v); want nought with 10000 set aside, age 7", record, found)
		}
		if _, _, verdict := checkTransferAgainstCoins(rescue, lookup, nil); verdict != nil {
			t.Errorf("a rival of block 12 could not spend the small coin that block 12 took: %v", verdict)
		}
		return nil
	})

	rollBackTo := func(height int64) []Block {
		t.Helper()
		StateMutex.Lock()
		removed := rollbackChainToHeightLocked(height)
		StateMutex.Unlock()
		if got := GetLatestBlockInternal().Index; got != height {
			t.Fatalf("the rollback stopped at block %d, want %d", got, height)
		}
		if coinSetFingerprint() != fingerprints[height] {
			t.Fatalf("rolling back to block %d did not give back the coins of block %d", height, height)
		}
		nothingCreatedOrLost(t, "after a rollback")
		return removed
	}
	putBack := func(height int64, removed []Block) {
		t.Helper()
		StateMutex.Lock()
		restoreChainLocked(height, removed)
		StateMutex.Unlock()
		if GetLatestBlockInternal().Hash != tip.Hash || coinSetFingerprint() != fingerprints[12] {
			t.Fatal("putting the blocks back did not give back the same chain and the same coins")
		}
		if _, still := everyStoredCoin(t)[key]; still {
			t.Fatal("putting block 12 back did not take the small coin again")
		}
	}

	// Back over block 12 alone: the coin is there again, all of it set aside.
	removed := rollBackTo(11)
	wantCoin(t, "with block 12 removed", owner, 0, 10000, 7)
	if got := balanceOf(owner); got != 10000 {
		t.Errorf("with block 12 removed the address shows %s CVN; want 0.0001", FormatUnits(got))
	}
	putBack(11, removed)
	if got := balanceOf(owner); got != 0 {
		t.Errorf("with block 12 back the address shows %s CVN; want nothing", FormatUnits(got))
	}

	// Back over both dates in one rollback.
	removed = rollBackTo(6)
	wantCoin(t, "with blocks 7 to 12 removed", owner, 10000, 0, 2)
	putBack(6, removed)
}

// A copy of the chain passes its checks with a small coin set aside whole in
// it, and after that coin has been taken: the quick check that adds the
// coins up, and the full one that works every block out again.
func TestABackupWithASmallCoinSetAsideWholePassesItsChecks(t *testing.T) {
	timestamp, _, _, owner := aSmallCoin(t, 10000)
	key, _ := theCoinOf(t, owner)
	genesis := buildGenesisBlock().Hash
	backups := map[string]string{}
	check := func(when string) {
		t.Helper()
		path, _, err := writeBackup(filepath.Join(t.TempDir(), "backups"), 7)
		if err != nil {
			t.Fatalf("%s: a backup did not pass its own check: %v", when, err)
		}
		if _, err := checkChainFile(path, genesis); err != nil {
			t.Errorf("%s: the backup failed the quick check: %v", when, err)
		}
		backups[when] = path
	}

	mineTo(t, timestamp, 8, testAddress("other"))
	wantCoin(t, "set-up", owner, 0, 10000, 7)
	check("with the small coin set aside whole")

	mineTo(t, timestamp, 13, testAddress("other"))
	if _, still := everyStoredCoin(t)[key]; still {
		t.Fatal("set-up: the small coin should have been taken at block 12")
	}
	check("after the small coin was taken")

	// The full check works every block out again, the sweeps with them,
	// and needs the program to have no chain of its own open.
	closeTheEngine(t)
	for when, path := range backups {
		if _, err := replayChainFile(path, genesis); err != nil {
			t.Errorf("%s: the backup failed the full check: %v", when, err)
		}
	}
}

// No rule makes a coin worth nothing, and the sweep takes a coin off the set
// when nothing is left of it. A record that says otherwise is damage, and
// the sweep stops at it instead of passing over it.
func TestACoinRecordedAsWorthNothingStopsTheSweep(t *testing.T) {
	onNetwork(t, "devnet")
	_, _, _, _, err := trySweepByHand(emptyDatabase(t), UTXORecord{Amount: UnitsAmount(0), Recipient: testAddress("by hand")})
	if err == nil || !strings.Contains(err.Error(), "worth nothing") {
		t.Errorf("the sweep of a coin record with no amount and nothing set aside: %v; want it refused as damage", err)
	}
}
