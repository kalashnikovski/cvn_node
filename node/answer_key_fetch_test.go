//go:build answerkey

package node

// THE ANSWER KEY: WHERE BITCOIN'S HEADERS COME FROM
//
// Like answer_key_test.go, this file is not part of the program and is built
// only when asked for by name. It writes down what this program does when it
// fetches Bitcoin's headers (bitcoin_peers.go, and the look-ups of
// anchor_wait.go): the bytes it sends a computer on the Bitcoin network and
// what it makes of the bytes that come back, how it reads a page of blocks
// from a block explorer, what a follower does round by round with a
// computer and an explorer that stand in on this machine, and when it takes
// a header two explorers agree on.
//
// Nothing here reaches past this machine. The headers are of a small Bitcoin
// of the tool's own, made the same way every time.
//
// To write the file:
//
//	CVN_ANSWER_KEY_DIR=FOLDER go test -tags answerkey -run 'TestWriteTheBitcoinFetchingAnswers$' -count=1 ./node/

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type fetchText struct {
	Text    string `json:"text"`
	Trimmed string `json:"trimmed"`
	Number  int64  `json:"number"`
	Read    bool   `json:"read"`
}

type fetchCount struct {
	Data  string `json:"data"`
	Count string `json:"count"`
	Rest  int    `json:"rest"`
	Read  bool   `json:"read"`
}

type fetchWritten struct {
	Count int    `json:"count"`
	Bytes string `json:"bytes"`
}

type fetchMessage struct {
	Command string `json:"command"`
	Payload string `json:"payload"`
	Bytes   string `json:"bytes"`
}

// fetchPart is a run of bytes: written out, or so many noughts.
type fetchPart struct {
	Hex   string `json:"hex"`
	Zeros int    `json:"zeros"`
}

type fetchReading struct {
	Note    string      `json:"note"`
	Parts   []fetchPart `json:"parts"`
	Command string      `json:"command"`
	// The payload's length and the first bytes of it.
	PayloadLength int    `json:"payload_length"`
	PayloadStart  string `json:"payload_start"`
	Error         string `json:"error"`
}

type fetchPage struct {
	Note    string   `json:"note"`
	Body    string   `json:"body"`
	Read    bool     `json:"read"`
	Headers []string `json:"headers"`
}

type fetchReply struct {
	Count int `json:"count"`
	// The first and the last header of the reply.
	First string `json:"first"`
	Last  string `json:"last"`
	Error string `json:"error"`
}

type fetchPeerCase struct {
	Note string `json:"note"`
	// What the computer sends as soon as it has the caller's greeting, after
	// which it sends no more.
	Script  []fetchPart `json:"script"`
	Asks    int         `json:"asks"`
	Locator []string    `json:"locator"`
	// The answers.
	Connect string       `json:"connect"`
	Replies []fetchReply `json:"replies"`
	// What this program sent, with the moment and the dice of its greeting
	// set to noughts.
	Wrote string `json:"wrote"`
}

type fetchExchange struct {
	Asked string `json:"asked"`
	Reply string `json:"reply"`
}

type fetchAsked struct {
	Path   string `json:"path"`
	Status int    `json:"status"`
	Body   string `json:"body"`
}

type fetchStep struct {
	Note string `json:"note"`
	Act  string `json:"act"`
	// Whether the look-up of computers gives the one that stands in.
	ComputerListed bool `json:"computer_listed"`
	// The answers.
	Tip         int64            `json:"tip"`
	Source      string           `json:"source"`
	Connected   int              `json:"connected"`
	ToTry       int              `json:"to_try"`
	Finds       int              `json:"finds"`
	Connections int              `json:"connections"`
	Computer    []fetchExchange  `json:"computer"`
	Explorer    []fetchAsked     `json:"explorer"`
	Lookups     []followedLookup `json:"lookups"`
}

type fetchFollowScript struct {
	Name        string       `json:"name"`
	Height      int64        `json:"height"`
	StartHeight int64        `json:"start_height"`
	StartHeader string       `json:"start_header"`
	HasExplorer bool         `json:"has_explorer"`
	Steps       []*fetchStep `json:"steps"`
}

type fetchSource struct {
	// What the explorer answers to each of the three questions: a status
	// and a body.
	TipStatus    int    `json:"tip_status"`
	Tip          string `json:"tip"`
	HashStatus   int    `json:"hash_status"`
	Hash         string `json:"hash"`
	HeaderStatus int    `json:"header_status"`
	Header       string `json:"header"`
}

type fetchLookup struct {
	Note    string        `json:"note"`
	Height  int64         `json:"height"`
	Sources []fetchSource `json:"sources"`
	// The order the explorers are let answer in, by their place in the list.
	Order []int `json:"order"`
	// The answers.
	Header string `json:"header"`
	Tip    int64  `json:"tip"`
	Agreed bool   `json:"agreed"`
	// How many explorers had been let answer when the matter was settled.
	SettledAfter int `json:"settled_after"`
}

type fetchAnswers struct {
	PeriodBlocks      int64               `json:"period_blocks"`
	PeriodSeconds     int64               `json:"period_seconds"`
	EasiestBits       uint32              `json:"easiest_bits"`
	AnchorEasiestBits uint32              `json:"anchor_easiest_bits"`
	Texts             []fetchText         `json:"texts"`
	Counts            []fetchCount        `json:"counts"`
	Written           []fetchWritten      `json:"written"`
	Messages          []fetchMessage      `json:"messages"`
	Readings          []fetchReading      `json:"readings"`
	Pages             []fetchPage         `json:"pages"`
	GreetingReply     string              `json:"greeting_reply"`
	Peers             []fetchPeerCase     `json:"peers"`
	Followers         []fetchFollowScript `json:"followers"`
	Lookups           []fetchLookup       `json:"lookups"`
}

// fetchFault names a fault as the Rust side can name it: the program's own
// words where it has some, and one name for every fault of the connection.
func fetchFault(err error) string {
	if err == nil {
		return ""
	}
	switch text := err.Error(); text {
	case "not a Bitcoin message", "message too large", "message damaged on the way",
		"the greeting was not completed", "a reply of headers that cannot be read", "no headers were sent":
		return text
	}
	return "the connection"
}

func fetchBytes(parts []fetchPart) []byte {
	var all []byte
	for _, part := range parts {
		raw, _ := hex.DecodeString(part.Hex)
		all = append(all, raw...)
		all = append(all, make([]byte, part.Zeros)...)
	}
	return all
}

func fetchHex(raw []byte) []fetchPart { return []fetchPart{{Hex: hex.EncodeToString(raw)}} }

// fetchFramed is a message as Bitcoin frames one, made here and not by the
// program, so that the program's own framing is held to something else.
func fetchFramed(command string, payload []byte) []byte {
	head := make([]byte, 24)
	copy(head[0:4], []byte{0xf9, 0xbe, 0xb4, 0xd9})
	copy(head[4:16], command)
	binary.LittleEndian.PutUint32(head[16:20], uint32(len(payload)))
	sum := doubleSHA256(payload)
	copy(head[20:24], sum[:4])
	return append(head, payload...)
}

func fetchJoin(pieces ...[]byte) []byte { return bytes.Join(pieces, nil) }

// fetchSent is what the program writes for one message.
func fetchSent(command string, payload []byte) []byte {
	near, far := net.Pipe()
	done := make(chan []byte)
	go func() {
		all, _ := io.ReadAll(far)
		done <- all
	}()
	peer := &bitcoinPeer{conn: near}
	_ = peer.send(command, payload)
	_ = near.Close()
	return <-done
}

// fetchRead is what the program makes of bytes that arrive, after which the
// other side hangs up.
func fetchRead(data []byte) (string, []byte, error) {
	near, far := net.Pipe()
	go func() {
		_, _ = far.Write(data)
		_ = far.Close()
	}()
	defer near.Close()
	peer := &bitcoinPeer{conn: near}
	return peer.read()
}

