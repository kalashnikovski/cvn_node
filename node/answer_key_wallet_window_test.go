//go:build answerkey

package node

// THE ANSWER KEY: THE DESKTOP WALLET'S SEVEN CALLS
//
// Like answer_key_wallet_menu_test.go, this file is not part of the program
// and is built only when asked for by name. It makes the seven calls the
// desktop wallet's window makes (GetLocalNodeTelemetry,
// FetchWalletBalanceQuery, BroadcastLocalTransactionSubmit,
// SendWithGiftSubmit, GiftPreview, RenewCoinsSubmit and CombineCoinsSubmit,
// app.go), and writes down for each call what it gave back.
//
// A script is: the files in the folder beforehand (miner_config.json,
// wallet_key.json, wallet_renewals.json, or none), the command line, two
// stand-in nodes, and a list of calls made in order, in one folder, by one
// App, against the same two nodes. A later call sees what an earlier one
// left behind: a renewal noted in wallet_renewals.json, and the count of
// what the nodes were asked. The stand-in nodes are those of the menu tool:
// "local" (the node on this machine, which also tells its status) and
// "fallback" (the second place a wallet looks). A stand-in node is a small
// web server on this machine that gives a fixed answer for each request,
// written as "METHOD /path" (or with the query, "METHOD /path?query", which
// is tried first). A node that is "down" has nothing listening. Where a list
// of answers is given, the first request gets the first, the second the
// second, and the last is kept for every request after. No real node, seed
// or key is ever touched: the keys are made from fixed phrases and hold
// nothing, and the folder is a new one.
//
// What is made the same from run to run, so that another program can be
// exact:
//
//   - A signature is different every time and a transfer carries the time it
//     was signed. A transfer that was handed in is written without its
//     signature, as the menu tool writes it, and with its time as if "now"
//     were 1,800,000,000 (the "now" of the file). The identifier of a
//     transfer in an answer is written as the identifier of the transfer
//     with that time; the window shows only the first 19 characters of an
//     identifier, and those are written the same way. A script that did not
//     finish inside one second is run again.
//   - The times in the record of renewals are written as distances from now
//     ("age N"), and the date a note was sent on, in a sentence, is written
//     as it would be if now were the "now" of the file.
//   - The port of a stand-in node, which is different every time, is
//     written as PORT where the web library names it.
//   - The dice are fixed by a seed.
//
// For FetchWalletBalanceQuery the answer is the number written with the
// shortest digits that give it back (Go's 'g' with -1), and "balance_bits"
// holds the same number as 16 hex digits of its IEEE 754 bits.
//
// Where a call is given a fee or a gift amount that is a point alone ("."),
// the two programs are known to differ and it is covered elsewhere; no
// script here gives one. No text given is anything but valid UTF-8, which is
// all the window's screen can send.
//
// To write the file:
//
//	CVN_ANSWER_KEY_DIR=FOLDER go test -tags answerkey -run 'TestWriteWalletWindowAnswers$' -count=1 ./node/

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"testing/cryptotest"
	"time"
)

type windowCall struct {
	Method string   `json:"method"`
	Args   []string `json:"args"`
	// What was found.
	Answer        string `json:"answer"`
	BalanceBits   string `json:"balance_bits,omitempty"`
	RequestsAfter int    `json:"requests_after"`
}

type windowScript struct {
	Name      string   `json:"name"`
	Args      []string `json:"args"`
	EastOfUTC int64    `json:"east_of_utc"`
	Local     menuNode `json:"local"`
	Fallback  menuNode `json:"fallback"`

	ConfigBefore      *string           `json:"miner_config_before"`
	KeyBefore         *string           `json:"wallet_key_before"`
	NotesBefore       []menuNote        `json:"renewals_before"`
	RenewalsRawBefore *string           `json:"renewals_raw_before"`
	OtherBefore       map[string]string `json:"other_before"`
	// RenewalsIsFolder: wallet_renewals.json is a folder, so that no note can be written.
	RenewalsIsFolder bool `json:"renewals_is_folder"`

	Calls []windowCall `json:"calls"`

	// What was found.
	Requests      []menuRequest     `json:"requests"`
	Files         []string          `json:"files_after"`
	ConfigAfter   *string           `json:"miner_config_after"`
	RenewalsAfter *string           `json:"renewals_after"`
	KeyUnchanged  bool              `json:"wallet_key_unchanged"`
	OtherAfter    map[string]string `json:"other_after"`
}

// ---------------------------------------------------------------------------
// Small helpers
// ---------------------------------------------------------------------------

func windowSet(node *menuNode, key string, replies ...menuReply) { node.Replies[key] = replies }

func windowOK(body string) menuReply { return menuReply{Status: 200, Body: body} }

func windowWith(status int, body string) menuReply { return menuReply{Status: status, Body: body} }

func windowNoteOf(address string, age, fee int64, coins ...menuCoin) menuNote {
	return menuNote{Address: address, AgeSeconds: age, FeeUnits: fee, Coins: menuCoinNames(coins...)}
}

func windowConfigOf(address string) *string {
	return menuTextOf(fmt.Sprintf("{\n  \"miner_address\": %q\n}\n", address))
}

func windowWithCoins(coins ...menuCoin) func(s *windowScript) {
	return func(s *windowScript) { windowSet(&s.Local, "GET /utxos", windowOK(menuCoins(coins...))) }
}

// ---------------------------------------------------------------------------
// Running a script
// ---------------------------------------------------------------------------

// windowMakeCall makes one call and gives what it answered.
func windowMakeCall(t *testing.T, app *App, name string, c *windowCall) (answer, bits string) {
	t.Helper()
	want := map[string]int{
		"GetLocalNodeTelemetry": 0, "FetchWalletBalanceQuery": 1, "BroadcastLocalTransactionSubmit": 4,
		"SendWithGiftSubmit": 6, "GiftPreview": 5, "RenewCoinsSubmit": 3, "CombineCoinsSubmit": 2,
	}
	count, known := want[c.Method]
	if !known || len(c.Args) != count {
		t.Fatalf("%s: the call %s is not one of the seven, or is given %d arguments", name, c.Method, len(c.Args))
	}
	a := c.Args
	switch c.Method {
	case "GetLocalNodeTelemetry":
		answer = app.GetLocalNodeTelemetry()
	case "FetchWalletBalanceQuery":
		value := app.FetchWalletBalanceQuery(a[0])
		answer = strconv.FormatFloat(value, 'g', -1, 64)
		bits = fmt.Sprintf("%016x", math.Float64bits(value))
	case "BroadcastLocalTransactionSubmit":
		answer = app.BroadcastLocalTransactionSubmit(a[0], a[1], a[2], a[3])
	case "SendWithGiftSubmit":
		answer = app.SendWithGiftSubmit(a[0], a[1], a[2], a[3], a[4], a[5])
	case "GiftPreview":
		answer = app.GiftPreview(a[0], a[1], a[2], a[3], a[4])
	case "RenewCoinsSubmit":
		answer = app.RenewCoinsSubmit(a[0], a[1], a[2])
	case "CombineCoinsSubmit":
		answer = app.CombineCoinsSubmit(a[0], a[1])
	}
	return answer, bits
}

