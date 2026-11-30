package node

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// WHAT THE OUTSIDE REVIEW OF ROUND 12 FOUND, AND WHAT WAS DONE ABOUT IT
//
// The reviewer wrote tests that failed on the code as it was. Most of the
// tests here are those turned round, so that they pass on the code as it is
// and would fail with the mend taken out. The rest hold things the reviewer
// said no test held. The largest mend has a file of its own, chain_ask_test.go.

// A block that is the wrong shape, or larger than a block may be, is refused
// before anything else is looked at. It used to pass the first check of a
// block that comes from the network if its identifier and its work were
// right, whatever else it carried: text in the header field only the first
// block may use, an uncle share, another version, or a size several times the
// limit. A node could be made to hold many of them at once (outside review,
// round 12, finding 2).
func TestABlockOfTheWrongShapeOrTooLargeIsRefusedBeforeAnythingElse(t *testing.T) {
	startTestChain(t, "devnet")
	valid := mineTestBlock(t, Params.GenesisTimestamp+145, testAddress("miner"), nil, 0)
	if !VerifyIncomingWireBlock(valid) {
		t.Fatal("a valid block was refused")
	}
	// The identifier of each of these is right and so is its work, so that
	// only its shape or its size is wrong.
	sealed := func(change func(*Block)) Block {
		block := valid
		block.Transactions = append([]Transaction{}, valid.Transactions...)
		change(&block)
		for nonce := int64(0); ; nonce++ {
			block.Nonce = nonce
			block.Hash = CalculateHash(block)
			if HashMeetsDifficulty(block.Hash, block.Index, block.Difficulty) {
				return block
			}
		}
	}
	Params.MaxBlockBytes = 2000
	if size := blockSizeBytes(valid); size >= Params.MaxBlockBytes {
		t.Fatalf("set-up: the valid block is %d bytes, which is not under the limit of %d", size, Params.MaxBlockBytes)
	}
	padded := sealed(func(block *Block) { block.Transactions[0].Witness = strings.Repeat("w", 3000) })
	if size := blockSizeBytes(padded); size <= Params.MaxBlockBytes {
		t.Fatalf("set-up: the padded block is %d bytes, which is not over the limit of %d", size, Params.MaxBlockBytes)
	}

	for name, block := range map[string]Block{
		"text in the header field of the first block": sealed(func(block *Block) { block.GuardMatrix = "some text" }),
		"an uncle share":              sealed(func(block *Block) { block.UncleMiner = testAddress("uncle") }),
		"a version that is not known": sealed(func(block *Block) { block.Version = 2 }),
		"a size over the limit":       padded,
	} {
		if block.Hash != CalculateHash(block) || !HashMeetsDifficulty(block.Hash, block.Index, block.Difficulty) {
			t.Errorf("set-up: the block with %s does not carry its own identifier and work", name)
			continue
		}
		if VerifyIncomingWireBlock(block) {
			t.Errorf("a block with %s was taken from the network; want it refused", name)
		}
	}
	// The same padding is no fault in a block when the limit allows it.
	Params.MaxBlockBytes = 300000
	if !VerifyIncomingWireBlock(padded) {
		t.Error("the padded block was refused although it is under the limit; the size was not what refused it")
	}
}

