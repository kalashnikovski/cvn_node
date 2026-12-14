//go:build answerkey

package node

// THE ANSWER KEY: WHAT A MINER DECIDES
//
// Like answer_key_test.go, this file is not part of the program and is built
// only when asked for by name. It writes down what this program's miner
// decides before it tries a nonce: what a block holds (buildBlockContents in
// builtin_miner.go), what date it gives the block and whether it must wait
// for its clock (minerBlockDate, mustWaitForClock in mining_readiness.go),
// whether it holds back (decideMiningHold, setMiningHold), and what it
// shows of itself (minerStatus).
//
// Nothing here reads the clock or rolls dice.
//
// To write the file:
//
//	CVN_ANSWER_KEY_DIR=FOLDER go test -tags answerkey -run 'TestWriteTheMinerAnswers$' -count=1 ./node/

import (
	"bytes"
	"log"
	"strings"
	"sync/atomic"
	"testing"
)

type minerRelief struct {
	Parent int64 `json:"parent"`
	Plain  int64 `json:"plain"`
	Latest int64 `json:"latest"`
	Date   int64 `json:"date"`
}

type minerWait struct {
	Date int64 `json:"date"`
	Now  int64 `json:"now"`
	Wait bool  `json:"wait"`
}

type minerHold struct {
	TipHeight int64  `json:"tip_height"`
	TipAge    int64  `json:"tip_age"`
	Best      int64  `json:"best"`
	Answered  bool   `json:"answered"`
	Held      int64  `json:"held"`
	Hold      bool   `json:"hold"`
	Resync    bool   `json:"resync"`
	Reason    string `json:"reason"`
}

type minerStatusAnswer struct {
	CatchingUp bool   `json:"catching_up"`
	Held       bool   `json:"held"`
	Heard      int64  `json:"heard"`
	Local      int64  `json:"local"`
	Reason     string `json:"reason"`
	Text       string `json:"text"`
	Working    bool   `json:"working"`
	Short      string `json:"short"`
}

type minerAverage struct {
	Readings []float64 `json:"readings"`
	Count    int       `json:"count"`
	Average  float64   `json:"average"`
}

type minerHoldStep struct {
	Hold   bool   `json:"hold"`
	Reason string `json:"reason"`
	// The answers.
	Said   []string `json:"said"`
	Active bool     `json:"active"`
	Shown  string   `json:"shown"`
}

type minerEvent struct {
	// "admit", "block", "build", "date".
	Do   string `json:"do"`
	Note string `json:"note"`
	Tx   string `json:"tx,omitempty"`
	// A block stored, as it is kept.
	Block string `json:"block,omitempty"`
	// What a block is built for.
	Miner      string `json:"miner,omitempty"`
	Timestamp  int64  `json:"timestamp,omitempty"`
	Uniqueness string `json:"uniqueness"`
	// How the reward is divided: "" for all of it to the miner, "two" for
	// six tenths to one address and the rest to another, "nobody" for a
	// division that names no one.
	Divide string `json:"divide"`
	// The moment a date is asked for.
	Now int64 `json:"now,omitempty"`
	// The answers.
	Contents        string `json:"contents,omitempty"`
	Date            int64  `json:"date"`
	MustWait        bool   `json:"must_wait"`
	Difficulty      int64  `json:"difficulty"`
	PlainDifficulty int64  `json:"plain_difficulty"`
}

type minerScript struct {
	Name string `json:"name"`
	// The network's economics, as far as they differ from script to script.
	EpochBlocks       int64 `json:"epoch_blocks"`
	EmissionEpochs    int64 `json:"emission_epochs"`
	VaultPayoutBlocks int64 `json:"vault_payout_blocks"`
	// The blocks the script starts from, after the first.
	Blocks []string      `json:"blocks"`
	Events []*minerEvent `json:"events"`
}

type minerAnswers struct {
	Reliefs   []minerRelief       `json:"reliefs"`
	Waits     []minerWait         `json:"waits"`
	Holds     []minerHold         `json:"holds"`
	Statuses  []minerStatusAnswer `json:"statuses"`
	Averages  []minerAverage      `json:"averages"`
	HoldSteps []minerHoldStep     `json:"hold_steps"`
	Scripts   []minerScript       `json:"scripts"`
}

// minerRun is one script being written.
type minerRun struct {
	t      *testing.T
	script *minerScript
	at     int64
	key    answerKey
	// The reward transactions that paid the tool's key.
	paid []string
}

