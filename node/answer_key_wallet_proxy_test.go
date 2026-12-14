//go:build answerkey

package node

// THE ANSWER KEY: THE WALLET BEHIND A WEB PROXY
//
// Like answer_key_test.go, this file is not part of the program and is built
// only when asked for by name. It writes down, byte for byte, what the wallet
// sends to a web proxy named in HTTP_PROXY when it asks a seed for a page or
// hands it a transfer, and what it makes of the proxy's answer.
//
// A seed's address is a plain one ("http://host:port"), and for a plain
// address Go's web client does not ask the proxy for a tunnel: it asks the
// proxy for the page, with the whole address in the first line. Another
// program that is to work behind the same proxies has to do the same.
//
// The proxy here is a stand-in on this machine that keeps what it was sent
// and gives a fixed answer, one for each request in turn. The seed's name
// ("seed.cvn.test") is never looked up: the proxy is the only thing asked.
//
// Go reads HTTP_PROXY once, at the first request of a program. So this test
// must be run alone:
//
//	CVN_ANSWER_KEY_DIR=FOLDER go test -tags answerkey -run 'TestWriteWalletProxyAnswers$' -count=1 ./node/

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// walletProxyCase is one question asked through the stand-in proxy.
type walletProxyCase struct {
	Name string `json:"name"`
	// Proxy is the proxy as it is named, with "PORT" for the port of the
	// stand-in, which differs every time.
	Proxy  string `json:"proxy"`
	Method string `json:"method"`
	URL    string `json:"url"`
	// Body is what is handed in, for a POST.
	Body string `json:"body,omitempty"`
	// Replies are what the stand-in answers, byte for byte, one for each
	// request in turn. The last is kept for every request after.
	Replies []string `json:"replies"`

	// What was found. Requests are what the proxy was sent, byte for byte,
	// with "PORT" for the port.
	Requests []string `json:"requests"`
	// Failed is true where the wallet got no answer at all.
	Failed bool `json:"failed"`
	Status int  `json:"status"`
	// Answer is the body of the answer as the wallet read it.
	Answer string `json:"answer"`
}

// walletProxyStandIn is the stand-in proxy.
type walletProxyStandIn struct {
	mu       sync.Mutex
	replies  []string
	requests []string
}

