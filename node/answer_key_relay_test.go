//go:build answerkey

package node

// THE ANSWER KEY: HOW A BLOCK TRAVELS, AND QUESTIONS DOWN A CONNECTION
//
// Like answer_key_test.go, this file is not part of the program and is built
// only when asked for by name. It writes down what this program says and
// does when a block is announced, asked for and handed over
// (block_relay.go), and when one node asks another about its chain down an
// open connection (chain_ask.go).
//
// Most of it is scripts: a run of events put to the program's own tables,
// with what the tables hold after each. A second writing of the program goes
// through the same events and must end each step in the same state.
//
// The program reads the clock. Where a script needs time to pass it moves
// the moments in the table back, which is the same thing seen from the
// table. One script waits in earnest, to see the program ask the next node
// by itself.
//
// To write the file:
//
//	CVN_ANSWER_KEY_DIR=FOLDER go test -tags answerkey -run 'TestWriteTheRelayAnswers$' -count=1 ./node/

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// relayToolBlock is the block a script calls by a number: its height and an
// identifier no real block has.
func relayToolBlock(number int) blockAnnouncement {
	return blockAnnouncement{Height: int64(1000 + number), Hash: fmt.Sprintf("%064x", number)}
}

// relayToolLines gives a script its connections by name. Each is a real
// connection on this machine; the far end counts the requests for blocks
// that come down it and keeps everything that comes.
type relayToolLines struct {
	t *testing.T
	sync.Mutex
	near     map[string]net.Conn
	far      map[string]net.Conn
	names    map[net.Conn]string
	requests map[string]int
	frames   map[string][]string
}

func newRelayToolLines(t *testing.T) *relayToolLines {
	return &relayToolLines{t: t, near: map[string]net.Conn{}, far: map[string]net.Conn{}, names: map[net.Conn]string{}, requests: map[string]int{}, frames: map[string][]string{}}
}

func (lines *relayToolLines) line(name string) net.Conn {
	lines.Lock()
	if conn, open := lines.near[name]; open {
		lines.Unlock()
		return conn
	}
	lines.Unlock()
	near, far := connectedPair(lines.t)
	lines.Lock()
	lines.near[name], lines.far[name], lines.names[near] = near, far, name
	lines.Unlock()
	go func() {
		for {
			_ = far.SetReadDeadline(time.Now().Add(2 * time.Minute))
			payload, _, err := readFrame(far)
			if err != nil {
				return
			}
			lines.Lock()
			if strings.HasPrefix(string(payload), "BLOCK_REQUEST:") {
				lines.requests[name]++
			}
			lines.frames[name] = append(lines.frames[name], string(payload))
			lines.Unlock()
		}
	}()
	return near
}

func (lines *relayToolLines) nameOf(conn net.Conn) string {
	lines.Lock()
	defer lines.Unlock()
	return lines.names[conn]
}

func (lines *relayToolLines) requestsSoFar() map[string]int {
	lines.Lock()
	defer lines.Unlock()
	counts := make(map[string]int, len(lines.requests))
	for name, count := range lines.requests {
		counts[name] = count
	}
	return counts
}

// takeFrames gives what came down a line since it was last asked.
func (lines *relayToolLines) takeFrames(name string) []string {
	lines.Lock()
	defer lines.Unlock()
	frames := lines.frames[name]
	lines.frames[name] = nil
	return frames
}

type relayToolEvent struct {
	Do      string `json:"do"`
	Line    string `json:"line,omitempty"`
	From    string `json:"from,omitempty"`
	Block   int    `json:"block,omitempty"`
	Address string `json:"address,omitempty"`
	Seconds int    `json:"seconds,omitempty"`
	Millis  int    `json:"millis,omitempty"`
	Source  string `json:"source,omitempty"`
	Host    string `json:"host,omitempty"`
	Held    bool   `json:"held,omitempty"`

	// What the program did and holds afterwards.
	Outcome   string         `json:"outcome,omitempty"`
	Followed  bool           `json:"followed,omitempty"`
	Arrived   bool           `json:"arrived,omitempty"`
	First     string         `json:"first,omitempty"`
	Waiting   []string       `json:"waiting,omitempty"`
	Heard     []string       `json:"heard,omitempty"`
	Again     []string       `json:"again,omitempty"`
	Following bool           `json:"following,omitempty"`
	Fetches   int            `json:"fetches,omitempty"`
	Gone      []int          `json:"gone,omitempty"`
	Requests  map[string]int `json:"requests,omitempty"`

	Order    []string `json:"order,omitempty"`
	Turns    []string `json:"turns,omitempty"`
	NoAnswer []string `json:"no_answer,omitempty"`
}

type relayToolScript struct {
	Name   string           `json:"name"`
	Seeds  []string         `json:"seeds,omitempty"`
	Events []relayToolEvent `json:"events"`
}

