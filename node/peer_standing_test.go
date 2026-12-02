package node

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// These tests are of what a node holds against the addresses it deals with,
// and what it lets an address earn (peer_standing.go). None of it is a rule
// of the chain. What matters is that a sender is blamed only for what no
// honest node sends.

// forgetSenderStanding clears everything this node keeps against or for an
// address: a refusal, a good record and the points for faults.
func forgetSenderStanding(address string) {
	key := limitKey(address)
	BlacklistMutex.Lock()
	delete(MaliciousIPBlacklist, key)
	BlacklistMutex.Unlock()
	peerGood.Lock()
	delete(peerGood.at, key)
	peerGood.Unlock()
	IPRegistryMutex.Lock()
	delete(IPMalformedTrack, key)
	IPRegistryMutex.Unlock()
}

// standingOf starts a test with no refusal, record or fault against the
// addresses, and clears them again when the test ends. The flag that says the
// file of refusals needs writing is put back too.
func standingOf(t *testing.T, addresses ...string) {
	t.Helper()
	changed := atomic.LoadInt32(&refusedPeersChanged)
	for _, address := range addresses {
		forgetSenderStanding(address)
	}
	t.Cleanup(func() {
		for _, address := range addresses {
			forgetSenderStanding(address)
		}
		atomic.StoreInt32(&refusedPeersChanged, changed)
	})
}

// aChainOfBlocks starts a test chain with `count` blocks on it and returns
// the time of the last one.
func aChainOfBlocks(t *testing.T, count int) (timestamp int64) {
	t.Helper()
	startTestChain(t, "devnet")
	timestamp = Params.GenesisTimestamp + 100
	for i := 0; i < count; i++ {
		timestamp += 45
		extendTestChain(t, timestamp, testAddress("early"), nil)
	}
	return timestamp
}

// A block on the newest block, with its work, that breaks a rule is one no
// honest node passes on, since every node checks a block before it does. Its
// sender is refused, so it cannot send the same block again and again, each
// time at the cost of a full check.
func TestABlockThatCarriesItsWorkAndBreaksARuleGetsItsSenderRefused(t *testing.T) {
	const sender = "203.0.113.20"
	standingOf(t, sender)
	timestamp := aChainOfBlocks(t, 2)
	tip := GetLatestBlockInternal()
	tooRich := mineTestBlock(t, timestamp+45, testAddress("greedy"), nil, cvn("1000"))

	placeWireBlock(tooRich, sender)

	if !peerIsBanned(sender) {
		t.Error("the sender of a block that pays too large a reward was not refused; want it refused")
	}
	if got := GetLatestBlockInternal(); got.Hash != tip.Hash {
		t.Errorf("the newest block changed from #%d to #%d; want it unchanged", tip.Index, got.Index)
	}
	if peerHasGoodRecord(sender) {
		t.Error("the sender of a block that breaks a rule has a good record; want none")
	}
}

