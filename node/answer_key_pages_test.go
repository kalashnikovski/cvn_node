//go:build answerkey

package node

// THE ANSWER KEY: WHAT A NODE ANSWERS OVER HTTP
//
// Like answer_key_test.go, this file is not part of the program and is built
// only when asked for by name. It writes down what this program answers to
// requests over HTTP (http_api.go): the pages other nodes, wallets and the
// block explorer ask for, and the small page that says the node is up.
//
// There are two kinds of answer.
//
// An "ask" is a request handed to the pages as the web server would hand it
// over, with the address it is said to come from. The tool reads the request
// from its bytes with the Go library's own reader, so that what the pages
// see is what they would see from a connection. The answer is the status,
// the headers the pages set, and the body.
//
// A "wire" is the bytes of a request sent down a real connection to a web
// server with the limits serveHTTP gives it, and every byte that came back,
// less the line with the date. It shows what the server itself does: a
// request it cannot read, one that is too large, one with no body to read.
//
// Between asks the tool changes what the node holds (a block stored, blocks
// taken off, an address refused), and writes each change down so that
// another program can make the same change.
//
// To write the file:
//
//	CVN_ANSWER_KEY_DIR=FOLDER go test -tags answerkey -run 'TestWriteThePagesAnswers$' -count=1 ./node/

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.etcd.io/bbolt"
)

type pagesEvent struct {
	// "ask", "wire", "block", "rollback", "races_begin", "race", "refuse",
	// "explorer", "miner_address", "allowances_forgotten", "coin", "recount".
	Do   string `json:"do"`
	Note string `json:"note,omitempty"`

	// For "ask" and "wire": the request, byte for byte.
	Raw string `json:"raw,omitempty"`
	// For "ask": "sync" or "status", and where the request is said to come
	// from.
	Pages  string `json:"pages,omitempty"`
	Remote string `json:"remote,omitempty"`

	// For the changes.
	Block   string `json:"block,omitempty"`
	Height  int64  `json:"height,omitempty"`
	Tip     int64  `json:"tip,omitempty"`
	Kept    string `json:"kept,omitempty"`
	Lost    string `json:"lost,omitempty"`
	Since   int64  `json:"since,omitempty"`
	Address string `json:"address,omitempty"`
	// For "coin": the name a coin is kept under, and its record as written.
	Key    string `json:"key,omitempty"`
	Record string `json:"record,omitempty"`
	// For "explorer": the page.
	Page *string `json:"page,omitempty"`

	// The answers to an "ask".
	Status  int                 `json:"status,omitempty"`
	Headers map[string][]string `json:"headers,omitempty"`
	Body    *string             `json:"body,omitempty"`
	// The answer to a "wire": everything that came back.
	Came *string `json:"came,omitempty"`
	// What the node said to its owner about a race.
	Said *string `json:"said,omitempty"`
}

type pagesAnswers struct {
	// The network's settings that the pages show or depend on.
	SeedHosts     []string `json:"seed_hosts"`
	GossipPort    int      `json:"gossip_port"`
	MaxBlockBytes int      `json:"max_block_bytes"`
	MinAge        int64    `json:"free_lane_min_age"`
	// The chain the node holds when the first event happens, after the
	// first block.
	Blocks []string      `json:"blocks"`
	Events []*pagesEvent `json:"events"`
}

type pagesRun struct {
	t       *testing.T
	answers *pagesAnswers
	w       *waitingRun
	sync    *http.ServeMux
	status  *http.ServeMux
}

func (p *pagesRun) add(event *pagesEvent) *pagesEvent {
	p.answers.Events = append(p.answers.Events, event)
	return event
}

// ask hands one request to the pages.
func (p *pagesRun) ask(pages, remote, note, raw string) *pagesEvent {
	p.t.Helper()
	request, err := http.ReadRequest(bufio.NewReader(strings.NewReader(raw)))
	if err != nil {
		p.t.Fatalf("set-up: %s: the request cannot be read: %v", note, err)
	}
	request.RemoteAddr = remote
	recorder := httptest.NewRecorder()
	if pages == "status" {
		p.status.ServeHTTP(recorder, request)
	} else {
		p.sync.ServeHTTP(recorder, request)
	}
	// A transfer taken in is passed on in the background.
	backgroundWork.Wait()
	result := recorder.Result()
	body, _ := io.ReadAll(result.Body)
	text := string(body)
	headers := map[string][]string{}
	for name, values := range result.Header {
		headers[name] = values
	}
	return p.add(&pagesEvent{Do: "ask", Note: note, Pages: pages, Remote: remote, Raw: raw, Status: result.StatusCode, Headers: headers, Body: &text})
}

const pagesStranger = "203.0.113.5:40000"

// get asks the first set of pages for a path, as a stranger.
func (p *pagesRun) get(note, target string) *pagesEvent {
	p.t.Helper()
	return p.with("GET", note, target)
}

func (p *pagesRun) with(method, note, target string) *pagesEvent {
	p.t.Helper()
	return p.ask("sync", pagesStranger, note, method+" "+target+" HTTP/1.1\r\nHost: node.example:28081\r\n\r\n")
}

// post hands in a body from an address.
func (p *pagesRun) post(note, remote, target, body string) *pagesEvent {
	p.t.Helper()
	raw := fmt.Sprintf("POST %s HTTP/1.1\r\nHost: node.example:28081\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", target, len(body), body)
	return p.ask("sync", remote, note, raw)
}

func (p *pagesRun) statusFrom(note, remote, host string) *pagesEvent {
	p.t.Helper()
	return p.ask("status", remote, note, "GET /status HTTP/1.1\r\nHost: "+host+"\r\n\r\n")
}

// block mines a block with these transfers, stores it and writes it down.
func (p *pagesRun) block(note, miner string, transfers []Transaction) Block {
	p.t.Helper()
	p.w.at += 45
	block := extendTestChain(p.t, p.w.at, p.w.key(miner).Address, transfers)
	p.w.paid[miner] = append(p.w.paid[miner], block.Transactions[0].ID)
	backgroundWork.Wait()
	p.add(&pagesEvent{Do: "block", Note: note, Block: waitingText(p.t, block)})
	return block
}

