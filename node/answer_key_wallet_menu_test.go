//go:build answerkey

package node

// THE ANSWER KEY: THE TEXT WALLET'S MENU
//
// Like answer_key_test.go, this file is not part of the program and is built
// only when asked for by name. It runs the real menu of the text wallet
// (RunTextWallet, wallet.go) through many scripts, and writes down for each
// what was printed, what was asked of the nodes, and what was left in the
// folder.
//
// A script is: the files in the folder beforehand (miner_config.json,
// wallet_key.json, wallet_renewals.json, or none), the command line, the
// lines typed (every script ends by choosing 7: the menu never ends when
// what is typed runs out), and two stand-in nodes, "local" (the node on this
// machine, which also tells its status) and "fallback" (the second place a
// wallet looks). A stand-in node is a small web server on this machine that
// gives a fixed answer for each request, written as "METHOD /path" (or with
// the query, "METHOD /path?query", which is tried first). A node that is
// "down" has nothing listening. Where a list of answers is given, the first
// request gets the first, the second the second, and the last is kept for
// every request after. No real node, seed or key is ever touched: the keys
// are made from fixed phrases and hold nothing, and the folder is a new one.
//
// Three things differ from run to run, and are made the same so that another
// program can be exact:
//
//   - A signature is different every time and a transfer carries the time it
//     was signed. A transfer that was handed in is written without its
//     signature, with its identifier, its coins in, its outputs and its fee,
//     and with its time. The program takes its time from the clock, which
//     cannot be set; so every time is written as if "now" were 1,800,000,000
//     (the "now" of the file), the identifier is the one of the transfer with
//     that time, and an identifier in what was printed is written the same.
//     A script that did not finish inside one second is run again.
//   - The times in the record of renewals are written as distances from now:
//     the record put in the folder beforehand is given as ages, and the
//     record left afterwards is written with each "sent" as an age. The
//     date a note was sent on, in a sentence, is written as that date would
//     be if now were the "now" of the file.
//   - A new key (menu 5) and the salt and nonce of a saved key (menu 6, c)
//     are made by the machine's dice, which are fixed here by a seed. The
//     private key of a new wallet is the 32 bytes the dice gave. The saved
//     key file is written as its fields, and by what it opens to with the
//     password.
//
// A line that says "could not reach the node: " ends in what the web library
// says, which is not the program's own words; it is kept as it came, except
// that the port of the stand-in node, which is different every time, is
// written as PORT.
//
// Where a point alone (".") is typed as a fee or as a gift, the Go program
// reads nought and the Rust program reads no number (number 9 of PARITY.md):
// the script then says so in "point_alone", and the other program expects
// exactly that difference.
//
// To write the file:
//
//	CVN_ANSWER_KEY_DIR=FOLDER go test -tags answerkey -run 'TestWriteWalletMenuAnswers$' -count=1 ./node/

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/cryptotest"
	"time"
	"unicode/utf8"
)

// menuNow is the "now" of the file, in seconds since 1970.
const menuNow = int64(1800000000)

type menuReply struct {
	Status int    `json:"status"`
	Body   string `json:"body"`
	// HangUp: the connection is closed without a word.
	HangUp bool `json:"hang_up,omitempty"`
}

type menuNode struct {
	// Down: nothing listens.
	Down    bool                   `json:"down"`
	Replies map[string][]menuReply `json:"replies"`
}

type menuNote struct {
	Address    string   `json:"address"`
	AgeSeconds int64    `json:"age_seconds"`
	FeeUnits   int64    `json:"fee_units"`
	Coins      []string `json:"coins"`
}

type menuTransfer struct {
	ID          string               `json:"id"`
	Timestamp   int64                `json:"timestamp"`
	PublicKey   string               `json:"public_key"`
	Witness     string               `json:"witness"`
	Inputs      []walletInputAnswer  `json:"inputs"`
	Outputs     []walletOutputAnswer `json:"outputs"`
	FeeUnits    int64                `json:"fee_units"`
	SignatureOK bool                 `json:"signature_ok"`
}

type menuRequest struct {
	Node     string        `json:"node"`
	Method   string        `json:"method"`
	Path     string        `json:"path"`
	Transfer *menuTransfer `json:"transfer,omitempty"`
}

type menuOpens struct {
	Password string `json:"password"`
	// PasswordHex is given only where the password holds bytes that are no
	// UTF-8: the password in hex, byte for byte.
	PasswordHex string `json:"password_hex,omitempty"`
	PrivateKey  string `json:"private_key"`
}

// menuHexWhereNeeded writes what a JSON text cannot carry in hex beside it.
func menuHexWhereNeeded(s *menuScript) {
	whole := true
	for _, line := range s.Typed {
		whole = whole && utf8.ValidString(line)
	}
	if !whole {
		s.TypedHex = nil
		for _, line := range s.Typed {
			s.TypedHex = append(s.TypedHex, hex.EncodeToString([]byte(line)))
		}
	}
	if s.Opens != nil && !utf8.ValidString(s.Opens.Password) {
		s.Opens.PasswordHex = hex.EncodeToString([]byte(s.Opens.Password))
	}
}

// menuKeyFile is the file of a saved key as it was left.
type menuKeyFile struct {
	Unchanged      bool       `json:"unchanged"`
	About          string     `json:"about,omitempty"`
	Address        string     `json:"address,omitempty"`
	Method         string     `json:"method,omitempty"`
	Rounds         int        `json:"rounds,omitempty"`
	SaltHexLength  int        `json:"salt_hex_length,omitempty"`
	NonceHexLength int        `json:"nonce_hex_length,omitempty"`
	Opens          *menuOpens `json:"opens,omitempty"`
}

type menuPointAlone struct {
	// Kind is "send_fee": the fee of a transfer typed as a point ends the
	// sending in the Rust program, where the Go program goes on to ask for
	// the key. "gift_text" and "renew_again_fee": both programs end the
	// matter at the same place, and the sentence differs.
	Kind string `json:"kind"`
	// Line is the index in "typed" of the line that holds the point.
	Line int `json:"line"`
}

type menuScript struct {
	Name      string   `json:"name"`
	Args      []string `json:"args"`
	EastOfUTC int64    `json:"east_of_utc"`
	Typed     []string `json:"typed"`
	// TypedHex is given only where a line typed holds bytes that are no
	// UTF-8, which a JSON text cannot carry: every line of "typed" again, in
	// hex, byte for byte. "typed" then shows such a byte as U+FFFD.
	TypedHex []string `json:"typed_hex,omitempty"`
	Local    menuNode `json:"local"`
	Fallback menuNode `json:"fallback"`

	ConfigBefore      *string    `json:"miner_config_before"`
	KeyBefore         *string    `json:"wallet_key_before"`
	NotesBefore       []menuNote `json:"renewals_before"`
	RenewalsRawBefore *string    `json:"renewals_raw_before"`
	// OtherBefore are other files put in the folder.
	OtherBefore map[string]string `json:"other_before"`

	// Opens is what a key saved by the script must open to.
	Opens      *menuOpens      `json:"-"`
	PointAlone *menuPointAlone `json:"point_alone,omitempty"`

	// What was found.
	Output          string                     `json:"output"`
	Requests        []menuRequest              `json:"requests"`
	Files           []string                   `json:"files_after"`
	ConfigAfter     *string                    `json:"miner_config_after"`
	RenewalsAfter   *string                    `json:"renewals_after"`
	KeyAfter        *menuKeyFile               `json:"wallet_key_after"`
	OtherAfter      map[string]string          `json:"other_after"`
	NonTextSettings map[string]json.RawMessage `json:"non_text_settings"`
}

// ---------------------------------------------------------------------------
// Stand-in nodes
// ---------------------------------------------------------------------------

type menuLog struct {
	mu       sync.Mutex
	requests []menuRequest
	hits     map[string]int
	ids      map[string]string
	realNow  int64
	badTime  bool
}

func (l *menuLog) handler(name string, node *menuNode) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 64<<20))
		entry := menuRequest{Node: name, Method: r.Method, Path: r.RequestURI}
		l.mu.Lock()
		defer l.mu.Unlock()
		if r.Method == http.MethodPost && r.URL.Path == "/transaction" {
			var tx Transaction
			if err := json.Unmarshal(body, &tx); err == nil {
				if tx.Timestamp != l.realNow {
					l.badTime = true
				}
				virtual := tx
				virtual.Timestamp = menuNow + (tx.Timestamp - l.realNow)
				virtual.ID = ComputeTransactionID(virtual)
				l.ids[tx.ID] = virtual.ID
				_, standalone := CheckTransferStandalone(tx)
				sent := &menuTransfer{
					ID: virtual.ID, Timestamp: virtual.Timestamp, PublicKey: tx.PublicKey, Witness: tx.Witness,
					Inputs: []walletInputAnswer{}, Outputs: []walletOutputAnswer{}, FeeUnits: tx.FreeWillOffering.Units(),
					SignatureOK: standalone == nil,
				}
				for _, input := range tx.Inputs {
					sent.Inputs = append(sent.Inputs, walletInputAnswer{Source: input.SourceTxID, Index: input.Index, Units: input.AmountUnits})
				}
				for _, output := range tx.Outputs {
					sent.Outputs = append(sent.Outputs, walletOutputAnswer{Recipient: output.Recipient, Units: output.Amount.Units()})
				}
				entry.Transfer = sent
			}
		}
		l.requests = append(l.requests, entry)
		key := r.Method + " " + r.RequestURI
		replies, found := node.Replies[key]
		if !found {
			key = r.Method + " " + r.URL.Path
			replies, found = node.Replies[key]
		}
		w.Header().Set("Connection", "close")
		if !found || len(replies) == 0 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		hit := l.hits[name+"|"+key]
		l.hits[name+"|"+key]++
		if hit >= len(replies) {
			hit = len(replies) - 1
		}
		reply := replies[hit]
		if reply.HangUp {
			if hijacker, ok := w.(http.Hijacker); ok {
				if conn, _, err := hijacker.Hijack(); err == nil {
					conn.Close()
					return
				}
			}
		}
		w.WriteHeader(reply.Status)
		_, _ = w.Write([]byte(reply.Body))
	})
}

// menuListen starts a node, or finds a port with nothing on it.
func menuListen(t *testing.T, name string, node *menuNode, log *menuLog) (port int, stop func()) {
	t.Helper()
	if node.Down {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port = listener.Addr().(*net.TCPAddr).Port
		listener.Close()
		return port, func() {}
	}
	server := httptest.NewServer(log.handler(name, node))
	return server.Listener.Addr().(*net.TCPAddr).Port, server.Close
}

// ---------------------------------------------------------------------------
// Running a script
// ---------------------------------------------------------------------------

var menuSentRule = regexp.MustCompile(`"sent": (\d+)`)

// menuPortRule finds the port of a stand-in node in what the web library says.
var menuPortRule = regexp.MustCompile(`localhost:\d+`)

