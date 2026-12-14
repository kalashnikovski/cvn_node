//go:build answerkey

package node

// THE ANSWER KEY: A PASS THAT CHANGES THE CHAIN
//
// Like answer_key_test.go, this file is not part of the program and is built
// only when asked for by name. It writes down what this program does in a
// pass that compares its chain with another node's: whether it follows the
// other chain, what it tells its owner, what becomes of the node it asked,
// and how it leaves its own bookkeeping.
//
// The other nodes are the tool: small web servers on this machine that hold
// the chains the tool built and answer as each case tells them. Everything a
// case needs to be played again is written down with it: the blocks this
// node holds at the start, each other node's blocks and how it answers, the
// blocks that reach this node from a neighbour while the pass runs, and what
// is spoilt in this node's own file.
//
// Wherever the address of one of the tool's servers would be written in an
// answer, the server's name stands for it between < and >.
//
// To write the file:
//
//	CVN_ANSWER_KEY_DIR=FOLDER go test -tags answerkey -run 'TestWriteThePassAnswers$' -count=1 ./node/

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.etcd.io/bbolt"
)

// passClaim is what a node says of its own chain when asked.
type passClaim struct {
	Height int64 `json:"height"`
	// Empty: it does not say how much work its chain holds.
	Work string `json:"work"`
}

// passPeer is another node, played by a web server of the tool.
type passPeer struct {
	Name string `json:"name"`
	// Its chain from the first block on, each block as it is sent.
	Blocks []string `json:"blocks"`
	// An older node: the small request for one identifier is not found.
	NoBlockHash bool `json:"no_block_hash,omitempty"`
	// An older node: /tip is not found, and /block answers.
	NoTip bool `json:"no_tip,omitempty"`
	// Every request about its blocks fails.
	Silent bool `json:"silent,omitempty"`
	// What it claims each time it is asked how high its chain is. After the
	// last it goes on claiming the last, or starts again from the first.
	Claims        []passClaim `json:"claims"`
	ClaimsGoRound bool        `json:"claims_go_round,omitempty"`
	// What it does each time it is asked for blocks: "blocks", "none" or
	// "refuse". After the last it goes on doing the last. Empty: "blocks".
	Batches []string `json:"batches,omitempty"`
	// How many blocks it sends in one answer. Nought: 512.
	BatchSize int `json:"batch_size,omitempty"`
	// Written at "localhost" where the others are written at 127.0.0.1.
	AtLocalhost bool `json:"at_localhost,omitempty"`

	chain  []Block
	server *httptest.Server
	url    string
	mu     sync.Mutex
	asked  map[string]int
	claims int
}

// passArrival is a block a neighbour hands this node while a pass runs: at
// the moment the named node gets its nth request on a path.
type passArrival struct {
	Peer  string `json:"peer"`
	Path  string `json:"path"`
	Nth   int    `json:"nth"`
	Block string `json:"block"`
	// Whether this node placed it.
	Placed bool `json:"placed"`

	block Block
	came  bool
}

// passDamage is something spoilt in this node's own file before the pass.
type passDamage struct {
	Table string `json:"table"`
	Key   string `json:"key"`
	// As hex. Nothing: the record is removed.
	Value *string `json:"value"`
}

type passDownload struct {
	From     int64 `json:"from"`
	To       int64 `json:"to"`
	Open     bool  `json:"open"`
	Replaced bool  `json:"replaced"`
}

// passAfter is how the node stands after one step of a case.
type passAfter struct {
	Step      string   `json:"step"`
	TipHeight int64    `json:"tip_height"`
	TipHash   string   `json:"tip_hash"`
	TotalWork string   `json:"total_work"`
	Lines     []string `json:"lines"`
	SetAside  []string `json:"set_aside"`
	Excused   []string `json:"excused"`
	Delivered []string `json:"delivered"`
	Changing  bool     `json:"changing"`
	Pauses    int64    `json:"pauses"`
	Missed    bool     `json:"missed"`
	// Whether this node holds off checking blocks on its newest block.
	BlockHeldOff bool `json:"block_held_off"`
	// The highest block this node holds off going back to, or -1.
	RollbackHeldOffTo int64        `json:"rollback_held_off_to"`
	Download          passDownload `json:"download"`
	// The height a download began from, as the file keeps it. Empty: none.
	KeptDownloadFrom string `json:"kept_download_from"`
	HeightHeard      int64  `json:"height_heard"`
	// How often each node was asked, by path.
	Asked map[string]map[string]int `json:"asked"`
}

type passCase struct {
	Name string `json:"name"`
	// The name of this node's chain file, which some sentences give.
	DatabaseFile string      `json:"database_file"`
	ReorgLimit   int64       `json:"reorg_limit"`
	Ours         []string    `json:"ours"`
	Peers        []*passPeer `json:"peers"`
	// The seeds, by name: asked first.
	Trusted []string `json:"trusted"`
	// The nodes the owner named.
	Operator []string `json:"operator"`
	// The nodes remembered for having delivered before.
	Remembered []string       `json:"remembered"`
	Private    bool           `json:"private"`
	Download   passDownload   `json:"download"`
	Damage     []passDamage   `json:"damage"`
	Arrivals   []*passArrival `json:"arrivals"`
	// "pass", "download" or "settle", one after another.
	Run   []string    `json:"run"`
	After []passAfter `json:"after"`
}

