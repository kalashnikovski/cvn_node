//go:build answerkey

package node

// THE ANSWER KEY: WHOLE CONVERSATIONS BETWEEN NODES
//
// Like answer_key_test.go, this file is not part of the program and is built
// only when asked for by name. It writes down what this program does on a
// connection: what it answers to each message that comes down a connection
// another node opened and what it holds afterwards, what it says when it
// calls another node with a block or a transfer, and what it makes of the
// list a hello is answered with.
//
// Each conversation is with the program's own code for a connection, over a
// real connection on this machine. A second writing of the program is put
// through the same conversations and must say the same things.
//
// To write the file:
//
//	CVN_ANSWER_KEY_DIR=FOLDER go test -tags answerkey -run 'TestWriteTheMeshAnswers$' -count=1 ./node/

import (
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// meshToolName is the name this node gives itself while the tool runs. A
// node makes one up at random when it starts.
const meshToolName = "aabbccddeeff001122334455"

type meshStep struct {
	// What the far end sends: a message signed for the network, a message
	// with a signature of noughts, or bytes that are no message at all.
	Send     string `json:"send,omitempty"`
	Unsigned string `json:"unsigned,omitempty"`
	Raw      string `json:"raw,omitempty"`
	// For a block: which block it is, and what the program's two checks of
	// a block that has just come say of it.
	Block     string `json:"block,omitempty"`
	FirstLook bool   `json:"passes_the_first_look,omitempty"`
	BadWork   bool   `json:"carries_bad_work,omitempty"`
	// What the node makes of it lies beyond the connection (a transfer is
	// checked against the node's coins), so only what comes back is held
	// to this answer.
	Beyond bool `json:"beyond,omitempty"`

	// What came back, and what the node holds afterwards.
	Replies    []string `json:"replies"`
	Closed     bool     `json:"closed"`
	Faults     int      `json:"faults"`
	Refused    bool     `json:"refused"`
	Subscribed bool     `json:"subscribed"`
	Identity   string   `json:"identity"`
	Announces  bool     `json:"announces"`
	Answers    bool     `json:"answers"`
	Heard      []string `json:"heard"`
	Tip        int64    `json:"tip"`
}

type meshTalk struct {
	Name    string   `json:"name"`
	Private bool     `json:"private,omitempty"`
	Seeds   []string `json:"seeds,omitempty"`
	Own     bool     `json:"from_one_of_this_machines_own_addresses,omitempty"`
	// What the node gives a node that asks for others, as this talk begins.
	List  []string   `json:"list"`
	Steps []meshStep `json:"steps"`
}

type meshAct struct {
	// What the node that was called does: "say" a message, "say unsigned",
	// "hear" for so long, or "close".
	Do     string `json:"do"`
	Text   string `json:"text,omitempty"`
	Millis int    `json:"millis,omitempty"`
	// For "hear": the message that came, or that nothing came in the time,
	// or that the caller had hung up.
	Heard   string `json:"heard,omitempty"`
	Nothing bool   `json:"nothing,omitempty"`
	Closed  bool   `json:"closed,omitempty"`
}

type meshCall struct {
	Name         string    `json:"name"`
	Payload      string    `json:"payload"`
	Announcement string    `json:"announcement"`
	Acts         []meshAct `json:"acts"`
	// How long the call lasted, to the nearest second.
	Seconds int `json:"seconds"`
}

type meshAsk struct {
	Name     string   `json:"name"`
	Answer   string   `json:"answer"`
	Unsigned bool     `json:"unsigned,omitempty"`
	Private  bool     `json:"private,omitempty"`
	Hello    string   `json:"hello"`
	Listed   []string `json:"listed"`
	Answered bool     `json:"answered"`
	Heard    bool     `json:"listed_as_heard_from"`
	PassedOn bool     `json:"may_be_passed_on"`
}

func meshUnsignedFrame(payload string) []byte {
	frame := make([]byte, 4, 36+len(payload))
	binary.BigEndian.PutUint32(frame, uint32(len(payload)))
	frame = append(frame, make([]byte, 32)...)
	return append(frame, payload...)
}

func TestWriteTheMeshAnswers(t *testing.T) {
	startTestChain(t, "devnet")
	Params.SeedHosts, Params.ExtraSyncURLs = nil, nil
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
	clearOwn := func(own ...string) {
		ownHosts.Lock()
		ownHosts.loaded = true
		ownHosts.set = map[string]bool{}
		for _, host := range own {
			ownHosts.set[host] = true
		}
		ownHosts.Unlock()
	}
	clearOwn()
	t.Cleanup(func() { clearOwn() })
	lastTimestamp := Params.GenesisTimestamp + 100
	var tip Block
	tip, lastTimestamp = minedAfter(t, lastTimestamp, 5, "this-node")
	backgroundWork.Wait()
	freshBlockRelay(t)
	bytesOf := func(text string) string { return hex.EncodeToString([]byte(text)) }

	// --- The chain as the conversations begin --------------------------------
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

	// --- Conversations down a connection another node opened ----------------
	var talks []meshTalk
	talk := func(setting meshTalk, steps ...func() meshStep) {
		standingReset()
		freshBlockRelay(t)
		forgetWhoMayBeAsked(t)
		asAPrivateNode(t, setting.Private)
		Params.SeedHosts = setting.Seeds
		if setting.Own {
			clearOwn("127.0.0.1")
		} else {
			clearOwn()
		}
		setting.List = append([]string{}, peersToPassOn()...)

		near, far := connectedPair(t)
		var served sync.WaitGroup
		served.Add(1)
		go func() {
			defer served.Done()
			serveInboundConnection(near, false)
		}()
		var (
			mutex  sync.Mutex
			frames []string
			closed bool
		)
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
				frames = append(frames, bytesOf(string(payload)))
				mutex.Unlock()
			}
		}()
		for _, build := range steps {
			step := build()
			wait := 250 * time.Millisecond
			switch {
			case step.Send != "":
				raw, _ := hex.DecodeString(step.Send)
				writeFrame(far, string(raw))
			case step.Unsigned != "":
				raw, _ := hex.DecodeString(step.Unsigned)
				_, _ = far.Write(meshUnsignedFrame(string(raw)))
			case step.Raw != "":
				raw, _ := hex.DecodeString(step.Raw)
				_, _ = far.Write(raw)
			}
			if step.Block != "" {
				wait = 700 * time.Millisecond
			}
			time.Sleep(wait)
			mutex.Lock()
			step.Replies, frames = append([]string{}, frames...), nil
			step.Closed = closed
			mutex.Unlock()
			IPRegistryMutex.Lock()
			step.Faults = IPMalformedTrack[limitKey("127.0.0.1")]
			IPRegistryMutex.Unlock()
			step.Refused = peerIsBanned("127.0.0.1")
			relaySubscribersMutex.RLock()
			_, step.Subscribed = relaySubscribers[near]
			relaySubscribersMutex.RUnlock()
			blockRelay.Lock()
			step.Identity = blockRelay.identities[near]
			step.Announces = blockRelay.announces[near]
			blockRelay.Unlock()
			chainAsks.Lock()
			step.Answers = chainAsks.answers[near]
			chainAsks.Unlock()
			PeerMapMutex.RLock()
			step.Heard = []string{}
			for address := range ActivePeerMap {
				step.Heard = append(step.Heard, address)
			}
			PeerMapMutex.RUnlock()
			sort.Strings(step.Heard)
			step.Tip, _ = latestTipID()
			setting.Steps = append(setting.Steps, step)
		}
		far.Close()
		served.Wait()
		backgroundWork.Wait()
		waitForPassesToEnd(t)
		talks = append(talks, setting)
	}
	send := func(text string) func() meshStep {
		return func() meshStep { return meshStep{Send: bytesOf(text)} }
	}
	beyond := func(text string) func() meshStep {
		return func() meshStep { return meshStep{Send: bytesOf(text), Beyond: true} }
	}
	unsigned := func(text string) func() meshStep {
		return func() meshStep { return meshStep{Unsigned: bytesOf(text)} }
	}
	raw := func(text string) func() meshStep {
		return func() meshStep { return meshStep{Raw: bytesOf(text)} }
	}
	sendBlock := func(which string, build func() Block) func() meshStep {
		return func() meshStep {
			block := build()
			return meshStep{Send: bytesOf(blockMessage(block)), Block: which, FirstLook: VerifyIncomingWireBlock(block), BadWork: blockCarriesBadWork(block)}
		}
	}
	held := func(height int64) string { return GetBlockByHeightFromDB(height).Hash }
	short := func(height int64, hash string) string { return fmt.Sprintf(`{"height":%d,"hash":"%s"}`, height, hash) }

	talk(meshTalk{Name: "a node says what it understands, subscribes and says hello"},
		send("RELAY_FEATURES:announce,ask"), send("RELAY_FEATURES:announce,ask"), send("RELAY_SUBSCRIBE:a-far-node"),
		send("RELAY_SUBSCRIBE: another name \n"), send("RELAY_SUBSCRIBE:"+meshToolName), send("PEER_PING:DISCOVERY_REQUEST"),
		send("  PEER_PING:anything at all \r\n"), send(""), send("   "), send("NOTHING_A_NODE_SAYS:x"), send("peer_ping:DISCOVERY_REQUEST"),
		send("CHAIN_ASK:1:tip"), send("CHAIN_ANSWER:1:nobody asked"), send("RELAY_ACK:x"), send("PEER_LIST:[]"))
	talk(meshTalk{Name: "a node that understands only announcements"},
		send("RELAY_FEATURES:unannounced"), send("RELAY_FEATURES:ask"), send("RELAY_SUBSCRIBE:"+strings.Repeat("n", 64)),
		send("RELAY_SUBSCRIBE:"+strings.Repeat("n", 65)), send("RELAY_SUBSCRIBE:"))
	talk(meshTalk{Name: "a node that understands questions only"},
		send("RELAY_FEATURES:ask"), send("RELAY_FEATURES:asking"), send("RELAY_FEATURES:"))
	talk(meshTalk{Name: "a private node's hello is not noted"},
		send("PEER_PING:DISCOVERY_REQUEST:PRIVATE"), send("PEER_PING::PRIVATE "), send("PEER_PING:DISCOVERY_REQUEST:private"))
	talk(meshTalk{Name: "a hello from this machine itself is answered and not kept", Own: true},
		send("PEER_PING:DISCOVERY_REQUEST"))
	talk(meshTalk{Name: "a node with seeds passes them on", Seeds: []string{"198.51.100.7", "2001:db8::7"}},
		send("PEER_PING:DISCOVERY_REQUEST"))
	talk(meshTalk{Name: "a private node passes on its seeds and asks not to be listed", Private: true, Seeds: []string{"198.51.100.7"}},
		send("PEER_PING:DISCOVERY_REQUEST"))
	talk(meshTalk{Name: "blocks asked for by their identifiers"},
		send("BLOCK_REQUEST:"+short(5, held(5))), send("BLOCK_REQUEST:"+short(1, held(1))), send("BLOCK_REQUEST:"+short(0, held(0))),
		send("BLOCK_REQUEST:"+short(5, held(4))), send("BLOCK_REQUEST:"+short(5, strings.Repeat("d", 64))), send("BLOCK_REQUEST:nonsense"),
		send("BLOCK_REQUEST:"))
	talk(meshTalk{Name: "blocks announced"},
		send("BLOCK_ANNOUNCE:"+short(5, held(5))), send("BLOCK_ANNOUNCE:"+short(9, strings.Repeat("a", 64))),
		send("BLOCK_ANNOUNCE:"+short(9, strings.Repeat("a", 64))), send("BLOCK_ANNOUNCE:"+short(0, strings.Repeat("b", 64))),
		send("BLOCK_ANNOUNCE:"+short(9, strings.Repeat("B", 64))), send("BLOCK_ANNOUNCE:nonsense"),
		send("BLOCK_ANNOUNCE:"+short(-4, strings.Repeat("c", 64))), send("BLOCK_ANNOUNCE:"+short(77, strings.Repeat("c", 64))))
	talk(meshTalk{Name: "messages that cannot be read are counted"},
		send("TX_BROADCAST:nonsense"), send("TX_BROADCAST:"), send("BLOCK_BROADCAST:nonsense"), send("BLOCK_BROADCAST:{}"),
		send("BLOCK_BROADCAST:[]"), send("TX_BROADCAST:[1,2,3]"), send("BLOCK_BROADCAST:null"), send("TX_BROADCAST:{\"data_size_kb\":1e400}"),
		send("TX_BROADCAST:"+strings.Repeat("[", 300)), send("BLOCK_BROADCAST:{\"transactions\":"+strings.Repeat("[", 300)+"}"), send("PEER_PING:x"))
	talk(meshTalk{Name: "a transfer that can be read is passed to the node"},
		beyond("TX_BROADCAST:{}"), send("PEER_PING:x"))
	talk(meshTalk{Name: "a message that is not signed ends the connection"},
		send("PEER_PING:x"), unsigned("PEER_PING:x"), send("PEER_PING:x"))
	talk(meshTalk{Name: "something that is no message ends the connection"},
		raw("GET / HTTP/1.1\r\n\r\n"), send("PEER_PING:x"))
	talk(meshTalk{Name: "a length beyond what a node reads ends the connection"},
		raw("\x00\x20\x00\x01"))
	talk(meshTalk{Name: "the largest length a node reads, cut short, counts for nothing"},
		raw("\x00\x20\x00\x00"), send("PEER_PING:x"))
	talk(meshTalk{Name: "blocks that come down a connection"},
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
		sendBlock("a block far above the newest", func() Block {
			return handMade(tip.Index+18, strings.Repeat("f", 64), HeartbeatMinDifficulty, lastTimestamp+900)
		}),
		sendBlock("the next block", func() Block {
			return mineTestBlock(t, lastTimestamp+45, testAddress("a-far-miner"), nil, 0)
		}),
		send("PEER_PING:x"))
	talk(meshTalk{Name: "a block that claims a difficulty that is not asked of it"},
		send("RELAY_FEATURES:ask"),
		sendBlock("the next block at twice the difficulty", func() Block {
			newest := GetLatestBlockInternal()
			return handMade(newest.Index+1, newest.Hash, 2*CalculateNextDifficulty(newest, newest.Timestamp+45), newest.Timestamp+45)
		}),
		send("PEER_PING:x"))
	standingReset()
	freshBlockRelay(t)
	forgetWhoMayBeAsked(t)
	asAPrivateNode(t, false)
	Params.SeedHosts = nil
	clearOwn()

	// --- Calls this node makes with a block or a transfer --------------------
	newest := GetLatestBlockInternal()
	below := GetBlockByHeightFromDB(newest.Index - 1)
	twoBelow := GetBlockByHeightFromDB(newest.Index - 2)
	var calls []meshCall
	call := func(name, payload, announcement string, acts ...meshAct) {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		done := make(chan time.Duration, 1)
		go func() {
			began := time.Now()
			callAndSend(listener.Addr().String(), payload, announcement)
			done <- time.Since(began)
		}()
		conn, err := listener.Accept()
		if err != nil {
			t.Fatal(err)
		}
		for i := range acts {
			act := &acts[i]
			raw, _ := hex.DecodeString(act.Text)
			switch act.Do {
			case "say":
				writeFrame(conn, string(raw))
			case "say unsigned":
				_, _ = conn.Write(meshUnsignedFrame(string(raw)))
			case "hear":
				_ = conn.SetReadDeadline(time.Now().Add(time.Duration(act.Millis) * time.Millisecond))
				payload, _, err := readFrame(conn)
				var timeout net.Error
				switch {
				case err == nil:
					act.Heard = bytesOf(string(payload))
				case asNetError(err, &timeout) && timeout.Timeout():
					act.Nothing = true
				default:
					act.Closed = true
				}
			case "close":
				conn.Close()
			default:
				t.Fatalf("%s: no such act as %q", name, act.Do)
			}
		}
		conn.Close()
		lasted := <-done
		calls = append(calls, meshCall{Name: name, Payload: bytesOf(payload), Announcement: bytesOf(announcement), Acts: acts, Seconds: int(math.Round(lasted.Seconds()))})
	}
	say := func(text string) meshAct { return meshAct{Do: "say", Text: bytesOf(text)} }
	hear := func(millis int) meshAct { return meshAct{Do: "hear", Millis: millis} }
	wholeBlock := blockMessage(newest)
	shortBlock := "BLOCK_ANNOUNCE:" + short(newest.Index, newest.Hash)
	call("a transfer is given and the call ends", "TX_BROADCAST:{}", "", hear(500), hear(1500))
	call("a block is given and the call is kept four seconds for whoever asks", wholeBlock, "", hear(500), hear(3000), hear(2500))
	call("the blocks below are handed over one at a time, and none twice", wholeBlock, "",
		hear(500), say("BLOCK_REQUEST:"+short(below.Index, below.Hash)), hear(500),
		say("PEER_PING:chatter earns no time"), say("BLOCK_REQUEST:"+short(twoBelow.Index, twoBelow.Hash)), hear(500),
		say("BLOCK_REQUEST:"+short(below.Index, below.Hash)), hear(1500))
	call("a request for a block this node does not hand over ends the call", wholeBlock, "",
		hear(500), say("BLOCK_REQUEST:"+short(3, strings.Repeat("d", 64))), hear(1500))
	call("a request that cannot be read ends the call", wholeBlock, "",
		hear(500), say("BLOCK_REQUEST:nonsense"), hear(1500))
	call("a message that is not signed ends the call", wholeBlock, "",
		hear(500), meshAct{Do: "say unsigned", Text: bytesOf("BLOCK_REQUEST:" + short(below.Index, below.Hash))}, hear(1500))
	rememberBlockPassedOn(newest.Hash, wholeBlock)
	call("a large block is announced to a node that understands, and handed over when asked for", wholeBlock, shortBlock,
		hear(500), say("RELAY_FEATURES:announce"), hear(500), say("BLOCK_REQUEST:"+short(newest.Index, newest.Hash)), hear(500),
		hear(3000), hear(2500))
	call("a node that says nothing back is sent the whole block after a second", wholeBlock, shortBlock,
		hear(500), hear(300), hear(1200), hear(3000), hear(2500))
	call("a node that understands something else is sent the whole block at once", wholeBlock, shortBlock,
		hear(500), say("RELAY_FEATURES:ask"), hear(500))
	call("an answer that is not signed counts as none", wholeBlock, shortBlock,
		hear(500), meshAct{Do: "say unsigned", Text: bytesOf("RELAY_FEATURES:announce")}, hear(500))
	call("a call that is not answered is kept twelve seconds after an announcement", wholeBlock, shortBlock,
		hear(500), say("RELAY_FEATURES:unannounced"), hear(500), hear(10000), hear(3000))
	freshBlockRelay(t)

	// --- What is made of the list a hello is answered with ------------------
	var asked []meshAsk
	askNode := func(setting meshAsk, answer string) {
		standingReset()
		asAPrivateNode(t, setting.Private)
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		address := listener.Addr().String()
		go func() {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
			_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
			if hello, _, err := readFrame(conn); err == nil {
				setting.Hello = string(hello)
			}
			switch {
			case answer == "":
				time.Sleep(4500 * time.Millisecond)
			case setting.Unsigned:
				_, _ = conn.Write(meshUnsignedFrame(answer))
			default:
				writeFrame(conn, answer)
			}
			time.Sleep(100 * time.Millisecond)
		}()
		setting.Listed, setting.Answered = askPeer(address)
		if setting.Listed == nil {
			setting.Listed = []string{}
		}
		setting.Answer = bytesOf(answer)
		PeerMapMutex.RLock()
		_, setting.Heard = ActivePeerMap[address]
		PeerMapMutex.RUnlock()
		setting.PassedOn = peerHasAnswered(address)
		time.Sleep(150 * time.Millisecond)
		asked = append(asked, setting)
	}
	askNode(meshAsk{Name: "a list of nodes"}, `PEER_LIST:["203.0.113.5:28080","203.0.113.6:28080"]`)
	askNode(meshAsk{Name: "an empty list"}, `PEER_LIST:[]`)
	askNode(meshAsk{Name: "no list at all"}, `PEER_LIST:null`)
	askNode(meshAsk{Name: "a list that cannot be read"}, `PEER_LIST:nonsense`)
	askNode(meshAsk{Name: "a list of other things than texts"}, `PEER_LIST:[1,2]`)
	askNode(meshAsk{Name: "a private node's list"}, `PEER_LIST:["do-not-list","198.51.100.7:28080"]`)
	askNode(meshAsk{Name: "a private node's mark with blank space round it"}, `PEER_LIST:[" do-not-list "]`)
	askNode(meshAsk{Name: "the mark not in the first place"}, `PEER_LIST:["198.51.100.7:28080","do-not-list"]`)
	askNode(meshAsk{Name: "a list that is not signed", Unsigned: true}, `PEER_LIST:["203.0.113.5:28080"]`)
	askNode(meshAsk{Name: "another message than a list"}, `RELAY_ACK:x`)
	askNode(meshAsk{Name: "a list with blank space before its name"}, ` PEER_LIST:[]`)
	askNode(meshAsk{Name: "a private node says hello with the mark", Private: true}, `PEER_LIST:[]`)
	askNode(meshAsk{Name: "no answer"}, ``)
	asAPrivateNode(t, false)

	if len(talks) == 0 || len(calls) == 0 || len(asked) == 0 {
		t.Fatal("the tool made no answers")
	}
	writeAnswerFile(t, "mesh.json",
		"Whole conversations between nodes: what a node answers to each message that comes down a connection another node opened, and what it holds afterwards; what it says when it calls another node with a block or a transfer, and for how long it keeps the call; and what it makes of the list a hello is answered with.",
		map[string]any{
			"name":          meshToolName,
			"chain":         chain,
			"conversations": talks,
			"calls":         calls,
			"hellos":        asked,
		})
}

// asNetError reports whether an error is one of the network's, and gives it.
func asNetError(err error, target *net.Error) bool {
	found, ok := err.(net.Error)
	if ok {
		*target = found
	}
	return ok
}