// An honest node can send a block from another branch, a block that is dated
// a little ahead of this node's clock, or a block this node already has. None
// of these is held against anyone.
func TestABlockFromAnotherBranchOrDatedAheadOfTheClockIsHeldAgainstNobody(t *testing.T) {
	const (
		stale    = "203.0.113.21"
		fork     = "203.0.113.22"
		ahead    = "203.0.113.23"
		again    = "203.0.113.24"
		firstOne = "203.0.113.25"
	)
	standingOf(t, stale, fork, ahead, again, firstOne)
	timestamp := aChainOfBlocks(t, 2)
	oldTwo := GetLatestBlockInternal()
	// A block that stands on block 2, built now and kept back.
	onOldTwo := mineTestBlock(t, timestamp+45, testAddress("other-branch"), nil, 0)

	// The chain goes another way from block 1: a different block 2 and 3.
	rollBackTo(t, 1)
	extendTestChain(t, timestamp, testAddress("rival"), nil)
	timestamp += 45
	extendTestChain(t, timestamp, testAddress("rival"), nil)
	if got := GetLatestBlockInternal().Index; got != 3 {
		t.Fatalf("set-up: the chain is at block %d, want 3", got)
	}

	// (a) A block from the branch left behind, and a block that is one above
	// the newest and stands on a block this node no longer holds.
	placeWireBlock(oldTwo, stale)
	if peerIsBanned(stale) {
		t.Error("the sender of a block that is below the newest block was refused; want nobody blamed")
	}
	// A block one above the newest that stands on a block of the branch
	// left behind: the chain goes back to the rival block 2 for this.
	if onOldTwo.PrevHash != oldTwo.Hash {
		t.Fatal("set-up: the kept-back block does not stand on the old block 2")
	}
	rollBackTo(t, 2)
	rivalTwo := GetLatestBlockInternal()
	if rivalTwo.Hash == oldTwo.Hash {
		t.Fatal("set-up: the rival block 2 is the old block 2")
	}
	placed, verdict := placeOnTipJudged(onOldTwo)
	holdSenderToBlock(fork, onOldTwo, placed, verdict)
	if placed || verdict != blockNotJudged {
		t.Errorf("a block that stands on a block this node does not hold gave placed %v, verdict %d; want not placed and blockNotJudged (%d)", placed, verdict, blockNotJudged)
	}
	if peerIsBanned(fork) {
		t.Error("the sender of a block from another branch was refused; want nobody blamed")
	}
	if got := judgeBlock(onOldTwo); got != blockNotJudged {
		t.Errorf("a block from another branch was judged %d; want blockNotJudged (%d)", got, blockNotJudged)
	}

	// (b) A block on the newest block, dated further ahead than the clock
	// allows. It may be good in a moment, and is not held against its sender.
	soon := time.Now().Unix() + HeartbeatMaxFutureDriftSeconds + 3600
	early := mineTestBlock(t, soon, testAddress("early-bird"), nil, 0)
	placed, verdict = placeOnTipJudged(early)
	holdSenderToBlock(ahead, early, placed, verdict)
	if placed || verdict != blockNotJudged {
		t.Errorf("a block dated ahead of the clock gave placed %v, verdict %d; want not placed and blockNotJudged (%d)", placed, verdict, blockNotJudged)
	}
	if peerIsBanned(ahead) {
		t.Error("the sender of a block dated ahead of the clock was refused; want nobody blamed")
	}

	// (c) The same sound block, delivered by a second address after the first
	// delivered it and it was stored.
	next := mineTestBlock(t, timestamp+90, testAddress("late"), nil, 0)
	placeWireBlock(next, firstOne)
	if GetLatestBlockInternal().Hash != next.Hash {
		t.Fatal("set-up: the first delivery of the sound block was not stored")
	}
	placeWireBlock(next, again)
	if peerIsBanned(again) || peerIsBanned(firstOne) {
		t.Error("an address was refused for delivering a block this node already holds; want nobody blamed")
	}
	if GetLatestBlockInternal().Hash != next.Hash {
		t.Error("the second delivery moved the newest block; want it unchanged")
	}
}

// Delivering a block that this node places on its chain earns an address a
// good record for a day. Being refused takes it away. An old record counts
// for nothing.
func TestTheFirstToDeliverABlockHasAGoodRecordAndARefusalTakesItAway(t *testing.T) {
	const sender = "203.0.113.26"
	standingOf(t, sender)
	timestamp := aChainOfBlocks(t, 1)
	block := mineTestBlock(t, timestamp+45, testAddress("miner"), nil, 0)
	if peerHasGoodRecord(sender) {
		t.Fatal("set-up: the address has a good record before it delivered anything")
	}

	placeWireBlock(block, sender)

	if GetLatestBlockInternal().Hash != block.Hash {
		t.Fatal("set-up: the block was not stored")
	}
	if !peerHasGoodRecord(sender) {
		t.Error("the address that delivered a block that was stored has no good record; want one")
	}
	banPeer(sender, "test")
	if peerHasGoodRecord(sender) {
		t.Error("an address that was refused still has a good record; want it taken away")
	}

	// While it is shut out it earns none (round 13, finding 11).
	noteGoodBlockFrom(sender)
	if peerHasGoodRecord(sender) {
		t.Error("an address that is shut out was given a good record")
	}

	// A record from before the day it lasts is over counts for nothing.
	forgetSenderStanding(sender)
	noteGoodBlockFrom(sender)
	if !peerHasGoodRecord(sender) {
		t.Fatal("set-up: a record that was just made does not count")
	}
	peerGood.Lock()
	peerGood.at[limitKey(sender)] = time.Now().Add(-goodRecordLasts - time.Minute)
	peerGood.Unlock()
	if peerHasGoodRecord(sender) {
		t.Error("a record older than a day still counts; want it to count for nothing")
	}
}

