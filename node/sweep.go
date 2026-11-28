package node

import (
	"encoding/json"
	"fmt"

	"go.etcd.io/bbolt"
)

// THE SABBATICAL SWEEP
//
// Every coin (unspent output) has an age: the height of the block that
// created it, or that last swept it. A coin that has not been spent for
// SweepIntervalBlocks (seven years) is swept at the end of the block that
// reaches that age:
//
//   - a fifth that was set aside on the coin at its last sweep, one
//     interval ago, and that its owner has not taken back, goes to the
//     vault. Its seven years are up;
//   - a fixed share of the coin's amount (one fifth) is taken off the
//     amount and set aside on the coin itself, for its owner. It does not
//     go to the vault;
//   - the coin's age is reset to that block, so it is next looked at one
//     interval later;
//   - a coin so small that what remained would be below the minimum output
//     size is set aside whole: its amount becomes nought and all of it
//     waits on the coin for its owner, like any fifth. One interval later,
//     if nobody has come for it, all of it goes to the vault and the coin
//     is gone from the coin set. No coin is left to lie there for ever.
//
// Spending a coin, to anyone including its own owner, spends its amount and
// whatever is set aside on it together, and creates new coins with a fresh
// age and nothing set aside. So an owner who still holds the key never
// loses anything by moving their coins once per interval, and one who
// missed a date has a whole further interval in which spending the coin
// takes the fifth back. Only what nobody comes for is returned to
// circulation through the vault, one interval after it was set aside.
// The same holds for the smallest coin: it is first set aside, whole, and
// only one interval after that is it taken.
//
// At every sweep a coin's amount is what it would be if the fifth went
// straight to the vault, as it once did. What differs is when the vault
// receives it, and that the owner can take it back meanwhile.
//
// The sweep happens at the end of the block: a transfer inside that same
// block still spends the coin as it stood, with anything set aside on it.
//
// Which coins are due at a height needs no separate index. A coin due at
// height h was either created by block h-interval or re-aged by the sweep of
// block h-interval, and both of those are already stored.

var sweepBucket = []byte("sweeps")

// SweptCoin records one coin a block's sweep touched, so the sweep can be
// reversed if the block is removed and so the coin can be found again one
// interval later.
type SweptCoin struct {
	Key    string     `json:"key"`
	Before UTXORecord `json:"before"`
	// Kept is true when the coin still exists after the sweep, with a
	// reduced amount and a new age. It is false for a coin the sweep took
	// off the coin set: one that was set aside whole an interval ago, and
	// that nobody came for. Such a coin has no later date.
	Kept bool `json:"kept"`
}

// sweepEnabled reports whether this network sweeps long-unmoved coins.
func sweepEnabled() bool {
	economics := Params.Economics
	return economics != nil && economics.SweepIntervalBlocks > 0 && economics.SweepDivisor > 0
}

// sweepAmounts splits the amount of a coin, `units`, into the part a sweep
// sets aside on the coin for its owner and the part that stays its amount.
//
// A coin so small that what stayed would be less than the smallest coin
// allowed is set aside whole: nothing stays, and all of it waits one more
// interval for its owner, like any fifth. An amount of nought has nothing
// to set aside.
//
// The rule has had two earlier forms. The first sent such a coin to the
// vault at once, which took everything from the smallest holdings, with no
// time to take it back, while taking a fifth from the rest. The second left
// such a coin alone for good, so the record of every small coin whose key
// is lost stayed in every node for ever. This one gives the smallest coin
// the same time as any other and still ends with the record gone.
func sweepAmounts(units int64) (swept, kept int64) {
	if units <= 0 {
		return 0, 0
	}
	swept = units / Params.Economics.SweepDivisor
	kept = units - swept
	// Too small to lose a fifth: what is left would be under the smallest
	// coin allowed. The same goes for a coin whose fifth rounds down to
	// nothing, which can only be on figures where the smallest coin is
	// under the divisor. No network has such figures, and the sweep must
	// not depend on that to have something to do with every coin.
	if swept == 0 || kept < minimumOutputUnits() {
		return units, 0
	}
	return swept, kept
}