// Only so many blocks are kept waiting for a parent that has not come: two
// for one parent, and sixty-four in all. A stranger could send any number
// of them, each naming a parent that never came, and a node held every one
// in memory until the wait ran out (outside review, round 12, finding 2).
// One that finds no place is dealt with at once, and the places are given
// back when the wait is over.
func TestOnlySoManyBlocksAreKeptWaitingForAParent(t *testing.T) {
	startTestChain(t, "devnet")
	Params.SeedHosts, Params.ExtraSyncURLs = nil, nil
	freshBlockRelay(t)
	// No pass to catch up is started for the blocks that are let go.
	passBefore := atomic.LoadInt64(&lastPassFromBlock)
	atomic.StoreInt64(&lastPassFromBlock, time.Now().Unix())
	t.Cleanup(func() { atomic.StoreInt64(&lastPassFromBlock, passBefore) })
	allGiven := func() bool {
		blockRelay.Lock()
		defer blockRelay.Unlock()
		return blockRelay.keptInAll == 0 && len(blockRelay.kept) == 0
	}
	t.Cleanup(func() {
		// The waiting blocks finish before the chain is put away.
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline) && !allGiven(); {
			time.Sleep(25 * time.Millisecond)
		}
		backgroundWork.Wait()
		waitForPassesToEnd(t)
	})

	// A parent that was asked for five seconds ago: the wait, which is twice
	// four seconds, ends about three seconds from now.
	asked := func(parent string) {
		now := time.Now()
		blockRelay.Lock()
		blockRelay.fetching[parent] = &blockFetch{began: now, lastAsked: now.Add(-5 * time.Second), first: "198.51.100.7", heard: map[string]net.Conn{}}
		blockRelay.Unlock()
	}
	// The chain is at block 0, so a block 2 is two ahead of it.
	child := func(parent string, which int) Block {
		return Block{Index: 2, PrevHash: parent, Hash: fmt.Sprintf("%064x", 1000000+which)}
	}

	parent := fmt.Sprintf("%064x", 1)
	asked(parent)
	for i := 0; i < 3; i++ {
		got, want := placeAfterItsParent(child(parent, i)), i < childrenKeptPerParent
		if got != want {
			t.Errorf("child %d of one parent: kept %v, want %v (two are kept for one parent)", i+1, got, want)
		}
	}

	// Many parents, two children each.
	taken := childrenKeptPerParent // the first parent's
	for p := 2; p <= 2+childrenKeptInAll; p++ {
		parent := fmt.Sprintf("%064x", p)
		asked(parent)
		for i := 0; i < childrenKeptPerParent; i++ {
			if placeAfterItsParent(child(parent, p*10+i)) {
				taken++
			}
		}
	}
	blockRelay.Lock()
	inAll := blockRelay.keptInAll
	blockRelay.Unlock()
	if taken != childrenKeptInAll || inAll != childrenKeptInAll {
		t.Errorf("of the blocks offered, %d were kept and %d are counted as waiting; the most that may wait is %d", taken, inAll, childrenKeptInAll)
	}

	// The wait runs out, and every place is given back.
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && !allGiven(); {
		time.Sleep(25 * time.Millisecond)
	}
	blockRelay.Lock()
	left, places := blockRelay.keptInAll, len(blockRelay.kept)
	blockRelay.Unlock()
	if left != 0 || places != 0 {
		t.Errorf("when the wait was over, %d block(s) were still counted as waiting, for %d parent(s); want none", left, places)
	}
}

// An entry of another node's list is taken only at the network's own port,
// and written one way. A list from a stranger could name any port of any
// machine, and the same node in four spellings, and each of those counted as
// another node on the lists (outside review, round 12, finding 6). A name in
// place of a number is taken only when it is a seed's.
func TestAnEntryOfAnotherNodesListIsTakenOnlyAtTheNetworksPortAndWrittenOneWay(t *testing.T) {
	onNetwork(t, "devnet")
	t.Chdir(t.TempDir()) // no settings file of this machine's is read
	longSeed := strings.Repeat("s", 260) + ".example"
	Params.SeedHosts = []string{"203.0.113.5", "seed-two.example", longSeed}
	savedNamed := operatorSyncSources
	operatorSyncSources = nil
	t.Cleanup(func() { operatorSyncSources = savedNamed })
	p := Params.gossipPortText()

	for text, want := range map[string]string{
		"198.51.100.7:" + p:                  "198.51.100.7:" + p,
		" 198.51.100.7:" + p + "\r":          "198.51.100.7:" + p,
		"[::ffff:198.51.100.7]:" + p:         "198.51.100.7:" + p,
		"[0:0:0:0:0:ffff:198.51.100.7]:" + p: "198.51.100.7:" + p,
		"[2001:db8::1]:" + p:                 "[2001:db8::1]:" + p,
		"[2001:0db8:0:0:0:0:0:1]:" + p:       "[2001:db8::1]:" + p,
		"seed-two.example:" + p:              "seed-two.example:" + p,
	} {
		if got, taken := listedPeerAddress(text); !taken || got != want {
			t.Errorf("the entry %q: taken %v as %q; want it taken as %q", text, taken, got, want)
		}
	}
	for _, text := range []string{
		"198.51.100.7:22",
		"198.51.100.7:" + Params.syncPortText(),
		"some-name.example:" + p,
		"0.0.0.0:" + p,
		"[::]:" + p,
		"224.0.0.1:" + p,
		"[fe80::1%eth0]:" + p,
		"198.51.100.7",
		"",
		"do-not-list",
		longSeed + ":" + p,
	} {
		if got, taken := listedPeerAddress(text); taken {
			t.Errorf("the entry %.40q was taken as %.40q; want it refused", text, got)
		}
	}

	// A seed is trusted at the network's two ports and not at any other.
	for _, address := range []string{
		"203.0.113.5:" + p,
		"203.0.113.5:" + Params.syncPortText(),
		"http://203.0.113.5:" + Params.syncPortText(),
	} {
		if !isTrustedAddress(address) {
			t.Errorf("%s, a seed's, is not trusted", address)
		}
	}
	if isTrustedAddress("203.0.113.5:22") {
		t.Error("a seed's machine at port 22 is trusted as the seed")
	}
	// A node the owner named is trusted as written, and at the network's ports.
	operatorSyncSources = []string{"198.51.100.20:9999"}
	if !isTrustedAddress("198.51.100.20:9999") || !isTrustedAddress("198.51.100.20:"+p) {
		t.Error("a node the owner named is not trusted as written, or at the network's port")
	}
	if isTrustedAddress("198.51.100.20:22") {
		t.Error("a named node's machine at port 22 is trusted as the node")
	}
}

