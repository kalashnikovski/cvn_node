package node

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// MINING_SOFTWARE.md tells authors of mining software how CVN's proof of
// work is put together and gives them values to test against. The tests
// here work every one of those values out again with the program's own
// functions. If the page and the program disagreed, an author who followed
// the page would build a miner whose every answer the network refuses.

func miningPage(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("../MINING_SOFTWARE.md")
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(raw), "\r", "")
}

// miningPageBlock returns the fenced block of the page that follows the
// marker <!-- values: NAME -->.
func miningPageBlock(t *testing.T, name string) string {
	t.Helper()
	page := miningPage(t)
	marker := "<!-- values: " + name + " -->"
	at := strings.Index(page, marker)
	if at < 0 {
		t.Fatalf("MINING_SOFTWARE.md has no block marked %q", marker)
	}
	rest := page[at+len(marker):]
	open := strings.Index(rest, "```")
	if open < 0 {
		t.Fatalf("no fenced block follows %q", marker)
	}
	rest = rest[open:]
	rest = rest[strings.Index(rest, "\n")+1:]
	end := strings.Index(rest, "```")
	if end < 0 {
		t.Fatalf("the block after %q is not closed", marker)
	}
	return rest[:end]
}

// miningPageValues reads such a block as groups of lines, the groups set
// apart by empty lines. A line is a name and a value, `perLine` times over.
func miningPageValues(t *testing.T, name string, perLine int) []map[string]string {
	t.Helper()
	var groups []map[string]string
	group := map[string]string{}
	for _, line := range strings.Split(miningPageBlock(t, name), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			if len(group) > 0 {
				groups = append(groups, group)
				group = map[string]string{}
			}
			continue
		}
		if len(fields) != 2*perLine {
			t.Fatalf("block %q: the line %q does not hold %d name and value pairs", name, line, perLine)
		}
		for i := 0; i < len(fields); i += 2 {
			group[fields[i]] = fields[i+1]
		}
		if perLine > 1 {
			// One line is one group.
			groups = append(groups, group)
			group = map[string]string{}
		}
	}
	if len(group) > 0 {
		groups = append(groups, group)
	}
	if len(groups) == 0 {
		t.Fatalf("block %q of MINING_SOFTWARE.md is empty", name)
	}
	return groups
}

func pageNumber(t *testing.T, text string) int64 {
	t.Helper()
	n, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		t.Fatalf("MINING_SOFTWARE.md: %q is not a number", text)
	}
	return n
}

// pageWork gives the work value of a blob under a key, both as hex, and the
// RandomX hash it stands for: the same bytes in the opposite order.
func pageWork(t *testing.T, keyHex, blobHex string) (work, hash string) {
	t.Helper()
	key, keyErr := hex.DecodeString(keyHex)
	blob, blobErr := hex.DecodeString(blobHex)
	if keyErr != nil || blobErr != nil || len(key) != 32 || len(blob) != powBlobSize {
		t.Fatalf("MINING_SOFTWARE.md: a key must be 32 bytes of hex and a blob %d", powBlobSize)
	}
	work, ok := randomXVerify(key, blob)
	if !ok {
		t.Fatal("no RandomX engine could be made")
	}
	raw, _ := hex.DecodeString(work)
	for i, j := 0, len(raw)-1; i < j; i, j = i+1, j-1 {
		raw[i], raw[j] = raw[j], raw[i]
	}
	return work, hex.EncodeToString(raw)
}

func TestTheMiningSoftwarePageGivesTheKeyBlockTheProgramUses(t *testing.T) {
	for _, network := range []string{"devnet", "cvn_testnet"} {
		onNetwork(t, network)
		groups := miningPageValues(t, "key heights", 2)
		if len(groups) < 6 {
			t.Fatalf("the page gives %d heights, expected at least 6", len(groups))
		}
		for _, group := range groups {
			height, want := pageNumber(t, group["height"]), pageNumber(t, group["key_block"])
			if got := powKeyHeight(height); got != want {
				t.Errorf("%s: the page says the key for block %d is block %d; the program uses block %d", network, height, want, got)
			}
		}
		// The rule in words: 1,920 blocks between changes, and a key block
		// more than 100 blocks old.
		if Params.KeyEpochBlocks != 1920 || Params.KeyLagBlocks != 100 {
			t.Errorf("%s: the key changes every %d blocks and trails by %d; MINING_SOFTWARE.md says 1,920 and 100", network, Params.KeyEpochBlocks, Params.KeyLagBlocks)
		}
	}
}

