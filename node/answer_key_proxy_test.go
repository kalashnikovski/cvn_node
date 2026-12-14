//go:build answerkey

package node

// THE ANSWER KEY: WHICH PROXY A WEB ADDRESS IS ASKED THROUGH
//
// Like answer_key_test.go, this file is not part of the program and is built
// only when asked for by name. The program asks block explorers with Go's
// own web client, which reads HTTP_PROXY, HTTPS_PROXY and NO_PROXY from the
// environment (http.ProxyFromEnvironment). This writes down which proxy
// that rule gives for a table of settings and addresses, so that the Rust
// program can be held to the same rule.
//
// Go's client reads the environment once and keeps it. So each setting is
// asked in a run of this test program of its own, started from here with
// the three variables set. Nothing is asked of any network, and nothing
// outside Go's own library is used.
//
// To write the file:
//
//	CVN_ANSWER_KEY_DIR=FOLDER go test -tags answerkey -run 'TestWriteTheProxyAnswers$' -count=1 ./node/

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
)

type proxyCase struct {
	HTTPProxy  string `json:"http_proxy"`
	HTTPSProxy string `json:"https_proxy"`
	NoProxy    string `json:"no_proxy"`
	Address    string `json:"address"`
	// The proxy the address is asked through, or nothing for none.
	Proxy string `json:"proxy"`
	Error string `json:"error"`
}

var proxyAddresses = []string{
	"https://mempool.space/api/blocks/tip/height",
	"https://blockstream.info/api/blocks/tip/height",
	"https://sub.mempool.space/x",
	"https://notmempool.space/x",
	"https://MEMPOOL.space/x",
	"http://mempool.space/x",
	"https://mempool.space:8443/x",
	"https://203.0.113.7/x",
	"https://203.0.113.7:8443/x",
	"https://203.0.114.7/x",
	"https://[2001:db8::1]/x",
	"https://[2001:db9::1]/x",
	"http://127.0.0.1:4000/x",
	"https://127.9.9.9/x",
	"http://localhost:4000/x",
	"https://localhost/x",
	"https://LOCALHOST/x",
	"http://[::1]:99/x",
	"https://localhost.example/x",
}

const proxyChildMark = "CVN_PROXY_ANSWERS_CHILD"

// TestProxyAnswersChild is the run started for one setting. It says which
// proxy each address is asked through, one line for each.
func TestProxyAnswersChild(t *testing.T) {
	if os.Getenv(proxyChildMark) == "" {
		t.Skip("started only by TestWriteTheProxyAnswers")
	}
	for _, address := range proxyAddresses {
		parsed, err := url.Parse(address)
		if err != nil {
			t.Fatalf("%s: %v", address, err)
		}
		proxy, err := http.ProxyFromEnvironment(&http.Request{URL: parsed})
		through, wrong := "", ""
		if err != nil {
			wrong = err.Error()
		} else if proxy != nil {
			through = proxy.String()
		}
		fmt.Printf("PROXY-ANSWER|%s|%s|%s\n", address, through, wrong)
	}
}

func TestWriteTheProxyAnswers(t *testing.T) {
	type setting struct{ http, https, no string }
	settings := []setting{
		{"", "", ""},
		{"", "socks5://127.0.0.1:9050", ""},
		{"", "socks5h://127.0.0.1:9050", ""},
		{"http://proxy.example:3128", "", ""},
		{"http://one.example:8080", "http://two.example:8443", ""},
		{"", "proxy.example:3128", ""},
		{"", "https://user:word@proxy.example", ""},
		{"", "http://", ""},
		{"", "ftp://proxy.example:21", ""},
		{"http://one.example:8080", "http://two.example:8443", "*"},
	}
	for _, no := range []string{
		"mempool.space", ".mempool.space", "*.mempool.space", "space", "mempool.space:443", "mempool.space:80",
		"blockstream.info,mempool.space", " mempool.space , ", "MEMPOOL.SPACE", "example.com", ",,",
		"203.0.113.0/24", "203.0.113.7", "203.0.113.7:443", "203.0.113.7:8443", "[2001:db8::1]:443",
		"2001:db8::1", "2001:db8::/32", "127.0.0.1", "localhost.example", "*,mempool.space", "mempool.space,*",
	} {
		settings = append(settings, setting{"http://one.example:8080", "http://two.example:8443", no})
	}

	// The environment of this run, without anything Go's client reads.
	var clean []string
	for _, entry := range os.Environ() {
		name := strings.ToUpper(strings.SplitN(entry, "=", 2)[0])
		switch name {
		case "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY", "REQUEST_METHOD":
			continue
		}
		clean = append(clean, entry)
	}

	var answers []proxyCase
	for _, with := range settings {
		child := exec.Command(os.Args[0], "-test.run=^TestProxyAnswersChild$", "-test.count=1")
		child.Env = append(append([]string{}, clean...),
			proxyChildMark+"=1", "HTTP_PROXY="+with.http, "HTTPS_PROXY="+with.https, "NO_PROXY="+with.no)
		out, err := child.Output()
		if err != nil {
			t.Fatalf("the run for %+v: %v\n%s", with, err, out)
		}
		told := 0
		for _, line := range strings.Split(strings.ReplaceAll(string(out), "\r", ""), "\n") {
			parts := strings.Split(line, "|")
			if len(parts) != 4 || parts[0] != "PROXY-ANSWER" {
				continue
			}
			told++
			answers = append(answers, proxyCase{
				HTTPProxy: with.http, HTTPSProxy: with.https, NoProxy: with.no,
				Address: parts[1], Proxy: parts[2], Error: parts[3],
			})
		}
		if told != len(proxyAddresses) {
			t.Fatalf("the run for %+v told of %d addresses, not %d:\n%s", with, told, len(proxyAddresses), out)
		}
	}
	writeAnswerFile(t, "proxy.json",
		"Which proxy Go's web client asks a web address through, for a table of settings of HTTP_PROXY, HTTPS_PROXY and NO_PROXY.",
		answers)
}
