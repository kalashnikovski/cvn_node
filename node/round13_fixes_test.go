package node

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.etcd.io/bbolt"
)

// The tests of what outside review round 13 found (an AI reviewer, of commit
// 5a00e37). Most are the reviewer's own tests turned round: each failed on
// the code as it was.

// A proof of work that cannot be worked out on this node is not a false
// proof. The block whose identifier is the key for a height is in this
// node's own file; when it cannot be read, no proof at that height can be
// checked. That used to count as bad work, and whoever sent the next block
// was shut out for ten minutes, a seed like anyone else (finding 1).
func TestAProofThatCannotBeCheckedIsHeldAgainstNobody(t *testing.T) {
	ts := startRandomXChain(t, []PowEra{{FromHeight: 1, Algorithm: PowRandomX, MinDifficulty: 4}})
	freshBlockRelay(t)
	keepTheTerminalLines(t)
	const sender = "203.0.113.61"
	standingOf(t, sender)
	for height := 1; height <= 6; height++ {
		*ts += 45
		extendTestChain(t, *ts, testAddress("miner"), nil)
	}
	sound := mineTestBlock(t, *ts+45, testAddress("miner"), nil, 0)
	if got := judgeBlock(sound); got != blockSound {
		t.Fatalf("set-up: the block is judged %d before anything is damaged; want sound", got)
	}
	if blockCarriesBadWork(sound) {
		t.Fatal("set-up: a sound block is said to carry bad work")
	}
	keyHeight := powKeyHeight(sound.Index)
	if keyHeight <= 0 {
		t.Fatalf("set-up: the key for block #%d is the first block; this test needs a later one", sound.Index)
	}
	forgetProofs()
	updateDB(t, func(dbTx *bbolt.Tx) error {
		return dbTx.Bucket(blocksBucket).Put(chainWorkKey(keyHeight), []byte("{cannot be read"))
	})

	if valid, checked := blockProofJudged(sound, sound.Difficulty, ""); valid || checked {
		t.Fatalf("with the key block unreadable the proof is said to be valid=%v, checked=%v; want neither", valid, checked)
	}
	if BlockProofValid(sound, sound.Difficulty) {
		t.Error("a proof that cannot be checked is said to be valid; a block must still not be accepted on it")
	}
	if blockCarriesBadWork(sound) {
		t.Error("a block whose proof could not be checked here is said to carry bad work; want nobody blamed")
	}
	if got := judgeBlock(sound); got != blockOwnDamage {
		t.Errorf("the block is judged %d; want this node's own damage (%d)", got, blockOwnDamage)
	}
	tip := GetLatestBlockInternal()
	placeWireBlock(sound, sender)
	if peerIsBanned(sender) {
		t.Error("the sender of a block this node could not check was shut out")
	}
	if got := GetLatestBlockInternal(); got.Hash != tip.Hash {
		t.Errorf("a block that could not be checked was placed: the newest block is #%d, want #%d still", got.Index, tip.Index)
	}
	if !blockCheckHeldOff(tip.Hash) {
		t.Error("the node did not note its own trouble; want it to hold off comparing chains")
	}
}

