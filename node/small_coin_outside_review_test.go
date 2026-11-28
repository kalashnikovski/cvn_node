package node

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"go.etcd.io/bbolt"
)

// THE SMALLEST COIN: TESTS ADDED AFTER AN OUTSIDE REVIEW
//
// An outside reviewer named four things the tests of the rule did not cover:
// a record marked as kept beside a coin with nothing left but what is set
// aside, a coin of a few units whose fifth is nothing, the record the program
// before this rule left behind, and what an owner sees and does through the
// node with a coin set aside whole. These are those tests.

// The sweep marks a coin as kept when it still has an amount, and as taken
// when it has none. A record that marks a coin with nothing but what is set
// aside as kept is damage, as is a record of a coin worth nothing. A node that
// passed over either would stop looking at that coin, or would carry a record
// no other node has. The record is refused wherever it is read: on its own,
// when a block is removed, when the next sweep looks for the coin, and in the
// quick and the full check of a copy of the chain.
func TestASweepRecordThatSaysATakenCoinWasKeptIsDamage(t *testing.T) {
	cases := []struct {
		name  string
		spoil func(record SweptCoin) SweptCoin
	}{
		{"marked kept, with an amount of nought and all of it set aside", func(record SweptCoin) SweptCoin {
			record.Kept = true
			return record
		}},
		{"worth nothing, marked kept", func(record SweptCoin) SweptCoin {
			record.Before.Amount, record.Before.HeldUnits, record.Kept = UnitsAmount(0), 0, true
			return record
		}},
		{"worth nothing, marked not kept", func(record SweptCoin) SweptCoin {
			record.Before.Amount, record.Before.HeldUnits, record.Kept = UnitsAmount(0), 0, false
			return record
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			timestamp, _, _, owner := aSmallCoin(t, 10000)
			key, _ := theCoinOf(t, owner)
			mineTo(t, timestamp, 12, testAddress("other")) // block 12 takes the coin
			if recorded, kept := sweepRecordOf(12, key); !recorded || kept {
				t.Fatalf("set-up: block 12's sweep recorded the coin: %v, as kept: %v; want recorded and not kept", recorded, kept)
			}
			genesis := buildGenesisBlock().Hash
			path, _, err := writeBackup(filepath.Join(t.TempDir(), "backups"), 7)
			if err != nil {
				t.Fatal(err)
			}

			// Spoil the coin's record in the chain and in its copy.
			spoil := func(db *bbolt.DB) {
				t.Helper()
				err := db.Update(func(dbTx *bbolt.Tx) error {
					records := mustLoadSweepRecords(dbTx, 12)
					changed := false
					for i := range records {
						if records[i].Key == key {
							records[i] = c.spoil(records[i])
							changed = true
						}
					}
					if !changed {
						return fmt.Errorf("set-up: block 12's sweep has no record of coin %s", key)
					}
					raw, err := json.Marshal(records)
					if err != nil {
						return err
					}
					return dbTx.Bucket(sweepBucket).Put(chainWorkKey(12), raw)
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			spoil(GlobalBoltEngine)
			copyDB, err := bbolt.Open(path, 0600, nil)
			if err != nil {
				t.Fatal(err)
			}
			spoil(copyDB)
			if err := copyDB.Close(); err != nil {
				t.Fatal(err)
			}

			tip := GetLatestBlockInternal()
			_ = GlobalBoltEngine.View(func(dbTx *bbolt.Tx) error {
				if _, err := loadSweepRecords(dbTx, 12); err == nil {
					t.Error("the spoiled record was read as a sound one")
				}
				if _, err := lookupWithBlockUndone(dbTx, dbTx.Bucket(utxoBucket), tip); err == nil {
					t.Error("block 12 was looked at as if removed, on a record that is damaged")
				}
				return nil
			})

			// Removing block 12 needs its record. It must refuse, and leave
			// the chain as it was.
			StateMutex.Lock()
			removed := rollbackChainToHeightLocked(11)
			StateMutex.Unlock()
			if len(removed) != 0 || GetLatestBlockInternal().Hash != tip.Hash {
				t.Errorf("removing block 12 went on with a damaged record: %d blocks taken off", len(removed))
			}

			// One interval later the sweep looks at the coins recorded at
			// block 12. It must refuse the block that would do so.
			mineTo(t, timestamp, 16, testAddress("other"))
			*timestamp += 45
			block17 := mineTestBlock(t, *timestamp, testAddress("other"), nil, 0)
			if SaveBlockToStorageInternal(block17) {
				t.Error("block 17 was stored although the record of block 12's sweep is damaged")
			}

			if _, err := checkChainFile(path, genesis); err == nil {
				t.Error("a copy with the spoiled record passed the quick check")
			}
			closeTheEngine(t)
			if _, err := replayChainFile(path, genesis); err == nil {
				t.Error("a copy with the spoiled record passed the full check")
			}
		})
	}
}

// On figures where the smallest coin allowed is one unit, a coin of one to
// four units has a fifth that rounds down to nothing. No network has such
// figures. If one did, the coin goes through the real sweep like any other
// that cannot lose a fifth: set aside whole at its first date, still its
// owner's, and taken at its second, with the vault receiving exactly it.
func TestACoinOfAFewUnitsIsSetAsideWholeAndThenTaken(t *testing.T) {
	for units := int64(1); units <= 4; units++ {
		t.Run(fmt.Sprintf("%d units", units), func(t *testing.T) {
			timestamp := startSweepChain(t)
			saved := Params.Economics
			t.Cleanup(func() { Params.Economics = saved })
			economics := *Params.Economics
			economics.MinOutputUnits = 1
			Params.Economics = &economics

			payerPrivate, payerPublic, payer, err := GenerateKeyPair()
			if err != nil {
				t.Fatal(err)
			}
			ownerPrivate, ownerPublic, owner, err := GenerateKeyPair()
			if err != nil {
				t.Fatal(err)
			}
			mineNext(t, timestamp, payer) // block 1
			pay, err := BuildSignedTransfer(payerPrivate, payerPublic, owner, units, 0, ListSpendableCoins(payer))
			if err != nil {
				t.Fatal(err)
			}
			mineNext(t, timestamp, testAddress("other"), pay) // block 2
			key, _ := theCoinOf(t, owner)
			wantCoin(t, "when made", owner, units, 0, 2)

			// Its first date. After every block the coins, what is set aside
			// and the vault are what was issued.
			for GetLatestBlockInternal().Index < 7 {
				mineNext(t, timestamp, testAddress("other"))
				nothingCreatedOrLost(t, fmt.Sprintf("at block %d", GetLatestBlockInternal().Index))
			}
			wantCoin(t, "at its first date", owner, 0, units, 7)
			if got := balanceOf(owner); got != units {
				t.Errorf("at its first date the owner shows %d units; want %d", got, units)
			}
			coins := ListSpendableCoins(owner)
			if len(coins) != 1 || coins[0].Amount.Units() != units || coins[0].HeldUnits != units || coins[0].SweepAt != 12 {
				t.Fatalf("at its first date the wallet is offered %+v; want the coin of %d units, all set aside, with block 12 as its date", coins, units)
			}
			// Its owner can still take it back: the wallet builds a renewal
			// with no fee, and the rules accept it. (It is not mined here,
			// so that the coin goes on to its second date.)
			renewal, err := BuildSignedRenewal(ownerPrivate, ownerPublic, 0, coins)
			if err != nil {
				t.Fatalf("the wallet could not renew a coin of %d units set aside whole: %v", units, err)
			}
			if verdict := verdictOnTransfer(t, renewal); verdict != nil {
				t.Errorf("the rules refuse the renewal of a coin of %d units set aside whole: %v", units, verdict)
			}

			// Its second date.
			mineTo(t, timestamp, 11, testAddress("other"))
			nothingCreatedOrLost(t, "at block 11")
			atEleven, vaultBefore, fromOthers := coinSetFingerprint(), vaultRecord(t), setAsideOnOtherCoinsOfAge(t, key, 7)
			mineNext(t, timestamp, testAddress("other")) // block 12
			tip, atTwelve := GetLatestBlockInternal(), coinSetFingerprint()
			if _, still := everyStoredCoin(t)[key]; still {
				t.Fatal("at its second date the coin is still in the coin set")
			}
			if got := vaultRecord(t) - vaultBefore - fromOthers; got != units {
				t.Errorf("the vault received %d units from the coin at its second date; want %d", got, units)
			}
			if got := balanceOf(owner); got != 0 {
				t.Errorf("after its second date the owner shows %d units; want nothing", got)
			}
			nothingCreatedOrLost(t, "at block 12")

			// Removing block 12 gives the coin back, all of it set aside.
			StateMutex.Lock()
			removed := rollbackChainToHeightLocked(11)
			StateMutex.Unlock()
			if len(removed) != 1 || coinSetFingerprint() != atEleven {
				t.Fatalf("removing block 12 took off %d blocks and did not give back the coins of block 11", len(removed))
			}
			wantCoin(t, "with block 12 removed", owner, 0, units, 7)
			nothingCreatedOrLost(t, "with block 12 removed")

			// Putting block 12 back takes the coin again, and the coins are
			// what they were after it the first time.
			StateMutex.Lock()
			restoreChainLocked(11, removed)
			StateMutex.Unlock()
			if GetLatestBlockInternal().Hash != tip.Hash || coinSetFingerprint() != atTwelve {
				t.Fatal("putting block 12 back did not give back the same chain and coins")
			}
			if _, still := everyStoredCoin(t)[key]; still {
				t.Error("with block 12 put back the coin is in the coin set again")
			}
			nothingCreatedOrLost(t, "with block 12 put back")
		})
	}
}

// The program before this rule, at the date of a coin that had 3000 units set
// aside and an amount of 12000 too small for a new fifth, took the 3000 to the
// vault and wrote the coin back as an amount of 12000 with nothing set aside,
// and a record of that sweep that said the coin was kept. That is a state this
// program can find in a chain it is given. It must read the record, find the
// coin at its next date and set all of it aside, and take it one date later.
func TestARecordOfTheOlderProgramIsReadAndItsCoinFoundAgain(t *testing.T) {
	timestamp, _, _, owner := aSmallCoin(t, 15000) // first date block 7: 12000 with 3000 set aside
	key, _ := theCoinOf(t, owner)
	mineTo(t, timestamp, 12, testAddress("other")) // the second date
	// What this program wrote at block 12 is put back as the older program
	// wrote it: the coin kept, with nothing set aside and its age that block,
	// and the record naming the coin as it was and as kept. The 3000 went to
	// the vault in both.
	err := GlobalBoltEngine.Update(func(dbTx *bbolt.Tx) error {
		raw, err := json.Marshal(UTXORecord{Amount: UnitsAmount(12000), Recipient: owner, Age: 12})
		if err != nil {
			return err
		}
		if err := dbTx.Bucket(utxoBucket).Put([]byte(key), raw); err != nil {
			return err
		}
		records := mustLoadSweepRecords(dbTx, 12)
		changed := false
		for i := range records {
			if records[i].Key == key {
				records[i].Before = UTXORecord{Amount: UnitsAmount(12000), Recipient: owner, Age: 7, HeldUnits: 3000}
				records[i].Kept = true
				changed = true
			}
		}
		if !changed {
			return fmt.Errorf("set-up: block 12's sweep has no record of coin %s", key)
		}
		return storeSweepRecords(dbTx, 12, records)
	})
	if err != nil {
		t.Fatal(err)
	}
	wantCoin(t, "as the older program left it", owner, 12000, 0, 12)
	nothingCreatedOrLost(t, "with the older program's record")
	// The check a node makes of its coins when it starts passes on this
	// state, as it did under the older program.
	if err := GlobalBoltEngine.View(func(dbTx *bbolt.Tx) error { return storedCoinsAddUp(dbTx, 12) }); err != nil {
		t.Errorf("the check at start refuses the coins as the older program left them: %v", err)
	}
	err = GlobalBoltEngine.View(func(dbTx *bbolt.Tx) error {
		records, err := loadSweepRecords(dbTx, 12)
		if err != nil {
			return err
		}
		for _, record := range records {
			if record.Key == key {
				return nil
			}
		}
		return fmt.Errorf("the record of the coin is not among those read")
	})
	if err != nil {
		t.Fatalf("the record the older program wrote was refused: %v", err)
	}

	// One date later the coin is found and all of it is set aside.
	mineTo(t, timestamp, 17, testAddress("other"))
	wantCoin(t, "one date after the older program's record", owner, 0, 12000, 17)
	nothingCreatedOrLost(t, "at block 17")

	// One date after that it is taken, and the vault has all of it.
	mineTo(t, timestamp, 21, testAddress("other"))
	vaultBefore, fromOthers := vaultRecord(t), setAsideOnOtherCoinsOfAge(t, key, 17)
	mineNext(t, timestamp, testAddress("other")) // block 22
	if _, still := everyStoredCoin(t)[key]; still {
		t.Fatal("two dates after the older program's record the coin is still in the coin set")
	}
	if got := vaultRecord(t) - vaultBefore - fromOthers; got != 12000 {
		t.Errorf("the vault received %d units from the coin; want all 12000", got)
	}
	nothingCreatedOrLost(t, "at block 22")
}

// A coin set aside whole is its owner's, and the node says so to whoever asks:
// the lists of coins and of addresses, the audit of the address and the total
// set aside that the newest block reports. The wallet renews it with no fee,
// the rules accept the renewal, and once it is mined the owner has a new coin
// of 0.0001 CVN with nothing set aside.
func TestAnOwnerSeesAndRenewsACoinSetAsideWholeThroughTheNode(t *testing.T) {
	timestamp, privateKey, publicKey, owner := aSmallCoin(t, 10000)
	serveTheWallet(t)
	mineTo(t, timestamp, 7, testAddress("other"))
	wantCoin(t, "at its first date", owner, 0, 10000, 7)
	api := syncAPI()
	get := func(path string, into any) {
		t.Helper()
		recorder := httptest.NewRecorder()
		api.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s answered %d: %s", path, recorder.Code, recorder.Body.String())
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), into); err != nil {
			t.Fatalf("%s gave an answer that cannot be read: %v", path, err)
		}
	}

	if got := balanceOf(owner); got != 10000 {
		t.Errorf("the owner's balance is %d units; want 10000, which is set aside and still theirs", got)
	}
	var spendable []SpendableCoin
	get("/utxos?address="+owner, &spendable)
	if len(spendable) != 1 || spendable[0].Amount.Units() != 10000 || spendable[0].HeldUnits != 10000 || spendable[0].SweepAt != 12 {
		t.Errorf("/utxos gave %+v; want the one coin of 10000 units, all set aside, with block 12 as its date", spendable)
	}
	var addresses map[string]float64
	get("/addresses", &addresses)
	if addresses[owner] != UnitsAmount(10000).CVN() {
		t.Errorf("/addresses shows the owner with %v CVN; want %v", addresses[owner], UnitsAmount(10000).CVN())
	}
	var audit struct {
		BalanceUnits int64 `json:"balance_units"`
		Exists       bool  `json:"exists"`
	}
	get("/audit?address="+owner, &audit)
	if !audit.Exists || audit.BalanceUnits != 10000 {
		t.Errorf("/audit gave %+v; want the address to exist with 10000 units", audit)
	}
	var block struct {
		HeldUnits int64 `json:"held_units"`
	}
	get("/block", &block)
	if block.HeldUnits < 10000 || block.HeldUnits != SetAsideTotalUnits() || block.HeldUnits != heldOnCoins(t) {
		t.Errorf("/block reports %d units set aside; want at least 10000, as the program counts (%d) and the coins hold (%d)", block.HeldUnits, SetAsideTotalUnits(), heldOnCoins(t))
	}

	result, err := RenewCoinsFromWallet(privateKey, publicKey, 0, false)
	if err != nil {
		t.Fatalf("the wallet could not renew a coin set aside whole: %v", err)
	}
	if len(result.Transfers) != 1 || result.CoinsRenewed != 1 || result.TakenBackUnits != 10000 {
		t.Fatalf("the wallet renewed %d coins in %d transfers taking back %d units; want one, one and 10000", result.CoinsRenewed, len(result.Transfers), result.TakenBackUnits)
	}
	if verdict := verdictOnTransfer(t, result.Transfers[0]); verdict != nil {
		t.Errorf("the rules refuse the wallet's renewal: %v", verdict)
	}
	chosen, _ := SelectMempoolTransactionsForBlock(10)
	if len(chosen) != 1 || chosen[0].ID != result.Transfers[0].ID {
		t.Fatalf("a miner would choose %d transfers; want the renewal", len(chosen))
	}
	mineNext(t, timestamp, testAddress("other"), chosen...) // block 8
	wantCoin(t, "after the renewal was mined", owner, 10000, 0, 8)
	nothingCreatedOrLost(t, "after the renewal was mined")
}

// A coin set aside whole has an amount of nought. Alone it cannot pay a fee,
// because nothing would be left for a coin; with no fee it can be sent, all
// of it, to another address. Spent together with a larger coin it can pay a
// fee, and its owner gets all of it in the coin that comes back. The spent
// coin is then no business of the sweep at its old second date.
func TestACoinSetAsideWholeIsSpentWithAnotherCoinAndAFee(t *testing.T) {
	timestamp, privateKey, publicKey, owner := aSmallCoin(t, 10000)
	mineTo(t, timestamp, 7, testAddress("other"))
	wantCoin(t, "at its first date", owner, 0, 10000, 7)
	smallKey, _ := theCoinOf(t, owner)
	const fee = int64(1000)

	if _, err := BuildSignedRenewal(privateKey, publicKey, fee, ListSpendableCoins(owner)); err == nil {
		t.Error("a transfer of the small coin alone with a fee was built; it would leave a coin under the smallest allowed")
	}
	away, err := BuildSignedTransfer(privateKey, publicKey, testAddress("friend"), 10000, 0, ListSpendableCoins(owner))
	if err != nil {
		t.Fatalf("the small coin could not be sent whole to another address with no fee: %v", err)
	}
	if verdict := verdictOnTransfer(t, away); verdict != nil {
		t.Errorf("the rules refuse the small coin sent whole to another address: %v", verdict)
	}

	// The owner wins a block, and so has a large coin beside the small one.
	mineNext(t, timestamp, owner) // block 8
	coins := ListSpendableCoins(owner)
	if len(coins) != 2 {
		t.Fatalf("the owner is offered %d coins; want the small one and the reward", len(coins))
	}
	total := coins[0].Amount.Units() + coins[1].Amount.Units()
	both, err := BuildSignedCombine(privateKey, publicKey, fee, coins)
	if err != nil {
		t.Fatalf("the small coin could not be spent with a larger one and a fee: %v", err)
	}
	if verdict := verdictOnTransfer(t, both); verdict != nil {
		t.Fatalf("the rules refuse the small coin spent with a larger one and a fee: %v", verdict)
	}
	mineNext(t, timestamp, testAddress("other"), both) // block 9
	wantCoin(t, "after the two were spent together", owner, total-fee, 0, 9)
	nothingCreatedOrLost(t, "after the two were spent together")

	// Block 12 was the small coin's second date. It was spent at block 9.
	mineTo(t, timestamp, 12, testAddress("other"))
	if recorded, _ := sweepRecordOf(12, smallKey); recorded {
		t.Error("block 12's sweep recorded the small coin, which was spent at block 9")
	}
	wantCoin(t, "after the small coin's old second date", owner, total-fee, 0, 9)
	nothingCreatedOrLost(t, "after the small coin's old second date")
}

// TESTS ADDED AFTER THE SECOND OUTSIDE REVIEW
//
// The second reviewer found one fault, in the wallet's words: of a coin with
// something set aside the wallet said only that this goes to the vault at the
// coin's next date, and not what that date sets aside out of the rest of the
// coin. It also showed that no test held what is said of a node that changes
// from the older program to this one late.

// At the next date of a coin with something set aside, that part goes to the
// vault and a new part is set aside out of what is left of the coin: a fifth,
// or all of it where that is too small to lose a fifth. The wallet says which.
// Of a coin set aside whole nothing is left, and the wallet adds nothing.
func TestTheWalletSaysWhatIsSetAsideOutOfTheRestOfACoinAtItsNextDate(t *testing.T) {
	startSweepChain(t)
	const (
		aFifth = "goes to the vault, and a fifth of what is left of the coin is set aside in its place"
		all    = "goes to the vault, and all of what is left of the coin is set aside in its place, because it is too small to lose a fifth"
		either = "a fifth of what is left of the coin is set aside in its place, or all of it where that is too small to lose a fifth"
	)
	// A coin as the wallet is given it: `spend` is what spending it gives,
	// with the `held` units set aside on it counted in.
	coin := func(name string, spend, held int64) SpendableCoin {
		return SpendableCoin{TxID: "TX_" + name, Index: 0, Amount: UnitsAmount(spend), HeldUnits: held, SweepAt: 12}
	}
	smallRest := coin("small rest", 15000, 3000)
	largeRest := coin("large rest", cvn("50"), cvn("10"))
	setAsideWhole := coin("whole", 10000, 10000)
	for _, c := range []struct {
		name      string
		coins     []SpendableCoin
		want, not []string
	}{
		{"a rest of 12,000 units", []SpendableCoin{smallRest}, []string{all, "block #12"}, []string{"a fifth of what is left"}},
		{"a rest of 12,498 units, the largest that cannot lose a fifth", []SpendableCoin{coin("12498", 12498+3124, 3124)}, []string{all}, []string{"a fifth of what is left"}},
		{"a rest of 12,499 units, the smallest that can", []SpendableCoin{coin("12499", 12499+3124, 3124)}, []string{aFifth + "."}, []string{"all of"}},
		{"a rest of 40 CVN", []SpendableCoin{largeRest}, []string{aFifth + "."}, []string{"all of"}},
		{"a small rest and a large one", []SpendableCoin{smallRest, largeRest}, []string{either}, []string{all}},
		{"a large rest and a small one", []SpendableCoin{largeRest, smallRest}, []string{either}, []string{all}},
		{"a coin set aside whole", []SpendableCoin{setAsideWhole}, []string{"goes to the vault."}, []string{"what is left"}},
		{"a coin set aside whole and a small rest", []SpendableCoin{setAsideWhole, smallRest}, []string{all}, []string{"a fifth of what is left"}},
		{"a coin set aside whole and a large rest", []SpendableCoin{largeRest, setAsideWhole}, []string{aFifth + "."}, []string{"all of"}},
	} {
		lines := strings.Join(describeCoinDates(c.coins, 11, true), "\n")
		for _, want := range c.want {
			if !strings.Contains(lines, want) {
				t.Errorf("%s: the wallet says:\n%s\nwant it to say %q", c.name, lines, want)
			}
		}
		for _, not := range c.not {
			if strings.Contains(lines, not) {
				t.Errorf("%s: the wallet says:\n%s\nwant it not to say %q", c.name, lines, not)
			}
		}
	}
}

// The same on a chain, with the case the reviewer proved: a coin of 15000
// units keeps 12000 at its first date with 3000 set aside. One block before
// its second date the wallet says that the 3000 go to the vault and that all
// of what is left is set aside, and that is what block 12 does. After it the
// coin is set aside whole, nothing is left of it, and the wallet says only
// where what is set aside goes. Such a coin, being above the smallest coin
// allowed, can pay a fee alone out of what it has above that, and no more.
func TestTheWalletSaysAllThatIsLeftOfASmallCoinIsSetAsideAtItsSecondDate(t *testing.T) {
	timestamp, privateKey, publicKey, owner := aSmallCoin(t, 15000)
	mineTo(t, timestamp, 11, testAddress("other"))
	wantCoin(t, "one block before its second date", owner, 12000, 3000, 7)
	lines := strings.Join(describeCoinDates(ListSpendableCoins(owner), 11, true), "\n")
	for _, want := range []string{"0.00003 CVN of this was set aside", "before the end of block #12", "goes to the vault, and all of what is left of the coin is set aside in its place"} {
		if !strings.Contains(lines, want) {
			t.Errorf("one block before the second date the wallet says:\n%s\nwant it to say %q", lines, want)
		}
	}

	mineNext(t, timestamp, testAddress("other")) // block 12
	wantCoin(t, "at its second date", owner, 0, 12000, 12)
	lines = strings.Join(describeCoinDates(ListSpendableCoins(owner), 12, true), "\n")
	for _, want := range []string{"0.00012 CVN of this was set aside", "before the end of block #17", "goes to the vault."} {
		if !strings.Contains(lines, want) {
			t.Errorf("after the second date the wallet says:\n%s\nwant it to say %q", lines, want)
		}
	}
	if strings.Contains(lines, "what is left") {
		t.Errorf("after the second date the wallet says:\n%s\nnothing is left of the coin, so it should not speak of what is left", lines)
	}

	// 12000 units are 2000 above the smallest coin allowed.
	renewal, err := BuildSignedRenewal(privateKey, publicKey, 2000, ListSpendableCoins(owner))
	if err != nil {
		t.Fatalf("a coin of 12000 units set aside whole could not pay a fee of 2000 alone: %v", err)
	}
	if verdict := verdictOnTransfer(t, renewal); verdict != nil {
		t.Errorf("the rules refuse a coin of 12000 units set aside whole that pays a fee of 2000 alone: %v", verdict)
	}
	if _, err := BuildSignedRenewal(privateKey, publicKey, 2001, ListSpendableCoins(owner)); err == nil {
		t.Error("a coin of 12000 units paid a fee of 2001 alone; that would leave a coin under the smallest allowed")
	}
}

// The program before this rule passed over a coin too small to lose a fifth
// and wrote nothing of it at its date. A node that ran that program past such
// a date and then changes to this one, on the same chain file, holds the coin
// as it was made, with no record of it at any date. This is what is said of
// such a node, held here so that it stays true or is seen to change:
// the checks at start and the quick check of a copy pass; the coin is told
// to its owner with a date already past; no later date finds it; its owner
// can still spend it, and the new coin is then found at its own date; and the
// full check of a copy, which works every block out again, refuses the chain.
//
// The older program's state is made without that program. One block before
// its date the coin's age is written as a block that did not make it, which
// the sweep passes over, and after the block one interval later the age is
// put right. The blocks are those both programs make, and the coins are then
// as the older program left them.
func TestACoinTheOlderProgramPassedOverIsNotFoundAfterALateChangeOfProgram(t *testing.T) {
	timestamp, privateKey, publicKey, owner := aSmallCoin(t, 10000) // first date block 7
	key, _ := theCoinOf(t, owner)
	genesis := buildGenesisBlock().Hash
	writeAge := func(age int64) {
		t.Helper()
		err := GlobalBoltEngine.Update(func(dbTx *bbolt.Tx) error {
			raw, err := json.Marshal(UTXORecord{Amount: UnitsAmount(10000), Recipient: owner, Age: age})
			if err != nil {
				return err
			}
			return dbTx.Bucket(utxoBucket).Put([]byte(key), raw)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	notRecordedAt := func(heights ...int64) {
		t.Helper()
		for _, height := range heights {
			if recorded, _ := sweepRecordOf(height, key); recorded {
				t.Errorf("block %d's sweep recorded the coin; the older program's state has no record of it", height)
			}
		}
	}

	mineTo(t, timestamp, 6, testAddress("other"))
	writeAge(3)
	mineTo(t, timestamp, 12, testAddress("other")) // past both of its dates
	writeAge(2)
	wantCoin(t, "as the older program left it", owner, 10000, 0, 2)
	notRecordedAt(7, 12)
	nothingCreatedOrLost(t, "as the older program left it")

	// The check a node makes of its coins at start, and a backup with its
	// quick check, pass.
	if err := GlobalBoltEngine.View(func(dbTx *bbolt.Tx) error { return storedCoinsAddUp(dbTx, 12) }); err != nil {
		t.Errorf("the check at start refuses the coins as the older program left them: %v", err)
	}
	backup, _, err := writeBackup(filepath.Join(t.TempDir(), "backups"), 7)
	if err != nil {
		t.Fatalf("a backup of the chain as the older program left it did not pass its own check: %v", err)
	}
	if _, err := checkChainFile(backup, genesis); err != nil {
		t.Errorf("the quick check refuses the chain as the older program left it: %v", err)
	}

	// The owner is told of the coin, with a date already past.
	coins := ListSpendableCoins(owner)
	if len(coins) != 1 || coins[0].Amount.Units() != 10000 || coins[0].HeldUnits != 0 || coins[0].SweepAt != 7 {
		t.Fatalf("the owner is told of %+v; want the one coin of 10000 units with the date of block 7", coins)
	}

	// No later date finds it.
	mineTo(t, timestamp, 22, testAddress("other"))
	wantCoin(t, "three dates on", owner, 10000, 0, 2)
	notRecordedAt(17, 22)
	nothingCreatedOrLost(t, "three dates on")

	// It is still its owner's to spend, and the new coin has a date of its
	// own at which this program finds it.
	renewal, err := BuildSignedRenewal(privateKey, publicKey, 0, ListSpendableCoins(owner))
	if err != nil {
		t.Fatalf("the owner could not renew the coin the older program passed over: %v", err)
	}
	mineNext(t, timestamp, testAddress("other"), renewal) // block 23
	wantCoin(t, "after its owner renewed it", owner, 10000, 0, 23)
	mineTo(t, timestamp, 28, testAddress("other"))
	wantCoin(t, "at the new coin's date", owner, 0, 10000, 28)
	nothingCreatedOrLost(t, "at the new coin's date")

	// The full check works every block out again under this program's rule,
	// which takes the coin at block 12, and so finds a coin in the file that
	// its blocks do not account for.
	closeTheEngine(t)
	if _, err := replayChainFile(backup, genesis); err == nil {
		t.Error("the full check passed a chain file that holds a coin this program's rule took at block 12")
	} else if !strings.Contains(err.Error(), "the file holds a coin") || !strings.Contains(err.Error(), key) {
		t.Errorf("the full check refused the chain file, but not for the coin: %v", err)
	}
}