// wire sends bytes down a connection to a web server with the program's
// limits and writes down what came back.
func (p *pagesRun) wire(address, note, raw string) *pagesEvent {
	p.t.Helper()
	conn, err := net.DialTimeout("tcp", address, 5*time.Second)
	if err != nil {
		p.t.Fatalf("set-up: %s: %v", note, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	if _, err := io.WriteString(conn, raw); err != nil {
		p.t.Fatalf("set-up: %s: %v", note, err)
	}
	// No more is coming: the server answers what it has and hangs up.
	_ = conn.(*net.TCPConn).CloseWrite()
	came, _ := io.ReadAll(conn)
	backgroundWork.Wait()
	var kept []string
	for _, line := range strings.SplitAfter(string(came), "\r\n") {
		if strings.HasPrefix(line, "Date: ") {
			line = "Date: (left out)\r\n"
		}
		kept = append(kept, line)
	}
	text := strings.Join(kept, "")
	return p.add(&pagesEvent{Do: "wire", Note: note, Raw: raw, Came: &text})
}

// pagesPrinted is what the program printed while something ran.
func pagesPrinted(t *testing.T, run func()) string {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stdout
	os.Stdout = writer
	run()
	os.Stdout = saved
	_ = writer.Close()
	printed, _ := io.ReadAll(reader)
	_ = reader.Close()
	return string(printed)
}

func pagesForget() {
	waitingForget()
	IPTokensMutex.Lock()
	IPTokensMap = make(map[string]*TokenBucket)
	IPTokensMutex.Unlock()
	BlacklistMutex.Lock()
	MaliciousIPBlacklist = make(map[string]time.Time)
	BlacklistMutex.Unlock()
	blockRaces.Lock()
	blockRaces.heights, blockRaces.count, blockRaces.since = make(map[int64]bool), 0, time.Time{}
	blockRaces.startHeight, blockRaces.started = 0, false
	blockRaces.Unlock()
}

func TestWriteThePagesAnswers(t *testing.T) {
	t.Chdir(t.TempDir())
	startTestChain(t, "devnet")
	// The small economy where a coin is swept after five blocks, so that
	// the pages have something set aside and something in the vault to
	// show.
	Params.Economics = &GenesisEconomics{
		BlockSeconds: 45, EpochBlocks: 1000000, EmissionEpochs: 7, InitialRewardUnits: cvn("50"),
		SweepIntervalBlocks: 5, SweepDivisor: 5,
		VaultPayoutBlocks: 1000000000000000, MinOutputUnits: 10000, ReorgLimitBlocks: 100,
	}
	Params.SeedHosts = []string{"203.0.113.10", "2001:db8::10", "seed.example"}
	savedAge, savedMiner := freeLaneMinAgeBlocks, CustomMinerAddress
	freeLaneMinAgeBlocks = 3
	pagesForget()
	t.Cleanup(func() {
		backgroundWork.Wait()
		freeLaneMinAgeBlocks, CustomMinerAddress = savedAge, savedMiner
		pagesForget()
	})

	answers := &pagesAnswers{
		SeedHosts: Params.SeedHosts, GossipPort: Params.GossipPort,
		MaxBlockBytes: Params.MaxBlockBytes, MinAge: freeLaneMinAgeBlocks,
		Blocks: []string{}, Events: []*pagesEvent{},
	}
	script := waitingScript{}
	w := &waitingRun{t: t, script: &script, at: Params.GenesisTimestamp + 100, keys: map[string]answerKey{}, paid: map[string][]string{}}
	p := &pagesRun{t: t, answers: answers, w: w, sync: syncAPI(), status: statusAPI()}

	// The chain at the start: three keys paid, one transfer made, and
	// blocks enough for two sweeps.
	w.mineTo("ada")
	w.mineTo("ben")
	w.mineTo("ada")
	w.mineTo("cy")
	first := w.spend("ben", cvn("0.5"), "dora")
	w.at += 45
	extendTestChain(t, w.at, w.key("cy").Address, []Transaction{first})
	for GetLatestBlockInternal().Index < 13 {
		w.mineTo("eve")
	}
	backgroundWork.Wait()
	for _, block := range localChain()[1:] {
		answers.Blocks = append(answers.Blocks, waitingText(t, block))
	}
	if SetAsideTotalUnits() == 0 || VaultBalanceUnits() == 0 {
		t.Fatalf("set-up: nothing is set aside (%d) or the vault is empty (%d)", SetAsideTotalUnits(), VaultBalanceUnits())
	}
	ada, ben, cy := w.key("ada").Address, w.key("ben").Address, w.key("cy").Address

	// ------------------------------------------------------------------
	// The first page, and what is not there
	// ------------------------------------------------------------------
	p.get("the first page with no explorer page beside the program", "/")
	p.get("the same under its other name", "/index.html")
	page := "<!doctype html><title>explorer</title><p>a page & more</p>\n"
	if err := os.WriteFile("explorer.html", []byte(page), 0o644); err != nil {
		t.Fatal(err)
	}
	p.add(&pagesEvent{Do: "explorer", Page: &page})
	p.get("the first page with the explorer page there", "/")
	p.get("the same under its other name", "/index.html")
	p.with("HEAD", "the first page asked for with HEAD", "/")
	p.with("POST", "the first page asked for with POST", "/")
	p.with("OPTIONS", "what may be asked, of the first page", "/")
	p.with("OPTIONS", "what may be asked, of a page that is not there", "/nothing/here")
	p.get("a page that is not there", "/nothing")
	p.get("a known page with a slash after it", "/addresses/")
	p.get("a known page in capitals", "/TIP")
	p.get("the first page with a question", "/?x=1")
	p.get("index.html in a folder", "/a/index.html")

	// ------------------------------------------------------------------
	// How a path is read
	// ------------------------------------------------------------------
	p.get("two slashes before a name", "//tip")
	p.get("a dot in the path", "/./tip")
	p.get("up and down again", "/blocks/../tip")
	p.get("a slash after tip", "/tip/")
	p.get("a letter written as a code", "/t%69p")
	p.get("a slash written as a code", "/blocks%2Fbatch?start=1")
	p.get("two slashes inside", "/blocks//batch?start=1")
	p.get("up beyond the top", "/../tip")
	p.with("POST", "two slashes before a name, with POST", "//tip")
	p.get("blocks without batch", "/blocks")
	p.get("blocks with a slash", "/blocks/")
	p.get("batch with a slash", "/blocks/batch/")
	p.ask("sync", pagesStranger, "the whole address in the request line", "GET http://other.example/tip HTTP/1.1\r\nHost: node.example:28081\r\n\r\n")
	p.ask("sync", pagesStranger, "no host named, as an old program asks", "GET /tip HTTP/1.0\r\n\r\n")
	for _, target := range []string{
		"/%61ddresses", "/addresses%2F", "/%2Ftip", "/tip%3Fx", "/%74ip/", "/tip?", "/.", "/..", "/a/..", "/tip/.",
		"/tip/..", "//", "///tip//", "/index.html/", "/%2e/tip", "/%2e%2e/tip", "/t\xc3\xafp", "/tip%C3%AF",
		"//t%69p", "//%3Cx%3E?a=<b>&c", "//a\"b'c", "//\xc3\xa9", "/index%2Ehtml", "/peers/..", "/x/../peers",
		"/tip;x", "/tip%20", "/blockhash/..?height=1", "/tip%00", "/tip#x", "//tip#x", "/a//b/../c/./d/",
		"/%2F%2Ftip", "/tip/%2E%2E", "/./index.html", "/a/../../addresses", "/x/..//tip", "/tip/../tip?x=1&y=2",
		"//%25", "//a%2Fb", "//a%2fb/", "//a+b", "//a%20b", "//~a", "//a^b", "//a|b", "//[a]", "//a@b:c",
		"//!$&'()*+,;=", "//{a}", "//a`b", "//a\\b",
	} {
		p.get("a path: "+target, target)
	}
	p.with("HEAD", "two slashes before a name, with HEAD", "//tip")
	p.with("OPTIONS", "two slashes before a name, with OPTIONS", "//tip")
	p.with("CONNECT", "two slashes before a name, with CONNECT", "//tip")
	for _, question := range []string{
		"address=%", "address=a%2", "address=a=b=c", "=x", "&&address=q", "address", "a%64dress=q",
		"address=x&address=%zz", "address=%zz&address=x", "address=a&b;c&address=q", "address=a%3Bb",
		"address=a?b", "address=a/b", "?address=q", "address=%41%42", "address=a%2Bb", "ADDRESS=q",
	} {
		p.get("a question: "+question, "/audit?"+question)
	}
	for _, target := range []string{
		"/audit?address=a;b", "/audit?address=a;b&address=q", "/audit?x;y=1&address=q", "/audit?address=q&x;y",
		"//tip?", "/tip/../tip?", "//tip?\xc3\xa9=1", "//tip?a=%zz", "//tip??", "/blocks/./batch?start=13",
		"/audit?address=a%", "/audit?address=%4", "/audit?address=%G1", "/audit?%61=1&address=q",
		"/audit?address=+", "/audit?address=%2B%20+", "/blockhash?height=+5", "/blockhash?height=%2B5",
		"/blockhash?height=-5", "/blockhash?height=%2D0", "/blocks/batch?start=%2B13", "/blocks/batch?start=00000000000000000000013",
		"/utxos?address=%ff", "/utxos?address=a;b",
	} {
		p.get("a path or a question: "+target, target)
	}

	// ------------------------------------------------------------------
	// The newest block, and one block's identifier
	// ------------------------------------------------------------------
	p.get("the newest block in short", "/tip")
	p.with("HEAD", "the same with HEAD", "/tip")
	p.with("POST", "the same with POST", "/tip")
	p.with("OPTIONS", "the same with OPTIONS", "/tip")
	p.with("DELETE", "the same with DELETE", "/tip")
	p.get("the same with a question", "/tip?height=3")
	p.get("the newest block in full", "/block")
	p.with("POST", "the newest block in full, with POST", "/block")
	for _, question := range []string{
		"height=0", "height=5", "height=13", "height=14", "height=-1", "", "height=", "height=abc",
		"height=+5", "height=005", "height=5&height=6", "height=%35", "height=5;x=1", "x=1;height=5",
		"height=5%20", "height=%205", "height=5+", "height=9223372036854775807", "height=9223372036854775808",
		"height=-0", "height=5.0", "height=0x5", "height=1_0", "Height=5", "height=5&x", "x&height=5",
		"height=%zz&height=5", "height=5#x", "height=%D9%A5",
	} {
		target := "/blockhash"
		if question != "" {
			target += "?" + question
		}
		p.get("the identifier of a block: "+question, target)
	}

	// ------------------------------------------------------------------
	// Blocks in batches
	// ------------------------------------------------------------------
	for _, question := range []string{
		"start=0", "start=12", "start=13", "start=14", "start=999", "start=-1", "", "start=abc", "start=+2",
		"start=013", "start=13&start=1", "start=%31%33", "start=13;x=1", "start=9223372036854775807",
		"start=9223372036854775808", "start=13&limit=1",
	} {
		target := "/blocks/batch"
		if question != "" {
			target += "?" + question
		}
		p.get("blocks from: "+question, target)
	}
	p.with("POST", "blocks asked for with POST", "/blocks/batch?start=13")
	p.with("HEAD", "blocks asked for with HEAD", "/blocks/batch?start=13")

	// ------------------------------------------------------------------
	// Addresses, seeds, one address's balance
	// ------------------------------------------------------------------
	p.get("every address that holds something", "/addresses")
	p.with("POST", "the same with POST", "/addresses")
	p.get("the seeds", "/peers")
	p.get("the seeds, with a question", "/peers?all=1")
	for _, question := range []string{
		"address=" + ada, "address=" + ben, "address=" + testAddress("dora"), "address=" + testAddress("nobody"),
		"", "address=", "address=" + ada + "%20", "address=%20" + ada, "address=" + ada + "&address=" + ben,
		"address=%3Cscript%3E%26", "address=%ff%fe", "address=%e2%82", "address=a%00b", "address=caf%C3%A9",
		"address=%E2%80%A8", "address=a+b", "address=%22quoted%22%5C", "address=%ef%bf%bd",
	} {
		target := "/audit"
		if question != "" {
			target += "?" + question
		}
		p.get("one address's balance: "+question, target)
	}
	p.with("POST", "one address's balance with POST", "/audit?address="+ada)

	// ------------------------------------------------------------------
	// The coins of an address
	// ------------------------------------------------------------------
	p.get("the coins of an address", "/utxos?address="+ada)
	p.get("the coins of another", "/utxos?address="+ben)
	p.get("the coins of an address that holds a coin partly set aside", "/utxos?address="+cy)
	p.get("the coins of an address with spaces round it", "/utxos?address=%20"+ada+"%20")
	p.get("the coins of nobody", "/utxos?address="+testAddress("nobody"))
	p.get("the coins of no address", "/utxos")
	p.get("the coins of an empty address", "/utxos?address=")
	p.with("POST", "the coins of an address with POST", "/utxos?address="+ada)
	p.add(&pagesEvent{Do: "allowances_forgotten", Note: "every caller's allowance of coin lists is whole again"})
	IPTokensMutex.Lock()
	IPTokensMap = make(map[string]*TokenBucket)
	IPTokensMutex.Unlock()
	const list = " HTTP/1.1\r\nHost: node.example:28081\r\n\r\n"
	for n := 1; n <= 11; n++ {
		p.ask("sync", "198.51.100.7:5000", fmt.Sprintf("list %d of eleven asked for at once from one address", n), "GET /utxos?address="+ada+list)
	}
	p.ask("sync", "198.51.100.8:5000", "another address still has its allowance", "GET /utxos?address="+ada+list)
	for n := 1; n <= 11; n++ {
		remote := fmt.Sprintf("[2001:db8:0:1::%d]:5000", n)
		p.ask("sync", remote, fmt.Sprintf("list %d of eleven from eleven addresses of one network", n), "GET /utxos?address="+ada+list)
	}
	p.ask("sync", "[2001:db8:0:2::1]:5000", "an address of the network beside it", "GET /utxos?address="+ada+list)

	// ------------------------------------------------------------------
	// The pool's pages on a node that runs no pool
	// ------------------------------------------------------------------
	p.get("the pool's record", "/pool.json")
	p.get("the pool's record for an address", "/pool.json?address="+ada)
	p.get("the pool's page", "/pool")
	p.get("the pool's page with a slash", "/pool/")

	// ------------------------------------------------------------------
	// A transfer handed in
	// ------------------------------------------------------------------
	transfer := w.spend("ada", cvn("0.25"), "fay")
	text := waitingText(t, transfer)
	if !strings.Contains(text, `"free_will_offering":25000000`) {
		t.Fatalf("set-up: the transfer's fee is not written as expected: %s", text)
	}
	p.with("GET", "a transfer asked for and not handed in", "/transaction")
	p.with("PUT", "a transfer handed in with PUT", "/transaction")
	p.with("OPTIONS", "what may be asked, of handing a transfer in", "/transaction")
	p.post("nothing handed in", pagesStranger, "/transaction", "")
	p.post("something that is no transfer", pagesStranger, "/transaction", "not a transfer")
	p.post("a list where a transfer belongs", pagesStranger, "/transaction", "[]")
	p.post("a transfer with nothing in it", pagesStranger, "/transaction", "{}")
	p.post("a transfer with more after it", pagesStranger, "/transaction", text+"{}")
	p.post("a transfer cut short", pagesStranger, "/transaction", text[:len(text)/2])
	p.post("a transfer whose fee was changed after signing", pagesStranger, "/transaction", strings.Replace(text, `"free_will_offering":25000000`, `"free_will_offering":25000001`, 1))
	p.post("a body larger than may be handed in", pagesStranger, "/transaction", `{"tx_id":"`+strings.Repeat("a", 256*1024)+`"}`)
	p.post("a body exactly as large as may be handed in, and no transfer", pagesStranger, "/transaction", `{"tx_id":"`+strings.Repeat("a", 256*1024-12)+`"}`)
	p.add(&pagesEvent{Do: "refuse", Address: "198.51.100.66", Note: "an address is refused"})
	banPeer("198.51.100.66", "was refused by the answer tool")
	p.add(&pagesEvent{Do: "refuse", Address: "2001:db8:66::1", Note: "and one more, whose whole network is refused with it"})
	banPeer("2001:db8:66::1", "was refused by the answer tool")
	if !peerIsBanned("198.51.100.66") || !peerIsBanned("2001:db8:66::2") {
		t.Fatal("set-up: the addresses are not refused")
	}
	p.post("a transfer from an address that is refused", "198.51.100.66:999", "/transaction", text)
	p.post("a transfer from another address of a network that is refused", "[2001:db8:66::2]:999", "/transaction", text)
	p.ask("sync", "198.51.100.66:999", "a refused address may still look", "GET /tip HTTP/1.1\r\nHost: node.example:28081\r\n\r\n")
	p.ask("sync", "198.51.100.66:999", "and may still ask what may be asked", "OPTIONS /transaction HTTP/1.1\r\nHost: node.example:28081\r\n\r\n")
	p.post("the transfer, from a stranger", pagesStranger, "/transaction", text)
	p.post("the same transfer again", pagesStranger, "/transaction", text)
	p.post("the same again from this machine", "127.0.0.1:50000", "/transaction", text)
	p.post("another transfer of the same coin that pays less", pagesStranger, "/transaction", waitingText(t, w.spend("ada", cvn("0.125"), "gil")))
	second := w.spend("ada", cvn("0.5"), "gil")
	p.post("another of the same coin that pays more", pagesStranger, "/transaction", waitingText(t, second))
	p.get("the coins of the address, with one about to be spent", "/utxos?address="+ada)
	p.get("its balance is as it was", "/audit?address="+ada)

	// ------------------------------------------------------------------
	// The chain moves
	// ------------------------------------------------------------------
	p.block("a block with the waiting transfer", "hal", []Transaction{second})
	p.get("the newest block in short, after it", "/tip")
	p.get("the newest block in full, after it", "/block")
	p.get("every address, after it", "/addresses")
	p.get("the payer's coins, after it", "/utxos?address="+ada)
	p.get("the payer's balance, after it", "/audit?address="+ada)
	p.get("the receiver's balance, after it", "/audit?address="+testAddress("gil"))
	p.get("blocks from the newest", "/blocks/batch?start=14")
	p.block("a block with only its reward", "hal", nil)
	p.get("every address, after a block with only its reward", "/addresses")
	p.get("the miner's balance", "/audit?address="+w.key("hal").Address)

	backgroundWork.Wait()
	StateMutex.Lock()
	removed := rollbackChainToHeightLocked(13)
	StateMutex.Unlock()
	if len(removed) != 2 {
		t.Fatalf("set-up: %d blocks came off, not 2", len(removed))
	}
	backgroundWork.Wait()
	w.at = GetLatestBlockInternal().Timestamp
	p.add(&pagesEvent{Do: "rollback", Height: 13, Note: "the two blocks are taken off"})
	p.get("the newest block in short, with the blocks off", "/tip")
	p.get("every address, with the blocks off", "/addresses")
	p.get("the payer's balance, with the blocks off", "/audit?address="+ada)
	p.get("the payer's coins, with the transfer waiting again", "/utxos?address="+ada)
	p.get("the identifier of a block that is gone", "/blockhash?height=14")

	// ------------------------------------------------------------------
	// Races, and the small page
	// ------------------------------------------------------------------
	p.statusFrom("the small page before races are counted", "127.0.0.1:50000", "127.0.0.1:38080")
	beginCountingRaces(13)
	blockRaces.Lock()
	blockRaces.since = time.Unix(1790000000, 0)
	blockRaces.Unlock()
	p.add(&pagesEvent{Do: "races_begin", Height: 13, Since: 1790000000})
	p.get("the newest block in full, with races counted from here", "/block")
	p.block("one more block", "hal", nil)
	p.block("and another", "hal", nil)
	race := func(note string, height, tip int64, kept, lost string) {
		said := pagesPrinted(t, func() { noteBlockRace(height, tip, kept, lost) })
		p.add(&pagesEvent{Do: "race", Note: note, Height: height, Tip: tip, Kept: kept, Lost: lost, Said: &said})
	}
	race("a race at the newest height", 15, 15, strings.Repeat("a", 64), strings.Repeat("b", 64))
	race("the same race heard of again", 15, 15, strings.Repeat("a", 64), strings.Repeat("b", 64))
	race("a race one below", 14, 15, "short", strings.Repeat("c", 64))
	p.get("the newest block in full, after two races", "/block")
	p.block("a block after the races", "hal", nil)
	p.block("and one more", "hal", nil)
	p.get("the newest block in full, with more blocks than races", "/block")
	p.statusFrom("the small page, with more blocks than races", "203.0.113.5:40000", "node.example:38080")
	CustomMinerAddress = "  " + ada + "\n"
	p.add(&pagesEvent{Do: "miner_address", Address: CustomMinerAddress})
	p.statusFrom("the small page, asked from this machine by its number", "127.0.0.1:50000", "127.0.0.1:38080")
	p.statusFrom("asked from this machine by name", "127.0.0.1:50000", "localhost:38080")
	p.statusFrom("by name in capitals and without a port", "127.0.0.1:50000", "LocalHost")
	p.statusFrom("by its other number", "[::1]:50000", "[::1]:38080")
	p.statusFrom("by another of its own numbers", "127.0.0.9:50000", "127.9.9.9")
	p.statusFrom("from this machine under a name that is not its own", "127.0.0.1:50000", "evil.example:38080")
	p.statusFrom("from this machine under a name that begins like its own", "127.0.0.1:50000", "localhost.evil.example")
	p.statusFrom("from another machine, by this machine's name", "203.0.113.5:40000", "localhost:38080")
	p.statusFrom("from another machine", "203.0.113.5:40000", "node.example:38080")
	p.ask("status", "127.0.0.1:50000", "with no host named", "GET /status HTTP/1.0\r\n\r\n")
	p.ask("status", "127.0.0.1:50000", "the small page with POST", "POST /status HTTP/1.1\r\nHost: localhost\r\nContent-Length: 0\r\n\r\n")
	p.ask("status", "127.0.0.1:50000", "the small page with a question", "GET /status?x=1 HTTP/1.1\r\nHost: localhost\r\n\r\n")
	p.ask("status", "127.0.0.1:50000", "the small page with a slash", "GET /status/ HTTP/1.1\r\nHost: localhost\r\n\r\n")
	p.ask("status", "127.0.0.1:50000", "another page of the small set", "GET / HTTP/1.1\r\nHost: localhost\r\n\r\n")
	p.ask("status", "127.0.0.1:50000", "a page of the first set asked of the small set", "GET /tip HTTP/1.1\r\nHost: localhost\r\n\r\n")
	p.ask("status", "127.0.0.1:50000", "two slashes, of the small set", "GET //status HTTP/1.1\r\nHost: localhost\r\n\r\n")
	p.ask("status", "127.0.0.1:50000", "what may be asked, of the small page", "OPTIONS /status HTTP/1.1\r\nHost: localhost\r\n\r\n")

	// ------------------------------------------------------------------
	// Down a real connection
	// ------------------------------------------------------------------
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	// The limits of serveHTTP, which starts its own server and never
	// gives it back.
	server := &http.Server{
		Handler:           p.sync,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
	}
	var stopped atomic.Bool
	go func() { _ = server.Serve(listener); stopped.Store(true) }()
	t.Cleanup(func() { _ = server.Close() })
	address := listener.Addr().String()
	host := "Host: node.example\r\n"
	p.wire(address, "the newest block in short", "GET /tip HTTP/1.1\r\n"+host+"\r\n")
	p.wire(address, "the same, and the caller says it will hang up", "GET /tip HTTP/1.1\r\n"+host+"Connection: close\r\n\r\n")
	p.wire(address, "the same as an old program asks", "GET /tip HTTP/1.0\r\n\r\n")
	p.wire(address, "an old program that asks to be kept on the line", "GET /tip HTTP/1.0\r\nConnection: keep-alive\r\n\r\n")
	p.wire(address, "no host named by a program that must name one", "GET /tip HTTP/1.1\r\n\r\n")
	p.wire(address, "two hosts named", "GET /tip HTTP/1.1\r\n"+host+host+"\r\n")
	p.wire(address, "with HEAD", "HEAD /tip HTTP/1.1\r\n"+host+"\r\n")
	p.wire(address, "a page that is not there, with HEAD", "HEAD /nothing HTTP/1.1\r\n"+host+"\r\n")
	p.wire(address, "two requests one after the other", "GET /tip HTTP/1.1\r\n"+host+"\r\nGET /blockhash?height=1 HTTP/1.1\r\n"+host+"\r\n")
	p.wire(address, "three, the second saying it will hang up", "GET /tip HTTP/1.1\r\n"+host+"\r\nGET /blockhash?height=1 HTTP/1.1\r\n"+host+"Connection: close\r\n\r\nGET /tip HTTP/1.1\r\n"+host+"\r\n")
	p.wire(address, "nothing at all", "")
	p.wire(address, "half a line", "GET /tip HT")
	p.wire(address, "a line that is no request", "hello\r\n\r\n")
	p.wire(address, "a line with too few parts", "GET /tip\r\n\r\n")
	p.wire(address, "a line with too many parts", "GET /tip HTTP/1.1 more\r\n"+host+"\r\n")
	p.wire(address, "a version that does not exist", "GET /tip HTTP/3.0\r\n"+host+"\r\n")
	p.wire(address, "a version written wrongly", "GET /tip HTTP/1.x\r\n"+host+"\r\n")
	p.wire(address, "version 2 asked for in plain words", "GET /tip HTTP/2.0\r\n"+host+"\r\n")
	p.wire(address, "the method in small letters", "get /tip HTTP/1.1\r\n"+host+"\r\n")
	p.wire(address, "a method nobody knows", "FETCH /tip HTTP/1.1\r\n"+host+"\r\n")
	p.wire(address, "a path that does not begin with a slash", "GET tip HTTP/1.1\r\n"+host+"\r\n")
	p.wire(address, "a star for a path", "OPTIONS * HTTP/1.1\r\n"+host+"\r\n")
	p.wire(address, "a star for a path, with GET", "GET * HTTP/1.1\r\n"+host+"\r\n")
	p.wire(address, "the whole address in the request line", "GET http://other.example/tip HTTP/1.1\r\n"+host+"\r\n")
	p.wire(address, "a code in the path that is no code", "GET /t%zzp HTTP/1.1\r\n"+host+"\r\n")
	p.wire(address, "a space in the path", "GET /ti p HTTP/1.1\r\n"+host+"\r\n")
	p.wire(address, "lines that end without a return", "GET /tip HTTP/1.1\nHost: node.example\n\n")
	p.wire(address, "a header line without a colon", "GET /tip HTTP/1.1\r\n"+host+"nonsense\r\n\r\n")
	p.wire(address, "a header whose name has a space", "GET /tip HTTP/1.1\r\n"+host+"Bad Name: x\r\n\r\n")
	p.wire(address, "a header that goes on over two lines", "GET /tip HTTP/1.1\r\n"+host+"X-Long: a\r\n b\r\n\r\n")
	p.wire(address, "headers of 60,000 bytes", "GET /tip HTTP/1.1\r\n"+host+"X-Long: "+strings.Repeat("a", 60000)+"\r\n\r\n")
	p.wire(address, "headers of 80,000 bytes", "GET /tip HTTP/1.1\r\n"+host+"X-Long: "+strings.Repeat("a", 80000)+"\r\n\r\n")
	p.wire(address, "a request line of 80,000 bytes", "GET /"+strings.Repeat("a", 80000)+" HTTP/1.1\r\n"+host+"\r\n")
	p.wire(address, "a transfer handed in", "POST /transaction HTTP/1.1\r\n"+host+fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(text), text))
	p.wire(address, "a transfer handed in, in pieces", "POST /transaction HTTP/1.1\r\n"+host+"Transfer-Encoding: chunked\r\n\r\n"+fmt.Sprintf("%x\r\n%s\r\n%x\r\n%s\r\n0\r\n\r\n", 10, text[:10], len(text)-10, text[10:]))
	p.wire(address, "a transfer handed in after asking whether to go on", "POST /transaction HTTP/1.1\r\n"+host+"Expect: 100-continue\r\n"+fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(text), text))
	p.wire(address, "a body shorter than it says", "POST /transaction HTTP/1.1\r\n"+host+"Content-Length: 500\r\n\r\n{}")
	p.wire(address, "a body with no length said", "POST /transaction HTTP/1.1\r\n"+host+"\r\n{}")
	p.wire(address, "a length that is no number", "POST /transaction HTTP/1.1\r\n"+host+"Content-Length: many\r\n\r\n{}")
	p.wire(address, "two lengths that differ", "POST /transaction HTTP/1.1\r\n"+host+"Content-Length: 2\r\nContent-Length: 3\r\n\r\n{}")
	p.wire(address, "a length below nought", "POST /transaction HTTP/1.1\r\n"+host+"Content-Length: -1\r\n\r\n{}")
	p.wire(address, "a body larger than may be handed in", "POST /transaction HTTP/1.1\r\n"+host+fmt.Sprintf("Content-Length: %d\r\n\r\n", 300000)+strings.Repeat("a", 300000))
	p.wire(address, "a body with a request that takes none, and one after it", "GET /tip HTTP/1.1\r\n"+host+"Content-Length: 5\r\n\r\nhelloGET /blockhash?height=1 HTTP/1.1\r\n"+host+"\r\n")
	p.wire(address, "blocks in a batch, which is a long answer", "GET /blocks/batch?start=0 HTTP/1.1\r\n"+host+"\r\n")
	p.wire(address, "the first page", "GET / HTTP/1.1\r\n"+host+"\r\n")
	p.wire(address, "two slashes before a name", "GET //tip HTTP/1.1\r\n"+host+"\r\n")
	p.wire(address, "the coins of an address", "GET /utxos?address=x HTTP/1.1\r\n"+host+"\r\n")
	tip := "GET /tip HTTP/1.1\r\n"
	next := "GET /blockhash?height=1 HTTP/1.1\r\n" + host + "\r\n"
	for _, c := range [][2]string{
		{"a host with a space in it", tip + "Host: bad host\r\n\r\n"},
		{"an empty host", tip + "Host:\r\n\r\n"},
		{"a host with no space after the colon", tip + "Host:node.example\r\n\r\n"},
		{"a host with a path in it", tip + "Host: node.example/x\r\n\r\n"},
		{"a first header line that begins with a space", tip + " Leading: x\r\n" + host + "\r\n"},
		{"a header value with a control character", tip + host + "X-Odd: a\x01b\r\n\r\n"},
		{"a header value with a tab", tip + host + "X-Odd: a\tb\r\n\r\n"},
		{"a header with no name", tip + host + ": x\r\n\r\n"},
		{"a header name with a letter that is not ASCII", tip + host + "X-\xc3\x89: y\r\n\r\n"},
		{"a header name with an at sign", tip + host + "B@d: y\r\n\r\n"},
		{"a header value that is not ASCII", tip + host + "X-Odd: \xc3\x89\r\n\r\n"},
		{"a header name in small letters", "GET /tip HTTP/1.1\r\nhost: node.example\r\n\r\n"},
		{"a hundred headers", tip + host + strings.Repeat("X-Many: x\r\n", 100) + "\r\n"},
		{"an encoding of the body nobody knows", "POST /transaction HTTP/1.1\r\n" + host + "Transfer-Encoding: gzip\r\n\r\n{}"},
		{"pieces and a length both", "POST /transaction HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked\r\nContent-Length: 2\r\n\r\n2\r\n{}\r\n0\r\n\r\n" + next},
		{"pieces whose size is no number", "POST /transaction HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked\r\n\r\nzz\r\n{}\r\n0\r\n\r\n" + next},
		{"pieces with a note after the size", "POST /transaction HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked\r\n\r\n2;note=1\r\n{}\r\n0\r\n\r\n" + next},
		{"pieces with a header after the last", "POST /transaction HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked\r\n\r\n2\r\n{}\r\n0\r\nX-After: 1\r\n\r\n" + next},
		{"pieces that stop short", "POST /transaction HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked\r\n\r\n5\r\n{}"},
		{"pieces in capitals", "POST /transaction HTTP/1.1\r\n" + host + "Transfer-Encoding: Chunked\r\n\r\n2\r\n{}\r\n0\r\n\r\n" + next},
		{"pieces from an old program", "POST /transaction HTTP/1.0\r\nTransfer-Encoding: chunked\r\n\r\n2\r\n{}\r\n0\r\n\r\n"},
		{"pieces with a request that takes no body, and one after it", tip + host + "Transfer-Encoding: chunked\r\n\r\n5\r\nhello\r\n0\r\n\r\n" + next},
		{"a length with a plus sign", "POST /transaction HTTP/1.1\r\n" + host + "Content-Length: +2\r\n\r\n{}"},
		{"a length with spaces round it", "POST /transaction HTTP/1.1\r\n" + host + "Content-Length:   2  \r\n\r\n{}" + next},
		{"two lengths in one line", "POST /transaction HTTP/1.1\r\n" + host + "Content-Length: 2, 2\r\n\r\n{}"},
		{"the same length twice", "POST /transaction HTTP/1.1\r\n" + host + "Content-Length: 2\r\nContent-Length: 2\r\n\r\n{}" + next},
		{"a length of nought and then another request", "POST /transaction HTTP/1.1\r\n" + host + "Content-Length: 0\r\n\r\n" + next},
		{"a length with a leading nought", "POST /transaction HTTP/1.1\r\n" + host + "Content-Length: 002\r\n\r\n{}" + next},
		{"a body from an old program", "POST /transaction HTTP/1.0\r\nContent-Length: 2\r\n\r\n{}"},
		{"a transfer and then another request", "POST /transaction HTTP/1.1\r\n" + host + "Content-Length: 2\r\n\r\n{}" + next},
		{"asking to go on for something else", tip + host + "Expect: something-else\r\n\r\n"},
		{"asking to go on with a request that has no body", tip + host + "Expect: 100-continue\r\n\r\n"},
		{"asking to go on in capitals", "POST /transaction HTTP/1.1\r\n" + host + "Expect: 100-Continue\r\nContent-Length: 2\r\n\r\n{}"},
		{"asking to go on from an old program", "POST /transaction HTTP/1.0\r\nExpect: 100-continue\r\nContent-Length: 2\r\n\r\n{}"},
		{"hanging up asked for in capitals", tip + host + "Connection: Close\r\n\r\n" + next},
		{"kept on the line and hung up both", tip + host + "Connection: keep-alive, close\r\n\r\n" + next},
		{"something else asked of the connection", tip + host + "Connection: upgrade\r\n\r\n" + next},
		{"version 1.2", "GET /tip HTTP/1.2\r\n" + host + "\r\n"},
		{"version 1.9 without a host", "GET /tip HTTP/1.9\r\n\r\n"},
		{"version 0.9", "GET /tip HTTP/0.9\r\n" + host + "\r\n"},
		{"version 1.1 with a nought before it", "GET /tip HTTP/01.1\r\n" + host + "\r\n"},
		{"the version in small letters", "GET /tip http/1.1\r\n" + host + "\r\n"},
		{"no version", "GET /tip \r\n" + host + "\r\n"},
		{"a method with a character no method has", "G(T /tip HTTP/1.1\r\n" + host + "\r\n"},
		{"no method", " /tip HTTP/1.1\r\n" + host + "\r\n"},
		{"CONNECT", "CONNECT node.example:80 HTTP/1.1\r\n" + host + "\r\n"},
		{"CONNECT to a path", "CONNECT /tip HTTP/1.1\r\n" + host + "\r\n"},
		{"the words that begin version 2", "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"},
		{"a star for a path from an old program", "OPTIONS * HTTP/1.0\r\n\r\n"},
		{"a tab between the parts", "GET\t/tip\tHTTP/1.1\r\n" + host + "\r\n"},
		{"two spaces between the parts", "GET  /tip HTTP/1.1\r\n" + host + "\r\n"},
		{"an empty line before the request", "\r\n" + tip + host + "\r\n"},
		{"two empty lines before the request", "\r\n\r\n" + tip + host + "\r\n"},
		{"words that are no request after a request", tip + host + "\r\nxyz"},
		{"a control character in the path", "GET /ti\x01p HTTP/1.1\r\n" + host + "\r\n"},
		{"a delete character in the path", "GET /ti\x7fp HTTP/1.1\r\n" + host + "\r\n"},
		{"a percent sign alone in the path", "GET /% HTTP/1.1\r\n" + host + "\r\n"},
		{"a percent sign alone in the question", "GET /tip?% HTTP/1.1\r\n" + host + "\r\n"},
		{"an empty path", "GET  HTTP/1.1\r\n" + host + "\r\n"},
		{"a question and no path", "GET ?x HTTP/1.1\r\n" + host + "\r\n"},
		{"a whole address with no path", "GET http://other.example HTTP/1.1\r\n" + host + "\r\n"},
		{"a whole address with another scheme", "GET ftp://other.example/tip HTTP/1.1\r\n" + host + "\r\n"},
		{"a whole address and no host header", "GET http://other.example/tip HTTP/1.1\r\n\r\n"},
		{"blocks in a batch asked for with HEAD", "HEAD /blocks/batch?start=0 HTTP/1.1\r\n" + host + "\r\n"},
		{"blocks in a batch for an old program", "GET /blocks/batch?start=0 HTTP/1.0\r\n\r\n"},
		{"blocks in a batch for an old program that asks to be kept on the line", "GET /blocks/batch?start=0 HTTP/1.0\r\nConnection: keep-alive\r\n\r\n"},
		{"a page that is not there, and then another request", "GET /nothing HTTP/1.1\r\n" + host + "\r\n" + next},
		{"a request that is refused, and then another", "GET /blockhash HTTP/1.1\r\n" + host + "\r\n" + next},
		{"what may be asked, and then another request", "OPTIONS /x HTTP/1.1\r\n" + host + "\r\n" + next},
		{"a transfer of exactly the size that may be handed in", "POST /transaction HTTP/1.1\r\n" + host + fmt.Sprintf("Content-Length: %d\r\n\r\n", 256*1024) + strings.Repeat(" ", 256*1024-2) + "{}" + next},
		{"a transfer one byte larger", "POST /transaction HTTP/1.1\r\n" + host + fmt.Sprintf("Content-Length: %d\r\n\r\n", 256*1024+1) + strings.Repeat(" ", 256*1024-1) + "{}" + next},
		{"a body of twice that with a request that reads none of it", tip + host + fmt.Sprintf("Content-Length: %d\r\n\r\n", 512*1024) + strings.Repeat(" ", 512*1024) + next},
		{"a body of just under that size with a request that reads none of it", tip + host + fmt.Sprintf("Content-Length: %d\r\n\r\n", 256*1024) + strings.Repeat(" ", 256*1024) + next},
		{"a body one byte over with a request that reads none of it", tip + host + fmt.Sprintf("Content-Length: %d\r\n\r\n", 256*1024+1) + strings.Repeat(" ", 256*1024+1) + next},
	} {
		p.wire(address, c[0], c[1])
	}
	for _, c := range [][2]string{
		{"a whole address with a number in brackets", "GET http://[::1]:80/tip HTTP/1.1\r\n" + host + "\r\n"},
		{"a whole address with a number in brackets that is no number", "GET http://[::g]/tip HTTP/1.1\r\n" + host + "\r\n"},
		{"a whole address with a bracket never closed", "GET http://[::1/tip HTTP/1.1\r\n" + host + "\r\n"},
		{"a whole address with a port that is no number", "GET http://other.example:port/tip HTTP/1.1\r\n" + host + "\r\n"},
		{"a whole address with an empty port", "GET http://other.example:/tip HTTP/1.1\r\n" + host + "\r\n"},
		{"a whole address with a letter of its host written as a code", "GET http://ho%73t/tip HTTP/1.1\r\n" + host + "\r\n"},
		{"a whole address with a name before its host", "GET http://user:pass@other.example/tip HTTP/1.1\r\n" + host + "\r\n"},
		{"a whole address with a caret in its host", "GET http://ho^st/tip HTTP/1.1\r\n" + host + "\r\n"},
		{"a whole address in capitals", "GET HTTP://OTHER.EXAMPLE/tip HTTP/1.1\r\n" + host + "\r\n"},
		{"two slashes and a host with no scheme", "GET //other.example/tip HTTP/1.1\r\n" + host + "\r\n"},
		{"a scheme and a path with no host", "GET x:/tip HTTP/1.1\r\n" + host + "\r\n"},
		{"a scheme and something that is no path", "GET a:b HTTP/1.1\r\n" + host + "\r\n"},
		{"a colon first", "GET ://x HTTP/1.1\r\n" + host + "\r\n"},
		{"a scheme that begins with a digit", "GET 1http://other.example/tip HTTP/1.1\r\n" + host + "\r\n"},
		{"a whole address with a question and no path", "GET http://other.example?x=1 HTTP/1.1\r\n" + host + "\r\n"},
		{"pieces whose size line ends without a return", "POST /transaction HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked\r\n\r\n2\n{}\r\n0\r\n\r\n" + next},
		{"a piece not followed by a return and a newline", "POST /transaction HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked\r\n\r\n2\r\n{}xx0\r\n\r\n" + next},
		{"pieces with an empty size", "POST /transaction HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked\r\n\r\n\r\n{}\r\n0\r\n\r\n" + next},
		{"pieces with a size of seventeen digits", "POST /transaction HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked\r\n\r\n00000000000000002\r\n{}\r\n0\r\n\r\n" + next},
		{"pieces with a size of sixteen digits", "POST /transaction HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked\r\n\r\n0000000000000002\r\n{}\r\n0\r\n\r\n" + next},
		{"pieces with spaces after the size", "POST /transaction HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked\r\n\r\n2  \r\n{}\r\n0\r\n\r\n" + next},
		{"pieces with a size in capitals", "POST /transaction HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked\r\n\r\nA\r\n{}        \r\n0\r\n\r\n" + next},
		{"pieces whose last has nothing after it", "POST /transaction HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked\r\n\r\n2\r\n{}\r\n0\r\n"},
		{"pieces with a line after the last that is no header", "POST /transaction HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked\r\n\r\n2\r\n{}\r\n0\r\nnonsense\r\n\r\n" + next},
		{"two encodings of the body", "POST /transaction HTTP/1.1\r\n" + host + "Transfer-Encoding: gzip, chunked\r\n\r\n2\r\n{}\r\n0\r\n\r\n"},
		{"the encoding named twice", "POST /transaction HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked\r\nTransfer-Encoding: chunked\r\n\r\n2\r\n{}\r\n0\r\n\r\n"},
		{"pieces and a length that is no number", "POST /transaction HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked\r\nContent-Length: many\r\n\r\n2\r\n{}\r\n0\r\n\r\n"},
		{"an empty length", "POST /transaction HTTP/1.1\r\n" + host + "Content-Length:\r\n\r\n" + next},
		{"a length of twenty digits", "POST /transaction HTTP/1.1\r\n" + host + "Content-Length: 99999999999999999999\r\n\r\n"},
		{"three bytes that are no request after a request", tip + host + "\r\nxyz"},
		{"four bytes that are no request after a request", tip + host + "\r\nwxyz"},
		{"a star for a path with a body", "OPTIONS * HTTP/1.1\r\n" + host + "Content-Length: 5\r\n\r\nhello" + next},
		{"a star for a path with POST and then another request", "POST * HTTP/1.1\r\n" + host + "Content-Length: 0\r\n\r\n" + next},
		{"asking to go on for two things", tip + host + "Expect: 100-continue, other\r\n\r\n" + next},
		{"asking to go on for something else from an old program", "GET /tip HTTP/1.0\r\nExpect: other\r\n\r\n"},
		{"a header with a space before its colon", tip + host + "X-Odd : y\r\n\r\n"},
		{"the host named with a space before its colon", "GET /tip HTTP/1.1\r\nHost : node.example\r\n\r\n"},
		{"a header line of nothing but a colon and a value after the others", tip + host + "X-A: 1\r\n:\r\n\r\n"},
		{"an empty header value", tip + host + "X-Empty:\r\n\r\n" + next},
		{"a request line ending in a return alone", "GET /tip HTTP/1.1\r" + host + "\r\n"},
		{"kept on the line asked for by a new program", tip + host + "Connection: keep-alive\r\n\r\n" + next},
		{"hanging up asked for among other words", tip + host + "Connection: te, close\r\n\r\n" + next},
		{"hanging up asked for in a second header", tip + host + "Connection: te\r\nConnection: close\r\n\r\n" + next},
		{"a word that only begins like hanging up", tip + host + "Connection: closed\r\n\r\n" + next},
		{"an old program kept on the line by a second header", "GET /tip HTTP/1.0\r\nConnection: te\r\nConnection: keep-alive\r\n\r\n" + "GET /blockhash?height=1 HTTP/1.0\r\n\r\n"},
		{"an old program that asks both to be kept and to hang up", "GET /tip HTTP/1.0\r\nConnection: keep-alive, close\r\n\r\n" + "GET /blockhash?height=1 HTTP/1.0\r\n\r\n"},
	} {
		p.wire(address, c[0], c[1])
	}
	p.add(&pagesEvent{Do: "allowances_forgotten", Note: "every caller's allowance of coin lists is whole again"})
	IPTokensMutex.Lock()
	IPTokensMap = make(map[string]*TokenBucket)
	IPTokensMutex.Unlock()
	p.wire(address, "the coins of an address eleven times down one connection", strings.Repeat("GET /utxos?address=y HTTP/1.1\r\n"+host+"\r\n", 11))
	// An answer of exactly 2,048 bytes, and one of a byte more: the web
	// server says how long the first is and sends the second in pieces.
	const emptyAudit = `{"account_status":"VALIDATED_ON_CHAIN","address":"","balance":0,"balance_units":0,"exists":false}` + "\n"
	long := func(size int) string { return "/audit?address=" + strings.Repeat("a", size-len(emptyAudit)) }
	for _, c := range [][2]string{
		{"asking to go on with a body the page does not read", tip + host + "Expect: 100-continue\r\nContent-Length: 5\r\n\r\nhello" + next},
		{"asking to go on with a transfer handed in the wrong way", "PUT /transaction HTTP/1.1\r\n" + host + "Expect: 100-continue\r\nContent-Length: 2\r\n\r\n{}" + next},
		{"asking to go on with a transfer in pieces", "POST /transaction HTTP/1.1\r\n" + host + "Expect: 100-continue\r\nTransfer-Encoding: chunked\r\n\r\n2\r\n{}\r\n0\r\n\r\n" + next},
		{"HEAD from an old program", "HEAD /tip HTTP/1.0\r\n\r\n"},
		{"two slashes with HEAD", "HEAD //tip HTTP/1.1\r\n" + host + "\r\n" + next},
		{"two slashes with POST", "POST //tip HTTP/1.1\r\n" + host + "Content-Length: 0\r\n\r\n" + next},
		{"an old program kept on the line asks twice", "GET /tip HTTP/1.0\r\nConnection: keep-alive\r\n\r\nGET /blockhash?height=1 HTTP/1.0\r\nConnection: keep-alive\r\n\r\n"},
		{"an old program asks twice without asking to be kept on the line", "GET /tip HTTP/1.0\r\n\r\nGET /blockhash?height=1 HTTP/1.0\r\n\r\n"},
		{"an answer of 2,048 bytes", "GET " + long(2048) + " HTTP/1.1\r\n" + host + "\r\n" + next},
		{"an answer of 2,049 bytes", "GET " + long(2049) + " HTTP/1.1\r\n" + host + "\r\n" + next},
		{"an answer of 2,048 bytes asked for with HEAD", "HEAD " + long(2048) + " HTTP/1.1\r\n" + host + "\r\n" + next},
		{"an answer of 2,049 bytes asked for with HEAD", "HEAD " + long(2049) + " HTTP/1.1\r\n" + host + "\r\n" + next},
		{"an answer of 2,048 bytes for an old program kept on the line", "GET " + long(2048) + " HTTP/1.0\r\nConnection: keep-alive\r\n\r\n" + next},
		{"an answer of 2,049 bytes for an old program kept on the line", "GET " + long(2049) + " HTTP/1.0\r\nConnection: keep-alive\r\n\r\n" + next},
		{"an answer of 2,049 bytes, the caller saying it will hang up", "GET " + long(2049) + " HTTP/1.1\r\n" + host + "Connection: close\r\n\r\n"},
		{"the small page's name asked of the first set", "GET /status HTTP/1.1\r\n" + host + "\r\n"},
	} {
		p.wire(address, c[0], c[1])
	}
	// How large the lines before a body may be, found by trying.
	padded := func(size int) string {
		open := tip + host + "X-Long: "
		return open + strings.Repeat("a", size-len(open)-4) + "\r\n\r\n"
	}
	fits := func(size int) bool {
		conn, err := net.DialTimeout("tcp", address, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
		_, _ = io.WriteString(conn, padded(size))
		_ = conn.(*net.TCPConn).CloseWrite()
		came, _ := io.ReadAll(conn)
		return strings.HasPrefix(string(came), "HTTP/1.1 200 ")
	}
	low, high := 60000, 80000
	if !fits(low) || fits(high) {
		t.Fatal("set-up: the limit is not between 60,000 and 80,000 bytes")
	}
	for high-low > 1 {
		middle := (low + high) / 2
		if fits(middle) {
			low = middle
		} else {
			high = middle
		}
	}
	p.wire(address, fmt.Sprintf("a request of %d bytes before its body, the largest that is read", low), padded(low))
	p.wire(address, fmt.Sprintf("a request of %d bytes before its body", high), padded(high))
	p.wire(address, fmt.Sprintf("a request of %d bytes before its body, and another after it", low), padded(low)+next)
	p.wire(address, "a request line that alone is the largest that is read", "GET /"+strings.Repeat("a", low-len("GET / HTTP/1.1\r\n"+host+"\r\n"))+" HTTP/1.1\r\n"+host+"\r\n")
	if stopped.Load() {
		t.Fatal("set-up: the web server stopped while it was asked")
	}

	// A few more, each for a rule that had no answer yet.
	p.get("quotes in a question that is sent on", `//tip?"q"='x'&<y>`)
	p.ask("status", "127.0.0.1:50000", "the small page by this machine's name in a whole address, under another host", "GET http://localhost/status HTTP/1.1\r\nHost: evil.example\r\n\r\n")
	p.ask("status", "127.0.0.1:50000", "the small page by another name in a whole address, under this machine's name", "GET http://evil.example/status HTTP/1.1\r\nHost: localhost\r\n\r\n")
	p.statusFrom("by its other number in brackets and no port", "[::1]:50000", "[::1]")
	p.statusFrom("by its number and a port that is no number", "127.0.0.1:50000", "127.0.0.1:x")
	p.add(&pagesEvent{Do: "refuse", Address: "127.0.0.9", Note: "an address of this machine is refused, if it can be"})
	banPeer("127.0.0.9", "was refused by the answer tool")
	p.post("a transfer that is no transfer from an address of this machine that is refused", "127.0.0.9:999", "/transaction", "{}")
	for _, c := range [][2]string{
		{"a length one past the largest", "POST /transaction HTTP/1.1\r\n" + host + "Content-Length: 9223372036854775808\r\n\r\n{}"},
		{"the largest length", "POST /transaction HTTP/1.1\r\n" + host + "Content-Length: 9223372036854775807\r\n\r\n{}"},
		{"a word that only ends like hanging up", tip + host + "Connection: xclose\r\n\r\n" + next},
		{"hanging up asked for after a tab", tip + host + "Connection: te,\tclose\r\n\r\n" + next},
		{"header names in small letters", "POST /transaction HTTP/1.1\r\nhost: node.example\r\ncontent-length: 2\r\n\r\n{}" + next},
		{"header names in capitals", "POST /transaction HTTP/1.1\r\nHOST: node.example\r\nCONTENT-LENGTH: 2\r\n\r\n{}" + next},
		{"pieces asked for in small letters", "POST /transaction HTTP/1.1\r\n" + host + "transfer-encoding: chunked\r\n\r\n2\r\n{}\r\n0\r\n\r\n" + next},
		{"a header that goes on over two lines and matters", "POST /transaction HTTP/1.1\r\n" + host + "Content-Length:\r\n 2\r\n\r\n{}" + next},
	} {
		p.wire(address, c[0], c[1])
	}
	// And four more, each for a fault that was put in and not seen.
	p.get("a name in a question that is no escape, before the one asked for", "/audit?%zz=1&address=q")
	for _, c := range [][2]string{
		{"hanging up asked for among the words of a second header", tip + host + "Connection: te\r\nConnection: x, close\r\n\r\n" + next},
		{"a body in pieces of a quarter of a megabyte that the page does not read", tip + host + "Transfer-Encoding: chunked\r\n\r\n" + fmt.Sprintf("%x\r\n", 256*1024) + strings.Repeat(" ", 256*1024) + "\r\n0\r\n\r\n" + next},
		{"a body in pieces a byte longer that the page does not read", tip + host + "Transfer-Encoding: chunked\r\n\r\n" + fmt.Sprintf("%x\r\n", 256*1024+1) + strings.Repeat(" ", 256*1024+1) + "\r\n0\r\n\r\n" + next},
		{"a body in pieces far longer that the page does not read", tip + host + "Transfer-Encoding: chunked\r\n\r\n" + fmt.Sprintf("%x\r\n", 300000) + strings.Repeat(" ", 300000) + "\r\n0\r\n\r\n" + next},
	} {
		p.wire(address, c[0], c[1])
	}
	// What a reader of the Rust version found it doing otherwise than the
	// Go library, in cases nothing above asked.
	p.get("a question of ten thousand parts", "/audit?"+strings.Repeat("x&", 9999)+"address=q")
	p.get("a question of ten thousand and one parts", "/audit?"+strings.Repeat("x&", 10000)+"address=q")
	p.ask("status", "127.0.0.1:50000", "the small page by this machine's name written with a long s", "GET http://localho%C5%BFt:38080/status HTTP/1.1\r\nHost: node.example\r\n\r\n")
	p.ask("status", "127.0.0.1:50000", "the small page by a name that only begins like this machine's", "GET http://localhosts/status HTTP/1.1\r\nHost: node.example\r\n\r\n")
	piece := func(size int) string {
		return "1;" + strings.Repeat("x", size) + "\r\na\r\n"
	}
	sizeLine := func(length int) string {
		return "2;" + strings.Repeat("x", length-4) + "\r\n{}\r\n0\r\n\r\n"
	}
	pieces := "POST /transaction HTTP/1.1\r\n" + host + "Transfer-Encoding: chunked\r\n"
	for _, c := range [][2]string{
		{"five hundred headers", tip + host + strings.Repeat("X-Many: x\r\n", 499) + "\r\n" + next},
		{"five hundred and one headers", tip + host + strings.Repeat("X-Many: x\r\n", 500) + "\r\n" + next},
		{"an empty line after a transfer, before the next request", "POST /transaction HTTP/1.1\r\n" + host + "Content-Length: 2\r\n\r\n{}\r\n" + next},
		{"two empty lines after a transfer", "POST /transaction HTTP/1.1\r\n" + host + "Content-Length: 2\r\n\r\n{}\r\n\r\n" + next},
		{"three empty lines after a transfer", "POST /transaction HTTP/1.1\r\n" + host + "Content-Length: 2\r\n\r\n{}\r\n\r\n\r\n" + next},
		{"newlines alone after a transfer", "POST /transaction HTTP/1.1\r\n" + host + "Content-Length: 2\r\n\r\n{}\n\n\n\n" + next},
		{"an empty line after a request that is no transfer", tip + host + "\r\n\r\n" + next},
		{"pieces that say a length will follow them", pieces + "Trailer: Content-Length\r\n\r\n2\r\n{}\r\n0\r\n\r\n" + next},
		{"pieces that say the encoding will follow them, among others", pieces + "Trailer: X-After, transfer-encoding\r\n\r\n2\r\n{}\r\n0\r\n\r\n" + next},
		{"pieces that say a header of their own will follow them", pieces + "Trailer: X-After\r\n\r\n2\r\n{}\r\n0\r\nX-After: 1\r\n\r\n" + next},
		{"a length said to follow a body that is not in pieces", "POST /transaction HTTP/1.1\r\n" + host + "Trailer: Content-Length\r\nContent-Length: 2\r\n\r\n{}" + next},
		{"a header with no name after the last piece", pieces + "\r\n2\r\n{}\r\n0\r\n: x\r\n\r\n" + next},
		{"a header whose name has a space after the last piece", pieces + "\r\n2\r\n{}\r\n0\r\nbad name: x\r\n\r\n" + next},
		{"a header over two lines after the last piece", pieces + "\r\n2\r\n{}\r\n0\r\nX: a\r\n b\r\n\r\n" + next},
		{"headers after the last piece that end without returns", pieces + "\r\n2\r\n{}\r\n0\r\nX: a\n\n" + next},
		{"a blank before the note after the size of a piece", pieces + "\r\n2 ;x\r\n{}\r\n0\r\n\r\n" + next},
		{"a blank before the size of a piece", pieces + "\r\n 2\r\n{}\r\n0\r\n\r\n" + next},
		{"a tab after the size of a piece", pieces + "\r\n2\t\r\n{}\r\n0\r\n\r\n" + next},
		{"the line of a piece exactly as long as is read ahead", pieces + "\r\n" + sizeLine(4096) + next},
		{"the line of a piece a byte longer", pieces + "\r\n" + sizeLine(4097) + next},
		{"thirty-three pieces of one byte with long notes", pieces + "\r\n" + strings.Repeat(piece(500), 33) + "0\r\n\r\n" + next},
		{"thirty-four pieces of one byte with long notes", pieces + "\r\n" + strings.Repeat(piece(500), 34) + "0\r\n\r\n" + next},
		{"an old program kept on the line with a long body the page does not read", "GET /tip HTTP/1.0\r\nConnection: keep-alive\r\n" + fmt.Sprintf("Content-Length: %d\r\n\r\n", 300000) + strings.Repeat(" ", 300000) + next},
		{"an old program kept on the line that hands in too much", "POST /transaction HTTP/1.0\r\nConnection: keep-alive\r\n" + fmt.Sprintf("Content-Length: %d\r\n\r\n", 256*1024+1) + strings.Repeat(" ", 256*1024+1) + next},
		{"an old program kept on the line with CONNECT", "CONNECT /nothing HTTP/1.0\r\nConnection: keep-alive\r\n\r\n" + next},
		{"a body shorter than it says that the page does not read", tip + host + "Content-Length: 500\r\n\r\nhello"},
		{"asking to go on, and then a transfer shorter than it says", "POST /transaction HTTP/1.1\r\n" + host + "Expect: 100-continue\r\nContent-Length: 500\r\n\r\n{}"},
		{"CONNECT to a page with a long body that is not sent", "CONNECT /tip HTTP/1.1\r\n" + host + "Content-Length: 300000\r\n\r\n"},
		{"CONNECT to a page with a short body", "CONNECT /tip HTTP/1.1\r\n" + host + "Content-Length: 5\r\n\r\nhello" + next},
		{"a whole address with two colons in its host", "GET http://a:1:2/tip HTTP/1.1\r\n" + host + "\r\n"},
		{"a whole address of another scheme with two colons in its host", "GET ftp://a:1:2/tip HTTP/1.1\r\n" + host + "\r\n"},
		{"CONNECT to a host with two colons", "CONNECT a:b:80 HTTP/1.1\r\n" + host + "\r\n"},
		{"a whole address with a bracket inside its host", "GET http://x[::1]/tip HTTP/1.1\r\n" + host + "\r\n"},
		{"a whole address with two numbers in brackets", "GET http://[::1][::2]/tip HTTP/1.1\r\n" + host + "\r\n"},
		{"a whole address with a zone that has no name", "GET http://[fe80::1%25]/tip HTTP/1.1\r\n" + host + "\r\n"},
		{"a whole address with a zone", "GET http://[fe80::1%25eth0]/tip HTTP/1.1\r\n" + host + "\r\n"},
		{"a whole address with a slash written as a code in its zone", "GET http://[fe80::1%25a%2Fb]/tip HTTP/1.1\r\n" + host + "\r\n"},
		{"a whole address with a caret in its zone", "GET http://[fe80::1%25a^b]/tip HTTP/1.1\r\n" + host + "\r\n"},
		{"a whole address with a number of four parts in brackets", "GET http://[1.2.3.4]/tip HTTP/1.1\r\n" + host + "\r\n"},
		{"a host that goes on over a line of blanks", "GET /tip HTTP/1.1\r\nHost: node.example\r\n \r\n\r\n"},
		{"an encoding that goes on over a line of blanks", pieces + " \r\n\r\n2\r\n{}\r\n0\r\n\r\n"},
		{"a first header line that begins with a blank and is long", tip + " " + strings.Repeat("a", 100) + "\r\n" + host + "\r\n"},
		{"a first header line that begins with a blank and is eighty bytes", tip + " " + strings.Repeat("a", 79) + "\r\n" + host + "\r\n"},
		{"a first header line that begins with a blank and is eighty-one bytes", tip + " " + strings.Repeat("a", 80) + "\r\n" + host + "\r\n"},
		{"version 0.9 with an encoding nobody knows", "GET /tip HTTP/0.9\r\n" + host + "Transfer-Encoding: gzip\r\n\r\n"},
		{"version 2.0 with an encoding nobody knows", "GET /tip HTTP/2.0\r\n" + host + "Transfer-Encoding: gzip\r\n\r\n"},
		{"a line that is no request and then two more", "hello\r\n" + strings.Repeat("X-Long: "+strings.Repeat("a", 990)+"\r\n", 2) + "\r\n"},
		{"a request and then a line that goes on too long with no end", tip + host + "X-Long: " + strings.Repeat("a", 80000)},
	} {
		p.wire(address, c[0], c[1])
	}
	// ------------------------------------------------------------------
	// Balances of every size
	// ------------------------------------------------------------------
	// Coins are written straight into the file, as no block could make
	// them, to see how the pages write amounts very small and very large,
	// and what they make of a record that is not as a node writes it.
	written := [][2]string{
		{"TXS1_0", `{"amount":1,"recipient":"one unit"}`},
		{"TXS2_0", `{"amount":99,"recipient":"ninety-nine units"}`},
		{"TXS3_0", `{"amount":100,"recipient":"a hundred units"}`},
		{"TXS4_0", `{"amount":101,"recipient":"a hundred and one units"}`},
		{"TXS5_0", `{"amount":12345678,"recipient":"eight digits"}`},
		{"TXS6_0", `{"amount":123456789012345678,"recipient":"eighteen digits"}`},
		{"TXS7_0", `{"amount":9007199254740993,"recipient":"past what a float holds"}`},
		{"TXS8_0", `{"amount":9223372036854775807,"recipient":"the most"}`},
		{"TXS9_0", `{"amount":9223372036854775807,"recipient":"more than the most"}`},
		{"TXS9_1", `{"amount":5,"recipient":"more than the most"}`},
		{"TXSA_0", `{"amount":7,"recipient":"  spaces round it  "}`},
		{"TXSB_0", `{"amount":7,"recipient":"<b>&\"quoted\"</b>"}`},
		{"TXSC_0", `{"amount":7,"recipient":""}`},
		{"TXSD_0", `{"amount":30000,"held":40000,"recipient":"with some set aside"}`},
		{"TXSE_0", `{"amount":0,"held":50000,"recipient":"all of it set aside"}`},
		{"TXSF_0", `not a record`},
		{"TXSG_0", `{"amount":-5,"recipient":"less than nothing"}`},
		{"TXSH_0", `{"amount":1.5,"recipient":"a fraction"}`},
		{"TXSI_0", `{"amount":2e4,"recipient":"an exponent"}`},
		{"TXSJ_0", `{"amount":20000,"held":-1,"recipient":"less than nothing set aside"}`},
		{"TXSK_0", `{"amount":20000,"recipient":"a coin","more":1}`},
		{"TXSL_0", `{"amount":"20000","recipient":"an amount in quotes"}`},
		{"nounderscore", `{"amount":20000,"recipient":"odd names"}`},
		{"_0", `{"amount":20001,"recipient":"odd names"}`},
		{"TXSM_x", `{"amount":20002,"recipient":"odd names"}`},
		{"TXSN_+1", `{"amount":20003,"recipient":"odd names"}`},
		{"TXSO_-1", `{"amount":20004,"recipient":"odd names"}`},
		{"TXSP_007", `{"amount":20005,"recipient":"odd names"}`},
		{"TXSQ_1_2", `{"amount":20006,"recipient":"odd names"}`},
		{"TXSR_", `{"amount":20007,"recipient":"odd names"}`},
		{"TXSS_99999999999999999999", `{"amount":20008,"recipient":"odd names"}`},
		{"TXST_0", `{"amount":20000,"recipient":"same amount"}`},
		{"TXSU_1", `{"amount":20000,"recipient":"same amount"}`},
		{"TXSU_0", `{"amount":20000,"recipient":"same amount"}`},
		{"TXSV_0", `{"amount":20000,"recipient":"�"}`},
	}
	for _, coin := range written {
		key, record := coin[0], coin[1]
		err := GlobalBoltEngine.Update(func(dbTx *bbolt.Tx) error {
			return dbTx.Bucket(utxoBucket).Put([]byte(key), []byte(record))
		})
		if err != nil {
			t.Fatal(err)
		}
		p.add(&pagesEvent{Do: "coin", Key: key, Record: record})
	}
	RebuildStateBalanceCacheInternal()
	p.add(&pagesEvent{Do: "recount", Note: "the balances are counted afresh from the coins"})
	p.get("every address, with coins of every size", "/addresses")
	p.get("the newest block in full, with more set aside", "/block")
	seen := map[string]bool{}
	asker := 0
	for _, coin := range written {
		var record struct {
			Recipient string `json:"recipient"`
		}
		if json.Unmarshal([]byte(coin[1]), &record) != nil || seen[record.Recipient] {
			continue
		}
		seen[record.Recipient] = true
		asker++
		who := url.QueryEscape(record.Recipient)
		p.get("the balance of: "+record.Recipient, "/audit?address="+who)
		p.ask("sync", fmt.Sprintf("198.51.100.%d:5000", 100+asker), "the coins of: "+record.Recipient, "GET /utxos?address="+who+" HTTP/1.1\r\nHost: node.example:28081\r\n\r\n")
	}
	p.get("the balance of an address written without the spaces round it", "/audit?address=spaces+round+it")
	p.ask("sync", "198.51.100.200:5000", "the coins of an address written without the spaces round it", "GET /utxos?address=spaces+round+it HTTP/1.1\r\nHost: node.example:28081\r\n\r\n")
	p.ask("sync", "198.51.100.210:5000", "the coins of an address that is bytes and no letters, with a coin whose address is the mark for such bytes", "GET /utxos?address=%ff HTTP/1.1\r\nHost: node.example:28081\r\n\r\n")
	p.get("the balance of an address that is bytes and no letters, with such a coin", "/audit?address=%ff")

	if len(answers.Events) < 250 {
		t.Fatalf("only %d events were written", len(answers.Events))
	}
	// Several values of one header, in one order every time.
	for _, event := range answers.Events {
		for _, values := range event.Headers {
			sort.Strings(values)
		}
	}
	writeAnswerFile(t, "pages.json", "What a node answers over HTTP (http_api.go): requests handed to the pages with the status, headers and body of each answer, requests sent down a real connection with every byte that came back, and between them the changes made to what the node holds", answers)
}