// A full list of nodes heard from never loses a seed, and still takes a node
// that answered. The node heard from longest ago gave way, seed or not, and
// two hundred hellos from strangers could leave a node without its seeds
// (outside review, round 12, finding 7).
func TestAFullListOfNodesHeardFromNeverLosesASeedAndStillTakesANewNode(t *testing.T) {
	startTestChain(t, "devnet")
	Params.SeedHosts = []string{"203.0.113.5"}
	asAPrivateNode(t, false)
	seed := Params.gossipAddress("203.0.113.5")
	oldestStranger := Params.gossipAddress("198.51.100.1")
	newcomer := Params.gossipAddress("198.51.100.250")
	now := time.Now()

	PeerMapMutex.Lock()
	ActivePeerMap[seed] = now.Add(-time.Hour)
	ActivePeerMap[oldestStranger] = now.Add(-50 * time.Minute)
	for i := 2; len(ActivePeerMap) < MaxPeerMapCapacity; i++ {
		ActivePeerMap[Params.gossipAddress(fmt.Sprintf("198.51.100.%d", i))] = now.Add(-time.Duration(i) * time.Second)
	}
	PeerMapMutex.Unlock()
	listed := func(address string) bool {
		PeerMapMutex.RLock()
		defer PeerMapMutex.RUnlock()
		_, there := ActivePeerMap[address]
		return there
	}
	size := func() int {
		PeerMapMutex.RLock()
		defer PeerMapMutex.RUnlock()
		return len(ActivePeerMap)
	}

	noteHeardFrom(newcomer)
	if got := size(); got != MaxPeerMapCapacity {
		t.Errorf("after a new node was noted, the list holds %d nodes; want %d", got, MaxPeerMapCapacity)
	}
	if !listed(seed) {
		t.Error("the seed, heard from longest ago, was struck off the full list")
	}
	if listed(oldestStranger) {
		t.Error("the stranger heard from longest ago was kept, and something else was struck off")
	}
	if !listed(newcomer) {
		t.Error("the new node was not put on the full list")
	}

	// A node that is on the list already takes nobody's place.
	noteHeardFrom(newcomer)
	noteHeardFrom(seed)
	if got := size(); got != MaxPeerMapCapacity || !listed(seed) || !listed(newcomer) {
		t.Errorf("noting nodes that were on the list already left %d nodes, seed listed %v, new node listed %v", got, listed(seed), listed(newcomer))
	}
}

// The limits on an address are kept by its first 64 bits when it is IPv6.
// Whoever has one such address has billions of others that share those bits,
// and each was a new address to every limit: of connections, of messages, of
// announced blocks, and of refusal (outside review, round 12, finding 8).
func TestTheLimitsOnAnAddressAreKeptByItsFirst64BitsWhenItIsIPv6(t *testing.T) {
	startTestChain(t, "devnet")

	for address, want := range map[string]string{
		"198.51.100.7":        "198.51.100.7",
		"::ffff:198.51.100.7": "198.51.100.7",
		"some-name.example":   "some-name.example",
	} {
		if got := limitKey(address); got != want {
			t.Errorf("the limits on %s are kept by %q; want %q", address, got, want)
		}
	}
	one, same, other := limitKey("2001:db8:1:2::7"), limitKey("2001:db8:1:2:aaaa:bbbb:cccc:dddd"), limitKey("2001:db8:1:3::7")
	if one != same {
		t.Errorf("two addresses of one /64 are kept by %q and %q; want one name", one, same)
	}
	if one == other {
		t.Errorf("addresses of two /64s are both kept by %q; want two names", one)
	}

	// A refusal reaches the whole /64, and no other.
	BlacklistMutex.Lock()
	savedBans := MaliciousIPBlacklist[one]
	BlacklistMutex.Unlock()
	t.Cleanup(func() {
		BlacklistMutex.Lock()
		delete(MaliciousIPBlacklist, one)
		if !savedBans.IsZero() {
			MaliciousIPBlacklist[one] = savedBans
		}
		BlacklistMutex.Unlock()
	})
	banPeer("2001:db8:1:2::7", "test")
	if !peerIsBanned("2001:db8:1:2::99") {
		t.Error("another address of a /64 that was refused is not refused")
	}
	if peerIsBanned("2001:db8:1:3::7") {
		t.Error("an address of another /64 is refused")
	}
}