// The check for bad work reads the newest block, and the difficulty asked of
// the block after it, with the chain held still. It read them with nothing
// held, and a chain that changed between the two readings gave a figure
// worked out from two chains (finding 1).
func TestTheBadWorkCheckWaitsWhileTheChainIsHeld(t *testing.T) {
	startTestChain(t, "devnet")
	ts := Params.GenesisTimestamp + 100
	extendTestChain(t, ts, testAddress("miner"), nil)
	block := mineTestBlock(t, ts+45, testAddress("miner"), nil, 0)

	StateMutex.Lock()
	answered := make(chan bool, 1)
	go func() { answered <- blockCarriesBadWork(block) }()
	select {
	case <-answered:
		StateMutex.Unlock()
		t.Fatal("the check answered while the chain was held by another; want it to wait")
	case <-time.After(200 * time.Millisecond):
	}
	StateMutex.Unlock()
	select {
	case bad := <-answered:
		if bad {
			t.Error("a sound block on the newest block is said to carry bad work")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the check never answered once the chain was free")
	}
}

// A seed, or a node the owner named, is shut out on no path, and from no
// file. One path did not look: a block said to carry bad work shut out
// whoever sent it. Every seed passes on the same block, so a miner could
// lose all of them at once (finding 1).
func TestASeedIsShutOutOnNoPathAndFromNoFile(t *testing.T) {
	const seed, stranger, inTheFile = "198.51.100.71", "198.51.100.72", "198.51.100.73"
	standingOf(t, seed, stranger, inTheFile)
	keepTheTerminalLines(t)
	savedSeeds, savedCache := Params.SeedHosts, Params.PeerCacheFile
	Params.SeedHosts = []string{seed}
	Params.PeerCacheFile = filepath.Join(t.TempDir(), "peers.json")
	t.Cleanup(func() { Params.SeedHosts, Params.PeerCacheFile = savedSeeds, savedCache })

	banPeer(seed, "sent a block with invalid proof of work")
	refusePeer(limitKey(seed), time.Minute)
	if peerIsBanned(seed) {
		t.Error("a seed was shut out; want it never shut out, whatever it is said to have sent")
	}
	banPeer(stranger, "sent a block with invalid proof of work")
	if !peerIsBanned(stranger) {
		t.Error("an address that is not a seed was not shut out for the same thing")
	}

	until := time.Now().Add(5 * time.Minute).Unix()
	file := fmt.Sprintf(`[{"address":%q,"until":%d},{"address":%q,"until":%d}]`, seed, until, inTheFile, until)
	if err := os.WriteFile(refusedPeersFile(), []byte(file), 0600); err != nil {
		t.Fatal(err)
	}
	atomic.StoreInt32(&refusedPeersChanged, 0)
	if taken := loadRefusedPeers(); taken != 1 {
		t.Errorf("%d refusals were taken from the file; want 1, the one that is not a seed's", taken)
	}
	if peerIsBanned(seed) {
		t.Error("a seed was shut out from the file of refusals")
	}
	if !peerIsBanned(inTheFile) {
		t.Error("the other address in the file was not shut out")
	}
	if atomic.LoadInt32(&refusedPeersChanged) != 1 {
		t.Error("an entry of the file was passed over and the file is not marked to be written again")
	}
}

// The difficulty rule reads blocks below the one a new block stands on.
// Where one of them is not in this node's file it goes on with a figure of
// its own, and a sound block then looks as if it claimed the wrong
// difficulty. That is this node's damage. It was read as a block that
// breaks a rule, and its sender was shut out (finding 2).
func TestABlockMeasuredWithoutABlockTheDifficultyRuleReadsIsHeldAgainstNobody(t *testing.T) {
	startTestChain(t, "devnet")
	keepTheTerminalLines(t)
	const sender = "203.0.113.55"
	standingOf(t, sender)
	ts := Params.GenesisTimestamp + 100
	for i := 1; i <= 11; i++ {
		ts += 45
		extendTestChain(t, ts, testAddress("miner"), nil)
	}
	// Block #12 comes fast, so that what #13 must carry depends on the date
	// of #11.
	ts += 5
	parent := extendTestChain(t, ts, testAddress("miner"), nil)
	sound := mineTestBlock(t, ts+45, testAddress("miner"), nil, 0)
	if got := judgeBlock(sound); got != blockSound {
		t.Fatalf("set-up: block #%d is judged %d before anything is damaged; want sound", sound.Index, got)
	}
	if !difficultyRecordsReadable(parent) {
		t.Fatal("set-up: with the file whole, the blocks the rule reads are said not to be readable")
	}
	updateDB(t, func(dbTx *bbolt.Tx) error {
		return dbTx.Bucket(blocksBucket).Put(chainWorkKey(parent.Index-1), []byte("{cannot be read"))
	})
	if difficultyRecordsReadable(parent) {
		t.Fatal("with block #11 unreadable, the blocks the rule reads are said to be readable")
	}
	if CalculateNextDifficulty(parent, sound.Timestamp) == sound.Difficulty {
		t.Fatal("set-up: the rule gives the same figure without block #11; the test shows nothing")
	}

	tip := GetLatestBlockInternal()
	if got := judgeBlock(sound); got != blockOwnDamage {
		t.Errorf("the block is judged %d; want this node's own damage (%d)", got, blockOwnDamage)
	}
	if blockCarriesBadWork(sound) {
		t.Error("the block is said to carry bad work, on a figure worked out without a block the rule reads")
	}
	placeWireBlock(sound, sender)
	if peerIsBanned(sender) {
		t.Error("the sender of a sound block was shut out because this node could not read one of its own blocks")
	}
	if !blockCheckHeldOff(tip.Hash) {
		t.Error("the node did not note its own trouble")
	}
}

// A block dated a little further ahead than this node's clock allows is
// good a few seconds later, and was rightly taken by a node whose clock runs
// a few seconds ahead. A miner dates a late block close to the limit on
// purpose. The source that passed it on used to be set aside for ten minutes
// (finding 4).
func TestASourceIsNotSetAsideForABlockDatedALittleAheadOfTheClock(t *testing.T) {
	startTestChain(t, "devnet")
	ts := Params.GenesisTimestamp + 100
	extendTestChain(t, ts, testAddress("shared"), nil)
	tipBefore := GetLatestBlockInternal()

	ahead := mineTestBlock(t, time.Now().Unix()+HeartbeatMaxFutureDriftSeconds+5, testAddress("miner"), nil, 0)
	if got := judgeBlock(ahead); got != blockNotJudged {
		t.Fatalf("set-up: the block dated ahead is judged %d; want not judged", got)
	}
	if !blockDatedJustAhead(ahead) {
		t.Fatal("set-up: the block is not counted as dated just ahead")
	}
	farAhead := ahead
	farAhead.Timestamp = time.Now().Unix() + 2*HeartbeatMaxFutureDriftSeconds + 60
	onTime := ahead
	onTime.Timestamp = time.Now().Unix()
	if blockDatedJustAhead(farAhead) || blockDatedJustAhead(onTime) {
		t.Error("a block dated far ahead, or not ahead at all, is counted as dated just ahead")
	}

	source := serveMockSyncPeer(t, []Block{GetBlockByHeightFromDB(0), tipBefore, ahead})
	savedSeeds, savedExtra := Params.SeedHosts, Params.ExtraSyncURLs
	Params.SeedHosts, Params.ExtraSyncURLs = nil, []string{source.URL}
	t.Cleanup(func() {
		Params.SeedHosts, Params.ExtraSyncURLs = savedSeeds, savedExtra
		syncSetAside.Lock()
		delete(syncSetAside.until, source.URL)
		syncSetAside.Unlock()
	})

	TriggerActiveReSyncPass()
	if syncSourceIsSetAside(source.URL) {
		t.Error("the source was set aside for a block dated a few seconds ahead of this node's clock")
	}
	if got := GetLatestBlockInternal(); got.Hash != tipBefore.Hash {
		t.Errorf("the block dated ahead was taken: the newest block is #%d", got.Index)
	}
}

// Every kind of node clears out what it remembers of addresses and keeps the
// next key's checking engine ready. A node that does not mine, which is what
// a seed is, did neither (finding 5).
func TestANodeThatDoesNotMineClearsOutItsTablesToo(t *testing.T) {
	raw, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	source := strings.ReplaceAll(string(raw), "\r\n", "\n")
	branches := strings.Index(source, "\tif seedOnly {\n\t\tannounceNetworkStatus(")
	if branches < 0 {
		t.Fatal("set-up: the place where a node that does not mine parts from the others was not found in main.go")
	}
	for _, started := range []string{"go runTableJanitor()", "go runVerifyKeyWarmer()"} {
		if count := strings.Count(source, started); count != 1 {
			t.Errorf("%q is in main.go %d times; want once, for every kind of node", started, count)
			continue
		}
		if at := strings.Index(source, started); at > branches {
			t.Errorf("%q comes after the node that does not mine has parted from the others; want it before", started)
		}
	}
}

// The count of points and the table of allowances each have a limit. They
// had none between one clearing out and the next (finding 5).
func TestTheTablesKeptForAddressesHaveALimit(t *testing.T) {
	IPRegistryMutex.Lock()
	savedPoints := IPMalformedTrack
	IPMalformedTrack = make(map[string]int)
	IPRegistryMutex.Unlock()
	IPTokensMutex.Lock()
	savedLimiters, savedSwept := IPTokensMap, limitersSweptAt
	IPTokensMap = make(map[string]*TokenBucket)
	IPTokensMutex.Unlock()
	t.Cleanup(func() {
		IPRegistryMutex.Lock()
		IPMalformedTrack = savedPoints
		IPRegistryMutex.Unlock()
		IPTokensMutex.Lock()
		IPTokensMap, limitersSweptAt = savedLimiters, savedSwept
		IPTokensMutex.Unlock()
	})

	for i := 0; i < 2*faultCountsKept+10; i++ {
		flagMalformedIP(fmt.Sprintf("2001:db8:%x:%x::1", i/256+1, i%256))
	}
	IPRegistryMutex.Lock()
	counted := len(IPMalformedTrack)
	IPRegistryMutex.Unlock()
	if counted > faultCountsKept {
		t.Errorf("points are counted against %d addresses; want at most %d", counted, faultCountsKept)
	}

	for i := 0; i < ipLimitersKept; i++ {
		GetIPRateLimiter(fmt.Sprintf("address-%d", i))
	}
	if got := GetIPRateLimiter("one too many"); got != sharedLimiter {
		t.Error("with the table full a new address was given an allowance of its own; want the shared one")
	}
	IPTokensMutex.Lock()
	kept := len(IPTokensMap)
	IPTokensMutex.Unlock()
	if kept > ipLimitersKept {
		t.Errorf("%d allowances are kept; want at most %d", kept, ipLimitersKept)
	}
	// Those not used for a minute give way, once the second between two
	// clearings has passed.
	IPTokensMutex.Lock()
	for _, limiter := range IPTokensMap {
		limiter.lastRefill = time.Now().Add(-2 * time.Minute)
	}
	limitersSweptAt = time.Time{}
	IPTokensMutex.Unlock()
	if got := GetIPRateLimiter("after the clearing"); got == sharedLimiter {
		t.Error("with every allowance unused for two minutes a new address was still given the shared one")
	}
}

// A refusal read from the file that is dated further ahead than a refusal
// ever lasts is cut down to ten minutes, and the file is written again
// without it. It was cut down in memory only, and shut its address out for
// ten minutes more at every start (finding 5).
func TestARefusalCutDownOnReadingIsWrittenBack(t *testing.T) {
	const address = "198.51.100.199"
	standingOf(t, address)
	savedCache := Params.PeerCacheFile
	Params.PeerCacheFile = filepath.Join(t.TempDir(), "peers.json")
	t.Cleanup(func() { Params.PeerCacheFile = savedCache })
	file := fmt.Sprintf(`[{"address":%q,"until":%d}]`, address, time.Now().Add(365*24*time.Hour).Unix())
	if err := os.WriteFile(refusedPeersFile(), []byte(file), 0600); err != nil {
		t.Fatal(err)
	}
	atomic.StoreInt32(&refusedPeersChanged, 0)
	if taken := loadRefusedPeers(); taken != 1 {
		t.Fatalf("%d refusals were taken; want 1", taken)
	}
	if atomic.LoadInt32(&refusedPeersChanged) != 1 {
		t.Fatal("a refusal was cut down to ten minutes and the file is not marked to be written again")
	}
	if !saveRefusedPeers() {
		t.Fatal("the file could not be written")
	}
	raw, err := os.ReadFile(refusedPeersFile())
	if err != nil {
		t.Fatal(err)
	}
	var stored []savedRefusal
	if json.Unmarshal(raw, &stored) != nil || len(stored) != 1 {
		t.Fatalf("the file written back holds %q; want the one refusal", raw)
	}
	if latest := time.Now().Add(peerBanDuration + time.Minute).Unix(); stored[0].Until > latest {
		t.Errorf("the file written back still shuts the address out for %d minutes; want ten at most", (stored[0].Until-time.Now().Unix())/60)
	}
}

// fillTheNewcomersHalf takes the whole of the room that addresses without a
// good record may hold between them, and gives it back when the test ends.
func fillTheNewcomersHalf(t *testing.T) {
	t.Helper()
	var shares []*roomShare
	t.Cleanup(func() {
		for _, share := range shares {
			share.give(share.held)
		}
	})
	for i := 0; int64(i) < newcomersRoomBytes/strangerShareBytes; i++ {
		address := fmt.Sprintf("198.51.100.%d", 80+i)
		standingOf(t, address)
		share := roomShareFor(address).(*roomShare)
		if !share.take(strangerShareBytes) {
			t.Fatalf("set-up: address %d could not take its share of the room", i)
		}
		shares = append(shares, share)
	}
}

// An answer this node asked for is not held to the newcomers' half of the
// room. A few addresses can fill that half, and a seed that had just been
// restarted, with no good record of anyone, then let go of every answer from
// the miner it was asking for its chain (finding 6).
func TestAnAnswerThisNodeAskedForIsNotHeldToTheNewcomersHalf(t *testing.T) {
	fillTheNewcomersHalf(t)
	const asked = "198.51.100.90"
	standingOf(t, asked)
	near, _ := connectedPair(t)
	share := roomShareFor(asked).(*roomShare)
	share.conn = near
	const answerBytes = 1 << 20
	if share.take(answerBytes) {
		share.give(answerBytes)
		t.Fatal("set-up: with the newcomers' half full, an address without a good record still found room")
	}

	chainAsks.Lock()
	chainAsks.next++
	number := chainAsks.next
	chainAsks.waiting[number] = &chainAsk{conn: near, answer: make(chan string, 1)}
	chainAsks.Unlock()
	t.Cleanup(func() {
		chainAsks.Lock()
		delete(chainAsks.waiting, number)
		chainAsks.Unlock()
	})
	if !answerAwaitedOn(near) {
		t.Fatal("set-up: no answer is said to be awaited on the connection")
	}
	if !share.take(answerBytes) {
		t.Fatal("an answer this node asked for found no room; want it outside the newcomers' half")
	}
	share.give(answerBytes)
	strangersFrameRoom.Lock()
	newcomers := strangersFrameRoom.newcomersHeld
	strangersFrameRoom.Unlock()
	if newcomers != newcomersRoomBytes {
		t.Errorf("after the answer the newcomers hold %d bytes; want %d, as before it", newcomers, int64(newcomersRoomBytes))
	}
}

// The count of large messages that found no room starts again at every
// message that came whole. It ran over the whole life of a connection, and
// the eighth closed it, however many good messages lay between (finding 6).
func TestAConnectionIsNotClosedForLargeMessagesWithoutRoomWhenGoodOnesLieBetween(t *testing.T) {
	aNodeNobodyElseCanHelp(t)
	standingOf(t, "127.0.0.1")
	fillTheNewcomersHalf(t)
	far := aConnectionToThisNode(t)
	large := "PEER_LIST:" + strings.Repeat("a", 20<<10)
	for i := 0; i < framesWithoutRoomAtMost+2; i++ {
		writeFrame(far, peerPingText+peerPingPrivateMark)
		writeFrame(far, large)
	}
	if readUntilItEnds(far, 2*time.Second) {
		t.Errorf("the connection was closed after %d large messages without room, each with a good message before it", framesWithoutRoomAtMost+2)
	}
}

// Two spellings of one seed are one seed, and a download in which blocks of
// this node's own were replaced is not settled as if nothing had been
// downloaded (finding 7).
func TestOneSeedWrittenTwoWaysDoesNotSettleAPrivateNodesDownload(t *testing.T) {
	t.Chdir(t.TempDir())
	startTestChain(t, "devnet")
	chain := buildTestChain(t, 12)
	asAPrivateNode(t, true)
	forgetWhoMayBeAsked(t)
	t.Cleanup(func() { setInitialDownload(0, 0, false) })
	isOpen := func() bool {
		initialDownload.Lock()
		defer initialDownload.Unlock()
		return initialDownload.open
	}

	onlySeed := newStandInPeer(t, chain)
	onlySeed.asOnlySeed(t)
	savedSeeds := Params.SeedHosts
	t.Cleanup(func() { Params.SeedHosts = savedSeeds })
	Params.SeedHosts = []string{"127.0.0.1", "::ffff:127.0.0.1"}
	if got := seedsThatHold(10, chain[10].Hash); got != 1 {
		t.Errorf("one seed written two ways is counted as %d seeds; want 1", got)
	}
	setInitialDownload(1, 1, true)
	trySettleInitialDownload()
	if !isOpen() {
		t.Error("one seed written two ways settled a private node's download; want it left open")
	}
}

func TestADownloadInWhichBlocksWereReplacedIsNotSettledAsIfNothingCame(t *testing.T) {
	t.Chdir(t.TempDir())
	startTestChain(t, "devnet")
	buildTestChain(t, 12)
	asAPrivateNode(t, true)
	forgetWhoMayBeAsked(t)
	savedSeeds, savedExtra := Params.SeedHosts, Params.ExtraSyncURLs
	Params.SeedHosts, Params.ExtraSyncURLs = nil, nil
	t.Cleanup(func() {
		Params.SeedHosts, Params.ExtraSyncURLs = savedSeeds, savedExtra
		setInitialDownload(0, 0, false)
	})
	isOpen := func() bool {
		initialDownload.Lock()
		defer initialDownload.Unlock()
		return initialDownload.open
	}
	above := GetLatestBlockInternal().Index + 8

	// Nothing came and nothing was replaced: there is nothing taken on
	// anybody's word, and the download is settled.
	setInitialDownload(above, above, true)
	trySettleInitialDownload()
	if isOpen() {
		t.Fatal("a node that downloaded nothing and replaced nothing was left unsettled")
	}
	// The node stands no higher than it began, but a pass took blocks of
	// its own off for another chain. Nobody else is there to hold that
	// chain, so it stays open.
	setInitialDownload(above, above, true)
	noteDownloadReplacedBlocks()
	trySettleInitialDownload()
	if !isOpen() {
		t.Error("a download in which blocks were replaced was settled with nobody else holding the chain")
	}
	// Once settled, a later replacing of blocks is not noted.
	setInitialDownload(above, above, false)
	noteDownloadReplacedBlocks()
	initialDownload.Lock()
	noted := initialDownload.replaced
	initialDownload.Unlock()
	if noted {
		t.Error("blocks replaced after the download was settled were noted against it")
	}
}

// When every place is taken, the holder that makes way for an address with a
// good record is chosen by lot among those without one. It was always the
// one that connected last, so whoever filled the places first was never
// touched (finding 8).
func TestTheHolderThatMakesWayIsChosenByLot(t *testing.T) {
	addresses := []string{"198.51.100.31", "198.51.100.32", "198.51.100.33", "198.51.100.34", "198.51.100.35"}
	standingOf(t, addresses...)
	aSmallPoolOfPlaces(t, 3)
	savedLot := choosePlaceToTake
	t.Cleanup(func() { choosePlaceToTake = savedLot })

	var far [3]net.Conn
	for i := range far {
		near, farEnd := connectedPair(t)
		far[i] = farEnd
		if !takePooledPlace(near, addresses[i]) {
			t.Fatalf("set-up: address %d was given no place", i)
		}
		time.Sleep(10 * time.Millisecond) // so that the order they came in is beyond doubt
	}
	// The lot falls on the first that came.
	asked := 0
	choosePlaceToTake = func(n int) int { asked = n; return 0 }
	noteGoodBlockFrom(addresses[3])
	nearGood, _ := connectedPair(t)
	if !takePooledPlace(nearGood, addresses[3]) {
		t.Fatal("an address with a good record was turned away with three holders without one")
	}
	if asked != 3 {
		t.Errorf("the lot was drawn among %d holders; want 3", asked)
	}
	if !readUntilItEnds(far[0], 3*time.Second) {
		t.Error("the lot fell on the holder that came first, and it was not closed")
	}
	// The lot is drawn by chance when no test sets it: over many draws it
	// falls on more than one holder.
	fell := make(map[int]bool)
	for i := 0; i < 200; i++ {
		fell[savedLot(3)] = true
	}
	if len(fell) < 2 {
		t.Errorf("200 draws among three holders fell on %d of them; want the lot to move", len(fell))
	}
}

// The count of places and the list of who holds them never differ. A place
// used to be struck off the list before it was counted as free, and a
// newcomer in between found every place taken and put out a holder for
// nothing (finding 8).
func TestTheCountOfPlacesAndTheListOfHoldersNeverDiffer(t *testing.T) {
	aSmallPoolOfPlaces(t, 4)
	stop := make(chan struct{})
	var busy sync.WaitGroup
	for worker := 0; worker < 4; worker++ {
		busy.Add(1)
		go func(worker int) {
			defer busy.Done()
			near, _ := net.Pipe()
			defer near.Close()
			address := fmt.Sprintf("198.51.100.%d", 40+worker)
			for {
				select {
				case <-stop:
					return
				default:
				}
				if takePooledPlace(near, address) {
					givePooledPlaceBack(near)
				}
			}
		}(worker)
	}
	differed := 0
	for began := time.Now(); time.Since(began) < 400*time.Millisecond; {
		pooledPlaces.Lock()
		if len(MaxMeshConnectionPool) != len(pooledPlaces.held) {
			differed++
		}
		pooledPlaces.Unlock()
	}
	close(stop)
	busy.Wait()
	if differed > 0 {
		t.Errorf("the count of places and the list of holders differed %d times while places were taken and given back", differed)
	}
	if len(MaxMeshConnectionPool) != 0 {
		t.Errorf("with every holder gone the pool still counts %d places taken", len(MaxMeshConnectionPool))
	}
}

// An address that has delivered a block to this node, or a seed, is asked
// for an announced block before those that have not, and takes a place on a
// full list. Sixteen addresses that announced a block and never sent it
// filled the list, and the honest node that came next was never asked
// (finding 9).
func TestAnAnnouncerWithAGoodRecordIsAskedBeforeThoseWithout(t *testing.T) {
	onNetwork(t, "devnet")
	freshBlockRelay(t)
	savedEngine := GlobalBoltEngine
	GlobalBoltEngine = nil
	t.Cleanup(func() {
		GlobalBoltEngine = savedEngine
		freshBlockRelay(t)
	})
	wanted := blockAnnouncement{Height: 10, Hash: fmt.Sprintf("%064x", 1309)}
	body, _ := json.Marshal(wanted)
	// One that is asked at once and never sends, and sixteen that fill the
	// list of those waiting to be asked.
	for i := 0; i <= blockAnnouncersKept; i++ {
		near, far := connectedPair(t)
		go func() {
			for {
				if _, _, err := readFrame(far); err != nil {
					return
				}
			}
		}()
		handleBlockAnnouncement(near, fmt.Sprintf("198.51.100.%d", 100+i), string(body))
	}
	const honest = "203.0.113.88"
	standingOf(t, honest)
	noteGoodBlockFrom(honest)
	honestNear, honestFar := connectedPair(t)
	asked := requestsOn(honestFar)
	handleBlockAnnouncement(honestNear, honest, string(body))

	blockRelay.Lock()
	fetch := blockRelay.fetching[wanted.Hash]
	waiting, first := 0, ""
	if fetch != nil {
		waiting = len(fetch.waiting)
		if waiting > 0 {
			first = fetch.waiting[0].from
		}
	}
	blockRelay.Unlock()
	if waiting > blockAnnouncersKept {
		t.Errorf("%d nodes wait to be asked; want at most %d", waiting, blockAnnouncersKept)
	}
	if first != honest {
		t.Errorf("the next to be asked is %q; want the address with a good record", first)
	}
	if got, _ := howManyAsked(asked, blockFetchPatience+time.Second); got == 0 {
		t.Error("the address with a good record was not asked when the first one's time ran out")
	}
}

// Only a request that is answered keeps a call open. A far end could hold a
// call for over a minute by asking for blocks that do not exist (finding
// 10).
func TestARequestThatIsNotAnsweredEndsTheCall(t *testing.T) {
	startTestChain(t, "devnet")
	freshBlockRelay(t)
	newest := extendTestChain(t, Params.GenesisTimestamp+145, testAddress("miner"), nil)
	encoded, _ := json.Marshal(newest)
	address, calls := listenAsANode(t)
	done := make(chan struct{})
	go func() {
		callAndSend(address, "BLOCK_BROADCAST:"+string(encoded), "")
		close(done)
	}()
	far := <-calls
	defer far.Close()
	_, _ = readBlockFrom(far, 2*time.Second)

	request, _ := json.Marshal(blockAnnouncement{Height: 999, Hash: fmt.Sprintf("%064x", 1310)})
	writeFrame(far, "BLOCK_REQUEST:"+string(request))
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Error("the call stayed open after a request for a block this node does not have; want it ended at once")
	}
}

