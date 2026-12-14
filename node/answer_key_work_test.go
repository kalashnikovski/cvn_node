//go:build answerkey

package node

// THE ANSWER KEY: WHAT THE WORK SERVER SAYS
//
// Like answer_key_test.go, this file is not part of the program and is built
// only when asked for by name. It writes down what the work server for miners
// of other makes (stratum.go) says in scripted conversations: what it answers
// to a login, to a request for work, to a nonce and to lines that are no
// proper request, when it hangs up, how many miners it counts, and what it
// tells its owner. It also writes down the limits it keeps on miners that are
// not on this machine (poolAdmit, poolRelease, poolNoteBadWork,
// poolStruckOut in pool.go), called directly.
//
// No pool runs: every script is of a node that mines for itself. Every
// script is played on a fresh chain that mines with RandomX, with the
// counters of jobs and sessions set to nought, and on connections to
// 127.0.0.1 only.
//
// What changes from run to run is written the same every time. The blob of a
// job holds the date and the transfers of the block, so it is written as
// <blob>, beside the facts of it that do not change (its length, its first
// two digits, the nonce it ends with). The port of a miner's address in what
// the program logs is written as <port>. Work that the server pushes without
// being asked is set aside as it arrives and is told of only where a script
// waits for it (a push may come before or after the answer to the request
// that is being made, and a push that is a refresh comes every fifteen
// seconds). A good or a bad nonce for a job is found as the Go test's
// fakeMiner.search finds one, with the hashes worked out several at a time.
//
// To write the file:
//
//	CVN_ANSWER_KEY_DIR=FOLDER go test -tags answerkey -run 'TestWriteTheWorkServerAnswers$' -count=1 ./node/

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// stratumAnswerBlob is what does not change in a job's blob.
type stratumAnswerBlob struct {
	Length int    `json:"length"`
	First  string `json:"first"`
	Last   string `json:"last"`
}

// stratumAnswerStep is one thing done on a connection, and what came of it.
type stratumAnswerStep struct {
	// What is done. "send": a line is sent as it is given, with the
	// placeholders <job>, <job N>, <session>, <good nonce>, <good nonce N>,
	// <bad nonce>, <bad nonce N> and <bad nonce letters> filled in (a bad nonce
	// with a letter in it, in capital letters), and a newline put after it
	// unless NoNewline; Expect says how many answers to wait for (one if
	// not said). "wait_for_push": waits for work for a higher block than the
	// last job's. "close": the miner hangs up. "set": a Go variable is
	// changed (IsSyncingActive, MiningHoldActive: 0 or 1; stratumJobAtMostEvery,
	// stratumLoginWithin: milliseconds). "sleep": so many milliseconds pass,
	// and the connection, if one is named, is looked at afterwards.
	Conn       string `json:"conn,omitempty"`
	Do         string `json:"do"`
	Send       string `json:"send,omitempty"`
	NoNewline  bool   `json:"no_newline,omitempty"`
	EndSending bool   `json:"end_sending,omitempty"`
	Expect     int    `json:"expect,omitempty"`
	Variable   string `json:"variable,omitempty"`
	Value      int64  `json:"value,omitempty"`

	// The answers. The lines the server sent in answer, with the blob of a
	// job written as <blob>; the work it pushed (a wait_for_push); the facts
	// of each blob, in the order of the lines; whether the server hung up;
	// whether it said nothing in the time given; and, after a moment, how
	// many external miners it counts, the height of the chain, the lines the
	// program logged, which of them it also put in its list of events, and the
	// heights of the blocks found that it put in that list.
	Replies   []string            `json:"replies"`
	Pushed    string              `json:"pushed"`
	Blobs     []stratumAnswerBlob `json:"blobs"`
	Closed    bool                `json:"closed"`
	Silent    bool                `json:"silent"`
	Miners    int32               `json:"miners"`
	Height    int64               `json:"height"`
	Logged    []string            `json:"logged"`
	Announced []string            `json:"announced"`
	Solved    []int64             `json:"solved"`
}

type stratumAnswerScript struct {
	Name  string `json:"name"`
	About string `json:"about"`
	// Whether the script needs the node to be catching up with the network,
	// which a program that is not the Go one has no way to say.
	NeedsCatchingUp bool                 `json:"needs_catching_up"`
	Steps           []*stratumAnswerStep `json:"steps"`
}

// stratumAnswerLimitCall is one call to the limits kept on miners that are
// not on this machine. "admit", "release", "note_bad_work" and
// "struck_out" are the functions of the same names; "admit_many" and
// "release_many" call admit or release for Count hosts named Host-0, Host-1,
// and so on; "set_strikes_allowed" sets poolStrikesAllowed to Value;
// "host_key" asks what name the limits keep for an address (minerAddressKey)
// and "is_this_machine" whether it is this machine's own (isThisMachine).
type stratumAnswerLimitCall struct {
	Do    string `json:"do"`
	Host  string `json:"host,omitempty"`
	Count int    `json:"count,omitempty"`
	Value int64  `json:"value,omitempty"`
	// The moment given, in seconds after one moment taken at the start.
	At int64 `json:"at"`
	// Whether the call reads the real clock itself, whatever At says.
	ReadsClock bool `json:"reads_clock,omitempty"`
	// The answers.
	Answer   bool   `json:"answer"`
	Text     string `json:"text,omitempty"`
	Admitted int    `json:"admitted,omitempty"`
	All      int    `json:"all"`
	Held     int    `json:"held"`
}

type stratumAnswers struct {
	Scripts []*stratumAnswerScript    `json:"scripts"`
	Limits  []*stratumAnswerLimitCall `json:"limits"`
}

// ---------------------------------------------------------------------------
// What the program logs
// ---------------------------------------------------------------------------

type stratumAnswerLogs struct {
	mu   sync.Mutex
	held bytes.Buffer
}