// One /64 is held to the announced blocks of one address: eight on their way
// at once, however many addresses of the /64 announce them.
func TestManyAddressesOfOneIPv6SubnetAreHeldToOneAddresssAnnouncedBlocks(t *testing.T) {
	onNetwork(t, "devnet")
	freshBlockRelay(t)
	savedEngine := GlobalBoltEngine
	GlobalBoltEngine = nil // this node holds no blocks
	t.Cleanup(func() { GlobalBoltEngine = savedEngine })
	near, far := connectedPair(t)
	asked := requestsOn(far)

	for i := 0; i < blockFetchesPerAddress+4; i++ {
		address := fmt.Sprintf("2001:db8:1:2::%x", i+1)
		body, _ := json.Marshal(blockAnnouncement{Height: 5, Hash: fmt.Sprintf("%064x", i+1)})
		// The name a node passes on a connection's behalf (see limitKey).
		handleBlockAnnouncement(near, limitKey(address), string(body))
	}
	if got, _ := howManyAsked(asked, 300*time.Millisecond); got != blockFetchesPerAddress {
		t.Errorf("of %d blocks announced from %d addresses of one /64, %d were asked for; the limit for one address is %d",
			blockFetchesPerAddress+4, blockFetchesPerAddress+4, got, blockFetchesPerAddress)
	}
}

// A node never holds more than two checking engines, also when the next key
// is prepared by two at the same moment. The second used to take the room the
// first had made, and a block that needed another key in that moment brought
// the node to three engines, which is 768 MB (outside review, round 12,
// finding 10).
func TestTwoPreparationsOfTheNextKeyAtOnceNeverBringTheNodeToThreeEngines(t *testing.T) {
	startRandomXChain(t, []PowEra{{FromHeight: 1, Algorithm: PowRandomX, MinDifficulty: 4}})
	rxVerifier.Lock()
	for _, engine := range rxVerifier.engines {
		engine.close()
	}
	rxVerifier.engines = nil
	rxVerifier.Unlock()
	forgetProofs()
	t.Cleanup(func() {
		rxVerifier.Lock()
		for _, engine := range rxVerifier.engines {
			engine.close()
		}
		rxVerifier.engines = nil
		rxVerifier.Unlock()
	})
	blob, ok := powBlob(fmt.Sprintf("%064x", 7), 1)
	if !ok {
		t.Fatal("set-up: no mining blob")
	}
	// The node holds two engines, for two keys other than the next one.
	randomXVerify([]byte("a key in use"), blob)
	randomXVerify([]byte("the key before it"), blob)
	before := atomic.LoadInt64(&rxLightsAlive) - 2
	atomic.StoreInt64(&rxLightsAtMost, before+2)
	building := func() int {
		rxVerifier.Lock()
		defer rxVerifier.Unlock()
		return rxVerifier.building
	}

	var started, finished sync.WaitGroup
	start := make(chan struct{})
	started.Add(2)
	finished.Add(3)
	for i := 0; i < 2; i++ {
		go func() {
			defer finished.Done()
			started.Done()
			<-start
			warmNextVerifyKey()
		}()
	}
	// A block of the key in use is checked while the next key is prepared.
	go func() {
		defer finished.Done()
		for deadline := time.Now().Add(5 * time.Second); building() == 0 && time.Now().Before(deadline); {
			time.Sleep(500 * time.Microsecond)
		}
		time.Sleep(100 * time.Millisecond) // the second preparation has had its turn
		randomXVerify([]byte("a third key"), blob)
	}()
	started.Wait()
	close(start)
	finished.Wait()

	if most := atomic.LoadInt64(&rxLightsAtMost) - before; most > 2 {
		t.Errorf("the node held %d checking engines at once (about %d MB); it may hold two", most, most*256)
	}
}