// windowAttempt runs a script once. It reports false if what was found does
// not hold for the "now" of the file, so that it must be run again.
func windowAttempt(t *testing.T, s *windowScript, seed uint64) bool {
	t.Helper()
	cryptotest.SetGlobalRandom(t, seed)
	realNow := time.Now().Unix()
	log := &menuLog{hits: map[string]int{}, ids: map[string]string{}, realNow: realNow}

	dir, err := os.MkdirTemp("", "window_folder")
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = os.Chdir(before)
		_ = os.RemoveAll(dir)
	}()

	write := func(name, text string) {
		// A name with a slash is a file inside a folder, made as needed.
		if dirName := filepath.Dir(name); dirName != "." {
			if err := os.MkdirAll(dirName, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if s.ConfigBefore != nil {
		write("miner_config.json", *s.ConfigBefore)
	}
	if s.KeyBefore != nil {
		write("wallet_key.json", *s.KeyBefore)
	}
	if s.RenewalsRawBefore != nil {
		write("wallet_renewals.json", *s.RenewalsRawBefore)
	}
	if len(s.NotesBefore) > 0 {
		var notes []renewalNote
		for _, note := range s.NotesBefore {
			notes = append(notes, renewalNote{Address: note.Address, Sent: realNow - note.AgeSeconds, FeeUnits: note.FeeUnits, Coins: note.Coins})
		}
		if err := saveRenewalNotes(notes); err != nil {
			t.Fatal(err)
		}
	}
	for name, text := range s.OtherBefore {
		write(name, text)
	}
	if s.RenewalsIsFolder {
		if err := os.Mkdir("wallet_renewals.json", 0o755); err != nil {
			t.Fatal(err)
		}
	}
	here, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}

	localPort, stopLocal := menuListen(t, "local", &s.Local, log)
	defer stopLocal()
	fallbackPort, stopFallback := menuListen(t, "fallback", &s.Fallback, log)
	defer stopFallback()

	savedParams, savedArgs, savedZone := Params, os.Args, time.Local
	defer func() {
		Params, os.Args, time.Local = savedParams, savedArgs, savedZone
		applyParams()
	}()
	if err := SelectNetwork("devnet"); err != nil {
		t.Fatal(err)
	}
	Params.SyncPort, Params.SyncFallbackPort, Params.StatusPort = localPort, fallbackPort, localPort
	Params.SeedHosts = nil
	os.Args = append([]string{"cvn"}, s.Args...)
	zone := time.FixedZone("window", int(s.EastOfUTC))
	time.Local = zone

	// The calls, in order, by one App.
	app := NewApp()
	calls := make([]windowCall, len(s.Calls))
	for index, c := range s.Calls {
		calls[index] = windowCall{Method: c.Method, Args: c.Args}
		answer, bits := windowMakeCall(t, app, s.Name, &calls[index])
		calls[index].Answer, calls[index].BalanceBits = answer, bits
		log.mu.Lock()
		calls[index].RequestsAfter = len(log.requests)
		log.mu.Unlock()
	}

	// What differs from run to run is made the same.
	dates := map[string]string{}
	for _, note := range s.NotesBefore {
		real := time.Unix(realNow-note.AgeSeconds, 0).In(zone).Format("2 January 2006")
		virtual := time.Unix(menuNow-note.AgeSeconds, 0).In(zone).Format("2 January 2006")
		if was, found := dates[real]; found && was != virtual {
			t.Fatalf("%s: two notes whose dates are one now and two in the file; change their ages", s.Name)
		}
		dates[real] = virtual
	}
	log.mu.Lock()
	ids := map[string]string{}
	for id, virtual := range log.ids {
		ids[id] = virtual
	}
	requests, badTime := append([]menuRequest(nil), log.requests...), log.badTime
	log.mu.Unlock()
	for index := range calls {
		if calls[index].Method == "FetchWalletBalanceQuery" {
			continue
		}
		answer := calls[index].Answer
		// Whole identifiers first, then the 19 characters the window shows.
		for id, virtual := range ids {
			answer = strings.ReplaceAll(answer, id, virtual)
		}
		for id, virtual := range ids {
			if len(id) >= 19 && len(virtual) >= 19 {
				answer = strings.ReplaceAll(answer, id[:19], virtual[:19])
			}
		}
		answer = menuPortRule.ReplaceAllString(answer, "localhost:PORT")
		// The folder of the script is a different one every time.
		answer = strings.ReplaceAll(answer, here, "FOLDER")
		for real, virtual := range dates {
			answer = strings.ReplaceAll(answer, ", on "+real+", has not gone through", ", on "+virtual+", has not gone through")
		}
		calls[index].Answer = answer
	}
	if requests == nil {
		requests = []menuRequest{}
	}

	// The folder afterwards.
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	files := []string{}
	other := map[string]string{}
	var config, renewals *string
	keyPresent, keyRaw := false, ""
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() {
			files = append(files, name+"/")
			continue
		}
		files = append(files, name)
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		switch name {
		case "miner_config.json":
			config = menuTextOf(string(raw))
		case "wallet_renewals.json":
			text := menuSentRule.ReplaceAllStringFunc(string(raw), func(found string) string {
				sent, _ := strconv.ParseInt(menuSentRule.FindStringSubmatch(found)[1], 10, 64)
				if realNow-sent < 0 {
					badTime = true
				}
				return fmt.Sprintf(`"sent": "age %d"`, realNow-sent)
			})
			renewals = menuTextOf(text)
		case "wallet_key.json":
			keyPresent, keyRaw = true, string(raw)
		default:
			other[name] = string(raw)
		}
	}
	sort.Strings(files)
	if badTime {
		return false
	}
	s.Calls, s.Requests, s.Files = calls, requests, files
	s.ConfigAfter, s.RenewalsAfter, s.OtherAfter = config, renewals, other
	s.KeyUnchanged = (s.KeyBefore == nil && !keyPresent) || (s.KeyBefore != nil && keyPresent && keyRaw == *s.KeyBefore)
	return true
}

func windowRun(t *testing.T, s *windowScript, seed uint64) {
	t.Helper()
	for attempt := 0; attempt < 30; attempt++ {
		if windowAttempt(t, s, seed) {
			return
		}
		time.Sleep(time.Duration(1000-time.Now().Nanosecond()/1000000) * time.Millisecond)
	}
	t.Fatalf("%s: never ran inside one second", s.Name)
}

// ---------------------------------------------------------------------------
// The scripts
// ---------------------------------------------------------------------------