// A far end that takes the call and says nothing has not shown that it is a
// node. It used to count as one that had connected, and was called again
// every ten seconds for good (finding 10).
func TestAFarEndThatTakesTheCallAndSaysNothingIsNotCalledAgainAtOnce(t *testing.T) {
	onNetwork(t, "devnet")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			conn.Close()
		}
	}()
	address := listener.Addr().String()
	forget := func() {
		relayUplinkMutex.Lock()
		delete(relayRetryNotUntil, address)
		relayUplinkMutex.Unlock()
	}
	forget()
	t.Cleanup(forget)

	runRelayUplink(address, "a-node-for-the-test")
	relayUplinkMutex.Lock()
	notUntil := relayRetryNotUntil[address]
	relayUplinkMutex.Unlock()
	if !notUntil.After(time.Now()) {
		t.Error("a far end that took the call and said nothing may be called again at once; want it left a while")
	}
}

// An address that is shut out earns no good record, is not chosen to
// download from, and has nothing taken from it at the page that takes
// transfers (finding 11).
func TestAnAddressThatIsShutOutEarnsNothingAndIsAskedNothing(t *testing.T) {
	onNetwork(t, "devnet")
	const shutOut, other = "203.0.113.181", "203.0.113.182"
	standingOf(t, shutOut, other)
	keepTheTerminalLines(t)
	banPeer(shutOut, "was shut out for this test")
	if !peerIsBanned(shutOut) {
		t.Fatal("set-up: the address is not shut out")
	}
	noteGoodBlockFrom(shutOut)
	if peerHasGoodRecord(shutOut) {
		t.Error("an address that is shut out was given a good record")
	}
	kept := notShutOut([]string{Params.syncURL(shutOut), Params.syncURL(other)})
	if len(kept) != 1 || kept[0] != Params.syncURL(other) {
		t.Errorf("of a shut-out address and another, %v may be downloaded from; want the other only", kept)
	}
	post := func(from string) int {
		request := httptest.NewRequest(http.MethodPost, "/transaction", strings.NewReader("{"))
		request.RemoteAddr = net.JoinHostPort(from, "54321")
		answer := httptest.NewRecorder()
		syncAPI().ServeHTTP(answer, request)
		return answer.Code
	}
	if code := post(shutOut); code != http.StatusForbidden {
		t.Errorf("a transfer posted from a shut-out address was answered %d; want %d", code, http.StatusForbidden)
	}
	if code := post(other); code == http.StatusForbidden {
		t.Error("a transfer posted from an address that is not shut out was turned away as if it were")
	}
}