// menuWhere runs the menu with what is typed and gives what it printed.
func menuRunWallet(t *testing.T, name string, typed []string) string {
	t.Helper()
	input, err := os.CreateTemp("", "menu_typed")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(input.Name())
	if _, err := input.WriteString(strings.Join(typed, "\n") + "\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	output, err := os.CreateTemp("", "menu_printed")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(output.Name())
	savedIn, savedOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = input, output
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		RunTextWallet()
	}()
	deadline := time.After(90 * time.Second)
	for waiting := true; waiting; {
		select {
		case <-finished:
			waiting = false
		case <-time.After(100 * time.Millisecond):
			if info, err := output.Stat(); err == nil && info.Size() > 8<<20 {
				os.Stdin, os.Stdout = savedIn, savedOut
				t.Fatalf("%s: the menu printed more than 8 MB: what is typed has run out, or it is lost", name)
			}
		case <-deadline:
			os.Stdin, os.Stdout = savedIn, savedOut
			t.Fatalf("%s: the menu did not end in 90 seconds", name)
		}
	}
	os.Stdin, os.Stdout = savedIn, savedOut
	input.Close()
	raw, err := os.ReadFile(output.Name())
	output.Close()
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func menuTextOf(text string) *string { return &text }

// menuAttempt runs a script once. It reports false if what was found does not
// hold for the "now" of the file, so that it must be run again.
func menuAttempt(t *testing.T, s *menuScript, seed uint64) bool {
	t.Helper()
	cryptotest.SetGlobalRandom(t, seed)
	realNow := time.Now().Unix()
	log := &menuLog{hits: map[string]int{}, ids: map[string]string{}, realNow: realNow}

	dir, err := os.MkdirTemp("", "menu_folder")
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
	zone := time.FixedZone("menu", int(s.EastOfUTC))
	time.Local = zone

	printed := menuRunWallet(t, s.Name, s.Typed)
	for id, virtual := range log.ids {
		printed = strings.ReplaceAll(printed, id, virtual)
	}
	// The port of a stand-in node is different every time.
	printed = menuPortRule.ReplaceAllString(printed, "localhost:PORT")
	// A date in a sentence is the date of the note as it would be if now were
	// the now of the file.
	dates := map[string]string{}
	for _, note := range s.NotesBefore {
		real := time.Unix(realNow-note.AgeSeconds, 0).In(zone).Format("2 January 2006")
		virtual := time.Unix(menuNow-note.AgeSeconds, 0).In(zone).Format("2 January 2006")
		if was, found := dates[real]; found && was != virtual {
			t.Fatalf("%s: two notes whose dates are one now and two in the file; change their ages", s.Name)
		}
		dates[real] = virtual
	}
	for real, virtual := range dates {
		printed = strings.ReplaceAll(printed, ", on "+real+", has not gone through", ", on "+virtual+", has not gone through")
	}
	if !strings.HasSuffix(printed, "Wallet closed.\n") {
		t.Fatalf("%s: the menu did not end with its closing words: %q", s.Name, printed[max(0, len(printed)-200):])
	}

	log.mu.Lock()
	requests, badTime := append([]menuRequest(nil), log.requests...), log.badTime
	log.mu.Unlock()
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
	var keyAfter *menuKeyFile
	for _, entry := range entries {
		name := entry.Name()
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
			keyAfter = &menuKeyFile{}
			if s.KeyBefore != nil && *s.KeyBefore == string(raw) {
				keyAfter.Unchanged = true
				break
			}
			record, found := readSavedKey()
			if !found {
				t.Fatalf("%s: the key file left is not a saved key", s.Name)
			}
			keyAfter.About, keyAfter.Address, keyAfter.Method, keyAfter.Rounds = record.About, record.Address, record.Method, record.Rounds
			keyAfter.SaltHexLength, keyAfter.NonceHexLength = len(record.Salt), len(record.Nonce)
			if s.Opens == nil {
				t.Fatalf("%s: a key was saved and the script does not say what it opens to", s.Name)
			}
			opened, err := openSavedKey(s.Opens.Password)
			if err != nil || opened != s.Opens.PrivateKey {
				t.Fatalf("%s: the saved key opened to %q (%v); want %q", s.Name, opened, err, s.Opens.PrivateKey)
			}
			keyAfter.Opens = s.Opens
		default:
			other[name] = string(raw)
		}
	}
	sort.Strings(files)

	s.NonTextSettings = map[string]json.RawMessage{}
	if s.ConfigBefore != nil {
		var settings map[string]json.RawMessage
		if json.Unmarshal([]byte(*s.ConfigBefore), &settings) == nil {
			for name, value := range settings {
				if len(value) > 0 && value[0] != '"' {
					s.NonTextSettings[name] = value
				}
			}
		}
	}

	if badTime {
		return false
	}
	s.Output, s.Requests, s.Files = printed, requests, files
	s.ConfigAfter, s.RenewalsAfter, s.KeyAfter, s.OtherAfter = config, renewals, keyAfter, other
	return true
}

func menuRun(t *testing.T, s *menuScript, seed uint64) {
	t.Helper()
	for attempt := 0; attempt < 30; attempt++ {
		if menuAttempt(t, s, seed) {
			return
		}
		time.Sleep(time.Duration(1000-time.Now().Nanosecond()/1000000) * time.Millisecond)
	}
	t.Fatalf("%s: never ran inside one second", s.Name)
}

// ---------------------------------------------------------------------------
// The scripts
// ---------------------------------------------------------------------------

func menuReplyOf(body string) []menuReply { return []menuReply{{Status: 200, Body: body}} }

func menuHealthy() menuNode {
	return menuNode{Replies: map[string][]menuReply{
		"GET /block":        menuReplyOf(`{"current_height": 4242}`),
		"GET /audit":        menuReplyOf(`{"balance": 12.5}`),
		"GET /utxos":        menuReplyOf(`[]`),
		"POST /transaction": {{Status: 201, Body: `{"status":"queued"}`}},
	}}
}

type menuCoin struct {
	id                 string
	index              int
	units, held, sweep int64
}