func windowScripts(t *testing.T) []*windowScript {
	t.Helper()
	owner := answerKeyFor("wallet window owner")
	other := answerKeyFor("wallet window other owner")
	ownerKey, ownerAddress := owner.PrivateKey, owner.Address
	shop, church := testAddress("window shop"), testAddress("window church")
	wordsOf := func(key string) string {
		words, err := recoveryWordsFromKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return words
	}
	ownerWords := wordsOf(ownerKey)
	swapped := strings.Fields(ownerWords)
	swapped[0], swapped[1] = swapped[1], swapped[0]
	wrongWords := strings.Join(swapped, " ")
	if _, err := keyFromRecoveryWords(wrongWords); err == nil {
		t.Fatal("the words with two swapped are taken for a key; choose another key")
	}
	shortWords := strings.Join(strings.Fields(ownerWords)[:23], " ")
	passwordOne := "window password one"
	savedOwner := menuSavedKeyText(t, ownerKey, passwordOne)
	day := int64(24 * 3600)

	var scripts []*windowScript
	add := func(name string, calls []windowCall, change func(s *windowScript)) *windowScript {
		s := &windowScript{Name: name, Args: []string{}, Local: menuHealthy(), Fallback: menuNode{Down: true}, Calls: calls}
		if change != nil {
			change(s)
		}
		scripts = append(scripts, s)
		return s
	}
	healthyFallback := func(s *windowScript) { s.Fallback = menuHealthy() }
	noNode := func(s *windowScript) { s.Local.Down, s.Fallback.Down = true, true }

	// The calls.
	C := func(calls ...windowCall) []windowCall { return calls }
	tel := func() windowCall { return windowCall{Method: "GetLocalNodeTelemetry", Args: []string{}} }
	bal := func(address string) windowCall {
		return windowCall{Method: "FetchWalletBalanceQuery", Args: []string{address}}
	}
	snd := func(recipient, amount, fee, key string) windowCall {
		return windowCall{Method: "BroadcastLocalTransactionSubmit", Args: []string{recipient, amount, fee, key}}
	}
	gft := func(recipient, amount, fee, giftTo, gift, key string) windowCall {
		return windowCall{Method: "SendWithGiftSubmit", Args: []string{recipient, amount, fee, giftTo, gift, key}}
	}
	pre := func(recipient, amount, fee, giftTo, gift string) windowCall {
		return windowCall{Method: "GiftPreview", Args: []string{recipient, amount, fee, giftTo, gift}}
	}
	ren := func(fee, key, mode string) windowCall {
		return windowCall{Method: "RenewCoinsSubmit", Args: []string{fee, key, mode}}
	}
	cmb := func(fee, key string) windowCall {
		return windowCall{Method: "CombineCoinsSubmit", Args: []string{fee, key}}
	}

	// ----- Telemetry ----------------------------------------------------------
	blockOf := func(height, hash string) string {
		return `{"current_height": ` + height + `, "block_hash": ` + hash + `}`
	}
	add("telemetry: a node answers, the address is in the file", C(tel()), func(s *windowScript) {
		s.ConfigBefore = windowConfigOf(ownerAddress)
		windowSet(&s.Local, "GET /block", windowOK(blockOf("4242", `"abc123"`)))
	})
	add("telemetry: a node answers with a height and no hash", C(tel()), func(s *windowScript) { s.ConfigBefore = windowConfigOf(ownerAddress) })
	add("telemetry: no node, no file", C(tel()), noNode)
	add("telemetry: no node, the address is in the file", C(tel()), func(s *windowScript) {
		noNode(s)
		s.ConfigBefore = windowConfigOf(ownerAddress)
	})
	add("telemetry: only the fallback answers", C(tel()), func(s *windowScript) {
		s.Local.Down = true
		healthyFallback(s)
		windowSet(&s.Fallback, "GET /block", windowOK(blockOf("777", `"fb"`)))
	})
	add("telemetry: the first node answers 500, the second well", C(tel()), func(s *windowScript) {
		windowSet(&s.Local, "GET /block", windowWith(500, blockOf("1", `"bad"`)))
		healthyFallback(s)
		windowSet(&s.Fallback, "GET /block", windowOK(blockOf("31", `"good"`)))
	})
	add("telemetry: the first node answers nonsense, the second well", C(tel()), func(s *windowScript) {
		windowSet(&s.Local, "GET /block", windowOK(`<html>`))
		healthyFallback(s)
		windowSet(&s.Fallback, "GET /block", windowOK(blockOf("32", `"good"`)))
	})
	add("telemetry: the first node is believed even if the second would say more", C(tel()), func(s *windowScript) {
		healthyFallback(s)
		windowSet(&s.Fallback, "GET /block", windowOK(blockOf("999999", `"more"`)))
	})
	add("telemetry: no node answers for the block", C(tel()), func(s *windowScript) {
		windowSet(&s.Local, "GET /block", windowWith(503, ``))
	})
	add("telemetry: asked twice, the second time the node has gone", C(tel(), tel()), func(s *windowScript) {
		windowSet(&s.Local, "GET /block", windowOK(blockOf("55", `"first"`)), windowWith(500, ``))
	})
	for _, h := range []struct{ label, body string }{
		{"a fraction", `12.9`}, {"negative", `-5`}, {"a text", `"12"`}, {"missing", ``}, {"1e300", `1e300`}, {"the largest whole number", `9223372036854775807`},
	} {
		h := h
		body := `{"block_hash": "hh"}`
		if h.body != "" {
			body = blockOf(h.body, `"hh"`)
		}
		add("telemetry: the height is "+h.label, C(tel()), func(s *windowScript) { windowSet(&s.Local, "GET /block", windowOK(body)) })
	}
	add("telemetry: heights that are a fraction under one, zero, null, true, one, and an answer that is no object", C(tel(), tel(), tel(), tel(), tel(), tel(), tel()), func(s *windowScript) {
		windowSet(&s.Local, "GET /block", windowOK(blockOf("0.9", `"h"`)), windowOK(blockOf("0", `"h"`)), windowOK(blockOf("null", `"h"`)),
			windowOK(blockOf("true", `"h"`)), windowOK(blockOf("1", `"h"`)), windowOK(`"text"`), windowOK(``))
	})
	quoteHash := `"a\"b"`
	for _, h := range []struct{ label, hash string }{
		{"a quote", quoteHash}, {"an angle bracket open", `"a<b"`}, {"an angle bracket shut", `"a>b"`}, {"an ampersand", `"a&b"`},
		{"a letter outside ASCII", `"a` + string(rune(0xe9)) + `b"`}, {"a control character", `"a` + "\\" + `u0001b"`},
	} {
		h := h
		add("telemetry: the hash holds "+h.label, C(tel()), func(s *windowScript) {
			windowSet(&s.Local, "GET /block", windowOK(blockOf("10", h.hash)))
		})
	}
	add("telemetry: hashes with a line break, that are no text, empty, null, and long", C(tel(), tel(), tel(), tel(), tel()), func(s *windowScript) {
		windowSet(&s.Local, "GET /block", windowOK(blockOf("10", `"a`+"\\"+`nb"`)), windowOK(blockOf("10", `5`)), windowOK(blockOf("10", `""`)),
			windowOK(blockOf("10", `null`)), windowOK(blockOf("10", `"`+strings.Repeat("f", 300)+`"`)))
	})
	add("telemetry: the address is given on the command line", C(tel()), func(s *windowScript) {
		s.Args = []string{"--miner-address", ownerAddress}
		s.ConfigBefore = windowConfigOf(shop)
		windowSet(&s.Local, "GET /status", windowOK(`{"miner_address":"`+church+`"}`))
	})
	add("telemetry: the address on the command line has blank space round it", C(tel()), func(s *windowScript) {
		s.Args = []string{"--miner-address", "  " + ownerAddress + " "}
	})
	add("telemetry: the address on the command line is blank, the file has one", C(tel()), func(s *windowScript) {
		s.Args = []string{"--miner-address", "   "}
		s.ConfigBefore = windowConfigOf(shop)
	})
	add("telemetry: the command line ends with the flag and no value", C(tel()), func(s *windowScript) {
		s.Args = []string{"--miner-address"}
		s.ConfigBefore = windowConfigOf(shop)
	})
	add("telemetry: the address is told by the status page", C(tel()), func(s *windowScript) {
		windowSet(&s.Local, "GET /status", windowOK(`{"miner_address":"`+ownerAddress+`","height":5}`))
		s.ConfigBefore = windowConfigOf(shop)
	})
	add("telemetry: the status page is read whatever its status", C(tel()), func(s *windowScript) {
		windowSet(&s.Local, "GET /status", windowWith(500, `{"miner_address":"`+ownerAddress+`"}`))
	})
	add("telemetry: the status page names an address that does not begin CVN_", C(tel()), func(s *windowScript) {
		windowSet(&s.Local, "GET /status", windowOK(`{"miner_address":"XYZ_abc"}`))
		s.ConfigBefore = windowConfigOf(shop)
	})
	add("telemetry: the status page address is not a text", C(tel()), func(s *windowScript) {
		windowSet(&s.Local, "GET /status", windowOK(`{"miner_address":5}`))
		s.ConfigBefore = windowConfigOf(shop)
	})
	add("telemetry: the status page is nonsense", C(tel()), func(s *windowScript) {
		windowSet(&s.Local, "GET /status", windowOK(`not json`))
		s.ConfigBefore = windowConfigOf(shop)
	})
	add("telemetry: the address is in the file with blank space round it", C(tel()), func(s *windowScript) {
		s.ConfigBefore = menuTextOf(`{"miner_address": "   ` + ownerAddress + `   "}`)
	})
	add("telemetry: the file says UNCONFIGURED", C(tel()), func(s *windowScript) { s.ConfigBefore = windowConfigOf("CVN_UNCONFIGURED_x") })
	add("telemetry: the file is not JSON", C(tel()), func(s *windowScript) { s.ConfigBefore = menuTextOf("miner_address = CVN_x") })
	add("telemetry: the file holds a setting that is not a text", C(tel()), func(s *windowScript) {
		s.ConfigBefore = menuTextOf(`{"miner_address": "` + ownerAddress + `", "threads": 4}`)
	})
	add("telemetry: the file holds no address", C(tel()), func(s *windowScript) { s.ConfigBefore = menuTextOf(`{"miner": "xmrig"}`) })

	add("telemetry: the hash has spaces round it", C(tel()), func(s *windowScript) {
		windowSet(&s.Local, "GET /block", windowOK(blockOf("10", `"  abc  "`)))
	})
	oddAddress := "CVN_<a&b>\"c\\d\te"
	add("telemetry: an address that needs escaping, from the command line", C(tel()), func(s *windowScript) {
		s.Args = []string{"--miner-address", oddAddress}
	})
	add("telemetry: an address that needs escaping, from the file", C(tel()), func(s *windowScript) {
		s.ConfigBefore = menuTextOf(`{"miner_address": ` + strconv.Quote(oddAddress) + `}`)
	})
	add("telemetry: an address that needs escaping, from the status page", C(tel()), func(s *windowScript) {
		windowSet(&s.Local, "GET /status", windowOK(`{"miner_address":`+strconv.Quote(oddAddress)+`}`))
	})

	// ----- Balance ------------------------------------------------------------
	add("balance: an address, a healthy node", C(bal(shop)), nil)
	add("balance: empty and blank addresses are not asked of any node", C(bal(""), bal("   "), bal("\t \n")), nil)
	add("balance: blank space round the address", C(bal("   "+shop+"\t ")), nil)
	for _, a := range []struct{ label, address string }{
		{"a space inside", "CVN_ab cd"}, {"an ampersand inside", "CVN_a&b=c"}, {"a hash inside", "CVN_ab#cd"}, {"a plus inside", "CVN_a+b"},
		{"a percent sign and a good escape inside", "CVN_ab%41c"}, {"a letter outside ASCII inside", "CVN_" + string(rune(0xe9)) + string(rune(0xe8))},
	} {
		a := a
		add("balance: an address with "+a.label, C(bal(a.address)), nil)
	}
	add("balance: addresses with a bad escape, a tab, a quote and brackets, a slash, 300 characters, and words", C(
		bal("CVN_ab%zz"), bal("CVN_a	b"), bal("CVN_\"<x>"), bal("CVN_a/b?c=d"), bal("CVN_"+strings.Repeat("a", 296)), bal("not an address")), nil)
	add("balance: the node asks for the address by name", C(bal(shop)), func(s *windowScript) {
		windowSet(&s.Local, "GET /audit?address="+shop, windowOK(`{"balance": 21.5}`))
		windowSet(&s.Local, "GET /audit", windowOK(`{"balance": 1}`))
	})
	add("balance: no node", C(bal(shop)), noNode)
	add("balance: the first node is down, the second answers", C(bal(shop)), func(s *windowScript) {
		s.Local.Down = true
		healthyFallback(s)
		windowSet(&s.Fallback, "GET /audit", windowOK(`{"balance": 3.25}`))
	})
	add("balance: the first node refuses, the second gives it", C(bal(shop)), func(s *windowScript) {
		windowSet(&s.Local, "GET /audit", windowWith(500, `{"balance": 99}`))
		healthyFallback(s)
		windowSet(&s.Fallback, "GET /audit", windowOK(`{"balance": 8}`))
	})
	add("balance: the node answers 404", C(bal(shop)), func(s *windowScript) { windowSet(&s.Local, "GET /audit", windowWith(404, `{"balance": 5}`)) })
	add("balance: the node answers nonsense, a list, nothing, then well", C(bal(shop), bal(shop), bal(shop), bal(shop)), func(s *windowScript) {
		windowSet(&s.Local, "GET /audit", windowOK(`not json`), windowOK(`[1, 2]`), windowOK(``), windowOK(`{"balance": 4}`))
	})
	for _, b := range []struct{ label, body string }{
		{"a text", `{"balance": "7"}`}, {"missing", `{}`}, {"negative", `{"balance": -3.5}`},
		{"a fraction with many digits", `{"balance": 0.1234567890123456789}`}, {"1e300", `{"balance": 1e300}`},
	} {
		b := b
		add("balance: the balance is "+b.label, C(bal(shop)), func(s *windowScript) { windowSet(&s.Local, "GET /audit", windowOK(b.body)) })
	}
	add("balance: balances that are null, zero, minus zero, tiny, huge, too large for a number, not exact, whole, and true", C(
		bal(shop), bal(shop), bal(shop), bal(shop), bal(shop), bal(shop), bal(shop), bal(shop), bal(shop), bal(shop)), func(s *windowScript) {
		windowSet(&s.Local, "GET /audit", windowOK(`{"balance": null}`), windowOK(`{"balance": 0}`), windowOK(`{"balance": -0}`), windowOK(`{"balance": 1e-8}`),
			windowOK(`{"balance": 5e-324}`), windowOK(`{"balance": 1e21}`), windowOK(`{"balance": 1e999}`), windowOK(`{"balance": 0.30000000000000004}`),
			windowOK(`{"balance": 21000000}`), windowOK(`{"balance": true}`))
	})
	add("balance: asked twice, the balance changes", C(bal(shop), bal(shop), bal(shop)), func(s *windowScript) {
		windowSet(&s.Local, "GET /audit", windowOK(`{"balance": 1.5}`), windowOK(`{"balance": 2.5}`), windowWith(500, ``))
	})

	// ----- Sending ------------------------------------------------------------
	fifty := menuCoin{"WIN_A", 0, cvn("50"), 0, 0}
	withCoins := windowWithCoins
	plain := func(name string, call windowCall, change func(s *windowScript)) *windowScript {
		return add(name, C(call), change)
	}
	plain("send: plain, accepted with 201", snd(shop, "10", "", ownerKey), withCoins(fifty))
	plain("send: the fee is spaces", snd(shop, "10", "  ", ownerKey), withCoins(fifty))
	plain("send: with a fee", snd(shop, "10", "0.01", ownerKey), withCoins(fifty))
	plain("send: the fee is nought", snd(shop, "10", "0", ownerKey), withCoins(fifty))
	plain("send: the amount has blank space round it", snd(shop, "\t7.5\t", "", ownerKey), withCoins(fifty))
	plain("send: the amount is spent in full", snd(shop, "50", "", ownerKey), withCoins(fifty))
	plain("send: change under the smallest coin goes to the fee", snd(shop, "49.99995", "", ownerKey), withCoins(fifty))
	plain("send: the smallest amount there is", snd(shop, "0.00000001", "", ownerKey), withCoins(fifty))
	plain("send: the recipient has blank space round it", snd("  "+shop+"\t", "1", "", ownerKey), withCoins(fifty))
	plain("send: to the sender's own address", snd(ownerAddress, "1", "", ownerKey), withCoins(fifty))
	plain("send: several coins are spent", snd(shop, "70", "", ownerKey), withCoins(
		menuCoin{"WIN_A", 0, cvn("50"), 0, 0}, menuCoin{"WIN_B", 0, cvn("30"), 0, 0}, menuCoin{"WIN_C", 1, cvn("5"), 0, 0}))
	plain("send: coins with dates and something set aside", snd(shop, "10", "", ownerKey), withCoins(
		menuCoin{"DATED_A", 0, cvn("50"), 0, 4242 + 1000}, menuCoin{"HELD_B", 0, cvn("20"), cvn("4"), 4242 + 600000}))
	plain("send: with 200 coins of one CVN, 150 are spent", snd(shop, "150", "", ownerKey), func(s *windowScript) {
		windowSet(&s.Local, "GET /utxos", windowOK(menuManyCoins(200, cvn("1"), 0)))
	})
	plain("send: more than 200 coins are needed", snd(shop, "250", "", ownerKey), func(s *windowScript) {
		windowSet(&s.Local, "GET /utxos", windowOK(menuManyCoins(250, cvn("1"), 0)))
	})
	plain("send: exactly 200 coins are needed", snd(shop, "200", "", ownerKey), func(s *windowScript) {
		windowSet(&s.Local, "GET /utxos", windowOK(menuManyCoins(250, cvn("1"), 0)))
	})
	add("send: amounts that are refused", C(
		snd(shop, "", "", ownerKey), snd(shop, "0", "", ownerKey), snd(shop, "abc", "", ownerKey), snd(shop, "-1", "", ownerKey),
		snd(shop, "0.000000001", "", ownerKey), snd(shop, "99999999999999", "", ownerKey), snd(shop, "2100000000.00000001", "", ownerKey),
		snd(shop, "1e5", "", ownerKey), snd(shop, "1,5", "", ownerKey), snd(shop, "0.0", "", ownerKey), snd(shop, "+5", "", ownerKey),
		snd(shop, "0x10", "", ownerKey), snd(shop, "1 000", "", ownerKey), snd(shop, "   ", "", ownerKey)), withCoins(fifty))
	add("send: fees that are refused", C(
		snd(shop, "5", "abc", ownerKey), snd(shop, "5", "-1", ownerKey), snd(shop, "5", "1e3", ownerKey), snd(shop, "5", "0.000000001", ownerKey),
		snd(shop, "5", "1,5", ownerKey), snd(shop, "5", "99999999999999", ownerKey), snd(shop, "5", "0x1", ownerKey)), withCoins(fifty))
	add("send: recipient empty or blank", C(snd("", "5", "", ownerKey), snd("   ", "5", "", ownerKey), snd("\t", "5", "", ownerKey)), withCoins(fifty))
	add("send: key empty or blank", C(snd(shop, "5", "", ""), snd(shop, "5", "", "   "), snd(shop, "5", "", "\t")), withCoins(fifty))
	add("send: the refusals come in order", C(
		snd("", "abc", "abc", ""), snd("", "5", "abc", ""), snd("", "5", "", ""), snd(shop, "5", "", ""), snd(shop, "5", "", "zzz"),
		snd(shop, "", "", "zzz"), snd(shop, "5", "abc", "zzz"), snd("nobody", "5", "", "zzz")), nil)
	add("send: keys that are no keys", C(
		snd(shop, "10", "", "zzz"), snd(shop, "10", "", "0"), snd(shop, "10", "", "00"), snd(shop, "10", "", strings.Repeat("1", 65)),
		snd(shop, "10", "", "two words"), snd(shop, "10", "", "g"+ownerKey[1:]), snd(shop, "10", "", ownerKey+" "+ownerKey),
		snd(shop, "10", "", ownerKey[:50]+"zz")), withCoins(fifty))
	add("send: words that are no words", C(
		snd(shop, "10", "", wrongWords), snd(shop, "10", "", shortWords), snd(shop, "10", "", ownerWords+" extra"),
		snd(shop, "10", "", strings.Repeat("abandon ", 24))), withCoins(fifty))
	plain("send: the key is hex", snd(shop, "10", "", ownerKey), withCoins(fifty))
	plain("send: the key is hex in capitals", snd(shop, "10", "", strings.ToUpper(ownerKey)), withCoins(fifty))
	plain("send: the key is hex with blank space round it", snd(shop, "10", "", "  "+ownerKey+"\t"), withCoins(fifty))
	add("send: the key is hex with an odd number of digits", C(snd(shop, "10", "", "abc"), snd(shop, "10", "", "1")), withCoins(fifty))
	add("send: short and long hex keys", C(
		snd(shop, "10", "", "00ff"), snd(shop, "10", "", strings.Repeat("f", 64)), snd(shop, "10", "", strings.Repeat("0", 63)+"1")), withCoins(fifty))
	plain("send: the key is the 24 words", snd(shop, "10", "", ownerWords), withCoins(fifty))
	plain("send: the key is the words with capitals and blank space", snd(shop, "10", "", "  "+strings.ToUpper(ownerWords)+"  "), withCoins(fifty))
	plain("send: the key is the saved key's password", snd(shop, "10", "", passwordOne), func(s *windowScript) {
		withCoins(fifty)(s)
		s.KeyBefore = &savedOwner
	})
	plain("send: the key is typed while a key is saved", snd(shop, "10", "", ownerKey), func(s *windowScript) {
		withCoins(fifty)(s)
		s.KeyBefore = &savedOwner
	})
	plain("send: the words are typed while a key is saved", snd(shop, "10", "", ownerWords), func(s *windowScript) {
		withCoins(fifty)(s)
		s.KeyBefore = &savedOwner
	})
	add("send: a wrong password or a short key while a key is saved", C(
		snd(shop, "10", "", "wrong password"), snd(shop, "10", "", "19841207"), snd(shop, "10", "", ownerKey[:50]),
		snd(shop, "10", "", "abcdef0123456789")), func(s *windowScript) { s.KeyBefore = &savedOwner })
	add("send: recipients that are no addresses", C(
		snd("nobody", "10", "", ownerKey), snd(strings.ToUpper(shop), "10", "", ownerKey), snd(shop[:len(shop)-1], "10", "", ownerKey),
		snd(shop+"0", "10", "", ownerKey), snd(shop[:len(shop)-1]+answerOtherDigit(shop[len(shop)-1]), "10", "", ownerKey),
		snd("CVN_", "10", "", ownerKey), snd(shop+" "+shop, "10", "", ownerKey)), withCoins(fifty))
	plain("send: not enough coins", snd(shop, "60", "", ownerKey), withCoins(fifty))
	plain("send: one unit too much for the coins", snd(shop, "49.99999999", "0.00000002", ownerKey), withCoins(fifty))
	plain("send: no coins at all", snd(shop, "10", "", ownerKey), nil)
	plain("send: coins that cannot be spent are all there are", snd(shop, "10", "", ownerKey), func(s *windowScript) {
		windowSet(&s.Local, "GET /utxos", windowOK(`[{"tx_id":"BAD_A","output_index":0,"amount":-1},{"tx_id":"BAD_B","output_index":1,"amount":0}]`))
	})
	plain("send: no node", snd(shop, "10", "", ownerKey), noNode)
	plain("send: the node refuses with a reason", snd(shop, "10", "", ownerKey), func(s *windowScript) {
		withCoins(fifty)(s)
		windowSet(&s.Local, "POST /transaction", windowWith(400, `{"error":"the transfer is too old"}`))
	})
	plain("send: the node refuses with only a status", snd(shop, "10", "", ownerKey), func(s *windowScript) {
		withCoins(fifty)(s)
		windowSet(&s.Local, "POST /transaction", windowWith(500, `try later`))
	})
	plain("send: the node refuses with an empty reason", snd(shop, "10", "", ownerKey), func(s *windowScript) {
		withCoins(fifty)(s)
		windowSet(&s.Local, "POST /transaction", windowWith(422, `{"error":""}`))
	})
	plain("send: the node refuses with a reason that is no text", snd(shop, "10", "", ownerKey), func(s *windowScript) {
		withCoins(fifty)(s)
		windowSet(&s.Local, "POST /transaction", windowWith(422, `{"error":5}`))
	})
	plain("send: the node answers 202, which is a refusal", snd(shop, "10", "", ownerKey), func(s *windowScript) {
		withCoins(fifty)(s)
		windowSet(&s.Local, "POST /transaction", windowWith(202, `{"status":"maybe"}`))
	})
	plain("send: the node hangs up when the transfer is handed in", snd(shop, "10", "", ownerKey), func(s *windowScript) {
		withCoins(fifty)(s)
		windowSet(&s.Local, "POST /transaction", menuReply{HangUp: true})
	})
	plain("send: the coins and the transfer go to the second node", snd(shop, "10", "", ownerKey), func(s *windowScript) {
		s.Local.Down = true
		healthyFallback(s)
		windowSet(&s.Fallback, "GET /utxos", windowOK(menuCoins(fifty)))
		windowSet(&s.Fallback, "POST /transaction", windowWith(200, ``))
	})
	plain("send: the first node gives coins and refuses the transfer", snd(shop, "10", "", ownerKey), func(s *windowScript) {
		withCoins(fifty)(s)
		windowSet(&s.Local, "POST /transaction", windowWith(400, `{"error":"no"}`))
		healthyFallback(s)
	})
	add("send: sent twice, the node gives the same coins again", C(snd(shop, "10", "", ownerKey), snd(shop, "20", "", ownerKey)), withCoins(fifty))

	// ----- Sending with a gift --------------------------------------------------
	plain("gift: both fields empty is an ordinary transfer", gft(shop, "10", "", "", "", ownerKey), withCoins(fifty))
	plain("gift: both fields blank is an ordinary transfer", gft(shop, "10", "0.01", "  ", "\t", ownerKey), withCoins(fifty))
	add("gift: both fields empty, the plain refusals", C(
		gft(shop, "", "", "", "", ownerKey), gft(shop, "abc", "", "", "", ownerKey), gft(shop, "5", "abc", "", "", ownerKey),
		gft("", "5", "", "", "", ownerKey), gft(shop, "5", "", "", "", ""), gft(shop, "5", "", "", "", "zzz")), withCoins(fifty))
	add("gift: only the address is filled", C(gft(shop, "10", "", church, "", ownerKey), gft(shop, "10", "", church, "  ", ownerKey)), withCoins(fifty))
	add("gift: only the amount is filled", C(gft(shop, "10", "", "", "1", ownerKey), gft(shop, "10", "", "  ", "10%", ownerKey)), withCoins(fifty))
	plain("gift: a gift by amount", gft(shop, "10", "", church, "1", ownerKey), withCoins(fifty))
	plain("gift: a share with a space before the percent sign", gft(shop, "10", "", church, "10 %", ownerKey), withCoins(fifty))
	plain("gift: a gift by share", gft(shop, "10", "0.01", church, "10%", ownerKey), withCoins(fifty))
	plain("gift: a gift of a share that rounds down", gft(shop, "10.00000001", "", church, "33.33%", ownerKey), withCoins(fifty))
	plain("gift: a gift of the smallest amount", gft(shop, "10", "", church, "0.0001", ownerKey), withCoins(fifty))
	plain("gift: a gift with blank space round the address and the amount", gft(shop, "10", "", "  "+church+" ", "  1 ", ownerKey), withCoins(fifty))
	plain("gift: a gift with a fee", gft(shop, "10", "0.5", church, "2", ownerKey), withCoins(fifty))
	plain("gift: the key is the saved key's password", gft(shop, "10", "", church, "1", passwordOne), func(s *windowScript) {
		withCoins(fifty)(s)
		s.KeyBefore = &savedOwner
	})
	plain("gift: a gift that leaves change under the smallest coin", gft(shop, "49.9998", "", church, "0.00015", ownerKey), withCoins(fifty))
	plain("gift: a gift that the coins cannot pay", gft(shop, "45", "", church, "10", ownerKey), withCoins(fifty))
	plain("gift: a gift of a share the coins cannot pay", gft(shop, "45", "", church, "50%", ownerKey), withCoins(fifty))
	plain("gift: no coins", gft(shop, "10", "", church, "1", ownerKey), nil)
	plain("gift: no node", gft(shop, "10", "", church, "1", ownerKey), noNode)
	plain("gift: the node refuses with a reason", gft(shop, "10", "", church, "1", ownerKey), func(s *windowScript) {
		withCoins(fifty)(s)
		windowSet(&s.Local, "POST /transaction", windowWith(400, `{"error":"no gifts today"}`))
	})
	plain("gift: the node refuses with only a status", gft(shop, "10", "", church, "1", ownerKey), func(s *windowScript) {
		withCoins(fifty)(s)
		windowSet(&s.Local, "POST /transaction", windowWith(503, `x`))
	})
	plain("gift: a gift to the sender", gft(shop, "10", "", ownerAddress, "1", ownerKey), withCoins(fifty))
	add("gift: a gift to the recipient", C(
		gft(shop, "10", "", shop, "1", ownerKey), gft("  "+shop+" ", "10", "", shop, "1", ownerKey), gft(shop, "10", "", " "+shop, "1", ownerKey)), withCoins(fifty))
	add("gift: a gift to something that is no address", C(
		gft(shop, "10", "", "nobody", "1", ownerKey), gft(shop, "10", "", ownerKey, "1", ownerKey), gft(shop, "10", "", strings.ToUpper(church), "1", ownerKey),
		gft(shop, "10", "", church[:len(church)-1], "1", ownerKey), gft(shop, "10", "", church+" "+church, "1", ownerKey)), withCoins(fifty))
	add("gift: gifts that are refused", C(
		gft(shop, "10", "", church, "abc", ownerKey), gft(shop, "10", "", church, "0", ownerKey), gft(shop, "10", "", church, "0.00001", ownerKey),
		gft(shop, "10", "", church, "0.00009999", ownerKey), gft(shop, "10", "", church, "150%", ownerKey), gft(shop, "10", "", church, "200%", ownerKey),
		gft(shop, "10", "", church, "0%", ownerKey), gft(shop, "10", "", church, "-1", ownerKey), gft(shop, "10", "", church, "1e3", ownerKey),
		gft(shop, "10", "", church, "0.001%", ownerKey), gft(shop, "10", "", church, "%", ownerKey), gft(shop, "10", "", church, "99999999999", ownerKey),
		gft(shop, "10", "", church, "10%%", ownerKey), gft(shop, "10", "", church, "1.5.5", ownerKey)), withCoins(fifty))
	add("gift: refusals of the plain part", C(
		gft(shop, "", "", church, "1", ownerKey), gft(shop, "0", "", church, "1", ownerKey), gft(shop, "abc", "", church, "1", ownerKey),
		gft(shop, "-1", "", church, "1", ownerKey), gft(shop, "0.000000001", "", church, "1", ownerKey), gft(shop, "99999999999999", "", church, "1", ownerKey),
		gft(shop, "5", "abc", church, "1", ownerKey), gft(shop, "5", "-1", church, "1", ownerKey), gft(shop, "5", "0.000000001", church, "1", ownerKey),
		gft("", "5", "", church, "1", ownerKey), gft("   ", "5", "", church, "1", ownerKey)), withCoins(fifty))
	add("gift: refusals of the key", C(
		gft(shop, "10", "", church, "1", ""), gft(shop, "10", "", church, "1", "   "), gft(shop, "10", "", church, "1", "zzz"),
		gft(shop, "10", "", church, "1", wrongWords), gft(shop, "10", "", church, "1", shortWords), gft(shop, "10", "", church, "1", "0")), withCoins(fifty))
	add("gift: the refusals come in order", C(
		gft("", "abc", "abc", "nobody", "abc", ""), gft("", "5", "abc", "nobody", "abc", ""), gft("", "5", "", "nobody", "abc", ""),
		gft(shop, "5", "", "nobody", "abc", ""), gft(shop, "5", "", church, "abc", ""), gft(shop, "5", "", church, "1", ""),
		gft(shop, "5", "", church, "1", "zzz")), nil)
	add("gift: a recipient that is no address, with a gift", C(gft("nobody", "10", "", church, "1", ownerKey), gft(strings.ToUpper(shop), "10", "", church, "1", ownerKey)), withCoins(fifty))

	// ----- The preview ------------------------------------------------------------
	add("preview: the amount is refused", C(
		pre(shop, "", "", church, "1"), pre(shop, "0", "", church, "1"), pre(shop, "abc", "", church, "1"), pre(shop, "-1", "", church, "1"),
		pre(shop, "0.000000001", "", church, "1"), pre(shop, "99999999999999", "", church, "1")), nil)
	add("preview: the fee is refused", C(pre(shop, "10", "abc", church, "1"), pre(shop, "10", "-1", church, "1"), pre(shop, "10", "0.000000001", church, "1")), nil)
	add("preview: no gift is named", C(pre(shop, "10", "", "", ""), pre(shop, "10", "0.01", "  ", "\t")), nil)
	add("preview: only one gift field is filled", C(pre(shop, "10", "", church, ""), pre(shop, "10", "", "", "1"), pre(shop, "10", "", church, "   ")), nil)
	add("preview: the gift address is no address", C(pre(shop, "10", "", "nobody", "1"), pre(shop, "10", "", strings.ToUpper(church), "1")), nil)
	add("preview: the gift is for the recipient", C(pre(shop, "10", "", shop, "1"), pre("  "+shop+"  ", "10", "", shop, "1")), nil)
	add("preview: a gift by amount", C(pre(shop, "10", "", church, "1")), nil)
	add("preview: a gift by amount with a fee", C(pre(shop, "10", "0.01", church, "1")), nil)
	add("preview: a gift by share", C(pre(shop, "10", "", church, "10%")), nil)
	add("preview: a gift by share with a fee", C(pre(shop, "10", "0.01", church, "10%")), nil)
	add("preview: shares at the edges", C(pre(shop, "10", "", church, "100%"), pre(shop, "10", "", church, "0%"), pre(shop, "10", "", church, "150%"), pre(shop, "10", "", church, "0.001%")), nil)
	add("preview: gifts that are refused", C(
		pre(shop, "10", "", church, "abc"), pre(shop, "10", "", church, "0"), pre(shop, "10", "", church, "0.00001"), pre(shop, "10", "", church, "-1"),
		pre(shop, "10", "", church, "1e3"), pre(shop, "10", "", church, "%")), nil)

	// ----- Combining ----------------------------------------------------------------
	three := []menuCoin{{"CMB_A", 0, cvn("5"), 0, 0}, {"CMB_B", 0, cvn("3"), 0, 0}, {"CMB_C", 1, cvn("1"), 0, 0}}
	add("combine: the fee is refused", C(cmb("abc", ownerKey), cmb("-1", ownerKey), cmb("1e3", ownerKey), cmb("0.000000001", ownerKey), cmb("1,5", ownerKey)), withCoins(three...))
	add("combine: the key is empty or blank", C(cmb("", ""), cmb("", "   ")), withCoins(three...))
	add("combine: keys that are no keys", C(cmb("", "zzz"), cmb("", "0"), cmb("", wrongWords), cmb("", shortWords), cmb("", ownerKey[:50]+"zz")), withCoins(three...))
	add("combine: the refusals come in order", C(cmb("abc", ""), cmb("", ""), cmb("", "zzz")), nil)
	add("combine: no coins, nothing to combine", C(cmb("", ownerKey)), nil)
	add("combine: one coin, nothing to combine", C(cmb("", ownerKey)), withCoins(menuCoin{"CMB_A", 0, cvn("5"), 0, 0}))
	add("combine: only coins that cannot be spent", C(cmb("", ownerKey)), func(s *windowScript) {
		windowSet(&s.Local, "GET /utxos", windowOK(`[{"tx_id":"BAD_A","output_index":0,"amount":-1},{"tx_id":"BAD_B","output_index":1,"amount":-1}]`))
	})
	add("combine: two coins", C(cmb("", ownerKey)), withCoins(three[0], three[1]))
	add("combine: three coins", C(cmb("", ownerKey)), withCoins(three...))
	add("combine: the fee is spaces and a tab", C(cmb("  \t", ownerKey)), withCoins(three...))
	add("combine: three coins with a fee", C(cmb("0.001", ownerKey)), withCoins(three...))
	add("combine: coins with something set aside and dates", C(cmb("", ownerKey)), withCoins(
		menuCoin{"HELD_A", 0, cvn("10"), cvn("2"), 4242 + 300000}, menuCoin{"HELD_B", 1, cvn("5"), cvn("1"), 4242 + 400000}))
	add("combine: 200 coins make one transfer", C(cmb("", ownerKey)), func(s *windowScript) {
		windowSet(&s.Local, "GET /utxos", windowOK(menuManyCoins(200, cvn("1"), 0)))
	})
	add("combine: 201 coins", C(cmb("", ownerKey)), func(s *windowScript) {
		windowSet(&s.Local, "GET /utxos", windowOK(menuManyCoins(201, cvn("1"), 0)))
	})
	add("combine: 450 coins", C(cmb("0.01", ownerKey)), func(s *windowScript) {
		windowSet(&s.Local, "GET /utxos", windowOK(menuManyCoins(450, cvn("1"), 0)))
	})
	add("combine: the node refuses the first transfer", C(cmb("", ownerKey)), func(s *windowScript) {
		withCoins(three...)(s)
		windowSet(&s.Local, "POST /transaction", windowWith(500, `down for a moment`))
	})
	add("combine: the node refuses the second of three transfers", C(cmb("", ownerKey)), func(s *windowScript) {
		windowSet(&s.Local, "GET /utxos", windowOK(menuManyCoins(450, cvn("1"), 0)))
		windowSet(&s.Local, "POST /transaction", windowWith(201, ``), windowWith(400, `{"error":"too busy"}`))
	})
	add("combine: no node", C(cmb("", ownerKey)), noNode)
	add("combine: the coins come from the second node", C(cmb("", ownerKey)), func(s *windowScript) {
		windowSet(&s.Local, "GET /utxos", windowWith(500, ``))
		healthyFallback(s)
		windowSet(&s.Fallback, "GET /utxos", windowOK(menuCoins(three...)))
	})

	// ----- Renewing -----------------------------------------------------------------
	near := menuCoin{"WIN_REN_A", 0, cvn("10"), 0, 4242 + 100000}
	urgent := menuCoin{"WIN_URG_A", 0, cvn("10"), 0, 4242 + 1000}
	far := []menuCoin{{"FAR_A", 0, cvn("10"), 0, 4242 + 2000000}, {"FAR_B", 1, cvn("20"), 0, 4242 + 3000000}}
	waiting := []menuCoin{{"WAIT_A", 0, cvn("10"), 0, 4242 + 2000}, {"WAIT_B", 1, cvn("20"), 0, 4242 + 90000}}
	again := func(age, fee int64) func(s *windowScript) {
		return func(s *windowScript) {
			withCoins(waiting...)(s)
			s.NotesBefore = []menuNote{windowNoteOf(ownerAddress, age, fee, waiting...)}
		}
	}
	add("renew: the fee is refused", C(ren("abc", ownerKey, ""), ren("-1", ownerKey, ""), ren("1e3", ownerKey, "all"), ren("0.000000001", ownerKey, "again")), withCoins(near))
	add("renew: the key is empty or blank", C(ren("", "", ""), ren("", "  ", "all"), ren("", "", "again")), withCoins(near))
	add("renew: keys that are no keys", C(ren("", "zzz", ""), ren("", wrongWords, "all"), ren("", shortWords, "again"), ren("", "0", "skip")), withCoins(near))
	add("renew: the refusals come in order", C(ren("abc", "", ""), ren("", "", ""), ren("", "zzz", "")), nil)
	add("renew: no coin has a date", C(ren("", ownerKey, "")), withCoins(three...))
	add("renew: no coins at all", C(ren("", ownerKey, "")), nil)
	add("renew: coins near their date, nothing noted", C(ren("", ownerKey, "")), withCoins(
		menuCoin{"REN_A", 0, cvn("10"), 0, 4242 + 100000}, menuCoin{"REN_B", 1, cvn("20"), 0, 4242 + 600000}, menuCoin{"REN_C", 0, cvn("30"), 0, 4242 + 5000000}))
	add("renew: the fee is spaces and a tab", C(ren("  \t", ownerKey, "")), withCoins(near))
	add("renew: skip, one coin is due and one is not, nothing waiting", C(ren("", ownerKey, "skip")), withCoins(near, far[0]))
	add("renew: all, one coin is due and one is not, nothing waiting", C(ren("", ownerKey, "all")), withCoins(near, far[0]))
	add("renew: skip, a renewal is waiting, and another coin is not due", C(ren("", ownerKey, "skip")), func(s *windowScript) {
		withCoins(waiting[0], far[0])(s)
		s.NotesBefore = []menuNote{windowNoteOf(ownerAddress, 5*day+3600, 0, waiting[0])}
	})
	add("renew: the note cannot be written, the record is a folder", C(ren("", ownerKey, "")), func(s *windowScript) {
		withCoins(near)(s)
		s.RenewalsIsFolder = true
		// A folder is set aside as "unreadable"; with a folder that is not empty already under that name, it cannot be.
		s.OtherBefore = map[string]string{"wallet_renewals.json.unreadable/older.txt": "an older one"}
	})
	add("renew: again, the record is a folder", C(ren("", ownerKey, "again")), func(s *windowScript) {
		withCoins(near)(s)
		s.RenewalsIsFolder = true
	})
	add("renew: nothing is due yet", C(ren("", ownerKey, "")), withCoins(far...))
	add("renew: nothing is due yet, and every coin is asked for", C(ren("", ownerKey, "all")), withCoins(far...))
	add("renew: nothing is due yet, then every coin, then plainly again", C(ren("", ownerKey, ""), ren("", ownerKey, "all"), ren("", ownerKey, "")), withCoins(far...))
	add("renew: coins set aside are taken back, however far their date", C(ren("", ownerKey, "")), withCoins(
		menuCoin{"HELD_A", 0, cvn("10"), cvn("2"), 4242 + 5000000}, menuCoin{"HELD_B", 1, cvn("4"), cvn("1"), 4242 + 6000000}, menuCoin{"PLAIN_C", 0, cvn("30"), 0, 4242 + 5000000}))
	add("renew: a date less than two days away, no fee", C(ren("", ownerKey, "")), withCoins(urgent, menuCoin{"WIN_REN_B", 1, cvn("20"), 0, 4242 + 600000}))
	add("renew: a date less than two days away, with a fee", C(ren("0.001", ownerKey, "")), withCoins(urgent, menuCoin{"WIN_REN_B", 1, cvn("20"), 0, 4242 + 600000}))
	add("renew: a date exactly two days away", C(ren("", ownerKey, "")), withCoins(menuCoin{"WIN_URG_A", 0, cvn("10"), 0, 4242 + 3840}))
	add("renew: a date one block more than a year away", C(ren("", ownerKey, "")), withCoins(menuCoin{"NEAR_A", 0, cvn("10"), 0, 4242 + 700801}))
	add("renew: every coin is renewed", C(ren("", ownerKey, "all")), withCoins(urgent, far[0], near))
	add("renew: a mode that is none of the four", C(ren("", ownerKey, "ALL"), ren("", ownerKey, "Again"), ren("", ownerKey, "SKIP"), ren("", ownerKey, "everything"), ren("", ownerKey, "yes")), withCoins(near))
	add("renew: a mode that is none of the four, while a renewal has not gone through", C(ren("", ownerKey, "ALL")), again(5*day+3600, 0))
	add("renew: the height is not known", C(ren("", ownerKey, "")), func(s *windowScript) {
		windowSet(&s.Local, "GET /block", windowWith(500, ``))
		withCoins(near)(s)
	})
	add("renew: no node", C(ren("", ownerKey, ""), ren("", ownerKey, "all"), ren("", ownerKey, "again")), noNode)
	add("renew: the node refuses the first transfer", C(ren("", ownerKey, "")), func(s *windowScript) {
		withCoins(near)(s)
		windowSet(&s.Local, "POST /transaction", windowWith(400, `{"error":"no room"}`))
	})
	add("renew: the node refuses the second transfer after taking the first", C(ren("", ownerKey, "")), func(s *windowScript) {
		windowSet(&s.Local, "GET /utxos", windowOK(menuManyCoins(450, cvn("1"), 4242+100000)))
		windowSet(&s.Local, "POST /transaction", windowWith(201, ``), windowWith(500, `no`))
	})
	add("renew: the node hangs up for the transfer", C(ren("", ownerKey, "")), func(s *windowScript) {
		withCoins(near)(s)
		windowSet(&s.Local, "POST /transaction", menuReply{HangUp: true})
	})
	add("renew: 450 coins make three transfers", C(ren("0.01", ownerKey, "")), func(s *windowScript) {
		windowSet(&s.Local, "GET /utxos", windowOK(menuManyCoins(450, cvn("1"), 4242+100000)))
	})
	add("renew: the coins come from the second node", C(ren("", ownerKey, "")), func(s *windowScript) {
		windowSet(&s.Local, "GET /utxos", windowWith(500, ``))
		healthyFallback(s)
		windowSet(&s.Fallback, "GET /utxos", windowOK(menuCoins(near)))
	})
	add("renew: renewed, then asked again at once", C(ren("", ownerKey, ""), ren("", ownerKey, "")), withCoins(near))
	add("renew: a note of ten days with a fee beside notes of others and an old one", C(ren("", ownerKey, "")), func(s *windowScript) {
		withCoins(near)(s)
		s.NotesBefore = []menuNote{
			windowNoteOf(shop, 6*day+3600, 0, menuCoin{"SHOP_A", 0, 0, 0, 0}),
			windowNoteOf(ownerAddress, 10*day+3600, 200000, menuCoin{"WIN_REN_A", 0, 0, 0, 0}, menuCoin{"REN_Z", 0, 0, 0, 0}),
			windowNoteOf(ownerAddress, 45*day+3600, 0, menuCoin{"REN_OLD", 0, 0, 0, 0}),
		}
	})
	add("renew: the record of renewals cannot be read", C(ren("", ownerKey, "")), func(s *windowScript) {
		withCoins(near)(s)
		s.RenewalsRawBefore = menuTextOf("this is not a record")
	})
	add("renew: the record cannot be read and a set aside one is there already", C(ren("", ownerKey, "")), func(s *windowScript) {
		withCoins(near)(s)
		s.RenewalsRawBefore = menuTextOf("[1, 2")
		s.OtherBefore = map[string]string{"wallet_renewals.json.unreadable": "an older one"}
	})
	add("renew: the record holds notes of no use", C(ren("", ownerKey, "")), func(s *windowScript) {
		withCoins(near)(s)
		s.RenewalsRawBefore = menuTextOf(`[{"address":"` + shop + `","sent":0,"coins":["X_0"]},{"address":"","sent":5,"coins":["X_0"]},{"address":"` + shop + `","sent":1799000000,"fee":-1,"coins":["X_0"]},{"address":"` + shop + `","sent":1799000000,"coins":[]}]`)
	})

	// A renewal that did not go through.
	add("renew: not gone through, asked plainly says so and sends nothing", C(ren("", ownerKey, "")), again(5*day+3600, 0))
	add("renew: not gone through, then asked again, then plainly", C(ren("", ownerKey, ""), ren("", ownerKey, "again"), ren("", ownerKey, "")), again(5*day+3600, 0))
	add("renew: not gone through, then skipped", C(ren("", ownerKey, ""), ren("", ownerKey, "skip")), again(5*day+3600, 0))
	add("renew: not gone through, then every coin", C(ren("", ownerKey, ""), ren("", ownerKey, "all")), again(5*day+3600, 0))
	add("renew: not gone through, again with blank space round the word", C(ren("", ownerKey, " again ")), again(5*day+3600, 0))
	add("renew: not gone through, skip with blank space round the word", C(ren("", ownerKey, "\tskip\t")), again(5*day+3600, 0))
	add("renew: again with nothing waiting", C(ren("", ownerKey, "again")), withCoins(near))
	add("renew: again with a fee typed", C(ren("0.5", ownerKey, "again")), again(5*day+3600, 0))
	add("renew: not gone through, the fee was 0.001 and is doubled", C(ren("", ownerKey, "")), again(5*day+3600, 100000))
	add("renew: not gone through, a fee too large to double", C(ren("", ownerKey, "")), again(5*day+3600, MaxAmountUnits))
	add("renew: not gone through, three days and an hour ago", C(ren("", ownerKey, "")), again(3*day+3600, 0))
	add("renew: not gone through, thirty days less an hour ago", C(ren("", ownerKey, "")), again(30*day-3600, 0))
	add("renew: sent two days ago is not yet said to have failed", C(ren("", ownerKey, "")), again(2*day+80000, 0))
	add("renew: sent over thirty days ago is forgotten", C(ren("", ownerKey, "")), again(31*day, 0))
	add("renew: not gone through, in the east", C(ren("", ownerKey, "")), func(s *windowScript) {
		s.EastOfUTC = 14 * 3600
		again(7*day+3*3600, 0)(s)
	})
	add("renew: not gone through, in the west", C(ren("", ownerKey, "")), func(s *windowScript) {
		s.EastOfUTC = -11 * 3600
		again(12*day+5*3600+1800, 0)(s)
	})
	add("renew: not gone through, the two notes of two sendings", C(ren("", ownerKey, ""), ren("", ownerKey, "again")), func(s *windowScript) {
		withCoins(waiting...)(s)
		s.NotesBefore = []menuNote{
			windowNoteOf(ownerAddress, 9*day+3600, 0, waiting[0]),
			windowNoteOf(ownerAddress, 4*day+3600, 100000, waiting[1]),
		}
	})
	add("renew: not gone through, and other coins are near their date too", C(ren("", ownerKey, ""), ren("", ownerKey, "skip")), func(s *windowScript) {
		withCoins(waiting[0], menuCoin{"NEW_A", 0, cvn("3"), 0, 4242 + 5000})(s)
		s.NotesBefore = []menuNote{windowNoteOf(ownerAddress, 5*day+3600, 0, waiting[0])}
	})
	add("renew: the notes of another address are not used", C(ren("", ownerKey, ""), ren("", ownerKey, "again")), func(s *windowScript) {
		withCoins(waiting...)(s)
		s.NotesBefore = []menuNote{windowNoteOf(other.Address, 5*day+3600, 0, waiting...)}
	})
	add("renew: not gone through, the coins of the note are gone", C(ren("", ownerKey, ""), ren("", ownerKey, "again")), func(s *windowScript) {
		withCoins(menuCoin{"OTHER_A", 0, cvn("3"), 0, 4242 + 2000})(s)
		s.NotesBefore = []menuNote{windowNoteOf(ownerAddress, 5*day+3600, 0, waiting...)}
	})
	add("renew: not gone through, the node cannot say what coins there are", C(ren("", ownerKey, ""), ren("", ownerKey, "again")), func(s *windowScript) {
		again(5*day+3600, 0)(s)
		s.Local.Down = true
	})
	add("renew: again, the node refuses", C(ren("", ownerKey, "again")), func(s *windowScript) {
		again(5*day+3600, 0)(s)
		windowSet(&s.Local, "POST /transaction", windowWith(500, `no`))
	})
	// A node may refuse in any words. Asked with "again" the window never
	// says nothing is due, whatever the node said; asked with "skip" it
	// goes by the words alone.
	add("renew: again and then skip, the node refuses in the words of nothing due", C(ren("", ownerKey, "again"), ren("", ownerKey, "skip")), func(s *windowScript) {
		again(5*day+3600, 0)(s)
		windowSet(&s.Local, "POST /transaction", windowWith(400, `{"error":"Nothing needs renewing yet"}`))
	})
	add("renew: again, many coins, the node refuses the second transfer", C(ren("", ownerKey, ""), ren("", ownerKey, "again")), func(s *windowScript) {
		var coins []menuCoin
		for i := 0; i < 450; i++ {
			coins = append(coins, menuCoin{fmt.Sprintf("MANY_%05d", i), 0, cvn("1"), 0, 4242 + 90000})
		}
		withCoins(coins...)(s)
		s.NotesBefore = []menuNote{windowNoteOf(ownerAddress, 5*day+3600, 0, coins...)}
		windowSet(&s.Local, "POST /transaction", windowWith(201, ``), windowWith(500, `no`))
	})
	return scripts
}

