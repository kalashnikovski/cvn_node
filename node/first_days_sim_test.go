package node

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"os"
	"testing"

	"go.etcd.io/bbolt"
)

// firstDays is what one simulated opening of a launch network held.
type firstDays struct {
	blocksInHour   int64 // blocks found in the first hour after the launch
	blocksInDay    int64 // in the first 24 hours
	blocksInWeek   int64 // in the first 7 days
	blocksInAll    int64 // in the whole run
	lowestInWindow int64 // the lowest difficulty among the first 20 blocks
	highest        int64 // the highest difficulty reached
}

// simulateFirstDays opens a network the way a launch network opens, from a
// Bitcoin block, with the CVN Testnet's starting difficulty, and mines it
// for `seconds` of real time with `power` times the mining power that
// starting difficulty expects.
//
// Every block's difficulty comes from CalculateNextDifficulty, the function
// a node uses, which reads the earlier blocks from the database as a node
// does. So the launch window, the ramp after it, the schedule counted from
// block 20, the dates before the launch and late-block relief are all the
// program's own. Only the finding of blocks is simulated: how long a block
// takes is random, as in real mining, and the blocks are written straight
// into the test's database with no proof of work, which the difficulty rule
// never looks at.
//
// Miners date their blocks by an honest clock. A block must be dated later
// than its parent, so when blocks come faster than one a second their dates
// run ahead of the clock, as far as the two minutes a node allows and no
// further.
func simulateFirstDays(t *testing.T, power float64, seconds int64, seed int64) firstDays {
	t.Helper()
	start := cvnTestnetParams.HeartbeatInitialDifficulty
	startTestChain(t, "devnet", func() {
		Params.Anchor = GenesisAnchor{BitcoinHeight: 800000}
		Params.GenesisTimestamp = 0
		t.Chdir(t.TempDir())
		if err := resolveGenesisAnchor([]string{"cvn_node", "--genesis-anchor", testHeaderA}); err != nil {
			t.Fatal(err)
		}
		Params.HeartbeatInitialDifficulty = start
	})
	// The database is a temporary one: nothing is lost by not waiting for
	// the disk after every block.
	GlobalBoltEngine.NoSync = true

	launch := difficultyClockStart()
	if launch != testHeaderTime {
		t.Fatalf("the difficulty clock should start at the Bitcoin block's own time, not at %d", launch)
	}
	random := rand.New(rand.NewSource(seed))
	hashrate := power * float64(start) / float64(HeartbeatTargetSeconds)
	result := firstDays{lowestInWindow: math.MaxInt64}

	last := GetLatestBlockInternal() // the first block, which the program builds itself
	var now float64                  // real seconds since the launch
	for {
		// When the parent is dated, in seconds since the launch.
		parentDate := difficultyClock(last.Timestamp) - launch
		// A block dated by the clock is mined at the plain difficulty until
		// its date is six minutes after its parent's, at half of it for the
		// next three minutes, and so on. Each stretch is asked of the rule.
		remaining := random.ExpFloat64()
		found := now
		gapFrom, gapTo := int64(1), HeartbeatStallAfterSeconds
		for {
			difficulty := float64(CalculateNextDifficulty(last, launch+parentDate+gapFrom))
			stretchEnds := float64(parentDate + gapTo)
			needed := remaining * difficulty / hashrate
			if found+needed < stretchEnds {
				found += needed
				break
			}
			if stretchEnds > found {
				remaining -= (stretchEnds - found) * hashrate / difficulty
				found = stretchEnds
			}
			gapFrom, gapTo = gapTo, gapTo+HeartbeatStallStepSeconds
		}
		date := launch + int64(found)
		if date <= last.Timestamp {
			date = last.Timestamp + 1
		}
		// No node takes a block dated more than two minutes ahead of its
		// clock, so a block dated further ahead than that waits.
		if earliest := float64(date - launch - HeartbeatMaxFutureDriftSeconds); found < earliest {
			found = earliest
		}
		now = found
		if now > float64(seconds) {
			return result
		}

		block := Block{
			Version: 1, Index: last.Index + 1, Timestamp: date, PrevHash: last.Hash,
			Difficulty: CalculateNextDifficulty(last, date),
			UncleHash:  "0000000000000000000000000000000000000000000000000000000000000000", UncleMiner: "NONE",
		}
		name := sha256.Sum256([]byte(fmt.Sprintf("first days, power %v, run %d, block %d", power, seed, block.Index)))
		block.Hash = hex.EncodeToString(name[:])
		raw, err := json.Marshal(block)
		if err != nil {
			t.Fatal(err)
		}
		if err := GlobalBoltEngine.Update(func(tx *bbolt.Tx) error {
			return tx.Bucket(blocksBucket).Put(chainWorkKey(block.Index), raw)
		}); err != nil {
			t.Fatalf("block #%d was not stored: %v", block.Index, err)
		}

		difficulty := int64(block.Difficulty)
		if block.Index <= HeartbeatLaunchBlocks && difficulty < result.lowestInWindow {
			result.lowestInWindow = difficulty
		}
		if difficulty > result.highest {
			result.highest = difficulty
		}
		if now <= 3600 {
			result.blocksInHour++
		}
		if now <= 86400 {
			result.blocksInDay++
		}
		if now <= 7*86400 {
			result.blocksInWeek++
		}
		result.blocksInAll++
		last = block
	}
}