// A node hands no block of its chain over while it is changing its chain.
// What it holds at that moment is half one chain and half another, and a
// block of a branch it is about to give up again was handed over as one of
// its own (outside review, round 12, finding 11).
func TestANodeHandsNoBlockOfItsChainOverWhileItIsChangingItsChain(t *testing.T) {
	startTestChain(t, "devnet")
	freshBlockRelay(t)
	const height = 20
	if tip := storePlainBlocks(t, height, 10000); tip.Index != height {
		t.Fatalf("set-up: the chain is at block %d, want %d", tip.Index, height)
	}
	// (Blocks written straight into the file, as these are, do not move the
	// height the node goes by.)
	heightBefore := atomic.LoadInt64(&localHeightState)
	atomic.StoreInt64(&localHeightState, height)
	syncingBefore := atomic.LoadInt32(&IsSyncingActive)
	t.Cleanup(func() {
		atomic.StoreInt32(&IsSyncingActive, syncingBefore)
		atomic.StoreInt64(&localHeightState, heightBefore)
	})
	wanted := GetBlockByHeightFromDB(height - 5)
	near, far := connectedPair(t)
	ask := func() bool {
		body, _ := json.Marshal(blockAnnouncement{Height: wanted.Index, Hash: wanted.Hash})
		handleBlockRequest(near, string(body))
		_ = far.SetReadDeadline(time.Now().Add(400 * time.Millisecond))
		payload, signature, err := readFrame(far)
		if err != nil || !VerifyPayloadHMAC(payload, signature) || !strings.HasPrefix(string(payload), "BLOCK_BROADCAST:") {
			return false
		}
		var block Block
		return decodeBlockFromPeer([]byte(strings.TrimPrefix(string(payload), "BLOCK_BROADCAST:")), &block) == nil && block.Hash == wanted.Hash
	}

	atomic.StoreInt32(&IsSyncingActive, 0)
	if !ask() {
		t.Fatal("set-up: a block of the chain was not handed over when the node was not changing its chain")
	}
	atomic.StoreInt32(&IsSyncingActive, 1)
	if ask() {
		t.Error("a block of the chain was handed over while the node was changing it")
	}
	atomic.StoreInt32(&IsSyncingActive, 0)
	if !ask() {
		t.Error("a block of the chain was not handed over after the node had finished changing it")
	}
}

// A private node's block is offered to the seeds even when it knows two
// hundred other nodes. It chose eight of the nodes it knew of, seeds or not,
// and was then refused the call to every one that was not a seed, so that
// its block went to nobody when no connection was open (outside review,
// round 12, finding 12).
func TestAPrivateNodesBlockIsOfferedToTheSeedsWhenItKnowsTwoHundredOtherNodes(t *testing.T) {
	startTestChain(t, "devnet")
	t.Chdir(t.TempDir()) // no settings file of this machine's is read
	freshBlockRelay(t)
	t.Setenv("CVN_BYPASS_SEED_IP", "")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	var connections int64
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			atomic.AddInt64(&connections, 1)
			go func() {
				defer conn.Close()
				_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
				_, _ = io.Copy(io.Discard, conn)
			}()
		}
	}()
	Params.SeedHosts = []string{"127.0.0.1"}
	Params.GossipPort = listener.Addr().(*net.TCPAddr).Port
	Params.WindowsSelfSkipHost = ""
	asAPrivateNode(t, true)
	noteAnswerFrom(Params.gossipAddress("127.0.0.1")) // the seeds are not quiet
	for i := 0; i < MaxPeerMapCapacity-1; i++ {
		if i < 100 {
			heardFrom(Params.gossipAddress(fmt.Sprintf("198.51.100.%d", i+1)))
		} else {
			heardFrom(Params.gossipAddress(fmt.Sprintf("203.0.113.%d", i-99)))
		}
	}

	const blocks = 5
	for i := 0; i < blocks; i++ {
		sendToNetwork("TX_BROADCAST:{}", "")
		backgroundWork.Wait()
	}
	for deadline := time.Now().Add(time.Second); atomic.LoadInt64(&connections) < blocks && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if got := atomic.LoadInt64(&connections); got != blocks {
		t.Errorf("the seed was called %d times for %d blocks; want once for each", got, blocks)
	}
}

// A private node closes a connection to a node that is not a seed once the
// seeds answer again. It opened that connection while the seeds were quiet,
// and it used to stay open for good, so that the node at the other end went
// on seeing this node's address and every block it found (outside review,
// round 12).
func TestAPrivateNodeClosesAConnectionToAnotherNodeOnceTheSeedsAnswerAgain(t *testing.T) {
	startTestChain(t, "devnet")
	t.Chdir(t.TempDir()) // no settings file of this machine's is read
	Params.SeedHosts = []string{"203.0.113.5"}
	asAPrivateNode(t, true)
	freshBlockRelay(t)
	forgetTheLoopbackStranger()
	t.Cleanup(forgetTheLoopbackStranger)
	atomic.StoreInt64(&lastSeedAnswer, time.Now().Add(-privateFallbackAfter-time.Second).Unix())
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	accepted := make(chan net.Conn, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		accepted <- conn
		_, _ = io.Copy(io.Discard, conn)
	}()
	address := listener.Addr().String()
	if !mayCall(address) {
		t.Fatal("set-up: with the seeds quiet a private node may not call another node")
	}
	returned := make(chan struct{})
	go func() {
		runRelayUplink(address, "a-private-node")
		close(returned)
	}()
	select {
	case conn := <-accepted:
		t.Cleanup(func() { conn.Close() })
	case <-time.After(5 * time.Second):
		t.Fatal("set-up: the private node did not open a connection")
	}
	select {
	case <-returned:
		t.Fatal("the connection was closed while the seeds were still quiet")
	case <-time.After(time.Second):
	}

	noteAnswerFrom(Params.gossipAddress("203.0.113.5"))
	select {
	case <-returned:
	case <-time.After(relayPingInterval + 5*time.Second):
		t.Error("a seed answered again and the connection to another node was still open a ping interval later")
	}
}