func TestTheMiningSoftwarePageBuildsTheBlobTheProgramHashes(t *testing.T) {
	if powBlobSize != 43 || powBlobNonceOffset != 39 {
		t.Fatalf("the blob is %d bytes with its nonce at %d; MINING_SOFTWARE.md says 43 and 39", powBlobSize, powBlobNonceOffset)
	}
	groups := miningPageValues(t, "blobs", 1)
	if len(groups) < 4 {
		t.Fatalf("the page gives %d blobs, expected at least 4", len(groups))
	}
	for _, group := range groups {
		nonce := pageNumber(t, group["nonce"])
		if nonce < 0 || nonce >= powNonceLimit {
			t.Fatalf("the page gives a nonce outside four bytes: %d", nonce)
		}
		blob, ok := powBlob(group["identifier"], uint32(nonce))
		if !ok || hex.EncodeToString(blob) != group["blob"] {
			t.Errorf("identifier %s, nonce %d: the page says the blob is %s; the program makes %s", group["identifier"], nonce, group["blob"], hex.EncodeToString(blob))
		}
	}
}

func TestTheMiningSoftwarePageGivesTheTargetsTheProgramUses(t *testing.T) {
	groups := miningPageValues(t, "targets", 1)
	if len(groups) < 4 {
		t.Fatalf("the page gives %d targets, expected at least 4", len(groups))
	}
	for _, group := range groups {
		difficulty := int(pageNumber(t, group["difficulty"]))
		if got := HeartbeatTargetHex(difficulty); got != group["target"] {
			t.Errorf("difficulty %d: the page says the target is %s; the program uses %s", difficulty, group["target"], got)
		}
		if got := stratumTargetHex(difficulty); got != group["job_target"] {
			t.Errorf("difficulty %d: the page says a job's target is %s; the work server sends %s", difficulty, group["job_target"], got)
		}
	}
}

func TestTheMiningSoftwarePageGivesTheHashesTheProgramWorksOut(t *testing.T) {
	onNetwork(t, "devnet")
	groups := miningPageValues(t, "proofs", 1)
	if len(groups) < 4 {
		t.Fatalf("the page gives %d hashes of blobs, expected at least 4", len(groups))
	}
	keys := map[string]bool{}
	for _, group := range groups {
		keys[group["key"]] = true
		work, hash := pageWork(t, group["key"], group["blob"])
		if work != group["work"] || hash != group["hash"] {
			t.Errorf("key %s, blob %s:\n  the page says hash %s, work %s\n  the program gives hash %s, work %s",
				group["key"], group["blob"], group["hash"], group["work"], hash, work)
		}
	}
	if len(keys) < 2 {
		t.Error("the page should give hashes under at least two keys, so that a miner that ignores the key is caught")
	}
}