// runRelayScript puts a script's events to the table of announced blocks.
func runRelayScript(t *testing.T, script *relayToolScript, base int) {
	freshBlockRelay(t)
	standingReset()
	Params.SeedHosts = script.Seeds
	lines := newRelayToolLines(t)
	// Each event has a moment of its own, a little after the one before.
	// The machine's clock does not always tell two events apart, and where
	// two blocks were first asked for at the very same moment the program
	// lets go of whichever its table gives first, which is not the same
	// from run to run.
	began := time.Now()
	followedNow := func() map[int]bool {
		followed := map[int]bool{}
		for hash := range blockRelay.fetching {
			var number int
			fmt.Sscanf(hash, "%x", &number)
			followed[number-base] = true
		}
		return followed
	}
	for i := range script.Events {
		event := &script.Events[i]
		announced := relayToolBlock(base + event.Block)
		blockRelay.Lock()
		before := followedNow()
		fetchBefore := blockRelay.fetching[announced.Hash]
		followingBefore := fetchBefore != nil && fetchBefore.following
		blockRelay.Unlock()

		switch event.Do {
		case "announce":
			followAnnouncedBlock(lines.line(event.Line), event.From, announced)
			blockRelay.Lock()
			fetch := blockRelay.fetching[announced.Hash]
			switch {
			case fetch != nil && fetch != fetchBefore:
				event.Outcome = "ask now"
				fetch.began = began.Add(time.Duration(i) * time.Microsecond)
				fetch.lastAsked = fetch.began
			case fetch != nil && fetch.following && !followingBefore:
				event.Outcome = "ask later"
			default:
				event.Outcome = "nothing"
			}
			blockRelay.Unlock()
			if event.Outcome == "ask later" {
				// The program has started waiting to ask the next node. It
				// is given a moment to work out how long it will wait,
				// before a later event moves the moments in the table.
				time.Sleep(25 * time.Millisecond)
			}
		case "good":
			noteGoodBlockFrom(event.Address)
		case "age":
			back := time.Duration(event.Seconds) * time.Second
			blockRelay.Lock()
			for _, fetch := range blockRelay.fetching {
				fetch.began = fetch.began.Add(-back)
				fetch.lastAsked = fetch.lastAsked.Add(-back)
				if !fetch.arrived.IsZero() {
					fetch.arrived = fetch.arrived.Add(-back)
				}
			}
			blockRelay.Unlock()
		case "arrived":
			if _, asked := noteAnnouncedBlockArrived(announced.Hash); asked {
				event.Outcome = "was asked for"
				blockRelay.Lock()
				blockRelay.fetching[announced.Hash].arrived = began.Add(time.Duration(i) * time.Microsecond)
				blockRelay.Unlock()
			} else {
				event.Outcome = "was not asked for"
			}
		case "wait":
			time.Sleep(time.Duration(event.Millis) * time.Millisecond)
			event.Requests = lines.requestsSoFar()
		default:
			t.Fatalf("%s: no such event as %q", script.Name, event.Do)
		}

		blockRelay.Lock()
		after := followedNow()
		event.Fetches = len(blockRelay.fetching)
		for number := range before {
			if !after[number] {
				event.Gone = append(event.Gone, number)
			}
		}
		sort.Ints(event.Gone)
		if fetch := blockRelay.fetching[announced.Hash]; fetch != nil && event.Do != "age" && event.Do != "good" {
			event.Followed = true
			event.Arrived = !fetch.arrived.IsZero()
			event.First = fetch.first
			event.Following = fetch.following
			for _, waiting := range fetch.waiting {
				event.Waiting = append(event.Waiting, waiting.from+" on "+lines.nameOf(waiting.conn))
			}
			for from, conn := range fetch.heard {
				event.Heard = append(event.Heard, from+" on "+lines.nameOf(conn))
			}
			for from := range fetch.again {
				event.Again = append(event.Again, from)
			}
			sort.Strings(event.Heard)
			sort.Strings(event.Again)
		}
		blockRelay.Unlock()
	}
}

// runAsksScript puts a script's events to the table of nodes that may be
// asked down a connection.
func runAsksScript(t *testing.T, script *relayToolScript, held Block) {
	forgetWhoMayBeAsked(t)
	standingReset()
	Params.SeedHosts = script.Seeds
	lines := newRelayToolLines(t)
	seen := map[string]bool{}
	for i := range script.Events {
		event := &script.Events[i]
		switch event.Do {
		case "answers":
			noteConnectionAnswersQuestions(lines.line(event.Line))
		case "block":
			block := Block{Index: held.Index, Hash: fmt.Sprintf("%064x", 77)}
			if event.Held {
				block = held
			}
			noteBlockSender(lines.line(event.Line), event.Host, block)
			seen[wireSourceName(limitKey(event.Host))] = true
		case "good":
			noteGoodBlockFrom(event.Address)
		case "chosen":
			time.Sleep(3 * time.Millisecond)
			noteWireSourceChosen(event.Source)
			seen[event.Source] = true
		case "unanswered":
			noteWireUnanswered(event.Source)
			seen[event.Source] = true
		case "forget":
			forgetWireSource(event.Source)
		case "close":
			forgetWireConnection(lines.line(event.Line))
		default:
			t.Fatalf("%s: no such event as %q", script.Name, event.Do)
		}
		chainAsks.Lock()
		event.Order = append([]string{}, chainAsks.order...)
		chainAsks.Unlock()
		event.Turns = append([]string{}, wireSources()...)
		for source := range seen {
			if wireSourceGaveNoAnswer(source) {
				event.NoAnswer = append(event.NoAnswer, source)
			}
		}
		sort.Strings(event.NoAnswer)
	}
}