// Points are given only for a transfer that fails the checks every node makes
// before it passes a transfer on. A transfer that spends a coin this node does
// not know is sound in itself and can come from any honest node.
func TestTransfersNoNodeWouldPassOnAddUpToARefusalAndOthersDoNot(t *testing.T) {
	const (
		spoiler = "203.0.113.30"
		honest  = "203.0.113.31"
		known   = "203.0.113.33"
	)
	standingOf(t, spoiler, honest, known)
	onNetwork(t, "devnet")
	privateKey, publicKey, _, err := GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	sound, err := BuildSignedTransfer(privateKey, publicKey, testAddress("someone"), cvn("10"), cvn("0.5"), []SpendableCoin{{TxID: "TX_A", Index: 0, Amount: UnitsAmount(cvn("50"))}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CheckTransferStandalone(sound); err != nil {
		t.Fatalf("set-up: the wallet's own transfer fails the checks that need nothing else: %v", err)
	}
	// The same transfer, with a signature made for something else.
	spoiled := sound
	r, s, err := SignTransactionPayload(privateKey, "not this transfer")
	if err != nil {
		t.Fatal(err)
	}
	spoiled.Signature = r + "|" + s
	if _, err := CheckTransferStandalone(spoiled); err == nil {
		t.Fatal("set-up: the transfer with a spoiled signature passes the checks")
	}

	for i := 1; i <= 5; i++ {
		if peerIsBanned(spoiler) {
			t.Fatalf("the address was refused after %d spoiled transfers; want it refused at the fifth (two points each, ten in all)", i-1)
		}
		holdSenderToTransfer(spoiler, spoiled, errors.New("signature does not match the sender's key"))
	}
	if !peerIsBanned(spoiler) {
		t.Error("an address that sent five transfers with spoiled signatures was not refused; want it refused")
	}

	for i := 0; i < 50; i++ {
		holdSenderToTransfer(honest, sound, errors.New("coin does not exist"))
	}
	if peerIsBanned(honest) {
		t.Error("an address was refused for fifty transfers that are sound in themselves; want nobody blamed")
	}
	for i := 0; i < 50; i++ {
		holdSenderToTransfer(known, spoiled, errors.New("already known"))
		holdSenderToTransfer(known, spoiled, nil)
	}
	if peerIsBanned(known) {
		t.Error("an address was refused for transfers this node already held; want nothing counted")
	}
	IPRegistryMutex.Lock()
	points := IPMalformedTrack[limitKey(known)]
	IPRegistryMutex.Unlock()
	if points != 0 {
		t.Errorf("transfers already known gave %d points; want 0", points)
	}
}

// One malformed message can be an accident of the network. Ten are not, and
// the address is then shut out for five minutes.
func TestTenMalformedMessagesGetAnAddressRefusedForFiveMinutesAndNineDoNot(t *testing.T) {
	const sender = "203.0.113.34"
	standingOf(t, sender)

	for i := 1; i <= 9; i++ {
		flagMalformedIP(sender)
	}
	if peerIsBanned(sender) {
		t.Fatal("an address was refused after nine malformed messages; want it refused at the tenth")
	}
	flagMalformedIP(sender)
	if !peerIsBanned(sender) {
		t.Fatal("an address was not refused after ten malformed messages; want it refused")
	}
	BlacklistMutex.Lock()
	until := MaliciousIPBlacklist[limitKey(sender)]
	BlacklistMutex.Unlock()
	if left := time.Until(until); left < 4*time.Minute || left > 6*time.Minute {
		t.Errorf("the refusal lasts %v from now; want about five minutes (between 4 and 6)", left)
	}
}

// A refusal is kept in a file, so that stopping and starting a node does not
// let back in at once whoever it had just shut out. What is read back from
// the file is read with care: no refusal is longer than the longest this
// program gives, and nothing is taken from a file that is not what it wrote.
func TestARefusalOutlastsARestartAndIsNeverLongerThanTenMinutes(t *testing.T) {
	saved := Params.PeerCacheFile
	Params.PeerCacheFile = t.TempDir() + string(os.PathSeparator) + "peers.json"
	t.Cleanup(func() { Params.PeerCacheFile = saved })
	path := refusedPeersFile()
	if !strings.HasSuffix(path, "peers_refused.json") {
		t.Fatalf("the file of refusals is %q; want it named after the list of known nodes, with _refused", path)
	}
	names := []string{"198.51.100.1", "198.51.100.2", "198.51.100.3", "198.51.100.4", "not-an-address", "2001:db8::1", "2001:db8::5/64", "2001:db8::/64"}
	standingOf(t, names...)
	inTheTable := func(name string) (time.Time, bool) {
		BlacklistMutex.Lock()
		defer BlacklistMutex.Unlock()
		until, found := MaliciousIPBlacklist[name]
		return until, found
	}
	clearTheTable := func() {
		BlacklistMutex.Lock()
		for _, name := range names {
			delete(MaliciousIPBlacklist, name)
		}
		BlacklistMutex.Unlock()
	}
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0644); err != nil {
			t.Fatal(err)
		}
	}

	// A refusal that is saved comes back.
	banPeer("198.51.100.1", "test")
	saveRefusedPeers()
	clearTheTable()
	if peerIsBanned("198.51.100.1") {
		t.Fatal("set-up: the address is still refused after the table was cleared")
	}
	if loadRefusedPeers() < 1 || !peerIsBanned("198.51.100.1") {
		t.Error("a refusal that was saved is not back after the file is read; want it refused again")
	}
	clearTheTable()

	// A file written by hand: only what is sound and still running is taken.
	now := time.Now()
	entry := func(address string, until time.Time) string {
		return `{"address":"` + address + `","until":` + strconv.FormatInt(until.Unix(), 10) + `}`
	}
	write("[" + strings.Join([]string{
		entry("198.51.100.1", now.AddDate(10, 0, 0)),
		entry("198.51.100.2", now.Add(-time.Hour)),
		entry("not-an-address", now.Add(5*time.Minute)),
		entry("2001:db8::1", now.Add(5*time.Minute)),
		entry("2001:db8::5/64", now.Add(5*time.Minute)),
		entry("2001:db8::/64", now.Add(5*time.Minute)),
	}, ",") + "]")
	taken := loadRefusedPeers()
	longest := time.Now().Add(peerBanDuration)
	if until, found := inTheTable("198.51.100.1"); !found || !until.After(time.Now()) || until.After(longest) {
		t.Errorf("an entry ending ten years from now gave %v (found %v); want it taken, ending no later than %v", until, found, longest)
	}
	if _, found := inTheTable("198.51.100.2"); found {
		t.Error("an entry that ended an hour ago was taken; want it left out")
	}
	for _, name := range []string{"not-an-address", "2001:db8::1", "2001:db8::5/64"} {
		if _, found := inTheTable(name); found {
			t.Errorf("an entry named %q was taken; want only names that limitKey gives", name)
		}
	}
	if _, found := inTheTable("2001:db8::/64"); !found {
		t.Error("an entry named 2001:db8::/64 was left out; want it taken")
	}
	if taken != 2 {
		t.Errorf("%d entries were taken; want 2", taken)
	}
	clearTheTable()

	// A file that is not a list of refusals gives nothing.
	write("this is not a list of refusals")
	if taken := loadRefusedPeers(); taken != 0 || peerIsBanned("198.51.100.1") {
		t.Errorf("a file of garbage gave %d refusals; want none", taken)
	}

	// A file larger than this program ever writes gives nothing, even though
	// what is in it is sound.
	sound := "[" + entry("198.51.100.3", now.Add(5*time.Minute)) + "]"
	write(sound + strings.Repeat(" ", refusedPeersFileLimit+1-len(sound)))
	if taken := loadRefusedPeers(); taken != 0 || peerIsBanned("198.51.100.3") {
		t.Errorf("a file larger than %d bytes gave %d refusals; want none", refusedPeersFileLimit, taken)
	}
}

