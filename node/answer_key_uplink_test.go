//go:build answerkey

package node

// THE ANSWER KEY: PRIVATE AND PUBLIC NODES, AND THE CONNECTIONS A NODE KEEPS
//
// Like answer_key_test.go, this file is not part of the program and is built
// only when asked for by name. It writes down what this program does as a
// private and as a public node (whom it may call, whom it passes on, whom it
// calls back), and what it says and holds on a connection it opened itself
// and keeps open.
//
// The connections are real ones on this machine. The node the program calls
// is the tool: it listens at a port of its own, and for the length of one
// conversation that port is the network's port for messages, so that an
// address at it is one a node of this network may have. Wherever the port
// would be written in an answer, "<port>" stands for it.
//
// To write the file:
//
//	CVN_ANSWER_KEY_DIR=FOLDER go test -tags answerkey -run 'TestWriteTheUplinkAnswers$' -count=1 ./node/

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type uplinkStep struct {
	// What the node that was called does: sends a message signed for the
	// network, one with a signature of noughts, or only listens.
	Send     string `json:"send,omitempty"`
	Unsigned string `json:"unsigned,omitempty"`
	// How long it then listens, in milliseconds.
	Millis int `json:"millis"`
	// For a block: which block it is, and what the program's two checks of
	// a block that has just come say of it.
	Block     string `json:"block,omitempty"`
	FirstLook bool   `json:"passes_the_first_look,omitempty"`
	BadWork   bool   `json:"carries_bad_work,omitempty"`
	// Before this step the seeds are made to have answered just now.
	SeedsAnswer bool `json:"the_seeds_answer_again,omitempty"`

	// What came up the connection, and what the node holds afterwards.
	Heard      []string `json:"heard"`
	Closed     bool     `json:"closed"`
	Live       bool     `json:"live"`
	Self       bool     `json:"taken_for_this_node_itself"`
	Identity   string   `json:"identity"`
	Announces  bool     `json:"announces"`
	HeardFrom  bool     `json:"listed_as_heard_from"`
	Remembered bool     `json:"remembered"`
	PassedOn   bool     `json:"may_be_passed_on"`
	Candidates []string `json:"candidates"`
	Faults     int      `json:"faults"`
	Refused    bool     `json:"refused"`
	Following  []string `json:"blocks_followed"`
}

type uplinkTalk struct {
	Name string `json:"name"`
	// The node that calls is private, and the node it calls is a seed.
	Private bool `json:"private,omitempty"`
	Seed    bool `json:"the_far_end_is_a_seed,omitempty"`
	// Another seed there is, which is not the node called.
	OtherSeed string `json:"another_seed,omitempty"`
	// The seeds have been quiet for so many seconds as the call is made.
	QuietFor int `json:"seeds_quiet_for_seconds,omitempty"`
	// The node called says nothing at all and hangs up after a moment.
	Silent bool `json:"the_far_end_says_nothing,omitempty"`

	Steps []uplinkStep `json:"steps"`
	// After the connection has ended: what the owner was told, in order,
	// and how long the address is left alone, to the nearest ten seconds.
	Said       []string `json:"said"`
	LeftAlone  int      `json:"left_alone_seconds"`
	StillOpen  bool     `json:"still_noted_as_open"`
	EndedAfter bool     `json:"the_node_ended_the_connection"`
}

// uplinkPort writes "<port>" where the port of this run stands.
func uplinkPort(text string, port int) string {
	return strings.ReplaceAll(text, ":"+strconv.Itoa(port), ":<port>")
}