func TestTheWorkedJobOnTheMiningSoftwarePageIsJudgedAsThePageSays(t *testing.T) {
	onNetwork(t, "devnet")
	groups := miningPageValues(t, "worked", 1)
	sawGood, sawBad := false, false
	for _, group := range groups {
		difficulty := int(pageNumber(t, group["difficulty"]))
		nonce := pageNumber(t, group["nonce"])
		blob, ok := powBlob(group["identifier"], uint32(nonce))
		if !ok || hex.EncodeToString(blob) != group["blob"] {
			t.Fatalf("nonce %d: the page's blob is not the one the program makes", nonce)
		}
		// What a miner hands in: the four nonce bytes as they sit in the blob.
		if got := hex.EncodeToString(blob[powBlobNonceOffset:]); got != group["submitted"] {
			t.Errorf("nonce %d is handed in as %s; the page says %s", nonce, got, group["submitted"])
		}
		work, hash := pageWork(t, group["key"], group["blob"])
		if work != group["work"] || hash != group["hash"] {
			t.Errorf("nonce %d: the page says hash %s, work %s; the program gives hash %s, work %s", nonce, group["hash"], group["work"], hash, work)
		}
		target := HeartbeatTargetHex(difficulty)
		if target != group["target"] {
			t.Errorf("difficulty %d: the page says the target is %s; the program uses %s", difficulty, group["target"], target)
		}
		// The comparison the node makes (blockProofJudged).
		good := work <= target
		if (group["good"] == "yes") != good || (group["good"] != "yes" && group["good"] != "no") {
			t.Errorf("nonce %d: the page says good=%s; the program's check says %v", nonce, group["good"], good)
		}
		if good {
			sawGood = true
			// The page says this is the first nonce that meets the target.
			for earlier := int64(0); earlier < nonce; earlier++ {
				earlierBlob, _ := powBlob(group["identifier"], uint32(earlier))
				if earlierWork, _ := pageWork(t, group["key"], hex.EncodeToString(earlierBlob)); earlierWork <= target {
					t.Errorf("the page says nonce %d is the first that meets the target; nonce %d does", nonce, earlier)
					break
				}
			}
		} else {
			sawBad = true
		}
	}
	if !sawGood || !sawBad {
		t.Error("the page should show one nonce that meets the target and one that does not")
	}
}

func TestTheJobOnTheMiningSoftwarePageIsWhatTheWorkServerSends(t *testing.T) {
	var answer struct {
		Result struct {
			Job        map[string]interface{} `json:"job"`
			Extensions []string               `json:"extensions"`
			Status     string                 `json:"status"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(miningPageBlock(t, "job")), &answer); err != nil {
		t.Fatalf("the job on the page is not JSON: %v", err)
	}
	// The same job, as the work server describes it: the worked example's
	// key and identifier at its difficulty.
	worked := miningPageValues(t, "worked", 1)[0]
	key, _ := hex.DecodeString(worked["key"])
	job := &stratumJob{
		id:         "1",
		commitment: worked["identifier"],
		key:        key,
		template:   Block{Index: 1, Difficulty: int(pageNumber(t, worked["difficulty"]))},
	}
	sent := map[string]interface{}{}
	raw, _ := json.Marshal(job.describe())
	_ = json.Unmarshal(raw, &sent)
	if len(sent) != len(answer.Result.Job) {
		t.Errorf("the work server sends %d fields in a job; the page shows %d", len(sent), len(answer.Result.Job))
	}
	for name, value := range sent {
		if answer.Result.Job[name] != value {
			t.Errorf("job field %q: the work server sends %v; the page shows %v", name, value, answer.Result.Job[name])
		}
	}
	if answer.Result.Status != "OK" || len(answer.Result.Extensions) != 1 || answer.Result.Extensions[0] != "algo" {
		t.Error("the page's answer to a login does not carry the status and extensions the work server sends")
	}
}

func TestTheMiningSoftwarePageStatesTheWorkServersPortsAndLimits(t *testing.T) {
	page := miningPage(t)
	for what, text := range map[string]string{
		"the CVN Testnet's work port":         "| CVN Testnet | " + strconv.Itoa(cvnTestnetParams.StratumPort) + " |",
		"the development network's work port": "| Development network | " + strconv.Itoa(devnetParams.StratumPort) + " |",
		"the answer to work that falls short": "`" + stratumBadWork + "`",
	} {
		if !strings.Contains(page, text) {
			t.Errorf("MINING_SOFTWARE.md does not state %s: %s", what, text)
		}
	}
	// Figures the page states in words. If one of these changes, the page
	// changes with it.
	if stratumJobRefresh != 15*time.Second || stratumJobsKept != 8 || stratumLineLimit != 16*1024 ||
		stratumIdleTimeout != 10*time.Minute || stratumBadWorkLimit != 30 {
		t.Error("a limit of the work server differs from what MINING_SOFTWARE.md says: new work at least every 15 seconds, the last eight jobs kept, lines of at most 16 KB, ten minutes of silence, thirty answers without the work")
	}
}
