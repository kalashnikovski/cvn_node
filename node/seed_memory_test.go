package node

import (
	"os"
	"regexp"
	"strconv"
	"testing"
)

// A seed holds two engines that check proofs of work, outside the memory the
// program's own housekeeping counts (see pow.go: it keeps the engines for the
// two most recent keys, each about 256 MB). The memory figure the program is
// told must leave room for both beside the limit the service runs under.
const (
	// From pow.go (rxVerifier keeps at most two engines, and an engine is
	// "about 256 MB"). They are not named constants there, so they are
	// written here.
	checkingEnginesKept   = 2
	checkingEngineMiB     = 256
	memoryLeftForTheRestM = 16
)

func readTheDeployFile(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile("../deploy/" + name)
	if err != nil {
		t.Fatalf("could not read ../deploy/%s: %v", name, err)
	}
	return string(raw)
}

func theFigure(t *testing.T, file, pattern, text string) int {
	t.Helper()
	found := regexp.MustCompile(pattern).FindStringSubmatch(text)
	if found == nil {
		t.Fatalf("%s holds nothing that matches %s", file, pattern)
	}
	figure, err := strconv.Atoi(found[1])
	if err != nil {
		t.Fatal(err)
	}
	return figure
}

// A seed that is told it may use more memory than the service allows beside
// its two checking engines is stopped by the service before the program
// tidies its memory. The installer must tell it a figure with room to spare,
// and the updater must bring older seeds to the same figure.
func TestASeedIsToldAMemoryFigureThatLeavesRoomForItsTwoCheckingEngines(t *testing.T) {
	installer := readTheDeployFile(t, "install_seed.sh")
	updater := readTheDeployFile(t, "update_seed.sh")

	limit := theFigure(t, "install_seed.sh", `(?m)^MemoryMax=(\d+)M\s*$`, installer)
	told := theFigure(t, "install_seed.sh", `(?m)^Environment=GOMEMLIMIT=(\d+)MiB\s*$`, installer)
	needed := told + checkingEnginesKept*checkingEngineMiB + memoryLeftForTheRestM
	if needed > limit {
		t.Errorf("the program is told %d MiB; with %d engines of %d MiB and %d MiB to spare that is %d, more than the %d the service allows",
			told, checkingEnginesKept, checkingEngineMiB, memoryLeftForTheRestM, needed, limit)
	}

	updated := theFigure(t, "update_seed.sh", `(?m)^SEED_GOMEMLIMIT=(\d+)MiB\s*$`, updater)
	if updated != told {
		t.Errorf("update_seed.sh brings a seed to %d MiB, but install_seed.sh tells it %d MiB; want the same figure", updated, told)
	}
}