// loadSweepRecords returns what the sweep of the block at `height` recorded.
// `height` must be a block of the chain above the first.
//
// On a network that sweeps, every block has a record, and a block whose
// sweep touched no coin has an empty one. So a record that is missing is
// damage, like one that cannot be read, and is never taken for "nothing".
// The record is what finds a swept coin again at its next date and what puts
// a sweep back when its block is removed, so a node that passed over a
// missing or damaged one would go on with coins that no other node has
// (outside review, round 10, finding 2, and its second look, finding 1).
func loadSweepRecords(dbTx *bbolt.Tx, height int64) ([]SweptCoin, error) {
	if !sweepEnabled() {
		return nil, nil
	}
	var raw []byte
	if bucket := dbTx.Bucket(sweepBucket); bucket != nil {
		raw = bucket.Get(chainWorkKey(height))
	}
	if raw == nil {
		return nil, fmt.Errorf("the record of the sweep of block #%d is missing: this node's database is damaged, or was written by an older version of the program", height)
	}
	var records []SweptCoin
	if err := json.Unmarshal(raw, &records); err != nil {
		return nil, fmt.Errorf("the record of the sweep of block #%d cannot be read: this node's database is damaged", height)
	}
	for _, record := range records {
		if !coinRecordSound(record.Before) {
			return nil, fmt.Errorf("the record of the sweep of block #%d holds a coin whose amount cannot be read: this node's database is damaged", height)
		}
		// A sweep keeps every coin it touches but one: a coin whose amount
		// was nought, all of it having been set aside one date before, is
		// taken. A record that says a coin with an amount was not kept
		// would keep that coin from ever being looked at again, on this
		// node alone, with every sum still right. So the mark is held to
		// the coin it stands beside.
		if record.Kept != (record.Before.Amount.Units() > 0) || record.Before.SpendUnits() <= 0 {
			return nil, fmt.Errorf("the record of the sweep of block #%d does not agree with a coin it holds: this node's database is damaged", height)
		}
	}
	return records, nil
}

func storeSweepRecords(dbTx *bbolt.Tx, height int64, records []SweptCoin) error {
	bucket, err := dbTx.CreateBucketIfNotExists(sweepBucket)
	if err != nil {
		return err
	}
	// A sweep that touched no coin is recorded too, as an empty list, so
	// that a record which has gone missing can be told from it.
	if records == nil {
		records = []SweptCoin{}
	}
	raw, err := json.Marshal(records)
	if err != nil {
		return err
	}
	return bucket.Put(chainWorkKey(height), raw)
}