func (l *stratumAnswerLogs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.held.Write(p)
}

func (l *stratumAnswerLogs) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	lines := []string{}
	for _, line := range strings.Split(l.held.String(), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	l.held.Reset()
	return lines
}

var (
	stratumAnswerBlobPattern   = regexp.MustCompile(`"blob":"([0-9a-f]*)"`)
	stratumAnswerPortPattern   = regexp.MustCompile(`127\.0\.0\.1:[0-9]+`)
	stratumAnswerTimePattern   = regexp.MustCompile(`^\[[0-9:]{8}\] `)
	stratumAnswerSolvedPattern = regexp.MustCompile(`\[SUCCESS\] External miner solved valid block #([0-9]+)`)
	stratumAnswerHolderPattern = regexp.MustCompile(`<(job|session|good nonce|bad nonce|bad nonce letters)(?: ([0-9]+))?>`)
)

func stratumAnswerPortHidden(line string) string {
	return stratumAnswerPortPattern.ReplaceAllString(line, "127.0.0.1:<port>")
}

// ---------------------------------------------------------------------------
// A conversation
// ---------------------------------------------------------------------------

type stratumAnswerJob struct {
	ID     string
	Blob   string
	Target string
	Seed   string
	Height int64
}

type stratumAnswerJobText struct {
	Blob     string `json:"blob"`
	JobID    string `json:"job_id"`
	Target   string `json:"target"`
	SeedHash string `json:"seed_hash"`
	Height   int64  `json:"height"`
}

type stratumAnswerConn struct {
	name    string
	conn    net.Conn
	lines   chan string
	dead    bool
	queue   []string
	jobs    []stratumAnswerJob
	session string
}

func (c *stratumAnswerConn) read() {
	reader := bufio.NewReaderSize(c.conn, 1<<20)
	for {
		line, err := reader.ReadString('\n')
		if line != "" {
			c.lines <- strings.TrimSuffix(line, "\n")
		}
		if err != nil {
			close(c.lines)
			return
		}
	}
}

// jobIn reads the work a line carries, if it carries any, and the session of
// a login.
func stratumAnswerJobIn(line string, pushed bool) (job stratumAnswerJob, session string, found bool) {
	var parsed struct {
		Params json.RawMessage `json:"params"`
		Result json.RawMessage `json:"result"`
	}
	if json.Unmarshal([]byte(line), &parsed) != nil {
		return job, "", false
	}
	raw := parsed.Result
	if pushed {
		raw = parsed.Params
	}
	var combined struct {
		ID  string                `json:"id"`
		Job *stratumAnswerJobText `json:"job"`
		stratumAnswerJobText
	}
	_ = json.Unmarshal(raw, &combined)
	text := combined.stratumAnswerJobText
	if combined.Job != nil {
		text, session = *combined.Job, combined.ID
	}
	if text.JobID == "" || text.Blob == "" {
		return job, session, false
	}
	return stratumAnswerJob{ID: text.JobID, Blob: text.Blob, Target: text.Target, Seed: text.SeedHash, Height: text.Height}, session, true
}

func stratumAnswerIsPush(line string) bool {
	var parsed struct {
		Method string `json:"method"`
	}
	return json.Unmarshal([]byte(line), &parsed) == nil && parsed.Method == "job"
}

func (c *stratumAnswerConn) remember(job stratumAnswerJob, session string) {
	if session != "" {
		c.session = session
	}
	for _, known := range c.jobs {
		if known.ID == job.ID {
			return
		}
	}
	c.jobs = append(c.jobs, job)
}

type stratumAnswerRun struct {
	t          *testing.T
	server     string
	conns      map[string]*stratumAnswerConn
	logs       *stratumAnswerLogs
	nonces     map[string]string
	eventsSeen int
}

func (r *stratumAnswerRun) connection(name string) *stratumAnswerConn {
	if c, ok := r.conns[name]; ok {
		return c
	}
	conn, err := net.Dial("tcp", r.server)
	if err != nil {
		r.t.Fatal(err)
	}
	c := &stratumAnswerConn{name: name, conn: conn, lines: make(chan string, 1024)}
	go c.read()
	r.conns[name] = c
	return c
}

// masked writes a line with its blob left out, and keeps the facts of the
// blob that do not change.
func (r *stratumAnswerRun) masked(line string, step *stratumAnswerStep) string {
	return stratumAnswerBlobPattern.ReplaceAllStringFunc(line, func(found string) string {
		blob := stratumAnswerBlobPattern.FindStringSubmatch(found)[1]
		fact := stratumAnswerBlob{Length: len(blob)}
		if len(blob) >= 2 {
			fact.First = blob[:2]
		}
		if len(blob) >= 8 {
			fact.Last = blob[len(blob)-8:]
		}
		step.Blobs = append(step.Blobs, fact)
		return `"blob":"<blob>"`
	})
}