// A miner that has delivered a block to this node is not put out of the
// places to be asked by addresses that have not, and is asked before them.
// A block that need not stand on this node's newest block costs nothing to
// send, and eight of them from eight addresses put the miner out (finding
// 3).
func TestAMinerWithAGoodRecordKeepsItsPlaceToBeAsked(t *testing.T) {
	startTestChain(t, "devnet")
	forgetWhoMayBeAsked(t)
	const miner, newcomer = "203.0.113.200", "203.0.113.201"
	standingOf(t, miner, newcomer)
	noteGoodBlockFrom(miner)
	notHeld := func(i int) Block {
		return Block{Index: 900000 + int64(i), Hash: fmt.Sprintf("%064x", 1303+i)}
	}
	sends := func(address string, i int) {
		near, _ := connectedPair(t)
		noteConnectionAnswersQuestions(near)
		noteBlockSender(near, address, notHeld(i))
	}
	sends(miner, 0)
	for i := 1; i <= wireSourcesKept+2; i++ {
		sends(fmt.Sprintf("198.51.100.%d", 150+i), i)
	}
	names := wireSources()
	if len(names) != wireSourcesKept {
		t.Fatalf("%d sources are kept; want %d", len(names), wireSourcesKept)
	}
	if names[0] != wireSourceName(miner) {
		t.Errorf("the first to be asked is %s; want the miner with a good record, %s", names[0], wireSourceName(miner))
	}
	// With every place held by an address with a good record, a newcomer
	// without one is not kept.
	forgetWhoMayBeAsked(t)
	var holders []string
	for i := 0; i < wireSourcesKept; i++ {
		address := fmt.Sprintf("198.51.100.%d", 170+i)
		holders = append(holders, address)
	}
	standingOf(t, holders...)
	for i, address := range holders {
		noteGoodBlockFrom(address)
		sends(address, 20+i)
	}
	sends(newcomer, 40)
	for _, name := range wireSources() {
		if name == wireSourceName(newcomer) {
			t.Error("a newcomer without a good record took the place of an address with one")
		}
	}
}