// readUntilItEnds reads from the far end of a connection until it ends, and
// reports whether it ended (and was not merely quiet) within the time given.
func readUntilItEnds(far net.Conn, within time.Duration) bool {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		_ = far.SetReadDeadline(deadline)
		if _, _, err := readFrame(far); err != nil {
			var netErr net.Error
			return !(errors.As(err, &netErr) && netErr.Timeout())
		}
	}
	return false
}

// An address refused while its connection is open used to go on being heard
// on it. Now the connection is closed at the next message.
func TestAConnectionOpenWhenItsAddressIsRefusedIsClosedAtItsNextMessage(t *testing.T) {
	const loopback = "127.0.0.1"
	aNodeNobodyElseCanHelp(t)
	standingOf(t, loopback)
	far := aConnectionToThisNode(t)

	banPeer(loopback, "test")
	writeFrame(far, peerPing())

	if !readUntilItEnds(far, 5*time.Second) {
		t.Error("the connection of a refused address was still open five seconds after its next message; want it closed")
	}
}

// When every shared place for a node that connects is taken, an address with
// a good record is given the place of one without. Which one is drawn by lot
// (see TestTheHolderThatMakesWayIsChosenByLot); here the lot is set to fall
// on the one that connected last. An address without a record can never push
// anyone out.
func TestWhenEveryPlaceIsTakenAnAddressWithAGoodRecordIsGivenThePlaceOfOneWithout(t *testing.T) {
	addresses := []string{"198.51.100.11", "198.51.100.12", "198.51.100.13", "198.51.100.14", "198.51.100.15", "198.51.100.16", "198.51.100.17"}
	standingOf(t, addresses...)
	savedLot := choosePlaceToTake
	choosePlaceToTake = func(n int) int { return n - 1 }
	t.Cleanup(func() { choosePlaceToTake = savedLot })
	savedPool := MaxMeshConnectionPool
	pooledPlaces.Lock()
	savedHeld := pooledPlaces.held
	pooledPlaces.held = make(map[net.Conn]*pooledPlace)
	pooledPlaces.Unlock()
	MaxMeshConnectionPool = make(chan struct{}, 2)
	t.Cleanup(func() {
		MaxMeshConnectionPool = savedPool
		pooledPlaces.Lock()
		pooledPlaces.held = savedHeld
		pooledPlaces.Unlock()
	})
	heldNow := func() int {
		pooledPlaces.Lock()
		defer pooledPlaces.Unlock()
		return len(pooledPlaces.held)
	}
	// stillOpen says whether nothing has ended the far end of a connection.
	stillOpen := func(far net.Conn) bool {
		_ = far.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
		var one [1]byte
		_, err := far.Read(one[:])
		var netErr net.Error
		return errors.As(err, &netErr) && netErr.Timeout()
	}

	nearOne, farOne := connectedPair(t)
	nearTwo, farTwo := connectedPair(t)
	nearThree, _ := connectedPair(t)
	nearGood, _ := connectedPair(t)
	if !takePooledPlace(nearOne, addresses[0]) {
		t.Fatal("the first address was given no place while there were two free")
	}
	time.Sleep(10 * time.Millisecond) // so that one connected last, beyond doubt
	if !takePooledPlace(nearTwo, addresses[1]) {
		t.Fatal("the second address was given no place while there was one free")
	}
	if takePooledPlace(nearThree, addresses[2]) {
		t.Error("a third address with no good record was given a place when all were taken; want it turned away")
	}
	if len(MaxMeshConnectionPool) != 2 || heldNow() != 2 {
		t.Fatalf("with two places taken the pool holds %d and %d connections are listed; want 2 and 2", len(MaxMeshConnectionPool), heldNow())
	}

	noteGoodBlockFrom(addresses[3])
	if !takePooledPlace(nearGood, addresses[3]) {
		t.Fatal("an address with a good record was turned away; want it given the place of one without")
	}
	if !readUntilItEnds(farTwo, 3*time.Second) {
		t.Error("the connection that connected last was not closed to make way; want it closed")
	}
	if !stillOpen(farOne) {
		t.Error("the connection that connected first was closed; want only the last one to make way")
	}
	if len(MaxMeshConnectionPool) != 2 || heldNow() != 2 {
		t.Errorf("after the change of places the pool holds %d and %d connections are listed; want 2 and 2", len(MaxMeshConnectionPool), heldNow())
	}

	// The connection that made way ends, and has no place to give back.
	givePooledPlaceBack(nearTwo)
	if len(MaxMeshConnectionPool) != 2 || heldNow() != 2 {
		t.Errorf("the connection that made way gave back a place it no longer held: the pool holds %d, %d listed; want 2 and 2", len(MaxMeshConnectionPool), heldNow())
	}
	// A holder that ends gives its place back.
	givePooledPlaceBack(nearOne)
	if len(MaxMeshConnectionPool) != 1 || heldNow() != 1 {
		t.Errorf("a holder ended: the pool holds %d, %d listed; want 1 and 1", len(MaxMeshConnectionPool), heldNow())
	}
	givePooledPlaceBack(nearGood)
	if len(MaxMeshConnectionPool) != 0 || heldNow() != 0 {
		t.Errorf("every holder ended: the pool holds %d, %d listed; want 0 and 0", len(MaxMeshConnectionPool), heldNow())
	}

	// When every holder has a good record, nobody is pushed out.
	nearA, farA := connectedPair(t)
	nearB, farB := connectedPair(t)
	nearNew, _ := connectedPair(t)
	noteGoodBlockFrom(addresses[4])
	noteGoodBlockFrom(addresses[5])
	noteGoodBlockFrom(addresses[6])
	if !takePooledPlace(nearA, addresses[4]) || !takePooledPlace(nearB, addresses[5]) {
		t.Fatal("two addresses with good records were not given the two free places")
	}
	if takePooledPlace(nearNew, addresses[6]) {
		t.Error("a newcomer with a good record was given the place of a holder that also has one; want it turned away")
	}
	if !stillOpen(farA) || !stillOpen(farB) {
		t.Error("a holder with a good record was closed to make way; want both left open")
	}
	givePooledPlaceBack(nearA)
	givePooledPlaceBack(nearB)
}