// nonce finds a nonce for a job as the Go test's fakeMiner.search does: the
// first that is good, or the first that is not. The hashes of a batch of
// nonces are worked out together, and the first that fits is taken, so the
// answer is the same.
func (r *stratumAnswerRun) nonce(job stratumAnswerJob, kind string) string {
	name := job.ID + "|" + kind
	if known, ok := r.nonces[name]; ok {
		return known
	}
	blob, err := hex.DecodeString(job.Blob)
	if err != nil || len(blob) != powBlobSize {
		r.t.Fatalf("the blob should be %d bytes, got %q", powBlobSize, job.Blob)
	}
	key, _ := hex.DecodeString(job.Seed)
	targetBytes, _ := hex.DecodeString(job.Target)
	if len(targetBytes) != 8 {
		r.t.Fatalf("the target should be 8 bytes, got %q", job.Target)
	}
	var target uint64
	for i, b := range targetBytes {
		target |= uint64(b) << (8 * uint(i))
	}
	start, batch := uint32(0), 8
	for start < 100000 {
		blobs := make([][]byte, batch)
		for i := range blobs {
			nonce := start + uint32(i)
			one := append([]byte(nil), blob...)
			one[39], one[40], one[41], one[42] = byte(nonce), byte(nonce>>8), byte(nonce>>16), byte(nonce>>24)
			blobs[i] = one
		}
		works, ok := randomXVerifyTogether(key, blobs, 16)
		if !ok {
			r.t.Fatal("RandomX failed")
		}
		for i, work := range works {
			top, _ := strconv.ParseUint(work[:16], 16, 64)
			good := top < target
			text := hex.EncodeToString(blobs[i][39:43])
			fits := false
			switch kind {
			case "good":
				fits = good
			case "bad":
				fits = !good
			case "letters":
				fits = !good && strings.ContainsAny(text, "abcdef")
			}
			if fits {
				r.nonces[name] = text
				return text
			}
		}
		start += uint32(batch)
		if batch < 256 {
			batch *= 2
		}
	}
	r.t.Fatalf("no %s nonce found for job %s", kind, job.ID)
	return ""
}

// fill puts the facts of a conversation in a line where it has placeholders.
func (r *stratumAnswerRun) fill(c *stratumAnswerConn, text string) string {
	return stratumAnswerHolderPattern.ReplaceAllStringFunc(text, func(found string) string {
		parts := stratumAnswerHolderPattern.FindStringSubmatch(found)
		if parts[1] == "session" {
			return c.session
		}
		pick := len(c.jobs) - 1
		if parts[2] != "" {
			number, _ := strconv.Atoi(parts[2])
			pick = number - 1
		}
		if pick < 0 || pick >= len(c.jobs) {
			r.t.Fatalf("%s: no job to fill %s from", c.name, found)
		}
		job := c.jobs[pick]
		switch parts[1] {
		case "job":
			return job.ID
		case "good nonce":
			return r.nonce(job, "good")
		case "bad nonce":
			return r.nonce(job, "bad")
		default:
			return strings.ToUpper(r.nonce(job, "letters"))
		}
	})
}

// takeIn deals with one line that came from the server. It says whether it
// was an answer to a request.
func (r *stratumAnswerRun) takeIn(c *stratumAnswerConn, step *stratumAnswerStep, line string) bool {
	if stratumAnswerIsPush(line) {
		c.queue = append(c.queue, line)
		return false
	}
	if job, session, found := stratumAnswerJobIn(line, false); found {
		c.remember(job, session)
	}
	step.Replies = append(step.Replies, r.masked(line, step))
	return true
}

// gather waits for so many answers, and then for a moment to see whether the
// server hangs up.
func (r *stratumAnswerRun) gather(c *stratumAnswerConn, step *stratumAnswerStep, expect int, wait time.Duration) {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for got := 0; got < expect; {
		select {
		case line, ok := <-c.lines:
			if !ok {
				c.dead, step.Closed = true, true
				return
			}
			if r.takeIn(c, step, line) {
				got++
			}
		case <-timer.C:
			step.Silent = true
			return
		}
	}
	for {
		select {
		case line, ok := <-c.lines:
			if !ok {
				c.dead, step.Closed = true, true
				return
			}
			r.takeIn(c, step, line)
		case <-time.After(200 * time.Millisecond):
			return
		}
	}
}

func (r *stratumAnswerRun) waitForPush(c *stratumAnswerConn, step *stratumAnswerStep) {
	last := int64(0)
	if len(c.jobs) > 0 {
		last = c.jobs[len(c.jobs)-1].Height
	}
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	for {
		var line string
		if len(c.queue) > 0 {
			line, c.queue = c.queue[0], c.queue[1:]
		} else {
			select {
			case got, ok := <-c.lines:
				if !ok {
					c.dead, step.Closed = true, true
					return
				}
				line = got
			case <-timer.C:
				step.Silent = true
				return
			}
		}
		if stratumAnswerIsPush(line) {
			if job, _, found := stratumAnswerJobIn(line, true); found && job.Height > last {
				c.remember(job, "")
				step.Pushed = r.masked(line, step)
				return
			}
			continue
		}
		r.takeIn(c, step, line)
	}
}

func (r *stratumAnswerRun) play(step *stratumAnswerStep) {
	step.Replies, step.Blobs, step.Logged, step.Announced, step.Solved = []string{}, []stratumAnswerBlob{}, []string{}, []string{}, []int64{}
	settle := 60 * time.Millisecond
	switch step.Do {
	case "send":
		c := r.connection(step.Conn)
		line := r.fill(c, step.Send)
		if c.dead {
			step.Closed = true
			break
		}
		data := line
		if !step.NoNewline {
			data += "\n"
		}
		_, _ = c.conn.Write([]byte(data))
		if tcp, ok := c.conn.(*net.TCPConn); ok && step.EndSending {
			_ = tcp.CloseWrite()
		}
		expect := step.Expect
		if expect == 0 {
			expect = 1
		}
		wait := 6 * time.Second
		if strings.Contains(line, `"submit"`) {
			wait = 40 * time.Second
		}
		r.gather(c, step, expect, wait)
	case "wait_for_push":
		r.waitForPush(r.connection(step.Conn), step)
	case "close":
		c := r.connection(step.Conn)
		_ = c.conn.Close()
		c.dead = true
		settle = 150 * time.Millisecond
	case "sleep":
		time.Sleep(time.Duration(step.Value) * time.Millisecond)
		if step.Conn != "" {
			r.gather(r.connection(step.Conn), step, 0, time.Second)
		}
	case "set":
		switch step.Variable {
		case "IsSyncingActive":
			atomic.StoreInt32(&IsSyncingActive, int32(step.Value))
		case "MiningHoldActive":
			atomic.StoreInt32(&MiningHoldActive, int32(step.Value))
		case "stratumJobAtMostEvery":
			stratumJobAtMostEvery = time.Duration(step.Value) * time.Millisecond
		case "stratumLoginWithin":
			stratumLoginWithin = time.Duration(step.Value) * time.Millisecond
		default:
			r.t.Fatalf("no variable called %s", step.Variable)
		}
	default:
		r.t.Fatalf("no step called %s", step.Do)
	}
	time.Sleep(settle)
	step.Miners = atomic.LoadInt32(&externalMinersConnected)
	StateMutex.RLock()
	step.Height = GetLatestBlockInternal().Index
	StateMutex.RUnlock()
	for _, line := range r.logs.take() {
		step.Logged = append(step.Logged, stratumAnswerPortHidden(line))
	}
	logMutex.Lock()
	events := append([]string(nil), liveTerminalEventLogs[r.eventsSeen:]...)
	r.eventsSeen = len(liveTerminalEventLogs)
	logMutex.Unlock()
	for _, event := range events {
		if solved := stratumAnswerSolvedPattern.FindStringSubmatch(event); solved != nil {
			height, _ := strconv.ParseInt(solved[1], 10, 64)
			step.Solved = append(step.Solved, height)
			continue
		}
		step.Announced = append(step.Announced, stratumAnswerPortHidden(stratumAnswerTimePattern.ReplaceAllString(event, "")))
	}
}

