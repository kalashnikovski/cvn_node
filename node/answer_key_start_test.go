//go:build answerkey

package node

// THE ANSWER KEY: THE START OF A NODE
//
// Like answer_key_test.go, this file is not part of the program and is built
// only when asked for by name. It writes down what the program makes of its
// command line, its environment and its settings file before a node is
// started (main.go, fast_miner.go, chain_params.go), what it says when the
// other machines are on another chain or do not answer (join_check.go), and
// what its window shows (dashboard.go, terminal_colors.go).
//
// For the questions that end the program, the tool starts this test program
// again, and that copy then does what the program does when started with
// the arguments it is given (TestStartRunAsTheProgram). Only cases that end
// before a node is started are run so: none opens a port or a chain file.
// A new wallet is made by some of them; its key, its words and its address
// are replaced by marks before anything is written down.
//
// To write the file:
//
//	CVN_ANSWER_KEY_DIR=FOLDER go test -tags answerkey -run 'TestWriteTheStartAnswers$' -count=1 ./node/

import (
	"bytes"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// startEscape is a JSON escape for the character with this number, written
// so that this file holds no such escape itself.
func startEscape(fourHexDigits string) string { return "\\" + "u" + fourHexDigits }

// ---------------------------------------------------------------------------
// The program, started again
// ---------------------------------------------------------------------------

const startArgsVariable = "CVN_ANSWER_START_ARGS"

// TestStartRunAsTheProgram is not a test. Started with the variable above
// set, it does what the program does with those arguments, and ends.
func TestStartRunAsTheProgram(t *testing.T) {
	raw := os.Getenv(startArgsVariable)
	if raw == "" {
		t.Skip("run by TestWriteTheStartAnswers")
	}
	var args []string
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		t.Fatal(err)
	}
	_ = os.Unsetenv(startArgsVariable)
	os.Args = append([]string{"cvn_miner"}, args...)
	Run(embed.FS{})
	os.Exit(0)
}

type startProgram struct {
	Note string            `json:"note"`
	Args []string          `json:"args"`
	Env  map[string]string `json:"env"`
	// What miner_config.json holds before, as hex; "none" for no file.
	Settings string `json:"settings_hex"`
	// What the program wrote to the screen and to its log, and its answer
	// to whoever started it.
	Screen string `json:"screen"`
	Log    string `json:"log"`
	Answer int    `json:"answer"`
	// What miner_config.json holds afterwards, as text; "none" for no file.
	SettingsAfter string `json:"settings_after"`
	// Whether keys and words were replaced by marks.
	Masked bool `json:"masked"`
}

var (
	startHexRun  = regexp.MustCompile(`[0-9a-f]{48,}`)
	startWordRow = regexp.MustCompile(`^\s+(\d+)\. [a-z]+(\s+\d+\. [a-z]+)*$`)
)

// startMasked replaces what differs from one new wallet to the next: every
// long run of hex digits (the keys, and the address after its prefix), and
// every row of recovery words.
func startMasked(text string) string {
	text = startHexRun.ReplaceAllStringFunc(text, func(run string) string {
		return fmt.Sprintf("<%d hex>", len(run))
	})
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if found := startWordRow.FindStringSubmatch(line); found != nil {
			lines[i] = "   <a row of words from " + found[1] + ">"
		}
	}
	return strings.Join(lines, "\n")
}

// startEnds reports whether a case is sure to end before a node is started.
// A case that could start one is not run.
func startEnds(c startProgram) bool {
	for _, arg := range c.Args {
		if arg == "--show-genesis" || arg == "--generate-wallet" {
			return true
		}
	}
	return strings.HasPrefix(c.Note, "ends: ")
}

