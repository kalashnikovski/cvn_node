//go:build answerkey

package node

// THE ANSWER KEY: THE TRANSFERS A NODE KEEPS WAITING
//
// Like answer_key_test.go, this file is not part of the program and is built
// only when asked for by name. It writes down what this program does with
// the transfers it keeps waiting: which it lets in and with what words it
// refuses one, which it lets go when it is full, and which a miner puts in
// a block.
//
// There are two kinds of answer. A "fill" is a list of waiting transfers,
// made up by the tool, and what a miner chooses from it. A "script" is a
// run of events on a small chain of the tool's own, with what the node
// holds after each.
//
// The program reads its clock to say how long a transfer has waited. In a
// script, time passes when the tool moves every moment the program has
// noted back by so many seconds.
//
// To write the file:
//
//	CVN_ANSWER_KEY_DIR=FOLDER go test -tags answerkey -run 'TestWriteTheWaitingAnswers$' -count=1 ./node/

import (
	"encoding/json"
	"fmt"
	"sort"
	"testing"
	"time"
)

// waitingCoin is a coin a made-up waiting transfer spends.
type waitingCoin struct {
	Key string `json:"key"`
	Age int64  `json:"age"`
}

// waitingMade is a waiting transfer made up for a fill.
type waitingMade struct {
	ID    string        `json:"id"`
	Fee   int64         `json:"fee"`
	Spent []waitingCoin `json:"spent"`
	// When it arrived, in seconds after a moment the same for all.
	Arrived int64 `json:"arrived"`
	Size    int   `json:"size"`
}

type waitingFill struct {
	MaxBlockBytes int           `json:"max_block_bytes"`
	Limit         int           `json:"limit"`
	BudgetBytes   int           `json:"budget_bytes"`
	NextHeight    int64         `json:"next_height"`
	Lanes         bool          `json:"lanes"`
	MinAge        int64         `json:"free_lane_min_age"`
	Waiting       []waitingMade `json:"waiting"`
	Chosen        []string      `json:"chosen"`
	Fee           int64         `json:"fee"`
}

// waitingHeld is one transfer a node holds, with what it remembers of it.
type waitingHeld struct {
	ID      string `json:"id"`
	Fee     int64  `json:"fee"`
	Settled bool   `json:"settled"`
}

type waitingEvent struct {
	// "admit", "wait", "select", "selection", "block", "rollback".
	Do string `json:"do"`
	// A note for whoever reads the file.
	Note    string `json:"note,omitempty"`
	Tx      string `json:"tx,omitempty"`
	Seconds int64  `json:"seconds,omitempty"`
	Limit   int    `json:"limit,omitempty"`
	Block   string `json:"block,omitempty"`
	Height  int64  `json:"height,omitempty"`
	// The answers.
	Refused string        `json:"refused"`
	Chosen  []string      `json:"chosen"`
	Fee     int64         `json:"fee"`
	Held    []waitingHeld `json:"held"`
	Pending []string      `json:"pending"`
}

type waitingScript struct {
	Name string `json:"name"`
	// Whether the network sweeps coins, which is what gives a coin an age.
	Sweeps        bool            `json:"sweeps"`
	MaxBlockBytes int             `json:"max_block_bytes"`
	Max           int             `json:"max_transactions"`
	MinAge        int64           `json:"free_lane_min_age"`
	Blocks        []string        `json:"blocks"`
	Events        []*waitingEvent `json:"events"`
}

func waitingForget() {
	MempoolMatrix.Lock()
	MempoolMatrix.Transactions = make(map[string]Transaction)
	mempoolArrival = make(map[string]time.Time)
	mempoolEntries = make(map[string]mempoolEntry)
	MempoolMatrix.Unlock()
	selectionCache.Lock()
	selectionCache.tipHash, selectionCache.limit, selectionCache.made = "", 0, time.Time{}
	selectionCache.chosen, selectionCache.fee = nil, 0
	selectionCache.Unlock()
}

// waitingRun is one script being written.
type waitingRun struct {
	t      *testing.T
	script *waitingScript
	at     int64
	keys   map[string]answerKey
	// The reward transaction that paid each key, by the key's name.
	paid map[string][]string
}

func (r *waitingRun) key(name string) answerKey {
	key, known := r.keys[name]
	if !known {
		key = answerKeyFor("waiting answers: " + name)
		r.keys[name] = key
	}
	return key
}