// stratumAnswerPlay plays one script on a fresh chain.
func stratumAnswerPlay(t *testing.T, script *stratumAnswerScript, logs *stratumAnswerLogs) {
	t.Run(script.Name, func(t *testing.T) {
		t.Chdir(t.TempDir())
		startRandomXChain(t, []PowEra{{FromHeight: 1, Algorithm: PowRandomX, MinDifficulty: 32}})
		Params.HeartbeatInitialDifficulty = 32
		atomic.StoreInt64(&stratumSerial, 0)
		atomic.StoreInt32(&externalMinersConnected, 0)
		atomic.StoreInt32(&IsSyncingActive, 0)
		atomic.StoreInt32(&MiningHoldActive, 0)
		stratumJobAtMostEvery, stratumLoginWithin = time.Second, 30*time.Second
		CustomMinerAddress = testAddress("the-node")
		poolConnections.Lock()
		poolConnections.byHost, poolConnections.all = make(map[string]int), 0
		poolConnections.Unlock()
		poolStrikes.Lock()
		poolStrikes.byHost = make(map[string]poolStrikeCount)
		poolStrikes.Unlock()
		logMutex.Lock()
		liveTerminalEventLogs = nil
		logMutex.Unlock()
		logs.take()
		server := startWorkServerForTest(t)
		run := &stratumAnswerRun{t: t, server: server, conns: make(map[string]*stratumAnswerConn), logs: logs, nonces: make(map[string]string)}
		t.Cleanup(func() {
			for _, c := range run.conns {
				_ = c.conn.Close()
			}
			atomic.StoreInt32(&IsSyncingActive, 0)
			atomic.StoreInt32(&MiningHoldActive, 0)
		})
		for _, step := range script.Steps {
			run.play(step)
		}
	})
}

// ---------------------------------------------------------------------------
// The lines a miner sends, and the scripts
// ---------------------------------------------------------------------------

func stratumAnswerLogin(id int, login string) string {
	text, _ := json.Marshal(login)
	return fmt.Sprintf(`{"id":%d,"jsonrpc":"2.0","method":"login","params":{"login":%s,"pass":"x","agent":"test"}}`, id, text)
}

func stratumAnswerLoginParams(params string) string {
	return `{"id":1,"jsonrpc":"2.0","method":"login","params":` + params + `}`
}

func stratumAnswerSubmit(id int, session, job, nonce string) string {
	return fmt.Sprintf(`{"id":%d,"jsonrpc":"2.0","method":"submit","params":{"id":"%s","job_id":"%s","nonce":"%s","result":"%s"}}`, id, session, job, nonce, strings.Repeat("0", 64))
}

func stratumAnswerSubmitParams(id int, params string) string {
	return fmt.Sprintf(`{"id":%d,"jsonrpc":"2.0","method":"submit","params":%s}`, id, params)
}

func stratumAnswerGetJob(id int) string {
	return fmt.Sprintf(`{"id":%d,"jsonrpc":"2.0","method":"getjob","params":{"id":"x"}}`, id)
}

func stratumAnswerKeepAlive(id int) string {
	return fmt.Sprintf(`{"id":%d,"jsonrpc":"2.0","method":"keepalived"}`, id)
}

// stratumAnswerPadded is a well-formed request of exactly this many bytes
// (not counting the newline), with a long unknown field.
func stratumAnswerPadded(total int) string {
	prefix, suffix := `{"id":1,"method":"keepalived","pad":"`, `"}`
	return prefix + strings.Repeat("x", total-len(prefix)-len(suffix)) + suffix
}

func stratumAnswerSend(conn, line string) *stratumAnswerStep {
	return &stratumAnswerStep{Conn: conn, Do: "send", Send: line}
}

func stratumAnswerSendAndExpect(conn, line string, expect int) *stratumAnswerStep {
	return &stratumAnswerStep{Conn: conn, Do: "send", Send: line, Expect: expect}
}

func stratumAnswerWaitForPush(conn string) *stratumAnswerStep {
	return &stratumAnswerStep{Conn: conn, Do: "wait_for_push"}
}

func stratumAnswerHangUp(conn string) *stratumAnswerStep {
	return &stratumAnswerStep{Conn: conn, Do: "close"}
}

func stratumAnswerSet(variable string, value int64) *stratumAnswerStep {
	return &stratumAnswerStep{Do: "set", Variable: variable, Value: value}
}

