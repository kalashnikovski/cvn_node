//go:build answerkey

package node

// THE ANSWER KEY: WHOM A NODE CATCHES UP FROM, AND HOW IT ASKS
//
// Like answer_key_test.go, this file is not part of the program and is built
// only when asked for by name. It writes down what this program does before
// a pass changes anything: which nodes it would catch up from and in what
// order, which of them it chooses, where it finds two chains to part, how
// much of its own chain it may replace, and what it makes of the answers
// another node gives over HTTP.
//
// The other node is the tool: small web servers on this machine that answer
// as the tool tells them. Wherever the port of one would be written in an
// answer, "<port>" stands for it.
//
// To write the file:
//
//	CVN_ANSWER_KEY_DIR=FOLDER go test -tags answerkey -run 'TestWriteTheSyncAnswers$' -count=1 ./node/

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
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

// syncToolReply is what a web server of the tool answers on one path.
type syncToolReply struct {
	Status int `json:"status"`
	// The body, as hex; or, for a body too long to write down, a text
	// repeated so many times, with one text before it and another after.
	Body   string `json:"body,omitempty"`
	First  string `json:"first,omitempty"`
	Repeat string `json:"repeat,omitempty"`
	Times  int    `json:"times,omitempty"`
	Then   string `json:"then,omitempty"`
}

func (reply syncToolReply) bytes() []byte {
	if reply.Times > 0 {
		return []byte(reply.First + strings.Repeat(reply.Repeat, reply.Times) + reply.Then)
	}
	raw, _ := hex.DecodeString(reply.Body)
	return raw
}

// syncToolServer answers each path as told, and "not found" for any other.
func syncToolServer(t *testing.T, replies map[string]syncToolReply) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply, known := replies[r.URL.RequestURI()]
		if !known {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(reply.Status)
		_, _ = w.Write(reply.bytes())
	}))
	t.Cleanup(server.Close)
	return server
}

