//go:build answerkey

package node

// THE ANSWER KEY: A NODE THAT FOLLOWS EXPLORERS ALONE, WHEN BLOCKS ARE REPLACED
//
// Like answer_key_test.go, this file is not part of the program and is built
// only when asked for by name. It writes down every page a block explorer
// would serve of a made-up Bitcoin chain at three moments, and how far this
// program follows at each:
//
//   - the chain a node follows first;
//   - a branch that parts three blocks below the node's newest block and is
//     far ahead (the explorer has gone over to it);
//   - a branch that parts sixteen blocks below, further than the one look
//     back a node takes.
//
// The other tool for this (answer_key_fetch_test.go) holds only the pages
// this program asked for. A node that moves over to the far branch asks for
// more of them, so here all of them are written.
//
// It uses the helpers of answer_key_fetch_test.go and
// answer_key_bitcoin_test.go, and talks to nothing but this machine.
//
// To write the file:
//
//	CVN_ANSWER_KEY_DIR=FOLDER go test -tags answerkey -run 'TestWriteTheExplorersOnlyAnswers$' -count=1 ./node/

import (
	"encoding/hex"
	"fmt"
	"testing"
)

type explorersPage struct {
	Status int    `json:"status"`
	Body   string `json:"body"`
}

type explorersMoment struct {
	Note string `json:"note"`
	// Every page the explorer serves at this moment, by its path.
	Pages map[string]explorersPage `json:"pages"`
	// The explorer's chain: its newest height, and its headers from the
	// starting block on.
	Tip     int64    `json:"tip"`
	Headers []string `json:"headers"`
	// How far this program followed after one round, and after a second.
	GoTip      int64 `json:"go_tip"`
	GoTipAgain int64 `json:"go_tip_again"`
	// The header this program holds at its newest height after that.
	GoHeader string `json:"go_header"`
}

type explorersAnswers struct {
	PeriodBlocks      int64             `json:"period_blocks"`
	PeriodSeconds     int64             `json:"period_seconds"`
	EasiestBits       uint32            `json:"easiest_bits"`
	AnchorEasiestBits uint32            `json:"anchor_easiest_bits"`
	StartHeight       int64             `json:"start_height"`
	StartHeader       string            `json:"start_header"`
	Height            int64             `json:"height"`
	Moments           []explorersMoment `json:"moments"`
}

func TestWriteTheExplorersOnlyAnswers(t *testing.T) {
	savedBlocks, savedSeconds, savedEasiest := bitcoinPeriodBlocks, bitcoinPeriodSeconds, bitcoinEasiestBits
	savedAnchorEasiest, savedStart, savedFind, savedSources := bitcoinAnchorEasiestBits, bitcoinStart, findBitcoinPeers, anchorSources
	const easy uint32 = 0x207fffff
	bitcoinPeriodBlocks, bitcoinPeriodSeconds, bitcoinEasiestBits = 8, 8*600, easy
	bitcoinAnchorEasiestBits = easy
	t.Cleanup(func() {
		bitcoinPeriodBlocks, bitcoinPeriodSeconds, bitcoinEasiestBits = savedBlocks, savedSeconds, savedEasiest
		bitcoinAnchorEasiestBits, bitcoinStart, findBitcoinPeers, anchorSources = savedAnchorEasiest, savedStart, savedFind, savedSources
	})

	made := 9000
	const began int64 = 1790000000
	first := followedMine(&made, [32]byte{}, began, easy, true)
	bitcoinStart = bitcoinStartingBlock{Height: 800, Header: hex.EncodeToString(first)}
	// Blocks 686 seconds apart leave the target where it is.
	const even = 686
	answers := explorersAnswers{
		PeriodBlocks: bitcoinPeriodBlocks, PeriodSeconds: bitcoinPeriodSeconds,
		EasiestBits: bitcoinEasiestBits, AnchorEasiestBits: bitcoinAnchorEasiestBits,
		StartHeight: 800, StartHeader: bitcoinStart.Header, Height: 900,
	}

	// The chain a node follows first, to block 846.
	held := (&followedHeaders{start: 800, headers: [][]byte{first}, made: &made}).grow(46, even)
	// The explorer goes over to a branch that parts three blocks down and
	// is twenty-four blocks further on.
	far := held.branchAt(843).grow(27, even)
	// And to one that parts sixteen blocks down.
	deep := held.branchAt(830).grow(45, even)

	explorer := fetchServeExplorer(t, 800)
	findBitcoinPeers = func() []string { return nil }
	anchorSources = []string{explorer.server.URL}
	follower := newBitcoinFollower(900)
	if follower == nil {
		t.Fatal("no follower")
	}

	moment := func(note string, chain *followedHeaders) explorersMoment {
		explorer.hold(chain.headers)
		taken := explorersMoment{Note: note, Pages: map[string]explorersPage{}, Tip: chain.tip()}
		for _, raw := range chain.headers {
			taken.Headers = append(taken.Headers, hex.EncodeToString(raw))
		}
		explorer.mu.Lock()
		paths := []string{"/blocks/tip/height"}
		for top := int64(800); top <= chain.tip()+12; top++ {
			paths = append(paths, fmt.Sprintf("/blocks/%d", top))
		}
		for _, path := range paths {
			status, body := explorer.answer(path)
			taken.Pages[path] = explorersPage{Status: status, Body: hex.EncodeToString([]byte(body))}
		}
		explorer.mu.Unlock()
		taken.GoTip = follower.advance()
		taken.GoTipAgain = follower.advance()
		taken.GoHeader, _ = follower.chain.headerAt(taken.GoTipAgain)
		return taken
	}

	one := moment("the chain a node follows first", held)
	if one.GoTip != 846 {
		t.Fatalf("set-up: followed to %d, not 846", one.GoTip)
	}
	two := moment("the last three blocks replaced, with twenty-four more on them", far)
	three := moment("a branch that parts sixteen blocks down", deep)
	answers.Moments = []explorersMoment{one, two, three}
	t.Logf("followed to %d, then %d and %d, then %d and %d", one.GoTipAgain, two.GoTip, two.GoTipAgain, three.GoTip, three.GoTipAgain)

	writeAnswerFile(t, "explorers_only.json",
		"Every page a block explorer serves of a made-up Bitcoin chain at three moments, and how far the Go program follows at each. A node that follows explorers alone, when its newest blocks are replaced.",
		answers)
}
