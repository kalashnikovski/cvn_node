package node

import (
	"encoding/json"
	"net"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A NODE IS PRIVATE OR PUBLIC (private_node.go)

// asAPrivateNode makes this test's node private, or public, and puts things
// back afterwards: the setting, what is known of which nodes answer calls,
// and the list of nodes heard from.
func asAPrivateNode(t *testing.T, private bool) {
	t.Helper()
	was, lastAnswer := nodeIsPrivate(), atomic.LoadInt64(&lastSeedAnswer)
	setNodePrivate(private)
	forgetPeerProofs()
	PeerMapMutex.Lock()
	savedPeers := ActivePeerMap
	ActivePeerMap = map[string]time.Time{}
	PeerMapMutex.Unlock()
	t.Cleanup(func() {
		backgroundWork.Wait()
		setNodePrivate(was)
		atomic.StoreInt64(&lastSeedAnswer, lastAnswer)
		forgetPeerProofs()
		PeerMapMutex.Lock()
		ActivePeerMap = savedPeers
		PeerMapMutex.Unlock()
	})
}

func forgetPeerProofs() {
	peerProofs.Lock()
	peerProofs.answered, peerProofs.called = map[string]time.Time{}, map[string]time.Time{}
	peerProofs.Unlock()
}

func heardFrom(addresses ...string) {
	PeerMapMutex.Lock()
	for _, address := range addresses {
		ActivePeerMap[address] = time.Now()
	}
	PeerMapMutex.Unlock()
}

// A miner is private unless it is started with --public. A node that serves
// the network, a seed or a pool, is public unless it is started with
// --private. Both at once is refused.
func TestAMinerIsPrivateAndASeedIsPublicUnlessToldOtherwise(t *testing.T) {
	for _, c := range []struct {
		name    string
		args    []string
		serves  bool
		private bool
		refused bool
	}{
		{"a miner", []string{"cvn_miner"}, false, true, false},
		{"a miner started with --public", []string{"cvn_miner", "--public"}, false, false, false},
		{"a miner started with --private", []string{"cvn_miner", "--private"}, false, true, false},
		{"a seed or a pool", []string{"cvn_node", "--no-mining"}, true, false, false},
		{"a seed started with --private", []string{"cvn_node", "--no-mining", "--private"}, true, true, false},
		{"a seed started with --public", []string{"cvn_node", "--no-mining", "--public"}, true, false, false},
		{"both given", []string{"cvn_miner", "--public", "--private"}, false, false, true},
	} {
		private, err := privacyRequested(c.args, c.serves)
		if (err != nil) != c.refused {
			t.Errorf("%s: refused %v (%v), want refused %v", c.name, err != nil, err, c.refused)
			continue
		}
		if err == nil && private != c.private {
			t.Errorf("%s: private %v, want %v", c.name, private, c.private)
		}
	}
}

// A private node says in every hello that it is not to be passed on, and a
// node of an older version still reads that hello as a hello. If it is
// called, the list it answers with says the same and names the seeds only.
// It does not ask its router to open ports. A public node does none of this.
func TestAPrivateNodeSaysSoInItsHelloAndItsList(t *testing.T) {
	startTestChain(t, "devnet")
	savedSeeds := Params.SeedHosts
	Params.SeedHosts = []string{"203.0.113.5", "seed-two.example"}
	t.Cleanup(func() { Params.SeedHosts = savedSeeds })
	seeds := []string{Params.gossipAddress("203.0.113.5"), Params.gossipAddress("seed-two.example")}

	asAPrivateNode(t, true)
	hello := peerPing()
	if !pingAsksNotToBeListed(hello) || !strings.HasPrefix(hello, "PEER_PING:") {
		t.Errorf("a private node's hello is %q; want one that asks not to be listed and that an older node reads as a hello", hello)
	}
	if nodeAsksItsRouter() {
		t.Error("a private node asks its router to open ports")
	}
	heardFrom("198.51.100.7:28080")
	notePeerAnswered("198.51.100.7:28080")
	list := peersToPassOn()
	if !listAsksNotToBeListed(list) || !reflect.DeepEqual(list[1:], seeds) {
		t.Errorf("a private node answers a hello with %v; want the mark and the seeds only", list)
	}
	if _, taken := listedPeerAddress(list[0]); taken {
		t.Errorf("the mark %q reads as an address; an older node would try to call it", list[0])
	}
	if !strings.Contains(privacyLine(), "private") || !strings.Contains(privacyLine(), "--public") {
		t.Errorf("a private node says of itself: %s", privacyLine())
	}

	setNodePrivate(false)
	if hello = peerPing(); pingAsksNotToBeListed(hello) || hello != "PEER_PING:DISCOVERY_REQUEST" {
		t.Errorf("a public node's hello is %q, want the plain one", hello)
	}
	if !nodeAsksItsRouter() {
		t.Error("a public node does not ask its router to open ports")
	}
	if list = peersToPassOn(); listAsksNotToBeListed(list) {
		t.Errorf("a public node's list carries the private mark: %v", list)
	}
	if !strings.Contains(privacyLine(), "public") || !strings.Contains(privacyLine(), "--private") {
		t.Errorf("a public node says of itself: %s", privacyLine())
	}
}

// A node passes on the seeds, and of the nodes it has heard from only those
// that answered a call from it lately. A node that only said hello, one
// whose answer is old, and one no longer heard from are not passed on.
func TestANodePassesOnOnlySeedsAndNodesThatAnsweredACall(t *testing.T) {
	startTestChain(t, "devnet")
	savedSeeds := Params.SeedHosts
	Params.SeedHosts = []string{"203.0.113.5"}
	t.Cleanup(func() { Params.SeedHosts = savedSeeds })
	asAPrivateNode(t, false)
	seed := Params.gossipAddress("203.0.113.5")
	const answers, onlySaidHello, answeredLongAgo, gone = "198.51.100.7:28080", "198.51.100.8:28080", "198.51.100.9:28080", "198.51.100.10:28080"

	heardFrom(seed, answers, onlySaidHello, answeredLongAgo)
	notePeerAnswered(answers)
	notePeerAnswered(gone) // answered, but is not among the nodes heard from
	peerProofs.Lock()
	peerProofs.answered[answeredLongAgo] = time.Now().Add(-peerProofLasts - time.Minute)
	peerProofs.Unlock()

	if got, want := peersToPassOn(), []string{seed, answers}; !reflect.DeepEqual(got, want) {
		t.Errorf("the node passes on %v, want %v", got, want)
	}
	// One that asks not to be listed after all is dropped.
	forgetPeerAnswered(answers)
	if got, want := peersToPassOn(), []string{seed}; !reflect.DeepEqual(got, want) {
		t.Errorf("after it asked not to be listed the node passes on %v, want %v", got, want)
	}
}

// serveHellos starts a listener whose connections are served as a node
// serves them, and returns its address.
func serveHellos(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var handlers sync.WaitGroup
	t.Cleanup(forgetTheLoopbackStranger)
	t.Cleanup(handlers.Wait)
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			handlers.Add(1)
			go func() {
				defer handlers.Done()
				serveInboundConnection(conn, false)
			}()
		}
	}()
	return listener.Addr().String()
}