// passBuild is what one case is put together with.
type passBuild struct {
	t *testing.T
	c *passCase
	// The date of the newest block mined.
	at int64
}

func passBlockText(t *testing.T, block Block) string {
	t.Helper()
	raw, err := json.Marshal(block)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// mine adds blocks to this node's chain, so many seconds apart.
func (b *passBuild) mine(count int, gap int64, miner string) {
	b.t.Helper()
	for i := 0; i < count; i++ {
		b.at += gap
		extendTestChain(b.t, b.at, testAddress(miner), nil)
	}
}

// backTo takes this node's blocks above a height off.
func (b *passBuild) backTo(height int64) {
	b.t.Helper()
	rollBackTo(b.t, height)
	b.at = GetLatestBlockInternal().Timestamp
}

// otherBranch builds another chain that parts from this node's after the
// block at `height`, and leaves this node's chain as it was.
func (b *passBuild) otherBranch(height int64, count int, gap int64, miner string) []Block {
	b.t.Helper()
	backgroundWork.Wait()
	ours := localChain()
	StateMutex.Lock()
	removed := rollbackChainToHeightLocked(height)
	StateMutex.Unlock()
	at := GetLatestBlockInternal().Timestamp
	for i := 0; i < count; i++ {
		at += gap
		extendTestChain(b.t, at, testAddress(miner), nil)
	}
	theirs := localChain()
	backgroundWork.Wait()
	StateMutex.Lock()
	restoreChainLocked(height, removed)
	StateMutex.Unlock()
	if tip := GetLatestBlockInternal(); tip.Hash != ours[len(ours)-1].Hash {
		b.t.Fatalf("%s: this node's chain was not put back", b.c.Name)
	}
	return theirs
}

// holdOurs writes down the blocks this node holds, once.
func (b *passBuild) holdOurs() {
	b.t.Helper()
	if b.c.Ours != nil {
		return
	}
	backgroundWork.Wait()
	b.c.Ours = []string{}
	for _, block := range localChain()[1:] {
		b.c.Ours = append(b.c.Ours, passBlockText(b.t, block))
	}
}

// peer adds a node that holds a chain and says so truthfully.
func (b *passBuild) peer(name string, chain []Block) *passPeer {
	b.t.Helper()
	peer := &passPeer{Name: name, chain: chain, asked: make(map[string]int)}
	for _, block := range chain {
		peer.Blocks = append(peer.Blocks, passBlockText(b.t, block))
	}
	peer.Claims = []passClaim{{Height: int64(len(chain) - 1), Work: sumBlockWork(chain).String()}}
	b.c.Peers = append(b.c.Peers, peer)
	return peer
}

func (b *passBuild) damage(bucket []byte, key string, value []byte) {
	b.t.Helper()
	// The blocks this node holds are written down as they were before
	// anything was spoilt: afterwards some may not be readable.
	b.holdOurs()
	damage := passDamage{Table: string(bucket), Key: key}
	if value != nil {
		text := hex.EncodeToString(value)
		damage.Value = &text
	}
	updateDB(b.t, func(dbTx *bbolt.Tx) error {
		if value == nil {
			return dbTx.Bucket(bucket).Delete([]byte(key))
		}
		return dbTx.Bucket(bucket).Put([]byte(key), value)
	})
	b.c.Damage = append(b.c.Damage, damage)
}

func (b *passBuild) arrival(peer, path string, nth int, block Block) {
	b.t.Helper()
	b.c.Arrivals = append(b.c.Arrivals, &passArrival{Peer: peer, Path: path, Nth: nth, Block: passBlockText(b.t, block), block: block})
}

// serve starts the web server that plays a node.
func (peer *passPeer) serve(t *testing.T, c *passCase) {
	t.Helper()
	peer.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		peer.mu.Lock()
		peer.asked[path]++
		nth := peer.asked[path]
		peer.mu.Unlock()
		for _, arrival := range c.Arrivals {
			if arrival.Peer == peer.Name && arrival.Path == path && arrival.Nth == nth {
				arrival.Placed = placeOnTip(arrival.block)
				arrival.came = true
			}
		}
		if peer.Silent && path != "/tip" && path != "/block" {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		switch path {
		case "/tip", "/block":
			if path == "/tip" && peer.NoTip {
				http.NotFound(w, r)
				return
			}
			peer.mu.Lock()
			at := peer.claims
			peer.claims++
			peer.mu.Unlock()
			if at >= len(peer.Claims) {
				if peer.ClaimsGoRound {
					at %= len(peer.Claims)
				} else {
					at = len(peer.Claims) - 1
				}
			}
			claim := peer.Claims[at]
			if claim.Work == "" {
				fmt.Fprintf(w, `{"current_height":%d}`, claim.Height)
			} else {
				fmt.Fprintf(w, `{"current_height":%d,"total_work":"%s"}`, claim.Height, claim.Work)
			}
		case "/blockhash":
			height, err := strconv.ParseInt(r.URL.Query().Get("height"), 10, 64)
			if peer.NoBlockHash || err != nil || height < 0 || height >= int64(len(peer.chain)) {
				http.NotFound(w, r)
				return
			}
			fmt.Fprintf(w, `{"height":%d,"hash":"%s"}`, height, peer.chain[height].Hash)
		case "/blocks/batch":
			does := "blocks"
			if len(peer.Batches) > 0 {
				at := nth - 1
				if at >= len(peer.Batches) {
					at = len(peer.Batches) - 1
				}
				does = peer.Batches[at]
			}
			if does == "refuse" {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			most := peer.BatchSize
			if most <= 0 {
				most = 512
			}
			var batch []string
			start, err := strconv.ParseInt(r.URL.Query().Get("start"), 10, 64)
			if does == "blocks" && err == nil {
				for h := start; h >= 0 && h < int64(len(peer.Blocks)) && len(batch) < most; h++ {
					batch = append(batch, peer.Blocks[h])
				}
			}
			fmt.Fprint(w, "["+strings.Join(batch, ",")+"]")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(peer.server.Close)
	peer.url = peer.server.URL
	if peer.AtLocalhost {
		_, port, _ := net.SplitHostPort(peer.server.Listener.Addr().String())
		peer.url = "http://localhost:" + port
	}
}

// passLines keeps what the program logs, line by line.
type passLines struct {
	mu   sync.Mutex
	held bytes.Buffer
}

func (l *passLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.held.Write(p)
}

func (l *passLines) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	lines := []string{}
	for _, line := range strings.Split(l.held.String(), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	l.held.Reset()
	return lines
}

func passForgetSources() {
	syncSetAside.Lock()
	syncSetAside.until = make(map[string]time.Time)
	syncSetAside.Unlock()
	syncExcused.Lock()
	syncExcused.at = make(map[string]time.Time)
	syncExcused.Unlock()
	syncDelivered.Lock()
	syncDelivered.at = make(map[string]time.Time)
	syncDelivered.Unlock()
}

// passRun plays one case and writes down how it went.
func passRun(t *testing.T, name string, reorgLimit int64, build func(b *passBuild)) passCase {
	t.Helper()
	c := passCase{
		Name: name, Run: []string{"pass"}, Damage: []passDamage{}, Arrivals: []*passArrival{},
		Trusted: []string{}, Operator: []string{}, Remembered: []string{},
	}
	t.Run(name, func(t *testing.T) {
		t.Chdir(t.TempDir())
		startTestChain(t, "devnet", func() {
			if reorgLimit != 0 {
				economics := *Params.Economics
				economics.ReorgLimitBlocks = reorgLimit
				Params.Economics = &economics
			}
		})
		c.ReorgLimit = Params.Economics.ReorgLimitBlocks
		c.DatabaseFile = Params.DatabaseFile
		Params.SeedHosts, Params.ExtraSyncURLs = nil, nil
		savedSources := operatorSyncSources
		operatorSyncSources = nil
		t.Cleanup(func() { operatorSyncSources = savedSources })
		freshBlockRelay(t)
		asAPrivateNode(t, false)
		forgetWhoMayBeAsked(t)
		standingReset()
		t.Cleanup(standingReset)
		passForgetSources()
		t.Cleanup(passForgetSources)
		atomic.StoreInt64(&networkHeightHeard, 0)
		atomic.StoreInt32(&blockMissedDuringPass, 0)

		b := &passBuild{t: t, c: &c, at: Params.GenesisTimestamp + 100}
		build(b)
		backgroundWork.Wait()

		// The node as it stands at the start.
		b.holdOurs()
		byName := make(map[string]*passPeer)
		for _, peer := range c.Peers {
			peer.serve(t, &c)
			byName[peer.Name] = peer
		}
		urlsOf := func(names []string) []string {
			urls := []string{}
			for _, name := range names {
				peer, known := byName[name]
				if !known {
					t.Fatalf("set-up: no node called %s", name)
				}
				urls = append(urls, peer.url)
			}
			return urls
		}
		named := func(line string) string {
			for _, peer := range c.Peers {
				line = strings.ReplaceAll(line, peer.url, "<"+peer.Name+">")
			}
			return line
		}
		namesOf := func(held func(url string) bool) []string {
			names := []string{}
			for _, peer := range c.Peers {
				if held(peer.url) {
					names = append(names, peer.Name)
				}
			}
			sort.Strings(names)
			return names
		}
		Params.ExtraSyncURLs = urlsOf(c.Trusted)
		operatorSyncSources = urlsOf(c.Operator)
		for _, url := range urlsOf(c.Remembered) {
			syncDelivered.Lock()
			syncDelivered.at[url] = time.Now()
			syncDelivered.Unlock()
		}
		asAPrivateNode(t, c.Private)
		setInitialDownload(c.Download.From, c.Download.To, c.Download.Open)

		// The nodes a pass may ask must be the ones the case names, and no
		// others this machine happens to know of.
		wantTiers := [][]string{append(urlsOf(c.Operator), urlsOf(c.Trusted)...), urlsOf(c.Remembered), {}}
		if c.Private {
			wantTiers[1] = []string{}
		}
		gotTiers := syncSourceTiers()
		if len(gotTiers) != 3 {
			t.Fatalf("set-up: %d kinds of node to ask, want 3: %v", len(gotTiers), gotTiers)
		}
		for i := range wantTiers {
			if strings.Join(gotTiers[i], ",") != strings.Join(wantTiers[i], ",") {
				t.Fatalf("set-up: the nodes of kind %d to ask are %v, want %v", i+1, gotTiers[i], wantTiers[i])
			}
		}
		// Asking for the list drops the seeds from those remembered; the
		// case's own are put back as they were.
		for _, url := range urlsOf(c.Remembered) {
			syncDelivered.Lock()
			syncDelivered.at[url] = time.Now()
			syncDelivered.Unlock()
		}

		lines := &passLines{}
		savedOutput, savedFlags := log.Writer(), log.Flags()
		log.SetOutput(lines)
		log.SetFlags(0)
		t.Cleanup(func() {
			log.SetOutput(savedOutput)
			log.SetFlags(savedFlags)
		})
		pausesAtStart := atomic.LoadInt64(&chainChangePauses)

		for _, step := range c.Run {
			// No pass follows this one by itself: the tool starts each.
			atomic.StoreInt64(&lastPassAfterMiss, time.Now().Add(time.Hour).UnixNano())
			atomic.StoreInt32(&missedBlockPassWaiting, 1)
			atomic.StoreInt32(&blockMissedDuringPass, 0)
			switch step {
			case "pass":
				TriggerActiveReSyncPass()
			case "download":
				connect := []string{}
				for _, url := range urlsOf(c.Operator) {
					connect = append(connect, strings.TrimPrefix(url, "http://"))
				}
				runInitialDownload([]string{"--connect", strings.Join(connect, ",")})
			case "settle":
				trySettleInitialDownload()
			default:
				t.Fatalf("set-up: no step called %s", step)
			}
			backgroundWork.Wait()
			tip := GetLatestBlockInternal()
			after := passAfter{
				Step: step, TipHeight: tip.Index, TipHash: tip.Hash, TotalWork: TotalChainWork().String(),
				Lines:             []string{},
				SetAside:          namesOf(syncSourceIsSetAside),
				Changing:          atomic.LoadInt32(&IsSyncingActive) == 1,
				Pauses:            atomic.LoadInt64(&chainChangePauses) - pausesAtStart,
				Missed:            atomic.LoadInt32(&blockMissedDuringPass) == 1,
				BlockHeldOff:      blockCheckHeldOff(tip.Hash),
				RollbackHeldOffTo: -1,
				HeightHeard:       atomic.LoadInt64(&networkHeightHeard),
				Asked:             make(map[string]map[string]int),
			}
			for _, line := range lines.take() {
				after.Lines = append(after.Lines, named(line))
			}
			after.Excused = namesOf(func(url string) bool {
				syncExcused.Lock()
				defer syncExcused.Unlock()
				_, held := syncExcused.at[url]
				return held
			})
			after.Delivered = namesOf(func(url string) bool {
				syncDelivered.Lock()
				defer syncDelivered.Unlock()
				_, held := syncDelivered.at[url]
				return held
			})
			for height := tip.Index; height >= 0; height-- {
				if rollbackHeldOff(height) {
					after.RollbackHeldOffTo = height
					break
				}
			}
			initialDownload.Lock()
			after.Download = passDownload{From: initialDownload.from, To: initialDownload.to, Open: initialDownload.open, Replaced: initialDownload.replaced}
			initialDownload.Unlock()
			_ = GlobalBoltEngine.View(func(dbTx *bbolt.Tx) error {
				after.KeptDownloadFrom = string(dbTx.Bucket(metaBucket).Get(unsettledDownloadKey))
				return nil
			})
			for _, peer := range c.Peers {
				peer.mu.Lock()
				asked := make(map[string]int)
				for path, count := range peer.asked {
					asked[path] = count
				}
				peer.mu.Unlock()
				after.Asked[peer.Name] = asked
			}
			c.After = append(c.After, after)
		}
		atomic.StoreInt32(&missedBlockPassWaiting, 0)
		atomic.StoreInt32(&blockMissedDuringPass, 0)
		atomic.StoreInt64(&lastPassAfterMiss, 0)
		for _, arrival := range c.Arrivals {
			if !arrival.came {
				t.Fatalf("set-up: the block that was to arrive on request %d of %s at %s never did", arrival.Nth, arrival.Path, arrival.Peer)
			}
		}
	})
	if len(c.After) != len(c.Run) {
		t.Fatalf("%s: the case did not run to its end", name)
	}
	return c
}

// passMoreWork stops the tool if a set-up did not come out as its case
// needs: the first chain must hold more work than the second.
func passMoreWork(t *testing.T, what string, more, less []Block) {
	t.Helper()
	if sumBlockWork(more).Cmp(sumBlockWork(less)) <= 0 {
		t.Fatalf("set-up: %s: %s is not more work than %s", what, sumBlockWork(more), sumBlockWork(less))
	}
}

func TestWriteThePassAnswers(t *testing.T) {
	const hugeWork = "99999999999999999999999999999999"
	var cases []passCase
	add := func(name string, reorgLimit int64, build func(b *passBuild)) {
		cases = append(cases, passRun(t, name, reorgLimit, build))
	}

	add("an honest source that is ahead is followed", 0, func(b *passBuild) {
		b.mine(12, 45, "miner")
		full := localChain()
		b.backTo(5)
		b.peer("A", full)
		b.c.Trusted = []string{"A"}
	})

	add("a source that claims what it does not hold is set aside, and is not asked again", 0, func(b *passBuild) {
		b.mine(6, 45, "miner")
		liar := b.peer("A", localChain())
		liar.Claims = []passClaim{{Height: 500000, Work: hugeWork}}
		b.c.Trusted = []string{"A"}
		b.c.Run = []string{"pass", "pass"}
	})

	add("a source that is no better is asked nothing more", 0, func(b *passBuild) {
		b.mine(6, 45, "miner")
		b.peer("A", localChain())
		b.c.Trusted = []string{"A"}
	})

	add("a branch with more work is followed", 0, func(b *passBuild) {
		b.mine(12, 45, "early")
		b.mine(9, 45, "minerB")
		ours := localChain()
		theirs := b.otherBranch(12, 14, 1, "minerA")
		passMoreWork(b.t, "the other branch", theirs, ours)
		b.peer("A", theirs)
		b.c.Trusted = []string{"A"}
	})

	add("a branch that claims more work than it proves is not followed", 0, func(b *passBuild) {
		b.mine(12, 45, "early")
		b.mine(14, 1, "minerA")
		ours := localChain()
		theirs := b.otherBranch(12, 9, 45, "minerB")
		passMoreWork(b.t, "this node's branch", ours, theirs)
		boaster := b.peer("A", theirs)
		boaster.Claims = []passClaim{{Height: int64(len(theirs) - 1), Work: hugeWork}}
		b.c.Trusted = []string{"A"}
	})

	add("a branch that proves more work and then breaks a rule is undone", 0, func(b *passBuild) {
		b.mine(12, 45, "early")
		b.mine(2, 45, "minerB")
		ours := localChain()
		rollBackTo(b.t, 12)
		at := GetLatestBlockInternal().Timestamp + 1
		extendTestChain(b.t, at, testAddress("minerA"), nil)
		theirs := localChain()
		// The second block of the other branch claims a reward no block may.
		bad := mineTestBlock(b.t, at+1, testAddress("minerA"), nil, cvn("5000"))
		theirs = append(theirs, bad)
		// What follows it was never checked by anyone: blocks that carry
		// their own identifier and the work they claim, and nothing else.
		previous := bad
		for sumBlockWork(theirs[13:]).Cmp(sumBlockWork(ours[13:])) <= 0 {
			next := answerMined(Block{
				Version: 1, Index: previous.Index + 1, Timestamp: previous.Timestamp + 1, PrevHash: previous.Hash,
				Difficulty: previous.Difficulty, UncleHash: emptyUncleHash, UncleMiner: emptyUncleMiner,
			})
			theirs = append(theirs, next)
			previous = next
		}
		backgroundWork.Wait()
		StateMutex.Lock()
		restoreChainLocked(12, ours[13:])
		StateMutex.Unlock()
		if GetLatestBlockInternal().Hash != ours[len(ours)-1].Hash {
			b.t.Fatal("set-up: this node's chain was not put back")
		}
		if sumBlockWork(theirs[13:14]).Cmp(sumBlockWork(ours[13:])) >= 0 {
			b.t.Fatal("set-up: the one sound block of the other branch must hold less work than this node's two")
		}
		b.peer("A", theirs)
		b.c.Trusted = []string{"A"}
	})

	add("a source that stops answering while chains are compared is not blamed", 0, func(b *passBuild) {
		b.mine(12, 45, "miner")
		full := localChain()
		b.backTo(5)
		silent := b.peer("A", full)
		silent.Silent = true
		b.c.Trusted = []string{"A"}
	})

	add("a source that shares no block with this node is on another chain", 0, func(b *passBuild) {
		b.mine(6, 45, "miner")
		other := append([]Block{}, localChain()...)
		for h := range other {
			other[h].Hash = fmt.Sprintf("%064x", 1000+h)
		}
		stranger := b.peer("A", other)
		stranger.Claims = []passClaim{{Height: 9, Work: hugeWork}}
		b.c.Trusted = []string{"A"}
	})

	farBack := func(forkAt int64, download passDownload) func(b *passBuild) {
		return func(b *passBuild) {
			b.mine(10, 45, "miner")
			ours := localChain()
			theirs := b.otherBranch(forkAt, 24, 1, "other")
			passMoreWork(b.t, "the other branch", theirs, ours)
			b.peer("A", theirs)
			b.c.Trusted = []string{"A"}
			b.c.Download = download
		}
	}
	add("a branch that parts further back than a node replaces is refused", 3, farBack(2, passDownload{}))
	add("blocks taken on one node's word are replaced however far back", 3, farBack(2, passDownload{Open: true}))
	add("blocks held before a download began count against the limit: three of them may go", 3, farBack(2, passDownload{From: 5, To: 5, Open: true}))
	add("blocks held before a download began count against the limit: four of them may not", 3, farBack(1, passDownload{From: 5, To: 5, Open: true}))
	add("blocks of a settled download do not count, and those since do: three may go", 3, farBack(2, passDownload{From: 3, To: 8}))
	add("blocks of a settled download do not count, and those since do: four may not", 3, farBack(1, passDownload{From: 3, To: 8}))

	add("a source that sends no blocks and goes on claiming them is set aside", 0, func(b *passBuild) {
		b.mine(8, 45, "miner")
		full := localChain()
		b.backTo(5)
		mute := b.peer("A", full)
		mute.Batches = []string{"none"}
		b.c.Trusted = []string{"A"}
	})

	add("a source that no longer claims the blocks it did not send is excused once, and once only", 0, func(b *passBuild) {
		b.mine(6, 45, "miner")
		full := localChain()
		b.backTo(5)
		changing := b.peer("A", full)
		changing.Claims = []passClaim{
			{Height: 6, Work: sumBlockWork(full).String()},
			{Height: 5, Work: sumBlockWork(full[:6]).String()},
		}
		changing.ClaimsGoRound = true
		changing.Batches = []string{"none"}
		b.c.Trusted = []string{"A"}
		b.c.Run = []string{"pass", "pass", "pass"}
	})

	add("a source that refuses to send its blocks is excused once, and once only", 0, func(b *passBuild) {
		b.mine(8, 45, "miner")
		full := localChain()
		b.backTo(5)
		refusing := b.peer("A", full)
		refusing.Batches = []string{"refuse"}
		b.c.Trusted = []string{"A"}
		b.c.Run = []string{"pass", "pass"}
	})

	add("a source that was changing its chain is asked again, and delivers", 0, func(b *passBuild) {
		b.mine(8, 45, "miner")
		full := localChain()
		b.backTo(5)
		changing := b.peer("A", full)
		changing.Batches = []string{"none", "blocks"}
		b.c.Trusted = []string{"A"}
	})

	add("a source that was excused delivers at the next pass, and is excused no longer", 0, func(b *passBuild) {
		b.mine(8, 45, "miner")
		full := localChain()
		b.backTo(5)
		late := b.peer("A", full)
		late.Batches = []string{"refuse", "blocks"}
		b.c.Trusted = []string{"A"}
		b.c.Run = []string{"pass", "pass"}
	})

	add("an older node, without the small requests, is caught up from", 0, func(b *passBuild) {
		b.mine(12, 45, "miner")
		full := localChain()
		b.backTo(5)
		older := b.peer("A", full)
		older.NoBlockHash, older.NoTip = true, true
		b.c.Trusted = []string{"A"}
	})

	add("an older node on another branch is compared the older way", 0, func(b *passBuild) {
		b.mine(12, 45, "early")
		b.mine(9, 45, "minerB")
		ours := localChain()
		theirs := b.otherBranch(12, 14, 1, "minerA")
		passMoreWork(b.t, "the other branch", theirs, ours)
		older := b.peer("A", theirs)
		older.NoBlockHash, older.NoTip = true, true
		b.c.Trusted = []string{"A"}
	})

	add("a node that does not say how much work it holds is taken by its height", 0, func(b *passBuild) {
		b.mine(12, 45, "miner")
		full := localChain()
		b.backTo(5)
		quiet := b.peer("A", full)
		quiet.Claims = []passClaim{{Height: 12}}
		b.c.Trusted = []string{"A"}
	})

	add("the first block a source sends breaks a rule", 0, func(b *passBuild) {
		b.mine(5, 45, "miner")
		bad := mineTestBlock(b.t, b.at+45, testAddress("miner"), nil, cvn("5000"))
		chain := append(localChain(), bad)
		b.peer("A", chain)
		b.c.Trusted = []string{"A"}
		b.c.Run = []string{"pass", "pass"}
	})

	add("a block that breaks a rule after sound ones leaves the sound ones in place", 0, func(b *passBuild) {
		b.mine(8, 45, "miner")
		bad := mineTestBlock(b.t, b.at+45, testAddress("miner"), nil, cvn("5000"))
		chain := append(localChain(), bad)
		b.backTo(5)
		b.peer("A", chain)
		b.c.Trusted = []string{"A"}
	})

	add("a source that sends blocks of other heights than it was asked for is set aside", 0, func(b *passBuild) {
		b.mine(8, 45, "miner")
		full := localChain()
		b.backTo(5)
		// Where its blocks 6 and 7 should be, it holds 7 and 8.
		muddled := b.peer("A", append(append([]Block{}, full[:6]...), full[7], full[8]))
		muddled.Claims = []passClaim{{Height: 8, Work: sumBlockWork(full).String()}}
		b.c.Trusted = []string{"A"}
	})

	add("a source whose next block does not stand on this node's newest block is set aside", 0, func(b *passBuild) {
		b.mine(5, 45, "miner")
		ours := localChain()
		other := b.otherBranch(4, 4, 1, "other")
		// It holds this node's blocks up to the fifth, and then blocks of
		// a branch that parted from them a block earlier.
		grafted := b.peer("A", append(append([]Block{}, ours...), other[6:]...))
		grafted.Claims = []passClaim{{Height: 8, Work: sumBlockWork(other).String()}}
		b.c.Trusted = []string{"A"}
	})

	add("a coin this node cannot read ends the pass, and nobody is blamed", 0, func(b *passBuild) {
		owner := answerKeyFor("the owner of a coin in the pass answers")
		b.at += 45
		first := extendTestChain(b.t, b.at, owner.Address, nil)
		input := answerCoinInput(first.Transactions[0].ID, 0)
		transfer := answerTransfer(owner, b.at, []UTXOInput{input},
			[]UTXOOutput{answerPays(testAddress("dest"), input.AmountUnits-cvn("1"))}, cvn("1"))
		b.at += 45
		extendTestChain(b.t, b.at, testAddress("miner"), []Transaction{transfer})
		b.mine(2, 45, "miner")
		full := localChain()
		// This node goes back to block 1, so that the coin is there to be
		// spent again, and then the coin's record is spoilt in its file.
		b.backTo(1)
		b.damage(utxoBucket, utxoKey(first.Transactions[0].ID, 0), []byte("{corrupt"))
		b.peer("A", full)
		b.c.Trusted = []string{"A"}
		b.c.Run = []string{"pass", "pass"}
	})

	add("blocks this node cannot take off end the pass, and nobody is blamed", 0, func(b *passBuild) {
		b.mine(12, 45, "early")
		b.mine(9, 45, "minerB")
		ours := localChain()
		theirs := b.otherBranch(12, 14, 1, "minerA")
		passMoreWork(b.t, "the other branch", theirs, ours)
		// What is needed to take the newest block off is gone.
		b.damage(sweepBucket, string(chainWorkKey(GetLatestBlockInternal().Index)), nil)
		wantRollbackRefused(b.t, 12, "set-up: with the newest block's record gone")
		b.peer("A", theirs)
		b.c.Trusted = []string{"A"}
		b.c.Run = []string{"pass", "pass"}
	})

	add("a node that cannot count its own work looks for no better chain", 0, func(b *passBuild) {
		b.mine(8, 45, "miner")
		full := localChain()
		b.backTo(5)
		b.damage(chainWorkBucket, string(chainWorkKey(5)), nil)
		b.damage(blocksBucket, string(chainWorkKey(3)), []byte("{corrupt"))
		b.peer("A", full)
		b.c.Trusted = []string{"A"}
	})

	add("of two seeds the one that claims more work is caught up from", 0, func(b *passBuild) {
		b.mine(12, 45, "miner")
		full := localChain()
		b.backTo(5)
		b.peer("A", full[:9])
		b.peer("B", full)
		b.c.Trusted = []string{"A", "B"}
	})

	add("a node that delivered before is asked when no seed is ahead", 0, func(b *passBuild) {
		b.mine(12, 45, "miner")
		full := localChain()
		b.backTo(5)
		b.peer("A", full[:6])
		b.peer("B", full)
		b.c.Trusted = []string{"A"}
		b.c.Remembered = []string{"B"}
	})

	add("a node that delivered before is not asked while a seed is ahead", 0, func(b *passBuild) {
		b.mine(12, 45, "miner")
		full := localChain()
		b.backTo(5)
		b.peer("A", full[:8])
		b.peer("B", full)
		b.c.Trusted = []string{"A"}
		b.c.Remembered = []string{"B"}
	})

	add("a node the owner named is asked with the seeds", 0, func(b *passBuild) {
		b.mine(12, 45, "miner")
		full := localChain()
		b.backTo(5)
		b.peer("A", full[:8])
		b.peer("B", full)
		b.c.Trusted = []string{"A"}
		b.c.Operator = []string{"B"}
	})

	add("a long download comes in several answers and draws its bar", 0, func(b *passBuild) {
		b.mine(640, 45, "miner")
		full := localChain()
		b.backTo(3)
		b.peer("A", full)
		b.c.Trusted = []string{"A"}
	})

	add("a block that arrives while chains are compared is kept", 0, func(b *passBuild) {
		b.mine(12, 45, "miner")
		full := localChain()
		b.backTo(5)
		b.peer("A", full)
		b.arrival("A", "/blockhash", 1, full[6])
		b.c.Trusted = []string{"A"}
	})

	add("a pass gives up comparing when blocks keep arriving", 0, func(b *passBuild) {
		b.mine(12, 45, "miner")
		full := localChain()
		b.backTo(5)
		b.peer("A", full)
		b.arrival("A", "/blockhash", 1, full[6])
		b.arrival("A", "/blockhash", 3, full[7])
		b.arrival("A", "/blockhash", 5, full[8])
		b.c.Trusted = []string{"A"}
	})

	add("a block that arrives while another branch is measured ends the pass, and nobody is blamed", 0, func(b *passBuild) {
		b.mine(12, 45, "early")
		b.mine(9, 45, "minerB")
		ours := localChain()
		theirs := b.otherBranch(12, 14, 1, "minerA")
		passMoreWork(b.t, "the other branch", theirs, ours)
		next := mineTestBlock(b.t, b.at+45, testAddress("minerB"), nil, 0)
		b.peer("A", theirs)
		b.arrival("A", "/blocks/batch", 1, next)
		b.c.Trusted = []string{"A"}
	})

	add("a block that arrives while blocks are on their way, and is one of them, lets the pass go on", 0, func(b *passBuild) {
		b.mine(12, 45, "miner")
		full := localChain()
		b.backTo(5)
		b.peer("A", full)
		b.arrival("A", "/blocks/batch", 1, full[6])
		b.c.Trusted = []string{"A"}
	})

	add("a block that arrives while blocks are on their way, and is not one of them, ends the pass", 0, func(b *passBuild) {
		b.mine(5, 45, "miner")
		theirs := b.otherBranch(5, 6, 1, "minerA")
		rival := mineTestBlock(b.t, b.at+45, testAddress("minerB"), nil, 0)
		b.peer("A", theirs)
		b.arrival("A", "/blocks/batch", 1, rival)
		b.c.Trusted = []string{"A"}
	})

	add("a block that arrives while the chain is being changed is dropped and remembered", 0, func(b *passBuild) {
		b.mine(12, 45, "miner")
		full := localChain()
		b.backTo(5)
		slow := b.peer("A", full)
		slow.BatchSize = 3
		// Block 9 comes from a neighbour when the node holds 6 to 8.
		b.arrival("A", "/blocks/batch", 2, full[9])
		b.c.Trusted = []string{"A"}
	})

	add("a first download from a seed is settled by a node that is not a seed", 0, func(b *passBuild) {
		b.mine(12, 45, "miner")
		full := localChain()
		b.backTo(5)
		b.peer("A", full)
		// The other node is two blocks behind, so that it is not the one
		// caught up from, and holds the block it is asked about.
		b.peer("B", full[:11])
		b.c.Trusted = []string{"A"}
		b.c.Operator = []string{"B"}
		b.c.Run = []string{"download"}
	})

	add("a first download nobody else vouches for stays unsettled", 0, func(b *passBuild) {
		b.mine(12, 45, "miner")
		full := localChain()
		b.backTo(5)
		b.peer("A", full)
		b.c.Trusted = []string{"A"}
		b.c.Run = []string{"download", "settle"}
	})

	add("a download that brought nothing is settled at once", 0, func(b *passBuild) {
		b.mine(6, 45, "miner")
		b.peer("A", localChain())
		b.c.Trusted = []string{"A"}
		b.c.Run = []string{"download"}
	})

	add("a node that is not a seed and holds another chain settles nothing", 0, func(b *passBuild) {
		b.mine(12, 45, "miner")
		full := localChain()
		other := b.otherBranch(3, 4, 45, "other")
		b.backTo(5)
		b.peer("A", full)
		b.peer("B", other)
		b.c.Trusted = []string{"A"}
		b.c.Operator = []string{"B"}
		b.c.Run = []string{"download"}
	})

	add("a private node's download is settled by two seeds", 0, func(b *passBuild) {
		b.mine(12, 45, "miner")
		full := localChain()
		b.backTo(5)
		b.peer("A", full)
		second := b.peer("B", full[:11])
		second.AtLocalhost = true
		b.c.Trusted = []string{"A", "B"}
		b.c.Private = true
		b.c.Run = []string{"download"}
	})

	add("a private node's download is not settled by one seed", 0, func(b *passBuild) {
		b.mine(12, 45, "miner")
		full := localChain()
		b.backTo(5)
		b.peer("A", full)
		b.c.Trusted = []string{"A"}
		b.c.Private = true
		b.c.Run = []string{"download"}
	})

	add("a download that gave up blocks of its own is not settled as if nothing had come", 0, func(b *passBuild) {
		b.mine(12, 45, "early")
		b.mine(9, 45, "minerB")
		ours := localChain()
		theirs := b.otherBranch(12, 8, 1, "minerA")
		passMoreWork(b.t, "the other branch", theirs, ours)
		if len(theirs) >= len(ours) {
			b.t.Fatal("set-up: the other chain must be the shorter of the two")
		}
		b.peer("A", theirs)
		b.c.Trusted = []string{"A"}
		b.c.Run = []string{"download"}
	})

	add("a switch that meets this node's own damage is undone, and the node waits before it tries again", 0, func(b *passBuild) {
		owner := answerKeyFor("the owner of a coin in the pass answers")
		b.at += 45
		first := extendTestChain(b.t, b.at, owner.Address, nil)
		b.mine(11, 45, "early")
		b.mine(9, 45, "minerB")
		ours := localChain()
		// The other branch spends, in its second block, a coin both
		// chains hold.
		backgroundWork.Wait()
		StateMutex.Lock()
		removed := rollbackChainToHeightLocked(12)
		StateMutex.Unlock()
		at := GetLatestBlockInternal().Timestamp + 1
		extendTestChain(b.t, at, testAddress("minerA"), nil)
		input := answerCoinInput(first.Transactions[0].ID, 0)
		transfer := answerTransfer(owner, at, []UTXOInput{input},
			[]UTXOOutput{answerPays(testAddress("dest"), input.AmountUnits-cvn("1"))}, cvn("1"))
		at++
		extendTestChain(b.t, at, testAddress("minerA"), []Transaction{transfer})
		for i := 0; i < 12; i++ {
			at++
			extendTestChain(b.t, at, testAddress("minerA"), nil)
		}
		theirs := localChain()
		backgroundWork.Wait()
		StateMutex.Lock()
		restoreChainLocked(12, removed)
		StateMutex.Unlock()
		if GetLatestBlockInternal().Hash != ours[len(ours)-1].Hash {
			b.t.Fatal("set-up: this node's chain was not put back")
		}
		passMoreWork(b.t, "the other branch", theirs, ours)
		// And this node cannot read that coin.
		b.damage(utxoBucket, utxoKey(first.Transactions[0].ID, 0), []byte("{corrupt"))
		b.peer("A", theirs)
		b.c.Trusted = []string{"A"}
		b.c.Run = []string{"pass", "pass"}
	})

	if len(cases) == 0 {
		t.Fatal("the tool made no answers")
	}
	steps := 0
	for _, c := range cases {
		steps += len(c.After)
	}
	t.Logf("%d cases, %d steps", len(cases), steps)
	// The file names the network the cases were played on, which is put
	// away again when each case ends.
	t.Run("the file", func(t *testing.T) {
		startTestChain(t, "devnet")
		writeAnswerFile(t, "pass.json",
			"A pass that compares this node's chain with another node's and follows the other if it proves more work: what the node ends with, what it tells its owner, what becomes of the node it asked, and how it leaves its own bookkeeping. Each case holds everything needed to play it again.",
			map[string]any{
				"cases": cases,
			})
	})
}