func stratumAnswerSleep(conn string, milliseconds int64) *stratumAnswerStep {
	return &stratumAnswerStep{Conn: conn, Do: "sleep", Value: milliseconds}
}

func stratumAnswerScripts() []*stratumAnswerScript {
	external, another := testAddress("external"), testAddress("another-miner")
	var scripts []*stratumAnswerScript
	add := func(name, about string, steps ...*stratumAnswerStep) *stratumAnswerScript {
		script := &stratumAnswerScript{Name: name, About: about, Steps: steps}
		scripts = append(scripts, script)
		return script
	}

	// 1. The Go test TestExternalMinerFindsABlock.
	add("an external miner finds two blocks", "the Go test TestExternalMinerFindsABlock as a script",
		stratumAnswerSend("m", stratumAnswerLogin(1, external+".rig1")),
		stratumAnswerSend("m", stratumAnswerSubmit(2, "<session>", "<job>", "<bad nonce>")),
		stratumAnswerSend("m", stratumAnswerSubmit(3, "<session>", "no-such-job", "00000000")),
		stratumAnswerSend("m", stratumAnswerSubmit(4, "<session>", "<job>", "<good nonce>")),
		stratumAnswerSend("m", stratumAnswerSubmit(5, "<session>", "<job>", "<good nonce>")),
		stratumAnswerWaitForPush("m"),
		stratumAnswerSend("m", stratumAnswerSubmit(6, "<session>", "<job>", "<good nonce>")),
		stratumAnswerHangUp("m"),
	)

	// 2. What a login may look like.
	var logins []*stratumAnswerStep
	loginForm := func(line string) {
		name := fmt.Sprintf("c%02d", len(logins)/2+1)
		logins = append(logins, stratumAnswerSend(name, line), stratumAnswerHangUp(name))
	}
	loginForm(stratumAnswerLogin(1, external))
	loginForm(stratumAnswerLogin(1, external+".rig1"))
	loginForm(stratumAnswerLogin(1, external+"+tag"))
	loginForm(stratumAnswerLogin(1, "  "+external+"  "))
	loginForm(stratumAnswerLogin(1, ".rig"))
	loginForm(stratumAnswerLoginParams(`{"pass":"x"}`))
	loginForm(stratumAnswerLoginParams(`["` + external + `"]`))
	loginForm(`{"id":1,"jsonrpc":"2.0","method":"login"}`)
	loginForm(stratumAnswerLoginParams(`null`))
	loginForm(stratumAnswerLoginParams(`{"login":12345}`))
	loginForm(stratumAnswerLoginParams(`{"login":5,"login":"` + external + `"}`))
	loginForm(stratumAnswerLoginParams(`{"login":"` + external + `","login":5}`))
	loginForm(stratumAnswerLoginParams(`{"LOGIN":"` + external + `"}`))
	loginForm(stratumAnswerLogin(1, external[:len(external)-1]+"0"))
	loginForm(stratumAnswerLogin(1, "CVN_"+strings.ToUpper(external[4:])))
	loginForm(stratumAnswerLogin(1, "not-an-address"))
	loginForm(stratumAnswerLogin(1, external+"."))
	loginForm(stratumAnswerLogin(1, "+"+external))
	loginForm(stratumAnswerLoginParams(`{"login":null}`))
	loginForm(stratumAnswerLoginParams(`"` + external + `"`))
	loginForm(stratumAnswerLogin(1, external+" x"))
	loginForm(stratumAnswerLogin(1, "\t"+external+"\n"))
	add("what a login may look like", "each form of login on a connection of its own", logins...)

	// 3. What an id may look like.
	var ids []*stratumAnswerStep
	for _, id := range []string{
		`1`, `1.0`, `1e2`, `"text"`, `"a<b>&c"`, `null`, ``, `{ "a" : [ 1 , 2 ] }`, `[1,2]`, `true`,
		"\"x\xe2\x80\xa8y\"", "\"x\xe2\x80\xa9y\"", `-0`, `12345678901234567890`, `0.5E-3`, `"line\nbreak"`,
		`"he said \"hi\""`, ` 7 `, `"tab\tx"`,
	} {
		line := `{"id":` + id + `,"method":"keepalived"}`
		if id == `` {
			line = `{"method":"keepalived"}`
		}
		ids = append(ids, stratumAnswerSend("c", line))
	}
	add("what an id may look like", "requests for a sign of life with each form of id, on one connection", ids...)

	// 4. What a line may look like.
	var shapes []*stratumAnswerStep
	shape := func(line string) *stratumAnswerStep {
		step := stratumAnswerSend(fmt.Sprintf("l%02d", len(shapes)+1), line)
		shapes = append(shapes, step)
		return step
	}
	for _, line := range []string{
		`null`, `{}`, `[]`, `42`, ``, `this is not json`, `{"id":1,"method":5}`, `{"id":1,"method":null}`,
		`{"id":1,"Method":"keepalived"}`, `{"id":1,"method":"nonsense"}`, `{"id":1,"method":"KEEPALIVED"}`,
		`{"id":1,"method":"keepalived"}` + "\r", `{"id":01,"method":"keepalived"}`, `{"id":1,"method":"keepalived"} x`,
		"\xef\xbb\xbf" + `{"id":1,"method":"keepalived"}`, `   {"id":1,"method":"keepalived"}   `, "\r",
		`{"id":1,"method":"keepalived","method":"getjob"}`, `{"id":1,"method":"login","method":"keepalived"}`,
	} {
		shape(line)
	}
	shape(`{"id":1,"method":"keepalived"}` + "\n" + `{"id":2,"method":"keepalived"}`).Expect = 2
	last := shape(`{"id":1,"method":"keepalived"}`)
	last.NoNewline, last.EndSending = true, true
	shape(stratumAnswerPadded(16383))
	shape(stratumAnswerPadded(16384))
	shape(stratumAnswerPadded(40000))
	add("what a line may look like", "lines of every shape, each on a connection of its own", shapes...)

	// 5. Before logging in.
	add("before logging in", "a sign of life, work, and a nonce from a connection that has not logged in",
		stratumAnswerSend("n", stratumAnswerKeepAlive(1)),
		stratumAnswerSend("n", stratumAnswerGetJob(2)),
		stratumAnswerSend("n", stratumAnswerGetJob(3)),
		stratumAnswerSend("n", stratumAnswerLogin(4, external)),
		stratumAnswerSend("n", stratumAnswerGetJob(5)),
		stratumAnswerSend("m", stratumAnswerSubmitParams(6, `{"job_id":"1","nonce":"00000000"}`)),
		stratumAnswerHangUp("n"),
	)

	// 6. Logged in: again, as another, and for work, with work asked for at
	// most once a second (the default), and with no such limit.
	add("logging in again and asking for work at once", "with work built at most once a second",
		stratumAnswerSend("c", stratumAnswerLogin(1, external)),
		stratumAnswerSend("c", stratumAnswerLogin(2, external)),
		stratumAnswerSend("c", stratumAnswerLogin(3, external+".other")),
		stratumAnswerSend("c", stratumAnswerLogin(4, another)),
		stratumAnswerSend("c", stratumAnswerGetJob(5)),
		stratumAnswerSend("c", stratumAnswerKeepAlive(6)),
		stratumAnswerSend("c", stratumAnswerLogin(7, "not-an-address")),
		stratumAnswerHangUp("c"),
	)
	add("fresh work every time", "with work built at every request",
		stratumAnswerSet("stratumJobAtMostEvery", 0),
		stratumAnswerSend("c", stratumAnswerLogin(1, external)),
		stratumAnswerSend("c", stratumAnswerGetJob(2)),
		stratumAnswerSend("c", stratumAnswerGetJob(3)),
		stratumAnswerSend("c", stratumAnswerGetJob(4)),
		stratumAnswerSend("c", stratumAnswerLogin(5, external)),
		stratumAnswerSend("c", stratumAnswerGetJob(6)),
		stratumAnswerSend("c", stratumAnswerLogin(7, another)),
		stratumAnswerSend("c", stratumAnswerKeepAlive(8)),
		stratumAnswerHangUp("c"),
	)

	// 7. Nonces.
	nonceSteps := []*stratumAnswerStep{
		stratumAnswerSet("stratumJobAtMostEvery", 0),
		stratumAnswerSend("m", stratumAnswerLogin(1, external)),
		stratumAnswerSend("m", `{"id":2,"jsonrpc":"2.0","method":"submit"}`),
		stratumAnswerSend("m", stratumAnswerSubmitParams(3, `["<job>","00000000"]`)),
		stratumAnswerSend("m", stratumAnswerSubmitParams(4, `{"job_id":"no-such-job","nonce":"00000000"}`)),
		stratumAnswerSend("m", stratumAnswerSubmitParams(5, `{"job_id":1,"nonce":"00000000"}`)),
		stratumAnswerSend("m", stratumAnswerSubmit(6, "<session>", "<job>", "zzzzzzzz")),
		stratumAnswerSend("m", stratumAnswerSubmit(7, "<session>", "<job>", "000000")),
		stratumAnswerSend("m", stratumAnswerSubmit(8, "<session>", "<job>", "0000000000")),
		stratumAnswerSend("m", stratumAnswerSubmit(9, "<session>", "<job>", "0000000")),
		stratumAnswerSend("m", stratumAnswerSubmit(10, "<session>", "<job>", "")),
		stratumAnswerSend("m", stratumAnswerSubmitParams(11, `{"job_id":"<job>","nonce":5}`)),
		stratumAnswerSend("m", stratumAnswerSubmit(12, "<session>", "<job>", "<bad nonce letters>")),
		stratumAnswerSend("m", stratumAnswerGetJob(13)),
		stratumAnswerSend("m", stratumAnswerSubmit(14, "<session>", "<job 1>", "<good nonce 1>")),
		stratumAnswerWaitForPush("m"),
	}
	for i := 0; i < 9; i++ {
		nonceSteps = append(nonceSteps, stratumAnswerSend("m", stratumAnswerGetJob(20+i)))
	}
	nonceSteps = append(nonceSteps,
		stratumAnswerSend("m", stratumAnswerSubmit(30, "<session>", "<job 1>", "00000000")),
		stratumAnswerSend("m", stratumAnswerSubmit(31, "<session>", "<job 3>", "00000000")),
		stratumAnswerSend("m", stratumAnswerSubmit(32, "<session>", "<job>", "<bad nonce>")),
		stratumAnswerHangUp("m"),
	)
	add("what a nonce may look like", "every way a nonce can be wrong, a good nonce for work that is no longer the newest, and work that is forgotten", nonceSteps...)

	// 8. Thirty answers without the work.
	var thirty []*stratumAnswerStep
	thirty = append(thirty, stratumAnswerSend("m", stratumAnswerLogin(1, external)))
	for i := 0; i < 30; i++ {
		thirty = append(thirty, stratumAnswerSend("m", stratumAnswerSubmit(2+i, "<session>", "<job>", "<bad nonce>")))
	}
	thirty = append(thirty, stratumAnswerSend("m", stratumAnswerKeepAlive(40)))
	add("thirty answers without the work", "the thirtieth is answered and the miner is hung up on", thirty...)

	// 9. The node is not ready.
	add("the node holds back", "a login and a request for work while the miner is held back",
		stratumAnswerSet("stratumJobAtMostEvery", 0),
		stratumAnswerSend("c1", stratumAnswerLogin(1, external)),
		stratumAnswerSet("MiningHoldActive", 1),
		stratumAnswerSend("c1", stratumAnswerGetJob(2)),
		stratumAnswerSend("c2", stratumAnswerLogin(1, another)),
		stratumAnswerSend("c1", stratumAnswerLogin(3, external)),
		stratumAnswerSet("MiningHoldActive", 0),
		stratumAnswerSend("c3", stratumAnswerLogin(1, external)),
		stratumAnswerSend("c3", stratumAnswerGetJob(2)),
		stratumAnswerHangUp("c3"),
	)

	// 10. The node is catching up.
	catching := []*stratumAnswerStep{
		stratumAnswerSet("stratumJobAtMostEvery", 0),
		stratumAnswerSend("c1", stratumAnswerLogin(1, external)),
		stratumAnswerSet("IsSyncingActive", 1),
	}
	for i := 0; i < 31; i++ {
		catching = append(catching, stratumAnswerSend("c1", stratumAnswerSubmit(2+i, "<session>", "<job>", "00000000")))
	}
	catching = append(catching,
		stratumAnswerSend("c2", stratumAnswerLogin(1, another)),
		stratumAnswerSend("c1", stratumAnswerGetJob(40)),
		stratumAnswerSet("IsSyncingActive", 0),
		stratumAnswerSend("c1", stratumAnswerGetJob(41)),
	)
	for i := 0; i < 30; i++ {
		catching = append(catching, stratumAnswerSend("c1", stratumAnswerSubmit(50+i, "<session>", "<job>", "<bad nonce>")))
	}
	add("the node is catching up", "a login refused and a nonce found stale while the node catches up, and not counted as work that is bad", catching...).NeedsCatchingUp = true

	// 11. Two miners.
	add("two miners", "what is announced when the first miner arrives and the last one leaves",
		stratumAnswerSend("c1", stratumAnswerLogin(1, external)),
		stratumAnswerSend("c2", stratumAnswerLogin(1, another)),
		stratumAnswerHangUp("c1"),
		stratumAnswerHangUp("c2"),
		stratumAnswerSend("c3", stratumAnswerLogin(1, external)),
		stratumAnswerHangUp("c3"),
	)

	// 12. The time a connection has to log in.
	add("the time to log in", "a connection that has not logged in is hung up on after the time it has, however much it sends",
		stratumAnswerSet("stratumLoginWithin", 800),
		stratumAnswerSend("c1", stratumAnswerKeepAlive(1)),
		stratumAnswerSend("c2", stratumAnswerLogin(1, external)),
		stratumAnswerSend("c3", stratumAnswerKeepAlive(1)),
		stratumAnswerSend("c3", stratumAnswerKeepAlive(2)),
		stratumAnswerSleep("c1", 1000),
		stratumAnswerSleep("c2", 10),
		stratumAnswerSleep("c3", 10),
		stratumAnswerSend("c2", stratumAnswerKeepAlive(2)),
		stratumAnswerSend("c1", stratumAnswerKeepAlive(3)),
		stratumAnswerHangUp("c2"),
	)
	return scripts
}

