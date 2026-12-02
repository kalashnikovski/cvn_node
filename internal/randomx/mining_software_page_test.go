package randomx

import (
	"encoding/hex"
	"os"
	"strconv"
	"strings"
	"testing"
)

// MINING_SOFTWARE.md gives authors of mining software keys, inputs and the
// hashes they must give, so that they can test an engine of their own. The
// tests here work each of them out again with this engine. A page that said
// something this engine does not compute would send every such author
// looking for a fault that is not in their program.
//
// The page gives two hashes for each key and input: CVN's, and the one
// RandomX's published settings give. This file has no build tag, so the
// ordinary build checks the first and the build with the published settings
// (-tags randomx_reference) checks the second.

// miningPageBlock returns the fenced block of MINING_SOFTWARE.md that follows
// the marker <!-- values: NAME -->.
func miningPageBlock(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile("../../MINING_SOFTWARE.md")
	if err != nil {
		t.Fatal(err)
	}
	page := strings.ReplaceAll(string(raw), "\r", "")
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

// miningPageValues reads such a block as groups of lines, each line a name
// and a value, the groups set apart by empty lines.
func miningPageValues(t *testing.T, name string) []map[string]string {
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
		if len(fields) != 2 {
			t.Fatalf("block %q: the line %q is not a name and a value", name, line)
		}
		group[fields[0]] = fields[1]
	}
	if len(group) > 0 {
		groups = append(groups, group)
	}
	return groups
}

// withCommas writes a number the way the page does: 33,424,704.
func withCommas(n uint64) string {
	digits := strconv.FormatUint(n, 10)
	for at := len(digits) - 3; at > 0; at -= 3 {
		digits = digits[:at] + "," + digits[at:]
	}
	return digits
}

func TestTheMiningSoftwarePageGivesTheHashesThisEngineGives(t *testing.T) {
	// Which of the page's two columns this build must reproduce.
	column := "cvn"
	if RANDOMX_ARGON_SALT == "RandomX\x03" {
		column = "standard"
	}
	groups := miningPageValues(t, "engine")
	if len(groups) < 5 {
		t.Fatalf("the page gives %d engine values, expected at least 5", len(groups))
	}

	flags := GetFlags()
	cache, err := NewCache(flags)
	if err != nil {
		t.Fatal(err)
	}
	defer cache.Close()

	currentKey := ""
	var vm *VM
	for i, group := range groups {
		key, keyErr := hex.DecodeString(group["key"])
		input, inputErr := hex.DecodeString(group["input"])
		if keyErr != nil || inputErr != nil || len(key) == 0 || len(input) == 0 {
			t.Fatalf("engine value %d: the key or the input is not hex", i+1)
		}
		if len(group["cvn"]) != 64 || len(group["standard"]) != 64 {
			t.Fatalf("engine value %d: it must give both hashes, each 64 hex digits", i+1)
		}
		if group["cvn"] == group["standard"] {
			t.Errorf("engine value %d: the page gives the same hash for CVN as for published RandomX", i+1)
		}
		if group["key"] != currentKey {
			if vm != nil {
				vm.Close()
			}
			cache.Init(key)
			if vm, err = NewVM(flags, cache, nil); err != nil {
				t.Fatal(err)
			}
			currentKey = group["key"]
		}
		var output [RANDOMX_HASH_SIZE]byte
		vm.CalculateHash(input, &output)
		if got := hex.EncodeToString(output[:]); got != group[column] {
			t.Errorf("engine value %d (%s): the page says %s, this engine gives %s", i+1, column, group[column], got)
		}
	}
	if vm != nil {
		vm.Close()
	}
}

func TestTheMiningSoftwarePageStatesTheSettingsThisEngineIsBuiltWith(t *testing.T) {
	raw, err := os.ReadFile("../../MINING_SOFTWARE.md")
	if err != nil {
		t.Fatal(err)
	}
	page := string(raw)
	// Both builds: the page states the published settings beside CVN's, so
	// each build finds its own there.
	for what, text := range map[string]string{
		"the salt, as hex":                 "`" + hex.EncodeToString([]byte(RANDOMX_ARGON_SALT)) + "`",
		"the extra size of the dataset":    withCommas(RANDOMX_DATASET_EXTRA_SIZE),
		"the number of items in a dataset": withCommas((RANDOMX_DATASET_BASE_SIZE + RANDOMX_DATASET_EXTRA_SIZE) / RANDOMX_DATASET_ITEM_SIZE),
	} {
		if !strings.Contains(page, text) {
			t.Errorf("MINING_SOFTWARE.md does not state %s of this build: %s", what, text)
		}
	}
	// The settings the page lists as unchanged from published RandomX.
	for name, value := range map[string]uint64{
		"RANDOMX_ARGON_MEMORY":        RANDOMX_ARGON_MEMORY,
		"RANDOMX_ARGON_ITERATIONS":    RANDOMX_ARGON_ITERATIONS,
		"RANDOMX_ARGON_LANES":         RANDOMX_ARGON_LANES,
		"RANDOMX_CACHE_ACCESSES":      RANDOMX_CACHE_ACCESSES,
		"RANDOMX_SUPERSCALAR_LATENCY": RANDOMX_SUPERSCALAR_LATENCY,
		"RANDOMX_DATASET_BASE_SIZE":   RANDOMX_DATASET_BASE_SIZE,
		"RANDOMX_PROGRAM_SIZE":        RANDOMX_PROGRAM_SIZE,
		"RANDOMX_PROGRAM_ITERATIONS":  RANDOMX_PROGRAM_ITERATIONS,
		"RANDOMX_PROGRAM_COUNT":       RANDOMX_PROGRAM_COUNT,
	} {
		row := "| `" + name + "` | " + withCommas(value) + " |"
		if !strings.Contains(page, row) {
			t.Errorf("MINING_SOFTWARE.md does not have the row %q", row)
		}
	}
	scratchpads := "| " + withCommas(RANDOMX_SCRATCHPAD_L3) + ", " + withCommas(RANDOMX_SCRATCHPAD_L2) + ", " + withCommas(RANDOMX_SCRATCHPAD_L1) + " |"
	jumps := "| " + withCommas(RANDOMX_JUMP_BITS) + ", " + withCommas(RANDOMX_JUMP_OFFSET) + " |"
	if !strings.Contains(page, scratchpads) || !strings.Contains(page, jumps) {
		t.Errorf("MINING_SOFTWARE.md does not state the scratchpad sizes %q or the jump settings %q", scratchpads, jumps)
	}
}