// aSmallPoolOfPlaces makes the shared places for nodes that connect only
// `size` in number for one test, with nobody holding any, and puts everything
// back afterwards.
func aSmallPoolOfPlaces(t *testing.T, size int) {
	t.Helper()
	savedPool := MaxMeshConnectionPool
	pooledPlaces.Lock()
	savedHeld, savedTook := pooledPlaces.held, pooledPlaces.tookAt
	pooledPlaces.held = make(map[net.Conn]*pooledPlace)
	pooledPlaces.tookAt = make(map[string]time.Time)
	pooledPlaces.Unlock()
	MaxMeshConnectionPool = make(chan struct{}, size)
	t.Cleanup(func() {
		MaxMeshConnectionPool = savedPool
		pooledPlaces.Lock()
		pooledPlaces.held, pooledPlaces.tookAt = savedHeld, savedTook
		pooledPlaces.Unlock()
	})
}

// An address with a good record is given another's place once, and not again
// for a while. Otherwise it could come and go, and push out whoever connected
// last each time it came back (found by a reviewer of this change).
func TestAnAddressIsGivenAnothersPlaceOnlyOnceInAWhile(t *testing.T) {
	const first, good, second = "198.51.100.21", "198.51.100.22", "198.51.100.23"
	standingOf(t, first, good, second)
	aSmallPoolOfPlaces(t, 1)
	nearFirst, _ := connectedPair(t)
	nearGood, _ := connectedPair(t)
	nearSecond, _ := connectedPair(t)
	nearGoodAgain, _ := connectedPair(t)
	noteGoodBlockFrom(good)

	if !takePooledPlace(nearFirst, first) {
		t.Fatal("set-up: the one free place was not given")
	}
	if !takePooledPlace(nearGood, good) {
		t.Fatal("an address with a good record was not given the place of one without")
	}
	givePooledPlaceBack(nearFirst) // the connection that made way ends; it holds nothing
	givePooledPlaceBack(nearGood)  // the address with the record goes away
	if !takePooledPlace(nearSecond, second) {
		t.Fatal("set-up: the place that came free was not given")
	}

	if takePooledPlace(nearGoodAgain, good) {
		t.Error("an address that was given another's place a moment ago was given one again; want it turned away until some time has passed")
	}
	// Once that time has passed, it is given a place again.
	pooledPlaces.Lock()
	pooledPlaces.tookAt[good] = time.Now().Add(-placeTakingEvery - time.Second)
	pooledPlaces.Unlock()
	if !takePooledPlace(nearGoodAgain, good) {
		t.Error("an address with a good record was turned away although its wait was over; want it given the place of one without")
	}
	givePooledPlaceBack(nearSecond) // it made way; it holds nothing
	givePooledPlaceBack(nearGoodAgain)
	if len(MaxMeshConnectionPool) != 0 {
		t.Errorf("with every connection ended the pool still holds %d; want 0", len(MaxMeshConnectionPool))
	}
}

