//go:build answerkey

package node

// THE ANSWER KEY: WHAT A NODE DOES WITH A BLOCK OR A TRANSFER FROM ANOTHER NODE
//
// Like answer_key_test.go, this file is not part of the program and is built
// only when asked for by name. It writes down what this program does with
// the blocks and the transfers that other nodes send it: processWireBlockFrom
// and what it calls (placeWireBlock, ProcessIncomingNetworkBlock,
// placeAfterItsParentFrom, holdSenderToBlock), the check a transfer goes
// through before it is kept and passed on (the checker of
// queueIncomingTransfer, holdSenderToTransfer), and blockCarriesBadWork.
//
// A script is a small chain, the blocks and transfers the tool made for it
// (each written down as it is sent), and a run of steps. After every step
// the tool writes down what can be seen from outside: the newest block,
// which of the addresses named are refused and which have a good record,
// the points held against each, the count of races, whether a pass was asked
// for, whether a block was noted as missed, which blocks were passed on,
// how many blocks are kept waiting for a parent, how many announced blocks
// are followed, which transfers wait, and what the program printed or
// logged.
//
// No node is called: the node has no seeds to ask and no sources, and what
// has to be waited for (work left to finish by itself, a pass that was
// started and finds nobody) is waited for before anything is read.
//
// What changes from run to run is written the same every time: how long a
// block took to come or to be checked is written as <seconds>.
//
// To write the file:
//
//	CVN_ANSWER_KEY_DIR=FOLDER go test -tags answerkey -run 'TestWriteTheArrivalAnswers$' -count=1 ./node/

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	arriveStranger = "198.51.100.7"
	arriveOther    = "198.51.100.8"
	arriveSeed     = "203.0.113.9"
)

// arriveAsked is a block this node asked for after an announcement: it is in
// the table of blocks that are followed, asked for so many milliseconds ago.
type arriveAsked struct {
	Block string `json:"block"`
	AgoMs int64  `json:"ago_ms"`
}

type arriveStep struct {
	// What is done. "arrive": a block comes from an address (processWireBlockFrom).
	// "transfer": a transfer comes from an address. "bad_work": blockCarriesBadWork
	// is asked about the blocks named. "settle": nothing is done, and work
	// left to finish by itself is waited for.
	Do   string `json:"do"`
	Note string `json:"note,omitempty"`
	// The name of a block of the script, of a transfer, or of several blocks.
	Block    string   `json:"block,omitempty"`
	Transfer string   `json:"transfer,omitempty"`
	Blocks   []string `json:"blocks,omitempty"`
	From     string   `json:"from"`
	// Not waited for: what the step started may still be running when the
	// answers are written down (a block kept for its parent).
	NoWait bool `json:"no_wait,omitempty"`

	// The answers.
	TipHeight  int64          `json:"tip_height"`
	TipHash    string         `json:"tip_hash"`
	Refused    []string       `json:"refused"`
	Good       []string       `json:"good"`
	Faults     map[string]int `json:"faults"`
	Races      int64          `json:"races"`
	RaceBlocks int64          `json:"race_blocks"`
	PassAsked  bool           `json:"pass_asked"`
	Missed     bool           `json:"missed"`
	PassedOn   []string       `json:"passed_on"`
	Kept       int            `json:"kept"`
	Fetches    int            `json:"fetches"`
	Waiting    []string       `json:"waiting"`
	// What AdmitTransactionToMempool said of a transfer; empty if it took it.
	Refusal string `json:"refusal"`
	// What blockCarriesBadWork said of each of the blocks named.
	Carries []bool   `json:"carries"`
	Lines   []string `json:"lines"`
}

type arriveScript struct {
	Name  string `json:"name"`
	About string `json:"about"`
	// The chain is mined with RandomX, and checked with a real engine.
	RandomX bool `json:"random_x"`
	// A pass is changing the chain during every step.
	Changing bool `json:"changing"`
	// The blocks the node holds at the start, from the first on.
	Blocks []string `json:"blocks"`
	// Blocks and transfers the steps name, each as it is sent.
	Named     map[string]string `json:"named"`
	Transfers map[string]string `json:"transfers"`
	// The seeds' addresses: never refused.
	Seeds []string `json:"seeds"`
	// The addresses the answers speak of.
	Addresses []string `json:"addresses"`
	// Blocks that were asked for after an announcement.
	Asked []arriveAsked `json:"asked"`
	// A block that stands on the newest block and is sound, for a test that
	// has to make the chain change by other means than this tool's.
	GateBlock string        `json:"gate_block"`
	Steps     []*arriveStep `json:"steps"`

	hashes map[string]string
}

// ---------------------------------------------------------------------------
// What the program prints and logs
// ---------------------------------------------------------------------------

type arriveOutput struct {
	mu     sync.Mutex
	held   bytes.Buffer
	serial int64
}

// Write takes a line the program logs. What the program printed before it
// is in the buffer first: the printing comes down a pipe that is read on
// another goroutine, and would otherwise sometimes come after.
func (o *arriveOutput) Write(p []byte) (int, error) {
	o.catchUpWithWhatWasPrinted()
	return o.fromPipe(p)
}

// fromPipe takes what the program printed.
func (o *arriveOutput) fromPipe(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.held.Write(p)
}

// catchUpWithWhatWasPrinted waits until all that has been printed so far is
// in the buffer, by printing a line of its own and waiting for it to come.
func (o *arriveOutput) catchUpWithWhatWasPrinted() {
	number := atomic.AddInt64(&o.serial, 1)
	marker := fmt.Sprintf("--arrive-pipe-%d--", number)
	fmt.Fprintln(os.Stdout, marker)
	for waited := 0; waited < 3000; waited++ {
		o.mu.Lock()
		got := strings.Contains(o.held.String(), marker)
		o.mu.Unlock()
		if got {
			return
		}
		time.Sleep(time.Millisecond)
	}
}