// applySweep sweeps every coin that reaches the sweep age at `block`. It must
// run in the write transaction that stores the block, after the block's own
// coins have been written. It returns the units that go to the vault (what
// was set aside one interval ago and not taken back; never what it sets
// aside now) and whether it changed any coin.
func applySweep(dbTx *bbolt.Tx, bUTXO *bbolt.Bucket, block Block) (toVaultUnits int64, changedCoins bool, err error) {
	if !sweepEnabled() {
		return 0, false, nil
	}
	bornAt := block.Index - Params.Economics.SweepIntervalBlocks
	if bornAt < 1 {
		return 0, false, storeSweepRecords(dbTx, block.Index, nil)
	}

	// Candidates: coins created by the block at bornAt, then coins re-aged by
	// that block's sweep. The order is fixed, so every node does the same.
	var candidates []string
	var bornData []byte
	if bBlocks := dbTx.Bucket(blocksBucket); bBlocks != nil {
		bornData = bBlocks.Get(chainWorkKey(bornAt))
	}
	var born Block
	if bornData == nil || json.Unmarshal(bornData, &born) != nil {
		// A block of the chain that is gone or cannot be read is never
		// taken for a block that made no coins.
		return 0, false, fmt.Errorf("block #%d is missing or cannot be read during the sweep: this node's database is damaged", bornAt)
	}
	for _, tx := range born.Transactions {
		for outIdx := range tx.Outputs {
			candidates = append(candidates, utxoKey(tx.ID, outIdx))
		}
	}
	earlierSweep, err := loadSweepRecords(dbTx, bornAt)
	if err != nil {
		return 0, false, err
	}
	for _, earlier := range earlierSweep {
		if earlier.Kept {
			candidates = append(candidates, earlier.Key)
		}
	}

	var records []SweptCoin
	seen := make(map[string]bool, len(candidates))
	for _, key := range candidates {
		if seen[key] {
			continue
		}
		seen[key] = true
		raw := bUTXO.Get([]byte(key))
		if raw == nil {
			continue // already spent, and anything set aside on it with it
		}
		var coin UTXORecord
		if json.Unmarshal(raw, &coin) != nil || !coin.Amount.ValidFee() {
			// A coin that is due and cannot be read is never passed over:
			// every other node sweeps it at this block. An amount that is
			// not written as an amount is read without an error, as an
			// amount that is not valid, so that is asked too.
			return 0, false, fmt.Errorf("coin %s cannot be read during the sweep: this node's database is damaged", key)
		}
		if coin.Age != bornAt {
			continue // moved or swept since: its date is another block's
		}
		if coin.HeldUnits < 0 {
			// Cannot arise: only this function writes the figure.
			return 0, false, fmt.Errorf("coin %s is recorded with %d units set aside, which cannot be: this node's database is damaged", key, coin.HeldUnits)
		}
		// What was set aside one interval ago was not taken back: it is the
		// vault's now.
		expired := coin.HeldUnits
		// A new part is set aside: a fifth, or all of a coin too small to
		// lose a fifth and still be a coin (kept is then nought).
		swept, kept := sweepAmounts(coin.Amount.Units())
		if expired == 0 && swept == 0 {
			// Cannot arise: no rule makes a coin worth nothing, and this
			// function takes a coin off the set when nothing is left of it.
			return 0, false, fmt.Errorf("coin %s is recorded as worth nothing, which cannot be: this node's database is damaged", key)
		}
		stays := kept > 0 || swept > 0
		if stays {
			after, marshalErr := json.Marshal(UTXORecord{Amount: UnitsAmount(kept), Recipient: coin.Recipient, Age: block.Index, HeldUnits: swept})
			if marshalErr != nil {
				return 0, false, marshalErr
			}
			if err := bUTXO.Put([]byte(key), after); err != nil {
				return 0, false, err
			}
		} else if err := bUTXO.Delete([]byte(key)); err != nil {
			// All of the coin was set aside one interval ago and nobody
			// came for it. It is the vault's now, and nothing is left to
			// keep a record of.
			return 0, false, err
		}
		if toVaultUnits, err = addUnits(toVaultUnits, expired); err != nil {
			return 0, false, err
		}
		// Kept is what brings the coin up again one interval later; the
		// whole coin as it was is what lets the sweep be undone, and what
		// puts back a coin the sweep took off the set.
		records = append(records, SweptCoin{Key: key, Before: coin, Kept: stays})
	}
	return toVaultUnits, len(records) > 0, storeSweepRecords(dbTx, block.Index, records)
}

// undoSweep puts back every coin the sweep of the block at `height` touched.
// It must run before the rest of that block's coin changes are undone. If
// the sweep's record cannot be read, or a coin cannot be written back, it
// returns the error and the caller must give up the whole change: a sweep
// half undone leaves coins that belong to no chain.
func undoSweep(dbTx *bbolt.Tx, bUTXO *bbolt.Bucket, height int64) error {
	records, err := loadSweepRecords(dbTx, height)
	if err != nil {
		return err
	}
	for _, record := range records {
		raw, err := json.Marshal(record.Before)
		if err != nil {
			return err
		}
		if err := bUTXO.Put([]byte(record.Key), raw); err != nil {
			return err
		}
	}
	if bucket := dbTx.Bucket(sweepBucket); bucket != nil {
		return bucket.Delete(chainWorkKey(height))
	}
	return nil
}

// nextSweepHeight is the block at whose end the sweep will next change a
// coin if it has not been spent by then: a fifth of it set aside (all of
// it, if it is too small to lose a fifth), or what is already set aside
// sent to the vault, or both. Every coin has such a block. It is 0 only on
// a network that does not sweep, and for the coin of the first block.
func nextSweepHeight(coin UTXORecord) int64 {
	if !sweepEnabled() || coin.Age < 1 {
		return 0
	}
	return coin.Age + Params.Economics.SweepIntervalBlocks
}