// A seed is not shut out for what gets a stranger shut out. A seed passes on
// only what it has checked, so when this node reads a seed's block as breaking
// a rule, the likelier reason is that this node runs another release. A miner
// that shut out its seeds would have nobody left to talk to. Its owner is told
// instead, once and not at every block.
func TestASeedIsNotShutOutForWhatGetsAStrangerShutOut(t *testing.T) {
	const seed, stranger = "203.0.113.40", "203.0.113.41"
	standingOf(t, seed, stranger)
	keepTheTerminalLines(t)
	savedSeeds := Params.SeedHosts
	Params.SeedHosts = []string{seed}
	savedSaid := atomic.LoadInt64(&saidTrustedNodeDisagrees)
	atomic.StoreInt64(&saidTrustedNodeDisagrees, 0)
	t.Cleanup(func() {
		Params.SeedHosts = savedSeeds
		atomic.StoreInt64(&saidTrustedNodeDisagrees, savedSaid)
	})
	block := Block{Index: 7}

	holdSenderToBlock(stranger, block, false, blockBreaksARule)
	if !peerIsBanned(stranger) {
		t.Fatal("set-up: a stranger that sent a block which breaks a rule was not refused")
	}
	logMutex.Lock()
	before := len(liveTerminalEventLogs)
	logMutex.Unlock()
	holdSenderToBlock(seed, block, false, blockBreaksARule)
	holdSenderToBlock(seed, block, false, blockBreaksARule)
	if peerIsBanned(seed) {
		t.Error("a seed was shut out for a block this node reads as breaking a rule; want it left in and the owner told")
	}
	logMutex.Lock()
	told := append([]string(nil), liveTerminalEventLogs[before:]...)
	logMutex.Unlock()
	if len(told) != 1 || !strings.Contains(told[0], "release") {
		t.Errorf("the owner was told %d times (%q); want once, with a word about which release the node runs", len(told), told)
	}

	for i := 0; i < 3*faultsBeforeRefusal; i++ {
		flagMalformedIP(seed)
	}
	if peerIsBanned(seed) {
		t.Error("a seed was shut out for malformed messages; want it left in")
	}
}