// sayHello sends one hello and returns the list that comes back.
func sayHello(t *testing.T, address, hello string) []string {
	t.Helper()
	conn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	writeFrame(conn, hello)
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	answer, signature, err := readFrame(conn)
	if err != nil || !VerifyPayloadHMAC(answer, signature) || !strings.HasPrefix(string(answer), "PEER_LIST:") {
		t.Fatalf("a hello was answered with %q and %v; want a signed peer list", answer, err)
	}
	var listed []string
	if err := json.Unmarshal([]byte(strings.TrimPrefix(string(answer), "PEER_LIST:")), &listed); err != nil {
		t.Fatal(err)
	}
	return listed
}

// A node makes no note of a node whose hello asks not to be listed, and names
// it to nobody. What it already knew of that address it keeps: two nodes can
// share one address, a public node and a private miner in one house, and the
// miner's hello used to take the public node off the list for ten minutes at
// a time (outside review, round 12, finding 7). A node whose hello is the
// plain one is noted, but is not passed on until it has answered a call; and
// a program on this same machine is never called.
func TestAHelloFromAPrivateNodeMakesNoNoteOfIt(t *testing.T) {
	startTestChain(t, "devnet")
	savedSeeds := Params.SeedHosts
	Params.SeedHosts = []string{"203.0.113.5"}
	t.Cleanup(func() { Params.SeedHosts = savedSeeds })
	asAPrivateNode(t, false)
	var calls int64
	savedCall := callPeerBack
	callPeerBack = func(string) { atomic.AddInt64(&calls, 1) }
	t.Cleanup(func() { callPeerBack = savedCall })
	server := serveHellos(t)
	// The node at the other end of a hello is known by where it came from, at
	// the network's port.
	caller := Params.gossipAddress("127.0.0.1")
	heardOf := func() bool {
		PeerMapMutex.RLock()
		defer PeerMapMutex.RUnlock()
		_, kept := ActivePeerMap[caller]
		return kept
	}

	// Nothing is known of the address, and nothing is noted.
	list := sayHello(t, server, peerPingText+peerPingPrivateMark)
	if contains(list, caller) || heardOf() || peerHasAnswered(caller) {
		t.Errorf("after a hello that asked not to be listed: named in the answer %v, heard from %v, answered %v; want none of the three",
			contains(list, caller), heardOf(), peerHasAnswered(caller))
	}

	// A public node at the same address is known, and passed on. The private
	// node's hello leaves that as it is.
	heardFrom(caller)
	notePeerAnswered(caller)
	sayHello(t, server, peerPingText+peerPingPrivateMark)
	if !heardOf() || !peerHasAnswered(caller) || !contains(peersToPassOn(), caller) {
		t.Errorf("a hello that asked not to be listed struck out the public node at the same address (heard from %v, answered %v, passed on %v)",
			heardOf(), peerHasAnswered(caller), contains(peersToPassOn(), caller))
	}
	PeerMapMutex.Lock()
	delete(ActivePeerMap, caller)
	PeerMapMutex.Unlock()
	forgetPeerAnswered(caller)

	// The plain hello: noted, not passed on, and not called on this machine.
	list = sayHello(t, server, peerPingText)
	if !heardOf() {
		t.Error("a node that said the plain hello was not noted as heard from")
	}
	if contains(list, caller) || contains(peersToPassOn(), caller) {
		t.Errorf("a node that only said hello is passed on before it answered a call: %v", list)
	}
	backgroundWork.Wait()
	if got := atomic.LoadInt64(&calls); got != 0 {
		t.Errorf("a program on this same machine was called back %d time(s)", got)
	}
}

