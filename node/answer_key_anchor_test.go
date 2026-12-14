//go:build answerkey

package node

// THE ANSWER KEY: WAITING FOR THE ANCHOR
//
// Like answer_key_test.go, this file is not part of the program and is built
// only when asked for by name. It writes down what a node does and tells its
// owner while it waits for its network's anchor (anchor_wait.go), how it
// settles an anchor before it starts (resolveGenesisAnchor in genesis.go),
// and what it says when Bitcoin has replaced the block it started from
// (anchorWarning in genesis_watch.go).
//
// Nothing here reaches past this machine: a computer on the Bitcoin network
// and block explorers are played by the tool. The headers are of a small
// Bitcoin of the tool's own, made the same way every time. One script lets
// a minute pass, because the program tells its owner how the wait stands
// once a minute.
//
// To write the file:
//
//	CVN_ANSWER_KEY_DIR=FOLDER go test -tags answerkey -run 'TestWriteTheAnchorWaitAnswers$' -count=1 ./node/

import (
	"bytes"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type anchorPhase struct {
	Note string `json:"note"`
	// What is so from this phase on. Each is left as it was where the phase
	// does not say.
	SetFile bool   `json:"set_file"`
	File    string `json:"file"`
	// The same in hex: a file may hold bytes that are no text.
	FileHex string `json:"file_hex"`
	// The headers the computer and the explorer of a follower hold, from
	// the starting block on.
	SetHolding bool     `json:"set_holding"`
	Holding    []string `json:"holding"`
	// What each explorer answers when one block is asked of several.
	SetSources bool          `json:"set_sources"`
	Sources    []fetchSource `json:"sources"`
	// How many seconds pass before this phase.
	After int64 `json:"after"`
	// The answers: what was printed, with each time of day written as
	// <time> and a line that was printed many times running given once; and
	// whether the wait was over by the end of the phase.
	Printed string `json:"printed"`
	Started bool   `json:"started"`
}

type anchorScript struct {
	Name      string   `json:"name"`
	Network   string   `json:"network"`
	Height    int64    `json:"height"`
	NotBefore int64    `json:"not_before"`
	Args      []string `json:"args"`
	// Whether a computer on the Bitcoin network is in reach, and whether an
	// explorer that holds the same chain is.
	Computer bool `json:"computer"`
	Explorer bool `json:"explorer"`
	// Whether a block's own date is held to the clock: true as the program
	// is released, false where a script stands in an old block for a new one.
	Fresh  bool           `json:"fresh"`
	Phases []*anchorPhase `json:"phases"`
	// How the network stood when the wait was over.
	AnchorHeader     string `json:"anchor_header"`
	AnchorHash       string `json:"anchor_hash"`
	GenesisTimestamp int64  `json:"genesis_timestamp"`
	FileAfter        string `json:"file_after"`
	FileAfterHex     string `json:"file_after_hex"`
	// What the watch said afterwards, look by look.
	Warnings []anchorWarned `json:"warnings"`
}

type anchorWarned struct {
	Note       string        `json:"note"`
	SetHolding bool          `json:"set_holding"`
	Holding    []string      `json:"holding"`
	SetSources bool          `json:"set_sources"`
	Sources    []fetchSource `json:"sources"`
	Settled    bool          `json:"settled"`
	Warning    string        `json:"warning"`
}

type anchorResolved struct {
	Note        string   `json:"note"`
	Network     string   `json:"network"`
	Unscheduled bool     `json:"unscheduled"`
	Height      int64    `json:"height"`
	NotBefore   int64    `json:"not_before"`
	Released    string   `json:"released"`
	Args        []string `json:"args"`
	HasFile     bool     `json:"has_file"`
	File        string   `json:"file"`
	FileHex     string   `json:"file_hex"`
	// The answers.
	Error            string `json:"error"`
	CanWait          bool   `json:"can_wait"`
	AnchorHeader     string `json:"anchor_header"`
	AnchorHash       string `json:"anchor_hash"`
	GenesisTimestamp int64  `json:"genesis_timestamp"`
}

type anchorAnswers struct {
	PeriodBlocks      int64            `json:"period_blocks"`
	PeriodSeconds     int64            `json:"period_seconds"`
	EasiestBits       uint32           `json:"easiest_bits"`
	AnchorEasiestBits uint32           `json:"anchor_easiest_bits"`
	StartHeight       int64            `json:"start_height"`
	StartHeader       string           `json:"start_header"`
	DatabaseFile      string           `json:"database_file"`
	Scripts           []anchorScript   `json:"scripts"`
	Resolved          []anchorResolved `json:"resolved"`
}

// anchorPrinted gathers what the program prints.
type anchorPrinted struct {
	mu   sync.Mutex
	text bytes.Buffer
}

var anchorStamp = regexp.MustCompile(`(?m)^\[\d\d:\d\d:\d\d\] `)

// taken gives what was printed since it was last asked, with each time of
// day written as <time>, and a line printed many times running given once.
func (p *anchorPrinted) taken() string {
	p.mu.Lock()
	text := p.text.String()
	p.text.Reset()
	p.mu.Unlock()
	text = anchorStamp.ReplaceAllString(text, "[<time>] ")
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		if len(lines) > 0 && line != "" && lines[len(lines)-1] == line {
			continue
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

func TestWriteTheAnchorWaitAnswers(t *testing.T) {
	savedBlocks, savedSeconds, savedEasiest := bitcoinPeriodBlocks, bitcoinPeriodSeconds, bitcoinEasiestBits
	savedAnchorEasiest, savedStart, savedFind, savedSources := bitcoinAnchorEasiestBits, bitcoinStart, findBitcoinPeers, anchorSources
	savedFreshness := atomic.LoadInt64(&anchorFreshnessNanos)
	const easy uint32 = 0x207fffff
	bitcoinPeriodBlocks, bitcoinPeriodSeconds, bitcoinEasiestBits = 8, 8*600, easy
	bitcoinAnchorEasiestBits = easy
	home, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	forget := func() {
		anchorFollowerLock.Lock()
		anchorFollower = nil
		anchorFollowerLock.Unlock()
	}
	t.Cleanup(func() {
		bitcoinPeriodBlocks, bitcoinPeriodSeconds, bitcoinEasiestBits = savedBlocks, savedSeconds, savedEasiest
		bitcoinAnchorEasiestBits, bitcoinStart, findBitcoinPeers, anchorSources = savedAnchorEasiest, savedStart, savedFind, savedSources
		atomic.StoreInt64(&anchorFreshnessNanos, savedFreshness)
		forget()
		_ = os.Chdir(home)
	})
	onNetwork(t, "devnet")

	made := 9000
	const began int64 = 1790000000
	const even = 686
	first := followedMine(&made, [32]byte{}, began, easy, true)
	bitcoinStart = bitcoinStartingBlock{Height: 800, Header: hex.EncodeToString(first)}
	fresh := func() *followedHeaders {
		return &followedHeaders{start: 800, headers: [][]byte{first}, made: &made}
	}
	answers := anchorAnswers{
		PeriodBlocks: bitcoinPeriodBlocks, PeriodSeconds: bitcoinPeriodSeconds, EasiestBits: bitcoinEasiestBits,
		AnchorEasiestBits: bitcoinAnchorEasiestBits, StartHeight: 800, StartHeader: bitcoinStart.Header,
		DatabaseFile: Params.DatabaseFile,
	}
	hexes := func(headers [][]byte) []string {
		all := make([]string, 0, len(headers))
		for _, raw := range headers {
			all = append(all, hex.EncodeToString(raw))
		}
		return all
	}

	// What the program prints is gathered for the whole of the test.
	printed := &anchorPrinted{}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	savedStdout := os.Stdout
	os.Stdout = writer
	gathered := make(chan struct{})
	go func() {
		defer close(gathered)
		piece := make([]byte, 4096)
		for {
			count, err := reader.Read(piece)
			printed.mu.Lock()
			printed.text.Write(piece[:count])
			printed.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	defer func() {
		os.Stdout = savedStdout
		_ = writer.Close()
		<-gathered
	}()

	// One computer and one explorer hold whatever chain a script gives them;
	// more explorers answer what a script tells each to, when one block is
	// asked of several.
	computer := fetchServeComputer(t)
	explorer := fetchServeExplorer(t, 800)
	var (
		held    sync.Mutex
		sources []fetchSource
	)
	var several []string
	for place := 0; place < 3; place++ {
		place := place
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			held.Lock()
			var source fetchSource
			if place < len(sources) {
				source = sources[place]
			}
			held.Unlock()
			status, body := http.StatusNotFound, "not found"
			switch {
			case source.TipStatus == 0:
				status, body = http.StatusServiceUnavailable, "try later"
			case r.URL.Path == "/blocks/tip/height":
				status, body = source.TipStatus, source.Tip
			case strings.HasPrefix(r.URL.Path, "/block-height/"):
				status, body = source.HashStatus, source.Hash
			case strings.HasPrefix(r.URL.Path, "/block/") && strings.HasSuffix(r.URL.Path, "/header"):
				status, body = source.HeaderStatus, source.Header
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}))
		t.Cleanup(server.Close)
		several = append(several, server.URL)
	}
	const ok, missing = http.StatusOK, http.StatusNotFound
	holds := func(tip string, raw []byte) fetchSource {
		header := hex.EncodeToString(raw)
		hash, _, err := parseBitcoinHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		return fetchSource{TipStatus: ok, Tip: tip, HashStatus: ok, Hash: hash, HeaderStatus: ok, Header: header}
	}
	notYet := func(tip string) fetchSource {
		return fetchSource{TipStatus: ok, Tip: tip, HashStatus: missing, Hash: "Block height out of range", HeaderStatus: missing, Header: "Block not found"}
	}
	down := fetchSource{}

	type world struct {
		script  *anchorScript
		folder  string
		started chan struct{}
	}
	hold := func(headers [][]byte) {
		computer.hold(headers)
		explorer.hold(headers)
	}
	begin := func(name string, height, notBefore int64, args []string, withComputer, withExplorer, held bool) *world {
		entry := &anchorScript{Name: name, Network: "launch-test", Height: height, NotBefore: notBefore, Args: args,
			Computer: withComputer, Explorer: withExplorer, Fresh: held, Phases: []*anchorPhase{}, Warnings: []anchorWarned{}}
		folder := t.TempDir()
		if err := os.Chdir(folder); err != nil {
			t.Fatal(err)
		}
		Params.Name = entry.Network
		Params.Anchor = GenesisAnchor{BitcoinHeight: height, NotBefore: notBefore}
		Params.GenesisTimestamp = 0
		forget()
		findBitcoinPeers = func() []string {
			if withComputer {
				return []string{computer.address}
			}
			return nil
		}
		anchorSources = nil
		switch {
		case height <= 800:
			anchorSources = several
		case withExplorer:
			anchorSources = []string{explorer.server.URL}
		}
		if held {
			atomic.StoreInt64(&anchorFreshnessNanos, savedFreshness)
		} else {
			atomic.StoreInt64(&anchorFreshnessNanos, int64(100*365*24*time.Hour))
		}
		return &world{script: entry, folder: folder, started: make(chan struct{})}
	}
	// phase changes what it is told to, lets the node look for a while, and
	// writes down what it printed.
	phase := func(w *world, taken *anchorPhase, last bool) {
		if taken.After > 0 {
			time.Sleep(time.Duration(taken.After) * time.Second)
		}
		if taken.SetFile {
			taken.FileHex = hex.EncodeToString([]byte(taken.File))
			if err := os.WriteFile(genesisAnchorFileName(), []byte(taken.File), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if taken.SetSources {
			held.Lock()
			sources = taken.Sources
			held.Unlock()
		}
		if len(w.script.Phases) == 0 {
			go func() {
				waitForGenesisAnchor(w.script.Args, 20*time.Millisecond, 20*time.Millisecond)
				close(w.started)
			}()
		}
		wait := 400 * time.Millisecond
		if last {
			wait = 10 * time.Second
		}
		select {
		case <-w.started:
			taken.Started = true
		case <-time.After(wait):
		}
		if taken.Started != last {
			t.Fatalf("%s, %s: the wait was over: %v", w.script.Name, taken.Note, taken.Started)
		}
		// What was printed is given time to arrive.
		time.Sleep(30 * time.Millisecond)
		taken.Printed = printed.taken()
		if taken.Holding == nil {
			taken.Holding = []string{}
		}
		if taken.Sources == nil {
			taken.Sources = []fetchSource{}
		}
		w.script.Phases = append(w.script.Phases, taken)
	}
	end := func(w *world) {
		entry := w.script
		entry.AnchorHeader, entry.AnchorHash, entry.GenesisTimestamp = Params.Anchor.BitcoinHeader, Params.Anchor.BitcoinHash, Params.GenesisTimestamp
		if saved, err := os.ReadFile(genesisAnchorFileName()); err == nil {
			entry.FileAfter, entry.FileAfterHex = string(saved), hex.EncodeToString(saved)
		}
		answers.Scripts = append(answers.Scripts, *entry)
	}
	warned := func(w *world, taken anchorWarned) {
		if taken.SetSources {
			held.Lock()
			sources = taken.Sources
			held.Unlock()
		}
		taken.Settled, taken.Warning = anchorWarning()
		if taken.Holding == nil {
			taken.Holding = []string{}
		}
		if taken.Sources == nil {
			taken.Sources = []fetchSource{}
		}
		w.script.Warnings = append(w.script.Warnings, taken)
	}
	plain := []string{"cvn_node"}

	// ------------------------------------------------------------------
	// A node that follows Bitcoin's headers to its block
	// ------------------------------------------------------------------
	bitcoin := fresh().grow(10, even)
	{
		w := begin("a node follows Bitcoin to its block and starts", 812, 0, plain, true, false, true)
		hold(bitcoin.headers)
		phase(w, &anchorPhase{Note: "Bitcoin is two blocks short", SetHolding: true, Holding: hexes(bitcoin.headers)}, false)
		bitcoin.grow(1, even)
		hold(bitcoin.headers)
		phase(w, &anchorPhase{Note: "one block short", SetHolding: true, Holding: hexes(bitcoin.headers)}, false)
		bitcoin.grow(1, even)
		hold(bitcoin.headers)
		phase(w, &anchorPhase{Note: "the block is mined", SetHolding: true, Holding: hexes(bitcoin.headers)}, true)
		warned(w, anchorWarned{Note: "straight after the start"})
		bitcoin.grow(5, even)
		hold(bitcoin.headers)
		warned(w, anchorWarned{Note: "five blocks later", SetHolding: true, Holding: hexes(bitcoin.headers)})
		bitcoin.grow(1, even)
		hold(bitcoin.headers)
		warned(w, anchorWarned{Note: "six blocks later", SetHolding: true, Holding: hexes(bitcoin.headers)})
		replaced := bitcoin.branchAt(811).grow(12, even)
		hold(replaced.headers)
		warned(w, anchorWarned{Note: "Bitcoin replaces the block with a longer branch", SetHolding: true, Holding: hexes(replaced.headers)})
		hold(bitcoin.branchAt(811).headers)
		warned(w, anchorWarned{Note: "and asked again of a computer that holds less", SetHolding: true, Holding: hexes(bitcoin.branchAt(811).headers)})
		end(w)
	}
	file := hex.EncodeToString(fresh().grow(3, even).headers[3])
	{
		w := begin("nobody answers, and the operator supplies the header", 812, 0, plain, false, false, true)
		phase(w, &anchorPhase{Note: "neither a computer nor an explorer"}, false)
		phase(w, &anchorPhase{Note: "a file that holds no header", SetFile: true, File: "not a header"}, false)
		phase(w, &anchorPhase{Note: "a file that holds one", SetFile: true, File: file + "\n"}, true)
		warned(w, anchorWarned{Note: "the watch, with nobody in reach"})
		end(w)
	}
	{
		w := begin("a file that holds no header when the node starts", 812, 0, plain, false, false, true)
		if err := os.WriteFile(genesisAnchorFileName(), []byte("  \n"+strings.Repeat("0", 160)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		phase(w, &anchorPhase{Note: "a header of noughts in the file from the start", SetFile: true, File: "  \n" + strings.Repeat("0", 160) + "\n"}, false)
		phase(w, &anchorPhase{Note: "a file of blank space", SetFile: true, File: " \n\t "}, false)
		phase(w, &anchorPhase{Note: "the header in capitals with blank space round it", SetFile: true, File: "\n  " + strings.ToUpper(file) + "  \n"}, true)
		end(w)
	}
	{
		short := fresh().grow(9, even)
		w := begin("headers come from an explorer", 812, 0, plain, false, true, true)
		hold(short.headers)
		phase(w, &anchorPhase{Note: "an explorer three blocks short", SetHolding: true, Holding: hexes(short.headers)}, false)
		short.grow(3, even)
		hold(short.headers)
		phase(w, &anchorPhase{Note: "the block is mined", SetHolding: true, Holding: hexes(short.headers)}, true)
		end(w)
	}
	{
		past := fresh().grow(14, even)
		block := past.headers[12]
		header, _ := decodeBitcoinHeader(block)
		w := begin("a block from before the announcement", 812, header.time+1, plain, true, false, true)
		hold(past.headers)
		phase(w, &anchorPhase{Note: "the block is there and dated too early", SetHolding: true, Holding: hexes(past.headers)}, false)
		phase(w, &anchorPhase{Note: "a file with the same block", SetFile: true, File: hex.EncodeToString(block)}, false)
		phase(w, &anchorPhase{Note: "a file with a later block", SetFile: true, File: hex.EncodeToString(past.headers[13])}, true)
		end(w)
	}
	{
		w := begin("look-ups are off", 812, 0, []string{"cvn_node", "--no-anchor-lookup"}, true, true, true)
		long := fresh().grow(20, even)
		hold(long.headers)
		phase(w, &anchorPhase{Note: "the block is mined, and nobody is asked", SetHolding: true, Holding: hexes(long.headers)}, false)
		phase(w, &anchorPhase{Note: "a file that holds no header", SetFile: true, File: "not a header"}, false)
		weak := followedMine(&made, [32]byte{}, began, 0x1d00ffff, false)
		phase(w, &anchorPhase{Note: "a file with a header that does not carry its work", SetFile: true, File: hex.EncodeToString(weak)}, false)
		phase(w, &anchorPhase{Note: "a file with a header", SetFile: true, File: file}, true)
		end(w)
	}

	// ------------------------------------------------------------------
	// A rehearsal from a block that cannot be counted up to
	// ------------------------------------------------------------------
	old := fresh().grow(2, even)
	blockA, blockB := old.headers[1], old.headers[2]
	{
		w := begin("a rehearsal takes the block two explorers agree on", 700, 0, plain, false, false, true)
		phase(w, &anchorPhase{Note: "two explorers have the block", SetSources: true, Sources: []fetchSource{holds("700", blockA), holds("705", blockA), down}}, true)
		warned(w, anchorWarned{Note: "five blocks on it", SetSources: true, Sources: []fetchSource{holds("705", blockA), holds("705", blockA), down}})
		warned(w, anchorWarned{Note: "six blocks on it", SetSources: true, Sources: []fetchSource{holds("705", blockA), holds("706", blockA), down}})
		warned(w, anchorWarned{Note: "the explorers do not agree", SetSources: true, Sources: []fetchSource{holds("706", blockA), holds("706", blockB), down}})
		warned(w, anchorWarned{Note: "the explorers agree on another block", SetSources: true, Sources: []fetchSource{holds("706", blockB), holds("706", blockB), holds("706", blockA)}})
		warned(w, anchorWarned{Note: "the explorers are down", SetSources: true, Sources: []fetchSource{down, down, down}})
		end(w)
	}
	{
		w := begin("a rehearsal that saw Bitcoin short of the height", 700, 0, plain, false, false, false)
		phase(w, &anchorPhase{Note: "Bitcoin is one block short", SetSources: true, Sources: []fetchSource{notYet("699"), notYet("698"), down}}, false)
		phase(w, &anchorPhase{Note: "the explorers are down", SetSources: true, Sources: []fetchSource{down, down, down}}, false)
		phase(w, &anchorPhase{Note: "one explorer has the block", SetSources: true, Sources: []fetchSource{holds("700", blockA), notYet("699"), down}}, false)
		phase(w, &anchorPhase{Note: "two have it", SetSources: true, Sources: []fetchSource{holds("700", blockA), holds("700", blockA), down}}, true)
		end(w)
	}
	{
		w := begin("the explorers do not answer", 700, 0, plain, false, false, true)
		phase(w, &anchorPhase{Note: "three explorers are down", SetSources: true, Sources: []fetchSource{down, down, down}}, false)
		phase(w, &anchorPhase{Note: "the operator supplies the header", SetFile: true, File: file}, true)
		end(w)
	}
	{
		w := begin("Bitcoin is far from the height", 700, 0, plain, false, false, true)
		phase(w, &anchorPhase{Note: "Bitcoin is forty blocks short", SetSources: true, Sources: []fetchSource{notYet("660"), notYet("659"), down}}, false)
		phase(w, &anchorPhase{Note: "the operator supplies the header", SetFile: true, File: file}, true)
		end(w)
	}
	{
		w := begin("the explorers name different blocks", 700, 0, plain, false, false, true)
		phase(w, &anchorPhase{Note: "one names one block and one another", SetSources: true, Sources: []fetchSource{holds("700", blockA), holds("700", blockB), down}}, false)
		phase(w, &anchorPhase{Note: "the operator supplies the header", SetFile: true, File: file}, true)
		end(w)
	}
	{
		header, _ := decodeBitcoinHeader(blockA)
		w := begin("a rehearsal is given a block from before the announcement", 700, header.time+1, plain, false, false, true)
		phase(w, &anchorPhase{Note: "two explorers have a block dated too early", SetSources: true, Sources: []fetchSource{holds("700", blockA), holds("700", blockA), down}}, false)
		phase(w, &anchorPhase{Note: "the operator supplies a later one", SetFile: true, File: hex.EncodeToString(blockB)}, true)
		end(w)
	}
	{
		// Explorers that do not answer have not shown this node Bitcoin
		// short of the height, so the block's date is not held to the clock.
		w := begin("the explorers are down, and then hand over an old block", 700, 0, plain, false, false, true)
		phase(w, &anchorPhase{Note: "three explorers are down", SetSources: true, Sources: []fetchSource{down, down, down}}, false)
		phase(w, &anchorPhase{Note: "two have a block dated months ago", SetSources: true, Sources: []fetchSource{holds("700", blockA), holds("700", blockA), down}}, true)
		end(w)
	}
	{
		future := followedMine(&made, [32]byte{}, 4102444800, easy, true)
		w := begin("a node that saw Bitcoin short of the height is handed a block dated in the year 2100", 700, 0, plain, false, false, true)
		phase(w, &anchorPhase{Note: "Bitcoin is one block short", SetSources: true, Sources: []fetchSource{notYet("699"), notYet("699"), down}}, false)
		phase(w, &anchorPhase{Note: "two have a block dated in 2100", SetSources: true, Sources: []fetchSource{holds("700", future), holds("700", future), down}}, false)
		phase(w, &anchorPhase{Note: "the operator supplies the header", SetFile: true, File: file}, true)
		end(w)
	}
	{
		// The program tells its owner how the wait stands once a minute, so
		// a minute is let pass here.
		w := begin("a node that saw Bitcoin short of the height is handed an old block", 700, 0, plain, false, false, true)
		phase(w, &anchorPhase{Note: "Bitcoin is two blocks short", SetSources: true, Sources: []fetchSource{notYet("698"), notYet("698"), down}}, false)
		phase(w, &anchorPhase{Note: "a block dated months ago, at once", SetSources: true, Sources: []fetchSource{holds("700", blockA), holds("700", blockA), down}}, false)
		phase(w, &anchorPhase{Note: "the same, more than a minute later", After: 61}, false)
		phase(w, &anchorPhase{Note: "the operator supplies the header", SetFile: true, File: file}, true)
		end(w)
	}

	// ------------------------------------------------------------------
	// Settling the anchor before the node starts
	// ------------------------------------------------------------------
	good := hex.EncodeToString(blockA)
	goodTime, _ := decodeBitcoinHeader(blockA)
	resolve := func(entry anchorResolved) {
		folder := t.TempDir()
		if err := os.Chdir(folder); err != nil {
			t.Fatal(err)
		}
		Params.Name = entry.Network
		Params.Anchor = GenesisAnchor{BitcoinHeight: entry.Height, NotBefore: entry.NotBefore, Unscheduled: entry.Unscheduled, BitcoinHeader: entry.Released}
		Params.GenesisTimestamp = 0
		if entry.HasFile {
			entry.FileHex = hex.EncodeToString([]byte(entry.File))
			if err := os.WriteFile(genesisAnchorFileName(), []byte(entry.File), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if entry.Args == nil {
			entry.Args = []string{}
		}
		err := resolveGenesisAnchor(entry.Args)
		entry.Error = answerError(err)
		entry.CanWait = err != nil && strings.HasPrefix(err.Error(), errAnchorNotYetKnown.Error())
		entry.AnchorHeader, entry.AnchorHash, entry.GenesisTimestamp = Params.Anchor.BitcoinHeader, Params.Anchor.BitcoinHash, Params.GenesisTimestamp
		answers.Resolved = append(answers.Resolved, entry)
	}
	resolve(anchorResolved{Note: "a network that needs no anchor", Network: "devnet"})
	resolve(anchorResolved{Note: "a network that needs no anchor, given one all the same", Network: "devnet", Args: []string{"cvn_node", "--genesis-anchor", good}})
	resolve(anchorResolved{Note: "a network whose start has not been announced", Network: "cvn_testnet", Unscheduled: true})
	resolve(anchorResolved{Note: "a network whose start has not been announced, given a header", Network: "cvn_testnet", Unscheduled: true, Args: []string{"cvn_node", "--genesis-anchor", good}})
	resolve(anchorResolved{Note: "a height below nought, and the start not announced", Network: "launch-test", Unscheduled: true, Height: -5})
	resolve(anchorResolved{Note: "a scheduled network and no header anywhere", Network: "launch-test", Height: 812})
	resolve(anchorResolved{Note: "the header on the command line", Network: "launch-test", Height: 812, Args: []string{"cvn_node", "--genesis-anchor", good}})
	resolve(anchorResolved{Note: "the header after an equals sign", Network: "launch-test", Height: 812, Args: []string{"cvn_node", "--genesis-anchor=" + good}})
	resolve(anchorResolved{Note: "the header in capitals with blank space round it", Network: "launch-test", Height: 812, Args: []string{"cvn_node", "--genesis-anchor", "  " + strings.ToUpper(good) + "\t"}})
	resolve(anchorResolved{Note: "the header given twice: the last counts", Network: "launch-test", Height: 812, Args: []string{"cvn_node", "--genesis-anchor", "first", "--genesis-anchor=" + good}})
	resolve(anchorResolved{Note: "the header given twice, the last of them wrong", Network: "launch-test", Height: 812, Args: []string{"cvn_node", "--genesis-anchor=" + good, "--genesis-anchor", "second"}})
	resolve(anchorResolved{Note: "the name at the end with nothing after it", Network: "launch-test", Height: 812, Args: []string{"cvn_node", "--genesis-anchor"}})
	resolve(anchorResolved{Note: "an equals sign with nothing after it, and a file", Network: "launch-test", Height: 812, Args: []string{"cvn_node", "--genesis-anchor="}, HasFile: true, File: good})
	resolve(anchorResolved{Note: "blank space on the command line, and a file", Network: "launch-test", Height: 812, Args: []string{"cvn_node", "--genesis-anchor", "   "}, HasFile: true, File: good})
	resolve(anchorResolved{Note: "something that is no header on the command line", Network: "launch-test", Height: 812, Args: []string{"cvn_node", "--genesis-anchor", "abc"}})
	resolve(anchorResolved{Note: "a header of noughts on the command line", Network: "launch-test", Height: 812, Args: []string{"cvn_node", "--genesis-anchor", strings.Repeat("0", 160)}})
	resolve(anchorResolved{Note: "the header in the file", Network: "launch-test", Height: 812, HasFile: true, File: good + "\n"})
	resolve(anchorResolved{Note: "the header in the file with blank space round it", Network: "launch-test", Height: 812, HasFile: true, File: "\r\n  " + good + " \r\n"})
	resolve(anchorResolved{Note: "an empty file", Network: "launch-test", Height: 812, HasFile: true, File: ""})
	resolve(anchorResolved{Note: "a file of blank space", Network: "launch-test", Height: 812, HasFile: true, File: " \n\t\r\n"})
	resolve(anchorResolved{Note: "a file that holds no header", Network: "launch-test", Height: 812, HasFile: true, File: "not a header"})
	resolve(anchorResolved{Note: "a file with a byte that is no text", Network: "launch-test", Height: 812, HasFile: true, File: good[:158] + "\xff\xfe"})
	resolve(anchorResolved{Note: "a file with a character cut short", Network: "launch-test", Height: 812, HasFile: true, File: good[:158] + "\xe2\x82"})
	resolve(anchorResolved{Note: "the command line before the file", Network: "launch-test", Height: 812, Args: []string{"cvn_node", "--genesis-anchor", good}, HasFile: true, File: "not a header"})
	resolve(anchorResolved{Note: "a header released with the software, before the command line and the file", Network: "launch-test", Height: 812, Released: good, Args: []string{"cvn_node", "--genesis-anchor", "abc"}, HasFile: true, File: "not a header"})
	resolve(anchorResolved{Note: "a header released with the software that is no header", Network: "launch-test", Height: 812, Released: "abc", Args: []string{"cvn_node", "--genesis-anchor", good}})
	resolve(anchorResolved{Note: "a block dated a second before the announcement", Network: "launch-test", Height: 812, NotBefore: goodTime.time + 1, Args: []string{"cvn_node", "--genesis-anchor", good}})
	resolve(anchorResolved{Note: "a block dated at the announcement", Network: "launch-test", Height: 812, NotBefore: goodTime.time, Args: []string{"cvn_node", "--genesis-anchor", good}})

	if len(answers.Scripts) < 12 || len(answers.Resolved) < 25 {
		t.Fatalf("too little was written: %d scripts, %d anchors settled", len(answers.Scripts), len(answers.Resolved))
	}
	// The folders made above are cleared away when the test ends, and
	// cannot be while the program stands in one of them.
	if err := os.Chdir(home); err != nil {
		t.Fatal(err)
	}
	writeAnswerFile(t, "anchor_wait.json", "Waiting for the anchor (anchor_wait.go, resolveGenesisAnchor in genesis.go, anchorWarning in genesis_watch.go): what a waiting node printed phase by phase and how its network stood when the wait was over, with a computer on the Bitcoin network and explorers that stand in on this machine; what the watch said afterwards; and anchors settled before a node starts, from the command line and from the file", answers)
}