func (p *walletProxyStandIn) serve(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	reader := bufio.NewReader(conn)
	var raw strings.Builder
	length := 0
	for {
		line, err := reader.ReadString('\n')
		raw.WriteString(line)
		if err != nil {
			return
		}
		if name, value, found := strings.Cut(strings.TrimRight(line, "\r\n"), ":"); found && strings.EqualFold(name, "Content-Length") {
			length, _ = strconv.Atoi(strings.TrimSpace(value))
		}
		if line == "\r\n" {
			break
		}
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(reader, body); err != nil {
		return
	}
	raw.Write(body)
	p.mu.Lock()
	p.requests = append(p.requests, raw.String())
	at := len(p.requests) - 1
	if at >= len(p.replies) {
		at = len(p.replies) - 1
	}
	reply := p.replies[at]
	p.mu.Unlock()
	_, _ = conn.Write([]byte(reply))
}

func TestWriteWalletProxyAnswers(t *testing.T) {
	answerKeyDir(t)
	onNetwork(t, "devnet")

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	standIn := &walletProxyStandIn{}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go standIn.serve(conn)
		}
	}()

	// The proxy of the environment has a name and a password to give, with
	// characters that are written as escapes in a web address.
	named := "http://wallet%20user:p%40ss%3Aword@127.0.0.1:PORT"
	plain := "http://127.0.0.1:PORT"
	// On Windows a name in small letters is the same variable, so each is
	// set once, in capitals.
	t.Setenv("HTTP_PROXY", strings.Replace(named, "PORT", port, 1))
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("NO_PROXY", "")
	t.Setenv("REQUEST_METHOD", "")

	answer := func(status, more, body string) string {
		return "HTTP/1.1 " + status + "\r\nContent-Type: application/json\r\nConnection: close\r\n" + more +
			"Content-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n" + body
	}
	pointsTo := func(status, where string) string {
		return "HTTP/1.1 " + status + "\r\nLocation: " + where + "\r\nConnection: close\r\nContent-Length: 0\r\n\r\n"
	}
	seed := "http://seed.cvn.test:28081"
	transfer := `{"id":"TX_a_stand_in","inputs":[],"outputs":[]}`
	many := func(reply string, times int) []string {
		var all []string
		for i := 0; i < times; i++ {
			all = append(all, reply)
		}
		return all
	}

	cases := []*walletProxyCase{
		{Name: "a page of a seed", Proxy: named, Method: "GET", URL: seed + "/utxos?address=CVN_abc",
			Replies: []string{answer("200 OK", "", `[{"tx_id":"A","output_index":0,"amount":5}]`)}},
		{Name: "a page of a seed, the proxy asks for no name", Proxy: plain, Method: "GET", URL: seed + "/block",
			Replies: []string{answer("200 OK", "", `{"height":7}`)}},
		{Name: "a page of a host with no port", Proxy: named, Method: "GET", URL: "http://seed.cvn.test/block",
			Replies: []string{answer("200 OK", "", `{"height":7}`)}},
		{Name: "a page of a host with no port and no path", Proxy: named, Method: "GET", URL: "http://seed.cvn.test",
			Replies: []string{answer("200 OK", "", `{"height":7}`)}},
		{Name: "a page of a host with no path and a question", Proxy: named, Method: "GET", URL: "http://seed.cvn.test:28081?x=1",
			Replies: []string{answer("200 OK", "", `{"height":7}`)}},
		{Name: "a page of an address that is numbers", Proxy: named, Method: "GET", URL: "http://203.0.113.9:28081/block",
			Replies: []string{answer("200 OK", "", `{"height":7}`)}},
		{Name: "a page of an address with a name before the host", Proxy: named, Method: "GET", URL: "http://someone:secret@seed.cvn.test:28081/block",
			Replies: []string{answer("200 OK", "", `{"height":7}`)}},
		{Name: "a page whose address has a space and letters outside ASCII", Proxy: named, Method: "GET", URL: seed + "/utxos?address=CVN_a b" + string(rune(0xe9)),
			Replies: []string{answer("200 OK", "", `[]`)}},
		{Name: "a page whose address has a hash", Proxy: named, Method: "GET", URL: seed + "/utxos?address=CVN_ab#cd",
			Replies: []string{answer("200 OK", "", `[]`)}},
		{Name: "a transfer handed in and taken", Proxy: named, Method: "POST", URL: seed + "/transaction", Body: transfer,
			Replies: []string{answer("201 Created", "", `{"status":"accepted"}`)}},
		{Name: "a transfer handed in and refused", Proxy: named, Method: "POST", URL: seed + "/transaction", Body: transfer,
			Replies: []string{answer("400 Bad Request", "", `{"error":"spends a coin that is not there"}`)}},
		{Name: "a transfer handed in, the proxy asks for no name", Proxy: plain, Method: "POST", URL: seed + "/transaction", Body: transfer,
			Replies: []string{answer("201 Created", "", `{"status":"accepted"}`)}},
		{Name: "the answer comes in pieces", Proxy: named, Method: "GET", URL: seed + "/block",
			Replies: []string{"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nConnection: close\r\n\r\n" +
				"5\r\n{\"hei\r\n4;note=1\r\nght\"\r\n3\r\n:7}\r\n0\r\nLast: word\r\n\r\n"}},
		{Name: "the answer says no length and ends with the line", Proxy: named, Method: "GET", URL: seed + "/block",
			Replies: []string{"HTTP/1.1 200 OK\r\nConnection: close\r\n\r\n" + `{"height":7}`}},
		{Name: "the answer is shorter than the length it says", Proxy: named, Method: "GET", URL: seed + "/block",
			Replies: []string{"HTTP/1.1 200 OK\r\nConnection: close\r\nContent-Length: 40\r\n\r\n" + `{"height":7}`}},
		{Name: "the answer is longer than the length it says", Proxy: named, Method: "GET", URL: seed + "/block",
			Replies: []string{"HTTP/1.1 200 OK\r\nConnection: close\r\nContent-Length: 12\r\n\r\n" + `{"height":7}and more`}},
		{Name: "the answer has no body by its status", Proxy: named, Method: "GET", URL: seed + "/block",
			Replies: []string{"HTTP/1.1 204 No Content\r\nConnection: close\r\n\r\n"}},
		{Name: "the answer has no body by its status, and bytes come all the same", Proxy: named, Method: "GET", URL: seed + "/block",
			Replies: []string{"HTTP/1.1 204 No Content\r\nConnection: close\r\nContent-Length: 4\r\n\r\nbody"}},
		{Name: "nothing has changed by its status, and bytes come all the same", Proxy: named, Method: "GET", URL: seed + "/block",
			Replies: []string{"HTTP/1.1 304 Not Modified\r\nConnection: close\r\nContent-Length: 4\r\n\r\nbody"}},
		{Name: "the answer comes in pieces and breaks off after the last", Proxy: named, Method: "GET", URL: seed + "/block",
			Replies: []string{"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nConnection: close\r\n\r\n" +
				"c\r\n{\"height\":7}\r\n0\r\n"}},
		{Name: "the answer comes in pieces and breaks off in what follows the last", Proxy: named, Method: "GET", URL: seed + "/block",
			Replies: []string{"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nConnection: close\r\n\r\n" +
				"c\r\n{\"height\":7}\r\n0\r\nLast: wo"}},
		{Name: "word that the page is coming, then the page", Proxy: named, Method: "GET", URL: seed + "/block",
			Replies: []string{"HTTP/1.1 103 Early Hints\r\nLink: </x>\r\n\r\n" + answer("200 OK", "", `{"height":7}`)}},
		{Name: "the proxy cannot reach the seed", Proxy: named, Method: "GET", URL: seed + "/block",
			Replies: []string{answer("502 Bad Gateway", "", `no way there`)}},
		{Name: "the proxy wants a name it is not given", Proxy: plain, Method: "GET", URL: seed + "/block",
			Replies: []string{answer("407 Proxy Authentication Required", "Proxy-Authenticate: Basic realm=\"x\"\r\n", `who asks`)}},
		{Name: "the proxy answers with what is no answer", Proxy: named, Method: "GET", URL: seed + "/block",
			Replies: []string{"hello there\r\n\r\n"}},
		{Name: "the proxy hangs up", Proxy: named, Method: "GET", URL: seed + "/block",
			Replies: []string{""}},
		{Name: "the page is elsewhere, at a whole address", Proxy: named, Method: "GET", URL: seed + "/block",
			Replies: []string{pointsTo("302 Found", "http://other.cvn.test:28081/there?x=1"), answer("200 OK", "", `{"height":8}`)}},
		{Name: "the page is elsewhere, at a path", Proxy: named, Method: "GET", URL: seed + "/block?y=2",
			Replies: []string{pointsTo("301 Moved Permanently", "/there?x=1"), answer("200 OK", "", `{"height":8}`)}},
		{Name: "the page is elsewhere, at a name beside it", Proxy: named, Method: "GET", URL: seed + "/a/b/block?y=2",
			Replies: []string{pointsTo("307 Temporary Redirect", "there?x=1"), answer("200 OK", "", `{"height":8}`)}},
		{Name: "the page is elsewhere, at a path with steps back", Proxy: named, Method: "GET", URL: seed + "/a/b/block",
			Replies: []string{pointsTo("308 Permanent Redirect", "../c/./there"), answer("200 OK", "", `{"height":8}`)}},
		{Name: "the page is elsewhere, at a host alone", Proxy: named, Method: "GET", URL: seed + "/block",
			Replies: []string{pointsTo("303 See Other", "//other.cvn.test:9/there"), answer("200 OK", "", `{"height":8}`)}},
		{Name: "the page is elsewhere, at a question alone", Proxy: named, Method: "GET", URL: seed + "/block?y=2",
			Replies: []string{pointsTo("302 Found", "?z=3"), answer("200 OK", "", `{"height":8}`)}},
		{Name: "the page is elsewhere and it is not said where", Proxy: named, Method: "GET", URL: seed + "/block",
			Replies: []string{"HTTP/1.1 302 Found\r\nConnection: close\r\nContent-Length: 5\r\n\r\nwhere"}},
		{Name: "the page is elsewhere and where is left empty", Proxy: named, Method: "GET", URL: seed + "/block",
			Replies: []string{"HTTP/1.1 302 Found\r\nLocation: \r\nConnection: close\r\nContent-Length: 5\r\n\r\nwhere", answer("200 OK", "", `{"height":8}`)}},
		{Name: "a status of the kind that points elsewhere and does not", Proxy: named, Method: "GET", URL: seed + "/block",
			Replies: []string{"HTTP/1.1 304 Not Modified\r\nLocation: /there\r\nConnection: close\r\n\r\n", answer("200 OK", "", `{"height":8}`)}},
		{Name: "the page is elsewhere nine times", Proxy: named, Method: "GET", URL: seed + "/0",
			Replies: append(many(pointsTo("302 Found", "/on"), 9), answer("200 OK", "", `{"height":9}`))},
		{Name: "the page is elsewhere ten times", Proxy: named, Method: "GET", URL: seed + "/0",
			Replies: append(many(pointsTo("302 Found", "/on"), 10), answer("200 OK", "", `{"height":9}`))},
	}

	for _, c := range cases {
		standIn.mu.Lock()
		standIn.replies, standIn.requests = c.Replies, nil
		standIn.mu.Unlock()

		// A proxy that asks for no name cannot be the one of the
		// environment, which Go has read already; it is handed to the
		// same web client by hand.
		client := &http.Client{Timeout: 6 * time.Second}
		if c.Proxy == plain {
			at, err := url.Parse(strings.Replace(plain, "PORT", port, 1))
			if err != nil {
				t.Fatal(err)
			}
			client.Transport = &http.Transport{Proxy: http.ProxyURL(at)}
		}
		var resp *http.Response
		var err error
		if c.Method == "POST" {
			// As SubmitTransferOverHTTP hands a transfer in.
			resp, err = client.Post(c.URL, "application/json", strings.NewReader(c.Body))
		} else {
			// As FetchSpendableCoinsOverHTTP and walletGetJSON ask.
			resp, err = client.Get(c.URL)
		}
		if err != nil {
			c.Failed = true
		} else {
			body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			c.Status, c.Answer = resp.StatusCode, string(body)
			if readErr != nil {
				c.Answer += fmt.Sprintf(" [and then: %v]", readErr)
			}
		}
		standIn.mu.Lock()
		for _, request := range standIn.requests {
			c.Requests = append(c.Requests, strings.ReplaceAll(request, "127.0.0.1:"+port, "127.0.0.1:PORT"))
		}
		standIn.mu.Unlock()
		if len(c.Requests) == 0 {
			t.Fatalf("%s: the proxy was sent nothing", c.Name)
		}
		t.Logf("%s: %d request(s), failed %v, status %d", c.Name, len(c.Requests), c.Failed, c.Status)
	}

	writeAnswerFile(t, "wallet_proxy.json",
		"What the wallet's web client sends to a web proxy when it asks a seed, whose address is a plain one, for a page or hands it a transfer, byte for byte, and what it makes of the proxy's answer. The proxy is a stand-in on this machine, written with PORT for its port; the seed is never looked up or reached. 'failed' is true where the wallet got no answer at all.",
		cases)
}
