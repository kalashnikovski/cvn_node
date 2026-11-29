//go:build !randomx_reference

package randomx

import (
	"crypto/sha256"
	"encoding/hex"
	"runtime"
	"testing"
)

// KNOWN VALUES ON EVERY KIND OF PROCESSOR
//
// A node on one kind of processor must work out the same hash as a node on
// any other, or the two would disagree about which blocks are valid and the
// chain would split. RandomX does arithmetic with fractions, whose rounding a
// program must set by hand on each kind of processor, and this engine has
// different code for each: machine code made as it runs on Intel and AMD
// processors, and a slower, plainer path with its own hand-written parts on
// ARM ones. The release carries a program for ARM servers.
//
// The three values in cvn_test.go are few, and are worked out one way only:
// the fastest this machine has. This test works out a long run of hashes,
// each made from the one before it, under two keys, and holds the whole run
// to one recorded value per key. It does so every way this machine can: as a
// node does it, and with each faster part switched off in turn, which on an
// Intel or AMD machine is the plainer path that other processors take.
//
// The recorded values were worked out on an Intel/AMD machine. The test is
// run on an ARM machine as well by .github/workflows/tests.yml. If an ARM
// machine gives another value, the test fails there, and that is the split
// it exists to find before a network does.

// knownRuns holds, for each key, the SHA-256 of knownRunLength hashes in a
// row: the first of "CVN known values", each later one of the hash before it
// followed by its own number in the run.
var knownRuns = []struct{ key, want string }{
	{"CVN known values, key one", "614154a04dc8468bd96e7f3d4064dad2d138cabb10ffcb7386f52030f0faee5c"},
	{"CVN known values, key two", "1c3b44146d2427f344938ddd9c6daeb86acdd50e1072165f5420bcabf3754ba1"},
}

const knownRunLength = 12

// engineKinds returns the ways this machine can work out a hash, each with
// the settings for it. Kinds that come to the same settings are given once.
func engineKinds() []struct {
	name  string
	flags Flags
} {
	whole := GetFlags()
	candidates := []struct {
		name  string
		flags Flags
	}{
		{"as a node does it", whole},
		{"without machine code made as it runs", whole &^ RANDOMX_FLAG_JIT},
		{"without the processor's own AES", whole &^ RANDOMX_FLAG_HARD_AES},
		{"without either", whole &^ (RANDOMX_FLAG_JIT | RANDOMX_FLAG_HARD_AES)},
		{"with nothing but the plain path", whole &^ (RANDOMX_FLAG_JIT | RANDOMX_FLAG_HARD_AES | RANDOMX_FLAG_ARGON2)},
	}
	seen := map[Flags]bool{}
	kinds := candidates[:0]
	for _, candidate := range candidates {
		if !seen[candidate.flags] {
			seen[candidate.flags] = true
			kinds = append(kinds, candidate)
		}
	}
	return kinds
}

// knownRun works out the run for one key with the given settings.
func knownRun(flags Flags, key string) (string, error) {
	cache, err := NewCache(flags)
	if err != nil {
		return "", err
	}
	defer cache.Close()
	cache.Init([]byte(key))
	vm, err := NewVM(flags, cache, nil)
	if err != nil {
		return "", err
	}
	defer vm.Close()

	all := sha256.New()
	input := []byte("CVN known values")
	for i := 0; i < knownRunLength; i++ {
		var output [RANDOMX_HASH_SIZE]byte
		vm.CalculateHash(input, &output)
		all.Write(output[:])
		// The next input is this hash and the number of the next one, so the
		// inputs are of two lengths and no two are alike.
		input = append(append([]byte{}, output[:]...), byte(i+1))
		if i%2 == 1 {
			input = append(input, []byte("an input longer than one hash, as a block's is")...)
		}
	}
	return hex.EncodeToString(all.Sum(nil)), nil
}

func TestCVNValuesAreTheSameOnEveryKindOfProcessor(t *testing.T) {
	kinds := engineKinds()
	t.Logf("this machine is %s/%s and works a hash out in %d way(s)", runtime.GOOS, runtime.GOARCH, len(kinds))
	for _, kind := range kinds {
		t.Logf("%s: settings %#x", kind.name, uint64(kind.flags))
		for _, run := range knownRuns {
			got, err := knownRun(kind.flags, run.key)
			if err != nil {
				t.Errorf("%s, key %q: %v", kind.name, run.key, err)
				continue
			}
			if got != run.want {
				t.Errorf("%s on %s, key %q: %d hashes in a row come to %s, want %s. A node on this machine would disagree with the chain.",
					kind.name, runtime.GOARCH, run.key, knownRunLength, got, run.want)
			}
		}
	}
}