func TestWriteTheUplinkAnswers(t *testing.T) {
	startTestChain(t, "devnet")
	Params.SeedHosts, Params.ExtraSyncURLs = nil, nil
	savedSources := operatorSyncSources
	operatorSyncSources = nil
	t.Cleanup(func() { operatorSyncSources = savedSources })
	freshBlockRelay(t)
	asAPrivateNode(t, false)
	forgetWhoMayBeAsked(t)
	forgetTheLoopbackStranger()
	t.Cleanup(forgetTheLoopbackStranger)
	standingReset()
	t.Cleanup(standingReset)
	savedName := localNodeInstanceID
	localNodeInstanceID = meshToolName
	t.Cleanup(func() { localNodeInstanceID = savedName })
	setOwn := func(own ...string) {
		ownHosts.Lock()
		ownHosts.loaded = true
		ownHosts.set = map[string]bool{}
		for _, host := range own {
			ownHosts.set[host] = true
		}
		ownHosts.Unlock()
	}
	setOwn()
	t.Cleanup(func() { setOwn() })
	bytesOf := func(text string) string { return hex.EncodeToString([]byte(text)) }
	seedsAnsweredAgo := func(seconds int64) {
		atomic.StoreInt64(&lastSeedAnswer, time.Now().Unix()-seconds)
	}

	// =====================================================================
	// PART ONE: A PRIVATE AND A PUBLIC NODE
	// =====================================================================

	// --- Which of the two a node is --------------------------------------
	type requested struct {
		Args    []string `json:"args"`
		Serves  bool     `json:"serves_the_network"`
		Private bool     `json:"private"`
		Refused string   `json:"refused"`
	}
	var requests []requested
	for _, args := range [][]string{
		{}, {"--public"}, {"--private"}, {"--public", "--private"}, {"--private", "--public"},
		{"--Public"}, {"--public=1"}, {"-public"}, {"x", "--private", "y"}, {" --public"}, {"--public", "--public"},
	} {
		for _, serves := range []bool{false, true} {
			private, err := privacyRequested(args, serves)
			one := requested{Args: args, Serves: serves, Private: private}
			if err != nil {
				one.Refused = err.Error()
			}
			requests = append(requests, one)
		}
	}

	// --- What a node says of itself, and its hello ------------------------
	type said struct {
		Private bool     `json:"private"`
		Serves  bool     `json:"serves_the_network"`
		Seeds   []string `json:"seeds"`
		Named   []string `json:"named_with_connect"`
		Line    string   `json:"line"`
		Hello   string   `json:"hello"`
		List    []string `json:"list_with_nobody_heard_from"`
		Router  bool     `json:"asks_its_router"`
	}
	var sayings []said
	for _, private := range []bool{false, true} {
		for _, serves := range []bool{false, true} {
			for _, setting := range [][2][]string{
				{{"198.51.100.7"}, nil}, {nil, nil}, {nil, {"203.0.113.9:28081"}}, {{"198.51.100.7", "2001:db8::7"}, {"http://203.0.113.9:28081"}},
			} {
				Params.SeedHosts, operatorSyncSources = setting[0], setting[1]
				setNodePrivate(private)
				setNodeServes(serves)
				sayings = append(sayings, said{
					Private: private, Serves: serves, Seeds: append([]string{}, setting[0]...), Named: append([]string{}, setting[1]...),
					Line: privacyLine(), Hello: peerPing(), List: append([]string{}, peersToPassOn()...), Router: nodeAsksItsRouter(),
				})
			}
		}
	}
	setNodeServes(false)
	setNodePrivate(false)
	Params.SeedHosts, operatorSyncSources = nil, nil

	// --- The marks -----------------------------------------------------------
	type marked struct {
		Text  string `json:"text"`
		Asked bool   `json:"asks_not_to_be_listed"`
	}
	var hellos []marked
	for _, text := range []string{
		"PEER_PING:DISCOVERY_REQUEST", "PEER_PING:DISCOVERY_REQUEST:PRIVATE", "PEER_PING:DISCOVERY_REQUEST:PRIVATE \r\n",
		"  PEER_PING:DISCOVERY_REQUEST:PRIVATE", "PEER_PING:DISCOVERY_REQUEST:private", ":PRIVATE", "PRIVATE", "",
		"PEER_PING:DISCOVERY_REQUEST:PRIVATE:", "PEER_PING::PRIVATE\u00a0", "PEER_PING::PRIVATE\u200b", "PEER_PING::PRIVATE\x00",
		"anything at all:PRIVATE", "PEER_PING:DISCOVERY_REQUEST:PRIVATE\xff",
	} {
		hellos = append(hellos, marked{bytesOf(text), pingAsksNotToBeListed(text)})
	}
	type markedList struct {
		List  []string `json:"list"`
		Asked bool     `json:"asks_not_to_be_listed"`
	}
	var lists []markedList
	for _, list := range [][]string{
		{}, {"do-not-list"}, {" do-not-list \n"}, {"do-not-list", "198.51.100.7:28080"}, {"198.51.100.7:28080", "do-not-list"},
		{"Do-Not-List"}, {"do-not-list:"}, {""}, {"do-not-list\u00a0"}, {"do not list"},
	} {
		lists = append(lists, markedList{list, listAsksNotToBeListed(list)})
	}

	// --- Whom a node trusts and whom it may call ---------------------------
	type trustCase struct {
		Address string `json:"address"`
		Trusted bool   `json:"trusted"`
		// Whether the node may call it: as a public node, as a private node
		// whose seeds answered ten seconds ago, and as a private node whose
		// seeds have been quiet for two hundred seconds.
		Public       bool `json:"a_public_node_may_call"`
		Private      bool `json:"a_private_node_may_call"`
		PrivateQuiet bool `json:"a_private_node_may_call_when_the_seeds_are_quiet"`
	}
	type trustSetting struct {
		Name       string      `json:"name"`
		Seeds      []string    `json:"seeds"`
		OwnerNamed []string    `json:"owner_named"`
		HasTrusted bool        `json:"has_trusted_nodes"`
		Cases      []trustCase `json:"cases"`
	}
	trustAddresses := []string{
		"198.51.100.7:28080", "198.51.100.7:28081", "198.51.100.7:9999", "198.51.100.7", " 198.51.100.7:28080 ",
		"http://198.51.100.7:28081", "http://198.51.100.7:9999/x", "https://198.51.100.7", "198.51.100.8:28080",
		"203.0.113.9:28081", "203.0.113.9:28080", "203.0.113.9:4000", "http://203.0.113.9:4000", "203.0.113.9",
		"[2001:db8::7]:28080", "2001:db8::7", "[2001:db8::7]:1", "[2001:db8:0::7]:28080", "seed.example:28080",
		"SEED.example:28080", "seed.example:5", "", " ", "://", "http://", "198.51.100.7:", ":28080", "198.51.100.7:028080",
		"node.example:7000", " node.example:7000 ", "node.example:7001", "node.example", "http://node.example",
	}
	var trusts []trustSetting
	trustOn := func(name string, seeds, connect, extra []string) {
		Params.SeedHosts, operatorSyncSources, Params.ExtraSyncURLs = seeds, connect, extra
		setting := trustSetting{Name: name, Seeds: append([]string{}, seeds...), OwnerNamed: append([]string{}, ownerNamedNodes()...), HasTrusted: nodeHasTrustedNodes()}
		for _, address := range trustAddresses {
			one := trustCase{Address: address, Trusted: isTrustedAddress(address)}
			setNodePrivate(false)
			one.Public = mayCall(address)
			setNodePrivate(true)
			seedsAnsweredAgo(10)
			one.Private = mayCall(address)
			seedsAnsweredAgo(200)
			one.PrivateQuiet = mayCall(address)
			setting.Cases = append(setting.Cases, one)
		}
		setNodePrivate(false)
		trusts = append(trusts, setting)
	}
	trustOn("two seeds by number", []string{"198.51.100.7", "2001:db8::7"}, nil, nil)
	trustOn("a seed by name", []string{"seed.example"}, nil, nil)
	trustOn("a seed, and a node named with a port of its own", []string{"198.51.100.7"}, []string{"node.example:7000"}, nil)
	trustOn("a seed, and a node named as a web address", []string{"198.51.100.7"}, []string{"http://203.0.113.9:28081"}, nil)
	trustOn("a seed, and a further download address of the network", []string{"198.51.100.7"}, nil, []string{"http://203.0.113.9:4000"})
	trustOn("no seed, and a node named", nil, []string{"203.0.113.9:28080"}, nil)
	trustOn("no seed and no node named", nil, nil, nil)
	Params.SeedHosts, operatorSyncSources, Params.ExtraSyncURLs = nil, nil, nil

	// --- The list a node passes on ------------------------------------------
	type passCase struct {
		Name    string   `json:"name"`
		Private bool     `json:"private,omitempty"`
		Seeds   []string `json:"seeds"`
		Heard   []string `json:"heard_from"`
		// An address -> how many minutes ago it answered a call.
		Answered map[string]int `json:"answered_minutes_ago"`
		List     []string       `json:"list"`
	}
	var passes []passCase
	pass := func(one passCase) {
		forgetPeerProofs()
		setNodePrivate(one.Private)
		Params.SeedHosts = one.Seeds
		PeerMapMutex.Lock()
		ActivePeerMap = map[string]time.Time{}
		for _, address := range one.Heard {
			ActivePeerMap[address] = time.Now()
		}
		PeerMapMutex.Unlock()
		peerProofs.Lock()
		for address, minutes := range one.Answered {
			peerProofs.answered[address] = time.Now().Add(-time.Duration(minutes) * time.Minute)
		}
		peerProofs.Unlock()
		one.List = append([]string{}, peersToPassOn()...)
		passes = append(passes, one)
	}
	pass(passCase{Name: "nobody heard from", Seeds: []string{"198.51.100.7"}, Heard: []string{}, Answered: map[string]int{}})
	pass(passCase{Name: "nodes heard from that answered a call, in the order of their names",
		Seeds: []string{"198.51.100.7"}, Heard: []string{"203.0.113.9:28080", "203.0.113.10:28080", "[2001:db8::9]:28080", "203.0.113.2:28080"},
		Answered: map[string]int{"203.0.113.9:28080": 1, "203.0.113.10:28080": 5, "[2001:db8::9]:28080": 25, "203.0.113.2:28080": 0}})
	pass(passCase{Name: "one that answered too long ago, one that never did, one not heard from",
		Seeds: []string{"198.51.100.7"}, Heard: []string{"203.0.113.9:28080", "203.0.113.10:28080", "203.0.113.11:28080"},
		Answered: map[string]int{"203.0.113.9:28080": 35, "203.0.113.11:28080": 20, "203.0.113.12:28080": 1}})
	pass(passCase{Name: "a seed that was heard from and answered is named once",
		Seeds: []string{"198.51.100.7", "198.51.100.8"}, Heard: []string{"198.51.100.8:28080", "203.0.113.9:28080"},
		Answered: map[string]int{"198.51.100.8:28080": 1, "203.0.113.9:28080": 1}})
	pass(passCase{Name: "a seed at another port is another node",
		Seeds: []string{"198.51.100.7"}, Heard: []string{"198.51.100.7:9999"}, Answered: map[string]int{"198.51.100.7:9999": 1}})
	pass(passCase{Name: "a private node gives its seeds under the mark, whoever answered", Private: true,
		Seeds: []string{"198.51.100.7"}, Heard: []string{"203.0.113.9:28080"}, Answered: map[string]int{"203.0.113.9:28080": 1}})
	pass(passCase{Name: "a private node with no seeds gives the mark alone", Private: true,
		Seeds: []string{}, Heard: []string{"203.0.113.9:28080"}, Answered: map[string]int{"203.0.113.9:28080": 1}})
	pass(passCase{Name: "no seeds", Seeds: []string{}, Heard: []string{"203.0.113.9:28080"}, Answered: map[string]int{"203.0.113.9:28080": 1}})
	many := passCase{Name: "more nodes than a list holds", Seeds: []string{"198.51.100.7"}, Heard: []string{}, Answered: map[string]int{}}
	for i := 0; i < MaxPeerMapCapacity+7; i++ {
		address := fmt.Sprintf("203.0.%d.%d:28080", 100+i/200, 1+i%200)
		many.Heard = append(many.Heard, address)
		many.Answered[address] = i % 29
	}
	pass(many)
	forgetPeerProofs()
	setNodePrivate(false)
	Params.SeedHosts = nil
	PeerMapMutex.Lock()
	ActivePeerMap = map[string]time.Time{}
	PeerMapMutex.Unlock()

	// --- Calling a node back ---------------------------------------------------
	type callEvent struct {
		// "hello": a node said hello from this address. "minutes": so many
		// pass. "answered": the address answered a call. "end": the calls
		// under way come to an end.
		Do      string `json:"do"`
		Address string `json:"address,omitempty"`
		Minutes int    `json:"minutes,omitempty"`
		Called  bool   `json:"called"`
		Under   int    `json:"calls_under_way"`
	}
	type callScript struct {
		Name       string      `json:"name"`
		Private    bool        `json:"private,omitempty"`
		Seeds      []string    `json:"seeds"`
		Own        []string    `json:"own_hosts"`
		ListenHost string      `json:"listen_host"`
		Events     []callEvent `json:"events"`
	}
	var callScripts []callScript
	savedCallBack := callPeerBack
	t.Cleanup(func() { callPeerBack = savedCallBack })
	runCalls := func(script callScript) {
		forgetPeerProofs()
		setNodePrivate(script.Private)
		Params.SeedHosts = script.Seeds
		savedListen := Params.ListenHost
		Params.ListenHost = script.ListenHost
		setOwn(script.Own...)
		var mutex sync.Mutex
		calls := 0
		release := make(chan struct{})
		callPeerBack = func(string) {
			mutex.Lock()
			calls++
			held := release
			mutex.Unlock()
			<-held
		}
		for at := range script.Events {
			event := &script.Events[at]
			switch event.Do {
			case "hello":
				mutex.Lock()
				before := calls
				mutex.Unlock()
				considerCallingBack(event.Address)
				time.Sleep(40 * time.Millisecond)
				mutex.Lock()
				event.Called = calls > before
				mutex.Unlock()
			case "minutes":
				peerProofs.Lock()
				for address, when := range peerProofs.called {
					peerProofs.called[address] = when.Add(-time.Duration(event.Minutes) * time.Minute)
				}
				for address, when := range peerProofs.answered {
					peerProofs.answered[address] = when.Add(-time.Duration(event.Minutes) * time.Minute)
				}
				peerProofs.Unlock()
			case "answered":
				notePeerAnswered(event.Address)
			case "end":
				mutex.Lock()
				close(release)
				release = make(chan struct{})
				mutex.Unlock()
				for len(peerCallBackPlaces) > 0 {
					time.Sleep(5 * time.Millisecond)
				}
			default:
				t.Fatalf("no such event as %q", event.Do)
			}
			event.Under = len(peerCallBackPlaces)
		}
		mutex.Lock()
		close(release)
		mutex.Unlock()
		backgroundWork.Wait()
		Params.ListenHost = savedListen
		callScripts = append(callScripts, script)
	}
	hello := func(address string) callEvent { return callEvent{Do: "hello", Address: address} }
	minutes := func(count int) callEvent { return callEvent{Do: "minutes", Minutes: count} }
	end := callEvent{Do: "end"}
	runCalls(callScript{Name: "a node is called back once in a while", Seeds: []string{"198.51.100.7"}, Own: []string{}, Events: []callEvent{
		hello("203.0.113.9:28080"), hello("203.0.113.9:28080"), end, hello("203.0.113.9:28080"), minutes(9), hello("203.0.113.9:28080"),
		minutes(2), hello("203.0.113.9:28080"), end,
	}})
	runCalls(callScript{Name: "who is never called back", Seeds: []string{"198.51.100.7", "seed.example"}, Own: []string{"203.0.113.50"}, Events: []callEvent{
		hello("198.51.100.7:28080"), hello("198.51.100.7:9999"), hello("seed.example:28080"), hello("203.0.113.50:28080"),
		hello("203.0.113.50:9999"), hello("127.0.0.1:28080"), hello("[::1]:28080"), hello("127.0.0.2:28080"),
		hello("203.0.113.9"), hello(""), hello("not an address"), hello("203.0.113.9:28080"), end,
	}})
	runCalls(callScript{Name: "a node that lives at one loopback address calls its neighbours on the machine", Seeds: []string{}, Own: []string{"127.0.0.5"}, ListenHost: "127.0.0.5", Events: []callEvent{
		hello("127.0.0.1:28080"), hello("127.0.0.6:28080"), hello("127.0.0.5:28080"), end,
	}})
	runCalls(callScript{Name: "a private node calls nobody back", Private: true, Seeds: []string{"198.51.100.7"}, Own: []string{}, Events: []callEvent{
		hello("203.0.113.9:28080"), end,
	}})
	runCalls(callScript{Name: "one that answered a call lately is not called", Seeds: []string{}, Own: []string{}, Events: []callEvent{
		{Do: "answered", Address: "203.0.113.9:28080"}, hello("203.0.113.9:28080"), minutes(9), hello("203.0.113.9:28080"),
		minutes(2), hello("203.0.113.9:28080"), end,
	}})
	runCalls(callScript{Name: "the many addresses of one owner are called as one", Seeds: []string{}, Own: []string{}, Events: []callEvent{
		hello("[2001:db8:1:2::1]:28080"), end, hello("[2001:db8:1:2::2]:28080"), hello("[2001:db8:1:3::1]:28080"), end,
		hello("203.0.113.9:28080"), end, hello("203.0.113.9:28081"), end,
	}})
	eight := callScript{Name: "eight calls back at once and no ninth", Seeds: []string{}, Own: []string{}}
	for i := 1; i <= 10; i++ {
		eight.Events = append(eight.Events, hello(fmt.Sprintf("203.0.113.%d:28080", i)))
	}
	eight.Events = append(eight.Events, end, hello("203.0.113.9:28080"), hello("203.0.113.1:28080"), end)
	runCalls(eight)
	callPeerBack = savedCallBack
	forgetPeerProofs()
	setNodePrivate(false)
	Params.SeedHosts = nil
	setOwn()

	// =====================================================================
	// PART TWO: A CONNECTION A NODE OPENS AND KEEPS
	// =====================================================================

	lastTimestamp := Params.GenesisTimestamp + 100
	var tip Block
	tip, lastTimestamp = minedAfter(t, lastTimestamp, 5, "this-node")
	backgroundWork.Wait()
	freshBlockRelay(t)
	type chainBlock struct {
		Height int64  `json:"height"`
		Block  string `json:"block"`
		Work   string `json:"work_through"`
	}
	var chain []chainBlock
	for height := int64(0); height <= tip.Index; height++ {
		encoded, err := json.Marshal(GetBlockByHeightFromDB(height))
		if err != nil {
			t.Fatal(err)
		}
		chain = append(chain, chainBlock{height, string(encoded), chainWorkThrough(height).String()})
	}
	// A block made by hand, on any parent, that carries the work it claims.
	handMade := func(index int64, prev string, difficulty int, timestamp int64) Block {
		reward := Transaction{
			Version: 1, ID: fmt.Sprintf("TX_COINBASE_H%d_%d", index, 900+index), Witness: testAddress("a-far-miner"),
			PublicKey: CoinbasePublicKeyMarker, Signature: CoinbaseSignatureMarker, Timestamp: timestamp,
			Inputs: []UTXOInput{},
		}
		block := Block{
			Version: 1, Index: index, Timestamp: timestamp, PrevHash: prev, Difficulty: difficulty,
			Transactions: []Transaction{reward},
			UncleHash:    strings.Repeat("0", 64), UncleMiner: "NONE",
		}
		digest := BlockTransactionsDigest(index, block.Transactions)
		for nonce := int64(0); ; nonce++ {
			block.Nonce = nonce
			block.Hash = CalculateHashWithTxDigest(block, digest)
			if BlockProofValid(block, difficulty) {
				return block
			}
		}
	}
	blockMessage := func(block Block) string {
		encoded, err := json.Marshal(block)
		if err != nil {
			t.Fatal(err)
		}
		return "BLOCK_BROADCAST:" + string(encoded)
	}
	held := func(height int64) string { return GetBlockByHeightFromDB(height).Hash }
	short := func(height int64, hash string) string { return fmt.Sprintf(`{"height":%d,"hash":"%s"}`, height, hash) }

	savedPort := Params.GossipPort
	t.Cleanup(func() { Params.GossipPort = savedPort })
	forgetUplinks := func() {
		relayUplinkMutex.Lock()
		relayUplinks = make(map[string]*relayUplinkState)
		relayRetryNotUntil = make(map[string]time.Time)
		relaySelfAddresses = make(map[string]bool)
		relayCandidates = make(map[string]time.Time)
		relayUplinkMutex.Unlock()
		atomic.StoreInt32(&relayFeedAnnounced, 0)
		peerCacheMutex.Lock()
		peerCache = make(map[string]int64)
		peerCacheMutex.Unlock()
	}
	forgetUplinks()
	t.Cleanup(forgetUplinks)

	var talks []uplinkTalk
	talk := func(setting uplinkTalk, steps ...func(port int) uplinkStep) {
		standingReset()
		freshBlockRelay(t)
		forgetWhoMayBeAsked(t)
		forgetUplinks()
		forgetTheLoopbackStranger()
		asAPrivateNode(t, setting.Private)
		setOwn()

		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		port := listener.Addr().(*net.TCPAddr).Port
		address := listener.Addr().String()
		Params.GossipPort = port
		Params.SeedHosts = nil
		if setting.Seed {
			Params.SeedHosts = append(Params.SeedHosts, "127.0.0.1")
		}
		if setting.OtherSeed != "" {
			Params.SeedHosts = append(Params.SeedHosts, setting.OtherSeed)
		}
		seedsAnsweredAgo(int64(setting.QuietFor))

		var saidMutex sync.Mutex
		var done sync.WaitGroup
		done.Add(1)
		relayUplinkMutex.Lock()
		relayUplinks[address] = &relayUplinkState{}
		relayUplinkMutex.Unlock()
		var (
			mutex  sync.Mutex
			frames []string
			closed bool
		)
		lines := standingSays(func() {
			go func() {
				defer done.Done()
				runRelayUplink(address, meshToolName)
			}()
			_ = listener.(*net.TCPListener).SetDeadline(time.Now().Add(5 * time.Second))
			far, err := listener.Accept()
			if err != nil {
				t.Fatalf("%s: the node did not call: %v", setting.Name, err)
			}
			defer far.Close()
			if setting.Silent {
				time.Sleep(300 * time.Millisecond)
				far.Close()
				done.Wait()
				return
			}
			go func() {
				for {
					_ = far.SetReadDeadline(time.Now().Add(2 * time.Minute))
					payload, _, err := readFrame(far)
					mutex.Lock()
					if err != nil {
						closed = true
						mutex.Unlock()
						return
					}
					frames = append(frames, bytesOf(uplinkPort(string(payload), port)))
					mutex.Unlock()
				}
			}()
			for _, build := range steps {
				step := build(port)
				if step.SeedsAnswer {
					seedsAnsweredAgo(0)
				}
				switch {
				case step.Send != "":
					raw, _ := hex.DecodeString(step.Send)
					writeFrame(far, strings.ReplaceAll(string(raw), "<port>", strconv.Itoa(port)))
				case step.Unsigned != "":
					raw, _ := hex.DecodeString(step.Unsigned)
					_, _ = far.Write(meshUnsignedFrame(string(raw)))
				}
				time.Sleep(time.Duration(step.Millis) * time.Millisecond)
				mutex.Lock()
				step.Heard, frames = append([]string{}, frames...), nil
				step.Closed = closed
				mutex.Unlock()

				relayUplinkMutex.Lock()
				if uplink := relayUplinks[address]; uplink != nil {
					step.Live = uplink.live
				}
				step.Self = relaySelfAddresses[address]
				step.Candidates = []string{}
				for candidate := range relayCandidates {
					step.Candidates = append(step.Candidates, uplinkPort(candidate, port))
				}
				relayUplinkMutex.Unlock()
				sort.Strings(step.Candidates)
				blockRelay.Lock()
				for conn := range blockRelay.uplinks {
					step.Identity = blockRelay.identities[conn]
					step.Announces = blockRelay.announces[conn]
				}
				step.Following = []string{}
				for hash := range blockRelay.fetching {
					step.Following = append(step.Following, hash)
				}
				blockRelay.Unlock()
				sort.Strings(step.Following)
				PeerMapMutex.RLock()
				_, step.HeardFrom = ActivePeerMap[address]
				PeerMapMutex.RUnlock()
				peerCacheMutex.Lock()
				_, step.Remembered = peerCache[normalizePeerAddress(address)]
				peerCacheMutex.Unlock()
				step.PassedOn = peerHasAnswered(address)
				IPRegistryMutex.Lock()
				step.Faults = IPMalformedTrack[limitKey("127.0.0.1")]
				IPRegistryMutex.Unlock()
				step.Refused = peerIsBanned("127.0.0.1")
				setting.Steps = append(setting.Steps, step)
			}
			// Whether the node ended the connection by itself.
			ended := make(chan struct{})
			go func() { done.Wait(); close(ended) }()
			select {
			case <-ended:
				setting.EndedAfter = true
			case <-time.After(200 * time.Millisecond):
			}
			far.Close()
			done.Wait()
		})
		saidMutex.Lock()
		setting.Said = []string{}
		for _, line := range lines {
			if strings.Contains(line, "[RELAY]") {
				setting.Said = append(setting.Said, uplinkPort(line, port))
			}
		}
		saidMutex.Unlock()
		relayUplinkMutex.Lock()
		_, setting.StillOpen = relayUplinks[address]
		if until, noted := relayRetryNotUntil[address]; noted {
			left := time.Until(until).Seconds()
			if left > 0 {
				setting.LeftAlone = int(math.Round(left/10)) * 10
			}
		}
		relayUplinkMutex.Unlock()
		backgroundWork.Wait()
		waitForPassesToEnd(t)
		talks = append(talks, setting)
	}
	hear := func(millis int) func(int) uplinkStep {
		return func(int) uplinkStep { return uplinkStep{Millis: millis} }
	}
	send := func(text string) func(int) uplinkStep {
		return func(int) uplinkStep { return uplinkStep{Send: bytesOf(text), Millis: 250} }
	}
	unsigned := func(text string) func(int) uplinkStep {
		return func(int) uplinkStep { return uplinkStep{Unsigned: bytesOf(text), Millis: 250} }
	}
	sendBlock := func(which string, build func() Block) func(int) uplinkStep {
		return func(int) uplinkStep {
			block := build()
			return uplinkStep{Send: bytesOf(blockMessage(block)), Millis: 700, Block: which, FirstLook: VerifyIncomingWireBlock(block), BadWork: blockCarriesBadWork(block)}
		}
	}

	talk(uplinkTalk{Name: "a node opens a connection, and the far end says it will push blocks"},
		hear(300), send("RELAY_ACK:a-far-node"), send("RELAY_ACK: another name \n"), send("RELAY_ACK:"),
		send(`PEER_LIST:["203.0.113.5:<port>","203.0.113.6:<port>","203.0.113.6:<port>","203.0.113.7:9","127.0.0.1:<port>","not an address"]`),
		send("RELAY_FEATURES:announce"), send("RELAY_FEATURES:announce,ask"), send("RELAY_FEATURES:ask"))
	talk(uplinkTalk{Name: "a private node opens a connection to a seed", Private: true, Seed: true},
		hear(300), send("RELAY_ACK:a-seed"), send(`PEER_LIST:["203.0.113.5:<port>"]`))
	talk(uplinkTalk{Name: "the far end is this node itself"},
		hear(300), send(`PEER_LIST:[]`), send("RELAY_ACK:"+meshToolName), send("RELAY_ACK:x"))
	talk(uplinkTalk{Name: "the far end turns out to be a private node"},
		hear(300), send(`PEER_LIST:[]`), send(`PEER_LIST:["do-not-list","203.0.113.5:<port>"]`), send(`PEER_LIST:[" do-not-list "]`),
		send(`PEER_LIST:["203.0.113.5:<port>","do-not-list"]`))
	talk(uplinkTalk{Name: "a list that cannot be read"},
		hear(300), send(`PEER_LIST:nonsense`), send(`PEER_LIST:[1,2]`), send(`PEER_LIST:null`))
	talk(uplinkTalk{Name: "the far end says it understands announcements before anything else"},
		hear(300), send("RELAY_FEATURES:unannounced"), send("RELAY_FEATURES:announce"))
	talk(uplinkTalk{Name: "questions about the chain, and blocks asked for and announced"},
		hear(300), send("CHAIN_ASK:1:tip"), send("CHAIN_ASK:2:hash:3"), send("CHAIN_ASK:3:hash:44"), send("CHAIN_ASK:4:blocks:5"),
		send("CHAIN_ASK:abc:tip"), send("BLOCK_REQUEST:"+short(5, held(5))), send("BLOCK_REQUEST:"+short(5, held(4))),
		send("BLOCK_ANNOUNCE:"+short(5, held(5))), send("BLOCK_ANNOUNCE:"+short(9, strings.Repeat("a", 64))),
		send("BLOCK_ANNOUNCE:"+short(0, strings.Repeat("b", 64))), send("BLOCK_ANNOUNCE:nonsense"))
	talk(uplinkTalk{Name: "what a node does not answer on a connection it opened"},
		hear(300), send("PEER_PING:DISCOVERY_REQUEST"), send("RELAY_SUBSCRIBE:a-far-node"), send("CHAIN_ANSWER:1:nobody asked"),
		send(""), send("   "), send("NOTHING_A_NODE_SAYS:x"), send("relay_ack:x"), send("  RELAY_ACK:with blank space before \r\n"))
	talk(uplinkTalk{Name: "messages that cannot be read count for nothing on a connection a node opened"},
		hear(300), send("TX_BROADCAST:nonsense"), send("BLOCK_BROADCAST:nonsense"), send("BLOCK_BROADCAST:{}"), send("TX_BROADCAST:[1,2,3]"),
		send("RELAY_ACK:still-here"))
	talk(uplinkTalk{Name: "blocks that come down a connection a node opened"},
		hear(300),
		sendBlock("a block of this node's own chain", func() Block { return GetBlockByHeightFromDB(3) }),
		sendBlock("the next block with its identifier spoiled", func() Block {
			block := mineTestBlock(t, lastTimestamp+45, testAddress("a-far-miner"), nil, 0)
			block.Hash = block.Hash[:63] + map[bool]string{true: "1", false: "0"}[block.Hash[63] == '0']
			return block
		}),
		sendBlock("the first block of the chain", func() Block { return GetBlockByHeightFromDB(0) }),
		sendBlock("a block two above the newest, on a parent this node does not hold", func() Block {
			return handMade(tip.Index+2, strings.Repeat("e", 64), HeartbeatMinDifficulty, lastTimestamp+90)
		}),
		send("RELAY_ACK:still-here"))
	talk(uplinkTalk{Name: "a block that claims a difficulty that is not asked of it ends the connection"},
		hear(300), send("RELAY_ACK:a-far-node"),
		sendBlock("the next block at twice the difficulty", func() Block {
			newest := GetLatestBlockInternal()
			return handMade(newest.Index+1, newest.Hash, 2*CalculateNextDifficulty(newest, newest.Timestamp+45), newest.Timestamp+45)
		}),
		send("RELAY_ACK:x"))
	talk(uplinkTalk{Name: "a message that is not signed ends the connection, and a stranger is left alone for two minutes"},
		hear(300), unsigned("RELAY_ACK:x"), send("RELAY_ACK:x"))
	talk(uplinkTalk{Name: "a message that is not signed from a seed, which is left alone for twenty seconds", Seed: true},
		hear(300), unsigned("RELAY_ACK:x"))
	talk(uplinkTalk{Name: "a message that is not signed after one that was: the address is not left alone"},
		hear(300), send("RELAY_ACK:a-far-node"), unsigned("RELAY_ACK:x"))
	talk(uplinkTalk{Name: "a far end that takes the call and says nothing", Silent: true})
	talk(uplinkTalk{Name: "a seed that takes the call and says nothing", Silent: true, Seed: true})
	talk(uplinkTalk{Name: "a hello goes up the connection every fifteen seconds"},
		hear(300), hear(15500))
	talk(uplinkTalk{Name: "a private node whose seeds are quiet calls another node, and hangs up when a seed answers again",
		Private: true, OtherSeed: "198.51.100.7", QuietFor: 200},
		hear(300), send("RELAY_ACK:a-far-node"),
		func(int) uplinkStep { return uplinkStep{Millis: 16000, SeedsAnswer: true} })
	asAPrivateNode(t, false)
	Params.GossipPort = savedPort
	Params.SeedHosts = nil

	if len(requests) == 0 || len(talks) == 0 || len(callScripts) == 0 {
		t.Fatal("the tool made no answers")
	}
	writeAnswerFile(t, "uplink.json",
		"Private and public nodes, and the connections a node keeps: which of the two a node is and what it says of itself, the marks of a private node, whom a node trusts and may call, the list it passes on, whom it calls back, and whole conversations on a connection the node opened itself, with what it holds after each message.",
		map[string]any{
			"name":          meshToolName,
			"requested":     requests,
			"says":          sayings,
			"hellos":        hellos,
			"lists":         lists,
			"trust":         trusts,
			"passed_on":     passes,
			"calls_back":    callScripts,
			"chain":         chain,
			"conversations": talks,
		})
}