func (r *minerRun) stored(note string, block Block) {
	r.t.Helper()
	if !ValidateBlockSignatures(block) {
		r.t.Fatalf("set-up: %s: block #%d failed validation", r.script.Name, block.Index)
	}
	if !SaveBlockToStorageInternal(block) {
		r.t.Fatalf("set-up: %s: block #%d was not stored", r.script.Name, block.Index)
	}
	backgroundWork.Wait()
	if r.script.Blocks == nil {
		return
	}
	r.script.Events = append(r.script.Events, &minerEvent{Do: "block", Note: note, Block: waitingText(r.t, block)})
}

// mine adds a block, so many seconds after the last, that pays the tool's
// key the whole reward.
func (r *minerRun) mine(note string, gap int64, transfers ...Transaction) {
	r.t.Helper()
	r.at += gap
	block := mineTestBlock(r.t, r.at, r.key.Address, transfers, 0)
	r.paid = append(r.paid, block.Transactions[0].ID)
	r.stored(note, block)
}

// mineClaiming adds a block whose miner claims only so much, which leaves
// the rest in the vault.
func (r *minerRun) mineClaiming(note string, gap, units int64) {
	r.t.Helper()
	r.at += gap
	r.stored(note, mineTestBlock(r.t, r.at, testAddress("modest-miner"), nil, units))
}

// minePayingNobody adds a block whose reward names no one.
func (r *minerRun) minePayingNobody(note string, gap int64, transfers ...Transaction) {
	r.t.Helper()
	r.at += gap
	r.stored(note, mineTestBlockPaying(r.t, r.at, testAddress("unpaid-miner"), nil, transfers))
}

// begin writes down the chain a script starts from.
func (r *minerRun) begin() {
	r.t.Helper()
	backgroundWork.Wait()
	r.script.Blocks = []string{}
	for _, block := range localChain()[1:] {
		r.script.Blocks = append(r.script.Blocks, waitingText(r.t, block))
	}
}

// spend is a transfer of one of the key's coins to someone else, with a fee.
func (r *minerRun) spend(coin int, feeUnits int64) Transaction {
	r.t.Helper()
	input := answerCoinInput(r.paid[coin], 0)
	if input.AmountUnits == 0 {
		r.t.Fatalf("set-up: %s: no coin %d", r.script.Name, coin)
	}
	return answerTransfer(r.key, r.at, []UTXOInput{input}, []UTXOOutput{answerPays(testAddress("someone"), input.AmountUnits-feeUnits)}, feeUnits)
}

func (r *minerRun) admit(note string, tx Transaction) {
	r.t.Helper()
	if err := AdmitTransactionToMempool(tx); err != nil {
		r.t.Fatalf("set-up: %s: %s: %v", r.script.Name, note, err)
	}
	r.script.Events = append(r.script.Events, &minerEvent{Do: "admit", Note: note, Tx: waitingText(r.t, tx)})
}

func (r *minerRun) build(note, miner string, timestamp int64, uniqueness, divide string) {
	r.t.Helper()
	tip := GetLatestBlockInternal()
	var contents []Transaction
	switch divide {
	case "":
		contents = buildBlockContents(tip, miner, timestamp, uniqueness)
	case "two":
		contents = buildBlockContentsDivided(tip, miner, timestamp, uniqueness, func(totalUnits int64) []UTXOOutput {
			first := totalUnits * 6 / 10
			return []UTXOOutput{answerPays(testAddress("first-of-a-pool"), first), answerPays(testAddress("second-of-a-pool"), totalUnits-first)}
		})
	case "nobody":
		contents = buildBlockContentsDivided(tip, miner, timestamp, uniqueness, func(int64) []UTXOOutput { return nil })
	default:
		r.t.Fatalf("no division called %s", divide)
	}
	r.script.Events = append(r.script.Events, &minerEvent{Do: "build", Note: note, Miner: miner, Timestamp: timestamp, Uniqueness: uniqueness, Divide: divide, Contents: waitingText(r.t, contents)})
}