// fetchScripted plays a computer that sends `script` as soon as it has the
// caller's greeting, sends no more, and goes on listening. wrote gives what the caller
// sent, once the caller has hung up.
func fetchScripted(t *testing.T, script []byte) (address string, wrote func() []byte) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	heard := make(chan []byte, 1)
	go func() {
		defer listener.Close()
		conn, err := listener.Accept()
		if err != nil {
			heard <- nil
			return
		}
		defer conn.Close()
		// The caller's greeting is taken in before anything is sent. A
		// caller that hangs up on what it is sent may cut the line in a way
		// that loses what it sent just before.
		greeting := make([]byte, 24+101)
		got, _ := io.ReadFull(conn, greeting)
		_, _ = conn.Write(script)
		_ = conn.(*net.TCPConn).CloseWrite()
		rest, _ := io.ReadAll(conn)
		heard <- append(greeting[:got], rest...)
	}()
	return listener.Addr().String(), func() []byte { return <-heard }
}

// fetchMasked sets the moment, the dice and the sum of a greeting to
// noughts: they differ every time.
func fetchMasked(wrote []byte) []byte {
	masked := append([]byte(nil), wrote...)
	if len(masked) >= 24+80 && string(bytes.TrimRight(masked[4:16], "\x00")) == "version" {
		for i := 20; i < 24; i++ {
			masked[i] = 0
		}
		for i := 24 + 12; i < 24+20; i++ {
			masked[i] = 0
		}
		for i := 24 + 72; i < 24+80; i++ {
			masked[i] = 0
		}
	}
	return masked
}

// fetchGreetingReply is what a computer that stands in answers a greeting
// with: its own, its acknowledgement, and a ping.
func fetchGreetingReply() []byte {
	return fetchJoin(fetchFramed("version", make([]byte, 86)), fetchFramed("verack", nil), fetchFramed("ping", []byte{1, 2, 3, 4, 5, 6, 7, 8}))
}

// fetchComputer plays one computer on the Bitcoin network that holds a
// chain, and writes down what it is asked and what it answers.
type fetchComputer struct {
	mu          sync.Mutex
	holding     [][]byte
	exchanges   []fetchExchange
	connections int
	address     string
}

func (c *fetchComputer) hold(headers [][]byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.holding = append([][]byte(nil), headers...)
}

func (c *fetchComputer) taken() ([]fetchExchange, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	exchanges := c.exchanges
	c.exchanges = nil
	if exchanges == nil {
		exchanges = []fetchExchange{}
	}
	return exchanges, c.connections
}

func (c *fetchComputer) answer(payload []byte) []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	known := make(map[[32]byte]int)
	for position, raw := range c.holding {
		header, _ := decodeBitcoinHeader(raw)
		known[header.hash] = position
	}
	from := -1
	if len(payload) >= 4 {
		count, rest, _ := readCount(payload[4:])
		for i := uint64(0); i < count && from < 0 && uint64(len(rest)) >= (i+1)*32; i++ {
			var hash [32]byte
			copy(hash[:], rest[i*32:])
			if position, ok := known[hash]; ok {
				from = position
			}
		}
	}
	reply := new(bytes.Buffer)
	if from < 0 {
		writeCount(reply, 0)
	} else {
		following := c.holding[from+1:]
		if len(following) > bitcoinHeadersPerReply {
			following = following[:bitcoinHeadersPerReply]
		}
		writeCount(reply, len(following))
		for _, raw := range following {
			reply.Write(raw)
			reply.WriteByte(0)
		}
	}
	message := fetchFramed("headers", reply.Bytes())
	c.exchanges = append(c.exchanges, fetchExchange{Asked: hex.EncodeToString(payload), Reply: hex.EncodeToString(message)})
	return message
}

func fetchServeComputer(t *testing.T) *fetchComputer {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	computer := &fetchComputer{address: listener.Addr().String()}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			computer.mu.Lock()
			computer.connections++
			computer.mu.Unlock()
			go func() {
				defer conn.Close()
				peer := &bitcoinPeer{conn: conn}
				for {
					command, payload, err := peer.read()
					if err != nil {
						return
					}
					switch command {
					case "version":
						_, _ = conn.Write(fetchGreetingReply())
					case "getheaders":
						_, _ = conn.Write(computer.answer(payload))
					}
				}
			}()
		}
	}()
	return computer
}

// fetchExplorer plays a block explorer that holds a chain, or answers what
// it is told to, and writes down what it is asked and what it answers.
type fetchExplorer struct {
	mu      sync.Mutex
	start   int64
	holding [][]byte
	// Answers given in place of the ones the chain would give, by path.
	instead map[string]fetchAsked
	asked   []fetchAsked
	server  *httptest.Server
}

func (e *fetchExplorer) hold(headers [][]byte) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.holding = append([][]byte(nil), headers...)
}

func (e *fetchExplorer) say(path string, status int, body string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.instead == nil {
		e.instead = make(map[string]fetchAsked)
	}
	e.instead[path] = fetchAsked{Path: path, Status: status, Body: body}
}

func (e *fetchExplorer) sayNoMore() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.instead = nil
}

func (e *fetchExplorer) taken() []fetchAsked {
	e.mu.Lock()
	defer e.mu.Unlock()
	asked := e.asked
	e.asked = nil
	if asked == nil {
		asked = []fetchAsked{}
	}
	return asked
}

func fetchReversedHex(raw []byte) string {
	reversed := make([]byte, len(raw))
	for i := range raw {
		reversed[i] = raw[len(raw)-1-i]
	}
	return hex.EncodeToString(reversed)
}

// fetchBlockOf is what an explorer says of one block.
func fetchBlockOf(height int64, raw []byte) string {
	return fmt.Sprintf(`{"id":"%s","height":%d,"version":%d,"timestamp":%d,"tx_count":1,"size":285,"weight":1140,"merkle_root":"%s","previousblockhash":"%s","mediantime":%d,"nonce":%d,"bits":%d,"difficulty":1.5}`,
		fetchReversedHex(func() []byte { sum := doubleSHA256(raw); return sum[:] }()), height,
		binary.LittleEndian.Uint32(raw[0:4]), binary.LittleEndian.Uint32(raw[68:72]),
		fetchReversedHex(raw[36:68]), fetchReversedHex(raw[4:36]),
		binary.LittleEndian.Uint32(raw[68:72]), binary.LittleEndian.Uint32(raw[76:80]), binary.LittleEndian.Uint32(raw[72:76]))
}

func (e *fetchExplorer) answer(path string) (int, string) {
	if given, ok := e.instead[path]; ok {
		return given.Status, given.Body
	}
	tip := e.start + int64(len(e.holding)) - 1
	if path == "/blocks/tip/height" {
		return http.StatusOK, strconv.FormatInt(tip, 10)
	}
	top, err := strconv.ParseInt(strings.TrimPrefix(path, "/blocks/"), 10, 64)
	if !strings.HasPrefix(path, "/blocks/") || err != nil || top > tip || top < e.start {
		return http.StatusNotFound, "Block not found"
	}
	var blocks []string
	for height := top; height > top-10 && height >= e.start; height-- {
		blocks = append(blocks, fetchBlockOf(height, e.holding[height-e.start]))
	}
	return http.StatusOK, "[" + strings.Join(blocks, ",") + "]"
}

func fetchServeExplorer(t *testing.T, start int64) *fetchExplorer {
	t.Helper()
	explorer := &fetchExplorer{start: start}
	explorer.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		explorer.mu.Lock()
		status, body := explorer.answer(r.URL.Path)
		explorer.asked = append(explorer.asked, fetchAsked{Path: r.URL.Path, Status: status, Body: hex.EncodeToString([]byte(body))})
		explorer.mu.Unlock()
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(explorer.server.Close)
	return explorer
}