// Good records are kept over a restart, and read back as carefully as the
// refusals: none dated ahead of the clock, none older than a record lasts,
// none for an address that is shut out, none that is not an address
// (findings 3 and 6).
func TestGoodRecordsAreKeptOverARestart(t *testing.T) {
	const good, ahead, old, shutOut = "198.51.100.210", "198.51.100.211", "198.51.100.212", "198.51.100.213"
	standingOf(t, good, ahead, old, shutOut)
	keepTheTerminalLines(t)
	savedCache := Params.PeerCacheFile
	Params.PeerCacheFile = filepath.Join(t.TempDir(), "peers.json")
	t.Cleanup(func() { Params.PeerCacheFile = savedCache })

	noteGoodBlockFrom(good)
	if !saveGoodRecords() {
		t.Fatal("the file of good records could not be written")
	}
	forgetGoodRecord(good) // as if the node had been stopped
	if peerHasGoodRecord(good) {
		t.Fatal("set-up: the record is still held")
	}
	if taken := loadGoodRecords(); taken < 1 {
		t.Fatalf("%d records were read back; want the one that was written", taken)
	}
	if !peerHasGoodRecord(good) {
		t.Error("an address with a good record when the node stopped has none when it starts")
	}

	forgetGoodRecord(good)
	banPeer(shutOut, "was shut out for this test")
	now := time.Now()
	file := fmt.Sprintf(`[{"address":%q,"at":%d},{"address":%q,"at":%d},{"address":%q,"at":%d},{"address":"not an address","at":%d}]`,
		ahead, now.Add(time.Hour).Unix(), old, now.Add(-goodRecordLasts-time.Hour).Unix(), shutOut, now.Unix(), now.Unix())
	if err := os.WriteFile(goodRecordsFile(), []byte(file), 0600); err != nil {
		t.Fatal(err)
	}
	if taken := loadGoodRecords(); taken != 1 {
		t.Errorf("%d records were read from the file; want 1", taken)
	}
	if peerHasGoodRecord(old) || peerHasGoodRecord(shutOut) {
		t.Error("a record that had run out, or one for an address that is shut out, was read back")
	}
	peerGood.Lock()
	at := peerGood.at[ahead]
	peerGood.Unlock()
	if at.IsZero() || at.After(time.Now()) {
		t.Errorf("a record dated an hour ahead was read back as %v; want it counted from now", at)
	}
}

