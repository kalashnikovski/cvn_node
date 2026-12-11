package node

import (
	"os"
	"strings"
	"testing"
)

// The wallet window's screen took an answer for a success if the word
// SUCCESS stood anywhere in it, when combining and when renewing, and left
// the private key in its field after a refusal (the second outside review of
// the Rust program, part 4, F-04 and F-09; the screen there came from this
// one). A refusal may repeat text from elsewhere, so only an answer that
// begins with the word is a success; and a key that has been used is not
// kept, however the answer came out.
func TestTheScreenReadsASuccessByItsFirstWordAndKeepsNoKeyItHasUsed(t *testing.T) {
	raw, err := os.ReadFile("../frontend/src/App.svelte")
	if err != nil {
		t.Fatal(err)
	}
	screen := string(raw)
	if strings.Contains(screen, `includes("SUCCESS")`) {
		t.Error("the screen takes an answer for a success when the word stands anywhere in it")
	}
	if got := strings.Count(screen, `resultMessage.startsWith("SUCCESS")`); got != 3 {
		t.Errorf("%d of the screen's handlers read a success by its first word, want the 3 of sending, combining and renewing", got)
	}
	// Each of the three handlers ends by forgetting the key, whatever
	// happened: a `finally` that empties the field.
	forgets := strings.Count(strings.Join(strings.Fields(screen), " "), `} finally { txPrivateKey = ""; }`)
	if forgets != 3 {
		t.Errorf("%d of the screen's handlers forget the key however the answer came out, want 3", forgets)
	}
}