// ---------------------------------------------------------------------------
// The limits
// ---------------------------------------------------------------------------

func stratumAnswerLimitCalls(t *testing.T) []*stratumAnswerLimitCall {
	savedAllowed := poolStrikesAllowed
	t.Cleanup(func() { poolStrikesAllowed = savedAllowed })
	poolConnections.Lock()
	poolConnections.byHost, poolConnections.all = make(map[string]int), 0
	poolConnections.Unlock()
	poolStrikes.Lock()
	poolStrikes.byHost = make(map[string]poolStrikeCount)
	poolStrikes.Unlock()

	base := time.Now()
	at := func(seconds int64) time.Time { return base.Add(time.Duration(seconds) * time.Second) }
	var calls []*stratumAnswerLimitCall
	record := func(call *stratumAnswerLimitCall) {
		poolConnections.Lock()
		call.All, call.Held = poolConnections.all, poolConnections.byHost[call.Host]
		poolConnections.Unlock()
		calls = append(calls, call)
	}
	admit := func(host string) bool {
		answer := poolAdmit(host)
		record(&stratumAnswerLimitCall{Do: "admit", Host: host, ReadsClock: true, Answer: answer})
		return answer
	}
	release := func(host string) {
		poolRelease(host)
		record(&stratumAnswerLimitCall{Do: "release", Host: host})
	}
	note := func(host string, seconds int64) {
		record(&stratumAnswerLimitCall{Do: "note_bad_work", Host: host, At: seconds, Answer: poolNoteBadWork(host, at(seconds))})
	}
	struck := func(host string, seconds int64) {
		record(&stratumAnswerLimitCall{Do: "struck_out", Host: host, At: seconds, Answer: poolStruckOut(host, at(seconds))})
	}

	// Connections: 32 from one host and no more, room made by a release,
	// hosts counted apart, a release of a host that holds none, and all of
	// them together.
	for i := 0; i < 32; i++ {
		admit("10.0.0.1")
	}
	admit("10.0.0.1")
	release("10.0.0.1")
	admit("10.0.0.1")
	admit("10.0.0.1")
	admit("10.0.0.2")
	admit("10.0.0.3")
	release("10.0.0.2")
	release("10.0.0.2")
	release("10.0.0.9")
	for i := 0; i < 33; i++ {
		release("10.0.0.1")
	}
	release("10.0.0.3")
	release("10.0.0.3")
	admitted := 0
	for i := 0; i < 2000; i++ {
		if poolAdmit(fmt.Sprintf("far-%d", i)) {
			admitted++
		}
	}
	record(&stratumAnswerLimitCall{Do: "admit_many", Host: "far", Count: 2000, ReadsClock: true, Admitted: admitted, Answer: admitted == 2000})
	admit("late")
	release("far-0")
	admit("late")
	admit("late")
	for i := 0; i < 2000; i++ {
		poolRelease(fmt.Sprintf("far-%d", i))
	}
	record(&stratumAnswerLimitCall{Do: "release_many", Host: "far", Count: 2000})
	release("late")
	release("late")

	// Answers without the work: 99 are not refused and the hundredth is, for
	// ten minutes.
	for i := 0; i < 99; i++ {
		note("20.0.0.1", 0)
	}
	struck("20.0.0.1", 0)
	note("20.0.0.1", 0)
	for _, seconds := range []int64{0, 1, 599, 600, 601} {
		struck("20.0.0.1", seconds)
	}
	admit("20.0.0.1")
	struck("20.0.0.7", 0)
	note("20.0.0.1", 601)
	struck("20.0.0.1", 601)
	// Ninety-nine at the start and the hundredth ten minutes later is still
	// in the same stretch; a second later it is not.
	for i := 0; i < 99; i++ {
		note("20.0.0.2", 0)
	}
	note("20.0.0.2", 600)
	struck("20.0.0.2", 600)
	struck("20.0.0.2", 1199)
	struck("20.0.0.2", 1200)
	for i := 0; i < 99; i++ {
		note("20.0.0.3", 0)
	}
	note("20.0.0.3", 601)
	struck("20.0.0.3", 601)
	// Half before and half after: the count begins again.
	for i := 0; i < 50; i++ {
		note("20.0.0.4", 0)
	}
	for i := 0; i < 50; i++ {
		note("20.0.0.4", 601)
	}
	note("20.0.0.4", 602)
	struck("20.0.0.4", 602)
	note("20.0.0.5", 0)
	note("20.0.0.5", 1200)
	note("20.0.0.6", 5)
	struck("20.0.0.6", 5)

	// Three answers without the work are enough, and a host refused for it
	// is not admitted.
	record(&stratumAnswerLimitCall{Do: "set_strikes_allowed", Value: 3})
	poolStrikesAllowed = 3
	note("30.0.0.1", 0)
	note("30.0.0.1", 0)
	struck("30.0.0.1", 0)
	note("30.0.0.1", 0)
	struck("30.0.0.1", 0)
	admit("30.0.0.1")
	admit("30.0.0.2")
	struck("30.0.0.2", 0)
	release("30.0.0.2")
	// More while refused make the refusal longer.
	note("30.0.0.3", 0)
	note("30.0.0.3", 0)
	note("30.0.0.3", 0)
	note("30.0.0.3", 300)
	struck("30.0.0.3", 700)
	struck("30.0.0.3", 899)
	struck("30.0.0.3", 900)
	// A new stretch forgets a refusal that has not ended.
	note("30.0.0.4", 0)
	note("30.0.0.4", 0)
	note("30.0.0.4", 0)
	note("30.0.0.4", 700)
	struck("30.0.0.4", 700)
	struck("30.0.0.4", 0)
	poolStrikesAllowed = savedAllowed

	// The names the limits keep for an address, and whether it is this
	// machine's.
	for _, host := range []string{
		"1.2.3.4", "::1", "2001:db8:1:2:3:4:5:6", "2001:db8:1:2:ffff:ffff:ffff:ffff", "::ffff:1.2.3.4", "::ffff:127.0.0.1",
		"001.2.3.4", "fe80::1%eth0", "example", "", "[::1]", "127.0.0.1", "::",
	} {
		record(&stratumAnswerLimitCall{Do: "host_key", Host: host, Text: minerAddressKey(host)})
	}
	for _, host := range []string{
		"127.0.0.1", "127.5.5.5", "::1", "::ffff:127.0.0.1", "0.0.0.0", "192.168.1.1", "localhost", "", "::", "[::1]", "2001:db8::1", "::ffff:8.8.8.8",
	} {
		record(&stratumAnswerLimitCall{Do: "is_this_machine", Host: host, Answer: isThisMachine(host)})
	}
	return calls
}

