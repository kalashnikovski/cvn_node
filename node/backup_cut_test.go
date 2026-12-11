package node

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A copy of a chain file that lost its end is no backup. The second outside
// review of the Rust program (part 3) cut 17 copies of one chain and gave
// them to both programs: cut to half its length, this program's check ended
// in a fault inside the database (it reads past the end of the file), and
// with a hundred bytes off its end it passed, the last bytes not being in
// use. Both are refused in one sentence now, before the database opens the
// file.
func TestABackupThatLostItsEndIsRefused(t *testing.T) {
	buildChainForBackup(t)
	directory := t.TempDir()
	good, _, err := writeBackup(directory, 7)
	if err != nil {
		t.Fatal(err)
	}
	whole, err := os.ReadFile(good)
	if err != nil {
		t.Fatal(err)
	}
	genesis := buildGenesisBlock().Hash

	cases := []struct {
		name string
		keep int
	}{
		{"a-hundred-bytes-off.db", len(whole) - 100},
		{"one-byte-off.db", len(whole) - 1},
		{"half.db", len(whole) / 2},
		{"its-first-page-and-a-bit.db", 5000},
		{"less-than-a-page.db", 100},
	}
	for _, c := range cases {
		path := filepath.Join(directory, c.name)
		if err := os.WriteFile(path, whole[:c.keep], 0600); err != nil {
			t.Fatal(err)
		}
		_, err := checkChainFile(path, genesis)
		if err == nil {
			t.Errorf("%s: a file that lost its end passed the check", c.name)
			continue
		}
		if !strings.Contains(err.Error(), "has lost its end") && !strings.Contains(err.Error(), "is not a chain file, or is damaged") {
			t.Errorf("%s gave: %v", c.name, err)
		}
		if _, err := replayChainFile(path, genesis); err == nil {
			t.Errorf("%s: a file that lost its end passed the full check", c.name)
		}
	}

	// A file with bytes after its last page is not what the database wrote
	// either.
	path := filepath.Join(directory, "seven-bytes-more.db")
	if err := os.WriteFile(path, append(append([]byte{}, whole...), 1, 2, 3, 4, 5, 6, 7), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := checkChainFile(path, genesis); err == nil {
		t.Error("a file with seven bytes after its last page passed the check")
	}

	// And the whole file still passes.
	if _, err := checkChainFile(good, genesis); err != nil {
		t.Errorf("the whole file gave: %v", err)
	}
}
