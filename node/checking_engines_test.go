package node

import (
	"sync/atomic"
	"testing"
)

// A node checks proofs of work with a low-memory engine of about 256 MB for
// each daily key, and that memory is outside what the Go runtime counts or
// limits. It keeps the engine for the key in use and one other, and prepares
// the next day's ahead of time. It must never hold three at once: the
// project's seed servers are allowed 800 MB for everything, and three engines
// are 768 MB.
//
// Until 29 November 2026 a node that held two made the third before it let
// the oldest go. That is every node at its second daily key change, and every
// one after. Found from a seed's reported peak of 539 MB after its first key
// change, which is two engines; the next change would have been three.
//
// Here the key changes every 4 blocks and is taken 2 blocks behind. After
// every block the node is asked to prepare the next key, as its warmer does
// every half minute, through four changes of key.
func TestANodeNeverHoldsMoreThanTwoCheckingEngines(t *testing.T) {
	timestamp := startRandomXChain(t, []PowEra{{FromHeight: 1, Algorithm: PowRandomX, MinDifficulty: 4}})
	rxVerifier.Lock()
	for _, engine := range rxVerifier.engines {
		engine.close()
	}
	rxVerifier.engines = nil
	rxVerifier.Unlock()
	// Engines other tests left behind are not this test's: count from here.
	before := atomic.LoadInt64(&rxLightsAlive)
	atomic.StoreInt64(&rxLightsAtMost, before)
	held := func() int64 { return atomic.LoadInt64(&rxLightsAlive) - before }
	most := func() int64 { return atomic.LoadInt64(&rxLightsAtMost) - before }

	prepared, heldTwoBeforePreparing := 0, 0
	for height := int64(1); height <= 20; height++ {
		*timestamp += 45
		extendTestChain(t, *timestamp, testAddress("miner"), nil)
		if got := held(); got > 2 {
			t.Fatalf("after block %d the node holds %d checking engines", height, got)
		}
		two := held() == 2
		if warmNextVerifyKey() {
			prepared++
			if two {
				heldTwoBeforePreparing++
			}
		}
		if got := most(); got > 2 {
			t.Fatalf("preparing the next key after block %d, the node held %d checking engines at once; it may hold two", height, got)
		}
	}
	// The test means nothing unless the case was reached: a node that already
	// held two engines prepared one more, more than once.
	if prepared < 3 || heldTwoBeforePreparing < 2 {
		t.Fatalf("set-up: the next key was prepared %d times, %d of them by a node that already held two engines; want at least 3 and 2", prepared, heldTwoBeforePreparing)
	}
	if got := held(); got != 2 {
		t.Errorf("at the end the node holds %d checking engines, want the two newest keys", got)
	}

	// The same when an engine is not prepared ahead but made at the moment a
	// block needs it, as on a node that is downloading the chain: three keys
	// one after another, never three engines.
	rxVerifier.Lock()
	for _, key := range []string{"an older key", "a second older key", "a third older key"} {
		if verifyEngineLocked([]byte(key)) == nil {
			rxVerifier.Unlock()
			t.Fatalf("no engine could be made for %q", key)
		}
		if got := most(); got > 2 {
			rxVerifier.Unlock()
			t.Fatalf("making an engine for %q, the node held %d checking engines at once", key, got)
		}
	}
	kept := len(rxVerifier.engines)
	newest := rxVerifier.engines[0].key
	rxVerifier.Unlock()
	if kept != 2 || newest != "a third older key" || held() != 2 {
		t.Errorf("after three keys in a row the node keeps %d engines (%d alive), the newest for %q; want two, the newest for the third key", kept, held(), newest)
	}
}