func TestWriteTheSyncAnswers(t *testing.T) {
	startTestChain(t, "devnet")
	Params.SeedHosts, Params.ExtraSyncURLs = nil, nil
	savedSources := operatorSyncSources
	operatorSyncSources = nil
	t.Cleanup(func() { operatorSyncSources = savedSources })
	freshBlockRelay(t)
	asAPrivateNode(t, false)
	forgetWhoMayBeAsked(t)
	standingReset()
	t.Cleanup(standingReset)
	setOwn := func(own ...string) {
		ownHosts.Lock()
		ownHosts.loaded = true
		ownHosts.set = map[string]bool{}
		for _, host := range own {
			ownHosts.set[host] = true
		}
		ownHosts.Unlock()
	}
	setOwn()
	t.Cleanup(func() { setOwn() })
	bytesOf := func(text string) string { return hex.EncodeToString([]byte(text)) }
	text := func(body string) syncToolReply { return syncToolReply{Status: 200, Body: bytesOf(body)} }

	lastTimestamp := Params.GenesisTimestamp + 100
	var tip Block
	tip, _ = minedAfter(t, lastTimestamp, 12, "this-node")
	backgroundWork.Wait()
	type chainBlock struct {
		Height int64  `json:"height"`
		Hash   string `json:"hash"`
		Block  string `json:"block"`
		Size   int    `json:"size_by_the_rules"`
	}
	var chain []chainBlock
	for height := int64(0); height <= tip.Index; height++ {
		block := GetBlockByHeightFromDB(height)
		encoded, err := json.Marshal(block)
		if err != nil {
			t.Fatal(err)
		}
		chain = append(chain, chainBlock{height, block.Hash, string(encoded), blockSizeBytes(block)})
	}

	// --- The nodes an owner names with --connect ----------------------------
	type operatorCase struct {
		Given   string   `json:"given"`
		Sources []string `json:"sources"`
	}
	var operators []operatorCase
	for _, given := range []string{
		"", " ", "203.0.113.9", "203.0.113.9:4000", "http://203.0.113.9", "http://203.0.113.9:4000/", "http://203.0.113.9:4000//",
		" 203.0.113.9 , node.example ,, [2001:db8::9]:4000", "2001:db8::9", "[2001:db8::9]", "https://203.0.113.9", "user@203.0.113.9",
		"203.0.113.9/path", "203.0 .113.9", "HTTP://203.0.113.9", "http://", "/", "203.0.113.9:", ":4000", "a,b,c", "203.0.113.9\t,\n203.0.113.10\r",
		"http://http://203.0.113.9",
	} {
		operators = append(operators, operatorCase{given, append([]string{}, operatorSourcesFrom(given)...)})
	}

	// --- Blocks a node sends in one answer ------------------------------------
	type batchCase struct {
		Start    int64   `json:"start"`
		Tip      int64   `json:"tip"`
		MaxBytes int     `json:"max_bytes"`
		Heights  []int64 `json:"heights"`
	}
	var batches []batchCase
	savedBatchBytes := syncBatchMaxBytes
	oneBlock := chain[3].Size
	for _, one := range []batchCase{
		{Start: 0, Tip: tip.Index, MaxBytes: 4 << 20}, {Start: 5, Tip: tip.Index, MaxBytes: 4 << 20}, {Start: tip.Index, Tip: tip.Index, MaxBytes: 4 << 20},
		{Start: tip.Index + 1, Tip: tip.Index, MaxBytes: 4 << 20}, {Start: 3, Tip: 7, MaxBytes: 4 << 20}, {Start: 3, Tip: 99, MaxBytes: 4 << 20},
		{Start: -1, Tip: tip.Index, MaxBytes: 4 << 20}, {Start: 3, Tip: tip.Index, MaxBytes: 1}, {Start: 3, Tip: tip.Index, MaxBytes: 0},
		{Start: 3, Tip: tip.Index, MaxBytes: oneBlock}, {Start: 3, Tip: tip.Index, MaxBytes: oneBlock + 1}, {Start: 3, Tip: tip.Index, MaxBytes: 2 * oneBlock},
		{Start: 3, Tip: tip.Index, MaxBytes: 2*oneBlock + 1}, {Start: 3, Tip: tip.Index, MaxBytes: 3*oneBlock - 1},
	} {
		syncBatchMaxBytes = one.MaxBytes
		one.Heights = []int64{}
		for _, block := range blocksForBatch(one.Start, one.Tip) {
			one.Heights = append(one.Heights, block.Index)
		}
		batches = append(batches, one)
	}
	syncBatchMaxBytes = savedBatchBytes

	// --- How much of its own chain a node may replace --------------------------
	type depthCase struct {
		From     int64 `json:"from"`
		To       int64 `json:"to"`
		Open     bool  `json:"open"`
		Tip      int64 `json:"tip"`
		Ancestor int64 `json:"ancestor"`
		Depth    int64 `json:"counted_depth"`
		Lowest   int64 `json:"lowest_replaceable_ancestor"`
	}
	var depths []depthCase
	for _, state := range [][3]int64{{0, 0, 0}, {0, 0, 1}, {50, 50, 1}, {50, 400, 0}, {50, 60, 0}, {390, 395, 0}, {500, 500, 1}, {0, 500, 0}, {300, 100, 0}} {
		for _, tipAt := range []int64{0, 60, 400, 401, 520} {
			for _, ancestor := range []int64{0, 49, 50, 51, 300, tipAt - 100, tipAt - 101, tipAt - 1, tipAt} {
				if ancestor < 0 || ancestor > tipAt {
					continue
				}
				setInitialDownload(state[0], state[1], state[2] == 1)
				depths = append(depths, depthCase{
					From: state[0], To: state[1], Open: state[2] == 1, Tip: tipAt, Ancestor: ancestor,
					Depth: countedReorgDepth(tipAt, ancestor), Lowest: lowestReplaceableAncestor(tipAt),
				})
			}
		}
	}
	setInitialDownload(0, 0, false)

	// --- The height a download began from, kept from an earlier run -----------
	type beginCase struct {
		Height int64  `json:"height"`
		Stored string `json:"stored"`
		Absent bool   `json:"nothing_stored,omitempty"`
		From   int64  `json:"from"`
		Kept   string `json:"kept_in_the_file"`
	}
	var begins []beginCase
	for _, one := range []beginCase{
		{Height: 50, Absent: true}, {Height: 50, Stored: "30"}, {Height: 50, Stored: "70"}, {Height: 50, Stored: "50"}, {Height: 50, Stored: "0"},
		{Height: 50, Stored: "-1"}, {Height: 50, Stored: "abc"}, {Height: 50, Stored: "+20"}, {Height: 50, Stored: " 20"}, {Height: 50, Stored: "20 "},
		{Height: 50, Stored: ""}, {Height: 50, Stored: "0x10"}, {Height: 50, Stored: "1_0"}, {Height: 50, Stored: "007"}, {Height: 0, Stored: "0"},
		{Height: 50, Stored: "9223372036854775808"},
	} {
		_ = GlobalBoltEngine.Update(func(tx *bbolt.Tx) error {
			if one.Absent {
				return tx.Bucket(metaBucket).Delete(unsettledDownloadKey)
			}
			return tx.Bucket(metaBucket).Put(unsettledDownloadKey, []byte(one.Stored))
		})
		beginInitialDownload(one.Height)
		initialDownload.Lock()
		one.From = initialDownload.from
		initialDownload.Unlock()
		_ = GlobalBoltEngine.View(func(tx *bbolt.Tx) error {
			one.Kept = string(tx.Bucket(metaBucket).Get(unsettledDownloadKey))
			return nil
		})
		begins = append(begins, one)
	}
	_ = GlobalBoltEngine.Update(func(tx *bbolt.Tx) error { return tx.Bucket(metaBucket).Delete(unsettledDownloadKey) })
	setInitialDownload(0, 0, false)

	// --- Sources set aside, excused and remembered for delivering -------------
	type sourceEvent struct {
		// "aside", "is aside", "excuse", "delivered", "forget", "minutes",
		// "proven".
		Do      string   `json:"do"`
		Source  string   `json:"source,omitempty"`
		Minutes int      `json:"minutes,omitempty"`
		Seeds   []string `json:"seeds,omitempty"`
		Yes     bool     `json:"yes"`
		Said    []string `json:"said"`
		List    []string `json:"list"`
	}
	clearSources := func() {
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
	clearSources()
	t.Cleanup(clearSources)
	var sourceEvents []sourceEvent
	sourceEvent1 := func(event sourceEvent) {
		event.Said, event.List = []string{}, []string{}
		event.Said = append(event.Said, standingSays(func() {
			switch event.Do {
			case "aside":
				setSyncSourceAside(event.Source, "claimed a better chain and did not deliver one")
			case "is aside":
				event.Yes = syncSourceIsSetAside(event.Source)
			case "excuse":
				event.Yes = excuseSyncSourceOnce(event.Source)
			case "delivered":
				syncDelivered.Lock()
				syncDelivered.at[event.Source] = time.Now()
				syncDelivered.Unlock()
				syncExcused.Lock()
				delete(syncExcused.at, event.Source)
				syncExcused.Unlock()
			case "forget":
				forgetSyncDelivery(event.Source)
			case "minutes":
				back := time.Duration(event.Minutes) * time.Minute
				syncSetAside.Lock()
				for source, until := range syncSetAside.until {
					syncSetAside.until[source] = until.Add(-back)
				}
				syncSetAside.Unlock()
				syncExcused.Lock()
				for source, at := range syncExcused.at {
					syncExcused.at[source] = at.Add(-back)
				}
				syncExcused.Unlock()
				syncDelivered.Lock()
				for source, at := range syncDelivered.at {
					syncDelivered.at[source] = at.Add(-back)
				}
				syncDelivered.Unlock()
			case "proven":
				event.List = append(event.List, provenSyncSources(event.Seeds)...)
				sort.Strings(event.List)
			default:
				t.Fatalf("no such event as %q", event.Do)
			}
		})...)
		sourceEvents = append(sourceEvents, event)
	}
	on := func(do, source string) sourceEvent { return sourceEvent{Do: do, Source: source} }
	pass := func(minutes int) sourceEvent { return sourceEvent{Do: "minutes", Minutes: minutes} }
	proven := func(seeds ...string) sourceEvent { return sourceEvent{Do: "proven", Seeds: seeds} }
	for _, event := range []sourceEvent{
		on("is aside", "http://a:1"), on("aside", "http://a:1"), on("is aside", "http://a:1"), on("is aside", "http://b:1"), pass(9),
		on("is aside", "http://a:1"), pass(2), on("is aside", "http://a:1"), on("is aside", "http://a:1"),
		on("excuse", "http://a:1"), on("excuse", "http://a:1"), on("excuse", "http://b:1"), pass(9), on("excuse", "http://a:1"), pass(2),
		on("excuse", "http://a:1"), on("excuse", "http://a:1"), on("delivered", "http://a:1"), on("excuse", "http://a:1"),
		proven(), on("delivered", "http://b:1"), proven(), proven("http://a:1"), proven(),
		on("delivered", "http://c:1"), pass(60 * 23), on("delivered", "http://d:1"), proven(), pass(61), proven(), on("forget", "http://d:1"), proven(),
	} {
		sourceEvent1(event)
	}
	// Nine that delivered a minute apart: the earliest gives way.
	for i := 1; i <= 9; i++ {
		sourceEvent1(on("delivered", fmt.Sprintf("http://n%d:1", i)))
		sourceEvent1(pass(1))
	}
	sourceEvent1(proven())
	clearSources()

	// --- The nodes a pass may catch up from, in their order --------------------
	type tierCase struct {
		Name     string   `json:"name"`
		Private  bool     `json:"private,omitempty"`
		Quiet    bool     `json:"the_seeds_are_quiet,omitempty"`
		Operator []string `json:"named_with_connect"`
		Seeds    []string `json:"seeds"`
		Extra    []string `json:"further_download_addresses"`
		Own      []string `json:"own_hosts"`
		// An address -> how many seconds ago.
		Remembered map[string]int `json:"remembered_seconds_ago"`
		Heard      map[string]int `json:"heard_from_seconds_ago"`
		Answered   []string       `json:"answered_a_call"`
		Delivered  []string       `json:"delivered"`
		ShutOut    []string       `json:"shut_out"`
		Wire       []string       `json:"asked_down_a_connection"`
		// What the node's owner is taken to have named, and its ports.
		OwnerNamed []string   `json:"owner_named"`
		SyncPort   int        `json:"sync_port"`
		Tiers      [][]string `json:"tiers"`
	}
	var tiers []tierCase
	tierOf := func(one tierCase) {
		standingReset()
		clearSources()
		forgetWhoMayBeAsked(t)
		asAPrivateNode(t, one.Private)
		Params.SeedHosts, Params.ExtraSyncURLs, operatorSyncSources = one.Seeds, one.Extra, one.Operator
		setOwn(one.Own...)
		quiet := int64(10)
		if one.Quiet {
			quiet = 200
		}
		atomic.StoreInt64(&lastSeedAnswer, time.Now().Unix()-quiet)
		peerCacheMutex.Lock()
		peerCache = make(map[string]int64)
		for address, ago := range one.Remembered {
			peerCache[address] = time.Now().Unix() - int64(ago)
		}
		peerCacheMutex.Unlock()
		PeerMapMutex.Lock()
		ActivePeerMap = map[string]time.Time{}
		for address, ago := range one.Heard {
			ActivePeerMap[address] = time.Now().Add(-time.Duration(ago) * time.Second)
		}
		PeerMapMutex.Unlock()
		for _, address := range one.Answered {
			notePeerAnswered(address)
		}
		syncDelivered.Lock()
		for _, source := range one.Delivered {
			syncDelivered.at[source] = time.Now()
		}
		syncDelivered.Unlock()
		for _, host := range one.ShutOut {
			banPeer(host, "for the answer key")
		}
		chainAsks.Lock()
		for _, source := range one.Wire {
			chainAsks.sources[source] = nil
			chainAsks.order = append(chainAsks.order, source)
		}
		chainAsks.Unlock()
		one.OwnerNamed = append([]string{}, ownerNamedNodes()...)
		one.SyncPort = Params.SyncPort
		one.Tiers = [][]string{}
		for at, tier := range syncSourceTiers() {
			listed := append([]string{}, tier...)
			if at == 1 || at == 2 {
				// The second and third come out in the order of the program's
				// tables, which changes from run to run.
				sort.Strings(listed)
			}
			one.Tiers = append(one.Tiers, listed)
		}
		tiers = append(tiers, one)
	}
	none := map[string]int{}
	tierOf(tierCase{Name: "nothing known but two seeds", Seeds: []string{"198.51.100.7", "198.51.100.8"}, Remembered: none, Heard: none})
	tierOf(tierCase{Name: "a seed that is this machine is left out, and a further address at another port is not",
		Seeds: []string{"198.51.100.7", "198.51.100.8"}, Extra: []string{"http://198.51.100.8:4000", "http://203.0.113.70:4000"}, Own: []string{"198.51.100.8"}, Remembered: none, Heard: none})
	tierOf(tierCase{Name: "nodes named with --connect come before the seeds", Operator: []string{"http://203.0.113.9:28081", "http://node.example:7000"},
		Seeds: []string{"198.51.100.7"}, Remembered: none, Heard: none})
	tierOf(tierCase{Name: "nodes that delivered, and nodes remembered", Seeds: []string{"198.51.100.7"},
		Remembered: map[string]int{"203.0.113.20:28080": 100, "203.0.113.21:28080": 50, "198.51.100.7:28080": 10, "203.0.113.22:9999": 5},
		Delivered:  []string{"http://203.0.113.30:28081", "http://198.51.100.7:28081"}, Heard: none})
	tierOf(tierCase{Name: "more nodes remembered than are asked", Seeds: []string{"198.51.100.7"},
		Remembered: map[string]int{"203.0.113.20:28080": 70, "203.0.113.21:28080": 60, "203.0.113.22:28080": 50, "203.0.113.23:28080": 40, "203.0.113.24:28080": 30, "203.0.113.25:28080": 20, "203.0.113.26:28080": 10}, Heard: none})
	tierOf(tierCase{Name: "nodes heard from lately, those that answered a call first", Seeds: []string{"198.51.100.7"}, Remembered: none,
		Heard:    map[string]int{"203.0.113.40:28080": 5, "203.0.113.41:28080": 5, "203.0.113.42:28080": 25, "203.0.113.43:28080": 35, "[2001:db8::40]:28080": 5, "not an address": 5},
		Answered: []string{"203.0.113.41:28080", "203.0.113.43:28080"}})
	crowd := tierCase{Name: "more nodes heard from than are asked in one pass", Seeds: []string{"198.51.100.7"}, Remembered: none, Heard: map[string]int{}}
	for i := 1; i <= 20; i++ {
		crowd.Heard[fmt.Sprintf("203.0.113.%d:28080", 100+i)] = 5
	}
	for i := 1; i <= 16; i++ {
		crowd.Answered = append(crowd.Answered, fmt.Sprintf("203.0.113.%d:28080", 100+i))
	}
	tierOf(crowd)
	tierOf(tierCase{Name: "nodes that are shut out are left out, but never a seed", Seeds: []string{"198.51.100.7"},
		Remembered: map[string]int{"203.0.113.20:28080": 10, "203.0.113.21:28080": 20}, Heard: map[string]int{"203.0.113.40:28080": 5, "203.0.113.41:28080": 5},
		Delivered: []string{"http://203.0.113.30:28081", "http://203.0.113.31:28081"},
		ShutOut:   []string{"203.0.113.20", "203.0.113.40", "203.0.113.30", "198.51.100.7", "203.0.113.50"},
		Wire:      []string{"wire://203.0.113.50", "wire://203.0.113.51"}})
	tierOf(tierCase{Name: "a private node asks the seeds and the nodes its owner named", Private: true, Operator: []string{"http://203.0.113.9:28081"},
		Seeds: []string{"198.51.100.7"}, Remembered: map[string]int{"203.0.113.20:28080": 10}, Heard: map[string]int{"203.0.113.40:28080": 5},
		Delivered: []string{"http://203.0.113.30:28081", "http://203.0.113.9:28081"}, Wire: []string{"wire://203.0.113.50"}})
	tierOf(tierCase{Name: "a private node whose seeds are quiet asks the others too", Private: true, Quiet: true,
		Seeds: []string{"198.51.100.7"}, Remembered: map[string]int{"203.0.113.20:28080": 10}, Heard: map[string]int{"203.0.113.40:28080": 5},
		Delivered: []string{"http://203.0.113.30:28081"}})
	tierOf(tierCase{Name: "nodes asked down a connection, each by itself, in the order of their turn", Seeds: []string{"198.51.100.7"}, Remembered: none, Heard: none,
		Wire: []string{"wire://203.0.113.50", "wire://203.0.113.51", "wire://[2001:db8:1:2::/64]"}})
	tierOf(tierCase{Name: "no seeds at all", Remembered: map[string]int{"203.0.113.20:28080": 10}, Heard: map[string]int{"203.0.113.40:28080": 5}})
	standingReset()
	clearSources()
	forgetWhoMayBeAsked(t)
	asAPrivateNode(t, false)
	Params.SeedHosts, Params.ExtraSyncURLs, operatorSyncSources = nil, nil, nil
	setOwn()
	peerCacheMutex.Lock()
	peerCache = make(map[string]int64)
	peerCacheMutex.Unlock()

	// --- Which node is chosen ------------------------------------------------------
	type claim struct {
		Height int64  `json:"height"`
		Work   string `json:"work"`
		Millis int    `json:"answers_after_millis"`
	}
	type chooseCase struct {
		Name      string           `json:"name"`
		OurHeight int64            `json:"our_height"`
		OurWork   string           `json:"our_work"`
		First     []string         `json:"first_tier"`
		Second    []string         `json:"second_tier"`
		Aside     []string         `json:"set_aside"`
		Delivered []string         `json:"remembered_for_delivering"`
		Claims    map[string]claim `json:"claims"`
		Source    string           `json:"source"`
		Claimed   int64            `json:"claimed_height"`
		Asked     []string         `json:"asked"`
		StillKept []string         `json:"still_remembered_for_delivering"`
	}
	var chosen []chooseCase
	savedProbe := probeChain
	t.Cleanup(func() { probeChain = savedProbe })
	choose := func(one chooseCase) {
		clearSources()
		// The first tier is the nodes named with --connect. The second is the
		// one node remembered for delivering, so that its order is fixed.
		operatorSyncSources = one.First
		syncDelivered.Lock()
		for _, source := range append(append([]string{}, one.Second...), one.Delivered...) {
			syncDelivered.at[source] = time.Now()
		}
		syncDelivered.Unlock()
		for _, source := range one.Aside {
			syncSetAside.Lock()
			syncSetAside.until[source] = time.Now().Add(time.Minute)
			syncSetAside.Unlock()
		}
		var mutex sync.Mutex
		one.Asked = []string{}
		probeChain = func(gateway string) (int64, *big.Int) {
			mutex.Lock()
			one.Asked = append(one.Asked, gateway)
			mutex.Unlock()
			said, known := one.Claims[gateway]
			if !known {
				return 0, nil
			}
			time.Sleep(time.Duration(said.Millis) * time.Millisecond)
			var work *big.Int
			if said.Work != "" {
				work, _ = new(big.Int).SetString(said.Work, 10)
			}
			return said.Height, work
		}
		ourWork, _ := new(big.Int).SetString(one.OurWork, 10)
		one.Source, one.Claimed = chooseSyncSource(one.OurHeight, ourWork)
		one.StillKept = []string{}
		syncDelivered.Lock()
		for source := range syncDelivered.at {
			one.StillKept = append(one.StillKept, source)
		}
		syncDelivered.Unlock()
		sort.Strings(one.StillKept)
		chosen = append(chosen, one)
	}
	a, b, c, d := "http://203.0.113.1:28081", "http://203.0.113.2:28081", "http://203.0.113.3:28081", "http://203.0.113.4:28081"
	choose(chooseCase{Name: "nobody claims more", OurHeight: 10, OurWork: "1000", First: []string{a, b}, Second: []string{c},
		Claims: map[string]claim{a: {10, "1000", 0}, b: {9, "900", 0}, c: {10, "1000", 0}}})
	choose(chooseCase{Name: "the one that claims the most work, not the greatest height", OurHeight: 10, OurWork: "1000", First: []string{a, b, c},
		Claims: map[string]claim{a: {20, "1500", 0}, b: {12, "2000", 0}, c: {30, "1200", 0}}})
	choose(chooseCase{Name: "among those that claim the same work, the one that answers soonest", OurHeight: 10, OurWork: "1000", First: []string{a, b, c},
		Claims: map[string]claim{a: {20, "2000", 120}, b: {20, "2000", 10}, c: {20, "2000", 60}}})
	choose(chooseCase{Name: "one that answers soonest but claims less is not taken", OurHeight: 10, OurWork: "1000", First: []string{a, b},
		Claims: map[string]claim{a: {20, "2000", 100}, b: {20, "1999", 5}}})
	choose(chooseCase{Name: "a node that does not say its work is taken by its height", OurHeight: 10, OurWork: "1000", First: []string{a, b},
		Claims: map[string]claim{a: {12, "", 0}, b: {15, "", 0}}})
	choose(chooseCase{Name: "one that says its work wins over one that does not", OurHeight: 10, OurWork: "1000", First: []string{a, b, c},
		Claims: map[string]claim{a: {99, "", 0}, b: {11, "1001", 0}, c: {500, "", 0}}})
	choose(chooseCase{Name: "one that does not say its work, after one that did, is not taken whatever its height", OurHeight: 10, OurWork: "1000", First: []string{a, b},
		Claims: map[string]claim{a: {11, "1001", 0}, b: {500, "", 0}}})
	choose(chooseCase{Name: "a later tier is asked only when the first claims nothing better", OurHeight: 10, OurWork: "1000", First: []string{a}, Second: []string{b},
		Claims: map[string]claim{a: {11, "1001", 0}, b: {50, "9000", 0}}})
	choose(chooseCase{Name: "the second tier, when the first has nothing better", OurHeight: 10, OurWork: "1000", First: []string{a}, Second: []string{b},
		Claims: map[string]claim{a: {10, "1000", 0}, b: {50, "9000", 0}}})
	choose(chooseCase{Name: "a source that is set aside is not asked", OurHeight: 10, OurWork: "1000", First: []string{a, b}, Aside: []string{a},
		Claims: map[string]claim{a: {50, "9000", 0}, b: {11, "1001", 0}}})
	choose(chooseCase{Name: "one that does not answer is forgotten as one that delivered", OurHeight: 10, OurWork: "1000", First: []string{a, b}, Delivered: []string{a, b},
		Claims: map[string]claim{b: {10, "1000", 0}}})
	choose(chooseCase{Name: "a height of nought with work is not better and is not forgotten", OurHeight: 10, OurWork: "1000", First: []string{a}, Delivered: []string{a},
		Claims: map[string]claim{a: {0, "9000", 0}}})
	choose(chooseCase{Name: "a node named twice is asked once", OurHeight: 10, OurWork: "1000", First: []string{a, a, b},
		Claims: map[string]claim{a: {11, "1001", 0}, b: {11, "1001", 0}}})
	choose(chooseCase{Name: "nobody to ask", OurHeight: 10, OurWork: "1000", Claims: map[string]claim{}})
	_ = d
	probeChain = savedProbe
	operatorSyncSources = nil
	clearSources()

	// --- Where two chains part ---------------------------------------------------
	// The other node holds this node's chain up to a height and other blocks
	// above it, and is silent about some heights the first time or always.
	type ancestorCase struct {
		Name    string  `json:"name"`
		Lowest  int64   `json:"lowest"`
		Highest int64   `json:"highest"`
		PartsAt int64   `json:"the_same_up_to"`
		Once    []int64 `json:"silent_the_first_time_about"`
		Always  []int64 `json:"always_silent_about"`
		// Above this height the other node has no block.
		Top      int64   `json:"the_other_node_holds_blocks_up_to"`
		Ancestor int64   `json:"ancestor"`
		Answered bool    `json:"answered"`
		Asked    []int64 `json:"heights_asked"`
	}
	var ancestors []ancestorCase
	ancestorOf := func(one ancestorCase) {
		var mutex sync.Mutex
		times := map[int64]int{}
		one.Asked = []int64{}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/blockhash" {
				http.NotFound(w, r)
				return
			}
			height, _ := strconv.ParseInt(r.URL.Query().Get("height"), 10, 64)
			mutex.Lock()
			one.Asked = append(one.Asked, height)
			times[height]++
			first := times[height] == 1
			mutex.Unlock()
			silent := false
			for _, at := range one.Always {
				silent = silent || at == height
			}
			for _, at := range one.Once {
				silent = silent || (at == height && first)
			}
			switch {
			case silent:
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
			case height > one.Top:
				// An old node's "not found" would be asked the older way; this
				// one says plainly that it has no block there.
				_ = json.NewEncoder(w).Encode(map[string]any{"height": height, "hash": "none"})
			case height <= one.PartsAt:
				_ = json.NewEncoder(w).Encode(map[string]any{"height": height, "hash": GetBlockByHeightFromDB(height).Hash})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"height": height, "hash": fmt.Sprintf("%064x", 7000+height)})
			}
		}))
		one.Ancestor, one.Answered = findCommonAncestor(server.URL, one.Lowest, one.Highest)
		server.Close()
		ancestors = append(ancestors, one)
	}
	for parts := int64(-1); parts <= 12; parts++ {
		ancestorOf(ancestorCase{Name: fmt.Sprintf("the chains part above block %d", parts), Lowest: 0, Highest: 12, PartsAt: parts, Top: 12})
	}
	ancestorOf(ancestorCase{Name: "a narrower range, the chains parting inside it", Lowest: 4, Highest: 9, PartsAt: 6, Top: 12})
	ancestorOf(ancestorCase{Name: "a narrower range, the chains parting below it", Lowest: 4, Highest: 9, PartsAt: 2, Top: 12})
	ancestorOf(ancestorCase{Name: "a narrower range, the chains parting above it", Lowest: 4, Highest: 9, PartsAt: 11, Top: 12})
	ancestorOf(ancestorCase{Name: "one height only, the same", Lowest: 5, Highest: 5, PartsAt: 8, Top: 12})
	ancestorOf(ancestorCase{Name: "one height only, not the same", Lowest: 5, Highest: 5, PartsAt: 3, Top: 12})
	ancestorOf(ancestorCase{Name: "two heights next to each other", Lowest: 5, Highest: 6, PartsAt: 5, Top: 12})
	ancestorOf(ancestorCase{Name: "the other node is shorter than this one", Lowest: 0, Highest: 12, PartsAt: 12, Top: 7})
	ancestorOf(ancestorCase{Name: "a height above this node's own", Lowest: 0, Highest: 20, PartsAt: 20, Top: 20})
	ancestorOf(ancestorCase{Name: "silent once about the lowest", Lowest: 0, Highest: 12, PartsAt: 6, Top: 12, Once: []int64{0}})
	ancestorOf(ancestorCase{Name: "silent once about every height", Lowest: 0, Highest: 12, PartsAt: 6, Top: 12, Once: []int64{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}})
	ancestorOf(ancestorCase{Name: "always silent about the lowest", Lowest: 0, Highest: 12, PartsAt: 6, Top: 12, Always: []int64{0}})
	ancestorOf(ancestorCase{Name: "always silent about the highest", Lowest: 0, Highest: 12, PartsAt: 6, Top: 12, Always: []int64{12}})
	ancestorOf(ancestorCase{Name: "always silent about the middle", Lowest: 0, Highest: 12, PartsAt: 9, Top: 12, Always: []int64{6}})
	ancestorOf(ancestorCase{Name: "always silent about a height that is not asked", Lowest: 0, Highest: 12, PartsAt: 9, Top: 12, Always: []int64{2}})

	// --- Seeds that hold a block ----------------------------------------------------
	type holdCase struct {
		Name string `json:"name"`
		// The seeds' download addresses, in order, each with what it says its
		// block at the height is ("" for no answer). "<port>" is the web
		// server's own port.
		Seeds []string `json:"seeds"`
		Says  []string `json:"says"`
		Own   []string `json:"own_hosts"`
		Count int      `json:"count"`
		Asked []int    `json:"asked"`
	}
	var holds []holdCase
	holdOf := func(one holdCase) {
		setOwn(one.Own...)
		var mutex sync.Mutex
		one.Asked = []int{}
		var urls []string
		for at := range one.Seeds {
			index := at
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mutex.Lock()
				one.Asked = append(one.Asked, index)
				mutex.Unlock()
				if one.Says[index] == "" {
					http.Error(w, "unavailable", http.StatusServiceUnavailable)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"hash": one.Says[index]})
			}))
			defer server.Close()
			_, port, _ := net.SplitHostPort(server.Listener.Addr().String())
			urls = append(urls, strings.ReplaceAll(one.Seeds[index], "<port>", port))
		}
		Params.SeedHosts, Params.ExtraSyncURLs = nil, urls
		one.Count = seedsThatHold(5, "the-block")
		Params.ExtraSyncURLs = nil
		holds = append(holds, one)
	}
	holdOf(holdCase{Name: "one seed holds it", Seeds: []string{"http://127.0.0.1:<port>"}, Says: []string{"the-block"}})
	holdOf(holdCase{Name: "one machine written at two ports is one seed", Seeds: []string{"http://127.0.0.1:<port>", "http://127.0.0.1:<port>"}, Says: []string{"the-block", "the-block"}})
	holdOf(holdCase{Name: "one machine by number and by name is counted twice", Seeds: []string{"http://127.0.0.1:<port>", "http://localhost:<port>"}, Says: []string{"the-block", "the-block"}})
	holdOf(holdCase{Name: "a name in capitals is the same name", Seeds: []string{"http://localhost:<port>", "http://LOCALHOST:<port>"}, Says: []string{"the-block", "the-block"}})
	holdOf(holdCase{Name: "a seed that holds another block does not count", Seeds: []string{"http://127.0.0.1:<port>", "http://localhost:<port>"}, Says: []string{"another", "the-block"}})
	holdOf(holdCase{Name: "a seed that does not answer does not count, and its machine may still", Seeds: []string{"http://127.0.0.1:<port>", "http://127.0.0.1:<port>", "http://localhost:<port>"}, Says: []string{"", "the-block", "the-block"}})
	holdOf(holdCase{Name: "the counting stops at two", Seeds: []string{"http://127.0.0.1:<port>", "http://localhost:<port>", "http://[::1]:<port>"}, Says: []string{"the-block", "the-block", "the-block"}})
	holdOf(holdCase{Name: "a seed that is this node itself is not asked", Seeds: []string{"http://localhost:<port>"}, Says: []string{"the-block"}, Own: []string{"localhost"}})
	holdOf(holdCase{Name: "no seeds", Seeds: []string{}, Says: []string{}})
	setOwn()

	// --- What a node makes of another node's answers over HTTP -------------------
	type askCase struct {
		Name    string                   `json:"name"`
		Replies map[string]syncToolReply `json:"replies"`
		// The node is not there at all.
		Gone bool `json:"nobody_listens,omitempty"`
		// The node's address is written with a stroke after it.
		Slash bool `json:"a_stroke_after_the_address,omitempty"`
		// "status", "hash" or "batch", and the height asked about.
		Ask    string `json:"ask"`
		Height int64  `json:"height,omitempty"`

		StatusHeight int64   `json:"status_height"`
		StatusWork   string  `json:"status_work"`
		Hash         string  `json:"hash"`
		Answered     bool    `json:"answered"`
		Heights      []int64 `json:"heights"`
		// Whether the answer counted as an answer from a node its owner named.
		Noted bool `json:"noted_as_an_answer_from_a_named_node"`
	}
	var asks []askCase
	ask := func(one askCase) {
		server := syncToolServer(t, one.Replies)
		url := server.URL
		if one.Gone {
			server.Close()
		}
		if one.Slash {
			url += "/"
		}
		// The node is one its owner named, so that an answer from it counts.
		operatorSyncSources = []string{url}
		atomic.StoreInt64(&lastSeedAnswer, 0)
		one.Heights = []int64{}
		switch one.Ask {
		case "status":
			height, work := peerChainStatus(url)
			one.StatusHeight = height
			if work != nil {
				one.StatusWork = work.String()
			}
		case "hash":
			one.Hash, one.Answered = fetchBlockHash(url, one.Height)
		case "batch":
			var batch []Block
			batch, one.Answered = fetchBlockBatchChecked(url, one.Height)
			for _, block := range batch {
				one.Heights = append(one.Heights, block.Index)
			}
		default:
			t.Fatalf("no such question as %q", one.Ask)
		}
		one.Noted = atomic.LoadInt64(&lastSeedAnswer) != 0
		operatorSyncSources = nil
		asks = append(asks, one)
	}
	status := func(name string, replies map[string]syncToolReply) {
		ask(askCase{Name: name, Replies: replies, Ask: "status"})
	}
	notFound := syncToolReply{Status: 404, Body: bytesOf("404 page not found\n")}
	status("the small answer", map[string]syncToolReply{"/tip": text(`{"current_height":7,"total_work":"123"}`)})
	status("with other fields, and the two in capitals", map[string]syncToolReply{"/tip": text(`{"block_hash":"x","CURRENT_HEIGHT":7,"other":[1,{"a":2}],"Total_Work":"123"}`)})
	status("with more after the record", map[string]syncToolReply{"/tip": text(`{"current_height":7,"total_work":"123"} and more {"current_height":9}`)})
	status("with blank space before it and a second record after", map[string]syncToolReply{"/tip": text(" \r\n\t" + `{"current_height":7,"total_work":"123"}{"current_height":9,"total_work":"999"}`)})
	status("a field given twice", map[string]syncToolReply{"/tip": text(`{"current_height":7,"current_height":8,"total_work":"1","total_work":"2"}`)})
	status("no record at all", map[string]syncToolReply{"/tip": text(`null`)})
	status("a list in place of the record", map[string]syncToolReply{"/tip": text(`[{"current_height":7,"total_work":"123"}]`)})
	status("a number in place of the record", map[string]syncToolReply{"/tip": text(`7`)})
	status("a record that is not finished", map[string]syncToolReply{"/tip": text(`{"current_height":7,"total_work":"123"`)})
	status("nothing", map[string]syncToolReply{"/tip": text(``)})
	status("not an answer of this kind", map[string]syncToolReply{"/tip": text(`<html>hello</html>`)})
	status("the work as a number", map[string]syncToolReply{"/tip": text(`{"current_height":7,"total_work":123}`)})
	status("the height as a text", map[string]syncToolReply{"/tip": text(`{"current_height":"7","total_work":"123"}`)})
	status("the height with a fraction", map[string]syncToolReply{"/tip": text(`{"current_height":7.5,"total_work":"123"}`)})
	status("the height below nought", map[string]syncToolReply{"/tip": text(`{"current_height":-7,"total_work":"123"}`)})
	status("no work said", map[string]syncToolReply{"/tip": text(`{"current_height":7}`)})
	status("no height said", map[string]syncToolReply{"/tip": text(`{"total_work":"123"}`)})
	status("work of nought", map[string]syncToolReply{"/tip": text(`{"current_height":7,"total_work":"0"}`)})
	status("work below nought", map[string]syncToolReply{"/tip": text(`{"current_height":7,"total_work":"-5"}`)})
	status("work with a plus sign", map[string]syncToolReply{"/tip": text(`{"current_height":7,"total_work":"+5"}`)})
	status("work that is no number", map[string]syncToolReply{"/tip": text(`{"current_height":7,"total_work":"12a"}`)})
	status("work of eighty digits", map[string]syncToolReply{"/tip": text(`{"current_height":7,"total_work":"1` + strings.Repeat("0", 79) + `"}`)})
	status("work of eighty-one digits", map[string]syncToolReply{"/tip": text(`{"current_height":7,"total_work":"1` + strings.Repeat("0", 80) + `"}`)})
	status("an older node: not found, then its newest block", map[string]syncToolReply{"/tip": notFound, "/block": text(`{"current_height":9,"total_work":"77","block_hash":"x","transactions":[]}`)})
	status("an older node that answers neither", map[string]syncToolReply{"/tip": notFound, "/block": notFound})
	status("an older node whose second answer is no record", map[string]syncToolReply{"/tip": notFound, "/block": text(`nonsense`)})
	status("a refusal is not asked the older way", map[string]syncToolReply{"/tip": {Status: 500, Body: bytesOf("no")}, "/block": text(`{"current_height":9,"total_work":"77"}`)})
	status("another answer than done", map[string]syncToolReply{"/tip": {Status: 201, Body: bytesOf(`{"current_height":7,"total_work":"123"}`)}})
	status("a record that ends within the two megabytes read", map[string]syncToolReply{"/tip": {Status: 200, Repeat: " ", Times: 2<<20 - 40, Then: `{"current_height":7,"total_work":"123"}`}})
	status("a record that does not end within the two megabytes read", map[string]syncToolReply{"/tip": {Status: 200, Repeat: " ", Times: 2<<20 - 10, Then: `{"current_height":7,"total_work":"123"}`}})
	ask(askCase{Name: "nobody listens", Gone: true, Ask: "status"})

	hashOf := func(name string, height int64, replies map[string]syncToolReply) {
		ask(askCase{Name: name, Replies: replies, Ask: "hash", Height: height})
	}
	blocksText := func(from, to int64) string {
		var list []string
		for height := from; height <= to; height++ {
			list = append(list, chain[height].Block)
		}
		return "[" + strings.Join(list, ",") + "]"
	}
	hashOf("the small answer", 5, map[string]syncToolReply{"/blockhash?height=5": text(`{"height":5,"hash":"` + chain[5].Hash + `"}`)})
	hashOf("any text is taken as it is", 5, map[string]syncToolReply{"/blockhash?height=5": text(`{"hash":"anything at all"}`)})
	hashOf("the name in capitals, and more after the record", 5, map[string]syncToolReply{"/blockhash?height=5": text(`{"HASH":"abc"}{"hash":"def"}`)})
	hashOf("an empty identifier is no answer", 5, map[string]syncToolReply{"/blockhash?height=5": text(`{"hash":""}`)})
	hashOf("no identifier is no answer", 5, map[string]syncToolReply{"/blockhash?height=5": text(`{"height":5}`)})
	hashOf("no record is no answer", 5, map[string]syncToolReply{"/blockhash?height=5": text(`null`)})
	hashOf("nonsense is no answer", 5, map[string]syncToolReply{"/blockhash?height=5": text(`nonsense`)})
	hashOf("an identifier that is a number is no answer", 5, map[string]syncToolReply{"/blockhash?height=5": text(`{"hash":5}`)})
	hashOf("a refusal is no answer, and the older way is not tried", 5, map[string]syncToolReply{"/blockhash?height=5": {Status: 500, Body: bytesOf("no")}, "/blocks/batch?start=5": text(blocksText(5, 6))})
	hashOf("an older node: not found, then the block itself", 5, map[string]syncToolReply{"/blocks/batch?start=5": text(blocksText(5, 7))})
	hashOf("an older node that sends blocks from another height", 5, map[string]syncToolReply{"/blocks/batch?start=5": text(blocksText(6, 7))})
	hashOf("an older node that has no block there", 5, map[string]syncToolReply{"/blocks/batch?start=5": text(`[]`)})
	hashOf("an older node that does not answer the older way either", 5, map[string]syncToolReply{})
	hashOf("an older node whose blocks cannot be read", 5, map[string]syncToolReply{"/blocks/batch?start=5": text(`nonsense`)})
	hashOf("a height below nought", -3, map[string]syncToolReply{"/blockhash?height=-3": text(`{"hash":"abc"}`)})
	hashOf("a record that ends within the 4,096 bytes read", 5, map[string]syncToolReply{"/blockhash?height=5": {Status: 200, Repeat: " ", Times: 4096 - 14, Then: `{"hash":"abc"}`}})
	hashOf("a record that does not end within the 4,096 bytes read", 5, map[string]syncToolReply{"/blockhash?height=5": {Status: 200, Repeat: " ", Times: 4096 - 13, Then: `{"hash":"abc"}`}})
	ask(askCase{Name: "nobody listens", Gone: true, Ask: "hash", Height: 5})

	batchOf := func(name string, start int64, replies map[string]syncToolReply) {
		ask(askCase{Name: name, Replies: replies, Ask: "batch", Height: start})
	}
	batchOf("blocks", 5, map[string]syncToolReply{"/blocks/batch?start=5": text(blocksText(5, 9))})
	batchOf("no blocks from there on", 5, map[string]syncToolReply{"/blocks/batch?start=5": text(`[]`)})
	batchOf("no list at all", 5, map[string]syncToolReply{"/blocks/batch?start=5": text(`null`)})
	batchOf("nonsense", 5, map[string]syncToolReply{"/blocks/batch?start=5": text(`nonsense`)})
	batchOf("one block and not a list", 5, map[string]syncToolReply{"/blocks/batch?start=5": text(chain[5].Block)})
	batchOf("a refusal", 5, map[string]syncToolReply{"/blocks/batch?start=5": {Status: 500, Body: bytesOf(blocksText(5, 9))}})
	batchOf("not found", 5, map[string]syncToolReply{})
	batchOf("blocks, and more after the list", 5, map[string]syncToolReply{"/blocks/batch?start=5": text(blocksText(5, 6) + " and more")})
	many := make([]string, 0, 513)
	for i := 0; i < 513; i++ {
		many = append(many, chain[1+i%12].Block)
	}
	batchOf("513 blocks in one answer", 1, map[string]syncToolReply{"/blocks/batch?start=1": text("[" + strings.Join(many, ",") + "]")})
	batchOf("512 blocks in one answer", 1, map[string]syncToolReply{"/blocks/batch?start=1": text("[" + strings.Join(many[:512], ",") + "]")})
	batchOf("an answer of exactly the most that is read", 5, map[string]syncToolReply{"/blocks/batch?start=5": {Status: 200, Repeat: " ", Times: syncReplyLimitBytes - 2, Then: "[]"}})
	batchOf("an answer one byte over the most that is read", 5, map[string]syncToolReply{"/blocks/batch?start=5": {Status: 200, Repeat: " ", Times: syncReplyLimitBytes - 1, Then: "[]"}})
	ask(askCase{Name: "nobody listens", Gone: true, Ask: "batch", Height: 5})
	batchOf("an answer one byte over the most that is read, whose beginning is a whole answer", 5, map[string]syncToolReply{"/blocks/batch?start=5": {Status: 200, First: "[]", Repeat: " ", Times: syncReplyLimitBytes - 1}})
	ask(askCase{Name: "an address with a stroke after it", Slash: true, Ask: "status", Replies: map[string]syncToolReply{"/tip": text(`{"current_height":7,"total_work":"123"}`)}})
	ask(askCase{Name: "an address with a stroke after it", Slash: true, Ask: "hash", Height: 5, Replies: map[string]syncToolReply{"/blockhash?height=5": text(`{"hash":"abc"}`)}})
	ask(askCase{Name: "an address with a stroke after it", Slash: true, Ask: "batch", Height: 5, Replies: map[string]syncToolReply{"/blocks/batch?start=5": text(blocksText(5, 6))}})

	if len(operators) == 0 || len(tiers) == 0 || len(asks) == 0 || len(ancestors) == 0 {
		t.Fatal("the tool made no answers")
	}
	writeAnswerFile(t, "sync.json",
		"Whom a node catches up from, and how it asks: the nodes an owner names, the blocks a node sends in one answer, how much of its own chain a node may replace, the height a download began from, sources set aside and remembered, the nodes a pass may ask in their order, which of them is chosen, where two chains are found to part, the seeds that hold a block, and what a node makes of another node's answers over HTTP.",
		map[string]any{
			"reorg_limit":       Params.Economics.ReorgLimitBlocks,
			"chain":             chain,
			"named":             operators,
			"batches":           batches,
			"depths":            depths,
			"begins":            begins,
			"sources":           sourceEvents,
			"tiers":             tiers,
			"chosen":            chosen,
			"ancestors":         ancestors,
			"seeds_that_hold":   holds,
			"answers_over_http": asks,
		})
}
