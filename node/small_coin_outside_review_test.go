package node

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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
			_, _, owner, err := GenerateKeyPair()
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

			// Its second date.
			mineTo(t, timestamp, 11, testAddress("other"))
			nothingCreatedOrLost(t, "at block 11")
			atEleven, vaultBefore, fromOthers := coinSetFingerprint(), vaultRecord(t), setAsideOnOtherCoinsOfAge(t, key, 7)
			mineNext(t, timestamp, testAddress("other")) // block 12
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