// The whole way, from the wire: transfers that are not sound in themselves,
// sent down a connection, get the address they came from refused, and the
// connection is closed at its next message.
func TestTransfersNoNodeWouldPassOnSentDownAConnectionGetItsAddressRefused(t *testing.T) {
	const loopback = "127.0.0.1"
	aNodeNobodyElseCanHelp(t)
	standingOf(t, loopback)
	privateKey, publicKey, _, err := GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	spoiled, err := BuildSignedTransfer(privateKey, publicKey, testAddress("someone"), cvn("10"), cvn("0.5"), []SpendableCoin{{TxID: "TX_A", Index: 0, Amount: UnitsAmount(cvn("50"))}})
	if err != nil {
		t.Fatal(err)
	}
	r, s, err := SignTransactionPayload(privateKey, "not this transfer")
	if err != nil {
		t.Fatal(err)
	}
	spoiled.Signature = r + "|" + s
	if _, err := CheckTransferStandalone(spoiled); err == nil {
		t.Fatal("set-up: the transfer with a spoiled signature passes the checks")
	}
	encoded, err := json.Marshal(spoiled)
	if err != nil {
		t.Fatal(err)
	}
	far := aConnectionToThisNode(t)

	for i := 0; i < 8; i++ {
		writeFrame(far, "TX_BROADCAST:"+string(encoded))
	}

	deadline := time.Now().Add(5 * time.Second)
	for !peerIsBanned(loopback) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !peerIsBanned(loopback) {
		t.Fatal("eight transfers with spoiled signatures came down a connection and its address was not refused; want it refused after the fifth")
	}
	writeFrame(far, peerPing())
	if !readUntilItEnds(far, 5*time.Second) {
		t.Error("the connection was still open five seconds after the next message; want it closed")
	}
}