// dates asks what date a miner gives its block at moments so many seconds
// after the newest block's own date.
func (r *minerRun) dates(after ...int64) {
	tip := GetLatestBlockInternal()
	for _, seconds := range after {
		now := tip.Timestamp + seconds
		date := minerBlockDate(tip, now)
		plain := now
		if plain <= tip.Timestamp {
			plain = tip.Timestamp + 1
		}
		r.script.Events = append(r.script.Events, &minerEvent{
			Do: "date", Now: now, Date: date, MustWait: mustWaitForClock(date, now),
			Difficulty: int64(CalculateNextDifficulty(tip, date)), PlainDifficulty: int64(CalculateNextDifficulty(tip, plain)),
		})
	}
}

func minerScriptOf(t *testing.T, name string, epochBlocks, emissionEpochs, vaultPayoutBlocks int64, play func(r *minerRun)) minerScript {
	t.Helper()
	script := minerScript{Name: name, EpochBlocks: epochBlocks, EmissionEpochs: emissionEpochs, VaultPayoutBlocks: vaultPayoutBlocks, Events: []*minerEvent{}}
	t.Run(name, func(t *testing.T) {
		t.Chdir(t.TempDir())
		startTestChain(t, "devnet")
		economics := GenesisEconomics{
			BlockSeconds: 45, EpochBlocks: epochBlocks, EmissionEpochs: emissionEpochs, InitialRewardUnits: cvn("50"),
			VaultPayoutBlocks: vaultPayoutBlocks, MinOutputUnits: 10000, ReorgLimitBlocks: 100,
		}
		Params.Economics = &economics
		waitingForget()
		t.Cleanup(func() {
			backgroundWork.Wait()
			waitingForget()
		})
		play(&minerRun{t: t, script: &script, at: Params.GenesisTimestamp + 100, key: answerKeyFor("miner answers")})
	})
	if script.Blocks == nil || len(script.Events) == 0 {
		t.Fatalf("%s: the script wrote nothing", name)
	}
	return script
}