func TestWriteTheBitcoinFetchingAnswers(t *testing.T) {
	savedBlocks, savedSeconds, savedEasiest := bitcoinPeriodBlocks, bitcoinPeriodSeconds, bitcoinEasiestBits
	savedAnchorEasiest, savedStart, savedFind, savedSources := bitcoinAnchorEasiestBits, bitcoinStart, findBitcoinPeers, anchorSources
	const easy uint32 = 0x207fffff
	bitcoinPeriodBlocks, bitcoinPeriodSeconds, bitcoinEasiestBits = 8, 8*600, easy
	bitcoinAnchorEasiestBits = easy
	t.Cleanup(func() {
		bitcoinPeriodBlocks, bitcoinPeriodSeconds, bitcoinEasiestBits = savedBlocks, savedSeconds, savedEasiest
		bitcoinAnchorEasiestBits, bitcoinStart, findBitcoinPeers, anchorSources = savedAnchorEasiest, savedStart, savedFind, savedSources
	})
	answers := fetchAnswers{PeriodBlocks: bitcoinPeriodBlocks, PeriodSeconds: bitcoinPeriodSeconds, EasiestBits: bitcoinEasiestBits, AnchorEasiestBits: bitcoinAnchorEasiestBits}

	made := 5000
	const began int64 = 1790000000
	first := followedMine(&made, [32]byte{}, began, easy, true)
	bitcoinStart = bitcoinStartingBlock{Height: 800, Header: hex.EncodeToString(first)}
	fresh := func() *followedHeaders {
		return &followedHeaders{start: 800, headers: [][]byte{first}, made: &made}
	}
	// Blocks 686 seconds apart leave the target where it is.
	const even = 686

	// ------------------------------------------------------------------
	// Go's own readings of a text
	// ------------------------------------------------------------------
	for _, text := range []string{
		"", " ", "845", " 845\n", "\t845\r\n", "+845", "-845", "-0", "+", "-", "8 45", "845x", "0845", "0x10", "8_45", "1e3", "8.0",
		"9223372036854775807", "9223372036854775808", "-9223372036854775808", "-9223372036854775809",
		"18446744073709551615", "18446744073709551616", "99999999999999999999", "-99999999999999999999",
		// Go reads from the left and stops where a number grows too large:
		// what stands after that is not looked at.
		"99999999999999999999x", "-99999999999999999999x", "99999999999999999999 1", "+18446744073709551616.5",
		"18446744073709551615x", "9223372036854775808x", "-9223372036854775809x", "184467440737095516150", "1844674407370955161x5", "x99999999999999999999",
		"\xc2\xa0845\xc2\xa0", "\xc2\x85845\xe2\x80\x83", "\xe3\x80\x80845\xe2\x80\xa8", "\xe2\x80\x8b845", "845\xef\xbb\xbf", "\v845\f",
		"\xff845", "845\xff", " \xff 845", "845 \xc2", "\xe2\x80 845", "845 \xe2\x80", "\xc2\xa0\xc2", "\xa0845",
		"\xef\xbc\x98\xef\xbc\x94\xef\xbc\x95", "\xd9\xa8\xd9\xa4\xd9\xa5",
	} {
		number, err := strconv.ParseInt(text, 10, 64)
		answers.Texts = append(answers.Texts, fetchText{
			Text: hex.EncodeToString([]byte(text)), Trimmed: hex.EncodeToString([]byte(strings.TrimSpace(text))),
			Number: number, Read: err == nil,
		})
	}

	// ------------------------------------------------------------------
	// Counts
	// ------------------------------------------------------------------
	for _, data := range []string{
		"", "00", "01", "fc", "fcaabb", "fd", "fd01", "fd0100", "fdffff", "fd010203", "fe", "fe010203", "fe01020304", "feffffffff00",
		"ff", "ff01020304050607", "ff0102030405060708", "ffffffffffffffffff", "ffffffffffffffffff0102", "fd0000", "fe00000000", "ff0000000000000000",
	} {
		raw, _ := hex.DecodeString(data)
		count, rest, ok := readCount(raw)
		answers.Counts = append(answers.Counts, fetchCount{Data: data, Count: strconv.FormatUint(count, 10), Rest: len(rest), Read: ok})
	}
	for _, count := range []int{0, 1, 252, 253, 254, 255, 256, 2000, 65535, 65536, 65537, 70000} {
		buffer := new(bytes.Buffer)
		writeCount(buffer, count)
		answers.Written = append(answers.Written, fetchWritten{Count: count, Bytes: hex.EncodeToString(buffer.Bytes())})
	}

	// ------------------------------------------------------------------
	// A message, written and read
	// ------------------------------------------------------------------
	for _, message := range []struct {
		command string
		payload []byte
	}{
		{"verack", nil},
		{"version", make([]byte, 86)},
		{"pong", []byte{1, 2, 3, 4, 5, 6, 7, 8}},
		{"getheaders", bytes.Repeat([]byte{0xab}, 69)},
		{"twelve_bytes", []byte{1}},
		{"more_than_twelve_bytes", []byte{2}},
		{"", []byte{3}},
	} {
		answers.Messages = append(answers.Messages, fetchMessage{
			Command: message.command, Payload: hex.EncodeToString(message.payload),
			Bytes: hex.EncodeToString(fetchSent(message.command, message.payload)),
		})
	}
	reading := func(note string, parts ...fetchPart) {
		command, payload, err := fetchRead(fetchBytes(parts))
		start := payload
		if len(start) > 16 {
			start = start[:16]
		}
		answers.Readings = append(answers.Readings, fetchReading{
			Note: note, Parts: parts, Command: hex.EncodeToString([]byte(command)),
			PayloadLength: len(payload), PayloadStart: hex.EncodeToString(start), Error: fetchFault(err),
		})
	}
	whole := fetchFramed("headers", []byte{0})
	reading("a message as it should be", fetchHex(whole)...)
	reading("no bytes at all")
	reading("a head a byte short", fetchHex(whole[:23])...)
	reading("a head and no payload where one is stated", fetchHex(whole[:24])...)
	reading("a message with no payload", fetchHex(fetchFramed("verack", nil))...)
	reading("two messages, of which the first is read", fetchHex(fetchJoin(fetchFramed("ping", []byte{9}), whole))...)
	wrongMark := append([]byte(nil), whole...)
	wrongMark[3] ^= 1
	reading("another network's mark", fetchHex(wrongMark)...)
	testnetMark := append([]byte{0x0b, 0x11, 0x09, 0x07}, whole[4:]...)
	reading("the mark of Bitcoin's test network", fetchHex(testnetMark)...)
	damaged := append([]byte(nil), whole...)
	damaged[24] ^= 1
	reading("a payload changed on the way", fetchHex(damaged)...)
	wrongSum := append([]byte(nil), whole...)
	wrongSum[23] ^= 1
	reading("a sum changed on the way", fetchHex(wrongSum)...)
	largest := make([]byte, bitcoinLargestMessage)
	largestHead := fetchFramed("headers", largest)[:24]
	reading("the largest message there may be", fetchPart{Hex: hex.EncodeToString(largestHead)}, fetchPart{Zeros: len(largest)})
	tooLarge := append([]byte(nil), largestHead...)
	binary.LittleEndian.PutUint32(tooLarge[16:20], bitcoinLargestMessage+1)
	reading("a message a byte larger than the largest", fetchPart{Hex: hex.EncodeToString(tooLarge)}, fetchPart{Zeros: len(largest) + 1})
	huge := append([]byte(nil), largestHead...)
	binary.LittleEndian.PutUint32(huge[16:20], 0xffffffff)
	reading("a message that states four thousand million bytes", fetchHex(huge)...)
	reading("a payload cut short", fetchHex(fetchFramed("headers", bytes.Repeat([]byte{7}, 100))[:60])...)
	reading("a command of twelve letters", fetchHex(fetchFramed("abcdefghijkl", []byte{1}))...)
	withNought := fetchFramed("ver", []byte{1})
	copy(withNought[4:16], "ver\x00ack\x00\x00\x00\x00\x00")
	reading("a command with a nought in the middle", fetchHex(withNought)...)
	allNoughts := fetchFramed("", []byte{1})
	reading("a command of noughts", fetchHex(allNoughts)...)
	notText := fetchFramed("ab", []byte{1})
	copy(notText[4:16], "\xff\xfe\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00")
	reading("a command that is not text", fetchHex(notText)...)

	// ------------------------------------------------------------------
	// A page of blocks from an explorer
	// ------------------------------------------------------------------
	chain := fresh().grow(30, even)
	block := func(height int64) string { return fetchBlockOf(height, chain.headers[height-800]) }
	page := func(note, body string) {
		entry := fetchPage{Note: note, Body: hex.EncodeToString([]byte(body)), Headers: []string{}}
		// These lines are fromExplorers' own, word for word.
		var blocks []explorerBlock
		if json.Unmarshal([]byte(body), &blocks) == nil && len(blocks) != 0 {
			entry.Read = true
			sort.Slice(blocks, func(a, b int) bool { return blocks[a].Height < blocks[b].Height })
			for _, one := range blocks {
				if raw, ok := one.header(); ok {
					entry.Headers = append(entry.Headers, hex.EncodeToString(raw))
				}
			}
		}
		answers.Pages = append(answers.Pages, entry)
	}
	page("three blocks, highest first", "["+block(803)+","+block(802)+","+block(801)+"]")
	page("three blocks, lowest first", "["+block(801)+","+block(802)+","+block(803)+"]")
	page("three blocks in no order", "["+block(802)+","+block(803)+","+block(801)+"]")
	page("one block", "["+block(801)+"]")
	page("no blocks", "[]")
	page("nothing in place of the list", "null")
	page("one block and not a list", block(801))
	page("a text", `"blocks"`)
	page("a number", "845")
	page("nothing at all", "")
	page("a list that does not end", "["+block(801))
	page("something after the list", "["+block(801)+"] x")
	page("a second list after the first", "["+block(801)+"]["+block(802)+"]")
	page("blank space round the list", " \n["+block(801)+"]\n ")
	page("a number among the blocks", "["+block(801)+",5,"+block(802)+"]")
	page("a text among the blocks", "["+block(801)+`,"x",`+block(802)+"]")
	page("nothing in place of a block", "["+block(801)+",null,"+block(802)+"]")
	page("a list among the blocks", "["+block(801)+",[],"+block(802)+"]")
	page("an empty block", "[{}]")
	page("a block of things not known", `[{"id":"x","extras":{"reward":5,"pool":{"name":"p"}}}]`)
	re := func(body, old, new string) string {
		if !strings.Contains(body, old) {
			t.Fatalf("set-up: %q is not in %q", old, body)
		}
		return strings.Replace(body, old, new, 1)
	}
	raw801 := chain.headers[1]
	version := fmt.Sprintf(`"version":%d`, binary.LittleEndian.Uint32(raw801[0:4]))
	stamp := fmt.Sprintf(`"timestamp":%d`, binary.LittleEndian.Uint32(raw801[68:72]))
	bits := fmt.Sprintf(`"bits":%d`, binary.LittleEndian.Uint32(raw801[72:76]))
	nonce := fmt.Sprintf(`"nonce":%d`, binary.LittleEndian.Uint32(raw801[76:80]))
	previous := `"previousblockhash":"` + fetchReversedHex(raw801[4:36]) + `"`
	merkle := `"merkle_root":"` + fetchReversedHex(raw801[36:68]) + `"`
	one := block(801)
	page("names in capitals", "["+strings.ToUpper(one)+"]")
	page("a name with the long s", "["+re(one, `"timestamp"`, `"time`+"\xc5\xbf"+`tamp"`)+"]")
	page("a name with the Kelvin sign", "["+re(one, `"previousblockhash"`, `"previousbloc`+"\xe2\x84\xaa"+`hash"`)+"]")
	page("the version with a fraction", "["+re(one, version, version+".0")+"]")
	page("the version with an exponent", "["+re(one, version, `"version":1e0`)+"]")
	page("the version as a text", "["+re(one, version, `"version":"1"`)+"]")
	page("the version below nought", "["+re(one, version, `"version":-1`)+"]")
	page("nothing for the version", "["+re(one, version, `"version":null`)+"]")
	page("a version of more than 32 bits", "["+re(one, version, `"version":4294967297`)+"]")
	page("a version of more than 64 bits", "["+re(one, version, `"version":18446744073709551617`)+"]")
	page("the version as true", "["+re(one, version, `"version":true`)+"]")
	page("the date as a text", "["+re(one, stamp, `"timestamp":"1790000686"`)+"]")
	page("the date given twice", "["+re(one, stamp, `"timestamp":5,`+stamp)+"]")
	page("the date given twice, the second time as nothing", "["+re(one, stamp, stamp+`,"timestamp":null`)+"]")
	page("the date below nought", "["+re(one, stamp, `"timestamp":-1`)+"]")
	page("the target with more than 32 bits", "["+re(one, bits, fmt.Sprintf(`"bits":%d`, uint64(binary.LittleEndian.Uint32(raw801[72:76]))+1<<32))+"]")
	page("the target as hex", "["+re(one, bits, `"bits":"207fffff"`)+"]")
	page("a nonce below nought", "["+re(one, nonce, `"nonce":-1`)+"]")
	page("no nonce", "["+re(one, nonce, `"n":0`)+"]")
	page("the hash before in capitals", "["+re(one, previous, strings.ToUpper(previous[:20])+strings.ToUpper(previous[20:]))+"]")
	page("the hash before in capitals, its name as it is", "["+re(one, previous, `"previousblockhash":"`+strings.ToUpper(fetchReversedHex(raw801[4:36]))+`"`)+"]")
	page("the hash before a digit short", "["+re(one, previous, previous[:len(previous)-2]+`"`)+"]")
	page("the hash before two digits short", "["+re(one, previous, previous[:len(previous)-3]+`"`)+"]")
	page("the hash before two digits long", "["+re(one, previous, previous[:len(previous)-1]+`00"`)+"]")
	page("the hash before with a letter that is no digit", "["+re(one, previous, `"previousblockhash":"zz`+fetchReversedHex(raw801[4:36])[2:]+`"`)+"]")
	page("the hash before as a number", "["+re(one, previous, `"previousblockhash":5`)+"]")
	page("nothing for the hash before", "["+re(one, previous, `"previousblockhash":null`)+"]")
	page("no hash before", "["+re(one, previous, `"p":""`)+"]")
	page("the root written with escapes", "["+re(one, merkle, `"merkle_root":"`+"\\"+`u0030`+fetchReversedHex(raw801[36:68])[1:]+`"`)+"]")
	page("the root with a byte that is no text", "["+re(one, merkle, `"merkle_root":"`+"\xff"+fetchReversedHex(raw801[36:68])[1:]+`"`)+"]")
	page("the root with blank space round it", "["+re(one, merkle, `"merkle_root":" `+fetchReversedHex(raw801[36:68])+` "`)+"]")
	page("a block whose hashes cannot be read, between two that can", "["+block(803)+","+re(block(802), `"merkle_root":"`, `"merkle_root":"zz`)+","+block(801)+"]")
	page("the height as a text", "["+re(one, `"height":801`, `"height":"801"`)+"]")
	page("no height, which counts as nought", "["+block(803)+","+re(block(802), `"height":802`, `"h":802`)+","+block(801)+"]")
	page("a height below nought", "["+block(803)+","+re(block(802), `"height":802`, `"height":-802`)+","+block(801)+"]")
	// Blocks of one height, few and many: the order they are offered in.
	page("two blocks of one height among three", "["+re(block(803), `"height":803`, `"height":801`)+","+block(802)+","+block(801)+"]")
	var twelve, fifteen []string
	for height := int64(812); height > 800; height-- {
		twelve = append(twelve, re(block(height), fmt.Sprintf(`"height":%d`, height), fmt.Sprintf(`"height":%d`, 800+height%3)))
	}
	page("twelve blocks of three heights", "["+strings.Join(twelve, ",")+"]")
	for height := int64(815); height > 800; height-- {
		fifteen = append(fifteen, block(height))
	}
	page("fifteen blocks, highest first", "["+strings.Join(fifteen, ",")+"]")

	// ------------------------------------------------------------------
	// A computer on the Bitcoin network that sends what it is told to
	// ------------------------------------------------------------------
	answers.GreetingReply = hex.EncodeToString(fetchGreetingReply())
	locator := [][32]byte{{1}, {2}, {3}}
	headersOf := func(headers [][]byte, countBytes []byte) []byte {
		reply := new(bytes.Buffer)
		reply.Write(countBytes)
		for _, raw := range headers {
			reply.Write(raw)
			reply.WriteByte(0)
		}
		return fetchFramed("headers", reply.Bytes())
	}
	three := chain.headers[1:4]
	peerCase := func(note string, asks int, asked [][32]byte, script ...fetchPart) {
		entry := fetchPeerCase{Note: note, Script: script, Asks: asks, Locator: []string{}, Replies: []fetchReply{}}
		if entry.Script == nil {
			entry.Script = []fetchPart{}
		}
		for _, hash := range asked {
			entry.Locator = append(entry.Locator, hex.EncodeToString(hash[:]))
		}
		address, wrote := fetchScripted(t, fetchBytes(script))
		peer, err := connectBitcoinPeer(address)
		entry.Connect = fetchFault(err)
		if err == nil {
			for i := 0; i < asks; i++ {
				headers, err := peer.headersAfter(asked)
				reply := fetchReply{Count: len(headers), Error: fetchFault(err)}
				if len(headers) > 0 {
					reply.First, reply.Last = hex.EncodeToString(headers[0]), hex.EncodeToString(headers[len(headers)-1])
				}
				entry.Replies = append(entry.Replies, reply)
			}
			// What was sent is given time to arrive before the line is cut.
			time.Sleep(30 * time.Millisecond)
			peer.close()
		}
		entry.Wrote = hex.EncodeToString(fetchMasked(wrote()))
		answers.Peers = append(answers.Peers, entry)
	}
	hello := fetchJoin(fetchFramed("version", make([]byte, 86)), fetchFramed("verack", nil))
	other := fetchFramed("sendheaders", nil)
	peerCase("a greeting and three headers", 1, locator, fetchHex(fetchJoin(hello, headersOf(three, []byte{3})))...)
	peerCase("the acknowledgement before the greeting", 1, locator, fetchHex(fetchJoin(fetchFramed("verack", nil), fetchFramed("version", nil), headersOf(three, []byte{3})))...)
	peerCase("a greeting and no acknowledgement", 0, locator, fetchHex(fetchFramed("version", make([]byte, 86)))...)
	peerCase("an acknowledgement and no greeting", 0, locator, fetchHex(fetchFramed("verack", nil))...)
	peerCase("nothing at all", 0, locator)
	peerCase("a greeting twice", 1, locator, fetchHex(fetchJoin(fetchFramed("version", nil), fetchFramed("version", nil), fetchFramed("verack", nil), headersOf(three, []byte{3})))...)
	peerCase("eighteen other messages before the greeting", 1, locator, fetchHex(fetchJoin(bytes.Repeat(other, 18), hello, headersOf(three, []byte{3})))...)
	peerCase("nineteen other messages before the greeting", 0, locator, fetchHex(fetchJoin(bytes.Repeat(other, 19), fetchFramed("version", nil)))...)
	peerCase("an acknowledgement and nineteen other messages", 0, locator, fetchHex(fetchJoin(fetchFramed("verack", nil), bytes.Repeat(other, 19)))...)
	peerCase("twenty other messages", 0, locator, fetchHex(fetchJoin(bytes.Repeat(other, 20), hello))...)
	peerCase("another network's mark", 0, locator, fetchHex(testnetMark)...)
	peerCase("a greeting changed on the way", 0, locator, fetchHex(fetchJoin(damaged, hello))...)
	peerCase("a greeting in capitals", 0, locator, fetchHex(fetchJoin(fetchFramed("VERSION", nil), fetchFramed("VERACK", nil)))...)
	peerCase("a ping before the headers", 1, locator, fetchHex(fetchJoin(hello, fetchFramed("ping", []byte{9, 8, 7, 6, 5, 4, 3, 2}), headersOf(three, []byte{3})))...)
	peerCase("a ping with nothing in it, and other messages", 1, locator, fetchHex(fetchJoin(hello, fetchFramed("ping", nil), other, fetchFramed("inv", []byte{0}), headersOf(three, []byte{3})))...)
	peerCase("forty-nine other messages before the headers", 1, locator, fetchHex(fetchJoin(hello, bytes.Repeat(other, 49), headersOf(three, []byte{3})))...)
	peerCase("fifty other messages before the headers", 1, locator, fetchHex(fetchJoin(hello, bytes.Repeat(other, 50), headersOf(three, []byte{3})))...)
	peerCase("the line cut before the headers", 1, locator, fetchHex(fetchJoin(hello, other))...)
	peerCase("no headers in the reply", 1, locator, fetchHex(fetchJoin(hello, headersOf(nil, []byte{0})))...)
	peerCase("a reply with nothing in it", 1, locator, fetchHex(fetchJoin(hello, fetchFramed("headers", nil)))...)
	peerCase("a count that says three where there are two", 1, locator, fetchHex(fetchJoin(hello, headersOf(three[:2], []byte{3})))...)
	peerCase("a count that says two where there are three", 1, locator, fetchHex(fetchJoin(hello, headersOf(three, []byte{2})))...)
	peerCase("the last header without the byte after it", 1, locator, fetchHex(fetchJoin(hello, fetchFramed("headers", append([]byte{1}, three[0]...))))...)
	peerCase("a count in three bytes", 1, locator, fetchHex(fetchJoin(hello, headersOf(three, []byte{0xfd, 3, 0})))...)
	peerCase("a count in five bytes", 1, locator, fetchHex(fetchJoin(hello, headersOf(three, []byte{0xfe, 3, 0, 0, 0})))...)
	peerCase("a count in nine bytes", 1, locator, fetchHex(fetchJoin(hello, headersOf(three, []byte{0xff, 3, 0, 0, 0, 0, 0, 0, 0})))...)
	peerCase("a count cut short", 1, locator, fetchHex(fetchJoin(hello, fetchFramed("headers", []byte{0xfd, 3})))...)
	peerCase("a count of more than can be", 1, locator, fetchHex(fetchJoin(hello, fetchFramed("headers", []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff})))...)
	withCounts := new(bytes.Buffer)
	withCounts.WriteByte(3)
	for i, raw := range three {
		withCounts.Write(raw)
		withCounts.WriteByte(byte(i + 5))
	}
	peerCase("a byte after each header that is not nought", 1, locator, fetchHex(fetchJoin(hello, fetchFramed("headers", withCounts.Bytes())))...)
	twoThousand := make([]byte, 0, 3+2000*81)
	twoThousand = append(twoThousand, 0xfd, 0xd0, 0x07)
	twoThousand = append(twoThousand, make([]byte, 2000*81)...)
	peerCase("two thousand headers of noughts", 1, locator, fetchPart{Hex: hex.EncodeToString(fetchJoin(hello, fetchFramed("headers", twoThousand)[:24+3]))}, fetchPart{Zeros: 2000 * 81})
	oneMore := make([]byte, 0, 3+2001*81)
	oneMore = append(oneMore, 0xfd, 0xd1, 0x07)
	oneMore = append(oneMore, make([]byte, 2001*81)...)
	peerCase("two thousand and one headers of noughts", 1, locator, fetchPart{Hex: hex.EncodeToString(fetchJoin(hello, fetchFramed("headers", oneMore)[:24+3]))}, fetchPart{Zeros: 2001 * 81})
	peerCase("asked twice down one line", 2, locator, fetchHex(fetchJoin(hello, headersOf(three[:1], []byte{1}), headersOf(three[1:], []byte{2})))...)
	peerCase("asked twice, and answered once", 2, locator, fetchHex(fetchJoin(hello, headersOf(three, []byte{3})))...)
	peerCase("asked with no block named", 1, nil, fetchHex(fetchJoin(hello, headersOf(three, []byte{3})))...)
	var many [][32]byte
	for i := 0; i < 300; i++ {
		many = append(many, [32]byte{byte(i), byte(i >> 8), 7})
	}
	peerCase("asked with three hundred blocks named", 1, many, fetchHex(fetchJoin(hello, headersOf(three, []byte{3})))...)
	peerCase("asked with two hundred and fifty-two blocks named", 1, many[:252], fetchHex(fetchJoin(hello, headersOf(three, []byte{3})))...)
	peerCase("asked with two hundred and fifty-three blocks named", 1, many[:253], fetchHex(fetchJoin(hello, headersOf(three, []byte{3})))...)

	// ------------------------------------------------------------------
	// A follower, round by round
	// ------------------------------------------------------------------
	follow := func(name string, height int64, withExplorer bool, play func(step func(note, act string, lookups ...int64) *fetchStep, computer *fetchComputer, explorer *fetchExplorer, list func(bool))) {
		entry := fetchFollowScript{Name: name, Height: height, StartHeight: 800, StartHeader: bitcoinStart.Header, HasExplorer: withExplorer, Steps: []*fetchStep{}}
		computer := fetchServeComputer(t)
		explorer := fetchServeExplorer(t, 800)
		listed, finds := false, 0
		findBitcoinPeers = func() []string {
			finds++
			if listed {
				return []string{computer.address}
			}
			return nil
		}
		anchorSources = nil
		if withExplorer {
			anchorSources = []string{explorer.server.URL}
		}
		follower := newBitcoinFollower(height)
		if follower == nil {
			t.Fatalf("%s: no follower", name)
		}
		step := func(note, act string, lookups ...int64) *fetchStep {
			taken := &fetchStep{Note: note, Act: act, ComputerListed: listed, Lookups: []followedLookup{}}
			switch act {
			case "advance":
				follower.advance()
			case "done":
				follower.done()
				// The computer is given time to see the line cut.
				time.Sleep(30 * time.Millisecond)
			default:
				t.Fatalf("%s: no such act as %s", name, act)
			}
			taken.Tip, taken.Source = follower.chain.tipHeight(), follower.source()
			follower.mu.Lock()
			taken.Connected, taken.ToTry = len(follower.peers), len(follower.addresses)
			follower.mu.Unlock()
			taken.Finds = finds
			taken.Computer, taken.Connections = computer.taken()
			taken.Explorer = explorer.taken()
			for _, at := range lookups {
				header, found := follower.chain.headerAt(at)
				taken.Lookups = append(taken.Lookups, followedLookup{Height: at, Header: header, Found: found})
			}
			entry.Steps = append(entry.Steps, taken)
			return taken
		}
		play(step, computer, explorer, func(inReach bool) { listed = inReach })
		follower.done()
		answers.Followers = append(answers.Followers, entry)
	}

	follow("headers come from the Bitcoin network", 900, false, func(step func(string, string, ...int64) *fetchStep, computer *fetchComputer, explorer *fetchExplorer, list func(bool)) {
		bitcoin := fresh().grow(20, even)
		computer.hold(bitcoin.headers)
		list(true)
		if got := step("twenty blocks to fetch", "advance", 800, 820, 821); got.Tip != 820 || got.Source != "the Bitcoin network" {
			t.Fatalf("set-up: followed to %d from %q", got.Tip, got.Source)
		}
		step("nothing new", "advance")
		bitcoin.grow(3, even)
		computer.hold(bitcoin.headers)
		step("three more blocks, down the same line", "advance", 823)
		branch := bitcoin.branchAt(821).grow(4, even)
		computer.hold(branch.headers)
		if got := step("Bitcoin drops two blocks for a longer branch", "advance", 821, 822, 823, 825); got.Tip != 825 {
			t.Fatalf("set-up: after the branch followed to %d", got.Tip)
		}
		step("the lines are closed", "done")
		branch.grow(1, even)
		computer.hold(branch.headers)
		step("one more block, down a new line to the same computer", "advance", 826)
		step("the lines are closed again", "done")
		list(false)
		step("and opened again, though the look-up gives nothing now", "advance")
	})

	follow("a computer that sends a header without its work is not asked again", 900, true, func(step func(string, string, ...int64) *fetchStep, computer *fetchComputer, explorer *fetchExplorer, list func(bool)) {
		bitcoin := fresh().grow(40, even)
		lying := bitcoin.branchAt(810)
		last := lying.last()
		lying.headers = append(lying.headers, followedMine(&made, last.hash, last.time+even, last.bits, false))
		computer.hold(lying.headers)
		explorer.hold(bitcoin.headers)
		list(true)
		if got := step("ten real blocks and one that is not", "advance", 810, 811); got.Tip != 810 || got.Connected != 0 {
			t.Fatalf("set-up: followed to %d with %d lines open", got.Tip, got.Connected)
		}
		if got := step("the explorer fills in", "advance", 811, 840); got.Tip != 840 || got.Source != "block explorers" {
			t.Fatalf("set-up: followed to %d from %q", got.Tip, got.Source)
		}
		step("nothing new anywhere", "advance")
	})

	follow("nobody in reach", 900, false, func(step func(string, string, ...int64) *fetchStep, computer *fetchComputer, explorer *fetchExplorer, list func(bool)) {
		if got := step("neither a computer nor an explorer", "advance"); got.Tip != 800 || got.Source != "" {
			t.Fatalf("set-up: followed to %d from %q", got.Tip, got.Source)
		}
		step("and again", "advance")
	})

	follow("who is said to have been reached, with no computer", 900, true, func(step func(string, string, ...int64) *fetchStep, computer *fetchComputer, explorer *fetchExplorer, list func(bool)) {
		bitcoin := fresh().grow(10, even)
		computer.hold(bitcoin.headers)
		explorer.hold(bitcoin.headers)
		step("an explorer with ten blocks and no computer", "advance")
		step("the explorer has nothing new and there is no computer", "advance")
		// The names were looked up less than a minute ago, so they are not
		// looked up again, and the computer is not found.
		list(true)
		if got := step("a computer the look-up would give now", "advance"); got.Connected != 0 || got.Finds != 1 {
			t.Fatalf("set-up: %d lines open after %d look-ups", got.Connected, got.Finds)
		}
		explorer.say("/blocks/tip/height", http.StatusServiceUnavailable, "try later")
		step("the explorer is down", "advance")
	})

	follow("who is said to have been reached, with a computer", 900, true, func(step func(string, string, ...int64) *fetchStep, computer *fetchComputer, explorer *fetchExplorer, list func(bool)) {
		bitcoin := fresh().grow(10, even)
		computer.hold(bitcoin.headers)
		explorer.hold(bitcoin.headers)
		list(true)
		if got := step("a computer and an explorer with ten blocks: the explorer is not asked", "advance"); got.Tip != 810 || got.Source != "the Bitcoin network" || len(got.Explorer) != 0 {
			t.Fatalf("set-up: followed to %d from %q, the explorer asked %d times", got.Tip, got.Source, len(got.Explorer))
		}
		step("a computer with nothing new, and an explorer with nothing new", "advance")
		ahead := bitcoin.branchAt(810).grow(5, even)
		explorer.hold(ahead.headers)
		if got := step("a computer with nothing new, and an explorer with five more blocks", "advance"); got.Tip != 815 || got.Source != "block explorers" {
			t.Fatalf("set-up: followed to %d from %q", got.Tip, got.Source)
		}
		ahead.grow(2, even)
		computer.hold(ahead.headers)
		explorer.hold(ahead.headers)
		if got := step("both with two more blocks: the explorer is not asked", "advance"); got.Tip != 817 || got.Source != "the Bitcoin network" || len(got.Explorer) != 0 {
			t.Fatalf("set-up: followed to %d from %q, the explorer asked %d times", got.Tip, got.Source, len(got.Explorer))
		}
		explorer.say("/blocks/tip/height", http.StatusServiceUnavailable, "try later")
		step("a computer with nothing new, and an explorer that is down", "advance")
	})

	follow("explorers alone, a page at a time", 900, true, func(step func(string, string, ...int64) *fetchStep, computer *fetchComputer, explorer *fetchExplorer, list func(bool)) {
		bitcoin := fresh().grow(45, even)
		explorer.hold(bitcoin.headers)
		if got := step("forty-five blocks to fetch", "advance", 845); got.Tip != 845 {
			t.Fatalf("set-up: followed to %d", got.Tip)
		}
		near := bitcoin.branchAt(844).grow(2, even)
		explorer.hold(near.headers)
		if got := step("the newest block replaced, and one more on it", "advance", 845, 846); got.Tip != 846 {
			t.Fatalf("set-up: followed to %d", got.Tip)
		}
		// The explorer goes over to a branch that parts three blocks down
		// and is far ahead. The first page is all above what is held, the
		// second reaches no higher than what is held, and a branch no
		// longer than the one held is not taken.
		far := near.branchAt(843).grow(27, even)
		explorer.hold(far.headers)
		step("the last three blocks replaced, with twenty-four more on them", "advance", 843, 844, 846)
		step("and asked again", "advance", 846)
	})

	follow("an explorer on a branch that parts far below", 900, true, func(step func(string, string, ...int64) *fetchStep, computer *fetchComputer, explorer *fetchExplorer, list func(bool)) {
		bitcoin := fresh().grow(45, even)
		explorer.hold(bitcoin.headers)
		step("forty-five blocks to fetch", "advance")
		explorer.hold(bitcoin.branchAt(830).grow(30, even).headers)
		step("a branch from fifteen blocks down", "advance", 831, 845)
	})

	follow("what an explorer may say in place of an answer", 900, true, func(step func(string, string, ...int64) *fetchStep, computer *fetchComputer, explorer *fetchExplorer, list func(bool)) {
		bitcoin := fresh().grow(25, even)
		explorer.hold(bitcoin.headers)
		for _, tip := range []struct{ note, body string }{
			{"a height that is no number", "abc"},
			{"a height too large for 64 bits", "99999999999999999999"},
			{"no height", ""},
			{"a height below nought", "-5"},
			{"the height held", "800"},
		} {
			explorer.say("/blocks/tip/height", http.StatusOK, tip.body)
			step(tip.note, "advance")
		}
		explorer.say("/blocks/tip/height", http.StatusNotFound, "805")
		step("a height it says is not found", "advance")
		explorer.say("/blocks/tip/height", http.StatusOK, " +805\r\n")
		step("a height with a plus and blank space", "advance", 805)
		explorer.say("/blocks/tip/height", http.StatusOK, "900")
		step("a height far above what it has pages for", "advance", 825)
		explorer.sayNoMore()
		bitcoin.grow(30, even)
		explorer.hold(bitcoin.headers)
		for _, body := range []struct{ note, body string }{
			{"a page that is nothing", "null"},
			{"a page of no blocks", "[]"},
			{"a page that is one block and not a list", fetchBlockOf(835, bitcoin.headers[35])},
			{"a page that is not JSON", "<html>busy</html>"},
		} {
			explorer.say("/blocks/835", http.StatusOK, body.body)
			step(body.note, "advance")
		}
		explorer.say("/blocks/835", http.StatusInternalServerError, "[]")
		step("a page it says it cannot give", "advance")
		// A page of blocks whose hashes cannot be read holds no header: the
		// node looks lower once, and gets the page it already has.
		var unreadable []string
		for height := int64(835); height > 825; height-- {
			unreadable = append(unreadable, strings.Replace(fetchBlockOf(height, bitcoin.headers[height-800]), `"merkle_root":"`, `"merkle_root":"zz`, 1))
		}
		explorer.say("/blocks/835", http.StatusOK, "["+strings.Join(unreadable, ",")+"]")
		step("a page of blocks whose hashes cannot be read", "advance")
		// A page whose blocks do not carry their work.
		weak := bitcoin.branchAt(825)
		for i := 0; i < 10; i++ {
			last := weak.last()
			weak.headers = append(weak.headers, followedMine(&made, last.hash, last.time+even, last.bits, false))
		}
		var without []string
		for height := int64(835); height > 825; height-- {
			without = append(without, fetchBlockOf(height, weak.headers[height-800]))
		}
		explorer.say("/blocks/835", http.StatusOK, "["+strings.Join(without, ",")+"]")
		step("a page of blocks without their work", "advance")
		explorer.sayNoMore()
		if got := step("and the pages as they should be", "advance", 855); got.Tip != 855 {
			t.Fatalf("set-up: followed to %d", got.Tip)
		}
	})

	follow("more headers than one reply holds", 5000, false, func(step func(string, string, ...int64) *fetchStep, computer *fetchComputer, explorer *fetchExplorer, list func(bool)) {
		bitcoin := fresh().grow(2005, even)
		computer.hold(bitcoin.headers)
		list(true)
		if got := step("two thousand and five blocks", "advance", 2800, 2805); got.Tip != 2805 || len(got.Computer) != 2 {
			t.Fatalf("set-up: followed to %d in %d replies", got.Tip, len(got.Computer))
		}
	})

	follow("more pages than one round asks for", 5000, true, func(step func(string, string, ...int64) *fetchStep, computer *fetchComputer, explorer *fetchExplorer, list func(bool)) {
		bitcoin := fresh().grow(700, even)
		explorer.hold(bitcoin.headers)
		if got := step("seven hundred blocks", "advance", 1400); got.Tip != 1400 {
			t.Fatalf("set-up: followed to %d", got.Tip)
		}
		if got := step("the rest", "advance", 1500); got.Tip != 1500 {
			t.Fatalf("set-up: followed to %d", got.Tip)
		}
	})

	// ------------------------------------------------------------------
	// One block, asked of several explorers at once
	// ------------------------------------------------------------------
	anchors := fresh().grow(12, even)
	headerA := hex.EncodeToString(anchors.headers[12])
	hashA, _, err := parseBitcoinHeader(headerA)
	if err != nil {
		t.Fatal(err)
	}
	rival := anchors.branchAt(811).grow(1, even)
	headerB := hex.EncodeToString(rival.headers[12])
	hashB, _, _ := parseBitcoinHeader(headerB)
	const ok, missing = http.StatusOK, http.StatusNotFound
	holdsA := func(tip string) fetchSource {
		return fetchSource{TipStatus: ok, Tip: tip, HashStatus: ok, Hash: hashA, HeaderStatus: ok, Header: headerA}
	}
	holdsB := func(tip string) fetchSource {
		return fetchSource{TipStatus: ok, Tip: tip, HashStatus: ok, Hash: hashB, HeaderStatus: ok, Header: headerB}
	}
	notYet := func(tip string) fetchSource {
		return fetchSource{TipStatus: ok, Tip: tip, HashStatus: missing, Hash: "Block height out of range", HeaderStatus: missing, Header: "Block not found"}
	}
	down := fetchSource{TipStatus: http.StatusServiceUnavailable, Tip: "try later", HashStatus: http.StatusServiceUnavailable, Hash: "try later", HeaderStatus: http.StatusServiceUnavailable, Header: "try later"}
	lookup := func(note string, order []int, sources ...fetchSource) {
		entry := fetchLookup{Note: note, Height: 812, Sources: sources, Order: order}
		gates := make([]chan struct{}, len(sources))
		anchorSources = nil
		for i := range sources {
			source, gate := sources[i], make(chan struct{})
			gates[i] = gate
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				<-gate
				status, body := http.StatusNotFound, "not found"
				switch {
				case r.URL.Path == "/blocks/tip/height":
					status, body = source.TipStatus, source.Tip
				case r.URL.Path == "/block-height/812":
					status, body = source.HashStatus, source.Hash
				case strings.HasPrefix(r.URL.Path, "/block/") && strings.HasSuffix(r.URL.Path, "/header"):
					status, body = source.HeaderStatus, source.Header
				}
				w.WriteHeader(status)
				_, _ = io.WriteString(w, body)
			}))
			defer server.Close()
			anchorSources = append(anchorSources, server.URL)
		}
		type outcome struct {
			header string
			tip    int64
			agreed bool
		}
		settled := make(chan outcome, 1)
		go func() {
			header, tip, agreed := lookUpAnchor(812)
			settled <- outcome{header, tip, agreed}
		}()
		var got outcome
		done := len(sources) == 0
		if done {
			got = <-settled
		}
		for let, place := range order {
			close(gates[place])
			if done {
				continue
			}
			select {
			case got = <-settled:
				done = true
				entry.SettledAfter = let + 1
			case <-time.After(400 * time.Millisecond):
			}
		}
		if !done {
			t.Fatalf("%s: not settled when every explorer had answered", note)
		}
		entry.Header, entry.Tip, entry.Agreed = got.header, got.tip, got.agreed
		answers.Lookups = append(answers.Lookups, entry)
	}
	lookup("no explorers at all", nil)
	lookup("one explorer alone", []int{0}, holdsA("812"))
	lookup("two that agree", []int{0, 1}, holdsA("812"), holdsA("813"))
	lookup("two of which one has not got the block yet", []int{0, 1}, holdsA("812"), notYet("811"))
	lookup("two that have not got the block yet", []int{0, 1}, notYet("810"), notYet("811"))
	lookup("two that name different blocks", []int{0, 1}, holdsA("812"), holdsB("812"))
	lookup("three, and the first two agree", []int{0, 1, 2}, holdsA("812"), holdsA("812"), holdsA("900"))
	lookup("three, and the last two agree", []int{0, 1, 2}, holdsB("812"), holdsA("812"), holdsA("813"))
	lookup("three, and the first and the last agree", []int{0, 1, 2}, holdsA("812"), holdsB("812"), holdsA("813"))
	lookup("three that are down", []int{2, 1, 0}, down, down, down)
	lookup("five: two agree at once, a third joins them, a rival appears, and the fifth is down", []int{0, 1, 2, 3, 4}, holdsA("812"), holdsA("812"), holdsA("900"), holdsB("901"), down)
	lookup("five: one, then a rival, then the second", []int{0, 1, 2, 3, 4}, holdsA("812"), holdsB("812"), holdsA("812"), holdsB("900"), holdsB("901"))
	lookup("five: one, then a rival, then the second, and two left that could not help the rival", []int{0, 1, 2, 3, 4}, holdsA("812"), holdsB("812"), down, holdsA("812"), holdsB("900"))
	lookup("five: two against two, and the fifth is down", []int{0, 1, 2, 3, 4}, holdsA("812"), holdsB("812"), holdsA("812"), holdsB("812"), down)
	lookup("five: two against two, and the fifth takes a side", []int{0, 1, 2, 3, 4}, holdsA("812"), holdsB("812"), holdsA("812"), holdsB("812"), holdsA("812"))
	lookup("five: three are down and two agree", []int{0, 2, 4, 1, 3}, down, holdsA("812"), down, holdsA("813"), down)
	lookup("five, let answer from the last to the first", []int{4, 3, 2, 1, 0}, holdsA("820"), holdsA("819"), holdsA("818"), holdsA("817"), holdsA("816"))
	lookup("the hash in capitals", []int{0, 1}, fetchSource{TipStatus: ok, Tip: "812", HashStatus: ok, Hash: strings.ToUpper(hashA), HeaderStatus: ok, Header: headerA}, holdsA("812"))
	lookup("the header in capitals", []int{0, 1}, fetchSource{TipStatus: ok, Tip: "812", HashStatus: ok, Hash: hashA, HeaderStatus: ok, Header: strings.ToUpper(headerA)}, holdsA("812"))
	lookup("blank space round each answer", []int{0, 1}, fetchSource{TipStatus: ok, Tip: " 812\n", HashStatus: ok, Hash: "\n" + hashA + "\r\n", HeaderStatus: ok, Header: " " + headerA + " "}, holdsA("812"))
	lookup("the header of another block than the hash names", []int{0, 1}, fetchSource{TipStatus: ok, Tip: "812", HashStatus: ok, Hash: hashA, HeaderStatus: ok, Header: headerB}, fetchSource{TipStatus: ok, Tip: "812", HashStatus: ok, Hash: hashA, HeaderStatus: ok, Header: headerB})
	lookup("a header that is no header", []int{0, 1}, fetchSource{TipStatus: ok, Tip: "812", HashStatus: ok, Hash: hashA, HeaderStatus: ok, Header: strings.Repeat("0", 160)}, fetchSource{TipStatus: ok, Tip: "812", HashStatus: ok, Hash: hashA, HeaderStatus: ok, Header: strings.Repeat("0", 160)})
	lookup("a hash a digit short", []int{0, 1}, fetchSource{TipStatus: ok, Tip: "812", HashStatus: ok, Hash: hashA[:63], HeaderStatus: ok, Header: headerA}, holdsA("812"))
	lookup("no height said, and the block found", []int{0, 1}, fetchSource{TipStatus: missing, Tip: "812", HashStatus: ok, Hash: hashA, HeaderStatus: ok, Header: headerA}, fetchSource{TipStatus: ok, Tip: "soon", HashStatus: ok, Hash: hashA, HeaderStatus: ok, Header: headerA})
	lookup("a height too large for 64 bits", []int{0, 1}, holdsA("99999999999999999999"), holdsA("812"))
	lookup("a height below nought and one too small for 64 bits", []int{0, 1}, notYet("-7"), notYet("-99999999999999999999"))
	lookup("a height too large for 64 bits with a letter after it", []int{0, 1}, notYet("99999999999999999999x"), notYet("811"))
	lookup("a height that fits 64 bits with a letter after it", []int{0, 1}, notYet("9223372036854775808x"), notYet("811"))
	lookup("the header said not to be found", []int{0, 1}, fetchSource{TipStatus: ok, Tip: "812", HashStatus: ok, Hash: hashA, HeaderStatus: missing, Header: headerA}, holdsA("812"))

	if len(answers.Peers) < 30 || len(answers.Followers) < 9 || len(answers.Lookups) < 20 || len(answers.Pages) < 50 {
		t.Fatalf("too little was written: %d computers, %d followers, %d look-ups, %d pages", len(answers.Peers), len(answers.Followers), len(answers.Lookups), len(answers.Pages))
	}
	writeAnswerFile(t, "fetching.json", "Where Bitcoin's headers come from (bitcoin_peers.go, and the look-ups of anchor_wait.go): Go's own readings of a text, counts and messages as Bitcoin writes them, pages of blocks from an explorer, computers that send what they are told to, followers round by round with a computer and an explorer that stand in on this machine, and one block asked of several explorers at once", answers)
}