var arriveSecondsPattern = regexp.MustCompile(`[0-9]+\.[0-9] seconds`)

// take gives what was printed or logged since it was last asked, without the
// sentence that was printed to be sure everything before it had come.
func (o *arriveOutput) take(marker string) []string {
	for waited := 0; waited < 3000; waited++ {
		o.mu.Lock()
		got := strings.Contains(o.held.String(), marker)
		o.mu.Unlock()
		if got {
			break
		}
		time.Sleep(time.Millisecond)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	lines := []string{}
	for _, line := range strings.Split(o.held.String(), "\n") {
		if line == "" || line == marker || strings.HasPrefix(line, "--arrive-pipe-") {
			continue
		}
		lines = append(lines, arriveSecondsPattern.ReplaceAllString(line, "<seconds> seconds"))
	}
	o.held.Reset()
	return lines
}

// ---------------------------------------------------------------------------
// Making a script
// ---------------------------------------------------------------------------

type arriveBuild struct {
	t *testing.T
	s *arriveScript
	// The date of the newest block mined.
	at  int64
	tip Block
}

func (b *arriveBuild) put(name string, block Block) Block {
	b.t.Helper()
	raw, err := json.Marshal(block)
	if err != nil {
		b.t.Fatal(err)
	}
	if _, twice := b.s.Named[name]; twice {
		b.t.Fatalf("set-up: %s: two blocks called %s", b.s.Name, name)
	}
	b.s.Named[name] = string(raw)
	b.s.hashes[name] = block.Hash
	return block
}

// mine adds blocks to this node's chain, so many seconds apart.
func (b *arriveBuild) mine(count int, gap int64, miner string) {
	b.t.Helper()
	for i := 0; i < count; i++ {
		b.at += gap
		extendTestChain(b.t, b.at, testAddress(miner), nil)
	}
}

// side runs something with this node's blocks above a height taken off, and
// puts them back afterwards, whatever was added meanwhile taken off again.
func (b *arriveBuild) side(height int64, do func()) {
	b.t.Helper()
	backgroundWork.Wait()
	ours := GetLatestBlockInternal()
	StateMutex.Lock()
	removed := rollbackChainToHeightLocked(height)
	StateMutex.Unlock()
	do()
	backgroundWork.Wait()
	StateMutex.Lock()
	restoreChainLocked(height, removed)
	StateMutex.Unlock()
	backgroundWork.Wait()
	if tip := GetLatestBlockInternal(); tip.Hash != ours.Hash {
		b.t.Fatalf("set-up: %s: this node's chain was not put back", b.s.Name)
	}
}

// ahead adds blocks on top of the chain, writes them down under these names
// and takes them off again.
func (b *arriveBuild) ahead(names []string, gap int64, miner string) []Block {
	b.t.Helper()
	backgroundWork.Wait()
	was := GetLatestBlockInternal()
	at := was.Timestamp
	made := []Block{}
	for _, name := range names {
		at += gap
		made = append(made, b.put(name, extendTestChain(b.t, at, testAddress(miner), nil)))
	}
	backgroundWork.Wait()
	StateMutex.Lock()
	rollbackChainToHeightLocked(was.Index)
	StateMutex.Unlock()
	backgroundWork.Wait()
	if tip := GetLatestBlockInternal(); tip.Hash != was.Hash {
		b.t.Fatalf("set-up: %s: the blocks were not taken off again", b.s.Name)
	}
	return made
}

// rival makes a block that stands beside the newest block, on its parent,
// dated as the newest block is. It looks for one that beats the newest block
// (the lower identifier, for the same work) or does not, and that pays
// `reward` units (nought: what it is due).
func (b *arriveBuild) rival(name string, wins bool, reward int64) Block {
	b.t.Helper()
	var found Block
	b.side(b.tip.Index-1, func() {
		for i := 0; ; i++ {
			block := mineTestBlock(b.t, b.tip.Timestamp, testAddress(fmt.Sprintf("%s-%d", name, i)), nil, reward)
			if block.Difficulty != b.tip.Difficulty {
				b.t.Fatalf("set-up: %s: %s has not the work of the newest block", b.s.Name, name)
			}
			if (block.Hash < b.tip.Hash) == wins {
				found = block
				return
			}
		}
	})
	return b.put(name, found)
}

// settle waits for what the program left to finish by itself.
func arriveSettle() {
	backgroundWork.Wait()
	for waited := 0; atomic.LoadInt32(&syncPassRunning) == 1 && waited < 1000; waited++ {
		time.Sleep(5 * time.Millisecond)
	}
}

func arriveForgetRelay() {
	blockRelay.Lock()
	blockRelay.recent, blockRelay.recentOrder = make(map[string]string), nil
	blockRelay.fetching = make(map[string]*blockFetch)
	blockRelay.kept, blockRelay.keptInAll = nil, 0
	blockRelay.Unlock()
}

func arriveForgetRaces() {
	blockRaces.Lock()
	blockRaces.heights, blockRaces.count = make(map[int64]bool), 0
	blockRaces.since, blockRaces.startHeight, blockRaces.started = time.Time{}, 0, false
	blockRaces.Unlock()
}

// ---------------------------------------------------------------------------
// Playing a script
// ---------------------------------------------------------------------------

type arriveRun struct {
	t      *testing.T
	s      *arriveScript
	out    *arriveOutput
	serial int
	blocks map[string]Block
	txs    map[string]Transaction
}

func (r *arriveRun) text(name string) Block {
	block, known := r.blocks[name]
	if !known {
		r.t.Fatalf("set-up: %s: no block called %s", r.s.Name, name)
	}
	return block
}

// read writes down how the node stands.
func (r *arriveRun) read(step *arriveStep, lastPassBefore int64) {
	tip := GetLatestBlockInternal()
	step.TipHeight, step.TipHash = tip.Index, tip.Hash
	step.Refused, step.Good = []string{}, []string{}
	step.Faults = map[string]int{}
	for _, address := range r.s.Addresses {
		if peerIsBanned(address) {
			step.Refused = append(step.Refused, address)
		}
		if peerHasGoodRecord(address) {
			step.Good = append(step.Good, address)
		}
		IPRegistryMutex.Lock()
		if points, held := IPMalformedTrack[limitKey(address)]; held {
			step.Faults[address] = points
		}
		IPRegistryMutex.Unlock()
	}
	step.Races, step.RaceBlocks, _ = blockRaceCount(tip.Index)
	step.PassAsked = atomic.LoadInt64(&lastPassFromBlock) != lastPassBefore
	step.Missed = atomic.LoadInt32(&blockMissedDuringPass) == 1
	step.PassedOn = []string{}
	for name, hash := range r.s.hashes {
		if _, kept := recentBlockPayload(hash); kept {
			step.PassedOn = append(step.PassedOn, name)
		}
	}
	sort.Strings(step.PassedOn)
	blockRelay.Lock()
	step.Kept, step.Fetches = blockRelay.keptInAll, len(blockRelay.fetching)
	blockRelay.Unlock()
	step.Waiting = []string{}
	MempoolMatrix.RLock()
	for id := range MempoolMatrix.Transactions {
		step.Waiting = append(step.Waiting, id)
	}
	MempoolMatrix.RUnlock()
	sort.Strings(step.Waiting)
}

func (r *arriveRun) play(step *arriveStep) {
	r.t.Helper()
	r.serial++
	marker := fmt.Sprintf("--arrive-sync-%d--", r.serial)
	if r.serial == 1 {
		// Whatever the set-up printed is let go.
		r.out.take("--arrive-sync-0--")
	}
	atomic.StoreInt32(&blockMissedDuringPass, 0)
	// No pass follows another by itself: the tool decides what is asked.
	atomic.StoreInt64(&lastPassAfterMiss, time.Now().Add(time.Hour).UnixNano())
	atomic.StoreInt32(&missedBlockPassWaiting, 1)
	lastPassBefore := atomic.LoadInt64(&lastPassFromBlock)
	switch step.Do {
	case "arrive":
		processWireBlockFrom(r.text(step.Block), step.From)
	case "transfer":
		tx, known := r.txs[step.Transfer]
		if !known {
			r.t.Fatalf("set-up: %s: no transfer called %s", r.s.Name, step.Transfer)
		}
		// The checker of queueIncomingTransfer.
		if err := AdmitTransactionToMempool(tx); err == nil {
			BroadcastNewTransaction(tx)
		} else {
			step.Refusal = err.Error()
			holdSenderToTransfer(step.From, tx, err)
		}
	case "bad_work":
		step.Carries = []bool{}
		for _, name := range step.Blocks {
			step.Carries = append(step.Carries, blockCarriesBadWork(r.text(name)))
		}
	case "settle":
	default:
		r.t.Fatalf("set-up: no step called %s", step.Do)
	}
	if !step.NoWait {
		arriveSettle()
		if atomic.LoadInt64(&lastPassFromBlock) != lastPassBefore {
			// A pass was started on a goroutine of its own. It finds nobody to
			// ask; it is given time to begin and to end.
			time.Sleep(150 * time.Millisecond)
			arriveSettle()
		}
	}
	r.read(step, lastPassBefore)
	fmt.Fprintln(os.Stdout, marker)
	step.Lines = r.out.take(marker)
}

// arriveRunScript plays a script the tool built, and fills in the answers.
func arriveRunScript(t *testing.T, s *arriveScript, out *arriveOutput) {
	t.Helper()
	backgroundWork.Wait()
	for _, block := range localChain()[1:] {
		raw, err := json.Marshal(block)
		if err != nil {
			t.Fatal(err)
		}
		s.Blocks = append(s.Blocks, string(raw))
	}
	r := &arriveRun{t: t, s: s, out: out, blocks: make(map[string]Block), txs: make(map[string]Transaction)}
	for name, raw := range s.Named {
		var block Block
		if err := json.Unmarshal([]byte(raw), &block); err != nil {
			t.Fatal(err)
		}
		r.blocks[name] = block
	}
	for name, raw := range s.Transfers {
		var tx Transaction
		if err := json.Unmarshal([]byte(raw), &tx); err != nil {
			t.Fatal(err)
		}
		r.txs[name] = tx
	}
	// The node as it stands at the start: nobody known, nothing passed on,
	// nothing followed, no race counted, no pass asked for.
	standingReset()
	forgetOwnDamage()
	arriveForgetRelay()
	arriveForgetRaces()
	atomic.StoreInt64(&lastPassFromBlock, 0)
	atomic.StoreInt32(&blockMissedDuringPass, 0)
	atomic.StoreInt32(&IsSyncingActive, 0)
	Params.SeedHosts = s.Seeds
	for _, asked := range s.Asked {
		hash, known := s.hashes[asked.Block]
		if !known {
			t.Fatalf("set-up: %s: no block called %s", s.Name, asked.Block)
		}
		at := time.Now().Add(-time.Duration(asked.AgoMs) * time.Millisecond)
		blockRelay.Lock()
		blockRelay.fetching[hash] = &blockFetch{began: at, lastAsked: at, first: "198.51.100.200", heard: map[string]net.Conn{}}
		blockRelay.Unlock()
	}
	if s.Changing {
		atomic.StoreInt32(&IsSyncingActive, 1)
	}
	t.Cleanup(func() {
		atomic.StoreInt32(&IsSyncingActive, 0)
		atomic.StoreInt32(&missedBlockPassWaiting, 0)
		atomic.StoreInt64(&lastPassAfterMiss, 0)
		atomic.StoreInt32(&blockMissedDuringPass, 0)
		arriveSettle()
		arriveForgetRelay()
		standingReset()
	})
	fmt.Fprintln(os.Stdout, "--arrive-sync-0--")
	for _, step := range s.Steps {
		r.play(step)
	}
	atomic.StoreInt32(&IsSyncingActive, 0)
}

// arriveScriptOf builds a script on a chain of the tool's own and plays it.
func arriveScriptOf(t *testing.T, name, about string, randomX bool, build func(b *arriveBuild), out *arriveOutput) *arriveScript {
	t.Helper()
	s := &arriveScript{
		Name: name, About: about, RandomX: randomX, Blocks: []string{},
		Named: map[string]string{}, Transfers: map[string]string{}, Seeds: []string{},
		Addresses: []string{arriveStranger, arriveOther, arriveSeed}, Asked: []arriveAsked{},
		Steps: []*arriveStep{}, hashes: map[string]string{},
	}
	t.Run(name, func(t *testing.T) {
		t.Chdir(t.TempDir())
		if randomX {
			startRandomXChain(t, []PowEra{{FromHeight: 1, Algorithm: PowRandomX, MinDifficulty: 32}})
			Params.HeartbeatInitialDifficulty = 32
		} else {
			startTestChain(t, "devnet")
		}
		// No node is called: there are no seeds and no sources to ask.
		Params.SeedHosts, Params.ExtraSyncURLs = nil, nil
		savedSources := operatorSyncSources
		operatorSyncSources = nil
		t.Cleanup(func() { operatorSyncSources = savedSources })
		freshBlockRelay(t)
		asAPrivateNode(t, false)
		forgetWhoMayBeAsked(t)
		passForgetSources()
		t.Cleanup(passForgetSources)
		waitingForget()
		t.Cleanup(func() { backgroundWork.Wait(); waitingForget() })
		atomic.StoreInt64(&networkHeightHeard, 0)
		b := &arriveBuild{t: t, s: s, at: Params.GenesisTimestamp + 100}
		build(b)
		backgroundWork.Wait()
		arriveRunScript(t, s, out)
	})
	if len(s.Steps) == 0 || s.Steps[len(s.Steps)-1].TipHash == "" {
		t.Fatalf("%s: the script did not run to its end", name)
	}
	return s
}

func (b *arriveBuild) step(do, block, from string) *arriveStep {
	step := &arriveStep{Do: do, Block: block, From: from}
	b.s.Steps = append(b.s.Steps, step)
	return step
}

// arriveStart mines a chain and notes its newest block.
func (b *arriveBuild) start(count int, gap int64) {
	b.t.Helper()
	b.mine(count, gap, "miner")
	b.tip = GetLatestBlockInternal()
	b.put("tip", b.tip)
}

// arriveLeadingBlocks makes the blocks nearly every script uses: a sound
// block on the newest block, one that breaks a rule though its work is good,
// the blocks that stand beside the newest block, a block on another branch,
// blocks above and a block dated too far ahead.
func (b *arriveBuild) usual() {
	b.t.Helper()
	// Blocks on top of the newest block, taken off again: a sound block, two
	// others on the same parent, and the blocks on top of the first.
	backgroundWork.Wait()
	sound := b.put("sound", extendTestChain(b.t, b.tip.Timestamp+45, testAddress("miner-ahead"), nil))
	b.put("above2_b", mineTestBlock(b.t, sound.Timestamp+45, testAddress("child-b"), nil, 0))
	b.put("above2_c", mineTestBlock(b.t, sound.Timestamp+45, testAddress("child-c"), nil, 0))
	b.put("above2", extendTestChain(b.t, sound.Timestamp+45, testAddress("miner-ahead"), nil))
	b.put("above3", extendTestChain(b.t, sound.Timestamp+90, testAddress("miner-ahead"), nil))
	backgroundWork.Wait()
	StateMutex.Lock()
	rollbackChainToHeightLocked(b.tip.Index)
	StateMutex.Unlock()
	backgroundWork.Wait()
	if tip := GetLatestBlockInternal(); tip.Hash != b.tip.Hash {
		b.t.Fatalf("set-up: %s: the blocks were not taken off again", b.s.Name)
	}
	// A block that breaks a rule: it pays the miner far too much.
	b.side(b.tip.Index, func() {
		at := b.tip.Timestamp + 45
		b.put("big_reward", mineTestBlock(b.t, at, testAddress("greedy"), nil, cvn("1000")))
		b.put("big_reward_b", mineTestBlock(b.t, at, testAddress("greedy-b"), nil, cvn("1001")))
		// Dated far ahead of every clock there is.
		b.put("future", mineTestBlock(b.t, 4_000_000_000, testAddress("early-bird"), nil, 0))
	})
	b.rival("rival_loses", false, 0)
	b.rival("rival_wins", true, 0)
	b.rival("rival_loses_b", false, 0)
	b.rival("rival_loses_bad", false, cvn("1002"))
	b.rival("rival_wins_bad", true, cvn("1003"))
	// Another branch: from the block two below the newest, two blocks of its own.
	b.side(b.tip.Index-2, func() {
		at := b.tip.Timestamp
		first := b.put("fork_a", extendTestChain(b.t, at-60, testAddress("fork"), nil))
		_ = first
		b.put("fork_b", extendTestChain(b.t, at-15, testAddress("fork"), nil))
	})
	// A block one above the newest with the wrong parent: the second block of
	// a branch that parts from the newest block's parent.
	b.side(b.tip.Index-1, func() {
		first := extendTestChain(b.t, b.tip.Timestamp+1, testAddress("other-branch"), nil)
		_ = first
		b.put("wrong_parent", extendTestChain(b.t, b.tip.Timestamp+46, testAddress("other-branch"), nil))
	})
	// The first block, and a block at a height below it.
	genesis := GetBlockByHeightFromDB(0)
	b.put("genesis", genesis)
	negative := b.tip
	negative.Index = -5
	b.put("negative", negative)
}

func TestWriteTheArrivalAnswers(t *testing.T) {
	// What the program prints is gathered with what it logs.
	out := &arriveOutput{}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	savedStdout, savedOutput, savedFlags := os.Stdout, log.Writer(), log.Flags()
	os.Stdout = writer
	log.SetOutput(out)
	log.SetFlags(0)
	gathered := make(chan struct{})
	go func() {
		defer close(gathered)
		piece := make([]byte, 4096)
		for {
			count, err := reader.Read(piece)
			if count > 0 {
				_, _ = out.fromPipe(piece[:count])
			}
			if err != nil {
				return
			}
		}
	}()
	defer func() {
		os.Stdout = savedStdout
		log.SetOutput(savedOutput)
		log.SetFlags(savedFlags)
		_ = writer.Close()
		<-gathered
	}()

	var scripts []*arriveScript
	add := func(name, about string, randomX bool, build func(b *arriveBuild)) *arriveScript {
		s := arriveScriptOf(t, name, about, randomX, build, out)
		scripts = append(scripts, s)
		return s
	}
	const twelve = 12

	// ------------------------------------------------------------------
	// A block that stands on the newest block
	// ------------------------------------------------------------------
	add("a sound block on the newest block from a stranger is placed, the stranger has a good record, and it is passed on", "", false, func(b *arriveBuild) {
		b.start(twelve, 45)
		b.usual()
		b.step("arrive", "sound", arriveStranger)
		b.step("arrive", "sound", arriveStranger).Note = "the newest block itself, sent again"
		b.step("arrive", "sound", arriveOther).Note = "the newest block, sent by another address"
	})
	add("a sound block on the newest block from nobody is placed and passed on, and nobody has a record", "", false, func(b *arriveBuild) {
		b.start(twelve, 45)
		b.usual()
		b.step("arrive", "sound", "")
	})
	add("a sound block on the newest block, on a chain mined with RandomX", "", true, func(b *arriveBuild) {
		b.start(twelve, 45)
		b.usual()
		b.step("arrive", "sound", arriveStranger)
		b.step("arrive", "sound", arriveStranger).Note = "the newest block itself, sent again"
	})
	add("a block that breaks a rule though its work is good, from a stranger, is not placed and the stranger is refused", "", false, func(b *arriveBuild) {
		b.start(twelve, 45)
		b.usual()
		b.step("arrive", "big_reward", arriveStranger)
		b.step("arrive", "sound", arriveStranger).Note = "a sound block from the address that is refused"
	})
	add("a block that breaks a rule, from a seed, is not held against the seed and the owner is told once", "", false, func(b *arriveBuild) {
		b.start(twelve, 45)
		b.usual()
		b.s.Seeds = []string{arriveSeed}
		b.step("arrive", "big_reward", arriveSeed)
		b.step("arrive", "big_reward_b", arriveSeed).Note = "another such block: the owner is not told again so soon"
	})
	add("a block that breaks a rule, from nobody, is not placed and nothing is held against anyone", "", false, func(b *arriveBuild) {
		b.start(twelve, 45)
		b.usual()
		b.step("arrive", "big_reward", "")
	})
	add("a block dated too far ahead of the clock is not judged and nothing is held against the sender", "", false, func(b *arriveBuild) {
		b.start(twelve, 45)
		b.usual()
		b.step("arrive", "future", arriveStranger)
		b.step("arrive", "future", "")
		b.step("arrive", "sound", arriveStranger).Note = "a sound block afterwards"
	})
	add("a block dated too far ahead of the clock, from a seed", "", false, func(b *arriveBuild) {
		b.start(twelve, 45)
		b.usual()
		b.s.Seeds = []string{arriveSeed}
		b.step("arrive", "future", arriveSeed)
	})

	// ------------------------------------------------------------------
	// A rival of the newest block
	// ------------------------------------------------------------------
	add("a rival that loses is counted as a race once and the newest block stays", "", false, func(b *arriveBuild) {
		b.start(twelve, 45)
		b.usual()
		b.step("arrive", "rival_loses", arriveStranger)
		b.step("arrive", "rival_loses", arriveStranger).Note = "the same rival again"
		b.step("arrive", "rival_loses_b", arriveOther).Note = "another loser at the same height"
		b.step("arrive", "rival_loses", "").Note = "from nobody"
	})
	add("a rival that loses and breaks a rule is counted as a race and nobody is refused", "", false, func(b *arriveBuild) {
		b.start(twelve, 45)
		b.usual()
		b.step("arrive", "rival_loses_bad", arriveStranger)
	})
	add("a rival that wins takes the place of the newest block, the stranger has a good record, and it is not passed on", "", false, func(b *arriveBuild) {
		b.start(twelve, 45)
		b.usual()
		b.step("arrive", "rival_wins", arriveStranger)
		b.step("arrive", "tip", arriveOther).Note = "the block that was the newest comes back as a rival that loses"
		b.step("arrive", "rival_wins", arriveStranger).Note = "the winner again: the newest block itself"
	})
	add("a rival that wins, from nobody", "", false, func(b *arriveBuild) {
		b.start(twelve, 45)
		b.usual()
		b.step("arrive", "rival_wins", "")
	})
	add("a rival that would win but breaks a rule is not placed and its sender is refused", "", false, func(b *arriveBuild) {
		b.start(twelve, 45)
		b.usual()
		b.step("arrive", "rival_wins_bad", arriveStranger)
		b.step("arrive", "rival_wins_bad", "").Note = "from nobody"
		b.step("arrive", "rival_wins", arriveOther).Note = "a sound rival that wins, from another address"
	})
	add("a rival that would win but breaks a rule, from a seed", "", false, func(b *arriveBuild) {
		b.start(twelve, 45)
		b.usual()
		b.s.Seeds = []string{arriveSeed}
		b.step("arrive", "rival_wins_bad", arriveSeed)
	})
	add("a rival with more work wins, and one with less work loses though its identifier is lower", "", false, func(b *arriveBuild) {
		// Blocks found quickly after the launch window raise the difficulty
		// well above its least. The newest is dated late, so that it holds
		// half the work a block dated soon after its parent holds.
		b.mine(20, 45, "miner")
		b.mine(25, 2, "miner")
		b.at += 400
		extendTestChain(b.t, b.at, testAddress("late-miner"), nil)
		b.tip = GetLatestBlockInternal()
		b.put("tip", b.tip)
		var early, later, laterLowest Block
		parent := GetBlockByHeightFromDB(b.tip.Index - 1)
		b.side(b.tip.Index-1, func() {
			early = mineTestBlock(b.t, parent.Timestamp+5, testAddress("early-rival"), nil, 0)
			// More relief than the newest block has, so less work, and an
			// identifier lower than the newest block's.
			for i := 0; ; i++ {
				laterLowest = mineTestBlock(b.t, b.tip.Timestamp+400, testAddress(fmt.Sprintf("later-rival-%d", i)), nil, 0)
				if laterLowest.Hash < b.tip.Hash {
					break
				}
			}
			later = laterLowest
		})
		if BlockWork(early).Cmp(BlockWork(b.tip)) <= 0 || BlockWork(later).Cmp(BlockWork(b.tip)) >= 0 {
			b.t.Fatalf("set-up: the work of the rivals: %s, newest %s, later %s", BlockWork(early), BlockWork(b.tip), BlockWork(later))
		}
		b.put("rival_less_work", later)
		b.put("rival_more_work", early)
		b.step("arrive", "rival_less_work", arriveStranger)
		b.step("arrive", "rival_more_work", arriveStranger)
	})

	// ------------------------------------------------------------------
	// A block that does not stand on the newest block
	// ------------------------------------------------------------------
	add("a block at the newest height on another parent asks for a pass, once in thirty seconds", "", false, func(b *arriveBuild) {
		b.start(twelve, 45)
		b.usual()
		b.step("arrive", "fork_b", arriveStranger)
		b.step("arrive", "fork_b", arriveOther).Note = "again, a moment later: no second request"
	})
	add("a block below the newest height is left alone", "", false, func(b *arriveBuild) {
		b.start(twelve, 45)
		b.usual()
		b.step("arrive", "fork_a", arriveStranger)
		b.step("arrive", "fork_a", "")
	})
	add("a block two or more above the newest asks for a pass, and a second within thirty seconds does not", "", false, func(b *arriveBuild) {
		b.start(twelve, 45)
		b.usual()
		b.step("arrive", "above2", arriveStranger)
		b.step("arrive", "above3", arriveStranger)
	})
	add("a block one above the newest with the wrong parent asks for a pass", "", false, func(b *arriveBuild) {
		b.start(twelve, 45)
		b.usual()
		b.step("arrive", "wrong_parent", arriveStranger)
	})
	add("blocks that do not stand on the newest block ask for a pass, from nobody as from anyone", "", false, func(b *arriveBuild) {
		b.start(twelve, 45)
		b.usual()
		b.step("arrive", "above2", "")
	})
	add("the first block and a block of negative height are left alone", "", false, func(b *arriveBuild) {
		b.start(twelve, 45)
		b.usual()
		b.step("arrive", "genesis", arriveStranger)
		b.step("arrive", "negative", arriveStranger)
		b.step("arrive", "genesis", "")
	})
	add("the newest block sent again is left alone", "", false, func(b *arriveBuild) {
		b.start(twelve, 45)
		b.usual()
		b.step("arrive", "tip", arriveStranger)
		b.step("arrive", "tip", "")
	})

	// ------------------------------------------------------------------
	// A block kept for its parent
	// ------------------------------------------------------------------
	add("a block that comes before its parent is kept, and both are placed when the parent comes", "", false, func(b *arriveBuild) {
		b.start(twelve, 45)
		b.usual()
		b.s.Asked = []arriveAsked{{Block: "sound", AgoMs: 0}}
		b.step("arrive", "above2", arriveStranger).NoWait = true
		b.step("arrive", "sound", arriveStranger)
	})
	add("two blocks are kept for one parent and a third is not", "", false, func(b *arriveBuild) {
		b.start(twelve, 45)
		b.usual()
		// The wait for the parent runs out a moment after the steps.
		b.s.Asked = []arriveAsked{{Block: "sound", AgoMs: 6000}}
		b.step("arrive", "above2", arriveStranger).NoWait = true
		b.step("arrive", "above2_b", arriveStranger).NoWait = true
		b.step("arrive", "above2_c", arriveStranger).NoWait = true
		b.step("settle", "", "").Note = "the parent never comes: the two that were kept are dealt with when the wait runs out"
	})
	add("a block whose parent is held is not kept, though the parent was asked for", "", false, func(b *arriveBuild) {
		b.start(twelve, 45)
		b.usual()
		b.s.Asked = []arriveAsked{{Block: "tip", AgoMs: 0}}
		b.step("arrive", "sound", arriveStranger)
	})
	add("a rival whose parent is held is not kept, though the parent was asked for", "", false, func(b *arriveBuild) {
		b.start(twelve, 45)
		b.usual()
		parent := GetBlockByHeightFromDB(b.tip.Index - 1)
		b.put("parent_of_tip", parent)
		b.s.Asked = []arriveAsked{{Block: "parent_of_tip", AgoMs: 0}}
		b.step("arrive", "rival_loses", arriveStranger)
		b.step("arrive", "rival_wins", arriveStranger)
	})

	// ------------------------------------------------------------------
	// A block that was asked for after an announcement
	// ------------------------------------------------------------------
	add("a block that was asked for says how long it took, and whether it was placed", "", false, func(b *arriveBuild) {
		b.start(twelve, 45)
		b.usual()
		b.s.Asked = []arriveAsked{{Block: "rival_loses", AgoMs: 0}, {Block: "sound", AgoMs: 0}, {Block: "fork_b", AgoMs: 0}, {Block: "big_reward", AgoMs: 0}}
		b.step("arrive", "rival_loses", arriveStranger)
		b.step("arrive", "fork_b", arriveStranger)
		b.step("arrive", "big_reward", arriveStranger)
		b.step("arrive", "sound", arriveStranger)
		b.step("arrive", "sound", arriveStranger).Note = "the same block again: it is no longer followed"
	})
	add("a block that was asked for and kept for its parent says so", "", false, func(b *arriveBuild) {
		b.start(twelve, 45)
		b.usual()
		b.s.Asked = []arriveAsked{{Block: "sound", AgoMs: 0}, {Block: "above2", AgoMs: 0}}
		b.step("arrive", "above2", arriveStranger).NoWait = true
		b.step("arrive", "sound", arriveStranger)
	})
	add("a block that was asked for and a rival that wins say what they are", "", false, func(b *arriveBuild) {
		b.start(twelve, 45)
		b.usual()
		b.s.Asked = []arriveAsked{{Block: "rival_wins", AgoMs: 0}}
		b.step("arrive", "rival_wins", arriveStranger)
	})

	// ------------------------------------------------------------------
	// Is the proof of a block bad
	// ------------------------------------------------------------------
	badWorkNames := func(b *arriveBuild) []string {
		good := b.s.Named["sound"]
		var base Block
		if err := json.Unmarshal([]byte(good), &base); err != nil {
			b.t.Fatal(err)
		}
		var rivalBase Block
		if err := json.Unmarshal([]byte(b.s.Named["rival_loses"]), &rivalBase); err != nil {
			b.t.Fatal(err)
		}
		names := []string{"sound", "tip"}
		spoil := func(label string, base Block) []string {
			made := []string{}
			put := func(kind string, spoilt Block) {
				name := label + ": " + kind
				b.put(name, spoilt)
				made = append(made, name)
			}
			// The wrong difficulty, with an identifier that is its own.
			wrong := base
			wrong.Difficulty = base.Difficulty + 1
			wrong.Hash = CalculateHash(wrong)
			put("wrong difficulty", wrong)
			// An identifier that is not its own.
			stolen := base
			stolen.Hash = base.Hash[:63] + answerOtherDigit(base.Hash[63])
			put("identifier not its own", stolen)
			// Work that does not meet the difficulty, with an identifier that is its own.
			short := base
			for nonce := int64(0); ; nonce++ {
				short.Nonce = nonce
				short.Hash = CalculateHash(short)
				if !BlockProofValid(short, short.Difficulty) {
					break
				}
			}
			put("work that does not meet the difficulty", short)
			if b.s.RandomX {
				below := base
				below.Difficulty = 31
				below.Hash = CalculateHash(below)
				put("difficulty below the least allowed", below)
				negative := base
				negative.Nonce = -1
				negative.Hash = CalculateHash(negative)
				put("nonce below nought", negative)
				large := base
				large.Nonce = 1 << 40
				large.Hash = CalculateHash(large)
				put("nonce out of range", large)
			}
			return made
		}
		names = append(names, spoil("on the newest block", base)...)
		names = append(names, "rival_loses", "rival_wins")
		names = append(names, spoil("as a rival", rivalBase)...)
		// A block that attaches nowhere, and the first block.
		nowhere := base
		nowhere.PrevHash = strings.Repeat("ab", 32)
		nowhere.Hash = CalculateHash(nowhere)
		b.put("attaches nowhere", nowhere)
		high := base
		high.Index = base.Index + 5
		high.Hash = CalculateHash(high)
		b.put("height far above", high)
		names = append(names, "attaches nowhere", "height far above", "genesis", "negative", "fork_b", "above2", "wrong_parent")
		return names
	}
	badWork := func(b *arriveBuild) {
		b.start(twelve, 45)
		b.usual()
		b.step("bad_work", "", "").Blocks = badWorkNames(b)
	}
	add("whether a block carries bad work is told from the block and its parent alone", "", false, badWork)
	add("whether a block carries bad work, on a chain mined with RandomX", "", true, badWork)

	// ------------------------------------------------------------------
	// While the chain is being changed
	// ------------------------------------------------------------------
	add("while a pass is changing the chain a block is noted as missed and nothing else is done", "", false, func(b *arriveBuild) {
		b.start(twelve, 45)
		b.usual()
		names := badWorkNames(b)
		b.s.Changing = true
		b.s.GateBlock = b.s.Named["sound"]
		b.s.Asked = []arriveAsked{{Block: "sound", AgoMs: 0}}
		b.step("arrive", "sound", arriveStranger)
		b.step("arrive", "rival_loses", arriveStranger)
		b.step("arrive", "rival_wins", arriveStranger)
		b.step("arrive", "rival_wins_bad", arriveStranger)
		b.step("arrive", "big_reward", arriveStranger)
		b.step("arrive", "fork_b", arriveStranger)
		b.step("arrive", "above2", arriveStranger)
		b.step("arrive", "wrong_parent", arriveStranger)
		b.step("arrive", "future", "")
		b.step("bad_work", "", "").Blocks = names
	})

	// ------------------------------------------------------------------
	// Transfers from another node
	// ------------------------------------------------------------------
	transfers := func(seeds []string, play func(b *arriveBuild, make func(name string, spoil string) Transaction)) func(b *arriveBuild) {
		return func(b *arriveBuild) {
			b.s.Seeds = append([]string{}, seeds...)
			key := answerKeyFor("arrival answers: payer")
			// Three blocks that pay the key.
			paid := []string{}
			for i := 0; i < 4; i++ {
				b.at += 45
				block := extendTestChain(b.t, b.at, key.Address, nil)
				paid = append(paid, block.Transactions[0].ID)
			}
			b.tip = GetLatestBlockInternal()
			spend := func(coin int, fee int64, to string) Transaction {
				input := answerCoinInput(paid[coin], 0)
				if input.AmountUnits == 0 {
					b.t.Fatalf("set-up: no coin %d", coin)
				}
				return answerTransfer(key, b.at, []UTXOInput{input}, []UTXOOutput{answerPays(testAddress(to), input.AmountUnits-fee)}, fee)
			}
			made := func(name, spoil string) Transaction {
				var tx Transaction
				switch spoil {
				case "":
					tx = spend(0, cvn("1"), "dest")
				case "other coin":
					tx = spend(1, cvn("1"), "dest")
				case "no such coin":
					input := UTXOInput{SourceTxID: strings.Repeat("cd", 32), Index: 0, AmountUnits: cvn("50")}
					tx = answerTransfer(key, b.at, []UTXOInput{input}, []UTXOOutput{answerPays(testAddress("dest"), cvn("49"))}, cvn("1"))
				case "signature":
					tx = spend(2, cvn("1"), "dest")
					last := len(tx.Signature) - 1
					tx.Signature = tx.Signature[:last] + answerOtherDigit(tx.Signature[last])
				default:
					b.t.Fatalf("set-up: no kind of transfer called %s", spoil)
				}
				raw, err := json.Marshal(tx)
				if err != nil {
					b.t.Fatal(err)
				}
				b.s.Transfers[name] = string(raw)
				return tx
			}
			play(b, made)
		}
	}
	send := func(b *arriveBuild, name, from, note string) {
		step := &arriveStep{Do: "transfer", Transfer: name, From: from, Note: note}
		b.s.Steps = append(b.s.Steps, step)
	}
	add("a sound transfer from a stranger is kept, the same again is already known, and nothing is held against the stranger", "", false,
		transfers(nil, func(b *arriveBuild, make func(string, string) Transaction) {
			make("sound", "")
			make("no such coin", "no such coin")
			send(b, "sound", arriveStranger, "")
			send(b, "sound", arriveStranger, "the same again")
			send(b, "no such coin", arriveStranger, "a coin this node does not have, but sound in itself")
		}))
	add("a transfer that is not sound in itself costs its sender two points, and ten points shut the sender out", "", false,
		transfers(nil, func(b *arriveBuild, make func(string, string) Transaction) {
			make("spoilt", "signature")
			for i := 1; i <= 6; i++ {
				send(b, "spoilt", arriveStranger, fmt.Sprintf("the %d. time", i))
			}
		}))
	add("transfers from nobody are never held against anyone", "", false,
		transfers(nil, func(b *arriveBuild, make func(string, string) Transaction) {
			make("sound", "")
			make("no such coin", "no such coin")
			make("spoilt", "signature")
			send(b, "spoilt", "", "")
			send(b, "no such coin", "", "")
			send(b, "sound", "", "")
			send(b, "sound", "", "the same again")
		}))
	add("a seed that sends transfers that are not sound is not shut out", "", false,
		transfers([]string{arriveSeed}, func(b *arriveBuild, make func(string, string) Transaction) {
			make("spoilt", "signature")
			for i := 1; i <= 6; i++ {
				send(b, "spoilt", arriveSeed, fmt.Sprintf("the %d. time", i))
			}
		}))

	if len(scripts) == 0 {
		t.Fatal("the tool made no answers")
	}
	steps, carries := 0, 0
	for _, s := range scripts {
		steps += len(s.Steps)
		for _, step := range s.Steps {
			carries += len(step.Carries)
		}
	}
	t.Logf("%d scripts, %d steps, %d answers of blockCarriesBadWork", len(scripts), steps, carries)
	t.Run("the file", func(t *testing.T) {
		startTestChain(t, "devnet")
		writeAnswerFile(t, "arrivals.json",
			"What a node does with a block or a transfer that came from another node: where the block is put, whom it is held against, what is passed on, what is asked for, and what the node tells its owner; the check a transfer goes through; and blockCarriesBadWork. Each script holds the chain, the blocks and transfers, and the answers after every step.",
			map[string]any{"scripts": scripts})
	})
}