// ---------------------------------------------------------------------------
// The file
// ---------------------------------------------------------------------------

type windowAnswers struct {
	Now     int64           `json:"now"`
	Scripts []*windowScript `json:"scripts"`
}

func TestWriteWalletWindowAnswers(t *testing.T) {
	answerKeyDir(t)
	onNetwork(t, "devnet")
	scripts := windowScripts(t)
	names := map[string]bool{}
	for index, s := range scripts {
		if names[s.Name] {
			t.Fatalf("two scripts are called %q", s.Name)
		}
		names[s.Name] = true
		seed := uint64(index + 1)
		t.Run(s.Name, func(t *testing.T) { windowRun(t, s, seed) })
		if t.Failed() {
			t.FailNow()
		}
	}
	var requests, calls int
	for _, s := range scripts {
		requests += len(s.Requests)
		calls += len(s.Calls)
	}
	t.Logf("%d scripts, %d calls, %d requests", len(scripts), calls, requests)
	writeAnswerFile(t, "wallet_window.json",
		"What the desktop wallet's seven calls answer, script by script: the calls made in order by one App, what is put in the folder beforehand, and what two stand-in nodes answer, against what each call gave back, how many requests the nodes had been sent when it ended, what the nodes were asked (in order, with the transfer handed in, but not its signature, which differs every time), and what was left in the folder. All times are as if now were the 'now' of the file. The keys are made from fixed phrases and hold nothing.",
		windowAnswers{Now: menuNow, Scripts: scripts})
}