func startRun(t *testing.T, c startProgram) startProgram {
	t.Helper()
	if !startEnds(c) {
		t.Fatalf("%q is not marked as ending before a node starts, so it is not run", c.Note)
	}
	folder := t.TempDir()
	settingsPath := filepath.Join(folder, "miner_config.json")
	if c.Settings != "none" {
		raw, err := hex.DecodeString(c.Settings)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(settingsPath, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rawArgs, _ := json.Marshal(c.Args)
	command := exec.Command(os.Args[0], "-test.run=TestStartRunAsTheProgram$", "-test.count=1")
	command.Dir = folder
	// Nothing of this machine's own settings reaches the copy.
	for _, pair := range os.Environ() {
		upper := strings.ToUpper(strings.SplitN(pair, "=", 2)[0])
		if strings.HasPrefix(upper, "CVN_") || upper == "NO_COLOR" {
			continue
		}
		command.Env = append(command.Env, pair)
	}
	command.Env = append(command.Env, startArgsVariable+"="+string(rawArgs))
	names := make([]string, 0, len(c.Env))
	for name := range c.Env {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		command.Env = append(command.Env, name+"="+c.Env[name])
	}
	var screen, log bytes.Buffer
	command.Stdout, command.Stderr = &screen, &log
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- command.Wait() }()
	select {
	case <-ended:
	case <-time.After(60 * time.Second):
		_ = command.Process.Kill()
		t.Fatalf("%q did not end: it would have started a node", c.Note)
	}
	c.Answer = command.ProcessState.ExitCode()
	c.Screen = strings.ReplaceAll(screen.String(), "\r\n", "\n")
	c.Log = strings.ReplaceAll(log.String(), "\r\n", "\n")
	c.SettingsAfter = "none"
	if after, err := os.ReadFile(settingsPath); err == nil {
		c.SettingsAfter = string(after)
	}
	for _, arg := range c.Args {
		if arg == "--generate-wallet" {
			c.Masked = true
		}
	}
	if c.Masked {
		c.Screen, c.SettingsAfter = startMasked(c.Screen), startMasked(c.SettingsAfter)
	}
	if c.Env == nil {
		c.Env = map[string]string{}
	}
	return c
}

// ---------------------------------------------------------------------------
// The settings file
// ---------------------------------------------------------------------------

type startSettings struct {
	Note string `json:"note"`
	// What the file holds, as hex; "none" for no file.
	Raw string `json:"raw_hex"`
	// readMinerConfig.
	Texts map[string]string `json:"texts"`
	// loadStaticMeshSeeds, on a network with no seeds of its own.
	Listed []string `json:"listed"`
	// minerConfigProblem, or "" for none.
	Problem string `json:"problem"`
	// The file after saveMinerAddress has written an address to it.
	Saved string `json:"saved"`
}

// startInFolder runs something with the folder it is started in changed to
// a new, empty one that holds the given settings file.
func startInFolder(t *testing.T, settingsHex string, run func()) {
	t.Helper()
	folder := t.TempDir()
	if settingsHex != "none" {
		raw, err := hex.DecodeString(settingsHex)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, "miner_config.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	before, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(folder); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(before) }()
	run()
}

const startAddressToSave = "CVN_00112233445566778899aabbccddeeff00112233aabbccdd"

func startSettingsCases() []startSettings {
	text := func(note, raw string) startSettings {
		return startSettings{Note: note, Raw: hex.EncodeToString([]byte(raw))}
	}
	e := startEscape
	deep := strings.Repeat("[", 10000) + strings.Repeat("]", 10000)
	tooDeep := strings.Repeat("[", 10001) + strings.Repeat("]", 10001)
	cases := []startSettings{
		{Note: "no file", Raw: "none"},
		text("an empty file", ""),
		text("blank space alone", " \n\t\r\n"),
		text("an empty object", "{}"),
		text("null", "null"),
		text("the usual file", "{\n  \"miner_address\": \"CVN_abc\",\n  \"miner\": \"xmrig\"\n}\n"),
		text("texts are trimmed", "{\"miner\": \"  builtin \\t\", \"mining\": \""+e("00a0")+"off"+e("00a0")+"\", \"x\": \""+e("2003")+"wide"+e("3000")+"\"}"),
		text("what is not a text is passed over", "{\"miner\": 5, \"mining\": true, \"a\": null, \"b\": [\"x\"], \"c\": {\"d\": \"e\"}, \"f\": \"kept\"}"),
		text("a later entry of a name replaces an earlier one", "{\"miner\": \"xmrig\", \"miner\": \"builtin\"}"),
		text("a later entry that is no text removes the earlier text", "{\"miner\": \"xmrig\", \"miner\": 7}"),
		text("names are matched as they are written", "{\"Miner\": \"xmrig\", \"MINING\": \"off\"}"),
		text("a missing comma on the third line", "{\n  \"miner_address\": \"CVN_abc\"\n  \"miner\": \"xmrig\"\n}"),
		text("a comma after the last entry", "{\n  \"miner\": \"xmrig\",\n}"),
		text("a missing closing brace", "{\"miner\": \"xmrig\""),
		text("a missing colon", "{\"miner\" \"xmrig\"}"),
		text("single quotes", "{'miner': 'xmrig'}"),
		text("a name without quotes", "{miner: \"xmrig\"}"),
		text("something after the object", "{\"miner\": \"xmrig\"} x"),
		text("a second object after the first", "{}{}"),
		text("a list at the top", "[\"xmrig\"]"),
		text("a text at the top", "\"xmrig\""),
		text("a number at the top", "12"),
		text("true at the top", "true"),
		text("a word that is not one", "{\"a\": trux}"),
		text("a word cut short", "{\"a\": nul"),
		text("false misspelt", "{\"a\": falze}"),
		text("a number too large to hold", "{\"a\": 1e999, \"miner\": \"xmrig\"}"),
		text("two numbers too large", "{\"a\": [1, -2e400], \"b\": 1e999}"),
		text("a number too small to tell from nought", "{\"a\": 1e-999, \"miner\": \"xmrig\"}"),
		text("a number with nothing after its point", "{\"a\": 1.}"),
		text("a number with nothing after its e", "{\"a\": 1e}"),
		text("a number with a sign and nothing after its e", "{\"a\": 1e+}"),
		text("a minus alone", "{\"a\": -}"),
		text("a number that begins with nought", "{\"a\": 012}"),
		text("a plus before a number", "{\"a\": +1}"),
		text("a tab inside a text", "{\"a\": \"x\ty\"}"),
		text("a line end inside a text", "{\"a\": \"x\ny\"}"),
		text("an escape that is none", "{\"a\": \"\\q\"}"),
		text("a short hex escape", "{\"a\": \"\\"+"u12\"}"),
		text("escapes", "{\"a\": \"\\\"\\\\\\/\\b\\f\\n\\r\\t"+e("00e9")+e("4e16")+"\"}"),
		text("a pair of escapes that make one character", "{\"a\": \""+e("d83d")+e("de00")+"\"}"),
		text("the first half of a pair alone", "{\"a\": \""+e("d83d")+"x\"}"),
		text("the second half of a pair alone", "{\"a\": \"x"+e("de00")+"\"}"),
		text("the first half of a pair twice", "{\"a\": \""+e("d83d")+e("d83d")+e("de00")+"\"}"),
		text("the nodes its owner listed", "{\"static_mesh_seeds\": [\"203.0.113.5:28080\", \" 203.0.113.9:28080 \"]}"),
		text("a list of nodes with other things in it", "{\"static_mesh_seeds\": [\"\", 5, null, \" \", \"a:1\"]}"),
		text("an empty list of nodes", "{\"static_mesh_seeds\": []}"),
		text("a list of nodes that is a text", "{\"static_mesh_seeds\": \"203.0.113.5:28080\"}"),
		text("a list of nodes with nothing usable", "{\"static_mesh_seeds\": [\"\", 7]}"),
		text("what a web page could misread, saved again", "{\"a\": \"<b>&\", \"z\": \""+e("2028")+"\", \"y\": \"\\b\\f"+e("0001")+"\"}"),
		text("lists nested as deep as may be", deep),
		text("lists nested one deeper", tooDeep),
		text("an object after blank lines, broken on the fifth", "\n\n\n{\n  \"a\" 1\n}"),
		text("letters of other alphabets, written as they are", "{\"a\": \"caf\xc3\xa9 \xe4\xb8\x96\xe7\x95\x8c \xf0\x9f\x98\x80\", \"b\xc3\xa9\": \"x\"}"),
		text("line ends as Windows writes them", "{\r\n  \"miner\": \"xmrig\",\r\n  \"mining\": \"off\"\r\n}\r\n"),
		text("line ends as Windows writes them, broken on the third line", "{\r\n  \"miner\": \"xmrig\"\r\n  \"mining\": \"off\"\r\n}\r\n"),
		text("an escape that is none, cut short by the end", "{\"a\": \"\\"+"ux"),
		text("the first letters of an escape, cut short by the end", "{\"a\": \"\\"+"u12"),
		text("a backslash at the very end", "{\"a\": \"x\\"),
		text("an escape with a line end in it", "{\"a\": \"\\"+"u1\n2\"}"),
		text("an escape with a backquote in it", "{\"a\": \"\\"+"u`123\"}"),
		text("an escape with a letter of another alphabet after it", "{\"a\": \"\\\xc3\xa9\"}"),
		text("an escape with a byte that is no text after it", "{\"a\": \"\\\xff\"}"),
		text("a number with a capital E", "{\"a\": 1E5, \"miner\": \"xmrig\"}"),
		text("a number with a capital E, too large", "{\"a\": -1E999}"),
		text("a number too large under a name with a tilde and a slash", "{\"a/b~c\": 1e999}"),
		text("a number too large under an empty name", "{\"\": 1e999}"),
		text("a number too large under a name that is a number", "{\"7\": 1e999}"),
		text("a number too large two objects down", "{\"a\": {\"b\": {\"c d\": 1e999}}}"),
		text("a number too large in the eleventh place of a list", "{\"a\": [0,1,2,3,4,5,6,7,8,9,1e999]}"),
		text("a number too large in a list in a list", "{\"a\": [[], [1, {\"k\": [2e999]}]]}"),
		text("a comma before anything", ",{}"),
		text("a colon before anything", "  :"),
		text("a list closed as an object", "[}"),
		text("an object closed as a list", "{]"),
		text("a comma after the last of a list", "{\"a\": [1,]}"),
		text("a list not closed", "{\"a\": [1"),
		text("a list with a value missing between commas", "{\"a\": [1,,2]}"),
		text("two values in a list with nothing between", "{\"a\": [1 2]}"),
		text("a text not closed, with a line end after it", "{\"a\": \"x\n"),
		text("only a quote", "\""),
		text("only a minus", "-"),
		text("a number at the end of everything, unfinished", "{\"a\": 1."),
		text("true in capitals", "{\"a\": True}"),
		text("an address the program saved", "{\"miner_address\": \"CVN_old\", \"address_saved_by\": \"cvn program: CVN_old\", \"miner\": \"builtin\"}"),
	}
	raw := func(note string, bytes []byte) startSettings {
		return startSettings{Note: note, Raw: hex.EncodeToString(bytes)}
	}
	cases = append(cases,
		raw("a mark at the start that some editors write", append([]byte{0xef, 0xbb, 0xbf}, []byte("{\"miner\": \"xmrig\"}")...)),
		raw("bytes that are no text, in a text", []byte("{\"a\": \"x\xff\xfey\xe2\x82z\xc3\"}")),
		raw("a byte that is no text where a value belongs", []byte("{\"a\": \x80}")),
		raw("a byte above the letters where a value belongs", []byte("{\"a\": \x7f}")),
		raw("a byte for a space that does not break where a value belongs", []byte("{\"a\": \xa0}")),
		raw("a byte for a letter with a mark where a value belongs", []byte("{\"a\": \xe9}")),
		raw("the hyphen that is not shown where a value belongs", []byte("{\"a\": \xad}")),
		raw("a nought byte", []byte("{\"a\": \x00}")),
		raw("a bell", []byte("{\"a\": \x07}")),
		raw("a quote where a comma belongs", []byte("{\"a\": 1 \"b\": 2}")),
		raw("an apostrophe after a value", []byte("{\"a\": 1'}")),
		raw("a backslash after a value", []byte("{\"a\": 1\\}")),
	)
	return cases
}

func startSettingsAnswers(t *testing.T) []startSettings {
	saved := Params
	defer func() { Params = saved; applyParams() }()
	if err := SelectNetwork("devnet"); err != nil {
		t.Fatal(err)
	}
	cases := startSettingsCases()
	for i := range cases {
		c := &cases[i]
		startInFolder(t, c.Raw, func() {
			c.Texts = readMinerConfig()
			c.Listed = loadStaticMeshSeeds()
			if c.Listed == nil {
				c.Listed = []string{}
			}
			c.Problem = answerError(minerConfigProblem())
			if err := saveMinerAddress(startAddressToSave); err != nil {
				c.Saved = "error: " + err.Error()
				return
			}
			after, err := os.ReadFile("miner_config.json")
			if err != nil {
				t.Fatal(err)
			}
			c.Saved = string(after)
		})
	}
	return cases
}

// ---------------------------------------------------------------------------
// The owner's choices
// ---------------------------------------------------------------------------

type startChoice struct {
	Note     string            `json:"note"`
	Args     []string          `json:"args"`
	Env      map[string]string `json:"env"`
	Settings string            `json:"settings_hex"`

	Network        string   `json:"network_asked"`
	Seeds          []string `json:"seeds"`
	SeedsUnread    []string `json:"seeds_unreadable"`
	NoMining       bool     `json:"mining_switched_off"`
	Miner          string   `json:"miner"`
	MinerError     string   `json:"miner_error"`
	MinerUnpacked  string   `json:"miner_with_one_unpacked"`
	Address        string   `json:"address"`
	AddressError   string   `json:"address_error"`
	AddressSaid    string   `json:"address_said"`
	Pool           string   `json:"pool"`
	PoolOn         bool     `json:"pool_on"`
	PoolError      string   `json:"pool_error"`
	PoolMineBy     string   `json:"pool_mine_asked_by"`
	PoolMineBlank  bool     `json:"pool_mine_given_blank"`
	PrivateMiner   string   `json:"private_as_a_miner"`
	PrivateServing string   `json:"private_as_a_seed"`
	Backups        string   `json:"backups"`
	Connect        string   `json:"connect"`
}

func startCaptured(t *testing.T, run func()) string {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stdout
	os.Stdout = writer
	gathered := make(chan string)
	go func() {
		all, _ := io.ReadAll(reader)
		gathered <- string(all)
	}()
	run()
	os.Stdout = saved
	_ = writer.Close()
	text := <-gathered
	_ = reader.Close()
	return strings.ReplaceAll(text, "\r\n", "\n")
}

func startChoiceCases() []startChoice {
	settings := func(text string) string { return hex.EncodeToString([]byte(text)) }
	good := answerKeyFor("start: a miner").Address
	older := good[:len(good)-addressSumDigits]
	wrongSum := good[:len(good)-1] + answerOtherDigit(good[len(good)-1])
	cases := []startChoice{
		{Note: "nothing given"},
		{Note: "a network named", Args: []string{"--network", "devnet"}},
		{Note: "a network named with an equals sign", Args: []string{"--network=devnet", "--network", "other"}},
		{Note: "the first network named counts", Args: []string{"--network", "one", "--network=two"}},
		{Note: "--network as the last word", Args: []string{"--network"}, Env: map[string]string{"CVN_NETWORK": "fromenv"}},
		{Note: "a network in the environment", Env: map[string]string{"CVN_NETWORK": " Devnet "}},
		{Note: "seeds given", Args: []string{"--seeds", "203.0.113.5, 203.0.113.9 ,,seed.example"}},
		{Note: "seeds that cannot be read", Args: []string{"--seeds", "203.0.113.5:28080,http://x,a b,user@host,ok.example," + strings.Repeat("a", 254) + "," + strings.Repeat("b", 253)}},
		{Note: "seeds in the environment", Env: map[string]string{"CVN_SEEDS": "10.1.1.1,10.1.1.2"}},
		{Note: "seeds given twice: the last counts", Args: []string{"--seeds=1.1.1.1", "--seeds", "2.2.2.2"}, Env: map[string]string{"CVN_SEEDS": "3.3.3.3"}},
		{Note: "--no-mining", Args: []string{"--no-mining"}},
		{Note: "mining off in the environment", Env: map[string]string{"CVN_NO_MINING": "0"}},
		{Note: "mining off in the settings file", Settings: settings(`{"mining": "OFF"}`)},
		{Note: "mining none in the settings file", Settings: settings(`{"mining": " None "}`)},
		{Note: "mining no", Settings: settings(`{"mining": "no"}`)},
		{Note: "mining false", Settings: settings(`{"mining": "False"}`)},
		{Note: "mining on in the settings file", Settings: settings(`{"mining": "on"}`)},
		{Note: "mining set to something else", Settings: settings(`{"mining": "0"}`)},
		{Note: "the built-in miner asked for", Args: []string{"--miner", "builtin"}},
		{Note: "the built-in miner under its other names", Args: []string{"--miner=Built-In"}},
		{Note: "cvn is the built-in miner", Args: []string{"--miner", "CVN"}},
		{Note: "the fast miner asked for", Args: []string{"--miner", "xmrig"}},
		{Note: "the fast miner under its other names", Args: []string{"--miner", "XMRig-CVN"}},
		{Note: "fast is the fast miner", Env: map[string]string{"CVN_MINER": " fast "}},
		{Note: "the miner in the settings file", Settings: settings(`{"miner": "x-m-r-i-g"}`)},
		{Note: "a miner that is none", Args: []string{"--miner", "turbo"}},
		{Note: "a miner that is none, in the environment", Env: map[string]string{"CVN_MINER": "gpu miner"}},
		{Note: "a miner that is none, in the settings file", Settings: settings(`{"miner": "as\tic"}`)},
		{Note: "the command line comes before the environment", Args: []string{"--miner", "builtin"}, Env: map[string]string{"CVN_MINER": "nonsense"}, Settings: settings(`{"miner": "nonsense too"}`)},
		{Note: "an address on the command line", Args: []string{"--miner-address", good}},
		{Note: "an address in the environment", Args: []string{"--miner-address", "ignored"}, Env: map[string]string{"CVN_MINER_ADDRESS": " " + good + " "}},
		{Note: "an address in the settings file", Settings: settings(`{"miner_address": "` + good + `"}`)},
		{Note: "an address not configured", Settings: settings(`{"miner_address": "CVN_UNCONFIGURED"}`)},
		{Note: "an address that is none", Args: []string{"--miner-address", "CVN_xyz"}},
		{Note: "an address with a wrong check", Args: []string{"--miner-address", wrongSum}},
		{Note: "an address with capitals", Args: []string{"--miner-address", strings.ToUpper(good)}},
		{Note: "the older form, typed", Args: []string{"--miner-address", older}},
		{Note: "the older form in the settings file, typed there", Settings: settings(`{"miner_address": "` + older + `"}`)},
		{Note: "the older form, saved by the program", Settings: settings(`{"miner_address": "` + older + `", "address_saved_by": "cvn program: ` + older + `"}`)},
		{Note: "the older form with a stale mark", Settings: settings(`{"miner_address": "` + older + `", "address_saved_by": "cvn program: ` + good + `"}`)},
		{Note: "a quote, a tab and other letters in what is no address", Args: []string{"--miner-address", "CVN_\"x\"\ty\xc3\xa9\xe2\x80\xa8z"}},
		{Note: "--pool with an address", Args: []string{"--pool", good}},
		{Note: "--pool with nothing after it", Args: []string{"--pool"}},
		{Note: "--pool with an option after it", Args: []string{"--pool", "--no-mining"}},
		{Note: "--pool with what is no address", Args: []string{"--pool", " nonsense "}},
		{Note: "--pool-mine with a host", Args: []string{"--pool-mine", "pool.example"}},
		{Note: "--pool-mine with nothing after it", Args: []string{"--pool-mine"}},
		{Note: "--pool-mine with an option after it", Args: []string{"--pool-mine", "--threads", "2"}},
		{Note: "--pool-mine= and nothing", Args: []string{"--pool-mine="}},
		{Note: "--pool-mine twice: the last counts", Args: []string{"--pool-mine", "a.example", "--pool-mine=b.example:3333"}},
		{Note: "a pool to mine at in the settings file", Settings: settings(`{"mine_at_pool": "pool.example"}`)},
		{Note: "the command line comes before the settings file for a pool", Args: []string{"--pool-mine", "c.example"}, Settings: settings(`{"mine_at_pool": "pool.example"}`)},
		{Note: "--public", Args: []string{"--public"}},
		{Note: "--private", Args: []string{"--private"}},
		{Note: "--public and --private", Args: []string{"--private", "--public"}},
		{Note: "--no-backups", Args: []string{"--no-backups", "--backup-hours", "3"}},
		{Note: "backups every three hours, five kept", Args: []string{"--backup-hours", "3", "--backup-keep=5"}},
		{Note: "backup figures that are none", Args: []string{"--backup-hours", "0", "--backup-keep", "-2"}},
		{Note: "backup figures with a plus and with letters", Args: []string{"--backup-hours", "+6", "--backup-keep", "7x"}},
		{Note: "nodes named with --connect", Args: []string{"--connect", " 203.0.113.5,203.0.113.9:1234 "}},
	}
	for i := range cases {
		if cases[i].Settings == "" {
			cases[i].Settings = "none"
		}
		if cases[i].Env == nil {
			cases[i].Env = map[string]string{}
		}
		if cases[i].Args == nil {
			cases[i].Args = []string{}
		}
	}
	return cases
}

var startEnvironmentNames = []string{"CVN_NETWORK", "CVN_SEEDS", "CVN_NO_MINING", "CVN_MINER", "CVN_MINER_ADDRESS"}

func startSetEnvironment(t *testing.T, names []string, env map[string]string) {
	t.Helper()
	for _, name := range names {
		// Noted for putting back when the test ends, then set or taken away.
		t.Setenv(name, "")
		if value, set := env[name]; set {
			_ = os.Setenv(name, value)
		} else {
			_ = os.Unsetenv(name)
		}
	}
}

func startChoiceAnswers(t *testing.T) []startChoice {
	saved, savedFolder := Params, programFolder
	defer func() { Params = saved; applyParams(); programFolder = savedFolder }()
	if err := SelectNetwork("devnet"); err != nil {
		t.Fatal(err)
	}
	cases := startChoiceCases()
	for i := range cases {
		c := &cases[i]
		startSetEnvironment(t, startEnvironmentNames, c.Env)
		args := append([]string{"cvn_miner"}, c.Args...)
		startInFolder(t, c.Settings, func() {
			folder, _ := os.Getwd()
			programFolder = func() string { return folder }
			c.Network = requestedNetworkName(args)
			Params.SeedHosts = nil
			c.SeedsUnread = applySeedOverride(args)
			c.Seeds = Params.SeedHosts
			Params.SeedHosts = nil
			if c.Seeds == nil {
				c.Seeds = []string{}
			}
			if c.SeedsUnread == nil {
				c.SeedsUnread = []string{}
			}
			c.NoMining = miningSwitchedOff(args)
			miner, err := chosenMiner(args)
			c.Miner, c.MinerError = miner, answerError(err)
			// The same with a fast miner unpacked beside the program.
			if err := os.MkdirAll("xmrig-cvn", 0o755); err != nil {
				t.Fatal(err)
			}
			unpacked := filepath.Join("xmrig-cvn", fastMinerFileName())
			if err := os.WriteFile(unpacked, []byte("not a program"), 0o644); err != nil {
				t.Fatal(err)
			}
			withOne, err := chosenMiner(args)
			c.MinerUnpacked = withOne
			if err != nil {
				c.MinerUnpacked = "error"
			}
			_ = os.RemoveAll("xmrig-cvn")
			c.AddressSaid = startCaptured(t, func() {
				address, err := resolveMinerAddress(args)
				c.Address, c.AddressError = address, answerError(err)
			})
			pool, on, err := poolAddressRequested(args)
			c.Pool, c.PoolOn, c.PoolError = pool, on, answerError(err)
			// Only where it was asked, and whether nothing was given: the
			// rest of poolMineRequested reads the pool's address.
			_, by, mineErr := poolMineRequested(args)
			c.PoolMineBy = by
			c.PoolMineBlank = mineErr != nil && strings.HasPrefix(mineErr.Error(), "--pool-mine needs")
			private := func(serves bool) string {
				is, err := privacyRequested(args, serves)
				if err != nil {
					return "error: " + err.Error()
				}
				return fmt.Sprint(is)
			}
			c.PrivateMiner, c.PrivateServing = private(false), private(true)
			every, keep, backupsOn := backupSettings(args)
			c.Backups = "none"
			if backupsOn {
				c.Backups = fmt.Sprintf("%d hours, %d kept", int(every/time.Hour), keep)
			}
			c.Connect = argumentValue(args, "--connect")
		})
	}
	return cases
}

// ---------------------------------------------------------------------------
// The networks
// ---------------------------------------------------------------------------

type startNetwork struct {
	Asked string            `json:"asked"`
	Env   map[string]string `json:"env"`
	Error string            `json:"error"`

	Name         string `json:"name"`
	Description  string `json:"description"`
	GossipPort   int    `json:"gossip_port"`
	SyncPort     int    `json:"sync_port"`
	FallbackPort int    `json:"sync_fallback_port"`
	StatusPort   int    `json:"status_port"`
	StratumPort  int    `json:"stratum_port"`
	Database     string `json:"database_file"`
	PeerCache    string `json:"peer_cache_file"`
	ListenHost   string `json:"listen_host"`
	Seeds        int    `json:"seeds"`
	ExtraSync    int    `json:"extra_sync_urls"`
	Sweep        int64  `json:"sweep_interval_blocks"`
	Vault        int64  `json:"vault_payout_blocks"`
	AnchorHeight int64  `json:"anchor_height"`
	Unscheduled  bool   `json:"unscheduled"`
	Placeholder  string `json:"placeholder"`
	Genesis      int64  `json:"genesis_timestamp"`
}

var startDevnetNames = []string{"CVN_DEVNET_SWEEP_BLOCKS", "CVN_DEVNET_VAULT_BLOCKS", "CVN_DEVNET_ANCHOR_HEIGHT"}

func startNetworkAnswers(t *testing.T) []startNetwork {
	saved := Params
	defer func() { Params = saved; applyParams() }()
	cases := []startNetwork{
		{Asked: ""},
		{Asked: "devnet"},
		{Asked: " DevNet\t"},
		{Asked: "cvn_testnet"},
		{Asked: "CVN-Testnet"},
		{Asked: "cvn testnet"},
		{Asked: "cvntestnet"},
		{Asked: "testnet-1"},
		{Asked: "Testnet1"},
		{Asked: "mainnet"},
		{Asked: "dev\"net"},
		{Asked: "localnet"},
		{Asked: "devnet", Env: map[string]string{"CVN_DEVNET_SWEEP_BLOCKS": "30", "CVN_DEVNET_VAULT_BLOCKS": "100"}},
		{Asked: "devnet", Env: map[string]string{"CVN_DEVNET_ANCHOR_HEIGHT": "900000"}},
		{Asked: "devnet", Env: map[string]string{"CVN_DEVNET_SWEEP_BLOCKS": "0", "CVN_DEVNET_VAULT_BLOCKS": "-5", "CVN_DEVNET_ANCHOR_HEIGHT": "x"}},
		{Asked: "devnet", Env: map[string]string{"CVN_DEVNET_SWEEP_BLOCKS": "+7", "CVN_DEVNET_VAULT_BLOCKS": " 9", "CVN_DEVNET_ANCHOR_HEIGHT": "1_000"}},
		{Asked: "cvn_testnet", Env: map[string]string{"CVN_DEVNET_SWEEP_BLOCKS": "30", "CVN_DEVNET_ANCHOR_HEIGHT": "900000"}},
	}
	for i := range cases {
		c := &cases[i]
		if c.Env == nil {
			c.Env = map[string]string{}
		}
		startSetEnvironment(t, startDevnetNames, c.Env)
		if err := SelectNetwork(c.Asked); err != nil {
			c.Error = err.Error()
			continue
		}
		c.Name, c.Description = Params.Name, Params.Description
		c.GossipPort, c.SyncPort, c.FallbackPort = Params.GossipPort, Params.SyncPort, Params.SyncFallbackPort
		c.StatusPort, c.StratumPort = Params.StatusPort, Params.StratumPort
		c.Database, c.PeerCache, c.ListenHost = Params.DatabaseFile, Params.PeerCacheFile, Params.ListenHost
		c.Seeds, c.ExtraSync = len(Params.SeedHosts), len(Params.ExtraSyncURLs)
		c.Sweep, c.Vault = Params.Economics.SweepIntervalBlocks, Params.Economics.VaultPayoutBlocks
		c.AnchorHeight, c.Unscheduled, c.Placeholder = Params.Anchor.BitcoinHeight, Params.Anchor.Unscheduled, Params.Anchor.Placeholder
		c.Genesis = Params.GenesisTimestamp
	}
	startSetEnvironment(t, startDevnetNames, nil)
	return cases
}

// ---------------------------------------------------------------------------
// Joining a network that is running
// ---------------------------------------------------------------------------

type startDecision struct {
	Height   int64 `json:"height"`
	Agree    int   `json:"agree"`
	Differ   int   `json:"differ"`
	Decision int   `json:"decision"`
}

type startOtherChain struct {
	Network      string   `json:"network"`
	AnchorHeight int64    `json:"anchor_height"`
	Named        []string `json:"named"`
	Ours         string   `json:"ours"`
	Theirs       string   `json:"theirs"`
	Message      string   `json:"message"`
}

type startJoinRun struct {
	Note string `json:"note"`
	// What each named node answers in each round: "ours", "other" or "".
	// The last round goes on for as long as the node asks.
	Rounds [][]string `json:"rounds"`
	Mines  bool       `json:"mines"`
	Args   []string   `json:"args"`
	Blocks int        `json:"blocks_of_our_own"`
	// Whether the program ends here, the others being on another chain.
	// For such a run the tool goes through the steps of joinBeforeMining
	// itself, up to the message the program prints before it ends.
	Refuses bool `json:"refuses"`
	// What was printed, with this node's first block written <ours>.
	Printed string `json:"printed"`
	Asked   int    `json:"rounds_asked"`
}

type startHosts struct {
	Sources []string `json:"sources"`
	Hosts   string   `json:"hosts"`
}

type startShort struct {
	Hash  string `json:"hash"`
	Short string `json:"short"`
}

type startJoin struct {
	Go         int               `json:"go"`
	Wait       int               `json:"wait"`
	Refuse     int               `json:"refuse"`
	Decisions  []startDecision   `json:"decisions"`
	Hosts      []startHosts      `json:"hosts_of"`
	Short      []startShort      `json:"short_hash"`
	OtherChain []startOtherChain `json:"other_chain"`
	Runs       []startJoinRun    `json:"runs"`
}

func startJoinAnswers(t *testing.T) startJoin {
	answers := startJoin{Go: joinGo, Wait: joinWait, Refuse: joinRefuse}
	for _, height := range []int64{0, 1, 500} {
		for _, agree := range []int{0, 1, 3} {
			for _, differ := range []int{0, 1, 3} {
				answers.Decisions = append(answers.Decisions, startDecision{height, agree, differ, decideJoin(height, agree, differ)})
			}
		}
	}
	saved := Params
	defer func() { Params = saved; applyParams() }()
	if err := SelectNetwork("devnet"); err != nil {
		t.Fatal(err)
	}
	lists := [][]string{
		{},
		{"http://203.0.113.5:28081"},
		{"http://203.0.113.5:28081", "http://seed.example:28081", "http://203.0.113.9:1234", "203.0.113.7:28081", "http://[2001:db8::1]:28081", "wire:10.0.0.1"},
	}
	for _, list := range lists {
		answers.Hosts = append(answers.Hosts, startHosts{list, hostsOf(list)})
	}
	for _, hash := range []string{"", "abc", "0123456789abcdef", "0123456789abcdef0", strings.Repeat("9", 64)} {
		answers.Short = append(answers.Short, startShort{hash, shortHash(hash)})
	}
	ours, theirs := strings.Repeat("a1", 32), strings.Repeat("b2", 32)
	for _, network := range []string{"devnet", "cvn_testnet"} {
		for _, anchor := range []int64{0, 900000} {
			if err := SelectNetwork(network); err != nil {
				t.Fatal(err)
			}
			Params.Anchor.BitcoinHeight = anchor
			named := lists[2][:3]
			if network == "cvn_testnet" {
				named = []string{"http://207.148.67.11:18081", "http://64.177.44.185:18081"}
			}
			answers.OtherChain = append(answers.OtherChain, startOtherChain{network, anchor, named, ours, theirs, otherChainMessage(named, ours, theirs)})
		}
	}
	Params = saved
	applyParams()
	answers.Runs = startJoinRuns(t)
	return answers
}

func startJoinRuns(t *testing.T) []startJoinRun {
	runs := []startJoinRun{
		{Note: "a node that does not mine is not asked", Mines: false, Rounds: [][]string{{"other", "other"}}},
		{Note: "--start-alone", Mines: true, Args: []string{"--start-alone"}, Rounds: [][]string{{"other", "other"}}},
		{Note: "one of them has our first block", Mines: true, Rounds: [][]string{{"", "ours"}}},
		{Note: "one has ours and one another", Mines: true, Rounds: [][]string{{"other", "ours"}}},
		{Note: "they are on another chain", Mines: true, Refuses: true, Rounds: [][]string{{"other", ""}}},
		{Note: "they are on another chain, and this node has blocks", Mines: true, Refuses: true, Blocks: 2, Rounds: [][]string{{"other", "other"}}},
		{Note: "silent, and this node has no blocks: it waits", Mines: true, Rounds: [][]string{{"", ""}, {"", ""}, {"ours", ""}}},
		{Note: "silent at first, then on another chain", Mines: true, Refuses: true, Rounds: [][]string{{"", ""}, {"", "other"}}},
		{Note: "silent, and this node has blocks: it carries on", Mines: true, Blocks: 1, Rounds: [][]string{{"", ""}}},
	}
	for i := range runs {
		run := &runs[i]
		if run.Args == nil {
			run.Args = []string{}
		}
		t.Run(run.Note, func(t *testing.T) {
			startTestChain(t, "devnet")
			ours := GetBlockByHeightFromDB(0).Hash
			other := strings.Repeat("c3", 32)
			for block := 0; block < run.Blocks; block++ {
				extendTestChain(t, Params.GenesisTimestamp+int64(100+60*block), testAddress("m"), nil)
			}
			Params.SeedHosts = []string{"203.0.113.5", "203.0.113.9"}
			var asked int64
			oldAsk, oldEvery := askFirstBlock, joinRetryEvery
			defer func() { askFirstBlock, joinRetryEvery = oldAsk, oldEvery }()
			joinRetryEvery = time.Millisecond
			askFirstBlock = func(source string) (string, bool) {
				seed := 0
				if strings.Contains(source, "203.0.113.9") {
					seed = 1
				}
				count := atomic.AddInt64(&asked, 1)
				round := int((count - 1) / 2)
				if round >= len(run.Rounds) {
					round = len(run.Rounds) - 1
				}
				switch run.Rounds[round][seed] {
				case "ours":
					return ours, true
				case "other":
					return other, true
				}
				return "", false
			}
			args := append([]string{"cvn_miner"}, run.Args...)
			run.Printed = startCaptured(t, func() {
				if run.Refuses {
					startJoinUntilRefused(args)
				} else {
					joinBeforeMining(args, run.Mines)
				}
			})
			run.Printed = strings.ReplaceAll(run.Printed, shortHash(ours), "<ours, short>")
			run.Asked = int((atomic.LoadInt64(&asked) + 1) / 2)
		})
	}
	return runs
}

// startJoinUntilRefused goes through the steps of joinBeforeMining for a
// node that mines and was not started alone, up to the message it prints
// before it ends the program. It is for runs that end so; the others are
// put to joinBeforeMining itself. It is kept line for line beside
// join_check.go.
func startJoinUntilRefused(args []string) {
	named, _ := nodesToAskBeforeJoining()
	if len(named) == 0 {
		return
	}
	ours := GetBlockByHeightFromDB(0).Hash
	said := false
	for {
		named, others := nodesToAskBeforeJoining()
		agree, differ, theirs := compareFirstBlocks(named, ours)
		if agree == 0 && differ == 0 {
			agree, _, _ = compareFirstBlocks(others, ours)
		}
		switch decideJoin(GetLatestBlockInternal().Index, agree, differ) {
		case joinGo:
			if said {
				fmt.Println("✅ Another machine answered. Carrying on.")
			}
			return
		case joinRefuse:
			fmt.Println(otherChainMessage(named, ours, theirs))
			return
		}
		if !said {
			said = true
			fmt.Println("⏳ NOT MINING YET: none of the other machines answered, and this one has no blocks.")
			fmt.Printf("   Asked: %s\n", hostsOf(named))
			fmt.Println("   Mining now would start a separate chain that nobody else has, so this node waits")
			fmt.Printf("   and asks again every %d seconds. If it stays like this, check:\n", int(joinRetryEvery.Seconds()))
			fmt.Println("     1. the addresses above are the ones you were given (numbers and dots only,")
			fmt.Println("        with commas between them, no spaces and no port numbers);")
			fmt.Println("     2. this computer is online, and its firewall or antivirus lets this program")
			fmt.Println("        connect to the internet.")
			fmt.Println("   To mine the first blocks of a network on purpose, add --start-alone.")
		}
		time.Sleep(joinRetryEvery)
	}
}

// ---------------------------------------------------------------------------
// The window
// ---------------------------------------------------------------------------

type startDrawn struct {
	Note      string   `json:"note"`
	SeedOnly  bool     `json:"seed_only"`
	Height    int64    `json:"height"`
	Balance   int64    `json:"balance_units"`
	Address   string   `json:"miner_address"`
	RandomX   bool     `json:"randomx"`
	NoColour  bool     `json:"no_colour"`
	Syncing   bool     `json:"syncing"`
	Held      bool     `json:"held"`
	Reason    string   `json:"reason"`
	Heard     int64    `json:"network_height_heard"`
	Now       float64  `json:"now"`
	Minute    float64  `json:"last_minute"`
	Quarter   float64  `json:"last_15_minutes"`
	Hour      float64  `json:"last_hour"`
	Day       float64  `json:"last_day"`
	ListFirst []string `json:"list_before"`
	// What is drawn, with the time of day in the one line that has one of
	// its own written <time>, and what the list holds afterwards.
	Drawn     string   `json:"drawn"`
	ListAfter []string `json:"list_after"`
	// The line the list is given every ten rounds, with its time <time>.
	Activity string `json:"activity"`
	Status   string `json:"status"`
	Working  bool   `json:"working"`
	Short    string `json:"status_short"`
}

type startSpeeds struct {
	Hashes []uint64     `json:"hashes_each_round"`
	After  [][5]float64 `json:"speeds_after_each"`
}

type startRate struct {
	Speed   float64 `json:"mega_hashes"`
	RandomX string  `json:"randomx"`
	Other   string  `json:"other"`
}

type startTag struct {
	Line     string `json:"line"`
	Coloured string `json:"coloured"`
}

type startRows struct {
	Rows  int `json:"rows"`
	Lines int `json:"lines"`
}

type startWindow struct {
	LogLines  []startRows  `json:"log_lines_for_rows"`
	Hashrates []startRate  `json:"hashrates"`
	Tags      []startTag   `json:"tags_coloured"`
	Speeds    startSpeeds  `json:"speeds"`
	Keeping   [][]float64  `json:"append_keeping_three"`
	Drawn     []startDrawn `json:"drawn"`
}

var startTimeOfDay = regexp.MustCompile(`\[\d\d:\d\d:\d\d\]`)

func startWindowAnswers(t *testing.T) startWindow {
	var answers startWindow
	for _, rows := range []int{-1, 0, 1, 10, 15, 16, 17, 25, 50, 200} {
		answers.LogLines = append(answers.LogLines, startRows{rows, dashboardLogLines(rows)})
	}
	t.Setenv("NO_COLOR", "")
	_ = os.Unsetenv("NO_COLOR")
	for _, line := range []string{"plain", "[12:00:00] x [MINING] y [MINING]", "a [SUCCESS] b [MINING] c [SUCCESS]", "[mining] [Success]"} {
		answers.Tags = append(answers.Tags, startTag{line, colourLogTags(line)})
	}

	startTestChain(t, "devnet")
	randomX := []PowEra{{FromHeight: 1, Algorithm: PowRandomX, MinDifficulty: 5000}}
	for _, speed := range []float64{0, 0.0000004, 0.0000005, 0.0000015, 0.0000025, 0.000001, 0.0000999, 0.0012344, 0.0099994, 0.0099996, 0.01, 0.0123456, 0.012345, 0.012355, 1.5, 123.456, 1e9} {
		rate := startRate{Speed: speed}
		Params.PowSchedule = nil
		rate.Other = formatHashrate(speed)
		Params.PowSchedule = randomX
		rate.RandomX = formatHashrate(speed)
		answers.Hashrates = append(answers.Hashrates, rate)
	}

	// The readings, from an empty start.
	hashrateMutex.Lock()
	hashRateHistory15m, hashRateHistory1h, hashRateHistory24h = nil, nil, nil
	hashrateMutex.Unlock()
	atomic.StoreInt32(&fastMinerActive, 0)
	hashes := []uint64{0, 4000000, 8000000, 1234567, 0, 0, 40, 4, 100000000}
	for round := 0; round < 240; round++ {
		count := hashes[round%len(hashes)] + uint64(round)
		atomic.StoreUint64(&globalHashCount, count)
		speeds := recordMiningSpeed()
		answers.Speeds.Hashes = append(answers.Speeds.Hashes, count)
		answers.Speeds.After = append(answers.Speeds.After, [5]float64{speeds.now, speeds.lastMinute, speeds.last15Minutes, speeds.lastHour, speeds.lastDay})
	}
	hashrateMutex.Lock()
	hashRateHistory15m, hashRateHistory1h, hashRateHistory24h = nil, nil, nil
	hashrateMutex.Unlock()
	var kept []float64
	for reading := 1; reading <= 5; reading++ {
		kept = appendKeeping(kept, float64(reading), 3)
		answers.Keeping = append(answers.Keeping, append([]float64(nil), kept...))
	}

	manyLines := func(count int) []string {
		lines := make([]string, count)
		for i := range lines {
			lines[i] = fmt.Sprintf("[10:00:%02d] line %d [MINING] and [SUCCESS]", i%60, i)
		}
		return lines
	}
	address := answerKeyFor("start: a miner").Address
	cases := []startDrawn{
		{Note: "a miner at work, nothing in its list", Height: 1234, Balance: 1234567890123, Address: address, RandomX: true, Now: 0.0012, Minute: 0.0011, Quarter: 0.001, Hour: 0.0009, Day: 0.0008},
		{Note: "the same without colours", Height: 1234, Balance: 1234567890123, Address: address, RandomX: true, NoColour: true, Now: 0.0012, Minute: 0.0011, Quarter: 0.001, Hour: 0.0009, Day: 0.0008},
		{Note: "a seed", SeedOnly: true, Height: 7, RandomX: true, NoColour: true, ListFirst: manyLines(3)},
		{Note: "a list longer than fits", Height: 99, Balance: 5, Address: address, RandomX: true, NoColour: true, ListFirst: manyLines(20), Now: 0.02, Minute: 0.03},
		{Note: "a list longer than fits, coloured", Height: 99, Balance: 5, Address: address, RandomX: true, ListFirst: manyLines(14), Now: 0.02, Minute: 0.03},
		{Note: "catching up, with a height heard", Height: 50, Address: address, RandomX: true, NoColour: true, Syncing: true, Heard: 200, ListFirst: manyLines(13)},
		{Note: "catching up, nothing heard", Height: 50, Address: address, RandomX: true, NoColour: true, Syncing: true},
		{Note: "held, with a reason", Height: 50, Address: address, RandomX: true, NoColour: true, Held: true, Reason: "the network is at block #60 and this node is at #50", Heard: 50},
		{Note: "held, with no reason", Height: 50, Address: address, RandomX: true, NoColour: true, Held: true},
		{Note: "held, and behind what was heard", Height: 50, Address: address, RandomX: true, NoColour: true, Held: true, Reason: "x", Heard: 60, ListFirst: manyLines(12)},
		{Note: "a seed that is catching up", SeedOnly: true, Height: 50, RandomX: true, NoColour: true, Syncing: true, Heard: 75},
		{Note: "a short address and a large balance", Height: 0, Balance: 2100000000000000, Address: "CVN_short", RandomX: true, NoColour: true},
		{Note: "an address of other letters", Height: 3, Balance: -150000000, Address: "CVN_éè世界üöäßçñåøæœxyz", RandomX: true, NoColour: true},
		{Note: "balances that fall between two figures", Height: 3, Balance: 12345500000, Address: address, RandomX: true, NoColour: true},
		{Note: "a balance of half a hundredth", Height: 3, Balance: 500000, Address: address, RandomX: true, NoColour: true},
		{Note: "a network mined with the other algorithm", Height: 10, Balance: 995, Address: address, NoColour: true, Now: 1.234, Minute: 2.5, Quarter: 0.005, Hour: 0.0049, Day: 12345.678},
		{Note: "a height as long as can be", Height: 9223372036854775806, Balance: 1, Address: address, RandomX: true, NoColour: true},
	}
	for i := range cases {
		c := &cases[i]
		if c.ListFirst == nil {
			c.ListFirst = []string{}
		}
		if c.RandomX {
			Params.PowSchedule = randomX
		} else {
			Params.PowSchedule = nil
		}
		if c.NoColour {
			_ = os.Setenv("NO_COLOR", "1")
		} else {
			_ = os.Unsetenv("NO_COLOR")
		}
		syncing, held := int32(0), int32(0)
		if c.Syncing {
			syncing = 1
		}
		if c.Held {
			held = 1
		}
		atomic.StoreInt32(&IsSyncingActive, syncing)
		atomic.StoreInt32(&MiningHoldActive, held)
		miningHoldReasonShown.Store(c.Reason)
		atomic.StoreInt64(&networkHeightHeard, c.Heard)
		// formatHashrate reads the height the node is at.
		atomic.StoreInt64(&localHeightState, c.Height)
		savedAddress := CustomMinerAddress
		CustomMinerAddress = c.Address
		logMutex.Lock()
		liveTerminalEventLogs = append([]string(nil), c.ListFirst...)
		logMutex.Unlock()
		c.Status, c.Working = minerStatus(c.Height)
		c.Short = minerStatusShort(c.Height)
		drawn := startCaptured(t, func() {
			drawDashboard(c.SeedOnly, c.Height, Amount{units: c.Balance}.CVN(), miningSpeeds{c.Now, c.Minute, c.Quarter, c.Hour, c.Day})
		})
		// Clearing the screen writes one character when nobody is watching.
		drawn = strings.TrimPrefix(drawn, "\f")
		c.Drawn = startTimeOfDay.ReplaceAllString(drawn, "[<time>]")
		logMutex.Lock()
		c.ListAfter = append([]string{}, liveTerminalEventLogs...)
		liveTerminalEventLogs = nil
		logMutex.Unlock()
		noteMiningActivity(c.SeedOnly, c.Now, c.Height)
		logMutex.Lock()
		c.Activity = startTimeOfDay.ReplaceAllString(liveTerminalEventLogs[len(liveTerminalEventLogs)-1], "[<time>]")
		liveTerminalEventLogs = nil
		logMutex.Unlock()
		CustomMinerAddress = savedAddress
	}
	atomic.StoreInt32(&IsSyncingActive, 0)
	atomic.StoreInt32(&MiningHoldActive, 0)
	miningHoldReasonShown.Store("")
	atomic.StoreInt64(&networkHeightHeard, 0)
	atomic.StoreInt64(&localHeightState, 0)
	_ = os.Unsetenv("NO_COLOR")
	answers.Drawn = cases
	return answers
}

// ---------------------------------------------------------------------------
// All of it
// ---------------------------------------------------------------------------

// A pool's address as a person writes it, and what is made of it
// (pool_mine.go, poolMineTarget). The port a pool is usually at is taken
// to be 3333.
type startPoolAddress struct {
	Text   string `json:"text"`
	Target string `json:"target"`
	Error  string `json:"error"`
}

func startPoolAddressAnswers() []startPoolAddress {
	label := func(n int) string { return strings.Repeat("a", n) }
	long := strings.Repeat(label(61)+".", 4)
	texts := []string{
		"pool.example", " pool.example ", "pool.example:4444", "POOL.Example:3333",
		"stratum+tcp://pool.example:4444", "STRATUM+TCP://pool.example", "stratum://pool.example",
		"tcp://pool.example", "Tcp://pool.example:1", "tcp://", "stratum://", "http://pool.example",
		"tcp://tcp://pool.example", " tcp://pool.example", "tcp:// pool.example",
		"203.0.113.9", "203.0.113.9:4444", "203.0.113.09", "256.1.1.1", "1.2.3", "1", "p",
		"::1", "[::1]", "[::1]:4444", "[::1]:", "[::1", "[::1]x", "[::1]:4444:5", "[::1]]:4444", "[[::1]:4444",
		"[pool.example]:4444", "[pool.example]", "[]", "[", "]", "[]:4444",
		"2001:db8::1", "2001:db8::1:4444", "fe80::1%eth0", "[fe80::1%eth0]:4444", "::ffff:203.0.113.9",
		"pool.example:", ":4444", ":", "pool.example:0", "pool.example:1", "pool.example:65535", "pool.example:65536",
		"pool.example:04444", "pool.example:+4444", "pool.example:-1", "pool.example:99999999999999999999",
		"pool.example:44 44", "pool.example:http", "pool.example:4444]", "po[ol:4444", "a:b:c",
		"pool..example", ".pool.example", "pool.example.", "-pool.example", "pool-.example", "po-ol.ex-ample",
		"pool_example", "pool example", "bad host!", `po"ol`, "pöol.example", "pool\x01.example",
		"pool.example/path", "user@pool.example", "",
		label(63) + ".example", label(64) + ".example",
		long + "abcde", long + "abcdef",
	}
	var all []startPoolAddress
	for _, text := range texts {
		target, err := poolMineTarget(text, 3333)
		all = append(all, startPoolAddress{Text: text, Target: target, Error: answerError(err)})
	}
	return all
}

type startAnswers struct {
	Settings      []startSettings    `json:"settings"`
	AddressSaved  string             `json:"address_saved"`
	PoolAddresses []startPoolAddress `json:"pool_addresses"`
	Choices       []startChoice      `json:"choices"`
	Networks      []startNetwork     `json:"networks"`
	Programs      []startProgram     `json:"programs"`
	Join          startJoin          `json:"join"`
	Window        startWindow        `json:"window"`
	RecoveryWords string             `json:"recovery_words_shown"`
	RecoveryKey   string             `json:"recovery_words_key"`
}

func startProgramCases() []startProgram {
	settings := func(text string) string { return hex.EncodeToString([]byte(text)) }
	good := answerKeyFor("start: a miner").Address
	older := good[:len(good)-addressSumDigits]
	return []startProgram{
		{Note: "ends: no network named, and the usual one is not scheduled", Args: []string{}},
		{Note: "the usual network, asked to show its start", Args: []string{"--show-genesis"}},
		{Note: "the development network shows its start", Args: []string{"--network", "devnet", "--show-genesis"}},
		{Note: "the same with seeds given", Args: []string{"--network", "devnet", "--seeds", "203.0.113.5", "--show-genesis"}},
		{Note: "a development network started from a Bitcoin block not known yet", Args: []string{"--network", "devnet", "--show-genesis"}, Env: map[string]string{"CVN_DEVNET_ANCHOR_HEIGHT": "900000"}},
		{Note: "ends: such a network with a header that is none", Args: []string{"--network", "devnet", "--genesis-anchor", "abcd"}, Env: map[string]string{"CVN_DEVNET_ANCHOR_HEIGHT": "900000"}},
		{Note: "ends: a network that is none", Args: []string{"--network", "nonsense"}},
		{Note: "ends: the first test network", Args: []string{"--network=testnet-1"}},
		{Note: "ends: a network that is none, in the environment", Args: []string{}, Env: map[string]string{"CVN_NETWORK": "main net"}},
		{Note: "ends: seeds that cannot be read", Args: []string{"--network", "devnet", "--seeds", "203.0.113.5:28080,ok.example,a b"}},
		{Note: "ends: seeds that cannot be read, in the environment", Args: []string{"--network", "devnet"}, Env: map[string]string{"CVN_SEEDS": "http://203.0.113.5"}},
		{Note: "ends: no mining address", Args: []string{"--network", "devnet"}},
		{Note: "ends: a network whose Bitcoin block is not known yet, and no mining address", Args: []string{"--network", "devnet"}, Env: map[string]string{"CVN_DEVNET_ANCHOR_HEIGHT": "900000"}},
		{Note: "ends: a network not scheduled, with --no-mining", Args: []string{"--no-mining"}},
		{Note: "ends: a network not scheduled, with a miner that is none in the environment", Args: []string{"--no-mining"}, Env: map[string]string{"CVN_MINER": "x"}},
		{Note: "ends: no mining address, with seeds", Args: []string{"--network", "devnet", "--seeds", "203.0.113.5,203.0.113.9"}},
		{Note: "ends: a settings file with a missing comma", Args: []string{"--network", "devnet"}, Settings: settings("{\n  \"miner_address\": \"" + good + "\"\n  \"miner\": \"builtin\"\n}")},
		{Note: "ends: a settings file that is a list", Args: []string{"--network", "devnet"}, Settings: settings("[1, 2]")},
		{Note: "ends: a settings file with a number too large", Args: []string{"--network", "devnet"}, Settings: settings("{\"x\": 1e999}")},
		{Note: "a broken settings file does not stop a new wallet", Args: []string{"--network", "devnet", "--generate-wallet"}, Settings: settings("{\"miner\": \"xmrig\",}")},
		{Note: "a broken settings file is refused before the start is shown", Args: []string{"--network", "devnet", "--show-genesis"}, Settings: settings("{\"miner\": }")},
		{Note: "ends: a miner that is none", Args: []string{"--network", "devnet", "--miner", "turbo"}},
		{Note: "a miner that is none is refused before the start is shown", Args: []string{"--network", "devnet", "--show-genesis"}, Env: map[string]string{"CVN_MINER": "gpu"}},
		{Note: "ends: a miner that is none, in the settings file, on a network not scheduled", Args: []string{}, Settings: settings("{\"miner\": \"asic\"}")},
		{Note: "ends: --pool with nothing after it", Args: []string{"--network", "devnet", "--pool"}},
		{Note: "ends: --pool with what is no address", Args: []string{"--network", "devnet", "--pool", "CVN_nonsense"}},
		{Note: "ends: --pool and --no-mining", Args: []string{"--network", "devnet", "--pool", good, "--no-mining"}},
		{Note: "ends: --pool and --pool-mine", Args: []string{"--network", "devnet", "--pool", good, "--pool-mine", "pool.example"}},
		{Note: "ends: --pool and a pool to mine at in the settings file", Args: []string{"--network", "devnet", "--pool", good}, Settings: settings("{\"mine_at_pool\": \"pool.example\"}")},
		{Note: "ends: --no-mining and --pool-mine", Args: []string{"--network", "devnet", "--no-mining", "--pool-mine", "pool.example"}},
		{Note: "ends: mining off in the settings file, and a pool to mine at there", Args: []string{"--network", "devnet"}, Settings: settings("{\"mining\": \"off\", \"mine_at_pool\": \"pool.example\"}")},
		{Note: "ends: --pool-mine with nothing after it", Args: []string{"--network", "devnet", "--pool-mine"}},
		{Note: "ends: --pool-mine= and blank space", Args: []string{"--network", "devnet", "--pool-mine=  "}},
		{Note: "ends: --pool-mine with what is no pool's address", Args: []string{"--network", "devnet", "--pool-mine", "bad host!"}},
		{Note: "ends: a pool to mine at in the settings file that is no pool's address", Args: []string{"--network", "devnet"}, Settings: settings("{\"mine_at_pool\": \"tcp://pool.example:99999\"}")},
		{Note: "ends: --pool comes before a pool's address that is none", Args: []string{"--network", "devnet", "--pool", good, "--pool-mine", "bad host!"}},
		{Note: "ends: --public and --private, on a node that does not mine", Args: []string{"--network", "devnet", "--no-mining", "--public", "--private"}},
		{Note: "ends: --public and --private, on a pool", Args: []string{"--network", "devnet", "--pool", good, "--private", "--public"}},
		{Note: "ends: --public and --private, on a miner", Args: []string{"--network", "devnet", "--miner-address", good, "--private", "--public"}},
		{Note: "ends: an address not configured", Args: []string{"--network", "devnet"}, Settings: settings("{\"miner_address\": \"CVN_UNCONFIGURED\"}")},
		{Note: "ends: an address that is none", Args: []string{"--network", "devnet", "--miner-address", "CVN_xyz"}},
		{Note: "ends: the older form of an address, typed", Args: []string{"--network", "devnet", "--miner-address", older}},
		{Note: "ends: the older form in the settings file, typed there", Args: []string{"--network", "devnet"}, Settings: settings("{\"miner_address\": \"" + older + "\"}")},
		{Note: "a new wallet, with no settings file", Args: []string{"--network", "devnet", "--generate-wallet"}},
		{Note: "a new wallet, with settings to keep", Args: []string{"--network", "devnet", "--generate-wallet"}, Settings: settings("{\"miner\": \" xmrig \", \"threads\": 4, \"miner_address\": \"CVN_old\", \"z\": \"<&>\"}")},
		{Note: "a new wallet on the usual network, which is not scheduled", Args: []string{"--generate-wallet"}},
		{Note: "a new wallet comes before a network's start is shown", Args: []string{"--network", "devnet", "--show-genesis", "--generate-wallet"}},
		{Note: "a new wallet is not made on a network that is none", Args: []string{"--network", "x", "--generate-wallet"}},
	}
}

func TestWriteTheStartAnswers(t *testing.T) {
	// The directory is asked for first: with none named there is nothing to
	// write, and the cases below are not run.
	answerKeyDir(t)
	key := answerKeyFor("start: recovery words")
	answers := startAnswers{
		AddressSaved: startAddressToSave,
		RecoveryKey:  key.PrivateKey,
	}
	answers.RecoveryWords = startCaptured(t, func() { printRecoveryWords(key.PrivateKey) })
	answers.Settings = startSettingsAnswers(t)
	answers.PoolAddresses = startPoolAddressAnswers()
	answers.Choices = startChoiceAnswers(t)
	answers.Networks = startNetworkAnswers(t)
	answers.Join = startJoinAnswers(t)
	for _, c := range startProgramCases() {
		if c.Settings == "" {
			c.Settings = "none"
		}
		answers.Programs = append(answers.Programs, startRun(t, c))
	}
	answers.Window = startWindowAnswers(t)
	writeAnswerFile(t, "start.json",
		"What the program makes of its command line, its environment and its settings file before a node is started, what it says when the other machines do not answer or are on another chain, and what its window shows. The key under recovery_words_key is made from a phrase written in the tool and must never hold coins. Keys and words a new wallet showed are replaced by marks.",
		answers)
}