// The script that updates a seed lets one update run at a time, and starts
// the seeds again if anything fails after it has stopped them. It used to
// end there and leave every seed on the server stopped (round 13, read and
// not run: the script is for a Linux server, and this test reads it too).
func TestTheSeedUpdateScriptStartsTheSeedsAgainIfItFailsAfterStoppingThem(t *testing.T) {
	updater := readTheDeployFile(t, "update_seed.sh")
	place := func(text string) int {
		at := strings.Index(updater, text)
		if at < 0 {
			t.Fatalf("update_seed.sh does not hold %q", text)
		}
		return at
	}
	lock := place("flock -n 9")
	build := place("go build")
	set := place("stopped=yes")
	trap := place("trap start_again_if_stopped EXIT")
	stop := place(`for unit in $UNITS; do systemctl stop "$unit"; done`)
	start := strings.LastIndex(updater, `for unit in $UNITS; do systemctl start "$unit"; done`)
	cleared := strings.LastIndex(updater, `stopped=""`)
	if lock > build {
		t.Error("the lock is taken after the build has begun; want it before anything is fetched or built")
	}
	if set > stop || trap > stop {
		t.Error("the seeds are stopped before the script has arranged to start them again on a failure")
	}
	if cleared < start {
		t.Error("the script stops watching for a failure before it has started the seeds again")
	}
}