// What a node says of itself on the screen. A public node that serves the
// network, a seed or a pool, is not told how to hide. A public miner is. A
// private node says it connects to the seeds and to the nodes its owner
// named, and how to become public.
func TestWhatANodeSaysOfItselfIsRightForPublicPrivateAndServing(t *testing.T) {
	startTestChain(t, "devnet")
	Params.SeedHosts = []string{"203.0.113.5"}
	asAPrivateNode(t, false)
	servesBefore := atomic.LoadInt32(&nodeServes)
	t.Cleanup(func() { atomic.StoreInt32(&nodeServes, servesBefore) })

	setNodeServes(true)
	if line := privacyLine(); !strings.Contains(line, "public") || strings.Contains(line, "--private") {
		t.Errorf("a public node that serves the network says of itself: %s", line)
	}
	setNodeServes(false)
	if line := privacyLine(); !strings.Contains(line, "public") || !strings.Contains(line, "--private") {
		t.Errorf("a public node that does not serve the network says of itself: %s", line)
	}
	setNodePrivate(true)
	line := privacyLine()
	if !strings.Contains(line, "private") || !strings.Contains(line, "--public") ||
		!strings.Contains(line, "connects only to the seeds and to any node its owner named") {
		t.Errorf("a private node says of itself: %s", line)
	}
}

// The address a node mines to is told to programs on its own machine, and to
// nobody else. The status page used to tell it to anyone who asked. On a
// machine with an internet address of its own that tied the address coins
// are paid to to the machine that mines them, which is what a private node
// keeps to itself (outside review, round 12).
func TestTheStatusPageTellsTheMiningAddressToThisMachineOnly(t *testing.T) {
	startTestChain(t, "devnet")
	saved := CustomMinerAddress
	CustomMinerAddress = testAddress("this-miner")
	t.Cleanup(func() { CustomMinerAddress = saved })
	told := func(from, asked string) string {
		t.Helper()
		request := httptest.NewRequest("GET", "/status", nil)
		request.RemoteAddr = from
		request.Host = asked
		answer := httptest.NewRecorder()
		statusAPI().ServeHTTP(answer, request)
		var status struct {
			Status       string `json:"status"`
			MinerAddress string `json:"miner_address"`
		}
		if err := json.Unmarshal(answer.Body.Bytes(), &status); err != nil || status.Status != "ONLINE" {
			t.Fatalf("the status page answered %q (%v)", answer.Body.String(), err)
		}
		return status.MinerAddress
	}
	for _, here := range [][2]string{{"127.0.0.1:50000", "localhost:28083"}, {"[::1]:50000", "[::1]:28083"}, {"127.0.0.1:50000", "127.0.0.1:28083"}} {
		if got := told(here[0], here[1]); got != CustomMinerAddress {
			t.Errorf("asked from this machine (%s, as %s) the status page gave the mining address %q, want %q", here[0], here[1], got, CustomMinerAddress)
		}
	}
	for _, elsewhere := range []string{"203.0.113.9:50000", "[2001:db8::9]:50000", "not an address"} {
		if got := told(elsewhere, "localhost:28083"); got != "" {
			t.Errorf("asked from elsewhere (%s) the status page gave the mining address %q, want none", elsewhere, got)
		}
	}
	// A web page open in a browser on this machine, which has pointed its own
	// name at this machine: the request comes from here, under the page's name.
	if got := told("127.0.0.1:50000", "some-page.example:28083"); got != "" {
		t.Errorf("asked from this machine under another name the status page gave the mining address %q, want none", got)
	}
}