func TestWriteTheRelayAnswers(t *testing.T) {
	startTestChain(t, "devnet")
	Params.SeedHosts, Params.ExtraSyncURLs = nil, nil
	freshBlockRelay(t)
	asAPrivateNode(t, false)
	forgetWhoMayBeAsked(t)
	forgetTheLoopbackStranger()
	t.Cleanup(forgetTheLoopbackStranger)
	standingReset()
	t.Cleanup(standingReset)
	tip, _ := minedAfter(t, Params.GenesisTimestamp+100, 5, "this-node")
	backgroundWork.Wait()
	// The blocks just mined were passed on, and are kept ready for whoever
	// asks. They are let go, so that what is kept ready is what a case says.
	freshBlockRelay(t)
	bytesOf := func(text string) string { return hex.EncodeToString([]byte(text)) }
	// A character by its number, so that this file holds plain letters only.
	r := func(code int) string { return string(rune(code)) }
	slash := string(rune(92))

	// --- The figures ------------------------------------------------------
	limits := map[string]int64{
		"announce_blocks_over_bytes":      announceBlocksOverBytes,
		"block_fetch_patience_seconds":    int64(blockFetchPatience / time.Second),
		"recent_blocks_kept":              recentBlocksKept,
		"fresh_calls_per_message":         freshCallsPerMessage,
		"block_fetches_kept":              blockFetchesKept,
		"block_fetches_per_address":       blockFetchesPerAddress,
		"block_announcers_kept":           blockAnnouncersKept,
		"block_fetch_kept_seconds":        int64(blockFetchKept / time.Second),
		"missing_parent_reach":            missingParentReach,
		"missing_parent_walk":             missingParentWalk,
		"children_kept_per_parent":        childrenKeptPerParent,
		"children_kept_in_all":            childrenKeptInAll,
		"max_subscribers":                 relayMaxSubscribers,
		"wire_sources_kept":               wireSourcesKept,
		"wire_answer_wait_seconds":        int64(wireAnswerWait / time.Second),
		"wire_blocks_answer_bytes":        wireBlocksAnswerBytes,
		"wire_question_bytes":             wireQuestionBytes,
		"wire_blocks_at_once":             wireBlocksAtOnce,
		"wire_blocks_every_milliseconds":  int64(wireBlocksEvery / time.Millisecond),
		"sync_batch_max_blocks":           syncBatchMaxBlocks,
		"sync_batch_timeout_seconds":      int64(syncBatchTimeout / time.Second),
		"fresh_call_feature_wait_seconds": int64(freshCallFeatureWait / time.Second),
	}
	words := map[string]string{
		"feature_announce": relayFeatureAnnounce,
		"feature_ask":      relayFeatureAsk,
		"features_said":    relayFeaturesSaid,
		"wire_prefix":      wireSourcePrefix,
		"busy":             wireBusy,
		"lost":             wireLost,
	}

	// --- A block's height and identifier in a few words --------------------
	type written struct {
		Height int64  `json:"height"`
		Hash   string `json:"hash"`
		Text   string `json:"text"`
	}
	var announcementsWritten []written
	for _, one := range []blockAnnouncement{
		{Height: 1, Hash: strings.Repeat("a", 64)},
		{Height: 0, Hash: ""},
		{Height: -5, Hash: "x"},
		{Height: 9223372036854775807, Hash: strings.Repeat("0", 64)},
		{Height: 7, Hash: "a \"quoted\" <b> & c" + slash + "d\n\t" + r(0xe9) + r(0x2028) + "\x01\x7f"},
	} {
		text, _ := json.Marshal(one)
		announcementsWritten = append(announcementsWritten, written{one.Height, bytesOf(one.Hash), string(text)})
	}
	type read struct {
		Body        string `json:"body"`
		Read        bool   `json:"read"`
		Height      int64  `json:"height"`
		Hash        string `json:"hash"`
		AsAnnounced bool   `json:"taken_as_an_announcement"`
		AsARequest  bool   `json:"taken_as_a_request"`
	}
	var announcementsRead []read
	good := strings.Repeat("ab", 32)
	for _, body := range []string{
		`{"height":5,"hash":"` + good + `"}`,
		` {"hash":"` + good + `","height":5} `,
		`{"HEIGHT":5,"Hash":"` + good + `"}`,
		`{"height":5,"hash":"` + good + `","more":[1,2,{"a":null}]}`,
		`{"height":5,"height":6,"hash":"` + good + `"}`,
		`{"height":0,"hash":"` + good + `"}`,
		`{"height":-1,"hash":"` + good + `"}`,
		`{"height":5,"hash":"` + strings.ToUpper(good) + `"}`,
		`{"height":5,"hash":"` + good[:63] + `"}`,
		`{"height":5,"hash":"` + good + `0"}`,
		`{"height":5,"hash":"` + good[:63] + `g"}`,
		`{"height":5}`,
		`{"hash":"` + good + `"}`,
		`{}`,
		`null`,
		`[]`,
		`5`,
		`"` + good + `"`,
		``,
		`{"height":5,"hash":"` + good + `"} x`,
		`{"height":5,"hash":"` + good + `"}{}`,
		`{"height":"5","hash":"` + good + `"}`,
		`{"height":5.0,"hash":"` + good + `"}`,
		`{"height":5e0,"hash":"` + good + `"}`,
		`{"height":9223372036854775808,"hash":"` + good + `"}`,
		`{"height":null,"hash":null}`,
		`{"height":5,"hash":5}`,
		`{"height":5,"hash":"` + slash + `u0061` + good[1:] + `"}`,
		`{"height":5,"hash":"` + good + `",}`,
		"{\"height\":5,\"hash\":\"" + good[:62] + "\xff\xfe\"}",
	} {
		var announced blockAnnouncement
		err := json.Unmarshal([]byte(body), &announced)
		announcementsRead = append(announcementsRead, read{
			Body: bytesOf(body), Read: err == nil, Height: announced.Height, Hash: bytesOf(announced.Hash),
			AsAnnounced: err == nil && announced.Height > 0 && isLowerHex(announced.Hash, 64),
			AsARequest:  err == nil && isLowerHex(announced.Hash, 64),
		})
	}

	// --- What a node says it understands, and blank space ------------------
	type feature struct {
		Message       string `json:"message"`
		SaysAsk       bool   `json:"says_ask"`
		HoldsAnnounce bool   `json:"holds_announce"`
		Trimmed       string `json:"trimmed"`
	}
	var features []feature
	for _, message := range []string{
		"RELAY_FEATURES:announce,ask", "RELAY_FEATURES:announce", "RELAY_FEATURES:ask", "RELAY_FEATURES:",
		"RELAY_FEATURES: ask , announce ", "RELAY_FEATURES:asking,unannounced", "RELAY_FEATURES:mask", "RELAY_FEATURES:ASK,ANNOUNCE",
		"RELAY_FEATURES:ask;announce", "RELAY_FEATURES:,ask,", "RELAY_FEATURES:a,s,k", "ask", "RELAY_FEATURES:RELAY_FEATURES:ask",
		"RELAY_FEATURES:\task\n", "RELAY_FEATURES:" + r(0xa0) + "ask" + r(0x3000) + ",x", "RELAY_FEATURES:ask\xff", "  PEER_PING:x \r\n",
		r(0x2028) + r(0x85) + "x" + r(0xa0) + r(0x1680),
		" \xff x \xff ", "x\xa0", "\xc2", "\x1cx\x1f", "", " \t\n\v\f\r ", r(0x200b) + "x" + r(0x200b), r(0xfeff) + "x" + r(0xfeff),
		r(0x2000) + r(0x200a) + r(0x2029) + r(0x202f) + r(0x205f) + "x" + r(0x180e) + r(0x2060),
	} {
		features = append(features, feature{
			Message: bytesOf(message), SaysAsk: saysFeature(message, relayFeatureAsk),
			HoldsAnnounce: strings.Contains(message, relayFeatureAnnounce), Trimmed: bytesOf(strings.TrimSpace(message)),
		})
	}

	// --- The names of sources ----------------------------------------------
	type sourceName struct {
		Host      string `json:"host"`
		Name      string `json:"name"`
		HostAgain string `json:"host_again"`
		Is        bool   `json:"is_a_wire_source"`
	}
	var sourceNames []sourceName
	for _, host := range []string{"203.0.113.9", "2001:db8::1", "2001:db8:1:2::", "", "[2001:db8::1]", "node.example", "wire://x", "http://203.0.113.9:8090"} {
		name := wireSourceName(host)
		sourceNames = append(sourceNames, sourceName{host, name, wireSourceHost(name), isWireSource(name)})
	}
	for _, name := range []string{"http://203.0.113.9:8090", "wire://[[a]]b]", "wire://", "WIRE://x", "]wire://[x"} {
		sourceNames = append(sourceNames, sourceName{"", name, wireSourceHost(name), isWireSource(name)})
	}

	// --- The chain the questions are about ---------------------------------
	type chainBlock struct {
		Height int64  `json:"height"`
		Block  string `json:"block"`
		Work   string `json:"work_through"`
	}
	var chain []chainBlock
	for height := int64(0); height <= tip.Index; height++ {
		encoded, err := json.Marshal(GetBlockByHeightFromDB(height))
		if err != nil {
			t.Fatal(err)
		}
		chain = append(chain, chainBlock{height, string(encoded), chainWorkThrough(height).String()})
	}

	// --- Questions about the chain ------------------------------------------
	near, far := connectedPair(t)
	answerOn := func(within time.Duration) string {
		_ = far.SetReadDeadline(time.Now().Add(within))
		payload, _, err := readFrame(far)
		if err != nil {
			return ""
		}
		return string(payload)
	}
	type question struct {
		Body     string `json:"body"`
		Changing bool   `json:"changing"`
		Answer   string `json:"answer"`
	}
	var questions []question
	ask := func(body string, changing bool) {
		if changing {
			atomic.StoreInt32(&IsSyncingActive, 1)
		}
		answerChainQuestion(near, body)
		atomic.StoreInt32(&IsSyncingActive, 0)
		questions = append(questions, question{bytesOf(body), changing, answerOn(250 * time.Millisecond)})
	}
	for _, body := range []string{
		"1:tip", "2:hash:0", "3:hash:3", "4:hash:5", "5:hash:6", "6:hash:-1", "7:hash:", "8:hash", "9:blocks:0", "10:blocks:4",
		"11:blocks:5", "12:blocks:6", "13:blocks:-3", "14:blocks", "15:tip:99", "16:tip:", "17:TIP", "18:hash:+3", "19:hash:03",
		"20:hash: 3", "21:hash:3 ", "22:hash:3:4", "23:hash:9223372036854775807", "24:hash:9223372036854775808", "25:blocks:9223372036854775807",
		"0:tip", "00000000000000000026:tip", "000000000000000000027:tip", "18446744073709551615:tip", "18446744073709551616:tip",
		"+28:tip", "-29:tip", " 30:tip", "31 :tip", ":tip", "tip", "", "32", "32:", "33:nothing", "34:hash:1e0", "35:hash:0x1", "36:hash:1_0",
		"37:tip" + strings.Repeat(" ", 57), "38:tip" + strings.Repeat(" ", 59), "39:blocks:" + strings.Repeat("0", 53) + "4", "40:blocks:" + strings.Repeat("0", 54) + "4",
		"41:hash:" + r(0x663), "42:\xfftip", "43:hash:-0", "44:blocks:+0",
	} {
		ask(body, false)
	}
	for _, body := range []string{"50:tip", "51:hash:3", "52:blocks:0", "53:hash:99", "54:hash:-1"} {
		ask(body, true)
	}

	// --- A block asked for by its identifier --------------------------------
	type request struct {
		Body     string `json:"body"`
		Changing bool   `json:"changing"`
		Handed   bool   `json:"handed_over"`
		Sent     string `json:"sent"`
	}
	kept := blockAnnouncement{Height: 3, Hash: strings.Repeat("c", 64)}
	keptPayload := "BLOCK_BROADCAST:{\"kept\":\"as it was passed on\"}"
	rememberBlockPassedOn(kept.Hash, keptPayload)
	var requests []request
	wantBlock := func(body string, changing bool) {
		if changing {
			atomic.StoreInt32(&IsSyncingActive, 1)
		}
		handed := handleBlockRequest(near, body)
		atomic.StoreInt32(&IsSyncingActive, 0)
		requests = append(requests, request{bytesOf(body), changing, handed, answerOn(250 * time.Millisecond)})
	}
	own := func(height int64) string { return GetBlockByHeightFromDB(height).Hash }
	form := func(height int64, hash string) string {
		return fmt.Sprintf(`{"height":%d,"hash":"%s"}`, height, hash)
	}
	for _, body := range []string{
		form(3, kept.Hash), form(99, kept.Hash), form(0, kept.Hash), form(5, own(5)), form(4, own(4)), form(1, own(1)), form(0, own(0)),
		form(4, own(5)), form(6, own(5)), form(-1, own(5)), form(5, strings.Repeat("d", 64)), form(5, strings.ToUpper(own(5))),
		`{"hash":"` + own(5) + `"}`, `{"height":5}`, `null`, `x`, form(5, own(5)) + " ", `{"HEIGHT":5,"HASH":"` + own(5) + `"}`,
	} {
		wantBlock(body, false)
	}
	wantBlock(form(5, own(5)), true)
	wantBlock(form(3, kept.Hash), true)

	type have struct {
		Height int64  `json:"height"`
		Hash   string `json:"hash"`
		Held   bool   `json:"held"`
	}
	var haves []have
	for _, one := range []blockAnnouncement{
		{5, own(5)}, {4, own(5)}, {3, kept.Hash}, {77, kept.Hash}, {5, strings.Repeat("d", 64)}, {99, ""}, {-1, ""}, {0, own(0)}, {6, own(5)},
	} {
		haves = append(haves, have{one.Height, one.Hash, haveBlock(one)})
	}
	announceTipDown(near)
	tipAnnouncement := answerOn(250 * time.Millisecond)

	// --- What a node holds of blocks that were announced --------------------
	var relayScripts []relayToolScript
	script := func(name string, events ...relayToolEvent) {
		relayScripts = append(relayScripts, relayToolScript{Name: name, Events: events})
	}
	announce := func(line, from string, block int) relayToolEvent {
		return relayToolEvent{Do: "announce", Line: line, From: from, Block: block}
	}
	age := func(seconds int) relayToolEvent { return relayToolEvent{Do: "age", Seconds: seconds} }
	arrived := func(block int) relayToolEvent { return relayToolEvent{Do: "arrived", Block: block} }
	goodRecord := func(address string) relayToolEvent { return relayToolEvent{Do: "good", Address: address} }
	address := func(n int) string { return fmt.Sprintf("10.%d.%d.%d", n/65536, n/256%256, n%256) }

	script("one block, announced by several",
		announce("A", "10.0.0.1", 1), announce("A", "10.0.0.1", 1), announce("B", "10.0.0.2", 1), announce("C", "10.0.0.3", 1),
		announce("B", "10.0.0.2", 1), announce("D", "10.0.0.2", 1), announce("E", "10.0.0.2", 1), announce("F", "10.0.0.1", 1),
		announce("G", "10.0.0.1", 1), arrived(1), announce("H", "10.0.0.9", 1), arrived(1), arrived(2), age(31), announce("H", "10.0.0.9", 1),
		announce("A", "10.0.0.1", 3))

	var many []relayToolEvent
	many = append(many, announce("A", address(1), 1))
	for n := 2; n <= 19; n++ {
		many = append(many, announce("A", address(n), 1))
	}
	many = append(many, goodRecord(address(40)), announce("A", address(40), 1), goodRecord(address(5)), announce("B", address(5), 1),
		announce("C", address(5), 1), goodRecord(address(41)), announce("A", address(41), 1), announce("B", address(18), 1), announce("B", address(19), 1),
		announce("B", address(41), 1), announce("C", address(41), 1))
	script("more nodes announce a block than are remembered for it", many...)

	script("a block asked for long ago",
		announce("A", "10.0.0.1", 1), announce("B", "10.0.0.2", 1), age(29), announce("C", "10.0.0.3", 1), age(2), announce("D", "10.0.0.4", 1),
		announce("E", "10.0.0.5", 1), arrived(1), age(31), announce("F", "10.0.0.6", 1), announce("A", "10.0.0.1", 2), announce("F", "10.0.0.6", 1))

	var share []relayToolEvent
	for n := 1; n <= 9; n++ {
		share = append(share, announce("A", "10.0.0.1", n))
	}
	share = append(share, arrived(3), announce("A", "10.0.0.1", 10), announce("A", "10.0.0.1", 11), age(31), announce("A", "10.0.0.1", 12),
		announce("B", "2001:db8::1", 13), announce("B", "2001:db8::2", 14))
	script("one address may begin eight", share...)

	var full []relayToolEvent
	for a := 1; a <= 32; a++ {
		for b := 0; b < 8; b++ {
			full = append(full, announce("A", address(a), a*10+b))
		}
	}
	full = append(full, announce("A", address(1), 1000), announce("B", address(100), 1001), announce("B", address(100), 1002),
		announce("B", address(101), 1003), arrived(55), arrived(77), announce("B", address(102), 1004), announce("B", address(103), 1005),
		announce("B", address(104), 1006), announce("B", address(2), 1007), announce("B", address(100), 1008), announce("B", address(100), 1009))
	script("a table filled by thirty-two addresses with eight blocks each", full...)

	var ones []relayToolEvent
	for a := 1; a <= 256; a++ {
		ones = append(ones, announce("A", address(a), a))
	}
	ones = append(ones, announce("B", address(300), 1000), announce("B", address(7), 1001), arrived(100), announce("B", address(300), 1002),
		announce("B", address(301), 1003))
	script("a table filled by addresses with one block each", ones...)

	var twos []relayToolEvent
	for a := 1; a <= 128; a++ {
		twos = append(twos, announce("A", address(a), a*2), announce("A", address(a), a*2+1))
	}
	twos = append(twos, announce("B", address(300), 1000), announce("B", address(300), 1001), announce("B", address(300), 1002),
		announce("B", address(5), 1003), announce("B", address(301), 1004))
	script("a table filled by addresses with two blocks each", twos...)

	script("a seed is asked before the others",
		announce("A", "10.0.0.1", 1), announce("B", "10.0.0.2", 1), announce("C", "198.51.100.7", 1), announce("D", "2001:db8:5::", 1),
		announce("E", "2001:db8:6::", 1), announce("F", "198.51.100.8", 1))
	relayScripts[len(relayScripts)-1].Seeds = []string{"198.51.100.7", "2001:db8:5::1"}

	script("the next node is asked when the first does not deliver",
		announce("A", "10.0.0.1", 1), announce("B", "10.0.0.2", 1), announce("C", "10.0.0.3", 1),
		relayToolEvent{Do: "wait", Millis: 4600, Block: 1}, relayToolEvent{Do: "wait", Millis: 4000, Block: 1},
		arrived(1), relayToolEvent{Do: "wait", Millis: 4600, Block: 1})

	for i := range relayScripts {
		runRelayScript(t, &relayScripts[i], (i+1)*100000)
	}
	freshBlockRelay(t)

	// --- Which connections a block goes down --------------------------------
	type openLine struct {
		Name      string `json:"name"`
		Kind      string `json:"kind"`
		Host      string `json:"host"`
		Identity  string `json:"identity,omitempty"`
		Announces bool   `json:"announces,omitempty"`
	}
	type openCase struct {
		Name         string     `json:"name"`
		Payload      string     `json:"payload"`
		Announcement string     `json:"announcement"`
		Refused      []string   `json:"refused"`
		Lines        []openLine `json:"lines"`
		Reached      []string   `json:"reached"`
		// What each node got: one entry for each address and name, with what
		// came down its connections, sorted. Which of two connections with
		// one node carries a message is not the same from run to run.
		ByNode map[string][]string `json:"by_node"`
	}
	var openCases []openCase
	sendOver := func(name, payload, announcement string, refused []string, lines ...openLine) {
		freshBlockRelay(t)
		standingReset()
		ends := newRelayToolLines(t)
		for _, line := range lines {
			conn := ends.line(line.Name)
			if line.Kind == "uplink" {
				registerUplinkConnection(conn, line.Host)
			} else {
				registerRelaySubscriber(conn, line.Host)
			}
			noteRelayIdentity(conn, line.Identity)
			if line.Announces {
				noteConnectionAnnounces(conn)
			}
		}
		for _, host := range refused {
			banPeer(host, "for the answer key")
		}
		reached := sendOverOpenConnections(payload, announcement)
		backgroundWork.Wait()
		time.Sleep(150 * time.Millisecond)
		result := openCase{Name: name, Payload: payload, Announcement: announcement, Refused: append([]string{}, refused...), Lines: lines, ByNode: map[string][]string{}}
		for host := range reached {
			result.Reached = append(result.Reached, host)
		}
		sort.Strings(result.Reached)
		for _, line := range lines {
			got := "nothing"
			for _, frame := range ends.takeFrames(line.Name) {
				switch frame {
				case payload:
					got = "the payload"
				case announcement:
					got = "the announcement"
				default:
					got = "something else"
				}
			}
			node := line.Host + "|" + line.Identity
			if line.Identity == "" || len(line.Identity) > 64 {
				node = line.Name
			}
			result.ByNode[node] = append(result.ByNode[node], got)
		}
		for node := range result.ByNode {
			sort.Strings(result.ByNode[node])
		}
		openCases = append(openCases, result)
	}
	block, short := "BLOCK_BROADCAST:{\"a\":\"block\"}", "BLOCK_ANNOUNCE:{\"height\":9,\"hash\":\"x\"}"
	sendOver("a small block goes whole to everybody", block, "", nil,
		openLine{Name: "A", Kind: "subscriber", Host: "10.0.0.1", Announces: true},
		openLine{Name: "B", Kind: "uplink", Host: "10.0.0.2"},
		openLine{Name: "C", Kind: "subscriber", Host: "10.0.0.3", Identity: "n3"})
	sendOver("a large block is announced to those that understand", block, short, nil,
		openLine{Name: "A", Kind: "subscriber", Host: "10.0.0.1", Announces: true},
		openLine{Name: "B", Kind: "uplink", Host: "10.0.0.2"},
		openLine{Name: "C", Kind: "uplink", Host: "10.0.0.3", Identity: "n3", Announces: true},
		openLine{Name: "D", Kind: "subscriber", Host: "10.0.0.4", Identity: "n4"})
	sendOver("two connections with one node carry it once", block, short, nil,
		openLine{Name: "A", Kind: "subscriber", Host: "10.0.0.1", Identity: "same", Announces: true},
		openLine{Name: "B", Kind: "uplink", Host: "10.0.0.1", Identity: "same", Announces: true},
		openLine{Name: "C", Kind: "subscriber", Host: "10.0.0.1", Identity: "other"},
		openLine{Name: "D", Kind: "uplink", Host: "10.0.0.2", Identity: "same"},
		openLine{Name: "E", Kind: "subscriber", Host: "10.0.0.5"},
		openLine{Name: "F", Kind: "uplink", Host: "10.0.0.5"},
		openLine{Name: "G", Kind: "subscriber", Host: "10.0.0.6", Identity: strings.Repeat("n", 64)},
		openLine{Name: "H", Kind: "uplink", Host: "10.0.0.6", Identity: strings.Repeat("n", 64)},
		openLine{Name: "I", Kind: "subscriber", Host: "10.0.0.7", Identity: strings.Repeat("n", 65)},
		openLine{Name: "J", Kind: "uplink", Host: "10.0.0.7", Identity: strings.Repeat("n", 65)})
	sendOver("nothing goes to an address that is shut out", block, short, []string{"10.0.0.2", "2001:db8:9::5"},
		openLine{Name: "A", Kind: "subscriber", Host: "10.0.0.1"},
		openLine{Name: "B", Kind: "uplink", Host: "10.0.0.2", Announces: true},
		openLine{Name: "C", Kind: "subscriber", Host: "2001:db8:9::77", Identity: "v6"},
		openLine{Name: "D", Kind: "subscriber", Host: "2001:db8:a::77"})
	sendOver("a transfer has no announcement", "TX_BROADCAST:{}", "", nil,
		openLine{Name: "A", Kind: "subscriber", Host: "10.0.0.1", Announces: true},
		openLine{Name: "B", Kind: "uplink", Host: "10.0.0.2", Announces: true})
	freshBlockRelay(t)
	standingReset()

	// --- Who may be asked down a connection ---------------------------------
	var asksScripts []relayToolScript
	asksScript := func(name string, seeds []string, events ...relayToolEvent) {
		asksScripts = append(asksScripts, relayToolScript{Name: name, Seeds: seeds, Events: events})
	}
	answers := func(line string) relayToolEvent { return relayToolEvent{Do: "answers", Line: line} }
	sends := func(line, host string) relayToolEvent { return relayToolEvent{Do: "block", Line: line, Host: host} }
	sendsHeld := func(line, host string) relayToolEvent {
		return relayToolEvent{Do: "block", Line: line, Host: host, Held: true}
	}
	chosen := func(source string) relayToolEvent { return relayToolEvent{Do: "chosen", Source: source} }
	silent := func(source string) relayToolEvent { return relayToolEvent{Do: "unanswered", Source: source} }
	closed := func(line string) relayToolEvent { return relayToolEvent{Do: "close", Line: line} }
	asksScript("a node that sends a block this node does not hold may be asked", []string{"198.51.100.7"},
		sends("A", "10.0.0.1"), answers("A"), sendsHeld("A", "10.0.0.1"), sends("A", "10.0.0.1"), sends("A", ""),
		answers("S"), sends("S", "198.51.100.7"), answers("B"), sends("B", "2001:db8:1:2:3:4:5:6"), answers("C"), sends("C", "2001:db8:1:2::9"),
		sends("A", "10.0.0.1"), closed("C"), closed("A"), sends("A", "10.0.0.1"))
	var turns []relayToolEvent
	for n := 1; n <= 4; n++ {
		line := fmt.Sprintf("L%d", n)
		turns = append(turns, answers(line), sends(line, address(n)))
	}
	turns = append(turns, chosen("wire://10.0.0.2"), chosen("wire://10.0.0.4"), silent("wire://10.0.0.4"), silent("http://203.0.113.1:8090"),
		chosen("wire://10.0.0.9"), goodRecord("10.0.0.3"), chosen("wire://10.0.0.2"), silent("wire://10.0.0.2"), chosen("wire://10.0.0.4"),
		goodRecord("10.0.0.4"), relayToolEvent{Do: "forget", Source: "wire://10.0.0.3"}, sends("L3", address(3)), chosen("wire://10.0.0.1"),
		chosen("wire://10.0.0.3"))
	asksScript("nodes asked down a connection take turns", nil, turns...)
	var crowd []relayToolEvent
	for n := 1; n <= 8; n++ {
		line := fmt.Sprintf("L%d", n)
		crowd = append(crowd, answers(line), sends(line, address(n)))
	}
	crowd = append(crowd, answers("L9"), sends("L9", address(9)), goodRecord(address(3)), goodRecord(address(2)), answers("L10"), sends("L10", address(10)),
		sends("L3", address(3)))
	for n := 4; n <= 10; n++ {
		crowd = append(crowd, goodRecord(address(n)))
	}
	crowd = append(crowd, answers("L11"), sends("L11", address(11)), goodRecord(address(12)), answers("L12"), sends("L12", address(12)),
		sends("L2", address(2)), answers("L13"), sends("L13", address(13)))
	asksScript("only so many are remembered, and one that delivered a block is not put out by one that did not", nil, crowd...)
	for i := range asksScripts {
		runAsksScript(t, &asksScripts[i], GetBlockByHeightFromDB(2))
	}
	forgetWhoMayBeAsked(t)
	standingReset()
	Params.SeedHosts = nil

	// --- What is made of an answer ------------------------------------------
	// The far end answers every question with what the case says. A reader
	// stands on the near end as on any connection, and hands answers on.
	sourceNear, sourceFar := connectedPair(t)
	otherNear, otherFar := connectedPair(t)
	go serveInboundConnection(sourceNear, false)
	go serveInboundConnection(otherNear, false)
	const source = "wire://10.9.9.9"
	var reply atomic.Value
	reply.Store("")
	go func() {
		for {
			_ = sourceFar.SetReadDeadline(time.Now().Add(2 * time.Minute))
			payload, _, err := readFrame(sourceFar)
			if err != nil {
				return
			}
			parts := strings.SplitN(strings.TrimPrefix(string(payload), "CHAIN_ASK:"), ":", 2)
			text := reply.Load().(string)
			switch {
			case len(parts) != 2 || text == "":
			case strings.HasPrefix(text, "raw:"):
				writeFrame(sourceFar, "CHAIN_ANSWER:"+strings.ReplaceAll(strings.TrimPrefix(text, "raw:"), "%N", parts[0]))
			case strings.HasPrefix(text, "other:"):
				writeFrame(otherFar, "CHAIN_ANSWER:"+parts[0]+":"+strings.TrimPrefix(text, "other:"))
			default:
				writeFrame(sourceFar, "CHAIN_ANSWER:"+parts[0]+":"+text)
			}
		}
	}()
	go io.Copy(io.Discard, otherFar)
	known := func() bool {
		chainAsks.Lock()
		defer chainAsks.Unlock()
		return chainAsks.sources[source] != nil
	}
	// Each case starts from the far end being a source nothing is held
	// against, and waits a moment so that the allowance of messages this
	// machine's own address has is never used up.
	asSource := func() {
		time.Sleep(70 * time.Millisecond)
		chainAsks.Lock()
		chainAsks.answers[sourceNear] = true
		if chainAsks.sources[source] == nil {
			chainAsks.order = append(chainAsks.order, source)
		}
		chainAsks.sources[source] = sourceNear
		chainAsks.unanswered = make(map[string]bool)
		chainAsks.Unlock()
	}
	type status struct {
		Answer string `json:"answer"`
		Height int64  `json:"height"`
		Work   string `json:"work"`
		Known  bool   `json:"still_known"`
	}
	var statuses []status
	for _, text := range []string{
		`{"current_height":7,"block_hash":"x","total_work":"12345"}`,
		`{"total_work":"1","current_height":0}`,
		`{"current_height":7,"total_work":"0"}`,
		`{"current_height":7,"total_work":"-5"}`,
		`{"current_height":7,"total_work":"+5"}`,
		`{"current_height":7,"total_work":"007"}`,
		`{"current_height":7,"total_work":" 7"}`,
		`{"current_height":7,"total_work":"7 "}`,
		`{"current_height":7,"total_work":"1_000"}`,
		`{"current_height":7,"total_work":"0x10"}`,
		`{"current_height":7,"total_work":"1e3"}`,
		`{"current_height":7,"total_work":""}`,
		`{"current_height":7,"total_work":"+"}`,
		`{"current_height":7,"total_work":"-0"}`,
		`{"current_height":7,"total_work":"+0"}`,
		`{"current_height":7,"total_work":"++5"}`,
		`{"current_height":7,"total_work":"` + strings.Repeat("9", 80) + `"}`,
		`{"current_height":7,"total_work":"` + strings.Repeat("9", 81) + `"}`,
		`{"current_height":7,"total_work":"+` + strings.Repeat("9", 79) + `"}`,
		`{"current_height":7,"total_work":12345}`,
		`{"current_height":"7","total_work":"5"}`,
		`{"current_height":-3,"total_work":"5"}`,
		`{"CURRENT_HEIGHT":7,"Total_Work":"5"}`,
		`{"current_height":7}`,
		`{}`,
		`null`,
		`[]`,
		`not json`,
		`{"current_height":7,"total_work":"5"} `,
		`{"current_height":7,"total_work":"5","pad":"` + strings.Repeat("x", 4096-45) + `"}`,
		`{"current_height":7,"total_work":"5","pad":"` + strings.Repeat("x", 4096-44) + `"}`,
		"busy", "lost", "none",
	} {
		asSource()
		reply.Store(text)
		height, work := wireChainStatus(source)
		figure := ""
		if work != nil {
			figure = work.String()
		}
		statuses = append(statuses, status{bytesOf(text), height, figure, known()})
	}
	type hashAnswer struct {
		Answer   string `json:"answer"`
		Hash     string `json:"hash"`
		Answered bool   `json:"answered"`
		Noted    bool   `json:"noted_as_no_answer"`
	}
	var hashAnswers []hashAnswer
	for _, text := range []string{good, "none", "busy", "lost", strings.ToUpper(good), good[:63], good + "0", "None", " none", "raw:%N:", good + "\n"} {
		asSource()
		reply.Store(text)
		hash, answered := wireBlockHash(source, 3)
		hashAnswers = append(hashAnswers, hashAnswer{bytesOf(text), hash, answered, wireSourceGaveNoAnswer(source)})
	}
	type batchAnswer struct {
		Answer   string `json:"answer"`
		Blocks   int    `json:"blocks"`
		Answered bool   `json:"answered"`
		Noted    bool   `json:"noted_as_no_answer"`
	}
	var batchAnswers []batchAnswer
	for _, text := range []string{"[" + chain[1].Block + "," + chain[2].Block + "]", "[]", "null", "busy", "lost", "[" + chain[1].Block, "{}", "[null]", "x"} {
		asSource()
		reply.Store(text)
		batch, answered := wireBlockBatch(source, 1)
		batchAnswers = append(batchAnswers, batchAnswer{bytesOf(text), len(batch), answered, wireSourceGaveNoAnswer(source)})
	}
	type delivered struct {
		Sent     string `json:"sent"`
		Answer   string `json:"answer"`
		Answered bool   `json:"answered"`
	}
	var deliveries []delivered
	for _, text := range []string{
		"raw:%N:ok", "raw:0%N:ok", "raw:+%N:ok", "raw: %N:ok", "raw:%N :ok", "raw:%N", "raw::%N:ok", "raw:%N:", "raw:%N::", "raw:%N:a:b:c",
		"raw:00000000000000000%N:ok", "raw:000000000000000000000000%N:ok", "raw:999999:ok", "raw:%N.0:ok", "other:from another connection", "raw:%N:\xff\xfe",
	} {
		asSource()
		reply.Store(text)
		answer, answered := askDownConnection(source, "tip", 400*time.Millisecond)
		deliveries = append(deliveries, delivered{bytesOf(text), bytesOf(answer), answered})
	}
	sourceNear.Close()
	otherNear.Close()
	forgetWhoMayBeAsked(t)

	if len(questions) == 0 || len(relayScripts) == 0 || tipAnnouncement == "" {
		t.Fatal("the tool made no answers")
	}
	writeAnswerFile(t, "relay.json",
		"How a block travels and how one node asks another about its chain: the figures and the words, what is made of a block's height and identifier in a few words, what a node answers to each question about a chain of six blocks, which block it hands over when asked, what it holds of blocks that were announced after each of a run of events, which open connections a block goes down, and who may be asked down a connection.",
		map[string]any{
			"limits":                limits,
			"words":                 words,
			"announcements_written": announcementsWritten,
			"announcements_read":    announcementsRead,
			"messages":              features,
			"source_names":          sourceNames,
			"chain":                 chain,
			"questions":             questions,
			"kept_ready":            map[string]any{"height": kept.Height, "hash": kept.Hash, "payload": keptPayload},
			"requests":              requests,
			"held":                  haves,
			"tip_announcement":      tipAnnouncement,
			"announced_scripts":     relayScripts,
			"open_connections":      openCases,
			"ask_scripts":           asksScripts,
			"status_answers":        statuses,
			"hash_answers":          hashAnswers,
			"batch_answers":         batchAnswers,
			"delivered_answers":     deliveries,
		})
}
