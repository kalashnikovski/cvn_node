package node

import (
	"os"
	"strings"
	"testing"
)

// SEED_HOSTS.md says who runs each seed, and promises that it lists every
// one. A miner reads it to learn who sees their address. If a seed were
// added to the program and not to the page, somebody would be seeing
// miners' addresses without being named.
func TestTheSeedHostsPageListsExactlyTheSeedsInTheProgram(t *testing.T) {
	raw, err := os.ReadFile("../SEED_HOSTS.md")
	if err != nil {
		t.Fatal(err)
	}
	inProgram := map[string]bool{}
	for _, host := range publicSeedHosts {
		inProgram[host] = true
	}
	// The rows of the table "The seeds today": | Place | `address` | Run by |
	onPage := map[string]bool{}
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r", ""), "\n") {
		cells := strings.Split(line, "|")
		if len(cells) != 5 {
			continue
		}
		address := strings.TrimSpace(cells[2])
		if !strings.HasPrefix(address, "`") || !strings.HasSuffix(address, "`") {
			continue
		}
		address = strings.Trim(address, "`")
		if strings.TrimSpace(cells[1]) == "" || strings.TrimSpace(cells[3]) == "" {
			t.Errorf("SEED_HOSTS.md: the seed %s must have a place and the name of who runs it", address)
		}
		if onPage[address] {
			t.Errorf("SEED_HOSTS.md lists the seed %s twice", address)
		}
		onPage[address] = true
		if !inProgram[address] {
			t.Errorf("SEED_HOSTS.md lists %s, which is not a seed in the program", address)
		}
	}
	for _, host := range publicSeedHosts {
		if !onPage[host] {
			t.Errorf("the program's seed %s is not in the table of SEED_HOSTS.md", host)
		}
	}
	if len(publicSeedHosts) == 0 {
		t.Fatal("the program has no seeds")
	}
}