// A new chain has to guess how much mining power its first day will bring.
// If the guess is low, the first miners find blocks much faster than one
// every 45 seconds until difficulty has caught up, and on a chain that does
// nothing about it they keep those coins. This rule lets them have few: with
// a thousand times the power the starting difficulty expects, the first hour
// may hold a couple of hundred blocks where its schedule is 80, and the
// first day must still hold close to a day's blocks, because a chain ahead
// of its schedule is slowed until it is back on it.
//
// The schedule is counted from block 20, the end of the launch window, so a
// day that opens fast ends about 20 blocks ahead and no more.
func TestTheFirstDayHoldsADaysBlocksHoweverMuchPowerArrives(t *testing.T) {
	const scheduleHour, scheduleDay = int64(3600 / 45), int64(86400 / 45)
	start := cvnTestnetParams.HeartbeatInitialDifficulty
	for _, power := range []float64{1, 10, 100, 1000} {
		for seed := int64(1); seed <= 3; seed++ {
			t.Run(fmt.Sprintf("power x%.0f, run %d", power, seed), func(t *testing.T) {
				opening := simulateFirstDays(t, power, 86400, seed)
				t.Logf("first hour %d blocks (schedule %d), first day %d (schedule %d), difficulty reached %.0f times its start",
					opening.blocksInHour, scheduleHour, opening.blocksInDay, scheduleDay, float64(opening.highest)/float64(start))
				if opening.lowestInWindow < start {
					t.Errorf("difficulty went down to %d in the first %d blocks; it started at %d", opening.lowestInWindow, HeartbeatLaunchBlocks, start)
				}
				if opening.blocksInHour > scheduleHour+140 {
					t.Errorf("the first hour held %d blocks: more than %d over its schedule of %d", opening.blocksInHour, 140, scheduleHour)
				}
				if opening.blocksInDay > scheduleDay+40 {
					t.Errorf("the first day held %d blocks: more than %d over its schedule of %d", opening.blocksInDay, 40, scheduleDay)
				}
				if opening.blocksInDay < scheduleDay-60 {
					t.Errorf("the first day held only %d blocks, where its schedule is %d", opening.blocksInDay, scheduleDay)
				}
			})
		}
	}
}

// TestFirstDaysTable prints how many blocks the first hour, day, week and 30
// days of a launch network hold for several amounts of mining power. It is a
// measurement, not a pass/fail rule, and it takes several minutes, so it runs
// only when asked for: CVN_FIRST_DAYS_TABLE=1 go test -run FirstDaysTable -v ./node
func TestFirstDaysTable(t *testing.T) {
	if os.Getenv("CVN_FIRST_DAYS_TABLE") == "" {
		t.Skip("set CVN_FIRST_DAYS_TABLE=1 to print the table")
	}
	const runs = 5
	for _, power := range []float64{1, 3, 10, 100, 1000} {
		var hour, day, week, month float64
		for seed := int64(1); seed <= runs; seed++ {
			t.Run(fmt.Sprintf("power x%.0f, run %d", power, seed), func(t *testing.T) {
				opening := simulateFirstDays(t, power, 30*86400, seed)
				hour += float64(opening.blocksInHour)
				day += float64(opening.blocksInDay)
				week += float64(opening.blocksInWeek)
				month += float64(opening.blocksInAll)
			})
		}
		t.Logf("%4.0f times the expected power: first hour %.0f blocks, first day %.0f, first 7 days %.0f, first 30 days %.0f (schedule 80, 1920, 13440, 57600; average of %d runs)",
			power, hour/runs, day/runs, week/runs, month/runs, runs)
	}
}