// mineTo adds a block whose reward goes to a key of the tool's.
func (r *waitingRun) mineTo(name string) {
	r.t.Helper()
	r.at += 45
	block := extendTestChain(r.t, r.at, r.key(name).Address, nil)
	r.paid[name] = append(r.paid[name], block.Transactions[0].ID)
}

// spend makes a transfer of the nth coin a key was paid, and of more coins
// of the same key if asked, paying a fee in units.
func (r *waitingRun) spend(name string, feeUnits int64, to string, coins ...int) Transaction {
	r.t.Helper()
	if len(coins) == 0 {
		coins = []int{0}
	}
	key := r.key(name)
	var inputs []UTXOInput
	var total int64
	for _, n := range coins {
		input := answerCoinInput(r.paid[name][n], 0)
		if input.AmountUnits == 0 {
			r.t.Fatalf("set-up: %s has no coin %d", name, n)
		}
		inputs = append(inputs, input)
		total += input.AmountUnits
	}
	return answerTransfer(key, r.at, inputs, []UTXOOutput{answerPays(testAddress(to), total-feeUnits)}, feeUnits)
}

func (r *waitingRun) held() []waitingHeld {
	MempoolMatrix.RLock()
	defer MempoolMatrix.RUnlock()
	held := []waitingHeld{}
	for id := range MempoolMatrix.Transactions {
		entry := mempoolEntries[id]
		held = append(held, waitingHeld{ID: id, Fee: entry.fee, Settled: entry.settled})
	}
	sort.Slice(held, func(i, j int) bool { return held[i].ID < held[j].ID })
	return held
}

func (r *waitingRun) done(event *waitingEvent) *waitingEvent {
	event.Held = r.held()
	event.Pending = []string{}
	for key := range MempoolPendingSpends() {
		event.Pending = append(event.Pending, key)
	}
	sort.Strings(event.Pending)
	if event.Chosen == nil {
		event.Chosen = []string{}
	}
	r.script.Events = append(r.script.Events, event)
	return event
}