func TestWriteTheWorkServerAnswers(t *testing.T) {
	savedAddress := CustomMinerAddress
	savedEvery, savedWithin := stratumJobAtMostEvery, stratumLoginWithin
	savedSyncing, savedHold := atomic.LoadInt32(&IsSyncingActive), atomic.LoadInt32(&MiningHoldActive)
	savedOutput, savedFlags := log.Writer(), log.Flags()
	logs := &stratumAnswerLogs{}
	log.SetOutput(logs)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(savedOutput)
		log.SetFlags(savedFlags)
		CustomMinerAddress = savedAddress
		stratumJobAtMostEvery, stratumLoginWithin = savedEvery, savedWithin
		atomic.StoreInt32(&IsSyncingActive, savedSyncing)
		atomic.StoreInt32(&MiningHoldActive, savedHold)
	})

	var answers stratumAnswers
	answers.Scripts = stratumAnswerScripts()
	for _, script := range answers.Scripts {
		stratumAnswerPlay(t, script, logs)
	}
	answers.Limits = stratumAnswerLimitCalls(t)

	steps := 0
	for _, script := range answers.Scripts {
		steps += len(script.Steps)
	}
	if t.Failed() || len(answers.Scripts) < 13 || steps < 250 || len(answers.Limits) < 400 {
		t.Fatalf("too little was written: %d scripts, %d steps, %d calls of limits", len(answers.Scripts), steps, len(answers.Limits))
	}
	log.SetOutput(savedOutput)
	log.SetFlags(savedFlags)
	writeAnswerFile(t, "work.json", "What the work server for miners of other makes (stratum.go) says in scripted conversations on a chain mined with RandomX, and the limits it keeps on miners that are not on this machine (poolAdmit, poolRelease, poolNoteBadWork, poolStruckOut in pool.go)", answers)
}