func contains(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

// A node that said hello is called back to see whether it accepts
// connections: once, and not again for ten minutes. A seed is not called
// (it is passed on in any case), and a private node calls nobody back.
func TestANodeThatSaidHelloIsCalledBackOnceInAWhile(t *testing.T) {
	startTestChain(t, "devnet")
	savedSeeds := Params.SeedHosts
	Params.SeedHosts = []string{"203.0.113.5"}
	t.Cleanup(func() { Params.SeedHosts = savedSeeds })
	asAPrivateNode(t, false)
	var mutex sync.Mutex
	var called []string
	savedCall := callPeerBack
	callPeerBack = func(address string) {
		mutex.Lock()
		called = append(called, address)
		mutex.Unlock()
		notePeerAnswered(address) // it answered
	}
	t.Cleanup(func() { callPeerBack = savedCall })
	calls := func() []string {
		backgroundWork.Wait()
		mutex.Lock()
		defer mutex.Unlock()
		return append([]string{}, called...)
	}
	const node = "198.51.100.7:28080"

	heardFrom(node)
	considerCallingBack(node)
	if got := calls(); !reflect.DeepEqual(got, []string{node}) {
		t.Fatalf("after its hello the node was called %v, want once", got)
	}
	if !contains(peersToPassOn(), node) {
		t.Errorf("a node that answered the call is not passed on: %v", peersToPassOn())
	}
	for i := 0; i < 5; i++ {
		considerCallingBack(node)
	}
	considerCallingBack(Params.gossipAddress("203.0.113.5"))
	if got := calls(); len(got) != 1 {
		t.Errorf("more hellos, and one from a seed, led to the calls %v; want the one call", got)
	}
	// Ten minutes later it is called again.
	peerProofs.Lock()
	peerProofs.called[node] = time.Now().Add(-peerCallBackEvery - time.Second)
	peerProofs.answered[node] = time.Now().Add(-peerCallBackEvery - time.Second)
	peerProofs.Unlock()
	considerCallingBack(node)
	if got := calls(); len(got) != 2 {
		t.Errorf("ten minutes on the calls are %v; want a second call", got)
	}
	// A node that does not answer is not called again at once either.
	const silent = "198.51.100.8:28080"
	callPeerBack = func(address string) {
		mutex.Lock()
		called = append(called, address)
		mutex.Unlock()
	}
	considerCallingBack(silent)
	considerCallingBack(silent)
	if got := calls(); len(got) != 3 || contains(peersToPassOn(), silent) {
		t.Errorf("a node that does not answer: calls %v, passed on %v; want one call and not passed on", got, peersToPassOn())
	}

	setNodePrivate(true)
	considerCallingBack("198.51.100.9:28080")
	if got := calls(); len(got) != 3 {
		t.Errorf("a private node called a node back: %v", got)
	}
}

// When a node is called and answers with a list signed for this network, it
// accepts connections, and that is noted. If its list carries the private
// mark it is a private node that happened to be within reach: it is not
// noted, and anything noted of it before is dropped.
func TestANodeThatAnswersACallIsNotedUnlessItIsPrivate(t *testing.T) {
	startTestChain(t, "devnet")
	asAPrivateNode(t, false)
	public := serveHellos(t)
	if _, answered := askPeer(public); !answered || !peerHasAnswered(public) {
		t.Errorf("a node that answered the call: answered %v, noted %v; want both", answered, peerHasAnswered(public))
	}

	// A private node's answer, as a node of this version gives it.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			if _, _, err := readFrame(conn); err == nil {
				list, _ := json.Marshal([]string{peerListPrivateMark, "203.0.113.5:28080"})
				writeFrame(conn, "PEER_LIST:"+string(list))
			}
			conn.Close()
		}
	}()
	private := listener.Addr().String()
	notePeerAnswered(private) // as if it had been public before
	listed, answered := askPeer(private)
	if !answered || !listAsksNotToBeListed(listed) {
		t.Fatalf("set-up: the private node answered %v with %v", answered, listed)
	}
	if peerHasAnswered(private) {
		t.Error("a private node that was called and answered is noted as one to pass on")
	}
}