// A node that answers a call with a list that begins with the private mark is
// not noted as one that answered, on a connection this node opened as on one
// it called. What was noted of it before is forgotten.
func TestAnUplinkHonoursAListThatBeginsWithThePrivateMark(t *testing.T) {
	startTestChain(t, "devnet")
	t.Chdir(t.TempDir())
	asAPrivateNode(t, false)
	forgetTheLoopbackStranger()
	t.Cleanup(forgetTheLoopbackStranger)
	relayUplinkMutex.Lock()
	savedCandidates := relayCandidates
	relayCandidates = map[string]time.Time{}
	relayUplinkMutex.Unlock()
	t.Cleanup(func() {
		relayUplinkMutex.Lock()
		relayCandidates = savedCandidates
		relayUplinkMutex.Unlock()
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	served := make(chan struct{})
	go func() {
		defer close(served)
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		// The subscription, the features and the hello.
		for i := 0; i < 3; i++ {
			if _, _, err := readFrame(conn); err != nil {
				return
			}
		}
		list, _ := json.Marshal([]string{peerListPrivateMark, Params.gossipAddress("203.0.113.5")})
		writeFrame(conn, "PEER_LIST:"+string(list))
		time.Sleep(150 * time.Millisecond)
	}()
	address := listener.Addr().String()
	notePeerAnswered(address) // as if it had been public before
	if !peerHasAnswered(address) {
		t.Fatal("set-up: the node is not noted as one that answered")
	}

	runRelayUplink(address, "a-node")
	<-served
	if peerHasAnswered(address) {
		t.Error("a node whose list began with the private mark is still noted as one that answered a call")
	}
}

// At most eight calls back are under way at once, and a node never calls
// itself back.
func TestAtMostEightCallsBackAreUnderWayAtOnceAndNeverToThisNodeItself(t *testing.T) {
	startTestChain(t, "devnet")
	Params.SeedHosts = []string{"203.0.113.5"}
	asAPrivateNode(t, false)
	own := Params.gossipAddress("198.51.100.250")
	ownHosts.Lock()
	ownHosts.set["198.51.100.250"] = true
	ownHosts.Unlock()
	t.Cleanup(func() {
		ownHosts.Lock()
		delete(ownHosts.set, "198.51.100.250")
		ownHosts.Unlock()
	})
	release := make(chan struct{})
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	var underWay, most, ownCalls int64
	savedCall := callPeerBack
	callPeerBack = func(address string) {
		if address == own {
			atomic.AddInt64(&ownCalls, 1)
			return
		}
		now := atomic.AddInt64(&underWay, 1)
		for {
			seen := atomic.LoadInt64(&most)
			if now <= seen || atomic.CompareAndSwapInt64(&most, seen, now) {
				break
			}
		}
		<-release
		atomic.AddInt64(&underWay, -1)
	}
	t.Cleanup(func() {
		letGo()
		backgroundWork.Wait()
		callPeerBack = savedCall
	})

	considerCallingBack(own)
	for i := 1; i <= 25; i++ {
		considerCallingBack(Params.gossipAddress(fmt.Sprintf("198.51.100.%d", i)))
	}
	for deadline := time.Now().Add(2 * time.Second); atomic.LoadInt64(&most) < peerCallBacksAtOnce && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond) // time for any call above the limit to show itself
	got := atomic.LoadInt64(&most)
	letGo()
	backgroundWork.Wait()
	if got != peerCallBacksAtOnce {
		t.Errorf("at most %d calls back were under way at once; want exactly %d with 25 nodes waiting", got, peerCallBacksAtOnce)
	}
	if calls := atomic.LoadInt64(&ownCalls); calls != 0 {
		t.Errorf("this node called itself back %d time(s)", calls)
	}
}

// The list a node passes on holds the seeds first, then the nodes that
// answered a call from it in a fixed order, and no more of them than the list
// of nodes heard from may hold.
func TestTheListANodePassesOnIsInOrderAfterTheSeedsAndHoldsNoMoreThanTheLimit(t *testing.T) {
	startTestChain(t, "devnet")
	Params.SeedHosts = []string{"203.0.113.5"}
	asAPrivateNode(t, false)
	seed := Params.gossipAddress("203.0.113.5")
	var all []string
	for i := 250; i >= 1; i-- {
		address := Params.gossipAddress(fmt.Sprintf("198.51.%d.%d", i/100, i%100))
		all = append(all, address)
		heardFrom(address)
		notePeerAnswered(address)
	}
	sort.Strings(all)

	got := peersToPassOn()
	if len(got) != 1+MaxPeerMapCapacity || got[0] != seed {
		t.Fatalf("the list holds %d entries and begins with %q; want the seed and %d nodes, %d in all", len(got), got[0], MaxPeerMapCapacity, 1+MaxPeerMapCapacity)
	}
	if want := all[:MaxPeerMapCapacity]; !reflect.DeepEqual(got[1:], want) {
		t.Error("the nodes after the seed are not the first two hundred in sorted order")
	}
}

// Of the nodes that have merely connected, only so many are asked in one
// pass, and those that answered a call from this node come first. Anyone can
// put two hundred addresses on the list by saying hello from each, and a pass
// that asked them all, two seconds apiece, never reached a node that had the
// blocks (review of the round 12 mends).
func TestOnlySoManyNodesThatMerelyConnectedAreAskedInOnePass(t *testing.T) {
	startTestChain(t, "devnet")
	t.Chdir(t.TempDir())
	Params.SeedHosts, Params.ExtraSyncURLs = []string{"203.0.113.5"}, nil
	asAPrivateNode(t, false)
	for i := 1; i <= 60; i++ {
		heardFrom(Params.gossipAddress(fmt.Sprintf("198.51.100.%d", i)))
	}
	answered := []string{"198.51.100.7", "198.51.100.33", "198.51.100.59"}
	for _, host := range answered {
		notePeerAnswered(Params.gossipAddress(host))
	}
	tiers := syncSourceTiers()
	if len(tiers) < 3 {
		t.Fatalf("the sources come in %d kinds, want at least 3", len(tiers))
	}
	strangers := tiers[2]
	if len(strangers) != strangersAskedPerPass {
		t.Fatalf("of 60 nodes that merely connected, %d would be asked in one pass; want %d", len(strangers), strangersAskedPerPass)
	}
	first := strings.Join(strangers[:len(answered)], " ")
	for _, host := range answered {
		if !strings.Contains(first, "//"+host+":") {
			t.Errorf("a node that answered a call (%s) is not among the first asked: %s", host, first)
		}
	}
}

// An answer from a node this node's owner named counts as word that the
// nodes a private node keeps to are there, also when it is an answer about
// blocks and not to a hello. On a network with no seeds a node named with
// --connect is only ever asked for blocks; it was never heard to answer, and
// after a minute and a half the private node called anyone (review of the
// round 12 mends).
func TestAnAnswerAboutBlocksFromANamedNodeKeepsAPrivateNodeToIt(t *testing.T) {
	startTestChain(t, "devnet")
	t.Chdir(t.TempDir())
	named := newStandInPeer(t, localChain())
	Params.SeedHosts, Params.ExtraSyncURLs = nil, nil
	savedNamed := operatorSyncSources
	operatorSyncSources = []string{named.server.URL}
	t.Cleanup(func() { operatorSyncSources = savedNamed })
	asAPrivateNode(t, true)
	const other = "198.51.100.7:28080"

	atomic.StoreInt64(&lastSeedAnswer, time.Now().Add(-privateFallbackAfter-time.Second).Unix())
	if !mayCall(other) {
		t.Fatal("set-up: with nothing heard for a minute and a half the private node may not call another node")
	}
	if _, work := peerChainStatus(named.server.URL); work == nil {
		t.Fatal("set-up: the named node did not answer")
	}
	if mayCall(other) {
		t.Error("the node its owner named answered a question about its blocks, and the private node still calls other nodes")
	}
}

// A private node asks nobody but the seeds, so no node that is not a seed can
// ever tell it that its chain is the one others hold, and the limit on
// replacing its own blocks never came to protect it. Now two different seeds
// holding its chain settle it. One seed does not, a seed that holds another
// chain does not count, and for a public node nothing changes: it still waits
// for a node that is not a seed (outside review, round 12, finding 9;
// Nikola's decision of 30 November 2026).
func TestTwoSeedsSettleWhatAPrivateNodeDownloaded(t *testing.T) {
	t.Chdir(t.TempDir())
	startTestChain(t, "devnet")
	chain := buildTestChain(t, 12)
	asAPrivateNode(t, true)
	t.Cleanup(func() { setInitialDownload(0, 0, false) })
	open := func() bool {
		initialDownload.Lock()
		defer initialDownload.Unlock()
		return initialDownload.open
	}

	// One seed holds this node's chain; another machine holds a shorter one.
	same := newStandInPeer(t, chain)
	same.asOnlySeed(t)
	other := newStandInPeer(t, chain[:3])
	other.alsoServeOn(t, "127.0.0.3", Params.SyncPort)
	Params.SeedHosts = []string{"127.0.0.1"}

	setInitialDownload(1, 1, true)
	trySettleInitialDownload()
	if !open() {
		t.Fatal("one seed alone settled what a private node downloaded")
	}
	Params.SeedHosts = []string{"127.0.0.1", "127.0.0.3"}
	trySettleInitialDownload()
	if !open() {
		t.Fatal("a seed that holds another chain was counted as holding this one")
	}
	if depth := countedReorgDepth(12, 1); depth != 0 {
		t.Errorf("before it is settled, %d blocks count against the limit", depth)
	}

	// A second seed that holds the same chain.
	same.alsoServeOn(t, "127.0.0.2", Params.SyncPort)
	Params.SeedHosts = []string{"127.0.0.1", "127.0.0.3", "127.0.0.2"}

	// A public node still waits for a node that is not a seed.
	setNodePrivate(false)
	trySettleInitialDownload()
	if !open() {
		t.Fatal("two seeds settled what a public node downloaded; it waits for a node that is not a seed")
	}
	setNodePrivate(true)
	trySettleInitialDownload()
	if open() {
		t.Fatal("two different seeds hold the private node's chain, and its download is still not settled")
	}
	if depth := countedReorgDepth(20, 1); depth != 8 {
		t.Errorf("blocks received after it was settled should count: 8 expected, %d counted", depth)
	}
}