func TestWriteTheMinerAnswers(t *testing.T) {
	var answers minerAnswers

	// ------------------------------------------------------------------
	// The moment a halving for a late block begins
	// ------------------------------------------------------------------
	const parent int64 = 1790000000
	for _, plain := range []int64{1, 100, 359, 360, 361, 500, 540, 541, 2000} {
		for _, latest := range []int64{-50, 0, 1, 359, 360, 361, 539, 540, 541, 719, 720, 721, 100000} {
			answers.Reliefs = append(answers.Reliefs, minerRelief{
				Parent: parent, Plain: parent + plain, Latest: parent + latest,
				Date: dateClaimingRelief(parent, parent+plain, parent+latest),
			})
		}
	}
	for _, ahead := range []int64{-100000, -1, 0, 1, 109, 110, 111, 119, 120, 121, 100000} {
		answers.Waits = append(answers.Waits, minerWait{Date: parent + ahead, Now: parent, Wait: mustWaitForClock(parent+ahead, parent)})
	}

	// ------------------------------------------------------------------
	// Whether a miner holds back
	// ------------------------------------------------------------------
	for _, tipHeight := range []int64{0, 1, 19, 20, 21, 500} {
		for _, tipAge := range []int64{-5, 0, 359, 360, 361, 5000} {
			for _, ahead := range []int64{-500, -1, 0, 1, 100} {
				for _, answered := range []bool{false, true} {
					for _, held := range []int64{-1, 0, 119, 120, 121} {
						hold, resync, reason := decideMiningHold(tipHeight, tipAge, tipHeight+ahead, answered, held)
						answers.Holds = append(answers.Holds, minerHold{
							TipHeight: tipHeight, TipAge: tipAge, Best: tipHeight + ahead, Answered: answered, Held: held,
							Hold: hold, Resync: resync, Reason: reason,
						})
					}
				}
			}
		}
	}

	// ------------------------------------------------------------------
	// What a miner shows of itself
	// ------------------------------------------------------------------
	savedSyncing, savedHold, savedHeard := atomic.LoadInt32(&IsSyncingActive), atomic.LoadInt32(&MiningHoldActive), atomic.LoadInt64(&networkHeightHeard)
	savedShown, _ := miningHoldReasonShown.Load().(string)
	savedLast := miningHoldLastReason
	t.Cleanup(func() {
		atomic.StoreInt32(&IsSyncingActive, savedSyncing)
		atomic.StoreInt32(&MiningHoldActive, savedHold)
		atomic.StoreInt64(&networkHeightHeard, savedHeard)
		miningHoldReasonShown.Store(savedShown)
		miningHoldLastReason = savedLast
	})
	flagOf := func(set bool) int32 {
		if set {
			return 1
		}
		return 0
	}
	for _, catchingUp := range []bool{false, true} {
		for _, held := range []bool{false, true} {
			for _, heard := range []int64{0, 1, 5, 100, 1000, 3} {
				for _, local := range []int64{0, 1, 5, 50, 99, 999, 1000, 2000} {
					for _, reason := range []string{"", "the network is at block #7 and this node is at #5", "no other node could be reached to confirm this node is up to date"} {
						atomic.StoreInt32(&IsSyncingActive, flagOf(catchingUp))
						atomic.StoreInt32(&MiningHoldActive, flagOf(held))
						atomic.StoreInt64(&networkHeightHeard, heard)
						miningHoldReasonShown.Store(reason)
						text, working := minerStatus(local)
						answers.Statuses = append(answers.Statuses, minerStatusAnswer{
							CatchingUp: catchingUp, Held: held, Heard: heard, Local: local, Reason: reason,
							Text: text, Working: working, Short: minerStatusShort(local),
						})
					}
				}
			}
		}
	}
	atomic.StoreInt32(&IsSyncingActive, 0)
	for _, average := range []minerAverage{
		{Readings: []float64{}, Count: 5},
		{Readings: []float64{3}, Count: 5},
		{Readings: []float64{1, 2, 3, 4}, Count: 4},
		{Readings: []float64{1, 2, 3, 4}, Count: 3},
		{Readings: []float64{1, 2, 3, 4}, Count: 1},
		{Readings: []float64{1, 2, 3, 4}, Count: 0},
		{Readings: []float64{0.1, 0.2, 0.3}, Count: 60},
		{Readings: []float64{1e300, 1e300, -1e300}, Count: 2},
	} {
		average.Average = averageOfLast(average.Readings, average.Count)
		answers.Averages = append(answers.Averages, average)
	}

	// ------------------------------------------------------------------
	// A hold set and lifted, and what the owner is told
	// ------------------------------------------------------------------
	var lines bytes.Buffer
	savedOutput, savedFlags := log.Writer(), log.Flags()
	log.SetOutput(&lines)
	log.SetFlags(0)
	atomic.StoreInt32(&MiningHoldActive, 0)
	miningHoldLastReason = ""
	miningHoldReasonShown.Store("")
	behind, alone := "the network is at block #30 and this node is at #25", "no other node could be reached to confirm this node is up to date"
	for _, step := range []minerHoldStep{
		{Hold: false}, {Hold: true, Reason: behind}, {Hold: true, Reason: behind},
		{Hold: true, Reason: alone}, {Hold: true, Reason: behind}, {Hold: false}, {Hold: false},
		{Hold: true, Reason: ""}, {Hold: true, Reason: ""}, {Hold: false, Reason: "not looked at"},
		{Hold: true, Reason: alone}, {Hold: false}, {Hold: true, Reason: alone},
	} {
		lines.Reset()
		setMiningHold(step.Hold, step.Reason)
		step.Said = []string{}
		for _, line := range strings.Split(lines.String(), "\n") {
			if line != "" {
				step.Said = append(step.Said, line)
			}
		}
		step.Active = atomic.LoadInt32(&MiningHoldActive) == 1
		step.Shown, _ = miningHoldReasonShown.Load().(string)
		answers.HoldSteps = append(answers.HoldSteps, step)
	}
	log.SetOutput(savedOutput)
	log.SetFlags(savedFlags)
	atomic.StoreInt32(&MiningHoldActive, 0)

	// ------------------------------------------------------------------
	// A block built, and the date it is given
	// ------------------------------------------------------------------
	const never = 1000000000000000
	moments := []int64{-100000, -200, -1, 0, 1, 44, 100, 239, 240, 241, 249, 250, 251, 300, 359, 360, 361, 400, 429, 430, 431, 500, 539, 540, 541, 600, 609, 610, 611, 719, 720, 900, 3600, 86400}
	miner := testAddress("the-miner")
	answers.Scripts = append(answers.Scripts, minerScriptOf(t, "the first blocks of a chain", 1000000, 7, never, func(r *minerRun) {
		for i := 0; i < 5; i++ {
			r.mine("", 45)
		}
		r.begin()
		r.dates(moments...)
		r.build("nothing waits", miner, r.at+45, "0", "")
		r.mine("the nineteenth block", 45*14)
		r.dates(moments...)
		r.mine("the twentieth block", 45)
		r.dates(moments...)
		r.mine("the twenty-first block", 45)
		r.dates(moments...)
	}))
	answers.Scripts = append(answers.Scripts, minerScriptOf(t, "a chain past its first blocks", 1000000, 7, never, func(r *minerRun) {
		for i := 0; i < 25; i++ {
			r.mine("", 45)
		}
		r.begin()
		r.dates(moments...)
		r.build("nothing waits", miner, r.at+45, "0", "")
		r.build("another attempt", miner, r.at+45, "100000000", "")
		r.build("no uniqueness at all", miner, r.at+45, "", "")
		r.build("another date", miner, r.at+46, "0", "")
		r.build("another miner", testAddress("another-miner"), r.at+45, "0", "")
		r.build("a miner with no address", "", r.at+45, "0", "")
		r.build("divided in two", miner, r.at+45, "0", "two")
		r.build("divided among nobody", miner, r.at+45, "0", "nobody")
		r.admit("a transfer that pays a fee", r.spend(0, 30000))
		r.admit("one that pays more", r.spend(1, 70000))
		r.admit("one that pays less", r.spend(2, 20000))
		// The choice of transfers made for the newest block a moment ago is
		// used again for five seconds, so a block built now holds none.
		r.build("three transfers wait, and the choice is a moment old", miner, r.at+45, "0", "")
		r.mine("a block that takes one of them", 45, r.spend(0, 30000))
		r.build("two transfers wait", miner, r.at+45, "0", "")
		r.build("two transfers wait, divided in two", miner, r.at+45, "7", "two")
		r.mine("a slow block", 400)
		r.dates(moments...)
		r.mine("a block dated a second after it", 1)
		r.dates(moments...)
	}))
	answers.Scripts = append(answers.Scripts, minerScriptOf(t, "a reward too small to be a coin", 8, 1, never, func(r *minerRun) {
		for i := 0; i < 8; i++ {
			r.mine("", 45)
		}
		r.minePayingNobody("the first block with no new coins", 45)
		r.begin()
		r.build("no reward, and nothing waits", miner, r.at+45, "0", "")
		r.build("no reward, divided in two", miner, r.at+45, "0", "two")
		r.minePayingNobody("a block that pays nobody", 45)
		r.admit("a fee too small to be a coin", r.spend(0, 9999))
		r.minePayingNobody("another that pays nobody", 45)
		r.build("a fee too small to be a coin", miner, r.at+45, "0", "")
		r.minePayingNobody("a block that takes it and pays nobody", 45, r.spend(0, 9999))
		r.admit("a fee that is just a coin", r.spend(1, 10000))
		r.minePayingNobody("one more that pays nobody", 45)
		r.build("a fee that is just a coin", miner, r.at+45, "0", "")
		r.build("a fee that is just a coin, divided in two", miner, r.at+45, "0", "two")
	}))
	answers.Scripts = append(answers.Scripts, minerScriptOf(t, "the vault pays out", 1000000, 7, 10, func(r *minerRun) {
		for i := 0; i < 3; i++ {
			r.mine("", 45)
		}
		r.mineClaiming("a miner that claims one coin of fifty", 45, cvn("1"))
		r.begin()
		r.build("the vault holds forty-nine coins", miner, r.at+45, "0", "")
		r.mine("a block that takes the vault's payout", 45)
		r.build("the vault holds a tenth less", miner, r.at+45, "0", "")
		r.admit("a transfer that pays a fee", r.spend(0, 123456))
		r.mine("another", 45)
		r.build("the vault's payout and a fee", miner, r.at+45, "0", "two")
	}))

	if len(answers.Holds) < 1000 || len(answers.Statuses) < 500 || len(answers.Scripts) != 4 {
		t.Fatalf("too little was written: %d holds, %d statuses, %d scripts", len(answers.Holds), len(answers.Statuses), len(answers.Scripts))
	}
	writeAnswerFile(t, "miner.json", "What a miner decides before it tries a nonce (builtin_miner.go, mining_readiness.go): the moment a halving for a late block begins, whether a miner must wait for its clock, whether it holds back, what it shows of itself, a hold set and lifted with what the owner is told, and four scripts on small chains with the blocks a miner builds and the dates it gives them", answers)
}