func waitingText(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// admit offers a transfer and writes down what the node said. `want` is
// "" for a transfer the case needs taken, "no" for one it needs refused.
func (r *waitingRun) admit(note string, tx Transaction, want string) {
	r.t.Helper()
	event := &waitingEvent{Do: "admit", Note: note, Tx: waitingText(r.t, tx)}
	if err := AdmitTransactionToMempool(tx); err != nil {
		event.Refused = err.Error()
	}
	if (want == "") != (event.Refused == "") {
		r.t.Fatalf("set-up: %s: %s: the node said %q", r.script.Name, note, event.Refused)
	}
	r.done(event)
}

// wait lets time pass: every moment the node has noted is moved back.
func (r *waitingRun) wait(seconds int64) {
	MempoolMatrix.Lock()
	for id, arrived := range mempoolArrival {
		mempoolArrival[id] = arrived.Add(-time.Duration(seconds) * time.Second)
	}
	MempoolMatrix.Unlock()
	selectionCache.Lock()
	if !selectionCache.made.IsZero() {
		selectionCache.made = selectionCache.made.Add(-time.Duration(seconds) * time.Second)
	}
	selectionCache.Unlock()
	r.done(&waitingEvent{Do: "wait", Seconds: seconds})
}

func waitingIDs(chosen []Transaction) []string {
	ids := []string{}
	for _, tx := range chosen {
		ids = append(ids, tx.ID)
	}
	return ids
}

func (r *waitingRun) selectFor(note string, limit int) []Transaction {
	chosen, fee := SelectMempoolTransactionsForBlock(limit)
	r.done(&waitingEvent{Do: "select", Note: note, Limit: limit, Chosen: waitingIDs(chosen), Fee: fee})
	return chosen
}

func (r *waitingRun) selection(note string, limit int) {
	chosen, fee := selectionForTip(GetLatestBlockInternal().Hash, limit)
	r.done(&waitingEvent{Do: "selection", Note: note, Limit: limit, Chosen: waitingIDs(chosen), Fee: fee})
}

// block mines a block that carries these transfers and stores it.
func (r *waitingRun) block(note string, transfers []Transaction) {
	r.t.Helper()
	r.at += 45
	block := extendTestChain(r.t, r.at, testAddress("waiting-miner"), transfers)
	backgroundWork.Wait()
	r.done(&waitingEvent{Do: "block", Note: note, Block: waitingText(r.t, block)})
}

// rollback takes the node's blocks above a height off.
func (r *waitingRun) rollback(note string, height int64) {
	r.t.Helper()
	backgroundWork.Wait()
	StateMutex.Lock()
	removed := rollbackChainToHeightLocked(height)
	StateMutex.Unlock()
	if len(removed) == 0 {
		r.t.Fatalf("set-up: %s: no block came off", r.script.Name)
	}
	// The transfers of the blocks go back to waiting, in the background.
	backgroundWork.Wait()
	r.at = GetLatestBlockInternal().Timestamp
	r.done(&waitingEvent{Do: "rollback", Note: note, Height: height})
}

func waitingScriptOf(t *testing.T, name string, sweeps bool, maxBlockBytes, max int, minAge int64, play func(r *waitingRun)) waitingScript {
	t.Helper()
	script := waitingScript{Name: name, Sweeps: sweeps, MaxBlockBytes: maxBlockBytes, Max: max, MinAge: minAge, Events: []*waitingEvent{}}
	t.Run(name, func(t *testing.T) {
		t.Chdir(t.TempDir())
		startTestChain(t, "devnet")
		economics := GenesisEconomics{
			BlockSeconds: 45, EpochBlocks: 1000000, EmissionEpochs: 7, InitialRewardUnits: cvn("50"),
			VaultPayoutBlocks: 1000000000000000, MinOutputUnits: 10000, ReorgLimitBlocks: 100,
		}
		if sweeps {
			// So far apart that no coin is swept while a script runs: a coin
			// keeps the height it was made at.
			economics.SweepIntervalBlocks, economics.SweepDivisor = 1000, 5
		}
		Params.Economics = &economics
		Params.MaxBlockBytes = maxBlockBytes
		savedMax, savedAge := MempoolMaxTransactions, freeLaneMinAgeBlocks
		MempoolMaxTransactions, freeLaneMinAgeBlocks = max, minAge
		waitingForget()
		t.Cleanup(func() {
			backgroundWork.Wait()
			MempoolMaxTransactions, freeLaneMinAgeBlocks = savedMax, savedAge
			waitingForget()
		})
		r := &waitingRun{t: t, script: &script, at: Params.GenesisTimestamp + 100, keys: map[string]answerKey{}, paid: map[string][]string{}}
		play(r)
	})
	if len(script.Events) == 0 {
		t.Fatalf("%s: the script wrote nothing", name)
	}
	return script
}

// begin writes down the chain a script starts from. Every block mined
// before it is part of that chain.
func (r *waitingRun) begin() {
	r.t.Helper()
	backgroundWork.Wait()
	r.script.Blocks = []string{}
	for _, block := range localChain()[1:] {
		r.script.Blocks = append(r.script.Blocks, waitingText(r.t, block))
	}
}

func TestWriteTheWaitingAnswers(t *testing.T) {
	// ------------------------------------------------------------------
	// What a miner chooses from a list of waiting transfers.
	// ------------------------------------------------------------------
	onNetwork(t, "devnet")
	savedBytes, savedAge := Params.MaxBlockBytes, freeLaneMinAgeBlocks
	dice := &answerDice{state: 20261203}
	base := time.Unix(1_800_000_000, 0)
	var fills []waitingFill
	const height = int64(10000)
	for number := 0; number < 400; number++ {
		fill := waitingFill{
			MaxBlockBytes: int(dice.pick([]int64{0, 0, 300000, 12000, 3000})),
			Limit:         int(dice.pick([]int64{0, 1, 2, 5, 5, 10, 10, 25, 499})),
			BudgetBytes:   int(dice.pick([]int64{0, 0, 0, 1000, 2500, 6000, 20000})),
			NextHeight:    height,
			Lanes:         dice.next()%4 != 0,
			MinAge:        dice.pick([]int64{1920, 1920, 3}),
			Waiting:       []waitingMade{},
		}
		count := int(dice.pick([]int64{0, 1, 3, 8, 8, 20, 20, 40, 60}))
		if number%50 == 49 {
			// A crowd: more than any block holds.
			count, fill.Limit = 700, 499
		}
		for i := 0; i < count; i++ {
			made := waitingMade{
				ID:      fmt.Sprintf("T%04d", dice.next()%100000),
				Fee:     dice.pick([]int64{0, 0, 0, 1, 1, 5, 5, 9, 100, 100, 1000}),
				Arrived: dice.pick([]int64{0, 0, 1, 2, 3, 3, 60, 61}),
				Size:    int(dice.pick([]int64{100, 100, 400, 400, 900, 2400, 5000})),
			}
			if count > 100 {
				made.ID = fmt.Sprintf("T%06d", i*7919%1000003)
				made.Size = int(dice.pick([]int64{100, 400}))
			}
			coins := 1 + int(dice.next()%3)
			for c := 0; c < coins; c++ {
				// Some transfers spend a coin another one spends too. Ages
				// stand on both sides of each line: a day of blocks, and
				// three blocks.
				coin := waitingCoin{
					Key: fmt.Sprintf("coin-%d", dice.next()%uint64(3*count+1)),
					Age: height - dice.pick([]int64{0, 1, 2, 3, 4, 1919, 1920, 1921, 5000, 5000}),
				}
				made.Spent = append(made.Spent, coin)
			}
			fill.Waiting = append(fill.Waiting, made)
		}
		// No two of them bear one name.
		seen := map[string]bool{}
		kept := fill.Waiting[:0]
		for _, made := range fill.Waiting {
			if !seen[made.ID] {
				seen[made.ID] = true
				kept = append(kept, made)
			}
		}
		fill.Waiting = kept

		Params.MaxBlockBytes, freeLaneMinAgeBlocks = fill.MaxBlockBytes, fill.MinAge
		candidates := make([]mempoolCandidate, 0, len(fill.Waiting))
		for _, made := range fill.Waiting {
			candidate := mempoolCandidate{
				tx: Transaction{ID: made.ID}, fee: made.Fee, size: made.Size,
				arrived: base.Add(time.Duration(made.Arrived) * time.Second),
			}
			for _, coin := range made.Spent {
				candidate.spent = append(candidate.spent, SpentRecord{Key: coin.Key, Record: UTXORecord{Age: coin.Age}})
			}
			candidates = append(candidates, candidate)
		}
		chosen, fee := fillBlockFromCandidates(candidates, fill.Limit, fill.BudgetBytes, fill.NextHeight, fill.Lanes)
		fill.Chosen, fill.Fee = waitingIDs(chosen), fee
		fills = append(fills, fill)
	}
	Params.MaxBlockBytes, freeLaneMinAgeBlocks = savedBytes, savedAge

	// ------------------------------------------------------------------
	// Scripts.
	// ------------------------------------------------------------------
	var scripts []waitingScript
	add := func(name string, sweeps bool, maxBlockBytes, max int, minAge int64, play func(r *waitingRun)) {
		scripts = append(scripts, waitingScriptOf(t, name, sweeps, maxBlockBytes, max, minAge, play))
	}

	add("what is let in, and what an owner may put in its place", true, 300000, 5000, 3, func(r *waitingRun) {
		// Ten blocks: the first two to one key, the others to a key each.
		r.mineTo("twice")
		r.mineTo("twice")
		for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
			r.mineTo(name)
		}
		r.begin()
		first := r.spend("a", cvn("1"), "dest")
		r.admit("a transfer that pays a fee", first, "")
		r.admit("the same transfer again", first, "no")
		r.admit("the same coin, paying less", r.spend("a", cvn("0.5"), "dest"), "no")
		r.admit("the same coin, paying the same to someone else", r.spend("a", cvn("1"), "other"), "no")
		r.admit("the same coin, paying more", r.spend("a", cvn("2"), "dest"), "")
		r.admit("a transfer without a fee, of a coin three blocks old and more", r.spend("b", 0, "dest"), "")
		r.admit("a transfer without a fee, of a coin two blocks old", r.spend("g", 0, "dest"), "")
		r.admit("a transfer without a fee, of the newest coin", r.spend("h", 0, "dest"), "")
		bad := r.spend("c", cvn("1"), "dest")
		last := len(bad.Signature) - 1
		bad.Signature = bad.Signature[:last] + answerOtherDigit(bad.Signature[last])
		r.admit("a transfer with a signature that is not its own", bad, "no")
		ghost := answerTransfer(r.key("c"), r.at, []UTXOInput{{SourceTxID: "TX_THERE_IS_NO_SUCH_COIN", Index: 0, AmountUnits: cvn("50")}},
			[]UTXOOutput{answerPays(testAddress("dest"), cvn("49"))}, cvn("1"))
		r.admit("a transfer of a coin that is not there", ghost, "no")
		short := r.spend("c", cvn("1"), "dest")
		short = answerTransfer(r.key("c"), r.at, []UTXOInput{{SourceTxID: short.Inputs[0].SourceTxID, Index: 0, AmountUnits: cvn("49")}},
			[]UTXOOutput{answerPays(testAddress("dest"), cvn("48"))}, cvn("1"))
		r.admit("a transfer that states its coin at less than it gives", short, "no")
		r.admit("one coin of a key that holds two", r.spend("twice", cvn("1"), "dest", 0), "")
		r.admit("both its coins, paying more than the one waiting", r.spend("twice", cvn("3"), "dest", 0, 1), "")
		r.admit("its second coin alone, paying less than the one that now waits", r.spend("twice", cvn("1"), "dest", 1), "no")
		r.admit("its second coin alone, paying the same", r.spend("twice", cvn("3"), "dest", 1), "no")
		r.admit("its second coin alone, paying more", r.spend("twice", cvn("3.00000001"), "dest", 1), "")
		r.admit("its first coin again, now that nothing waits on it", r.spend("twice", cvn("0.1"), "dest", 0), "")
	})

	add("a transfer too large for any block", true, 7000, 5000, 3, func(r *waitingRun) {
		r.mineTo("a")
		r.mineTo("b")
		r.begin()
		key := r.key("a")
		input := answerCoinInput(r.paid["a"][0], 0)
		var outputs []UTXOOutput
		for i := 0; i < 40; i++ {
			outputs = append(outputs, answerPays(testAddress(fmt.Sprintf("dest-%d", i)), cvn("1")))
		}
		large := answerTransfer(key, r.at, []UTXOInput{input}, outputs, input.AmountUnits-cvn("40"))
		if budget := blockTransferBudgetBytes(); transactionSizeBytes(large) <= budget {
			r.t.Fatalf("set-up: the transfer is %d bytes and a block holds %d", transactionSizeBytes(large), budget)
		}
		r.admit("a transfer with forty outputs, where a block has room for 1,000 bytes of transfers", large, "no")
		r.admit("a small one", r.spend("b", cvn("1"), "dest"), "")
	})

	add("a full table: who makes way for whom", true, 300000, 5, 3, func(r *waitingRun) {
		names := []string{"k01", "k02", "k03", "k04", "k05", "k06", "k07", "k08", "k09", "k10", "k11", "k12", "k13", "k14", "k15", "k16"}
		for _, name := range names {
			r.mineTo(name)
		}
		r.begin()
		// The next block is the seventeenth: the coins of k15 and k16 are
		// under three blocks old, the others settled.
		r.admit("pays 5", r.spend("k01", cvn("5"), "dest"), "")
		r.wait(5)
		r.admit("pays 3", r.spend("k02", cvn("3"), "dest"), "")
		r.wait(5)
		r.admit("pays 3, and came later", r.spend("k03", cvn("3"), "dest"), "")
		r.wait(5)
		r.admit("no fee, a young coin", r.spend("k15", 0, "dest"), "")
		r.wait(5)
		r.admit("no fee, a settled coin: the table is full now", r.spend("k04", 0, "dest"), "")
		r.wait(5)
		r.admit("no fee, a young coin: it has no claim on a place", r.spend("k16", 0, "dest"), "no")
		r.admit("no fee, a settled coin: the young one makes way", r.spend("k05", 0, "dest"), "")
		r.wait(5)
		r.admit("no fee, a settled coin, with two such waiting: more than the fifth kept for them", r.spend("k06", 0, "dest"), "no")
		r.admit("pays 1: the newer of the two settled ones makes way", r.spend("k07", cvn("1"), "dest"), "")
		r.wait(5)
		r.admit("pays 1, where the cheapest waiting pays 1", r.spend("k08", cvn("1"), "dest"), "no")
		r.admit("pays 2: the one that pays 1 makes way", r.spend("k09", cvn("2"), "dest"), "")
		r.wait(5)
		r.admit("pays 4: the one that pays 2 makes way", r.spend("k10", cvn("4"), "dest"), "")
		r.wait(5)
		r.admit("pays 4: of the two that pay 3, the later makes way", r.spend("k11", cvn("4"), "dest"), "")
		r.admit("no fee, a settled coin, with one such waiting: the fifth kept for them is taken", r.spend("k12", 0, "dest"), "no")
		r.wait(2*3600 - 43)
		r.admit("two hours and two seconds after the first came: no fee, a young coin, and the first makes way for having waited too long", r.spend("k16", 0, "dest"), "")
		r.selectFor("what a miner takes now", 10)
	})

	add("a full table of paying transfers, and the fifth kept for those that pay nothing", true, 300000, 5, 3, func(r *waitingRun) {
		for _, name := range []string{"k1", "k2", "k3", "k4", "k5", "k6", "k7", "k8", "k9", "y1", "y2"} {
			r.mineTo(name)
		}
		r.begin()
		for i, name := range []string{"k1", "k2", "k3", "k4", "k5"} {
			r.admit(fmt.Sprintf("pays %d", i+1), r.spend(name, cvn(fmt.Sprint(i+1)), "dest"), "")
			r.wait(5)
		}
		r.admit("no fee, a young coin", r.spend("y1", 0, "dest"), "no")
		r.admit("no fee, a settled coin: the cheapest paying one makes way", r.spend("k6", 0, "dest"), "")
		r.wait(5)
		r.admit("a second such: the fifth is taken", r.spend("k7", 0, "dest"), "no")
		r.admit("pays 2, where the cheapest waiting pays 2", r.spend("k8", cvn("2"), "dest"), "no")
		r.admit("pays 2.00000001", r.spend("k8", cvn("2.00000001"), "dest"), "")
	})

	add("what a miner takes, a block that carries it, and blocks that come off again", true, 300000, 5000, 3, func(r *waitingRun) {
		names := []string{"p1", "p2", "p3", "p4", "p5", "s1", "s2", "x1", "late", "y1", "y2"}
		for _, name := range names {
			r.mineTo(name)
		}
		r.begin()
		for i, name := range []string{"p1", "p2", "p3", "p4", "p5"} {
			r.admit(fmt.Sprintf("pays %d", i+1), r.spend(name, cvn(fmt.Sprint(i+1)), "dest"), "")
			r.wait(1)
		}
		r.admit("no fee, settled, came first", r.spend("s1", 0, "dest"), "")
		r.wait(1)
		r.admit("no fee, settled, came second", r.spend("s2", 0, "dest"), "")
		r.wait(1)
		r.admit("no fee, a young coin", r.spend("y1", 0, "dest"), "")
		r.selectFor("room for five: four that pay and one that does not", 5)
		r.selectFor("room for ten: all of them", 10)
		r.selectFor("room for one", 1)
		r.selectFor("room for none", 0)
		r.selection("the choice for this newest block", 5)
		r.admit("one more that pays, and pays most", r.spend("late", cvn("9"), "dest"), "")
		r.selection("asked again at once: the choice made a moment ago", 5)
		r.selection("asked for another number: a fresh choice", 6)
		r.wait(6)
		r.selection("six seconds on: a fresh choice", 6)
		// A block that carries four of them, and a transfer of another
		// owner's coin that was never waiting here.
		chosen := r.selectFor("what goes into the block", 4)
		r.block("a block with those four", chosen)
		r.selectFor("what is left for the next block", 10)
		// A block that spends the coin of a waiting transfer another way.
		other := r.spend("s2", cvn("1"), "elsewhere")
		r.block("a block that spends a waiting transfer's coin another way", []Transaction{other})
		r.selectFor("the waiting transfer whose coin is gone is dropped", 10)
		r.rollback("the last two blocks come off: their transfers go back to waiting", 11)
		r.selectFor("what a miner takes after that", 10)
	})

	add("a network that does not sweep: the highest fee first", false, 300000, 5000, 3, func(r *waitingRun) {
		for _, name := range []string{"k1", "k2", "k3", "k4", "k5", "k6"} {
			r.mineTo(name)
		}
		r.begin()
		r.admit("no fee", r.spend("k1", 0, "dest"), "")
		r.wait(1)
		r.admit("pays 2", r.spend("k2", cvn("2"), "dest"), "")
		r.wait(1)
		r.admit("no fee, came later", r.spend("k3", 0, "dest"), "")
		r.wait(1)
		r.admit("pays 7", r.spend("k4", cvn("7"), "dest"), "")
		r.selectFor("room for three", 3)
		r.selectFor("room for ten", 10)
	})

	if len(fills) == 0 || len(scripts) == 0 {
		t.Fatal("the tool made no answers")
	}
	events := 0
	for _, script := range scripts {
		events += len(script.Events)
	}
	t.Logf("%d fills, %d scripts, %d events", len(fills), len(scripts), events)
	t.Run("the file", func(t *testing.T) {
		startTestChain(t, "devnet")
		writeAnswerFile(t, "waiting.json",
			"The transfers a node keeps waiting: what a miner chooses from a list of them, and scripts of transfers offered to a node, time passing, blocks stored and blocks taken off, with what the node holds after each event.",
			map[string]any{
				"fills":   fills,
				"scripts": scripts,
			})
	})
}
