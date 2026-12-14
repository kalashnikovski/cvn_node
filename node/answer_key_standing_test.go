//go:build answerkey

package node

// THE ANSWER KEY: WHAT A NODE REMEMBERS OF THE ADDRESSES IT DEALS WITH
//
// Like answer_key_test.go, this file is not part of the program and is built
// only when asked for by name. It writes down what this program does with
// the addresses it deals with: the names it keeps them under, the points it
// gives for faults, whom it refuses and for how long, who has a good record,
// what it reads from and writes to its three small files, who is given a
// place when every place is taken, and which addresses it takes for its own.
//
// The program reads the clock itself, so nothing here can be asked at an
// exact moment. Times are given as so many seconds before or after "now",
// kept well away from every limit, and what comes back is rounded to the
// second. What happens exactly at a limit is not in this file.
//
// To write the file:
//
//	CVN_ANSWER_KEY_DIR=FOLDER go test -tags answerkey -run TestWriteTheStandingAnswers -count=1 ./node/

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"math"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// standingSays runs something and gives back the lines the program printed
// while it ran.
func standingSays(do func()) []string {
	var buffer bytes.Buffer
	savedOut, savedFlags, savedPrefix := log.Writer(), log.Flags(), log.Prefix()
	log.SetOutput(&buffer)
	log.SetFlags(0)
	log.SetPrefix("")
	defer func() {
		log.SetOutput(savedOut)
		log.SetFlags(savedFlags)
		log.SetPrefix(savedPrefix)
	}()
	do()
	lines := []string{}
	for _, line := range strings.Split(buffer.String(), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// standingReset empties everything this node keeps about addresses.
func standingReset() {
	BlacklistMutex.Lock()
	for key := range MaliciousIPBlacklist {
		delete(MaliciousIPBlacklist, key)
	}
	BlacklistMutex.Unlock()
	peerGood.Lock()
	for key := range peerGood.at {
		delete(peerGood.at, key)
	}
	peerGood.Unlock()
	IPRegistryMutex.Lock()
	for key := range IPMalformedTrack {
		delete(IPMalformedTrack, key)
	}
	IPRegistryMutex.Unlock()
	atomic.StoreInt64(&saidTrustedNodeDisagrees, 0)
	atomic.StoreInt32(&refusedPeersChanged, 0)
	atomic.StoreInt32(&goodRecordsChanged, 0)
}

// standingSecondStart waits for the early part of a second and gives that
// second. A file's moments are whole seconds and the clock is not, so what
// is read from a file is measured from this second, and everything a case
// does happens within it.
func standingSecondStart() int64 {
	for time.Now().Nanosecond() > 300000000 {
		time.Sleep(10 * time.Millisecond)
	}
	return time.Now().Unix()
}

func standingSeconds(d time.Duration) int64 { return int64(math.Round(d.Seconds())) }

// standingTables is what the three tables hold: how many seconds each
// refusal still has to run, how many seconds ago each good record was
// earned, and the points against each address.
func standingTables(now time.Time) (refused, good map[string]int64, faults map[string]int) {
	refused, good, faults = map[string]int64{}, map[string]int64{}, map[string]int{}
	BlacklistMutex.Lock()
	for key, until := range MaliciousIPBlacklist {
		refused[key] = standingSeconds(until.Sub(now))
	}
	BlacklistMutex.Unlock()
	peerGood.Lock()
	for key, at := range peerGood.at {
		good[key] = standingSeconds(now.Sub(at))
	}
	peerGood.Unlock()
	IPRegistryMutex.Lock()
	for key, points := range IPMalformedTrack {
		faults[key] = points
	}
	IPRegistryMutex.Unlock()
	return
}

// standingOnNetwork chooses a network and the nodes the owner named, for as
// long as `do` runs.
func standingOnNetwork(t *testing.T, network string, named []string, do func()) {
	t.Helper()
	saved, savedNamed := Params, operatorSyncSources
	defer func() {
		Params = saved
		applyParams()
		operatorSyncSources = savedNamed
	}()
	if err := SelectNetwork(network); err != nil {
		t.Fatal(err)
	}
	operatorSyncSources = named
	do()
}

var standingOffset = regexp.MustCompile(`<([+-][0-9]+)>`)

// standingFill writes a moment into a file's text wherever the text says
// how many seconds from "now" it is, as <+300> or <-60>.
func standingFill(template string, base int64) string {
	return standingOffset.ReplaceAllStringFunc(template, func(found string) string {
		seconds, _ := strconv.ParseInt(found[1:len(found)-1], 10, 64)
		return strconv.FormatInt(base+seconds, 10)
	})
}

var standingNumber = regexp.MustCompile(`("until"|"at"|"last_seen"): (-?[0-9]+)`)

// standingShape is a file's text with every moment in it replaced by N, so
// that it is the same whenever it is written.
func standingShape(text string) string {
	return standingNumber.ReplaceAllString(text, "$1: N")
}

// standingMoments is a file's text with every moment in it written as so
// many seconds from "now", or left as it is when it is nowhere near now.
func standingMoments(text string, base int64) string {
	return standingNumber.ReplaceAllStringFunc(text, func(found string) string {
		parts := standingNumber.FindStringSubmatch(found)
		return parts[1] + ": " + standingMoment(parts[2], base)
	})
}

func standingMoment(number string, base int64) string {
	value, err := strconv.ParseInt(number, 10, 64)
	if err != nil {
		return number
	}
	if offset := value - base; value > 0 && offset > -100000000 && offset < 100000000 {
		return fmt.Sprintf("<%+d>", offset)
	}
	return number
}

func standingSorted(set map[string]bool) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func TestWriteTheStandingAnswers(t *testing.T) {
	standingReset()
	t.Cleanup(standingReset)
	// This machine's own addresses are not read: what counts as its own is
	// what a case says.
	clearOwn := func() {
		ownHosts.Lock()
		ownHosts.loaded = true
		ownHosts.set = map[string]bool{}
		ownHosts.Unlock()
	}
	clearOwn()
	if nodeIsPrivate() {
		t.Fatal("the tool expects a public node")
	}
	folder := t.TempDir()

	// --- The figures ------------------------------------------------------
	limits := map[string]int64{
		"fault_malformed_message":        faultMalformedMessage,
		"fault_bad_transfer":             faultBadTransfer,
		"faults_before_refusal":          faultsBeforeRefusal,
		"fault_refusal_seconds":          int64(faultRefusalLasts / time.Second),
		"refusal_seconds":                int64(peerBanDuration / time.Second),
		"good_record_seconds":            int64(goodRecordLasts / time.Second),
		"good_records_kept":              goodRecordsKept,
		"refusals_kept":                  refusalsKept,
		"fault_counts_kept":              faultCountsKept,
		"file_bytes_at_most":             refusedPeersFileLimit,
		"file_written_every_seconds":     int64(refusedPeersSaveEvery / time.Second),
		"place_taking_every_seconds":     int64(placeTakingEvery / time.Second),
		"places":                         int64(cap(MaxMeshConnectionPool)),
		"known_nodes_kept":               peerCacheMaxEntries,
		"known_node_kept_seconds":        int64(peerCacheMaxAge / time.Second),
		"known_nodes_written_seconds":    int64(peerCacheSaveInterval / time.Second),
		"known_nodes_asked_for_blocks":   peerCacheSyncGateways,
		"nodes_heard_from_kept":          MaxPeerMapCapacity,
		"peer_list_items_at_most":        peerListItemsAtMost,
		"connections_for_one_address":    maxConnectionsPerAddress,
		"limiter_idle_forgotten_seconds": int64((30 * time.Minute) / time.Second),
	}

	// --- Names of addresses -------------------------------------------------
	type hostAnswer struct {
		Host          string `json:"host"`
		LimitKey      string `json:"limit_key"`
		LooksLikeKey  bool   `json:"looks_like_limit_key"`
		OwnName       string `json:"own_name"` // the name it is noted under as this machine's own; empty if it is not noted
		HostOfAddress string `json:"host_of_address"`
	}
	hostTexts := []string{
		"203.0.113.9", "203.0.113.09", "203.0.113", "1.2.3.4.5", "256.1.1.1", "0.0.0.0", "255.255.255.255", "127.0.0.1", "127.255.0.3",
		"224.0.0.1", "239.255.255.250", "10.0.0.1", "192.168.1.1", "169.254.1.1", " 203.0.113.9", "203.0.113.9 ", "0x7f.0.0.1", "1.2.3.4/24",
		"::ffff:203.0.113.9", "0:0:0:0:0:ffff:203.0.113.9", "0:0:0:0:0:ffff:cb00:7109", "::203.0.113.9", "::ffff:127.0.0.1", "::ffff:0.0.0.0", "::ffff:224.0.0.1",
		"2001:db8:1:2:3:4:5:6", "2001:db8:1:2::", "2001:DB8:1:2::9", "2001:db8:1:2::/64", "2001:db8:1:2::9/64", "2001:db8:1:2::/63", "2001:db8:1:2::/128", "2001:DB8:1:2::/64", "2001:db8:1:2:0:0:0:0/64",
		"2001:db8::/64", "2001:db8:0:0::/64", "::/64", "::1", "::", "::1/64", "fe80::1", "fe80::1%eth0", "fe80::/64", "ff02::1", "ff00::/64",
		"1:2:3:4:5:6:7:8", "1:2:3:4:5:6:7::", "::2:3:4:5:6:7:8", "1::8", "1:0:0:2:0:0:0:3", "1:0:0:0:2:0:0:3", "0:0:1:0:0:1:0:0", "1:2:3:4:5:6:1.2.3.4", "1:2:3:4:5:6:7:8:9", "1:2:3:4:5:6:7", "12345::1", "::g",
		"203.0.113.9/32", "203.0.113.9/64", "64", "/64", "seed1.covenantstandard.online", "localhost", "", "[::1]", "[2001:db8::1]",
	}
	var hosts []hostAnswer
	for _, host := range hostTexts {
		clearOwn()
		noteOwnHost(host)
		ownName := ""
		ownHosts.RLock()
		if names := standingSorted(ownHosts.set); len(names) > 0 {
			ownName = names[0]
		}
		ownHosts.RUnlock()
		hosts = append(hosts, hostAnswer{Host: host, LimitKey: limitKey(host), LooksLikeKey: looksLikeLimitKey(host), OwnName: ownName, HostOfAddress: hostOfAddress(host)})
	}
	clearOwn()

	// --- An address with its port -----------------------------------------------
	type listedAnswer struct {
		Address string `json:"address"`
		Taken   bool   `json:"taken"`
	}
	type addressAnswer struct {
		Text          string       `json:"text"`
		Normalized    string       `json:"normalized"`
		HostOfAddress string       `json:"host_of_address"`
		OnDevnet      listedAnswer `json:"listed_on_devnet"`
		OnTestnet     listedAnswer `json:"listed_on_cvn_testnet"`
	}
	addressTexts := []string{
		"203.0.113.9:28080", "203.0.113.9:18080", "203.0.113.9:8080", "203.0.113.9:0", "203.0.113.9:65535", "203.0.113.9:65536", "203.0.113.9:-1", "203.0.113.9:+80", "203.0.113.9:080", "203.0.113.9:028080", "203.0.113.9:18080 ",
		" 203.0.113.9:18080", "203.0.113.9:18080\r", "\r203.0.113.9:28080\r\n", "203.0.113.9", "203.0.113.9:", ":18080", ":28080", "203.0.113.9:http", "203.0.113.9:18080:1", "203.0.113.09:18080",
		"127.0.0.1:18080", "127.0.0.1:28080", "0.0.0.0:18080", "224.0.0.1:18080", "255.255.255.255:18080", "10.0.0.1:28080",
		"[::ffff:203.0.113.9]:18080", "[0:0:0:0:0:ffff:203.0.113.9]:28080", "[0:0:0:0:0:ffff:cb00:7109]:18080", "::ffff:203.0.113.9:18080", "[::ffff:127.0.0.1]:18080", "[::ffff:0.0.0.0]:18080",
		"[2001:db8::1]:18080", "[2001:DB8:0:0::1]:28080", "2001:db8::1:18080", "[2001:db8::1]", "[2001:db8::1]:", "[::1]:18080", "[::]:18080", "[ff02::1]:18080", "[fe80::1%eth0]:18080", "[fe80::1]:28080", "[2001:db8::1%]:18080",
		"207.148.67.11:18080", "207.148.67.11:28080", "207.148.67.11:18081", "seed1.covenantstandard.online:18080", "localhost:28080", "example.com:18080", "[example.com]:18080",
		"http://203.0.113.9:18081", "http://203.0.113.9:18081/", "http://203.0.113.9:18081/blocks?from=5#top", "https://203.0.113.9", "http://[2001:db8::1]:18081", "http://[2001:db8::1]", "http://user:pass@203.0.113.9:18081", "http://example.com:18081/x",
		"HTTP://203.0.113.9:18081", "http://203.0.113.9:port", "http://[2001:db8::1", "http://", "://203.0.113.9", "http:203.0.113.9:18081", "http:/203.0.113.9:18081", "tcp://203.0.113.9:18080", "http://203.0.113.9:18081 ", " http://203.0.113.9:18081",
		"http://203.0.113.9:18081\n", "http://exa mple.com", "http://example.com:", "http://%31.2.3.4:5", "http://[fe80::1%25eth0]:18081", "//203.0.113.9:18081", "203.0.113.9:18081/path", strings.Repeat("9", 300) + ":18080", "",
		"[::ffff:203.0.113.9%eth0]:18080", "[::ffff:cb00:7109%1]:28080", "203.0.113.9%eth0:18080", "[fe80::1%25eth0]:18080", "[203.0.113.9]:18080", "[::203.0.113.9]:18080", "[1:2:3:4:5:6:7::]:28080", "[::2:3:4:5:6:7:8]:28080",
		"http://[example.com]:18081", "http://[203.0.113.9]:18081", "http://[::ffff:203.0.113.9]:18081", "http://[::1%25]:18081", "http://[::1%eth0]:18081", "http://[::1]x:18081", "http://[::1]:18081x", "http://[::g]:18081",
		"http://h/%zz", "http://h/a#%zz", "http://h?%zz", "http://us er@h", "http://us%zzer@h:1", "http://a@b@h:1", "http://h:1:2", "http://h\tx", "http://h\\x", "http://h^x:9", "http://h|x", "http://H.Example:80", "http://h.example:080",
		"*", "*://h", "1http://h", "h+ttp://h:5", "ht_tp://h:5", "http://:18081", "http://@h", "http://h:", "http://é.example:5", "http://%C3%A9.example:5", "http://h%2Fx", "http:///h:5", "http:////h:5", "//h:5", "///h:5", "http://h:5//x@y:6",
		"HTTP://h:1:2", "HtTpS://h:1:2", "tcp://h:1:2", "TCP://h:1:2:3", "ws://h:1:x", "http://h:1?x#y", "http://h?", "http://h??", "http://h/a?b?", "mailto:someone@h:5", "http:h", "http://[::1]:5/x%", "http://h/%4", "http://h/%41",
		"239.255.255.250:18080", "232.1.2.3:28080", "225.0.0.1:18080", "240.0.0.1:18080", "223.255.255.255:28080", "[ff00::1]:18080", "[fe00::1]:28080",
		"203.0.\r113.9:18080", "203.0.113.9:18\r080", "203\r.0.113.9\r:28080", "\r\n203.0.113.9:28080\n",
		"http://203.0.113.9:18081/a\tb", "http://203.0.113.9:18081/\x7f", "http://203.0.113.9:18081?a\x01", "http://203.0.113.9:18081#\x02",
		"http://h[::1]:5", "http://a[b", "http://a[b]:5", "http://[::1][::2]:5", "http://x@[::1]:5", "tcp://a[b:5",
	}
	var addresses []addressAnswer
	for _, text := range addressTexts {
		answer := addressAnswer{Text: text, Normalized: normalizePeerAddress(text), HostOfAddress: hostOfAddress(text)}
		standingOnNetwork(t, "devnet", nil, func() {
			answer.OnDevnet.Address, answer.OnDevnet.Taken = listedPeerAddress(text)
		})
		standingOnNetwork(t, "cvn_testnet", nil, func() {
			answer.OnTestnet.Address, answer.OnTestnet.Taken = listedPeerAddress(text)
		})
		addresses = append(addresses, answer)
	}

	// --- A list of nodes another node sent ------------------------------------
	type peerListAnswer struct {
		Note    string   `json:"note"`
		DataHex string   `json:"data_hex,omitempty"`
		Many    int      `json:"many,omitempty"` // a list of this many texts "n"
		Outcome string   `json:"outcome"`        // read, too many, refused
		Items   []string `json:"items"`
	}
	var peerLists []peerListAnswer
	peerList := func(note string, data []byte, many int) {
		answer := peerListAnswer{Note: note, Many: many, Items: []string{}}
		if many > 0 {
			data = []byte(`["n"` + strings.Repeat(`,"n"`, many-1) + `]`)
		} else {
			answer.DataHex = hex.EncodeToString(data)
		}
		items, err := decodePeerList(data)
		switch {
		case err == nil:
			answer.Outcome = "read"
			if many == 0 {
				answer.Items = append(answer.Items, items...)
			}
		case errors.Is(err, errTooManyListItems):
			answer.Outcome = "too many"
		default:
			answer.Outcome = "refused"
		}
		peerLists = append(peerLists, answer)
	}
	for _, text := range []string{
		`["203.0.113.9:18080","203.0.113.10:18080"]`, `[]`, `null`, ` [ "a" , "b" ] `, `["a",null,"c"]`, `["a",5]`, `["a",["b"]]`, `["a",{"b":1}]`, `["a",true]`,
		`{"a":"b"}`, `"a"`, `5`, `true`, ``, `[`, `["a"`, `["a",]`, `["a"]x`, `["a"] ["b"]`, `["aA\n\"]", "[,]"]`, `["😀","\ud83d","\ude00x"]`,
		`["a]","[b",",",""]`, `[[[[[]]]]]`, `[[],[],[]]`,
	} {
		peerList(text, []byte(text), 0)
	}
	peerList("bytes that are not valid text", []byte{'[', '"', 'a', 0xff, 0xfe, 'b', '"', ']'}, 0)
	peerList("as many items as a list may have", nil, peerListItemsAtMost)
	peerList("one item more than a list may have", nil, peerListItemsAtMost+1)
	peerList("many lists inside one, more items in all than a list may have", []byte("["+strings.Repeat(`["n","n","n"],`, 150)+`"n"]`), 0)

	// --- Who is never refused ---------------------------------------------------
	type trustedAnswer struct {
		Network string   `json:"network"`
		Named   []string `json:"named"`
		Keys    []string `json:"keys"`
	}
	var trusted []trustedAnswer
	for _, network := range []string{"devnet", "cvn_testnet"} {
		for _, named := range [][]string{
			{},
			{"198.51.100.7:28080", "http://198.51.100.8:28081", "198.51.100.9", "[2001:db8:7:8::1]:28080", "http://[2001:db8:9:a::5]:28081/", "::ffff:198.51.100.10", "node.example.com:28080", "http://node.example.org", "", "  198.51.100.11:28080  ", "://x", "http://[bad"},
		} {
			standingOnNetwork(t, network, named, func() {
				trusted = append(trusted, trustedAnswer{Network: network, Named: append([]string{}, named...), Keys: standingSorted(neverRefusedKeys())})
			})
		}
	}

	// --- Faults, refusals and good records, step by step ---------------------------
	privateKey, publicKey, _, err := GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	var soundTransfer Transaction
	standingOnNetwork(t, "devnet", nil, func() {
		soundTransfer, err = BuildSignedTransfer(privateKey, publicKey, testAddress("someone"), cvn("10"), cvn("0.5"), []SpendableCoin{{TxID: "TX_A", Index: 0, Amount: UnitsAmount(cvn("50"))}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := CheckTransferStandalone(soundTransfer); err != nil {
			t.Fatalf("the tool's own transfer is not sound in itself: %v", err)
		}
	})
	spoiledTransfer := soundTransfer
	spoiledTransfer.Signature = "not|a signature"
	standingOnNetwork(t, "devnet", nil, func() {
		if _, err := CheckTransferStandalone(spoiledTransfer); err == nil {
			t.Fatal("the tool's spoiled transfer passes the checks")
		}
	})

	type standingStep struct {
		Do      string `json:"do"`
		Address string `json:"address,omitempty"`
		Points  int    `json:"points,omitempty"`
		What    string `json:"what,omitempty"`
		Seconds int64  `json:"seconds,omitempty"`
		Count   int    `json:"count,omitempty"`
		Height  int    `json:"height,omitempty"`
		Placed  bool   `json:"placed,omitempty"`
		Verdict string `json:"verdict,omitempty"` // not judged, sound, breaks a rule
		Refusal string `json:"refusal,omitempty"` // none, already known, another
		Sound   bool   `json:"sound,omitempty"`
		// What came of it.
		Says            []string         `json:"says"`
		IsRefused       bool             `json:"is_refused"`      // of the step's address
		HasGoodRecord   bool             `json:"has_good_record"` // of the step's address
		RefusalsToWrite bool             `json:"refusals_to_write"`
		GoodToWrite     bool             `json:"good_to_write"`
		RefusedCount    int              `json:"refused_count"`
		GoodCount       int              `json:"good_count"`
		FaultsCount     int              `json:"faults_count"`
		Refused         map[string]int64 `json:"refused,omitempty"` // seconds still to run; left out of a large table
		Good            map[string]int64 `json:"good,omitempty"`    // seconds ago
		Faults          map[string]int   `json:"faults,omitempty"`
		Gone            []string         `json:"gone"` // what left the tables of refusals and good records
	}
	type standingScript struct {
		Note    string         `json:"note"`
		Network string         `json:"network"`
		Named   []string       `json:"named"`
		Steps   []standingStep `json:"steps"`
	}
	var scripts []standingScript
	verdicts := map[string]blockVerdict{"not judged": blockNotJudged, "sound": blockSound, "breaks a rule": blockBreaksARule}
	runStanding := func(note, network string, named []string, steps []standingStep) {
		standingReset()
		standingOnNetwork(t, network, named, func() {
			for i := range steps {
				step := &steps[i]
				refusedBefore, goodBefore, _ := standingTables(time.Now())
				atomic.StoreInt32(&refusedPeersChanged, 0)
				atomic.StoreInt32(&goodRecordsChanged, 0)
				step.Says = standingSays(func() {
					now := time.Now()
					switch step.Do {
					case "fault":
						notePeerFault(step.Address, step.Points, step.What)
					case "malformed":
						flagMalformedIP(step.Address)
					case "ban":
						banPeer(step.Address, step.What)
					case "refuse":
						refusePeer(step.Address, time.Duration(step.Seconds)*time.Second)
					case "good_block":
						noteGoodBlockFrom(step.Address)
					case "forget_good":
						forgetGoodRecord(step.Address)
					case "block":
						verdict, known := verdicts[step.Verdict]
						if !known {
							t.Fatalf("%s: no such verdict as %q", note, step.Verdict)
						}
						holdSenderToBlock(step.Address, Block{Index: int64(step.Height)}, step.Placed, verdict)
					case "transfer":
						var refusal error
						switch step.Refusal {
						case "none":
						case "already known":
							refusal = errors.New("already known")
						case "another":
							refusal = errors.New("coin does not exist")
						default:
							t.Fatalf("%s: no such refusal as %q", note, step.Refusal)
						}
						sent := spoiledTransfer
						if step.Sound {
							sent = soundTransfer
						}
						holdSenderToTransfer(step.Address, sent, refusal)
					case "set_refused": // straight into the table: ends so many seconds from now
						BlacklistMutex.Lock()
						MaliciousIPBlacklist[step.Address] = now.Add(time.Duration(step.Seconds) * time.Second)
						BlacklistMutex.Unlock()
					case "set_good": // straight into the table: earned so many seconds ago
						peerGood.Lock()
						peerGood.at[step.Address] = now.Add(-time.Duration(step.Seconds) * time.Second)
						peerGood.Unlock()
					case "set_said": // the owner was last told so many seconds ago
						atomic.StoreInt64(&saidTrustedNodeDisagrees, now.Unix()-step.Seconds)
					case "fill_refused": // so many refusals, the first ending soonest
						BlacklistMutex.Lock()
						for n := 0; n < step.Count; n++ {
							MaliciousIPBlacklist[fmt.Sprintf("10.%d.%d.%d", n>>16, (n>>8)&255, n&255)] = now.Add(time.Duration(1000+n) * time.Second)
						}
						BlacklistMutex.Unlock()
					case "fill_good": // so many good records, the first the oldest
						peerGood.Lock()
						for n := 0; n < step.Count; n++ {
							peerGood.at[fmt.Sprintf("10.%d.%d.%d", n>>16, (n>>8)&255, n&255)] = now.Add(-time.Duration(40000-n) * time.Second)
						}
						peerGood.Unlock()
					case "fill_faults": // so many addresses with one point each
						IPRegistryMutex.Lock()
						for n := 0; n < step.Count; n++ {
							IPMalformedTrack[fmt.Sprintf("10.%d.%d.%d", n>>16, (n>>8)&255, n&255)] = 1
						}
						IPRegistryMutex.Unlock()
					case "prune": // the tables are gone through as if it were so many seconds later
						pruneNetworkTables(now.Add(time.Duration(step.Seconds) * time.Second))
					case "ask":
					default:
						t.Fatalf("%s: no such step as %q", note, step.Do)
					}
				})
				now := time.Now()
				refused, good, faults := standingTables(now)
				step.IsRefused, step.HasGoodRecord = peerIsBanned(step.Address), peerHasGoodRecord(step.Address)
				step.RefusalsToWrite = atomic.LoadInt32(&refusedPeersChanged) == 1
				step.GoodToWrite = atomic.LoadInt32(&goodRecordsChanged) == 1
				step.RefusedCount, step.GoodCount, step.FaultsCount = len(refused), len(good), len(faults)
				if len(refused) <= 12 {
					step.Refused = refused
				}
				if len(good) <= 12 {
					step.Good = good
				}
				if len(faults) <= 12 {
					step.Faults = faults
				}
				step.Gone = []string{}
				for key := range refusedBefore {
					if _, still := refused[key]; !still {
						step.Gone = append(step.Gone, "refused:"+key)
					}
				}
				for key := range goodBefore {
					if _, still := good[key]; !still {
						step.Gone = append(step.Gone, "good:"+key)
					}
				}
				sort.Strings(step.Gone)
			}
		})
		if named == nil {
			named = []string{}
		}
		scripts = append(scripts, standingScript{Note: note, Network: network, Named: named, Steps: steps})
	}
	fault := func(address string, points int, what string) standingStep {
		return standingStep{Do: "fault", Address: address, Points: points, What: what}
	}
	do := func(what, address string) standingStep { return standingStep{Do: what, Address: address} }
	timed := func(what, address string, seconds int64) standingStep {
		return standingStep{Do: what, Address: address, Seconds: seconds}
	}
	block := func(from string, height int, placed bool, verdict string) standingStep {
		return standingStep{Do: "block", Address: from, Height: height, Placed: placed, Verdict: verdict}
	}
	transfer := func(from, refusal string, sound bool) standingStep {
		return standingStep{Do: "transfer", Address: from, Refusal: refusal, Sound: sound}
	}
	const seed, stranger, other = "207.148.67.11", "203.0.113.40", "203.0.113.41"

	runStanding("points add up to a refusal of five minutes", "devnet", nil, []standingStep{
		fault(stranger, 1, "a malformed message"), fault(stranger, 0, "nothing"), fault(stranger, -3, "less than nothing"), fault("", 5, "nobody"),
		fault(stranger, 8, "eight at once"), fault(other, 9, "nine at once"), fault(stranger, 1, "the tenth point"), do("ask", other),
		fault(stranger, 1, "one more while refused"), fault(other, 25, "far more than ten"), do("ask", stranger),
		fault("203.0.113.42", 0, "no points for an address not yet counted"), fault("203.0.113.43", -2, "less than none for another"), do("ask", "203.0.113.42"),
	})
	runStanding("ten malformed messages, and the same address written three ways", "devnet", nil, []standingStep{
		do("malformed", "203.0.113.50"), do("malformed", "::ffff:203.0.113.50"), do("malformed", "0:0:0:0:0:ffff:203.0.113.50"), do("malformed", "203.0.113.50"),
		do("malformed", "203.0.113.50"), do("malformed", "203.0.113.50"), do("malformed", "203.0.113.50"), do("malformed", "203.0.113.50"), do("malformed", "203.0.113.50"),
		do("ask", "203.0.113.50"), do("malformed", "203.0.113.50"), do("ask", "::ffff:203.0.113.50"),
		do("malformed", "2001:db8:1:2::5"), do("malformed", "2001:db8:1:2:ffff::9"), do("ask", "2001:db8:1:2::77"), do("malformed", "not an address"), do("ask", "not an address"),
	})
	runStanding("a ban, a longer and a shorter refusal, and what a ban does to a good record", "devnet", nil, []standingStep{
		do("good_block", stranger), do("ask", stranger), {Do: "ban", Address: stranger, What: "sent something no honest node sends"}, do("good_block", stranger),
		timed("refuse", stranger, 60), timed("refuse", stranger, 3600), timed("refuse", other, 60), timed("refuse", other, 30), do("good_block", other), do("forget_good", other),
		{Do: "ban", Address: "", What: "nobody"}, timed("refuse", "", 60), do("forget_good", "203.0.113.99"),
	})
	runStanding("a block and its sender", "devnet", nil, []standingStep{
		block(stranger, 7, true, "sound"), block(stranger, 8, false, "not judged"), block(stranger, 9, false, "sound"), block("", 10, true, "sound"), block("", 11, false, "breaks a rule"),
		block(other, 12, true, "breaks a rule"), block(stranger, 13, false, "breaks a rule"), block(stranger, 14, true, "sound"), do("ask", stranger), do("ask", other),
	})
	runStanding("transfers and their sender", "devnet", nil, []standingStep{
		transfer(stranger, "none", false), transfer(stranger, "already known", false), transfer(stranger, "another", true), transfer("", "another", false),
		transfer(stranger, "another", false), transfer(stranger, "another", false), transfer(stranger, "another", false), transfer(stranger, "another", false), do("ask", stranger),
		transfer(stranger, "another", false), do("ask", stranger),
	})
	runStanding("a seed is not shut out, and its owner is told once in ten minutes", "cvn_testnet", []string{"198.51.100.7:18080", "http://198.51.100.8:18081"}, []standingStep{
		fault(seed, 10, "ten at once"), fault(seed, 10, "ten more"), do("ask", seed),
		{Do: "ban", Address: seed, What: "sent a block with false proof of work"}, {Do: "ban", Address: seed, What: "did it again"},
		timed("set_said", "", 590), {Do: "ban", Address: seed, What: "a little under ten minutes later"},
		timed("set_said", "", 610), {Do: "ban", Address: seed, What: "a little over ten minutes later"}, {Do: "ban", Address: "64.177.44.185", What: "another seed, straight after"},
		timed("set_said", "", 700), block(seed, 21, false, "breaks a rule"), block("198.51.100.7", 22, false, "breaks a rule"),
		timed("set_said", "", 700), block("198.51.100.8", 23, false, "breaks a rule"), timed("refuse", seed, 600), timed("refuse", "198.51.100.8", 600), do("ask", seed),
		do("good_block", seed), block(seed, 24, true, "sound"), fault("198.51.100.9", 10, "a stranger beside them"), block("198.51.100.9", 25, false, "breaks a rule"),
	})
	runStanding("a good record lasts a day", "devnet", nil, []standingStep{
		timed("set_good", stranger, 86390), do("ask", stranger), timed("set_good", stranger, 86410), do("ask", stranger), timed("set_good", stranger, -3600), do("ask", stranger),
		timed("set_good", other, 100), timed("set_refused", other, 60), do("ask", other), do("good_block", other), timed("set_refused", other, -5), do("ask", other), do("good_block", other),
		timed("set_good", "198.51.100.1", 80000), timed("set_good", "198.51.100.2", 100), timed("prune", "", 6390), timed("prune", "", 6410),
	})
	runStanding("the tables are gone through", "devnet", nil, []standingStep{
		timed("set_refused", stranger, 300), timed("set_refused", other, 5), fault("198.51.100.3", 4, "four points"), timed("prune", "", 0), timed("prune", "", 10), fault("198.51.100.3", 4, "four more"),
		timed("prune", "", 290), timed("prune", "", 310), timed("prune", "", 310),
	})
	runStanding("a full table of refusals lets go of the one that ends soonest", "devnet", nil, []standingStep{
		{Do: "fill_refused", Count: refusalsKept}, timed("refuse", "10.0.0.5", 5000), timed("refuse", stranger, 600), timed("refuse", other, 5), do("ask", "10.0.0.0"), do("ask", "10.0.0.1"), do("ask", other),
	})
	runStanding("a full table of good records lets go of the oldest", "devnet", nil, []standingStep{
		{Do: "fill_good", Count: goodRecordsKept}, do("good_block", "10.0.0.5"), do("good_block", stranger), do("good_block", other), do("ask", "10.0.0.0"), do("ask", "10.0.0.1"), do("ask", "10.0.0.2"),
	})
	runStanding("a full table of points starts afresh", "devnet", nil, []standingStep{
		{Do: "fill_faults", Count: faultCountsKept - 1}, fault(stranger, 3, "three points"), fault("10.0.0.5", 1, "an address already counted"), fault(other, 2, "one address too many"), fault(stranger, 3, "three again"),
	})

	// --- The file of refusals ---------------------------------------------------
	type tableEntry struct {
		Key     string `json:"key"`
		Seconds int64  `json:"seconds"`
	}
	type fileCase struct {
		Note     string       `json:"note"`
		Network  string       `json:"network"`
		Named    []string     `json:"named"`
		Missing  bool         `json:"missing,omitempty"`  // there is no file
		Template string       `json:"template,omitempty"` // <+300> is the moment 300 seconds from now
		Many     int          `json:"many,omitempty"`     // so many entries, 10.0.0.0 onwards, each <+300> for a refusal and <-300> for a good record
		PadTo    int          `json:"pad_to,omitempty"`   // spaces are added until the file is so many bytes
		Before   []tableEntry `json:"before"`             // what the table held before the file was read
		Refused  []tableEntry `json:"refused,omitempty"`  // for a file of good records: who was refused when it was read
		// What came of it.
		Taken      int          `json:"taken"`
		ToWrite    bool         `json:"to_write"` // whether the file is to be written again
		Says       []string     `json:"says"`
		AfterCount int          `json:"after_count"`
		After      []tableEntry `json:"after,omitempty"` // left out of a large table
		Written    bool         `json:"written"`
		SavedShape string       `json:"saved_shape,omitempty"` // the file as written, with N for every moment; left out of a large one
	}
	manyEntries := func(count int, name string, offset string) string {
		entries := make([]string, 0, count)
		for n := 0; n < count; n++ {
			entries = append(entries, fmt.Sprintf(`{"address":"10.%d.%d.%d","%s":%s}`, n>>16, (n>>8)&255, n&255, name, offset))
		}
		return "[" + strings.Join(entries, ",") + "]"
	}
	sortedEntries := func(table map[string]int64) []tableEntry {
		entries := make([]tableEntry, 0, len(table))
		for key, seconds := range table {
			entries = append(entries, tableEntry{Key: key, Seconds: seconds})
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Key < entries[j].Key })
		return entries
	}
	cachePath := filepath.Join(folder, "peers.json")
	fileText := func(c *fileCase, name, offset string, base int64) (string, bool) {
		if c.Missing {
			return "", false
		}
		text := standingFill(c.Template, base)
		if c.Many > 0 {
			text = standingFill(manyEntries(c.Many, name, offset), base)
		}
		if c.PadTo > len(text) {
			text += strings.Repeat(" ", c.PadTo-len(text))
		}
		return text, true
	}
	var refusalFiles []fileCase
	refusalFile := func(c fileCase) {
		standingReset()
		if c.Before == nil {
			c.Before = []tableEntry{}
		}
		if c.Named == nil {
			c.Named = []string{}
		}
		standingOnNetwork(t, c.Network, c.Named, func() {
			Params.PeerCacheFile = cachePath
			path := refusedPeersFile()
			_ = os.Remove(path)
			base := standingSecondStart()
			if text, present := fileText(&c, "until", "<+300>", base); present {
				if err := os.WriteFile(path, []byte(text), 0644); err != nil {
					t.Fatal(err)
				}
			}
			BlacklistMutex.Lock()
			for _, held := range c.Before {
				MaliciousIPBlacklist[held.Key] = time.Now().Add(time.Duration(held.Seconds) * time.Second)
			}
			BlacklistMutex.Unlock()
			c.Says = standingSays(func() { c.Taken = loadRefusedPeers() })
			for i, line := range c.Says {
				c.Says[i] = strings.ReplaceAll(line, path, "FILE")
			}
			c.ToWrite = atomic.LoadInt32(&refusedPeersChanged) == 1
			refused, _, _ := standingTables(time.Unix(base, 0))
			c.AfterCount = len(refused)
			if len(refused) <= 12 {
				c.After = sortedEntries(refused)
			}
			_ = os.Remove(path)
			c.Written = saveRefusedPeers()
			if saved, err := os.ReadFile(path); err == nil && len(refused) <= 12 {
				c.SavedShape = standingShape(string(saved))
			}
			_ = os.Remove(path)
		})
		refusalFiles = append(refusalFiles, c)
	}
	entry := func(address, moment string) string {
		return `{"address":"` + address + `","until":` + moment + `}`
	}
	list := func(entries ...string) string { return "[" + strings.Join(entries, ",") + "]" }
	refusalFile(fileCase{Note: "no file", Network: "devnet", Missing: true})
	refusalFile(fileCase{Note: "an empty list", Network: "devnet", Template: `[]`})
	refusalFile(fileCase{Note: "nothing in the file", Network: "devnet", Template: ``})
	refusalFile(fileCase{Note: "null", Network: "devnet", Template: `null`})
	refusalFile(fileCase{Note: "not a list of refusals", Network: "devnet", Template: `this is not a list of refusals`})
	refusalFile(fileCase{Note: "an object, not a list", Network: "devnet", Template: entry("198.51.100.1", "<+300>")})
	refusalFile(fileCase{Note: "refusals that are sound, ended, far ahead, and at the limits of a number", Network: "devnet", Template: list(
		entry("198.51.100.1", "<+300>"), entry("198.51.100.2", "<-3600>"), entry("198.51.100.3", "<+315360000>"), entry("198.51.100.4", "<+590>"), entry("198.51.100.5", "<+610>"),
		entry("198.51.100.6", "0"), entry("198.51.100.7", "-1"), entry("198.51.100.8", "9223372036854775807"), entry("198.51.100.9", "-9223372036854775808"),
		entry("198.51.100.10", "9223371974719179007"), entry("198.51.100.11", "9223371974719179008"), entry("198.51.100.12", "253402300800"), entry("198.51.100.13", "<+5>"))})
	refusalFile(fileCase{Note: "names that are and are not what the limits keep", Network: "devnet", Template: list(
		entry("not-an-address", "<+300>"), entry("2001:db8::1", "<+300>"), entry("2001:db8::5/64", "<+300>"), entry("2001:db8::/64", "<+300>"), entry("2001:DB8::/64", "<+300>"),
		entry("2001:db8:0:0::/64", "<+300>"), entry("::ffff:198.51.100.20", "<+300>"), entry("198.51.100.21 ", "<+300>"), entry("198.51.100.022", "<+300>"), entry("", "<+300>"),
		entry("198.51.100.23/32", "<+300>"), entry("fe80::/64", "<+300>"), entry("::/64", "<+300>"), entry("127.0.0.1", "<+300>"), entry("0.0.0.0", "<+300>"))})
	refusalFile(fileCase{Note: "the same address twice, and one already refused for longer and one for less", Network: "devnet",
		Before:   []tableEntry{{"198.51.100.31", 500}, {"198.51.100.32", 100}},
		Template: list(entry("198.51.100.30", "<+100>"), entry("198.51.100.30", "<+400>"), entry("198.51.100.30", "<+200>"), entry("198.51.100.31", "<+300>"), entry("198.51.100.32", "<+300>"))})
	refusalFile(fileCase{Note: "a refusal that has run out and is still in the table is not written", Network: "devnet",
		Before:   []tableEntry{{"198.51.100.33", -5}, {"198.51.100.34", 200}, {"198.51.100.35", -3600}},
		Template: list(entry("198.51.100.36", "<+300>"))})
	refusalFile(fileCase{Note: "a seed and a node the owner named are not refused from the file", Network: "cvn_testnet", Named: []string{"198.51.100.7:18080", "http://[2001:db8:9:a::5]:18081"},
		Template: list(entry("207.148.67.11", "<+300>"), entry("198.51.100.7", "<+300>"), entry("2001:db8:9:a::/64", "<+300>"), entry("198.51.100.40", "<+300>"))})
	refusalFile(fileCase{Note: "the reader's habits: other capitals, fields twice, fields unknown, null", Network: "devnet", Template: `[
		{"ADDRESS":"198.51.100.50","Until":<+300>},
		{"address":"198.51.100.51","until":<+100>,"until":<+400>,"address":"198.51.100.52"},
		{"address":"198.51.100.53","until":<+300>,"why":["a",{"b":null}]},
		null,
		{"address":null,"until":<+300>},
		{"address":"198.51.100.54","until":null},
		{},
		{"address":"198.51.100.55"},
		{"until":<+300>}
	]`})
	refusalFile(fileCase{Note: "a moment written as text", Network: "devnet", Template: list(entry("198.51.100.60", "<+300>"), entry("198.51.100.61", `"<+300>"`))})
	refusalFile(fileCase{Note: "a moment with a fraction", Network: "devnet", Template: list(entry("198.51.100.60", "<+300>"), entry("198.51.100.61", "<+300>.5"))})
	refusalFile(fileCase{Note: "a moment with an exponent", Network: "devnet", Template: list(entry("198.51.100.60", "<+300>"), entry("198.51.100.61", "1e30"))})
	refusalFile(fileCase{Note: "a moment too large for a number", Network: "devnet", Template: list(entry("198.51.100.60", "<+300>"), entry("198.51.100.61", "9223372036854775808"))})
	refusalFile(fileCase{Note: "an address that is a number", Network: "devnet", Template: `[{"address":5,"until":<+300>}]`})
	refusalFile(fileCase{Note: "an entry that is a list", Network: "devnet", Template: `[["198.51.100.60",<+300>]]`})
	refusalFile(fileCase{Note: "something after the list", Network: "devnet", Template: list(entry("198.51.100.60", "<+300>")) + " x"})
	refusalFile(fileCase{Note: "a file of exactly the largest size", Network: "devnet", Template: list(entry("198.51.100.60", "<+300>")), PadTo: refusedPeersFileLimit})
	refusalFile(fileCase{Note: "a file one byte over the largest size", Network: "devnet", Template: list(entry("198.51.100.60", "<+300>")), PadTo: refusedPeersFileLimit + 1})
	refusalFile(fileCase{Note: "as many entries as are kept", Network: "devnet", Many: refusalsKept})
	refusalFile(fileCase{Note: "one entry more than are kept", Network: "devnet", Many: refusalsKept + 1})

	// --- The file of good records -------------------------------------------------
	var goodFiles []fileCase
	goodFile := func(c fileCase) {
		standingReset()
		if c.Before == nil {
			c.Before = []tableEntry{}
		}
		if c.Named == nil {
			c.Named = []string{}
		}
		standingOnNetwork(t, c.Network, c.Named, func() {
			Params.PeerCacheFile = cachePath
			path := goodRecordsFile()
			_ = os.Remove(path)
			base := standingSecondStart()
			if text, present := fileText(&c, "at", "<-300>", base); present {
				if err := os.WriteFile(path, []byte(text), 0644); err != nil {
					t.Fatal(err)
				}
			}
			BlacklistMutex.Lock()
			for _, held := range c.Refused {
				MaliciousIPBlacklist[held.Key] = time.Now().Add(time.Duration(held.Seconds) * time.Second)
			}
			BlacklistMutex.Unlock()
			peerGood.Lock()
			for _, held := range c.Before {
				peerGood.at[held.Key] = time.Now().Add(-time.Duration(held.Seconds) * time.Second)
			}
			peerGood.Unlock()
			c.Says = standingSays(func() { c.Taken = loadGoodRecords() })
			c.ToWrite = atomic.LoadInt32(&goodRecordsChanged) == 1
			_, good, _ := standingTables(time.Unix(base, 0))
			c.AfterCount = len(good)
			if len(good) <= 12 {
				c.After = sortedEntries(good)
			}
			_ = os.Remove(path)
			c.Written = saveGoodRecords()
			if saved, err := os.ReadFile(path); err == nil && len(good) <= 12 {
				c.SavedShape = standingShape(string(saved))
			}
			_ = os.Remove(path)
		})
		goodFiles = append(goodFiles, c)
	}
	record := func(address, moment string) string {
		return `{"address":"` + address + `","at":` + moment + `}`
	}
	goodFile(fileCase{Note: "no file", Network: "devnet", Missing: true})
	goodFile(fileCase{Note: "an empty list", Network: "devnet", Template: `[]`})
	goodFile(fileCase{Note: "not a list of records", Network: "devnet", Template: `{"address":"198.51.100.1","at":<-300>}`})
	goodFile(fileCase{Note: "records that are fresh, a day old, ahead of the clock, and at the limits of a number", Network: "devnet", Template: list(
		record("198.51.100.1", "<-300>"), record("198.51.100.2", "<-86390>"), record("198.51.100.3", "<-86410>"), record("198.51.100.4", "<+3600>"), record("198.51.100.5", "<+315360000>"),
		record("198.51.100.6", "0"), record("198.51.100.7", "-1"), record("198.51.100.8", "9223372036854775807"), record("198.51.100.9", "-9223372036854775808"),
		record("198.51.100.10", "9223371974719179007"), record("198.51.100.11", "9223371974719179008"), record("198.51.100.12", "<-5>"))})
	goodFile(fileCase{Note: "names that are and are not what the limits keep, and an address that is refused", Network: "devnet",
		Refused: []tableEntry{{"198.51.100.24", 300}, {"198.51.100.25", -5}},
		Template: list(record("not-an-address", "<-300>"), record("2001:db8::1", "<-300>"), record("2001:db8::/64", "<-300>"), record("::ffff:198.51.100.20", "<-300>"), record("", "<-300>"),
			record("198.51.100.24", "<-300>"), record("198.51.100.25", "<-300>"), record("207.148.67.11", "<-300>"))})
	goodFile(fileCase{Note: "the same address twice, and one with a newer and one with an older record already", Network: "devnet",
		Before:   []tableEntry{{"198.51.100.31", 100}, {"198.51.100.32", 5000}},
		Template: list(record("198.51.100.30", "<-400>"), record("198.51.100.30", "<-100>"), record("198.51.100.30", "<-200>"), record("198.51.100.31", "<-300>"), record("198.51.100.32", "<-300>"))})
	goodFile(fileCase{Note: "a good record that has run out and is still in the table is not written", Network: "devnet",
		Before:   []tableEntry{{"198.51.100.33", 86410}, {"198.51.100.34", 200}, {"198.51.100.35", 900000}},
		Template: list(record("198.51.100.36", "<-300>"))})
	goodFile(fileCase{Note: "a moment with a fraction", Network: "devnet", Template: list(record("198.51.100.60", "<-300>"), record("198.51.100.61", "<-300>.5"))})
	goodFile(fileCase{Note: "a file one byte over the largest size", Network: "devnet", Template: list(record("198.51.100.60", "<-300>")), PadTo: refusedPeersFileLimit + 1})
	goodFile(fileCase{Note: "as many records as are kept", Network: "devnet", Many: goodRecordsKept})
	goodFile(fileCase{Note: "one record more than are kept", Network: "devnet", Many: goodRecordsKept + 1})

	// --- The list of known nodes -------------------------------------------------
	type knownNode struct {
		Address  string `json:"address"`
		LastSeen string `json:"last_seen"` // <+5> is five seconds after now; "now" is the moment it was asked
	}
	type knownStep struct {
		Do      string `json:"do"` // set, remember, forget
		Address string `json:"address"`
		Seconds int64  `json:"seconds,omitempty"`
		// What came of it.
		ToWrite bool        `json:"to_write"`
		Known   []knownNode `json:"known"`
	}
	type knownCase struct {
		Note     string      `json:"note"`
		Network  string      `json:"network"`
		Missing  bool        `json:"missing,omitempty"`
		Template string      `json:"template,omitempty"`
		Many     int         `json:"many,omitempty"` // so many entries, 198.18.0.0 onwards on the network's port, entry n seen n seconds ago
		Steps    []knownStep `json:"steps"`
		// What came of reading the file.
		Says              []string    `json:"says"`
		KnownCount        int         `json:"known_count"`
		Known             []knownNode `json:"known,omitempty"` // in the order they are tried; left out of a long list
		First             []knownNode `json:"first,omitempty"` // of a long list: the first three and the last three
		Last              []knownNode `json:"last,omitempty"`
		SavedText         string      `json:"saved_text,omitempty"` // the file as written again; left out of a long list
		MarkedAfterSaving bool        `json:"marked_after_saving"`  // whether the list is still marked "to write" once written
	}
	knownNow := func(base int64) []knownNode {
		peerCacheMutex.Lock()
		ordered := sortedPeerCacheLocked()
		peerCacheMutex.Unlock()
		known := make([]knownNode, 0, len(ordered))
		for _, node := range ordered {
			known = append(known, knownNode{Address: node.Address, LastSeen: standingMoment(strconv.FormatInt(node.LastSeen, 10), base)})
		}
		return known
	}
	clearKnown := func() {
		peerCacheMutex.Lock()
		for address := range peerCache {
			delete(peerCache, address)
		}
		peerCacheDirty = false
		peerCacheMutex.Unlock()
	}
	var knownFiles []knownCase
	knownFile := func(c knownCase) {
		clearKnown()
		if c.Steps == nil {
			c.Steps = []knownStep{}
		}
		standingOnNetwork(t, c.Network, nil, func() {
			Params.PeerCacheFile = cachePath
			_ = os.Remove(cachePath)
			base := time.Now().Unix()
			if !c.Missing {
				text := standingFill(c.Template, base)
				if c.Many > 0 {
					entries := make([]string, 0, c.Many)
					for n := 0; n < c.Many; n++ {
						entries = append(entries, fmt.Sprintf(`{"address":"198.18.%d.%d:%d","last_seen":%d}`, n>>8, n&255, Params.GossipPort, base-int64(n)))
					}
					text = "[" + strings.Join(entries, ",") + "]"
				}
				if err := os.WriteFile(cachePath, []byte(text), 0644); err != nil {
					t.Fatal(err)
				}
			}
			c.Says = standingSays(loadPeerCache)
			for i, line := range c.Says {
				c.Says[i] = strings.ReplaceAll(line, cachePath, "FILE")
			}
			known := knownNow(base)
			c.KnownCount = len(known)
			if len(known) <= 12 {
				c.Known = known
			} else {
				c.First, c.Last = known[:3], known[len(known)-3:]
			}
			_ = os.Remove(cachePath)
			peerCacheMutex.Lock()
			peerCacheDirty = true
			peerCacheMutex.Unlock()
			savePeerCacheIfDirty()
			peerCacheMutex.Lock()
			c.MarkedAfterSaving = peerCacheDirty
			peerCacheMutex.Unlock()
			if saved, err := os.ReadFile(cachePath); err == nil && len(known) <= 12 {
				c.SavedText = standingMoments(string(saved), base)
			}
			_ = os.Remove(cachePath)
			for i := range c.Steps {
				step := &c.Steps[i]
				peerCacheMutex.Lock()
				peerCacheDirty = false
				peerCacheMutex.Unlock()
				stepBase := time.Now().Unix()
				switch step.Do {
				case "set": // straight into the list: reached so many seconds ago
					peerCacheMutex.Lock()
					peerCache[step.Address] = stepBase - step.Seconds
					peerCacheMutex.Unlock()
				case "remember":
					rememberReachablePeer(step.Address)
				case "forget":
					forgetCachedPeer(step.Address)
				default:
					t.Fatalf("%s: no such step as %q", c.Note, step.Do)
				}
				peerCacheMutex.Lock()
				step.ToWrite = peerCacheDirty
				peerCacheMutex.Unlock()
				step.Known = knownNow(stepBase)
				for k := range step.Known {
					if step.Known[k].LastSeen == "<+0>" || step.Known[k].LastSeen == "<+1>" || step.Known[k].LastSeen == "<-1>" {
						step.Known[k].LastSeen = "now"
					}
				}
			}
		})
		knownFiles = append(knownFiles, c)
	}
	seen := func(address, moment string) string {
		return `{"address":"` + address + `","last_seen":` + moment + `}`
	}
	knownFile(knownCase{Note: "no file", Network: "devnet", Missing: true})
	knownFile(knownCase{Note: "an empty list", Network: "devnet", Template: `[]`})
	knownFile(knownCase{Note: "not a list of nodes", Network: "devnet", Template: `this is not a list of nodes`})
	knownFile(knownCase{Note: "nodes reached lately, long ago, ahead of the clock, and at the limits of a number", Network: "devnet", Template: list(
		seen("198.51.100.1:28080", "<-300>"), seen("198.51.100.2:28080", "<-2591990>"), seen("198.51.100.3:28080", "<-2592010>"), seen("198.51.100.4:28080", "<+3590>"), seen("198.51.100.5:28080", "<+3610>"),
		seen("198.51.100.6:28080", "0"), seen("198.51.100.7:28080", "-1"), seen("198.51.100.8:28080", "9223372036854775807"), seen("198.51.100.9:28080", "-9223372036854775808"),
		seen("198.51.100.10:28080", "-9223371974719179009"), seen("198.51.100.11:28080", "-9223372036854775000"), seen("198.51.100.12:28080", "<-10>"))})
	knownFile(knownCase{Note: "addresses that are and are not usable, and the same node written several ways", Network: "devnet", Template: list(
		seen("198.51.100.20:28080", "<-10>"), seen(" 198.51.100.21:28080 ", "<-20>"), seen("198.51.100.22", "<-30>"), seen("198.51.100.23:0", "<-40>"), seen("198.51.100.24:65536", "<-50>"),
		seen("127.0.0.1:28080", "<-60>"), seen("0.0.0.0:28080", "<-70>"), seen("224.0.0.1:28080", "<-80>"), seen("node.example.com:28080", "<-90>"), seen("[2001:DB8::1]:28080", "<-100>"),
		seen("[::ffff:198.51.100.20]:28080", "<-5>"), seen("198.51.100.20:028080", "<-200>"), seen("198.51.100.25:9", "<-110>"), seen("[::1]:28080", "<-120>"), seen("[ff02::1]:28080", "<-130>"))})
	knownFile(knownCase{Note: "nodes reached at the same moment are put in the order of their addresses", Network: "devnet", Template: list(
		seen("198.51.100.9:28080", "<-10>"), seen("198.51.100.10:28080", "<-10>"), seen("198.51.100.1:28080", "<-10>"), seen("[2001:db8::1]:28080", "<-10>"), seen("198.51.100.2:28080", "<-5>"))})
	knownFile(knownCase{Note: "more nodes than are kept", Network: "devnet", Many: peerCacheMaxEntries + 20})
	knownFile(knownCase{Note: "remembering and forgetting", Network: "devnet", Missing: true, Steps: []knownStep{
		{Do: "remember", Address: "198.51.100.1:28080"}, {Do: "remember", Address: "198.51.100.1:28080"}, {Do: "remember", Address: " 198.51.100.2:28080 "}, {Do: "remember", Address: "127.0.0.1:28080"},
		{Do: "remember", Address: "node.example.com:28080"}, {Do: "remember", Address: "[::ffff:198.51.100.1]:28080"},
		{Do: "set", Address: "198.51.100.3:28080", Seconds: 590}, {Do: "remember", Address: "198.51.100.3:28080"}, {Do: "set", Address: "198.51.100.4:28080", Seconds: 610}, {Do: "remember", Address: "198.51.100.4:28080"},
		{Do: "set", Address: "198.51.100.5:28080", Seconds: -100}, {Do: "remember", Address: "198.51.100.5:28080"},
		{Do: "forget", Address: "198.51.100.9:28080"}, {Do: "forget", Address: "198.51.100.2:28080"}, {Do: "forget", Address: "not an address"}, {Do: "forget", Address: "[::ffff:198.51.100.1]:28080"},
	}})

	// --- Whom to ask for blocks, and whom to call first ---------------------------------
	type askAnswer struct {
		Note          string   `json:"note"`
		Network       string   `json:"network"`
		ListenHost    string   `json:"listen_host"`
		Known         []string `json:"known"` // reached in this order, the first most lately
		AlreadyListed []string `json:"already_listed"`
		Gateways      []string `json:"gateways"`
		CallFirst     []string `json:"call_first"`
	}
	var asks []askAnswer
	ask := func(note, network, listenHost string, known, alreadyListed []string) {
		clearKnown()
		clearOwn()
		standingOnNetwork(t, network, nil, func() {
			Params.ListenHost = listenHost
			peerCacheMutex.Lock()
			for n, address := range known {
				peerCache[address] = time.Now().Unix() - int64(10*n)
			}
			peerCacheMutex.Unlock()
			answer := askAnswer{Note: note, Network: network, ListenHost: listenHost, Known: known, AlreadyListed: alreadyListed, Gateways: cachedPeerHTTPGateways(alreadyListed), CallFirst: seedsAndCachedPeers()}
			if answer.Gateways == nil {
				answer.Gateways = []string{}
			}
			if answer.CallFirst == nil {
				answer.CallFirst = []string{}
			}
			if answer.Known == nil {
				answer.Known = []string{}
			}
			if answer.AlreadyListed == nil {
				answer.AlreadyListed = []string{}
			}
			asks = append(asks, answer)
		})
		clearKnown()
	}
	sevenKnown := []string{"198.51.100.1:18080", "198.51.100.2:18080", "[2001:db8::3]:18080", "198.51.100.4:18080", "198.51.100.5:18080", "198.51.100.6:18080", "198.51.100.7:18080"}
	ask("nobody known, on a network with no seeds", "devnet", "", nil, nil)
	ask("nobody known, on a network with seeds", "cvn_testnet", "", nil, nil)
	ask("seven known, none listed already", "cvn_testnet", "", sevenKnown, nil)
	ask("seven known, three listed already", "cvn_testnet", "", sevenKnown, []string{"http://198.51.100.1:18081", "http://[2001:db8::3]:18081", "https://198.51.100.4:9/x", "http://198.51.100.50:18081"})
	ask("a seed among the known, and this node is a seed", "cvn_testnet", "207.148.67.11", []string{"207.148.67.11:18080", "64.177.44.185:18080", "198.51.100.1:18080", "207.148.67.11:9999"}, []string{"http://64.177.44.185:18081"})
	ask("a known node on the development network", "devnet", "198.51.100.1", []string{"198.51.100.1:28080", "198.51.100.2:28080", "198.51.100.1:28081"}, nil)

	// --- This machine's own addresses ----------------------------------------------
	type ownAsked struct {
		Text    string `json:"text"`
		Host    bool   `json:"own_host"`
		Gossip  bool   `json:"own_gossip_address"`
		SyncURL bool   `json:"own_sync_url"`
	}
	type ownAnswer struct {
		Note       string     `json:"note"`
		Network    string     `json:"network"`
		ListenHost string     `json:"listen_host"`
		Noted      []string   `json:"noted"`
		Own        []string   `json:"own"` // the names kept
		Asked      []ownAsked `json:"asked"`
	}
	var owns []ownAnswer
	ownCase := func(note, network, listenHost string, noted, asked []string) {
		clearOwn()
		standingOnNetwork(t, network, nil, func() {
			Params.ListenHost = listenHost
			for _, host := range noted {
				noteOwnHost(host)
			}
			answer := ownAnswer{Note: note, Network: network, ListenHost: listenHost, Noted: noted, Asked: []ownAsked{}}
			ownHosts.RLock()
			answer.Own = standingSorted(ownHosts.set)
			ownHosts.RUnlock()
			for _, text := range asked {
				answer.Asked = append(answer.Asked, ownAsked{Text: text, Host: isOwnHost(text), Gossip: isOwnGossipAddress(text), SyncURL: isOwnSyncURL(text)})
			}
			if answer.Noted == nil {
				answer.Noted = []string{}
			}
			owns = append(owns, answer)
		})
		clearOwn()
	}
	ownAsks := []string{
		"203.0.113.9", "::ffff:203.0.113.9", "0:0:0:0:0:ffff:cb00:7109", "203.0.113.10", "2001:db8::1", "2001:DB8:0:0::1", "2001:db8::2", "127.0.0.1", "::1", "0.0.0.0", "", "not an address",
		"203.0.113.9:18080", "203.0.113.9:28080", "203.0.113.9:18081", "203.0.113.9:018080", "[::ffff:203.0.113.9]:18080", "[2001:db8::1]:18080", "2001:db8::1:18080", "203.0.113.10:18080", "127.0.0.1:18080",
		"http://203.0.113.9:18081", "http://203.0.113.9:28081", "http://203.0.113.9:18080", "http://203.0.113.9", "https://203.0.113.9:18081/blocks?x=1", "http://[2001:db8::1]:18081", "http://[::ffff:203.0.113.9]:18081",
		"http://203.0.113.10:18081", "http://127.0.0.1:18081", "203.0.113.9:18081/x", "//203.0.113.9:18081", "http://203.0.113.9:18081:1", "http://user@203.0.113.9:18081", "tcp://203.0.113.9:18081",
		"http://203.0.113.9:018081", "http://203.0.113.9:18081/%zz", "http://203.0.113.9:18081#%zz", "http://203.0.113.9:18081?%zz", " http://203.0.113.9:18081", "http://203.0.113.9:18081 ", "///203.0.113.9:18081", "http:///203.0.113.9:18081",
		"http://[203.0.113.9]:18081", "http://[2001:db8::1%25eth0]:18081", "HTTP://203.0.113.9:18081", "http://x@y@203.0.113.9:18081", "203.0.113.9", "*",
	}
	ownCase("nothing noted", "cvn_testnet", "", nil, ownAsks)
	ownCase("addresses noted, of every kind", "cvn_testnet", "", []string{"203.0.113.9", "2001:DB8:0:0::1", "127.0.0.1", "::1", "0.0.0.0", "::", "not an address", "::ffff:203.0.113.77", "203.0.113.09", "224.0.0.1"}, ownAsks)
	ownCase("a node given one address to live at", "cvn_testnet", "203.0.113.9", nil, ownAsks)
	ownCase("a node given an address written as IPv6", "devnet", "::ffff:203.0.113.9", nil, ownAsks)
	ownCase("a node given the loopback address", "devnet", "127.0.0.1", nil, ownAsks)
	ownCase("a node given something that is not an address", "devnet", "localhost", []string{"2001:db8::1"}, ownAsks)

	// --- Places for nodes that connect ------------------------------------------------
	type placeStep struct {
		Do      string `json:"do"` // take, give_back, good, set_took
		Conn    int    `json:"conn,omitempty"`
		Who     string `json:"who,omitempty"`
		Lot     int    `json:"lot,omitempty"` // what the lot gives, if it is drawn
		Seconds int64  `json:"seconds,omitempty"`
		// What came of it.
		Given      bool     `json:"given"`
		LotAmong   int      `json:"lot_among"`   // how many the lot was drawn among; 0 if it was not drawn
		Closed     []int    `json:"closed"`      // the connections that were closed
		Free       int      `json:"free"`        // places not taken
		Holders    []string `json:"holders"`     // "conn who", in the order they came
		TookLately []string `json:"took_lately"` // who is written down as having been given another's place
		Says       []string `json:"says"`
	}
	type placeScript struct {
		Note   string      `json:"note"`
		Places int         `json:"places"`
		Steps  []placeStep `json:"steps"`
	}
	var placeScripts []placeScript
	runPlaces := func(note string, size int, steps []placeStep) {
		standingReset()
		aSmallPoolOfPlaces(t, size)
		savedLot := choosePlaceToTake
		defer func() { choosePlaceToTake = savedLot }()
		conns := map[int]net.Conn{}
		closedBefore := map[int]bool{}
		number := map[net.Conn]int{}
		connOf := func(n int) net.Conn {
			if conn, made := conns[n]; made {
				return conn
			}
			near, far := net.Pipe()
			t.Cleanup(func() { near.Close(); far.Close() })
			conns[n], number[near] = near, n
			return near
		}
		isClosed := func(conn net.Conn) bool {
			_ = conn.SetReadDeadline(time.Now().Add(time.Millisecond))
			_, err := conn.Read(make([]byte, 1))
			return err != nil && strings.Contains(err.Error(), "closed pipe")
		}
		for i := range steps {
			step := &steps[i]
			step.LotAmong = 0
			choosePlaceToTake = func(n int) int {
				step.LotAmong = n
				return step.Lot
			}
			step.Says = standingSays(func() {
				switch step.Do {
				case "take":
					step.Given = takePooledPlace(connOf(step.Conn), step.Who)
				case "give_back":
					givePooledPlaceBack(connOf(step.Conn))
				case "good":
					noteGoodBlockFrom(step.Who)
				case "set_took": // the address was last given another's place so many seconds ago
					pooledPlaces.Lock()
					pooledPlaces.tookAt[step.Who] = time.Now().Add(-time.Duration(step.Seconds) * time.Second)
					pooledPlaces.Unlock()
				default:
					t.Fatalf("%s: no such step as %q", note, step.Do)
				}
			})
			step.Closed = []int{}
			for n, conn := range conns {
				if !closedBefore[n] && isClosed(conn) {
					closedBefore[n] = true
					step.Closed = append(step.Closed, n)
				}
			}
			sort.Ints(step.Closed)
			pooledPlaces.Lock()
			step.Free = cap(MaxMeshConnectionPool) - len(MaxMeshConnectionPool)
			type holder struct {
				text  string
				since time.Time
			}
			var held []holder
			for conn, place := range pooledPlaces.held {
				held = append(held, holder{fmt.Sprintf("%d %s", number[conn], place.who), place.since})
			}
			sort.Slice(held, func(i, j int) bool { return held[i].since.Before(held[j].since) })
			step.Holders = []string{}
			for _, h := range held {
				step.Holders = append(step.Holders, h.text)
			}
			took := map[string]bool{}
			for who := range pooledPlaces.tookAt {
				took[who] = true
			}
			step.TookLately = standingSorted(took)
			pooledPlaces.Unlock()
			// So that the next place is taken at a later moment than this one.
			time.Sleep(2 * time.Millisecond)
		}
		placeScripts = append(placeScripts, placeScript{Note: note, Places: size, Steps: steps})
	}
	take := func(conn int, who string, lot int) placeStep {
		return placeStep{Do: "take", Conn: conn, Who: who, Lot: lot}
	}
	runPlaces("while there are places, whoever comes gets one", 3, []placeStep{
		take(1, "203.0.113.1", 0), take(2, "203.0.113.2", 0), take(3, "203.0.113.1", 0), take(4, "203.0.113.4", 0),
		{Do: "give_back", Conn: 2}, {Do: "give_back", Conn: 2}, {Do: "give_back", Conn: 9}, take(4, "203.0.113.4", 0), take(5, "203.0.113.5", 0),
	})
	runPlaces("an address with a good record is given the place of one without, by lot", 4, []placeStep{
		take(1, "203.0.113.1", 0), take(2, "203.0.113.2", 0), take(3, "203.0.113.3", 0), take(4, "203.0.113.4", 0),
		{Do: "good", Who: "203.0.113.2"}, {Do: "good", Who: "203.0.113.9"}, take(5, "203.0.113.5", 0), take(6, "203.0.113.9", 1),
		{Do: "give_back", Conn: 3}, take(7, "203.0.113.9", 0), {Do: "give_back", Conn: 6}, take(8, "203.0.113.8", 0),
		{Do: "good", Who: "203.0.113.10"}, take(9, "203.0.113.10", 7), {Do: "good", Who: "203.0.113.11"}, take(10, "203.0.113.11", -1),
		{Do: "good", Who: "203.0.113.12"}, {Do: "good", Who: "203.0.113.8"}, take(11, "203.0.113.12", 0),
	})
	runPlaces("an address is given another's place only once in a while", 2, []placeStep{
		take(1, "203.0.113.1", 0), take(2, "203.0.113.2", 0), {Do: "good", Who: "203.0.113.9"}, take(3, "203.0.113.9", 0), {Do: "give_back", Conn: 3},
		take(4, "203.0.113.4", 0), take(5, "203.0.113.9", 0), {Do: "set_took", Who: "203.0.113.9", Seconds: 110}, take(6, "203.0.113.9", 0),
		{Do: "set_took", Who: "203.0.113.9", Seconds: 130}, {Do: "set_took", Who: "203.0.113.7", Seconds: 130}, {Do: "set_took", Who: "203.0.113.6", Seconds: 60}, take(7, "203.0.113.9", 0),
	})

	writeAnswerFile(t, "standing.json",
		"What a node remembers of the addresses it deals with: their names, points for faults, refusals, good records, the three files, the list of known nodes, this machine's own addresses, and places for nodes that connect.",
		map[string]any{
			"limits":        limits,
			"hosts":         hosts,
			"addresses":     addresses,
			"peer_lists":    peerLists,
			"never_refused": trusted,
			"standing":      scripts,
			"refusal_files": refusalFiles,
			"good_files":    goodFiles,
			"known_files":   knownFiles,
			"asks":          asks,
			"own":           owns,
			"places":        placeScripts,
		})
}
