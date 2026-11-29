package node

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The web page /peers is open to anyone with a browser. It names the
// network's seeds, which are public already, and no other node: not a miner
// at home that this node has heard from, and not a seed's address as some
// other node gave it. (It used to list every address heard from.)
func TestThePeersPageNamesTheSeedsAndNoOtherNode(t *testing.T) {
	startTestChain(t, "devnet")
	savedSeeds := Params.SeedHosts
	Params.SeedHosts = []string{"203.0.113.5", "seed-two.example"}
	const miner, stranger = "198.51.100.77", "192.0.2.200"
	PeerMapMutex.Lock()
	savedPeers := ActivePeerMap
	ActivePeerMap = map[string]time.Time{
		Params.gossipAddress(miner):         time.Now(),
		Params.gossipAddress(stranger):      time.Now(),
		Params.gossipAddress("203.0.113.5"): time.Now(),
	}
	PeerMapMutex.Unlock()
	t.Cleanup(func() {
		Params.SeedHosts = savedSeeds
		PeerMapMutex.Lock()
		ActivePeerMap = savedPeers
		PeerMapMutex.Unlock()
	})

	page := func() (string, []string) {
		t.Helper()
		recorder := httptest.NewRecorder()
		syncAPI().ServeHTTP(recorder, httptest.NewRequest("GET", "/peers", nil))
		if recorder.Code != 200 {
			t.Fatalf("the page answered %d", recorder.Code)
		}
		var listed []string
		if err := json.Unmarshal(recorder.Body.Bytes(), &listed); err != nil {
			t.Fatalf("the page is not a list of addresses: %v\n%s", err, recorder.Body.String())
		}
		return recorder.Body.String(), listed
	}

	body, listed := page()
	want := []string{Params.gossipAddress("203.0.113.5"), Params.gossipAddress("seed-two.example")}
	if !reflect.DeepEqual(listed, want) {
		t.Errorf("the page lists %v, want the two seeds %v", listed, want)
	}
	for _, hidden := range []string{miner, stranger} {
		if strings.Contains(body, hidden) {
			t.Errorf("the page shows %s, a node that is not a seed:\n%s", hidden, body)
		}
	}

	// With no node heard from, the same.
	PeerMapMutex.Lock()
	ActivePeerMap = map[string]time.Time{}
	PeerMapMutex.Unlock()
	if _, listed = page(); !reflect.DeepEqual(listed, want) {
		t.Errorf("with no node heard from the page lists %v, want the two seeds", listed)
	}

	// A network given no seeds has an empty list, not the nodes heard from.
	Params.SeedHosts = nil
	PeerMapMutex.Lock()
	ActivePeerMap = map[string]time.Time{Params.gossipAddress(miner): time.Now()}
	PeerMapMutex.Unlock()
	if body, listed = page(); len(listed) != 0 || strings.TrimSpace(body) != "[]" {
		t.Errorf("with no seeds the page says %s, want an empty list", strings.TrimSpace(body))
	}
}