func menuCoins(coins ...menuCoin) string {
	list := []SpendableCoin{}
	for _, c := range coins {
		list = append(list, SpendableCoin{TxID: c.id, Index: c.index, Amount: UnitsAmount(c.units), HeldUnits: c.held, SweepAt: c.sweep})
	}
	raw, err := json.Marshal(list)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// menuManyCoins is a number of coins of one size, numbered MANY_00000 on.
func menuManyCoins(count int, units, sweep int64) string {
	var coins []menuCoin
	for i := 0; i < count; i++ {
		coins = append(coins, menuCoin{id: fmt.Sprintf("MANY_%05d", i), units: units, sweep: sweep})
	}
	return menuCoins(coins...)
}

func menuCoinNames(coins ...menuCoin) []string {
	names := []string{}
	for _, c := range coins {
		names = append(names, utxoKey(c.id, c.index))
	}
	return names
}

func menuSavedKeyText(t *testing.T, privateKey, password string) string {
	t.Helper()
	cryptotest.SetGlobalRandom(t, 4242)
	dir, err := os.MkdirTemp("", "menu_saved")
	if err != nil {
		t.Fatal(err)
	}
	before, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = os.Chdir(before)
		_ = os.RemoveAll(dir)
	}()
	rounds := savedKeyRounds
	savedKeyRounds = 1000 // only to put a file in a folder quickly; the lock is opened with what the file says
	defer func() { savedKeyRounds = rounds }()
	if _, err := saveKeyWithPassword(privateKey, password); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(savedKeyFile)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func menuScripts(t *testing.T) []*menuScript {
	t.Helper()
	owner := answerKeyFor("wallet menu owner")
	other := answerKeyFor("wallet menu other owner")
	ownerKey, ownerAddress := owner.PrivateKey, owner.Address
	shop, church := testAddress("shop"), testAddress("church")
	wordsOf := func(key string) string {
		words, err := recoveryWordsFromKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return words
	}
	ownerWords, otherWords := wordsOf(ownerKey), wordsOf(other.PrivateKey)
	swapped := strings.Fields(ownerWords)
	swapped[0], swapped[1] = swapped[1], swapped[0]
	wrongWords := strings.Join(swapped, " ")
	if _, err := keyFromRecoveryWords(wrongWords); err == nil {
		t.Fatal("the words with two swapped are taken for a key; choose another key")
	}
	shortWords := strings.Join(strings.Fields(ownerWords)[:23], " ")
	passwordOne, passwordTwo := "menu password one", "menu password 2"
	savedOwner := menuSavedKeyText(t, ownerKey, passwordOne)
	savedOther := menuSavedKeyText(t, other.PrivateKey, passwordTwo)
	// Two passwords with a byte that is no UTF-8, as a terminal that is not
	// set to UTF-8 gives for a letter with an accent. They differ in that
	// byte alone.
	oddPassword, otherOddPassword := "caf\xe9 password", "caf\xe8 password"
	savedOdd := menuSavedKeyText(t, ownerKey, oddPassword)
	configOf := func(address string) *string {
		return menuTextOf(fmt.Sprintf("{\n  \"miner_address\": %q\n}\n", address))
	}
	day := int64(24 * 3600)

	var scripts []*menuScript
	// add makes a script on a healthy local node and no other node. The lines
	// typed are given, and the closing 7 is added unless the lines end with
	// a way out.
	add := func(name string, lines []string, change func(s *menuScript)) *menuScript {
		s := &menuScript{Name: name, Args: []string{}, Local: menuHealthy(), Fallback: menuNode{Down: true}, NotesBefore: nil}
		s.Typed = append([]string(nil), lines...)
		if len(lines) == 0 || (lines[len(lines)-1] != "7" && lines[len(lines)-1] != "q" && lines[len(lines)-1] != "exit") {
			s.Typed = append(s.Typed, "7")
		}
		if change != nil {
			change(s)
		}
		scripts = append(scripts, s)
		return s
	}
	set := func(node *menuNode, key string, replies ...menuReply) { node.Replies[key] = replies }
	ok := func(body string) menuReply { return menuReply{Status: 200, Body: body} }
	with := func(status int, body string) menuReply { return menuReply{Status: status, Body: body} }
	healthyFallback := func(s *menuScript) { s.Fallback = menuHealthy() }
	// A line list from pieces.
	L := func(lines ...string) []string { return lines }
	cat := func(lists ...[]string) []string {
		var all []string
		for _, list := range lists {
			all = append(all, list...)
		}
		return all
	}

	// ----- The menu -------------------------------------------------------
	add("menu: a node answers, the address is in the file", nil, func(s *menuScript) { s.ConfigBefore = configOf(ownerAddress) })
	add("menu: no node, no file, no address", nil, func(s *menuScript) { s.Local.Down, s.Fallback.Down = true, true })
	add("menu: no node, the address is in the file", nil, func(s *menuScript) {
		s.Local.Down, s.Fallback.Down = true, true
		s.ConfigBefore = configOf(ownerAddress)
	})
	add("menu: a node answers and there is no address anywhere", nil, nil)
	add("menu: the address is given on the command line, and the file and the status page name others", nil, func(s *menuScript) {
		s.Args = []string{"--miner-address", ownerAddress}
		s.ConfigBefore = configOf(shop)
		set(&s.Local, "GET /status", ok(`{"miner_address":"`+church+`"}`))
	})
	add("menu: the address on the command line has blank space round it", nil, func(s *menuScript) {
		s.Args = []string{"--miner-address", "  " + ownerAddress + " "}
	})
	add("menu: the address on the command line is blank, the file has one", nil, func(s *menuScript) {
		s.Args = []string{"--miner-address", "   "}
		s.ConfigBefore = configOf(shop)
	})
	add("menu: the address on the command line is blank, the status page has one", nil, func(s *menuScript) {
		s.Args = []string{"--miner-address", ""}
		set(&s.Local, "GET /status", ok(`{"miner_address":"`+church+`"}`))
	})
	add("menu: the command line ends with --miner-address and no value", nil, func(s *menuScript) {
		s.Args = []string{"--network", "devnet", "--miner-address"}
		s.ConfigBefore = configOf(shop)
	})
	add("menu: the first of two addresses on the command line is blank", nil, func(s *menuScript) {
		s.Args = []string{"--miner-address", "", "--miner-address", ownerAddress}
	})
	add("menu: the address is told by the status page", nil, func(s *menuScript) {
		set(&s.Local, "GET /status", ok(`{"miner_address":"`+ownerAddress+`","height":5}`))
	})
	add("menu: the status page beats the file", nil, func(s *menuScript) {
		set(&s.Local, "GET /status", ok(`{"miner_address":"`+ownerAddress+`"}`))
		s.ConfigBefore = configOf(shop)
	})
	add("menu: the status page is read whatever its status", nil, func(s *menuScript) {
		set(&s.Local, "GET /status", with(500, `{"miner_address":"`+ownerAddress+`"}`))
	})
	add("menu: the status page names an address that does not begin CVN_", nil, func(s *menuScript) {
		set(&s.Local, "GET /status", ok(`{"miner_address":"XYZ_abc"}`))
		s.ConfigBefore = configOf(shop)
	})
	add("menu: the status page names no address, the file does", nil, func(s *menuScript) {
		set(&s.Local, "GET /status", ok(`{"height":5}`))
		s.ConfigBefore = configOf(shop)
	})
	add("menu: the address on the status page is not a text", nil, func(s *menuScript) {
		set(&s.Local, "GET /status", ok(`{"miner_address":5}`))
		s.ConfigBefore = configOf(shop)
	})
	add("menu: the status page is not a JSON object", nil, func(s *menuScript) {
		set(&s.Local, "GET /status", ok(`[1,2]`))
		s.ConfigBefore = configOf(shop)
	})
	add("menu: the status page is nonsense", nil, func(s *menuScript) {
		set(&s.Local, "GET /status", ok(`not json at all`))
		s.ConfigBefore = configOf(shop)
	})
	add("menu: the status page is empty", nil, func(s *menuScript) {
		set(&s.Local, "GET /status", ok(``))
		s.ConfigBefore = configOf(shop)
	})
	add("menu: the address in the file is not yet configured", nil, func(s *menuScript) { s.ConfigBefore = configOf("CVN_UNCONFIGURED_x") })
	add("menu: the address in the file has blank space round it", nil, func(s *menuScript) {
		s.ConfigBefore = menuTextOf(`{"miner_address": "   ` + ownerAddress + `   "}`)
	})
	add("menu: the file is not JSON", nil, func(s *menuScript) { s.ConfigBefore = menuTextOf("miner_address = CVN_x") })
	add("menu: the file is empty", nil, func(s *menuScript) { s.ConfigBefore = menuTextOf("") })
	add("menu: the file holds a setting that is not a text beside the address", nil, func(s *menuScript) {
		s.ConfigBefore = menuTextOf(`{"miner_address": "` + ownerAddress + `", "threads": 4}`)
	})
	add("menu: the file holds a list under another name", nil, func(s *menuScript) {
		s.ConfigBefore = menuTextOf(`{"miner_address": "` + ownerAddress + `", "static_mesh_seeds": ["a:1", "b:2"]}`)
	})
	add("menu: the file holds no address", nil, func(s *menuScript) { s.ConfigBefore = menuTextOf(`{"miner": "xmrig"}`) })
	add("menu: the file is a list", nil, func(s *menuScript) { s.ConfigBefore = menuTextOf(`["a"]`) })
	add("menu: the file names the address twice", nil, func(s *menuScript) {
		s.ConfigBefore = menuTextOf(`{"miner_address": "` + shop + `", "miner_address": "` + ownerAddress + `"}`)
	})
	add("menu: the height comes from the second node when the first refuses", nil, func(s *menuScript) {
		set(&s.Local, "GET /block", with(500, `{"current_height": 1}`))
		healthyFallback(s)
		set(&s.Fallback, "GET /block", ok(`{"current_height": 777}`))
	})
	add("menu: the first node that answers is believed even if the second would say more", nil, func(s *menuScript) {
		healthyFallback(s)
		set(&s.Fallback, "GET /block", ok(`{"current_height": 999999}`))
	})
	add("menu: the first node answers nonsense and the second a height", nil, func(s *menuScript) {
		set(&s.Local, "GET /block", ok(`<html>`))
		healthyFallback(s)
		set(&s.Fallback, "GET /block", ok(`{"current_height": 31}`))
	})
	add("menu: no node answers for the height", nil, func(s *menuScript) { set(&s.Local, "GET /block", with(503, ``)) })
	// A node's answer for the height, of every shape. Each is the whole
	// answer of the one node there is.
	for _, body := range []string{
		`[]`, `{}`, `{"current_height": "12"}`, `{"current_height": null}`, `{"current_height": 12.9}`, `{"current_height": -5}`,
		`{"current_height": 1e30}`, `{"current_height": -1e30}`, `{"current_height": 9223372036854775807}`, `{"current_height": 9223372036854775808}`,
		`{"current_height": 1e3}`, `{"current_height": 0}`, `{"current_height": true}`, `{"current_height": 7, "current_height": 8}`,
		`{"Current_Height": 9}`, `  {"current_height": 4}  `, `{"current_height": 4} trailing`, `{"current_height": 4}{"current_height": 5}`,
		`"text"`, `5`, `null`, `{"current_height": 123456789012345678}`,
	} {
		body := body
		add("menu: the node says the height is "+strconv.Quote(body), nil, func(s *menuScript) { set(&s.Local, "GET /block", ok(body)) })
	}
	add("menu: choices that do nothing", L("8", "", "Q", "EXIT", "  ", "0", "12", "1 2", "yes"), nil)
	add("menu: q leaves", L("q"), nil)
	add("menu: exit leaves", L("exit"), nil)
	add("menu: 7 with blank space round it leaves", L("  7  "), nil)
	add("menu: Exit with capitals does not leave", L("Exit", "7"), nil)
	add("menu: the line is cut at a carriage return and blank space", L("\t7\t"), nil)

	// ----- A balance --------------------------------------------------------
	datedCoins := []menuCoin{
		{"DATED_A", 0, cvn("50"), 0, 4242 + 1000},
		{"DATED_B", 0, cvn("20"), 0, 4242 + 600000},
		{"DATED_C", 1, cvn("10.5"), 0, 4242 + 5000000},
	}
	add("balance: this machine's address, by Enter", L("1", ""), func(s *menuScript) {
		s.ConfigBefore = configOf(ownerAddress)
		set(&s.Local, "GET /utxos", ok(menuCoins(menuCoin{"PLAIN_A", 0, cvn("5"), 0, 0}, menuCoin{"PLAIN_B", 2, cvn("0.5"), 0, 0})))
	})
	add("balance: another address", L("1", shop), func(s *menuScript) { s.ConfigBefore = configOf(ownerAddress) })
	add("balance: another address with blank space round it", L("1", "   "+shop+"  "), nil)
	add("balance: no address typed and none for this machine", L("1", ""), nil)
	add("balance: a typed address that is words", L("1", "not an address"), nil)
	add("balance: a typed address with a hash in it", L("1", "CVN_ab#cd"), nil)
	add("balance: a typed address with a control character after a hash", L("1", "CVN_ab#c\x01d"), nil)
	add("balance: a typed address with a control character before a hash", L("1", "CVN_a\x01b#cd"), nil)
	add("balance: a typed address with a tab in it", L("1", "CVN_a\tb"), nil)
	add("balance: a typed address with a tab and a bad escape after a hash", L("1", "CVN_ab#c\td%zz"), nil)
	add("balance: a typed address with a bad escape in it", L("1", "CVN_ab%zz"), nil)
	add("balance: a typed address with an escape in it", L("1", "CVN_ab%41c"), nil)
	add("balance: a typed address with a plus and an ampersand", L("1", "CVN_a+b&c=d"), nil)
	add("balance: a typed address with letters outside ASCII", L("1", "CVN_"+string(rune(0xe9))+string(rune(0xe8))), nil)
	add("balance: a typed address with a quote and angle brackets", L("1", "CVN_\"<x>"), nil)
	add("balance: a typed address of 300 characters", L("1", "CVN_"+strings.Repeat("a", 296)), nil)
	add("balance: no node answers", L("1", shop), func(s *menuScript) { s.Local.Down, s.Fallback.Down = true, true })
	add("balance: the first node cannot be reached, the second answers", L("1", shop), func(s *menuScript) {
		s.Local.Down = true
		healthyFallback(s)
		set(&s.Fallback, "GET /audit", ok(`{"balance": 3.25}`))
		set(&s.Fallback, "GET /utxos", ok(menuCoins(menuCoin{"FB_A", 0, cvn("3.25"), 0, 0})))
	})
	add("balance: the first node refuses the balance, the second gives it", L("1", shop), func(s *menuScript) {
		set(&s.Local, "GET /audit", with(500, `{"balance": 99}`))
		healthyFallback(s)
		set(&s.Fallback, "GET /audit", ok(`{"balance": 8}`))
	})
	add("balance: the balance is nonsense", L("1", shop), func(s *menuScript) { set(&s.Local, "GET /audit", ok(`not json`)) })
	add("balance: the answer has no balance", L("1", shop), func(s *menuScript) { set(&s.Local, "GET /audit", ok(`{}`)) })
	add("balance: the balance is a text", L("1", shop), func(s *menuScript) { set(&s.Local, "GET /audit", ok(`{"balance": "7"}`)) })
	add("balance: the answer is a list", L("1", shop), func(s *menuScript) { set(&s.Local, "GET /audit", ok(`[1, 2]`)) })
	add("balance: the node refuses with a status", L("1", shop), func(s *menuScript) { set(&s.Local, "GET /audit", with(403, `{"balance": 5}`)) })
	add("balance: the node answers with a redirect status", L("1", shop), func(s *menuScript) { set(&s.Local, "GET /audit", with(204, ``)) })
	{
		bodies := []string{"0", "1e-8", "0.1", "1234567.89", "21000000000", "1e21", "123456789012345678", "-3.5", "1e-7", "100", "1e20", "0.30000000000000004", "5e-324", "1.7976931348623157e308", "12345678.9", "100000", "1000000", "1e6", "123456.7", "0.00001", "0.0001", "0.000099", "16777216.5"}
		var replies []menuReply
		var lines []string
		for _, body := range bodies {
			replies = append(replies, ok(`{"balance": `+body+`}`))
			lines = append(lines, "1", shop)
		}
		add("balance: balances of many sizes", lines, func(s *menuScript) { set(&s.Local, "GET /audit", replies...) })
	}
	add("balance: the coins cannot be asked for", L("1", shop), func(s *menuScript) { set(&s.Local, "GET /utxos", with(404, `not found`)) })
	add("balance: the coin list is an object", L("1", shop), func(s *menuScript) { set(&s.Local, "GET /utxos", ok(`{}`)) })
	add("balance: the coin list is null", L("1", shop), func(s *menuScript) { set(&s.Local, "GET /utxos", ok(`null`)) })
	add("balance: the coin list is empty", L("1", shop), nil)
	add("balance: the coin list is nonsense", L("1", shop), func(s *menuScript) { set(&s.Local, "GET /utxos", ok(`[{`)) })
	add("balance: the first node's coin list is nonsense, the second's is good", L("1", shop), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(`[{`))
		healthyFallback(s)
		set(&s.Fallback, "GET /utxos", ok(menuCoins(menuCoin{"FB_A", 0, cvn("1"), 0, 0})))
	})
	add("balance: coins that cannot be spent are listed", L("1", shop), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(`[{"tx_id":"BAD_A","output_index":0,"amount":-1},{"tx_id":"BAD_B","output_index":1,"amount":"x"},{"tx_id":"BAD_C","output_index":2},{"tx_id":"GOOD_D","output_index":3,"amount":250000000}]`))
	})
	add("balance: coins with large amounts add up past what can exist", L("1", shop), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(menuCoins(menuCoin{"BIG_A", 0, MaxAmountUnits, 0, 0}, menuCoin{"BIG_B", 0, MaxAmountUnits, 0, 0}, menuCoin{"BIG_C", 0, MaxAmountUnits, 0, 0})))
	})
	add("balance: more than 200 coins", L("1", shop), func(s *menuScript) { set(&s.Local, "GET /utxos", ok(menuManyCoins(250, cvn("1"), 0))) })
	add("balance: exactly 200 coins", L("1", shop), func(s *menuScript) { set(&s.Local, "GET /utxos", ok(menuManyCoins(200, cvn("1"), 0))) })
	add("balance: 201 coins", L("1", shop), func(s *menuScript) { set(&s.Local, "GET /utxos", ok(menuManyCoins(201, cvn("1"), 0))) })
	add("balance: coins with dates", L("1", shop), func(s *menuScript) { set(&s.Local, "GET /utxos", ok(menuCoins(datedCoins...))) })
	add("balance: coins with dates, a date in less than two days is soonest", L("1", shop), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(menuCoins(datedCoins[0], datedCoins[2])))
	})
	add("balance: coins with dates, none soon", L("1", shop), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(menuCoins(datedCoins[1], datedCoins[2])))
	})
	add("balance: coins with dates and the height not known", L("1", shop), func(s *menuScript) {
		set(&s.Local, "GET /block", with(500, ``))
		set(&s.Local, "GET /utxos", ok(menuCoins(datedCoins...)))
	})
	add("balance: the height is known at the menu and gone at the balance", L("1", shop), func(s *menuScript) {
		set(&s.Local, "GET /block", ok(`{"current_height": 4242}`), with(500, ``))
		set(&s.Local, "GET /utxos", ok(menuCoins(datedCoins...)))
	})
	add("balance: coins with something set aside", L("1", shop), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(menuCoins(
			menuCoin{"HELD_A", 0, cvn("10"), cvn("2"), 4242 + 300000},
			menuCoin{"HELD_B", 1, cvn("5"), cvn("1"), 4242 + 400000},
			menuCoin{"PLAIN_C", 0, cvn("30"), 0, 4242 + 900000},
		)))
	})
	add("balance: a coin set aside whole", L("1", shop), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(menuCoins(menuCoin{"WHOLE_A", 0, cvn("0.00005"), cvn("0.00005"), 4242 + 300000})))
	})
	add("balance: coins that are too small to lose a fifth have dates", L("1", shop), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(menuCoins(
			menuCoin{"SMALL_A", 0, cvn("0.00012"), 0, 4242 + 90000},
			menuCoin{"SMALL_B", 0, cvn("0.00002"), 0, 4242 + 90000},
			menuCoin{"SMALL_C", 0, cvn("40"), 0, 4242 + 90000},
		)))
	})
	renewalCoins := []menuCoin{{"REN_A", 0, cvn("10"), 0, 4242 + 2000}, {"REN_B", 1, cvn("20"), 0, 4242 + 3000}}
	noteOf := func(address string, age, fee int64, coins ...menuCoin) menuNote {
		return menuNote{Address: address, AgeSeconds: age, FeeUnits: fee, Coins: menuCoinNames(coins...)}
	}
	add("balance: a renewal sent five days ago has not gone through", L("1", ownerAddress), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(menuCoins(renewalCoins...)))
		s.NotesBefore = []menuNote{noteOf(ownerAddress, 5*day+3600, 0, renewalCoins...)}
	})
	add("balance: a renewal sent five days ago, with a fee, has not gone through", L("1", ownerAddress), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(menuCoins(renewalCoins...)))
		s.NotesBefore = []menuNote{noteOf(ownerAddress, 5*day+3600, 100000, renewalCoins...)}
	})
	add("balance: a renewal sent two days ago is not yet said to have failed", L("1", ownerAddress), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(menuCoins(renewalCoins...)))
		s.NotesBefore = []menuNote{noteOf(ownerAddress, 2*day, 0, renewalCoins...)}
	})
	add("balance: a renewal sent forty days ago is forgotten", L("1", ownerAddress), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(menuCoins(renewalCoins...)))
		s.NotesBefore = []menuNote{noteOf(ownerAddress, 40*day+3600, 0, renewalCoins...)}
	})
	add("balance: a renewal of another address is not said", L("1", ownerAddress), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(menuCoins(renewalCoins...)))
		s.NotesBefore = []menuNote{noteOf(shop, 5*day+3600, 0, renewalCoins...)}
	})
	add("balance: the coins of a renewal are gone", L("1", ownerAddress), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(menuCoins(menuCoin{"OTHER_A", 0, cvn("3"), 0, 4242 + 2000})))
		s.NotesBefore = []menuNote{noteOf(ownerAddress, 5*day+3600, 0, renewalCoins...)}
	})
	add("balance: two renewals, only some coins still there, in the east", L("1", ownerAddress), func(s *menuScript) {
		s.EastOfUTC = 10 * 3600
		set(&s.Local, "GET /utxos", ok(menuCoins(renewalCoins[1], menuCoin{"REN_C", 0, cvn("7"), 0, 4242 + 2500})))
		s.NotesBefore = []menuNote{
			noteOf(ownerAddress, 9*day+7200, 100000, renewalCoins[0], renewalCoins[1]),
			noteOf(ownerAddress, 4*day+7200, 300000, menuCoin{"REN_C", 0, 0, 0, 0}),
		}
	})
	add("balance: a renewal sent late in the day, in the west", L("1", ownerAddress), func(s *menuScript) {
		s.EastOfUTC = -11 * 3600
		set(&s.Local, "GET /utxos", ok(menuCoins(renewalCoins...)))
		s.NotesBefore = []menuNote{noteOf(ownerAddress, 12*day+5*3600+1800, 0, renewalCoins...)}
	})
	add("balance: a renewal of a coin that has no date is not said", L("1", ownerAddress), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(menuCoins(menuCoin{"REN_A", 0, cvn("10"), 0, 0})))
		s.NotesBefore = []menuNote{noteOf(ownerAddress, 5*day+3600, 0, menuCoin{"REN_A", 0, 0, 0, 0})}
	})
	add("balance: the record of renewals is damaged", L("1", ownerAddress), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(menuCoins(renewalCoins...)))
		s.RenewalsRawBefore = menuTextOf("this is not a record")
	})
	add("balance: the record of renewals is an empty file", L("1", ownerAddress), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(menuCoins(renewalCoins...)))
		s.RenewalsRawBefore = menuTextOf("")
	})
	add("balance: the record of renewals is the word null", L("1", ownerAddress), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(menuCoins(renewalCoins...)))
		s.RenewalsRawBefore = menuTextOf("null")
	})
	add("balance: the coin list holds a null", L("1", shop), func(s *menuScript) { set(&s.Local, "GET /utxos", ok(`[null]`)) })
	add("balance: the coin list holds a null beside a coin", L("1", shop), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(`[null,{"tx_id":"NUL_A","output_index":0,"amount":250000000}]`))
	})

	// ----- Sending ----------------------------------------------------------
	fifty := menuCoin{"SEND_A", 0, cvn("50"), 0, 0}
	withCoins := func(coins ...menuCoin) func(s *menuScript) {
		return func(s *menuScript) { set(&s.Local, "GET /utxos", ok(menuCoins(coins...))) }
	}
	// send is the lines typed for sending: the recipient, the amount, the
	// fee, the key and the rest, as many as the script gets to.
	send := func(lines ...string) []string { return append([]string{"2"}, lines...) }
	add("send: plain, accepted with 201", send(shop, "10", "", ownerKey, "", "y"), withCoins(fifty))
	add("send: plain, accepted with 200", send(shop, "10", "", ownerKey, "", "y"), func(s *menuScript) {
		withCoins(fifty)(s)
		set(&s.Local, "POST /transaction", with(200, ``))
	})
	add("send: plain, with a fee", send(shop, "10", "0.01", ownerKey, "", "y"), withCoins(fifty))
	add("send: the amount is spent in full, nothing comes back but a fee", send(shop, "50", "", ownerKey, "", "y"), withCoins(fifty))
	add("send: change under the smallest coin goes to the fee", send(shop, "49.99995", "", ownerKey, "", "y"), withCoins(fifty))
	add("send: the recipient has blank space round it", send("  "+shop+"\t", "1", "", ownerKey, "", "y"), withCoins(fifty))
	add("send: to the sender's own address", send(ownerAddress, "1", "", ownerKey, "", "y"), withCoins(fifty))
	add("send: several coins are spent", send(shop, "70", "", ownerKey, "", "y"), withCoins(
		menuCoin{"SEND_A", 0, cvn("50"), 0, 0}, menuCoin{"SEND_B", 0, cvn("30"), 0, 0}, menuCoin{"SEND_C", 1, cvn("5"), 0, 0}))
	add("send: coins listed smallest first", send(shop, "70", "", ownerKey, "", "y"), withCoins(
		menuCoin{"SEND_C", 1, cvn("5"), 0, 0}, menuCoin{"SEND_B", 0, cvn("30"), 0, 0}, menuCoin{"SEND_A", 0, cvn("50"), 0, 0}))
	add("send: coins with dates are spent as any", send(shop, "10", "", ownerKey, "", "y"), withCoins(datedCoins...))
	add("send: with 200 coins of one CVN, 150 are spent", send(shop, "150", "", ownerKey, "", "y"), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(menuManyCoins(200, cvn("1"), 0)))
	})
	add("send: more than 200 coins are needed", send(shop, "250", "", ownerKey, "", "y"), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(menuManyCoins(250, cvn("1"), 0)))
	})
	add("send: exactly 200 coins are needed", send(shop, "200", "", ownerKey, "", "y"), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(menuManyCoins(250, cvn("1"), 0)))
	})
	add("send: recipients that are not addresses", cat(
		send("nobody"), send(""), send("   "), send(strings.ToUpper(shop)), send(shop[:len(shop)-1]), send(shop+"0"),
		send(shop[:len(shop)-1]+answerOtherDigit(shop[len(shop)-1])), send("CVN_"), send(shop+" "+shop)), nil)
	add("send: amounts that are refused", cat(
		send(shop, "0"), send(shop, "abc"), send(shop, "-1"), send(shop, ""), send(shop, "1e5"), send(shop, "0.000000001"),
		send(shop, "99999999999999"), send(shop, "1.5.5"), send(shop, "1,5"), send(shop, "."), send(shop, "0.0"), send(shop, "+5"),
		send(shop, "0x10"), send(shop, "2100000000.00000001"), send(shop, "1 000")), nil)
	add("send: fees that are refused", cat(
		send(shop, "5", "abc"), send(shop, "5", "-1"), send(shop, "5", "1e3"), send(shop, "5", "0.000000001"),
		send(shop, "5", "1,5"), send(shop, "5", "99999999999999"), send(shop, "5", "0x1")), nil)
	add("send: a fee of nought is a fee", send(shop, "5", "0", ownerKey, "", "y"), withCoins(fifty))
	add("send: a fee typed with blank space is read", send(shop, "5", "  0.5  ", ownerKey, "", "y"), withCoins(fifty))
	add("send: the amount is the smallest there is", send(shop, "0.00000001", "", ownerKey, "", "y"), withCoins(fifty))
	add("send: the fee is a point alone", send(shop, "5", ".", "zzz"), func(s *menuScript) {
		s.PointAlone = &menuPointAlone{Kind: "send_fee", Line: 3}
	})
	add("send: the amount is a point alone", send(shop, "."), nil)
	add("send: the key is the 24 words", send(shop, "10", "", ownerWords, "", "y"), withCoins(fifty))
	add("send: the key is the words with capitals and blank space", send(shop, "10", "", "  "+strings.ToUpper(ownerWords)+"  ", "", "y"), withCoins(fifty))
	add("send: the key is typed in capitals", send(shop, "10", "", strings.ToUpper(ownerKey), "", "y"), withCoins(fifty))
	add("send: the key of another owner", send(shop, "10", "", other.PrivateKey, "", "y"), withCoins(fifty))
	add("send: the key is the saved key's password", send(shop, "10", "", passwordOne, "", "y"), func(s *menuScript) {
		withCoins(fifty)(s)
		s.KeyBefore = &savedOwner
	})
	add("send: the saved key's password has a byte that is no UTF-8", send(shop, "10", "", oddPassword, "", "y"), func(s *menuScript) {
		withCoins(fifty)(s)
		s.KeyBefore = &savedOdd
	})
	add("send: a password that differs from the saved key's only in a byte that is no UTF-8", send(shop, "10", "", otherOddPassword), func(s *menuScript) {
		s.KeyBefore = &savedOdd
	})
	add("send: the key typed is bytes that are no UTF-8", cat(send(shop, "10", "", "\xe9\xe8"), send(shop, "10", "", "caf\xe9 au lait")), nil)
	add("send: the key is typed while a key is saved", send(shop, "10", "", ownerKey, "", "y"), func(s *menuScript) {
		withCoins(fifty)(s)
		s.KeyBefore = &savedOther
	})
	add("send: the words are typed while a key is saved", send(shop, "10", "", ownerWords, "", "y"), func(s *menuScript) {
		withCoins(fifty)(s)
		s.KeyBefore = &savedOther
	})
	add("send: the saved key's password is wrong, or a short key is typed", cat(
		send(shop, "10", "", "wrong password"), send(shop, "10", "", passwordTwo), send(shop, "10", "", "19841207"),
		send(shop, "10", "", ownerKey[:50]), send(shop, "10", "", "abcdef0123456789")), func(s *menuScript) { s.KeyBefore = &savedOwner })
	add("send: a key of 56 characters is a key while one is saved", send(shop, "10", "", strings.Repeat("a", 56), "", "y"), func(s *menuScript) {
		s.KeyBefore = &savedOwner
	})
	add("send: the saved key file is not one", send(shop, "10", "", ownerKey, "", "y"), func(s *menuScript) {
		withCoins(fifty)(s)
		s.KeyBefore = menuTextOf(`{"about":"x","address":"` + ownerAddress + `","method":"other","rounds":10,"salt":"00","nonce":"00","locked_key":"00"}`)
	})
	add("send: the saved key file asks for no rounds", send(shop, "10", "", passwordOne), func(s *menuScript) {
		s.KeyBefore = menuTextOf(`{"about":"x","address":"` + ownerAddress + `","method":"pbkdf2-sha256, aes-256-gcm","rounds":0,"salt":"00","nonce":"00","locked_key":"00"}`)
	})
	add("send: the saved key file is damaged", send(shop, "10", "", passwordOne), func(s *menuScript) {
		s.KeyBefore = menuTextOf(`{"about":"x","address":"` + ownerAddress + `","method":"pbkdf2-sha256, aes-256-gcm","rounds":10,"salt":"zz","nonce":"00","locked_key":"00"}`)
	})
	add("send: keys that are no keys", cat(
		send(shop, "10", "", ""), send(shop, "10", "", "zzz"), send(shop, "10", "", "0"), send(shop, "10", "", "00"),
		send(shop, "10", "", strings.Repeat("1", 65)), send(shop, "10", "", wrongWords), send(shop, "10", "", shortWords),
		send(shop, "10", "", ownerWords+" extra"), send(shop, "10", "", "two words"), send(shop, "10", "", "g"+ownerKey[1:]),
		send(shop, "10", "", ownerKey+" "+ownerKey)), nil)
	add("send: short and long hex keys", cat(
		send(shop, "10", "", "1", "", "y"), send(shop, "10", "", "abc", "", "y"), send(shop, "10", "", "00ff", "", "y"),
		send(shop, "10", "", strings.Repeat("f", 64), "", "y"), send(shop, "10", "", strings.Repeat("0", 63)+"1", "", "y")), nil)
	add("send: a gift by amount", send(shop, "10", "", ownerKey, church, "1", "y"), withCoins(fifty))
	add("send: a gift by share", send(shop, "10", "0.01", ownerKey, church, "10%", "y"), withCoins(fifty))
	add("send: a gift of a share that rounds down", send(shop, "10.00000001", "", ownerKey, church, "33.33%", "y"), withCoins(fifty))
	add("send: a gift, accepted with 200", send(shop, "10", "", ownerKey, church, "1", "y"), func(s *menuScript) {
		withCoins(fifty)(s)
		set(&s.Local, "POST /transaction", with(200, `{}`))
	})
	add("send: a gift with blank space round the address and the amount", send(shop, "10", "", ownerKey, "  "+church+" ", "  1 ", "y"), withCoins(fifty))
	add("send: a gift of the smallest amount", send(shop, "10", "", ownerKey, church, "0.0001", "y"), withCoins(fifty))
	add("send: a gift that leaves change under the smallest coin", send(shop, "49.9998", "", ownerKey, church, "0.00015", "y"), withCoins(fifty))
	add("send: a gift to the sender", cat(send(shop, "10", "", ownerKey, ownerAddress), send(shop, "10", "", ownerKey, "  "+ownerAddress+" ")), nil)
	add("send: a gift to the recipient", send(shop, "10", "", ownerKey, shop, "1", "y"), withCoins(fifty))
	add("send: a gift to something that is not an address", cat(
		send(shop, "10", "", ownerKey, "nobody"), send(shop, "10", "", ownerKey, ownerKey), send(shop, "10", "", ownerKey, strings.ToUpper(church)),
		send(shop, "10", "", ownerKey, church[:len(church)-1]), send(shop, "10", "", ownerKey, "SUCCESS")), nil)
	add("send: gifts that are refused", cat(
		send(shop, "10", "", ownerKey, church, ""), send(shop, "10", "", ownerKey, church, "abc"), send(shop, "10", "", ownerKey, church, "0.00001"),
		send(shop, "10", "", ownerKey, church, "200%"), send(shop, "10", "", ownerKey, church, "0%"), send(shop, "10", "", ownerKey, church, "-1"),
		send(shop, "10", "", ownerKey, church, "1e3"), send(shop, "10", "", ownerKey, church, "0.001%"), send(shop, "10", "", ownerKey, church, "%"),
		send(shop, "10", "", ownerKey, church, "99999999999"), send(shop, "10", "", ownerKey, church, "100%"), send(shop, "10", "", ownerKey, church, "0.00009999")), nil)
	add("send: a gift typed as a point alone", send(shop, "10", "", ownerKey, church, ".", "n"), func(s *menuScript) {
		s.PointAlone = &menuPointAlone{Kind: "gift_text", Line: 6}
	})
	add("send: a gift that the coins cannot pay", send(shop, "45", "", ownerKey, church, "10", "y"), withCoins(fifty))
	add("send: saying no", cat(
		send(shop, "10", "", ownerKey, "", "n"), send(shop, "10", "", ownerKey, "", ""), send(shop, "10", "", ownerKey, "", "ok"),
		send(shop, "10", "", ownerKey, church, "1", "no"), send(shop, "10", "", ownerKey, church, "1", "yess"), send(shop, "10", "", ownerKey, "", "y es")), withCoins(fifty))
	add("send: saying yes in capitals", send(shop, "10", "", ownerKey, "", "YES"), withCoins(fifty))
	add("send: saying Y", send(shop, "10", "", ownerKey, "", "Y"), withCoins(fifty))
	add("send: not enough coins", send(shop, "60", "", ownerKey, "", "y"), withCoins(fifty))
	add("send: one unit too much for the coins", send(shop, "49.99999999", "0.00000002", ownerKey, "", "y"), withCoins(fifty))
	add("send: no coins at all", send(shop, "10", "", ownerKey, "", "y"), nil)
	add("send: coins that cannot be spent are all there are", send(shop, "10", "", ownerKey, "", "y"), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(`[{"tx_id":"BAD_A","output_index":0,"amount":-1},{"tx_id":"BAD_B","output_index":1,"amount":0}]`))
	})
	add("send: the node refuses with a message", send(shop, "10", "", ownerKey, "", "y"), func(s *menuScript) {
		withCoins(fifty)(s)
		set(&s.Local, "POST /transaction", with(400, `{"error":"the transfer is too old"}`))
	})
	add("send: the node refuses with only a status", send(shop, "10", "", ownerKey, "", "y"), func(s *menuScript) {
		withCoins(fifty)(s)
		set(&s.Local, "POST /transaction", with(503, `try later`))
	})
	add("send: the node refuses with an empty message", send(shop, "10", "", ownerKey, "", "y"), func(s *menuScript) {
		withCoins(fifty)(s)
		set(&s.Local, "POST /transaction", with(422, `{"error":""}`))
	})
	add("send: the node refuses with a message that is no text", send(shop, "10", "", ownerKey, "", "y"), func(s *menuScript) {
		withCoins(fifty)(s)
		set(&s.Local, "POST /transaction", with(422, `{"error":5}`))
	})
	add("send: the node refuses with a message and another field that is no text", send(shop, "10", "", ownerKey, "", "y"), func(s *menuScript) {
		withCoins(fifty)(s)
		set(&s.Local, "POST /transaction", with(422, `{"error":"bad","code":5}`))
	})
	add("send: the node refuses with a list", send(shop, "10", "", ownerKey, "", "y"), func(s *menuScript) {
		withCoins(fifty)(s)
		set(&s.Local, "POST /transaction", with(422, `["error"]`))
	})
	add("send: the node refuses with a long message", send(shop, "10", "", ownerKey, "", "y"), func(s *menuScript) {
		withCoins(fifty)(s)
		set(&s.Local, "POST /transaction", with(400, `{"error":"`+strings.Repeat("x", 100)+`"}`))
	})
	add("send: the node refuses with a message whose end is cut off", send(shop, "10", "", ownerKey, "", "y"), func(s *menuScript) {
		withCoins(fifty)(s)
		set(&s.Local, "POST /transaction", with(400, `{"error":"`+strings.Repeat("y", 2100)+`"}`))
	})
	add("send: the node refuses with a message just inside what is read", send(shop, "10", "", ownerKey, "", "y"), func(s *menuScript) {
		withCoins(fifty)(s)
		body := `{"error":"` + strings.Repeat("z", 2048-len(`{"error":""}`)) + `"}`
		set(&s.Local, "POST /transaction", with(400, body))
	})
	add("send: the node refuses with a message one byte too long to be read", send(shop, "10", "", ownerKey, "", "y"), func(s *menuScript) {
		withCoins(fifty)(s)
		body := `{"error":"` + strings.Repeat("z", 2049-len(`{"error":""}`)) + `"}`
		set(&s.Local, "POST /transaction", with(400, body))
	})
	add("send: the node answers 202, which is a refusal", send(shop, "10", "", ownerKey, "", "y"), func(s *menuScript) {
		withCoins(fifty)(s)
		set(&s.Local, "POST /transaction", with(202, `{"status":"maybe"}`))
	})
	add("send: the node cannot be reached when the transfer is handed in", send(shop, "10", "", ownerKey, "", "y"), func(s *menuScript) {
		withCoins(fifty)(s)
		set(&s.Local, "POST /transaction", menuReply{HangUp: true})
	})
	add("send: no node can say what coins there are", send(shop, "10", "", ownerKey, "", "y"), func(s *menuScript) { s.Local.Down = true })
	add("send: the coins are asked of the second node when the first refuses", send(shop, "10", "", ownerKey, "", "y"), func(s *menuScript) {
		set(&s.Local, "GET /utxos", with(500, `error`))
		healthyFallback(s)
		set(&s.Fallback, "GET /utxos", ok(menuCoins(fifty)))
	})
	add("send: the coins are asked of the second node when the first is down, and the transfer goes there", send(shop, "10", "", ownerKey, "", "y"), func(s *menuScript) {
		s.Local.Down = true
		healthyFallback(s)
		set(&s.Fallback, "GET /utxos", ok(menuCoins(fifty)))
		set(&s.Fallback, "POST /transaction", with(200, ``))
	})
	add("send: the first node gives coins and refuses the transfer, the second is not asked", send(shop, "10", "", ownerKey, "", "y"), func(s *menuScript) {
		withCoins(fifty)(s)
		set(&s.Local, "POST /transaction", with(400, `{"error":"no"}`))
		healthyFallback(s)
	})
	add("send: the coin list is not the first node's to give", send(shop, "10", "", ownerKey, "", "y"), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(`{"not":"a list"}`))
		healthyFallback(s)
		set(&s.Fallback, "GET /utxos", ok(menuCoins(fifty)))
	})
	add("send: the coins of the sender are asked for by the sender's address", send(shop, "10", "", ownerKey, "", "y"), func(s *menuScript) {
		set(&s.Local, "GET /utxos?address="+ownerAddress, ok(menuCoins(fifty)))
		set(&s.Local, "GET /utxos", ok(`[]`))
	})
	add("send: the amount is read from words after blank space is cut", send(shop, "\t7.5\t", "", ownerKey, "", "y"), withCoins(fifty))

	// ----- Combining --------------------------------------------------------
	combine := func(key string, rest ...string) []string { return append([]string{"3", key}, rest...) }
	three := []menuCoin{{"CMB_A", 0, cvn("5"), 0, 0}, {"CMB_B", 0, cvn("3"), 0, 0}, {"CMB_C", 1, cvn("1"), 0, 0}}
	add("combine: one coin, nothing to combine", combine(ownerKey), withCoins(menuCoin{"CMB_A", 0, cvn("5"), 0, 0}))
	add("combine: no coins, nothing to combine", combine(ownerKey), nil)
	add("combine: only coins that cannot be spent", combine(ownerKey), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(`[{"tx_id":"BAD_A","output_index":0,"amount":-1},{"tx_id":"BAD_B","output_index":1,"amount":-1}]`))
	})
	add("combine: three coins", combine(ownerKey, "", "y"), withCoins(three...))
	add("combine: three coins with a fee", combine(ownerKey, "0.001", "y"), withCoins(three...))
	add("combine: three coins and the fee is nought", combine(ownerKey, "0", "y"), withCoins(three...))
	add("combine: three coins, accepted with 200", combine(ownerKey, "", "y"), func(s *menuScript) {
		withCoins(three...)(s)
		set(&s.Local, "POST /transaction", with(200, ``))
	})
	add("combine: coins with dates", combine(ownerKey, "", "y"), withCoins(datedCoins...))
	add("combine: coins with something set aside", combine(ownerKey, "", "y"), withCoins(
		menuCoin{"HELD_A", 0, cvn("10"), cvn("2"), 4242 + 300000}, menuCoin{"HELD_B", 1, cvn("5"), cvn("1"), 4242 + 400000}))
	add("combine: 450 coins make three transfers", combine(ownerKey, "0.01", "y"), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(menuManyCoins(450, cvn("1"), 0)))
	})
	add("combine: 200 coins make one transfer", combine(ownerKey, "", "y"), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(menuManyCoins(200, cvn("1"), 0)))
	})
	add("combine: 201 coins make two transfers and the last coin is left alone", combine(ownerKey, "", "y"), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(menuManyCoins(201, cvn("1"), 0)))
	})
	add("combine: 202 coins make two transfers", combine(ownerKey, "", "y"), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(menuManyCoins(202, cvn("1"), 0)))
	})
	add("combine: saying no", cat(combine(ownerKey, "", "n"), combine(ownerKey, "", ""), combine(ownerKey, "0.5", "ok"), combine(ownerKey, "", "no")), withCoins(three...))
	add("combine: saying yes in capitals", combine(ownerKey, "", "Yes"), withCoins(three...))
	add("combine: a fee that is refused", cat(
		combine(ownerKey, "abc"), combine(ownerKey, "-1"), combine(ownerKey, "1e3"), combine(ownerKey, "0.000000001"), combine(ownerKey, "1,5")), withCoins(three...))
	add("combine: keys that are no keys", cat(combine(""), combine("zzz"), combine(wrongWords), combine("0")), withCoins(three...))
	add("combine: the key is the words", combine(ownerWords, "", "y"), withCoins(three...))
	add("combine: the key is the saved key's password", combine(passwordOne, "", "y"), func(s *menuScript) {
		withCoins(three...)(s)
		s.KeyBefore = &savedOwner
	})
	add("combine: the node refuses the second of three transfers", combine(ownerKey, "", "y"), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(menuManyCoins(450, cvn("1"), 0)))
		set(&s.Local, "POST /transaction", with(201, ``), with(400, `{"error":"too busy"}`))
	})
	add("combine: the node refuses the first transfer", combine(ownerKey, "", "y"), func(s *menuScript) {
		withCoins(three...)(s)
		set(&s.Local, "POST /transaction", with(500, `down for a moment`))
	})
	add("combine: the node cannot be reached for the transfer", combine(ownerKey, "", "y"), func(s *menuScript) {
		withCoins(three...)(s)
		set(&s.Local, "POST /transaction", menuReply{HangUp: true})
	})
	add("combine: no node can say what coins there are", combine(ownerKey, "", "y"), func(s *menuScript) { s.Local.Down = true })
	add("combine: the coins come from the second node, and the transfers go there", combine(ownerKey, "", "y"), func(s *menuScript) {
		set(&s.Local, "GET /utxos", with(500, ``))
		healthyFallback(s)
		set(&s.Fallback, "GET /utxos", ok(menuCoins(three...)))
	})

	// ----- Renewing ---------------------------------------------------------
	renew := func(key string, rest ...string) []string { return append([]string{"4", key}, rest...) }
	add("renew: no coin has a date", renew(ownerKey), withCoins(three...))
	add("renew: no coins at all", renew(ownerKey), nil)
	add("renew: coins near their date, no fee, yes", renew(ownerKey, "", "y"), withCoins(
		menuCoin{"REN_A", 0, cvn("10"), 0, 4242 + 100000}, menuCoin{"REN_B", 1, cvn("20"), 0, 4242 + 600000}, menuCoin{"REN_C", 0, cvn("30"), 0, 4242 + 5000000}))
	add("renew: coins near their date, accepted with 200", renew(ownerKey, "", "y"), func(s *menuScript) {
		withCoins(menuCoin{"REN_A", 0, cvn("10"), 0, 4242 + 100000})(s)
		set(&s.Local, "POST /transaction", with(200, ``))
	})
	add("renew: coins set aside are renewed, however far their date", renew(ownerKey, "", "y"), withCoins(
		menuCoin{"HELD_A", 0, cvn("10"), cvn("2"), 4242 + 5000000}, menuCoin{"HELD_B", 1, cvn("4"), cvn("1"), 4242 + 6000000}, menuCoin{"PLAIN_C", 0, cvn("30"), 0, 4242 + 5000000}))
	add("renew: coins close to their date, no fee", renew(ownerKey, "", "y"), withCoins(
		menuCoin{"URG_A", 0, cvn("10"), 0, 4242 + 1000}, menuCoin{"REN_B", 1, cvn("20"), 0, 4242 + 600000}))
	add("renew: coins close to their date, with a fee", renew(ownerKey, "0.001", "y"), withCoins(
		menuCoin{"URG_A", 0, cvn("10"), 0, 4242 + 1000}, menuCoin{"REN_B", 1, cvn("20"), 0, 4242 + 600000}))
	add("renew: a date exactly two days away", renew(ownerKey, "", "y"), withCoins(menuCoin{"URG_A", 0, cvn("10"), 0, 4242 + 3840}))
	add("renew: a date one block more than two days away", renew(ownerKey, "", "y"), withCoins(menuCoin{"URG_A", 0, cvn("10"), 0, 4242 + 3841}))
	add("renew: a date exactly a year away", renew(ownerKey, "", "y"), withCoins(menuCoin{"NEAR_A", 0, cvn("10"), 0, 4242 + 700800}))
	add("renew: a date one block more than a year away", renew(ownerKey, "n"), withCoins(menuCoin{"NEAR_A", 0, cvn("10"), 0, 4242 + 700801}))
	add("renew: a date that has passed", renew(ownerKey, "", "y"), withCoins(menuCoin{"OLD_A", 0, cvn("10"), 0, 100}))
	add("renew: a fee for each transfer", renew(ownerKey, "0.5", "y"), withCoins(menuCoin{"REN_A", 0, cvn("10"), 0, 4242 + 100000}))
	add("renew: saying no", cat(renew(ownerKey, "", "n"), renew(ownerKey, "", ""), renew(ownerKey, "0.1", "ok"), renew(ownerKey, "", "no")),
		withCoins(menuCoin{"REN_A", 0, cvn("10"), 0, 4242 + 100000}))
	add("renew: saying yes in capitals", renew(ownerKey, "", "YES"), withCoins(menuCoin{"REN_A", 0, cvn("10"), 0, 4242 + 100000}))
	add("renew: a fee that is refused", cat(renew(ownerKey, "abc"), renew(ownerKey, "-1"), renew(ownerKey, "1e3"), renew(ownerKey, "0.000000001")),
		withCoins(menuCoin{"REN_A", 0, cvn("10"), 0, 4242 + 100000}))
	add("renew: keys that are no keys", cat(renew(""), renew("zzz"), renew(wrongWords), renew("0")), withCoins(menuCoin{"REN_A", 0, cvn("10"), 0, 4242 + 100000}))
	add("renew: the key is the words", renew(ownerWords, "", "y"), withCoins(menuCoin{"REN_A", 0, cvn("10"), 0, 4242 + 100000}))
	add("renew: the key is the saved key's password", renew(passwordOne, "", "y"), func(s *menuScript) {
		withCoins(menuCoin{"REN_A", 0, cvn("10"), 0, 4242 + 100000})(s)
		s.KeyBefore = &savedOwner
	})
	far := []menuCoin{{"FAR_A", 0, cvn("10"), 0, 4242 + 2000000}, {"FAR_B", 1, cvn("20"), 0, 4242 + 3000000}}
	add("renew: nothing is within a year, and the owner says no", renew(ownerKey, "n"), withCoins(far...))
	add("renew: nothing is within a year, and the owner says nothing", renew(ownerKey, ""), withCoins(far...))
	add("renew: nothing is within a year, and the owner says yes", renew(ownerKey, "y", "", "y"), withCoins(far...))
	add("renew: nothing is within a year, yes, and a fee", renew(ownerKey, "YES", "0.002", "y"), withCoins(far...))
	add("renew: nothing is within a year, yes, then no", renew(ownerKey, "yes", "", "n"), withCoins(far...))
	add("renew: every coin is renewed, one with a date in two days", renew(ownerKey, "", "y"), withCoins(menuCoin{"URG_A", 0, cvn("10"), 0, 4242 + 1000}, far[0]))
	add("renew: the height is not known", renew(ownerKey, "", "y"), func(s *menuScript) {
		set(&s.Local, "GET /block", with(500, ``))
		withCoins(menuCoin{"REN_A", 0, cvn("10"), 0, 4242 + 100000})(s)
	})
	add("renew: the height is known at the menu and gone at the renewal", renew(ownerKey, "", "y"), func(s *menuScript) {
		set(&s.Local, "GET /block", ok(`{"current_height": 4242}`), ok(`{"current_height": 4242}`), with(500, ``))
		withCoins(menuCoin{"REN_A", 0, cvn("10"), 0, 4242 + 100000})(s)
	})
	add("renew: the height is known at the renewal and was not at the menu", renew(ownerKey, "", "y"), func(s *menuScript) {
		set(&s.Local, "GET /block", with(500, ``), ok(`{"current_height": 4242}`))
		withCoins(menuCoin{"REN_A", 0, cvn("10"), 0, 4242 + 100000})(s)
	})
	add("renew: the node refuses", renew(ownerKey, "", "y"), func(s *menuScript) {
		withCoins(menuCoin{"REN_A", 0, cvn("10"), 0, 4242 + 100000})(s)
		set(&s.Local, "POST /transaction", with(400, `{"error":"no room"}`))
	})
	add("renew: the node refuses the second transfer, and the first is noted", renew(ownerKey, "", "y"), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(menuManyCoins(450, cvn("1"), 4242+100000)))
		set(&s.Local, "POST /transaction", with(201, ``), with(500, `no`))
	})
	add("renew: the node cannot be reached for the transfer", renew(ownerKey, "", "y"), func(s *menuScript) {
		withCoins(menuCoin{"REN_A", 0, cvn("10"), 0, 4242 + 100000})(s)
		set(&s.Local, "POST /transaction", menuReply{HangUp: true})
	})
	add("renew: no node can say what coins there are", renew(ownerKey, "", "y"), func(s *menuScript) { s.Local.Down = true })
	add("renew: 450 coins make three transfers", renew(ownerKey, "", "y"), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(menuManyCoins(450, cvn("1"), 4242+100000)))
	})
	add("renew: 450 coins with a fee", renew(ownerKey, "0.01", "y"), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(menuManyCoins(450, cvn("1"), 4242+100000)))
	})
	add("renew: the renewal is noted beside notes of others", renew(ownerKey, "", "y"), func(s *menuScript) {
		withCoins(menuCoin{"REN_A", 0, cvn("10"), 0, 4242 + 100000})(s)
		s.NotesBefore = []menuNote{
			noteOf(shop, 6*day+3600, 0, menuCoin{"SHOP_A", 0, 0, 0, 0}),
			noteOf(ownerAddress, 10*day+3600, 200000, menuCoin{"REN_A", 0, 0, 0, 0}, menuCoin{"REN_Z", 0, 0, 0, 0}),
			noteOf(ownerAddress, 45*day+3600, 0, menuCoin{"REN_OLD", 0, 0, 0, 0}),
		}
	})
	add("renew: the record there cannot be read and is set aside", renew(ownerKey, "", "y"), func(s *menuScript) {
		withCoins(menuCoin{"REN_A", 0, cvn("10"), 0, 4242 + 100000})(s)
		s.RenewalsRawBefore = menuTextOf("this is not a record")
	})
	add("renew: the record there is an empty file", renew(ownerKey, "", "y"), func(s *menuScript) {
		withCoins(menuCoin{"REN_A", 0, cvn("10"), 0, 4242 + 100000})(s)
		s.RenewalsRawBefore = menuTextOf("")
	})
	add("renew: a record that cannot be read and a set aside one is there already", renew(ownerKey, "", "y"), func(s *menuScript) {
		withCoins(menuCoin{"REN_A", 0, cvn("10"), 0, 4242 + 100000})(s)
		s.RenewalsRawBefore = menuTextOf("[1, 2")
		s.OtherBefore = map[string]string{"wallet_renewals.json.unreadable": "an older one"}
	})
	add("renew: a record with a note of no use is rewritten", renew(ownerKey, "", "y"), func(s *menuScript) {
		withCoins(menuCoin{"REN_A", 0, cvn("10"), 0, 4242 + 100000})(s)
		s.RenewalsRawBefore = menuTextOf(`[{"address":"` + shop + `","sent":0,"coins":["X_0"]},{"address":"","sent":5,"coins":["X_0"]},{"address":"` + shop + `","sent":1799000000,"fee":-1,"coins":["X_0"]},{"address":"` + shop + `","sent":1799000000,"coins":[]}]`)
	})

	// A renewal that did not go through.
	waiting := []menuCoin{{"WAIT_A", 0, cvn("10"), 0, 4242 + 2000}, {"WAIT_B", 1, cvn("20"), 0, 4242 + 90000}}
	again := func(age, fee int64) func(s *menuScript) {
		return func(s *menuScript) {
			withCoins(waiting...)(s)
			s.NotesBefore = []menuNote{noteOf(ownerAddress, age, fee, waiting...)}
		}
	}
	add("renew: sent before and not gone through, Enter, yes", renew(ownerKey, "", "y"), again(5*day+3600, 0))
	add("renew: sent before and not gone through, Enter, no", renew(ownerKey, "", "n"), again(5*day+3600, 0))
	add("renew: sent before and not gone through, Enter, nothing", renew(ownerKey, "", ""), again(5*day+3600, 0))
	add("renew: sent before and not gone through, another fee", renew(ownerKey, "0.5", "y"), again(5*day+3600, 0))
	add("renew: sent before and not gone through, another fee, no", renew(ownerKey, "0.5", "n"), again(5*day+3600, 0))
	add("renew: sent before and not gone through, a fee of nought", renew(ownerKey, "0"), again(5*day+3600, 0))
	add("renew: sent before and not gone through, a fee that is a point alone", renew(ownerKey, "."), func(s *menuScript) {
		again(5*day+3600, 0)(s)
		s.PointAlone = &menuPointAlone{Kind: "renew_again_fee", Line: 2}
	})
	add("renew: sent before and not gone through, fees that are refused", cat(renew(ownerKey, "abc"), renew(ownerKey, "-1"), renew(ownerKey, "1e3"), renew(ownerKey, "0.000000001")), again(5*day+3600, 0))
	add("renew: sent before and not gone through, n leaves it and the coins are renewed as usual", renew(ownerKey, "n", "", "y"), again(5*day+3600, 0))
	add("renew: sent before and not gone through, no leaves it and renewing stops there", renew(ownerKey, "No", "", "n"), again(5*day+3600, 0))
	add("renew: sent before and not gone through, N in capitals", renew(ownerKey, "N", "", "y"), again(5*day+3600, 0))
	add("renew: sent before and not gone through, the fee was 0.001 and is doubled", renew(ownerKey, "", "y"), again(5*day+3600, 100000))
	add("renew: sent before and not gone through, a fee of a million units is doubled", renew(ownerKey, "", "y"), again(5*day+3600, 1000000))
	add("renew: sent before and not gone through, a fee too large to double", renew(ownerKey, "", "y"), again(5*day+3600, MaxAmountUnits))
	add("renew: sent before and not gone through, a fee that doubles to just over the smallest proposal", renew(ownerKey, "", "y"), again(5*day+3600, 50001))
	add("renew: sent before and not gone through, a fee that doubles to just under it", renew(ownerKey, "", "y"), again(5*day+3600, 49999))
	add("renew: sent before and not gone through, thirty days less an hour ago", renew(ownerKey, "", "y"), again(30*day-3600, 0))
	add("renew: sent before and not gone through, three days and an hour ago", renew(ownerKey, "", "y"), again(3*day+3600, 0))
	add("renew: sent before and not gone through, in the east", renew(ownerKey, "", "y"), func(s *menuScript) {
		s.EastOfUTC = 14 * 3600
		again(7*day+3600*3, 0)(s)
	})
	add("renew: sent before, but not three days ago, and the coins are renewed as usual", renew(ownerKey, "", "y"), again(2*day+80000, 0))
	add("renew: sent before, but over thirty days ago, and the coins are renewed as usual", renew(ownerKey, "", "y"), again(31*day, 0))
	add("renew: sent before and not gone through, the node refuses", renew(ownerKey, "", "y"), func(s *menuScript) {
		again(5*day+3600, 0)(s)
		set(&s.Local, "POST /transaction", with(500, `no`))
	})
	add("renew: sent before and not gone through, the node refuses with a message", renew(ownerKey, "", "y"), func(s *menuScript) {
		again(5*day+3600, 0)(s)
		set(&s.Local, "POST /transaction", with(400, `{"error":"pool full"}`))
	})
	add("renew: sent before and not gone through, the node cannot be reached", renew(ownerKey, "", "y"), func(s *menuScript) {
		again(5*day+3600, 0)(s)
		set(&s.Local, "POST /transaction", menuReply{HangUp: true})
	})
	add("renew: sent before and not gone through, many coins make three transfers", renew(ownerKey, "", "y"), func(s *menuScript) {
		var coins []menuCoin
		for i := 0; i < 450; i++ {
			coins = append(coins, menuCoin{fmt.Sprintf("MANY_%05d", i), 0, cvn("1"), 0, 4242 + 90000})
		}
		withCoins(coins...)(s)
		s.NotesBefore = []menuNote{noteOf(ownerAddress, 5*day+3600, 0, coins...)}
	})
	add("renew: sent before and not gone through, the two notes of two sendings", renew(ownerKey, "", "y"), func(s *menuScript) {
		withCoins(waiting...)(s)
		s.NotesBefore = []menuNote{
			noteOf(ownerAddress, 9*day+3600, 0, waiting[0]),
			noteOf(ownerAddress, 4*day+3600, 100000, waiting[1]),
		}
	})
	add("renew: sent before, the same coin in two notes", renew(ownerKey, "", "y"), func(s *menuScript) {
		withCoins(waiting...)(s)
		s.NotesBefore = []menuNote{
			noteOf(ownerAddress, 9*day+3600, 0, waiting...),
			noteOf(ownerAddress, 4*day+3600, 300000, waiting[0]),
		}
	})
	add("renew: sent before, and also other coins near their date", renew(ownerKey, "", "y"), func(s *menuScript) {
		withCoins(waiting[0], menuCoin{"NEW_A", 0, cvn("3"), 0, 4242 + 5000})(s)
		s.NotesBefore = []menuNote{noteOf(ownerAddress, 5*day+3600, 0, waiting[0])}
	})
	add("renew: sent before, a coin with no amount is not offered", renew(ownerKey, "", "y"), func(s *menuScript) {
		set(&s.Local, "GET /utxos", ok(`[{"tx_id":"WAIT_A","output_index":0,"amount":-1,"sweep_at":6242}]`))
		s.NotesBefore = []menuNote{noteOf(ownerAddress, 5*day+3600, 0, waiting[0])}
	})
	add("renew: the notes of another address are not used", renew(ownerKey, "", "y"), func(s *menuScript) {
		withCoins(waiting...)(s)
		s.NotesBefore = []menuNote{noteOf(other.Address, 5*day+3600, 0, waiting...)}
	})

	// ----- Creating a wallet ------------------------------------------------
	add("create: yes, with no address yet", L("5", "y"), nil)
	add("create: no, with no address yet", L("5", "n"), nil)
	add("create: nothing typed", L("5", ""), nil)
	add("create: yes in capitals", L("5", "YES"), nil)
	add("create: y with blank space", L("5", "  y  "), nil)
	add("create: ok is not yes", L("5", "ok"), nil)
	add("create: yes, replacing an address in the file", L("5", "y"), func(s *menuScript) { s.ConfigBefore = configOf(ownerAddress) })
	add("create: no, with an address in the file", L("5", "n"), func(s *menuScript) { s.ConfigBefore = configOf(ownerAddress) })
	add("create: yes, with an address on the command line", L("5", "y"), func(s *menuScript) {
		s.Args = []string{"--miner-address", church}
		s.ConfigBefore = configOf(ownerAddress)
	})
	add("create: yes, with an address told by the status page", L("5", "y"), func(s *menuScript) {
		set(&s.Local, "GET /status", ok(`{"miner_address":"`+shop+`"}`))
	})
	add("create: yes, the file holds other settings that are texts", L("5", "y"), func(s *menuScript) {
		s.ConfigBefore = menuTextOf("{\n  \"miner\": \"xmrig\",\n  \"miner_address\": \"" + ownerAddress + "\",\n  \"pool\": \"  pool.example:3333  \",\n  \"zeta\": \"<&>\"\n}\n")
	})
	add("create: yes, the file holds settings that are not texts", L("5", "y"), func(s *menuScript) {
		s.ConfigBefore = menuTextOf("{\n  \"miner_address\": \"" + ownerAddress + "\",\n  \"threads\": 4,\n  \"static_mesh_seeds\": [\"a:1\", \"b:2\"],\n  \"fast\": true,\n  \"limit\": 1.50\n}\n")
	})
	add("create: yes, the file holds no address", L("5", "y"), func(s *menuScript) { s.ConfigBefore = menuTextOf(`{"miner": "xmrig"}`) })
	add("create: yes, the file is empty", L("5", "y"), func(s *menuScript) { s.ConfigBefore = menuTextOf("") })
	add("create: yes, the address in the file is not yet configured", L("5", "y"), func(s *menuScript) { s.ConfigBefore = configOf("CVN_UNCONFIGURED_x") })
	add("create: two new wallets, the second is saved", L("5", "n", "5", "y"), nil)
	add("create: with no node", L("5", "y"), func(s *menuScript) { s.Local.Down, s.Fallback.Down = true, true })

	// ----- The keys menu ----------------------------------------------------
	keys := func(choice string, rest ...string) []string { return append([]string{"6", choice}, rest...) }
	add("keys: nothing is saved, and anything else goes back", cat(keys("x"), keys(""), keys("e"), keys("1 "), keys("1")), nil)
	add("keys: a key is saved, and anything else goes back", keys("x"), func(s *menuScript) { s.KeyBefore = &savedOwner })
	add("keys: the file is not a saved key", keys("x"), func(s *menuScript) { s.KeyBefore = menuTextOf("hello") })
	add("keys: the file has no locked key", keys("x"), func(s *menuScript) { s.KeyBefore = menuTextOf(`{"address":"` + ownerAddress + `"}`) })
	add("keys: a, the words of a key", keys("a", ownerKey), nil)
	add("keys: a in capitals", keys("A", ownerKey), nil)
	add("keys: a, with blank space round the choice", keys("  a ", ownerKey), nil)
	add("keys: a, the words of the words", keys("a", ownerWords), nil)
	add("keys: a, the words of a key of another owner", keys("a", other.PrivateKey), nil)
	add("keys: a, the words of a short key", keys("a", "1"), nil)
	add("keys: a, the saved key's password", keys("a", passwordOne), func(s *menuScript) { s.KeyBefore = &savedOwner })
	add("keys: a, keys that are no keys", cat(keys("a", ""), keys("a", "zzz"), keys("a", wrongWords), keys("a", shortWords), keys("a", "0")), nil)
	add("keys: a, a wrong password", keys("a", "wrong password"), func(s *menuScript) { s.KeyBefore = &savedOwner })
	add("keys: b, right words", keys("b", ownerWords), nil)
	add("keys: b, right words in capitals and with blank space", keys("b", "  "+strings.ToUpper(ownerWords)+"  "), nil)
	add("keys: b, the words of another owner", keys("b", otherWords), nil)
	add("keys: b, words that do not belong together", keys("b", wrongWords), nil)
	add("keys: b, too few words", keys("b", shortWords), nil)
	add("keys: b, too many words", keys("b", ownerWords+" abandon"), nil)
	add("keys: b, no words", keys("b", ""), nil)
	add("keys: b, words that are not in the list", keys("b", strings.Repeat("zzzz ", 24)), nil)
	add("keys: b, a key where the words are asked for", keys("b", ownerKey), nil)
	add("keys: b, one word of the list in capitals and tabs between words", keys("b", strings.ReplaceAll(ownerWords, " ", "\t")), nil)
	add("keys: c, a key is saved with a password", keys("c", ownerKey, "a good password", "a good password"), func(s *menuScript) {
		s.Opens = &menuOpens{Password: "a good password", PrivateKey: ownerKey}
	})
	add("keys: c, the words are saved with a password, and the key was saved before", keys("c", ownerWords, "another pass", "another pass"), func(s *menuScript) {
		s.KeyBefore = &savedOther
		s.Opens = &menuOpens{Password: "another pass", PrivateKey: ownerKey}
	})
	add("keys: c, the saved key's password is the key to save", keys("c", passwordTwo, "third password", "third password"), func(s *menuScript) {
		s.KeyBefore = &savedOther
		s.Opens = &menuOpens{Password: "third password", PrivateKey: other.PrivateKey}
	})
	add("keys: c, the password has a byte that is no UTF-8", keys("c", ownerKey, oddPassword, oddPassword), func(s *menuScript) {
		s.Opens = &menuOpens{Password: oddPassword, PrivateKey: ownerKey}
	})
	add("keys: c, the two passwords differ only in a byte that is no UTF-8", keys("c", ownerKey, oddPassword, otherOddPassword), nil)
	add("keys: c, a password of seven bytes that are no UTF-8", keys("c", ownerKey, "\xe9\xe9\xe9\xe9\xe9\xe9\xe9", "\xe9\xe9\xe9\xe9\xe9\xe9\xe9"), nil)
	add("keys: a, the saved key's password has a byte that is no UTF-8", keys("a", oddPassword), func(s *menuScript) { s.KeyBefore = &savedOdd })
	add("keys: a, a password that differs only in a byte that is no UTF-8", keys("a", otherOddPassword), func(s *menuScript) { s.KeyBefore = &savedOdd })
	add("keys: c, the two passwords differ", keys("c", ownerKey, "a good password", "a good Password"), nil)
	add("keys: c, the password is too short", keys("c", ownerKey, "short", "short"), nil)
	add("keys: c, the password is seven characters", keys("c", ownerKey, "1234567", "1234567"), nil)
	add("keys: c, no password", keys("c", ownerKey, "", ""), nil)
	add("keys: c, a key that is no key", cat(keys("c", ""), keys("c", "zzz"), keys("c", wrongWords), keys("c", "0")), nil)
	add("keys: c, the password has blank space round it", keys("c", ownerKey, "  a good password  ", "a good password"), func(s *menuScript) {
		s.Opens = &menuOpens{Password: "a good password", PrivateKey: ownerKey}
	})
	add("keys: d, no key is saved", keys("d"), nil)
	add("keys: d, yes", keys("d", "y"), func(s *menuScript) { s.KeyBefore = &savedOwner })
	add("keys: d, no", keys("d", "n"), func(s *menuScript) { s.KeyBefore = &savedOwner })
	add("keys: d, nothing typed", keys("d", ""), func(s *menuScript) { s.KeyBefore = &savedOwner })
	add("keys: d, yes in capitals", keys("d", "YES"), func(s *menuScript) { s.KeyBefore = &savedOwner })
	add("keys: d, ok is not yes", keys("d", "ok"), func(s *menuScript) { s.KeyBefore = &savedOwner })
	add("keys: D in capitals", keys("D", "y"), func(s *menuScript) { s.KeyBefore = &savedOwner })
	add("keys: d, then the key is not saved and a send asks for a key", cat(keys("d", "y"), send(shop, "10", "", passwordOne)), func(s *menuScript) { s.KeyBefore = &savedOwner })
	return scripts
}