// A private node opens connections to the seeds and to the nodes its owner
// named, and to no other: a node it connects to learns its address. When no
// seed has answered for a minute and a half it may call the others too, until one
// answers again. A seed's machine at a port that is not the network's is not
// the seed. A public node may call anyone, and so may a private node on a
// network with no seeds whose owner named no node; where its owner did name
// one, it keeps to that.
func TestAPrivateNodeCallsTheSeedsAndNoOtherNodeUntilTheSeedsGoQuiet(t *testing.T) {
	startTestChain(t, "devnet")
	t.Chdir(t.TempDir()) // no settings file of this machine's is read
	savedSeeds, savedNamed := Params.SeedHosts, operatorSyncSources
	Params.SeedHosts = []string{"203.0.113.5"}
	operatorSyncSources = []string{"http://198.51.100.20:28081"}
	t.Cleanup(func() { Params.SeedHosts, operatorSyncSources = savedSeeds, savedNamed })
	asAPrivateNode(t, true)
	const seed, named, other = "203.0.113.5:28080", "198.51.100.20:28080", "198.51.100.7:28080"

	if !mayCall(seed) || !mayCall("http://203.0.113.5:28081") {
		t.Error("a private node may not call a seed")
	}
	if !mayCall(named) {
		t.Error("a private node may not call a node its owner named with --connect")
	}
	if mayCall(other) || mayCall("http://198.51.100.7:28081") {
		t.Error("a private node may call a node that is neither a seed nor named by its owner")
	}
	// The call is refused before anything is sent.
	if conn, err := dialPeer(other, time.Second); err != errPrivateNodeDoesNotCall {
		if conn != nil {
			conn.Close()
		}
		t.Errorf("a private node's call to another node gave %v, want it refused", err)
	}
	if got := onlyThoseThisNodeMayCall([]string{"http://203.0.113.5:28081", "http://198.51.100.7:28081", "http://198.51.100.20:28081"}); !reflect.DeepEqual(got, []string{"http://203.0.113.5:28081", "http://198.51.100.20:28081"}) {
		t.Errorf("of three download addresses a private node keeps %v; want the seed and the named one", got)
	}
	// A node heard from lately is a download source for a public node only.
	heardFrom(other)
	for _, tier := range syncSourceTiers() {
		for _, source := range tier {
			if strings.Contains(source, "198.51.100.7") {
				t.Errorf("a private node would download from %s", source)
			}
		}
	}

	// Nor from a node it remembers from an earlier day. Once a minute a node
	// asks a few remembered nodes for their height; a private node that once
	// turned to a public node must not go on asking it after the seeds are back.
	rememberReachablePeer(other)
	t.Cleanup(func() { forgetCachedPeer(other) })
	if got := cachedPeerHTTPGateways(nil); len(got) != 0 {
		t.Errorf("a private node would ask a remembered node that is not a seed for its height: %v", got)
	}

	// The seeds go quiet.
	atomic.StoreInt64(&lastSeedAnswer, time.Now().Add(-privateFallbackAfter-time.Second).Unix())
	if got := cachedPeerHTTPGateways(nil); len(got) != 1 || !strings.Contains(got[0], "198.51.100.7") {
		t.Errorf("with the seeds quiet a private node's remembered nodes to ask are %v; want the one it remembers", got)
	}
	if !mayCall(other) {
		t.Error("with no seed heard from for a minute and a half a private node still may not call another node")
	}
	// An answer from a node that is not a seed does not count as a seed's.
	noteAnswerFrom(other)
	if !mayCall(other) {
		t.Error("an answer from another node was taken for a seed's")
	}
	noteAnswerFrom(seed)
	if mayCall(other) {
		t.Error("a seed answered again and the private node still calls other nodes")
	}

	setNodePrivate(false)
	if !mayCall(other) {
		t.Error("a public node may not call another node")
	}
	found := false
	for _, tier := range syncSourceTiers() {
		for _, source := range tier {
			found = found || strings.Contains(source, "198.51.100.7")
		}
	}
	if !found {
		t.Error("a public node does not count a node heard from lately among its download sources")
	}
	if got := cachedPeerHTTPGateways(nil); len(got) != 1 {
		t.Errorf("a public node's remembered nodes to ask are %v; want the one it remembers", got)
	}
	// A seed's machine, or a named node's, at a port that is not the network's
	// is somebody else (outside review, round 12, finding 6).
	setNodePrivate(true)
	noteAnswerFrom(seed)
	if mayCall("203.0.113.5:22") || mayCall("198.51.100.20:8443") {
		t.Error("a private node may call a seed's machine, or a named node's, at a port that is not the network's")
	}
	// On a network with no seeds it keeps to the nodes its owner named, while
	// one of them answers (outside review, round 12, finding 5).
	Params.SeedHosts, Params.ExtraSyncURLs = nil, nil
	noteAnswerFrom(named)
	if !mayCall(named) || mayCall(other) {
		t.Errorf("on a network with no seeds, with a node its owner named: may call that node %v, may call another %v; want true and false", mayCall(named), mayCall(other))
	}
	if !strings.Contains(privacyLine(), "any node its owner named") {
		t.Errorf("it says of itself: %s", privacyLine())
	}
	// With no seeds and nobody named there is nobody to keep to.
	operatorSyncSources = nil
	if !mayCall(other) {
		t.Error("on a network with no seeds and no node named, a private node may call nobody")
	}
	if !strings.Contains(privacyLine(), "whichever nodes it knows of") {
		t.Errorf("it says of itself: %s", privacyLine())
	}
}
