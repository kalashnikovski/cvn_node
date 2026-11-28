package node

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"go.etcd.io/bbolt"
)

// THE SMALLEST COIN: TESTS ADDED AFTER THE REVIEWERS' LOOK
//
// The first tests of the rule are in small_coin_sweep_test.go. Four reviewers
// then read the change and named what those tests would not notice: a block
// that spent a coin set aside whole being removed, a real rival block at the
// coin's second date, several small coins of one transfer meeting different
// ends in one block, a record whose mark of "kept" is wrong, and a transfer
// left waiting for a coin the sweep then takes. These are those tests.

// Removing a block that spent a coin set aside whole puts the coin back as
// it was: an amount of nought, all of it set aside. The record a block keeps
// of the coins it spent must hold such a coin like any other. The same for
// removing that block and the block of the sweep in one go, and for a copy
// of the chain that holds the block.
func TestRemovingABlockThatSpentASmallCoinSetAsideWholePutsItBack(t *testing.T) {
	timestamp, privateKey, publicKey, owner := aSmallCoin(t, 10000)
	key, _ := theCoinOf(t, owner)
	mineTo(t, timestamp, 7, testAddress("other"))
	atSeven, heldAtSeven := coinSetFingerprint(), heldOnCoins(t)
	wantCoin(t, "set-up", owner, 0, 10000, 7)

	renewal, err := BuildSignedRenewal(privateKey, publicKey, 0, ListSpendableCoins(owner))
	if err != nil {
		t.Fatal(err)
	}
	mineNext(t, timestamp, testAddress("other"), renewal) // block 8 spends the coin set aside whole
	tip, atEight := GetLatestBlockInternal(), coinSetFingerprint()
	if _, still := everyStoredCoin(t)[key]; still {
		t.Fatal("the spent small coin is still in the coin set")
	}
	wantCoin(t, "after the renewal", owner, 10000, 0, 8)

	StateMutex.Lock()
	removed := rollbackChainToHeightLocked(7)
	StateMutex.Unlock()
	if len(removed) != 1 {
		t.Fatalf("removing block 8 took off %d blocks", len(removed))
	}
	if coinSetFingerprint() != atSeven {
		t.Fatal("removing block 8 did not give back the coins of block 7")
	}
	wantCoin(t, "with block 8 removed", owner, 0, 10000, 7)
	if got := balanceOf(owner); got != 10000 {
		t.Errorf("with block 8 removed the address shows %s CVN; want 0.0001", FormatUnits(got))
	}
	if SetAsideTotalUnits() != heldAtSeven || heldOnCoins(t) != heldAtSeven {
		t.Errorf("with block 8 removed %s is counted as set aside; want %s", FormatUnits(SetAsideTotalUnits()), FormatUnits(heldAtSeven))
	}
	nothingCreatedOrLost(t, "with block 8 removed")
	for deadline := time.Now().Add(10 * time.Second); !isWaiting(renewal.ID); {
		if time.Now().After(deadline) {
			t.Fatal("the renewal of the removed block did not go back to waiting")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if verdict := verdictOnTransfer(t, renewal); verdict != nil {
		t.Errorf("with block 8 removed its renewal is no longer good: %v", verdict)
	}
	StateMutex.Lock()
	restoreChainLocked(7, removed)
	StateMutex.Unlock()
	if GetLatestBlockInternal().Hash != tip.Hash || coinSetFingerprint() != atEight {
		t.Fatal("putting block 8 back did not give back the same chain and coins")
	}

	// Both blocks in one go: the spending is undone, and then the sweep
	// that set the coin aside.
	StateMutex.Lock()
	removed = rollbackChainToHeightLocked(6)
	StateMutex.Unlock()
	if len(removed) != 2 {
		t.Fatalf("removing blocks 7 and 8 took off %d blocks", len(removed))
	}
	wantCoin(t, "with blocks 7 and 8 removed", owner, 10000, 0, 2)
	nothingCreatedOrLost(t, "with blocks 7 and 8 removed")
	StateMutex.Lock()
	restoreChainLocked(6, removed)
	StateMutex.Unlock()
	if GetLatestBlockInternal().Hash != tip.Hash || coinSetFingerprint() != atEight {
		t.Fatal("putting blocks 7 and 8 back did not give back the same chain and coins")
	}

	// A copy of a chain with a block that spent such a coin passes both
	// checks.
	genesis := buildGenesisBlock().Hash
	path, _, err := writeBackup(filepath.Join(t.TempDir(), "backups"), 7)
	if err != nil {
		t.Fatalf("a backup with a block that spent a small coin set aside whole did not pass its own check: %v", err)
	}
	if _, err := checkChainFile(path, genesis); err != nil {
		t.Errorf("the quick check refused it: %v", err)
	}
	closeTheEngine(t)
	if _, err := replayChainFile(path, genesis); err != nil {
		t.Errorf("the full check refused it: %v", err)
	}
}

// Two blocks compete for the place of a small coin's second date. One lets
// the coin be taken. The other holds its owner's renewal, and is the better
// of the two. The node has the first and is then given the second: the
// renewal must be judged against the coin as it was before the first block
// took it off the coin set, and the vault must not keep what the owner took
// back. Forty blocks are made so that, almost surely, some block with the
// renewal beats some block without it.
func TestRivalBlocksAtTheSecondDateOfASmallCoin(t *testing.T) {
	timestamp, privateKey, publicKey, owner := aSmallCoin(t, 10000)
	key, _ := theCoinOf(t, owner)
	mineTo(t, timestamp, 11, testAddress("other"))
	renewal, err := BuildSignedRenewal(privateKey, publicKey, 0, ListSpendableCoins(owner))
	if err != nil {
		t.Fatal(err)
	}
	*timestamp += 45
	type candidate struct {
		block    Block
		renewing bool
	}
	var candidates []candidate
	for i := 0; i < 20; i++ {
		candidates = append(candidates,
			candidate{mineTestBlock(t, *timestamp, testAddress(fmt.Sprintf("plain miner %d", i)), nil, 0), false},
			candidate{mineTestBlock(t, *timestamp, testAddress(fmt.Sprintf("renewing miner %d", i)), []Transaction{renewal}, 0), true})
	}
	sort.Slice(candidates, func(i, j int) bool { return siblingWins(candidates[i].block, candidates[j].block) })
	var plain, better *Block
	for i := 1; i < len(candidates) && plain == nil; i++ {
		if candidates[i].renewing {
			continue
		}
		for j := 0; j < i; j++ {
			if candidates[j].renewing {
				plain, better = &candidates[i].block, &candidates[j].block
				break
			}
		}
	}
	if plain == nil || !siblingWins(*better, *plain) {
		t.Fatal("the forty blocks did not fall in an order this test can use; run it again")
	}

	vaultBefore := vaultRecord(t)
	if !takenByTheNode(*plain) {
		t.Fatal("the block that lets the small coin be taken was refused")
	}
	if _, still := everyStoredCoin(t)[key]; still {
		t.Fatal("set-up: the plain block should have taken the small coin")
	}
	withTheCoin := vaultRecord(t) - vaultBefore // the 10000 and whatever else was due at block 12
	nothingCreatedOrLost(t, "with the plain block in place")

	if !takenByTheNode(*better) {
		t.Fatal("the rival with the owner's renewal was refused: it must be judged against the small coin as it was before the date")
	}
	wantCoin(t, "after the renewing rival took the place", owner, 10000, 0, 12)
	if got := vaultRecord(t) - vaultBefore; got != withTheCoin-10000 {
		t.Errorf("the vault gained %d units with the renewing rival in place; want %d, the same without the 10000 the owner took back", got, withTheCoin-10000)
	}
	if got := balanceOf(owner); got != 10000 {
		t.Errorf("the owner shows %s CVN; want 0.0001", FormatUnits(got))
	}
	if SetAsideTotalUnits() != heldOnCoins(t) {
		t.Errorf("the program counts %s set aside and the coins hold %s", FormatUnits(SetAsideTotalUnits()), FormatUnits(heldOnCoins(t)))
	}
	nothingCreatedOrLost(t, "with the renewing rival in place")

	atRest := coinSetFingerprint()
	if SaveBlockToStorageInternal(*plain) {
		t.Fatal("the losing rival was stored")
	}
	if coinSetFingerprint() != atRest {
		t.Fatal("offering the losing rival changed the coins")
	}
}

// One transfer pays four coins to one address: two too small to lose a
// fifth, one that can lose one fifth and no more, and an ordinary one. They
// share their dates. At the second, in one block, the owner spends two of
// them with a fee, one is taken, and one has a new fifth set aside. Each has
// its own end, the vault receives exactly what was left unclaimed, and the
// coins recorded beside the one that was taken are still looked at one date
// later. Then all of it is removed and put back.
func TestSmallCoinsOfOneTransferEachHaveTheirOwnFate(t *testing.T) {
	timestamp := startSweepChain(t)
	payerPrivate, payerPublic, payer, err := GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	ownerPrivate, ownerPublic, owner, err := GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	mineNext(t, timestamp, payer) // block 1
	source := ListSpendableCoins(payer)
	if len(source) != 1 {
		t.Fatalf("the payer holds %d coins, want one", len(source))
	}
	// Set aside whole; set aside whole, by one unit; a fifth and then
	// whole; an ordinary coin.
	amounts := []int64{10000, 12498, 15000, cvn("1")}
	var outputs []UTXOOutput
	var paid int64
	for _, units := range amounts {
		outputs = append(outputs, UTXOOutput{Recipient: owner, Amount: UnitsAmount(units)})
		paid += units
	}
	outputs = append(outputs, UTXOOutput{Recipient: payer, Amount: UnitsAmount(source[0].Amount.Units() - paid)})
	pay, err := signTransfer(payerPrivate, payerPublic, payer, []UTXOInput{walletInput(source[0])}, outputs, 0)
	if err != nil {
		t.Fatal(err)
	}
	mineNext(t, timestamp, testAddress("other"), pay) // block 2
	keys := make([]string, len(amounts))
	for i := range amounts {
		keys[i] = utxoKey(pay.ID, i)
	}
	at := func(when, key string, amount, held, age int64) {
		t.Helper()
		coin, there := everyStoredCoin(t)[key]
		if !there || coin.Amount != amount || coin.Held != held || coin.Age != age {
			t.Fatalf("%s: coin %s is %+v (there: %v); want %d with %d set aside, age %d", when, key, coin, there, amount, held, age)
		}
	}
	gone := func(when, key string) {
		t.Helper()
		if _, there := everyStoredCoin(t)[key]; there {
			t.Fatalf("%s: coin %s is still in the coin set", when, key)
		}
	}

	mineTo(t, timestamp, 7, testAddress("other"))
	at("first date", keys[0], 0, 10000, 7)
	at("first date", keys[1], 0, 12498, 7)
	at("first date", keys[2], 12000, 3000, 7)
	at("first date", keys[3], cvn("0.8"), cvn("0.2"), 7)
	if got := balanceOf(owner); got != paid {
		t.Errorf("after the first date the owner shows %s; want %s", FormatUnits(got), FormatUnits(paid))
	}
	nothingCreatedOrLost(t, "after the first date")

	// Block 12, the second date of all four. The owner spends the first
	// and the third together, with a fee. The second is taken. The fourth
	// has a new fifth set aside, in the same record as the one taken.
	mineTo(t, timestamp, 11, testAddress("other"))
	var spend []SpendableCoin
	for _, coin := range ListSpendableCoins(owner) {
		if coin.TxID == pay.ID && (coin.Index == 0 || coin.Index == 2) {
			spend = append(spend, coin)
		}
	}
	if len(spend) != 2 {
		t.Fatalf("the wallet offers %d of the two coins to spend", len(spend))
	}
	renewal, err := BuildSignedRenewal(ownerPrivate, ownerPublic, 5000, spend)
	if err != nil {
		t.Fatal(err)
	}
	atEleven := coinSetFingerprint()
	var leaving int64 // set aside at block 7 on every coin the owner does not spend at block 12
	for key, coin := range everyStoredCoin(t) {
		if coin.Age == 7 && key != keys[0] && key != keys[2] {
			leaving += coin.Held
		}
	}
	vaultBefore := vaultRecord(t)
	mineNext(t, timestamp, testAddress("other"), renewal) // block 12
	if got := vaultRecord(t) - vaultBefore; got != leaving {
		t.Errorf("the vault received %d units at block 12; want %d: the second coin whole, the fourth's fifth, and nothing of the coins spent", got, leaving)
	}
	gone("block 12", keys[0])
	gone("block 12", keys[1])
	gone("block 12", keys[2])
	at("block 12", keys[3], cvn("0.64"), cvn("0.16"), 12)
	var renewed string
	for key, coin := range everyStoredCoin(t) {
		if coin.Recipient == owner && key != keys[3] {
			if renewed != "" {
				t.Fatal("the owner holds more than two coins after block 12")
			}
			renewed = key
		}
	}
	at("block 12", renewed, 20000, 0, 12) // 10000 and 15000, less the fee of 5000
	for i, want := range []struct{ recorded, kept bool }{{false, false}, {true, false}, {false, false}, {true, true}} {
		if recorded, kept := sweepRecordOf(12, keys[i]); recorded != want.recorded || kept != want.kept {
			t.Errorf("block 12's sweep recorded coin %d: %v, as kept: %v; want %v and %v", i, recorded, kept, want.recorded, want.kept)
		}
	}
	if got := balanceOf(owner); got != cvn("0.8")+20000 {
		t.Errorf("after block 12 the owner shows %s", FormatUnits(got))
	}
	nothingCreatedOrLost(t, "after block 12")

	// Block 17: the coins recorded beside the one that was taken are
	// looked at again.
	mineTo(t, timestamp, 17, testAddress("other"))
	at("block 17", keys[3], cvn("0.512"), cvn("0.128"), 17)
	at("block 17", renewed, 16000, 4000, 17)
	nothingCreatedOrLost(t, "after block 17")

	atSeventeen, tip := coinSetFingerprint(), GetLatestBlockInternal()
	StateMutex.Lock()
	removed := rollbackChainToHeightLocked(11)
	StateMutex.Unlock()
	if coinSetFingerprint() != atEleven {
		t.Fatal("removing the blocks above block 11 did not give back the coins of block 11")
	}
	at("block 11", keys[0], 0, 10000, 7)
	at("block 11", keys[1], 0, 12498, 7)
	at("block 11", keys[2], 12000, 3000, 7)
	at("block 11", keys[3], cvn("0.8"), cvn("0.2"), 7)
	nothingCreatedOrLost(t, "with the blocks removed")
	StateMutex.Lock()
	restoreChainLocked(11, removed)
	StateMutex.Unlock()
	if GetLatestBlockInternal().Hash != tip.Hash || coinSetFingerprint() != atSeventeen {
		t.Fatal("putting the blocks back did not give back the same chain and coins")
	}
}

// A sweep's record marks each coin as kept or not. A coin wrongly marked as
// not kept would never be looked at again on that node, while every sum
// stayed right: no count of coins would show it. So the mark is held to the
// coin beside it, and a file whose record disagrees is damaged. The quick
// check and the full check both refuse it.
func TestASweepRecordThatSaysKeptCoinsWereTakenIsDamage(t *testing.T) {
	timestamp, _, _, _ := aSmallCoin(t, 10000)
	mineTo(t, timestamp, 8, testAddress("other")) // block 7 swept coins and kept every one
	path, _, err := writeBackup(filepath.Join(t.TempDir(), "backups"), 7)
	if err != nil {
		t.Fatal(err)
	}
	db, err := bbolt.Open(path, 0600, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = db.Update(func(dbTx *bbolt.Tx) error {
		records := mustLoadSweepRecords(dbTx, 7)
		if len(records) == 0 {
			return fmt.Errorf("set-up: block 7's sweep recorded nothing")
		}
		for i := range records {
			if !records[i].Kept {
				return fmt.Errorf("set-up: block 7's sweep took coin %s", records[i].Key)
			}
			records[i].Kept = false
		}
		raw, err := json.Marshal(records)
		if err != nil {
			return err
		}
		if err := dbTx.Bucket(sweepBucket).Put(chainWorkKey(7), raw); err != nil {
			return err
		}
		if _, err := loadSweepRecords(dbTx, 7); err == nil {
			return fmt.Errorf("the altered record was read as a sound one")
		}
		return nil
	})
	if closeErr := db.Close(); err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
	genesis := buildGenesisBlock().Hash
	if _, err := checkChainFile(path, genesis); err == nil {
		t.Error("a file whose sweep record says its kept coins were taken passed the quick check")
	}
	closeTheEngine(t)
	if _, err := replayChainFile(path, genesis); err == nil {
		t.Error("a file whose sweep record says its kept coins were taken passed the full check")
	}
}

// A transfer left waiting for a small coin is no longer good once the sweep
// has taken the coin. A miner filling its next block leaves it out, the node
// stops keeping it, and it is not taken in again.
func TestAWaitingTransferForASmallCoinTheSweepTakesIsDropped(t *testing.T) {
	timestamp, privateKey, publicKey, owner := aSmallCoin(t, 10000)
	mineTo(t, timestamp, 11, testAddress("other"))
	renewal, err := BuildSignedRenewal(privateKey, publicKey, 0, ListSpendableCoins(owner))
	if err != nil {
		t.Fatal(err)
	}
	if err := AdmitTransactionToMempool(renewal); err != nil {
		t.Fatalf("set-up: the renewal of a small coin set aside whole was not taken among those waiting: %v", err)
	}
	if chosen, _ := SelectMempoolTransactionsForBlock(10); len(chosen) != 1 || chosen[0].ID != renewal.ID {
		t.Fatalf("set-up: a miner would choose %d transfers; want the renewal", len(chosen))
	}
	mineNext(t, timestamp, testAddress("other")) // block 12, mined by someone who left it out, takes the coin
	if chosen, _ := SelectMempoolTransactionsForBlock(10); len(chosen) != 0 {
		t.Errorf("a miner would put in %d transfer(s) spending a coin that is gone", len(chosen))
	}
	if isWaiting(renewal.ID) {
		t.Error("the node still keeps a transfer for a coin the sweep took")
	}
	if err := AdmitTransactionToMempool(renewal); err == nil {
		t.Error("a transfer spending a coin the sweep took was taken among those waiting")
	}
	nothingCreatedOrLost(t, "at the end")
}

// On figures where the smallest coin allowed is under the sweep's divisor, a
// coin's fifth can round down to nothing. No network has such figures. If
// one ever did, such a coin must still be one the sweep can do something
// with: it is set aside whole, like any other coin that cannot lose a fifth,
// and is never a valid coin that stops every node at its date.
func TestACoinWhoseFifthRoundsDownToNothingIsSetAsideWhole(t *testing.T) {
	startSweepChain(t)
	saved := Params.Economics
	t.Cleanup(func() { Params.Economics = saved })
	economics := *Params.Economics
	economics.MinOutputUnits = 1
	Params.Economics = &economics
	for _, units := range []int64{1, 2, 3, 4} {
		if swept, kept := sweepAmounts(units); swept != units || kept != 0 {
			t.Errorf("a coin of %d units: %d set aside and %d left; want all of it set aside", units, swept, kept)
		}
	}
	for units, want := range map[int64][2]int64{5: {1, 4}, 9: {1, 8}, 10: {2, 8}} {
		if swept, kept := sweepAmounts(units); swept != want[0] || kept != want[1] {
			t.Errorf("a coin of %d units: %d set aside and %d left; want %d and %d", units, swept, kept, want[0], want[1])
		}
	}
}

// The pool does not pay from a coin whose record has less than nothing set
// aside, whatever the record adds up to.
func TestThePoolDoesNotSpendACoinWithLessThanNothingSetAside(t *testing.T) {
	startTestChain(t, "devnet")
	savedPool := poolAddress
	poolAddress = testAddress("the pool")
	t.Cleanup(func() { poolAddress = savedPool })
	timestamp := Params.GenesisTimestamp + 145
	extendTestChain(t, timestamp, poolAddress, nil) // block 1
	coin := poolCoin{TxID: GetBlockByHeightFromDB(1).Transactions[0].ID, Index: 0, Units: cvn("50")}
	if !poolCoinUsable(coin) {
		t.Fatal("set-up: the pool would not spend its own new coin")
	}
	coin.Units = cvn("50") - 1
	raw, _ := json.Marshal(UTXORecord{Amount: UnitsAmount(cvn("50")), Recipient: poolAddress, Age: 1, HeldUnits: -1})
	if err := GlobalBoltEngine.Update(func(dbTx *bbolt.Tx) error {
		return dbTx.Bucket(utxoBucket).Put([]byte(coin.key()), raw)
	}); err != nil {
		t.Fatal(err)
	}
	if poolCoinUsable(coin) {
		t.Error("the pool would spend a coin with less than nothing set aside")
	}
}

// The wallet does not tell the owner of a coin too small to lose a fifth
// that a fifth of it will be set aside. It says all of it will be.
func TestTheWalletSaysASmallCoinWillBeSetAsideWhole(t *testing.T) {
	startSweepChain(t)
	small := []SpendableCoin{{TxID: "TX_small", Index: 0, Amount: UnitsAmount(10000), SweepAt: 7}}
	lines := strings.Join(describeCoinDates(small, 2, true), "\n")
	if strings.Contains(lines, "a fifth of it is set aside") || !strings.Contains(lines, "all of it is set aside") || !strings.Contains(lines, "block #7") {
		t.Errorf("of a coin of 0.0001 CVN the wallet says:\n%s\nwant block 7 and that all of it is set aside", lines)
	}
	large := []SpendableCoin{{TxID: "TX_large", Index: 0, Amount: UnitsAmount(cvn("50")), SweepAt: 7}}
	lines = strings.Join(describeCoinDates(large, 2, true), "\n")
	if !strings.Contains(lines, "a fifth of it is set aside") || strings.Contains(lines, "all of it") {
		t.Errorf("of a coin of 50 CVN the wallet says:\n%s\nwant that a fifth of it is set aside", lines)
	}
	// With both, the line is about the coin whose date comes first.
	both := []SpendableCoin{large[0], {TxID: "TX_small", Index: 0, Amount: UnitsAmount(10000), SweepAt: 6}}
	lines = strings.Join(describeCoinDates(both, 2, true), "\n")
	if !strings.Contains(lines, "block #6") || !strings.Contains(lines, "all of it is set aside") {
		t.Errorf("of a small coin due first and a large one after it the wallet says:\n%s", lines)
	}
	// A small coin noted first does not colour the line of a large coin
	// whose date comes before it.
	later := []SpendableCoin{small[0], {TxID: "TX_large", Index: 0, Amount: UnitsAmount(cvn("50")), SweepAt: 6}}
	lines = strings.Join(describeCoinDates(later, 2, true), "\n")
	if !strings.Contains(lines, "block #6") || !strings.Contains(lines, "a fifth of it is set aside") || strings.Contains(lines, "all of") {
		t.Errorf("of a large coin due first and a small one after it the wallet says:\n%s", lines)
	}
	// Coins made by one transfer share a date. Whichever the wallet is
	// given first, the other must not go unsaid. (An outside reviewer
	// found the small one hidden behind the large one.)
	for _, shared := range [][]SpendableCoin{{large[0], small[0]}, {small[0], large[0]}} {
		lines = strings.Join(describeCoinDates(shared, 2, true), "\n")
		if !strings.Contains(lines, "Oldest coins: at the end of block #7") ||
			!strings.Contains(lines, "a fifth of each is set aside") ||
			!strings.Contains(lines, "all of any coin too small to lose a fifth") {
			t.Errorf("of a large coin and a small one with the same date the wallet says:\n%s\nwant both said", lines)
		}
	}
	// Two large coins of one date are still spoken of as before.
	two := []SpendableCoin{large[0], {TxID: "TX_large", Index: 1, Amount: UnitsAmount(cvn("1")), SweepAt: 7}}
	lines = strings.Join(describeCoinDates(two, 2, true), "\n")
	if !strings.Contains(lines, "a fifth of it is set aside") || strings.Contains(lines, "all of") {
		t.Errorf("of two large coins with the same date the wallet says:\n%s", lines)
	}
}

// The same on a chain: one transfer pays an owner a coin of 0.01 CVN and a
// coin of 0.0001 CVN, so both reach their date at one block, and the list
// the wallet is given puts the larger first.
func TestTheWalletSaysBothWhenASmallAndALargeCoinShareADate(t *testing.T) {
	timestamp := startSweepChain(t)
	payerPriv, payerPub, payer, err := GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	_, _, owner, err := GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	mineNext(t, timestamp, payer) // block 1: 50 CVN
	source := ListSpendableCoins(payer)
	if len(source) != 1 {
		t.Fatalf("the payer has %d coins, want 1", len(source))
	}
	const largeUnits, smallUnits = int64(1000000), int64(10000)
	pay, err := signTransfer(payerPriv, payerPub, payer, []UTXOInput{walletInput(source[0])}, []UTXOOutput{
		{Recipient: owner, Amount: UnitsAmount(largeUnits)},
		{Recipient: owner, Amount: UnitsAmount(smallUnits)},
		{Recipient: payer, Amount: UnitsAmount(source[0].Amount.Units() - largeUnits - smallUnits)},
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	mineNext(t, timestamp, testAddress("other"), pay) // block 2: both coins are due at block 7

	coins := ListSpendableCoins(owner)
	if len(coins) != 2 || coins[0].SweepAt != 7 || coins[1].SweepAt != 7 {
		t.Fatalf("the owner's coins are %+v, want two that are due at block 7", coins)
	}
	lines := strings.Join(describeCoinDates(coins, 2, true), "\n")
	if !strings.Contains(lines, "block #7") || !strings.Contains(lines, "a fifth of each is set aside") ||
		!strings.Contains(lines, "all of any coin too small to lose a fifth") {
		t.Errorf("the wallet says:\n%s\nwant that at block 7 a fifth is set aside and all of the small coin", lines)
	}

	// And what the wallet said is what happens at block 7. (The wallet's
	// list gives each coin's amount as what spending it gives, with what
	// is set aside counted in.)
	mineTo(t, timestamp, 7, testAddress("other"))
	var sawFifth, sawWhole bool
	for _, coin := range ListSpendableCoins(owner) {
		switch {
		case coin.Amount.Units() == largeUnits && coin.HeldUnits == largeUnits/5:
			sawFifth = true
		case coin.Amount.Units() == smallUnits && coin.HeldUnits == smallUnits:
			sawWhole = true
		}
	}
	if !sawFifth || !sawWhole {
		t.Errorf("after block 7 the owner's coins are %+v, want one with a fifth set aside and one set aside whole", ListSpendableCoins(owner))
	}
}