// ---------------------------------------------------------------------------
// The file
// ---------------------------------------------------------------------------

type menuAnswers struct {
	Now     int64         `json:"now"`
	Scripts []*menuScript `json:"scripts"`
}

func TestWriteWalletMenuAnswers(t *testing.T) {
	answerKeyDir(t)
	onNetwork(t, "devnet")
	scripts := menuScripts(t)
	names := map[string]bool{}
	for index, s := range scripts {
		if names[s.Name] {
			t.Fatalf("two scripts are called %q", s.Name)
		}
		names[s.Name] = true
		seed := uint64(index + 1)
		menuHexWhereNeeded(s)
		t.Run(s.Name, func(t *testing.T) { menuRun(t, s, seed) })
		if t.Failed() {
			t.FailNow()
		}
	}
	var requests int
	for _, s := range scripts {
		requests += len(s.Requests)
	}
	t.Logf("%d scripts, %d requests", len(scripts), requests)
	writeAnswerFile(t, "wallet_menu.json",
		"What the text wallet's menu does, script by script: what is typed, what is put in the folder beforehand, and what two stand-in nodes answer, against what the menu printed, what it asked of the nodes (in order, with the transfer it handed in, but not its signature, which differs every time), and what it left in the folder. All times are as if now were the 'now' of the file. The keys are made from fixed phrases and hold nothing.",
		menuAnswers{Now: menuNow, Scripts: scripts})
}
