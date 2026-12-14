//go:build answerkey

package node

// THE ANSWER KEY: FOLLOWING BITCOIN'S HEADERS
//
// Like answer_key_test.go, this file is not part of the program and is built
// only when asked for by name. It writes down what this program does when it
// is shown runs of Bitcoin headers (bitcoinHeaderChain in
// bitcoin_headers.go): which it takes, with what words it refuses one, which
// of two branches it keeps, and which blocks it names when it asks for more.
//
// The headers are of a small Bitcoin of the tool's own, with a period of
// eight blocks, so that the target changes within a few blocks. They are
// made the same way every time: nothing here reads the clock or rolls dice.
//
// To write the file:
//
//	CVN_ANSWER_KEY_DIR=FOLDER go test -tags answerkey -run 'TestWriteTheBitcoinFollowingAnswers$' -count=1 ./node/

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"testing"
	"time"
)

// followedOffer is one run of headers shown to the chain, and what came of
// it.
type followedOffer struct {
	Note    string   `json:"note"`
	Headers []string `json:"headers"`
	// The moment the chain is told it is, in seconds since 1970.
	Now int64 `json:"now"`
	// The answers.
	Added     int64    `json:"added"`
	Error     string   `json:"error"`
	Tip       int64    `json:"tip"`
	TipHeader string   `json:"tip_header"`
	Locator   []string `json:"locator"`
}

type followedStart struct {
	Note   string `json:"note"`
	Height int64  `json:"height"`
	Header string `json:"header"`
	Error  string `json:"error"`
}

type followedLookup struct {
	Height int64  `json:"height"`
	Header string `json:"header"`
	Found  bool   `json:"found"`
}

type followedScript struct {
	Name        string           `json:"name"`
	StartHeight int64            `json:"start_height"`
	StartHeader string           `json:"start_header"`
	Offers      []*followedOffer `json:"offers"`
	Lookups     []followedLookup `json:"lookups"`
}

type followedAnswers struct {
	PeriodBlocks  int64            `json:"period_blocks"`
	PeriodSeconds int64            `json:"period_seconds"`
	EasiestBits   uint32           `json:"easiest_bits"`
	Starts        []followedStart  `json:"starts"`
	Scripts       []followedScript `json:"scripts"`
}

// followedHeaders is a chain of made-up headers, held as their bytes.
type followedHeaders struct {
	start   int64
	headers [][]byte
	// Counts the headers made, so that no two are alike.
	made *int
}

// followedMine makes a header on `prev`, dated `when`, stating `bits`, that
// meets its target or does not, as asked.
func followedMine(made *int, prev [32]byte, when int64, bits uint32, meets bool) []byte {
	*made++
	raw := make([]byte, 80)
	raw[0] = 1
	copy(raw[4:36], prev[:])
	root := sha256.Sum256([]byte(fmt.Sprintf("answer key header %d", *made)))
	copy(raw[36:68], root[:])
	binary.LittleEndian.PutUint32(raw[68:72], uint32(when))
	binary.LittleEndian.PutUint32(raw[72:76], bits)
	for nonce := uint32(0); ; nonce++ {
		binary.LittleEndian.PutUint32(raw[76:80], nonce)
		if header, _ := decodeBitcoinHeader(raw); header.meetsItsTarget() == meets {
			return raw
		}
	}
}

func (b *followedHeaders) last() bitcoinHeader {
	header, _ := decodeBitcoinHeader(b.headers[len(b.headers)-1])
	return header
}

// nextBits is the target Bitcoin's rules give the next block.
func (b *followedHeaders) nextBits() uint32 {
	last := b.last()
	if (b.start+int64(len(b.headers)))%bitcoinPeriodBlocks != 0 {
		return last.bits
	}
	first, _ := decodeBitcoinHeader(b.headers[int64(len(b.headers))-bitcoinPeriodBlocks])
	return nextBitcoinBits(last.bits, first.time, last.time)
}

// grow adds `count` blocks, `spacing` seconds apart.
func (b *followedHeaders) grow(count int, spacing int64) *followedHeaders {
	for i := 0; i < count; i++ {
		last := b.last()
		b.headers = append(b.headers, followedMine(b.made, last.hash, last.time+spacing, b.nextBits(), true))
	}
	return b
}

// branchAt is a second chain that shares this one's blocks up to a height.
func (b *followedHeaders) branchAt(height int64) *followedHeaders {
	return &followedHeaders{start: b.start, headers: append([][]byte(nil), b.headers[:height-b.start+1]...), made: b.made}
}

// from gives the headers from a height on.
func (b *followedHeaders) from(height int64) [][]byte {
	return append([][]byte(nil), b.headers[height-b.start:]...)
}

func (b *followedHeaders) tip() int64 { return b.start + int64(len(b.headers)) - 1 }

type followedRun struct {
	t      *testing.T
	script *followedScript
	chain  *bitcoinHeaderChain
	now    int64
}

func (r *followedRun) offer(note string, headers [][]byte) *followedOffer {
	r.t.Helper()
	entry := &followedOffer{Note: note, Headers: []string{}, Now: r.now, Locator: []string{}}
	for _, raw := range headers {
		entry.Headers = append(entry.Headers, hex.EncodeToString(raw))
	}
	added, err := r.chain.offer(headers, time.Unix(r.now, 0))
	entry.Added, entry.Error = added, answerError(err)
	entry.Tip = r.chain.tipHeight()
	entry.TipHeader, _ = r.chain.headerAt(entry.Tip)
	for _, hash := range r.chain.locator() {
		entry.Locator = append(entry.Locator, hex.EncodeToString(hash[:]))
	}
	r.script.Offers = append(r.script.Offers, entry)
	return entry
}

func (r *followedRun) lookups(heights ...int64) {
	for _, height := range heights {
		header, found := r.chain.headerAt(height)
		r.script.Lookups = append(r.script.Lookups, followedLookup{Height: height, Header: header, Found: found})
	}
}

func TestWriteTheBitcoinFollowingAnswers(t *testing.T) {
	savedBlocks, savedSeconds, savedEasiest := bitcoinPeriodBlocks, bitcoinPeriodSeconds, bitcoinEasiestBits
	const easy uint32 = 0x207fffff
	bitcoinPeriodBlocks, bitcoinPeriodSeconds, bitcoinEasiestBits = 8, 8*600, easy
	t.Cleanup(func() {
		bitcoinPeriodBlocks, bitcoinPeriodSeconds, bitcoinEasiestBits = savedBlocks, savedSeconds, savedEasiest
	})
	answers := followedAnswers{PeriodBlocks: bitcoinPeriodBlocks, PeriodSeconds: bitcoinPeriodSeconds, EasiestBits: bitcoinEasiestBits}

	made := 0
	const began int64 = 1790000000
	// A moment a day after the starting block: no header below is dated
	// ahead of it unless a case says so.
	const now = began + 24*3600
	first := followedMine(&made, [32]byte{}, began, easy, true)
	fresh := func() *followedHeaders {
		return &followedHeaders{start: 800, headers: [][]byte{first}, made: &made}
	}
	script := func(name string, play func(r *followedRun)) {
		entry := followedScript{Name: name, StartHeight: 800, StartHeader: hex.EncodeToString(first), Offers: []*followedOffer{}, Lookups: []followedLookup{}}
		chain, err := newBitcoinHeaderChain(bitcoinStartingBlock{Height: 800, Header: entry.StartHeader})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		play(&followedRun{t: t, script: &entry, chain: chain, now: now})
		answers.Scripts = append(answers.Scripts, entry)
	}

	// ------------------------------------------------------------------
	// Starting blocks
	// ------------------------------------------------------------------
	weak := followedMine(&made, [32]byte{}, began, 0x1d00ffff, false)
	for _, start := range []followedStart{
		{Note: "a starting block as it should be", Height: 800, Header: hex.EncodeToString(first)},
		{Note: "written in capitals", Height: 800, Header: fmt.Sprintf("%X", first)},
		{Note: "not the first block of a period", Height: 801, Header: hex.EncodeToString(first)},
		{Note: "the last block of a period", Height: 807, Header: hex.EncodeToString(first)},
		{Note: "the first block of the next period", Height: 808, Header: hex.EncodeToString(first)},
		{Note: "at height nought", Height: 0, Header: hex.EncodeToString(first)},
		{Note: "below nought", Height: -8, Header: hex.EncodeToString(first)},
		{Note: "a header that does not carry the work it states", Height: 800, Header: hex.EncodeToString(weak)},
		{Note: "a header a byte short", Height: 800, Header: hex.EncodeToString(first[:79])},
		{Note: "a header a byte long", Height: 800, Header: hex.EncodeToString(first) + "00"},
		{Note: "a header of an odd number of digits", Height: 800, Header: hex.EncodeToString(first)[:159]},
		{Note: "a header with a letter that is no digit", Height: 800, Header: "zz" + hex.EncodeToString(first)[2:]},
		{Note: "no header", Height: 800, Header: ""},
		{Note: "a short header at a height that is not the first of a period", Height: 801, Header: "00"},
	} {
		_, err := newBitcoinHeaderChain(bitcoinStartingBlock{Height: start.Height, Header: start.Header})
		start.Error = answerError(err)
		answers.Starts = append(answers.Starts, start)
	}

	// ------------------------------------------------------------------
	// Headers that follow
	// ------------------------------------------------------------------
	main := fresh().grow(40, 600)
	script("headers are followed and counted", func(r *followedRun) {
		r.offer("nothing at all", nil)
		r.offer("the first three", main.from(801)[:3])
		r.offer("the same three again", main.from(801)[:3])
		r.offer("two held and five new, over a change of target", main.from(802)[:7])
		r.offer("headers that begin two beyond the newest held", main.from(811)[:4])
		r.offer("the whole chain from its first block", main.from(800))
		r.offer("the newest alone, again", main.from(840))
		r.offer("the starting block alone", main.from(800)[:1])
		r.lookups(799, 800, 801, 808, 816, 839, 840, 841, 0, -1)
	})
	script("the blocks named when more are asked for", func(r *followedRun) {
		for _, upTo := range []int64{800, 801, 809, 810, 811, 812, 813, 814, 820, 830, 840} {
			if upTo > 800 {
				r.offer(fmt.Sprintf("up to block %d", upTo), main.from(r.chain.tipHeight() + 1)[:upTo-r.chain.tipHeight()])
			} else {
				r.offer("nothing yet", nil)
			}
		}
	})

	// ------------------------------------------------------------------
	// Headers that break a rule
	// ------------------------------------------------------------------
	script("headers that break a rule", func(r *followedRun) {
		good := main.from(801)
		r.offer("a header a byte short among good ones", [][]byte{good[0], good[1][:79], good[2]})
		r.offer("a header a byte long alone", [][]byte{append(append([]byte(nil), good[0]...), 0)})
		r.offer("an empty header", [][]byte{{}})

		// Three good ones, then one that names another block.
		stray := followedMine(&made, [32]byte{1, 2, 3}, began+2400, easy, true)
		r.offer("three good and then one that names another block", [][]byte{good[0], good[1], good[2], stray, good[3]})

		at := main.branchAt(803)
		last := at.last()
		r.offer("a target other than the one before it had", [][]byte{followedMine(&made, last.hash, last.time+600, easy-1, true)})
		r.offer("a header that does not carry the work it states", [][]byte{followedMine(&made, last.hash, last.time+600, easy, false)})

		// Dates. The eleven before 804 are fewer than eleven: 800 to 803.
		// The middle one of four dates in order is the third.
		middle := began + 2*600
		r.offer("dated as the middle one of those before", [][]byte{followedMine(&made, last.hash, middle, easy, true)})
		r.offer("dated a second before the middle one", [][]byte{followedMine(&made, last.hash, middle-1, easy, true)})
		late := followedMine(&made, last.hash, r.now+7201, easy, true)
		r.offer("dated two hours and a second ahead of the clock", [][]byte{late})
		edge := followedMine(&made, last.hash, r.now+7200, easy, true)
		entry := r.offer("dated two hours ahead of the clock to the second", [][]byte{edge})
		if entry.Added != 1 {
			t.Fatalf("set-up: a header dated two hours ahead was not taken: %s", entry.Error)
		}
		// The chain now holds 804 dated far ahead. One dated a second after
		// the middle one of 800 to 804 follows it.
		on, _ := decodeBitcoinHeader(edge)
		r.offer("dated a second after the middle one of those before", [][]byte{followedMine(&made, on.hash, middle+1, easy, true)})
	})
	script("the target at the first block of a period", func(r *followedRun) {
		r.offer("up to the last block of the first period", main.from(801)[:7])
		before := main.branchAt(807)
		last := before.last()
		right := before.nextBits()
		if right == last.bits {
			t.Fatal("set-up: the target does not change at block 808")
		}
		r.offer("the target of the block before, where it must change", [][]byte{followedMine(&made, last.hash, last.time+600, last.bits, true)})
		r.offer("a target that is neither", [][]byte{followedMine(&made, last.hash, last.time+600, right+1, true)})
		r.offer("the target the rules give", [][]byte{followedMine(&made, last.hash, last.time+600, right, true)})
	})
	script("dates among eleven blocks", func(r *followedRun) {
		// Twelve blocks dated out of order, as Bitcoin allows: each later
		// than the middle one of the eleven before it.
		chain := fresh()
		dates := []int64{600, 1200, 1800, 1500, 2400, 2100, 3000, 2700, 3600, 3300, 4200}
		for _, after := range dates {
			last := chain.last()
			chain.headers = append(chain.headers, followedMine(&made, last.hash, began+after, chain.nextBits(), true))
		}
		entry := r.offer("eleven blocks dated out of order", chain.from(801))
		if entry.Added != 11 {
			t.Fatalf("set-up: the blocks dated out of order were not taken: %s", entry.Error)
		}
		// The eleven before block 812 are 801 to 811. Their dates in order:
		// 600 1200 1500 1800 2100 2400 2700 3000 3300 3600 4200. The middle
		// one is 2400.
		last := chain.last()
		bits := chain.nextBits()
		r.offer("dated as the middle one of the eleven before", [][]byte{followedMine(&made, last.hash, began+2400, bits, true)})
		r.offer("dated a second after it", [][]byte{followedMine(&made, last.hash, began+2401, bits, true)})
	})

	// ------------------------------------------------------------------
	// Two branches
	// ------------------------------------------------------------------
	script("of two branches the one with more work is kept", func(r *followedRun) {
		ours := fresh().grow(12, 600)
		r.offer("twelve blocks", ours.from(801))
		shorter := ours.branchAt(806).grow(4, 590)
		r.offer("a branch from block 806 of fewer blocks", shorter.from(807))
		same := ours.branchAt(806).grow(6, 590)
		r.offer("a branch from block 806 of as many blocks", same.from(807))
		longer := ours.branchAt(806).grow(8, 590)
		r.offer("a branch from block 806 of more blocks", longer.from(807))
		r.offer("the first chain again, which is now the shorter", ours.from(801))
		r.offer("headers that follow a block of the chain that was dropped", ours.branchAt(812).grow(2, 600).from(813))
		r.offer("the branch again from below where the two parted", longer.from(803))
		r.lookups(806, 807, 812, 813, 814, 815)
	})
	script("a branch of fewer blocks and more work", func(r *followedRun) {
		// Blocks ten minutes apart keep the easiest target. A branch whose
		// blocks come a minute apart is given a harder one at the next
		// period, and each of its blocks then counts for more.
		slow := fresh().grow(20, 600)
		r.offer("twenty blocks ten minutes apart", slow.from(801))
		fast := slow.branchAt(801).grow(6, 60)
		if fast.nextBits() == easy {
			t.Fatal("set-up: the fast branch is not given a harder target")
		}
		fast.grow(3, 60)
		r.offer("a branch from block 801 of nine blocks a minute apart", fast.from(802))
		fast.grow(3, 60)
		r.offer("the same branch with three blocks more", fast.from(802))
		r.lookups(801, 802, 808, 813, 814, 820)
	})
	script("a branch that is good until it breaks a rule", func(r *followedRun) {
		ours := fresh().grow(6, 600)
		r.offer("six blocks", ours.from(801))
		branch := ours.branchAt(803).grow(5, 590)
		last := branch.last()
		bad := followedMine(&made, last.hash, last.time+590, branch.nextBits()-1, true)
		headers := append(branch.from(804), bad)
		r.offer("five blocks from 803 with more work, and a sixth that breaks a rule", headers)
		short := ours.branchAt(803).grow(2, 580)
		last = short.last()
		bad = followedMine(&made, last.hash, last.time+580, short.nextBits()-1, true)
		r.offer("two blocks from 803 with less work, and a third that breaks a rule", append(short.from(804), bad))
		first := ours.branchAt(803)
		last = first.last()
		bad = followedMine(&made, last.hash, last.time+580, first.nextBits()-1, true)
		r.offer("a branch whose very first block breaks a rule", [][]byte{bad})
	})
	script("headers that begin with some that belong elsewhere", func(r *followedRun) {
		ours := fresh().grow(5, 600)
		other := &followedHeaders{start: 800, headers: [][]byte{followedMine(&made, [32]byte{9}, began, easy, true)}, made: &made}
		other.grow(3, 600)
		mixed := append(other.from(801), ours.from(801)...)
		r.offer("three of another chain and then five of this one", mixed)
		r.offer("only headers of another chain", other.from(801))
		further := ours.branchAt(805).grow(4, 600)
		r.offer("this chain's headers in the wrong order", [][]byte{further.from(808)[0], further.from(806)[0], further.from(807)[0]})
	})

	// ------------------------------------------------------------------
	// How far a target may move
	// ------------------------------------------------------------------
	script("a slow period at the easiest target", func(r *followedRun) {
		// Blocks twenty minutes apart would be given an easier target, and
		// there is none easier.
		slow := fresh().grow(20, 1200)
		if slow.last().bits != easy {
			t.Fatal("set-up: the target moved past the easiest")
		}
		r.offer("twenty blocks twenty minutes apart", slow.from(801))
	})
	script("two quick periods and a very slow one", func(r *followedRun) {
		// Two periods a minute apart make the target sixteen times harder.
		// A period ten times too slow then makes it four times easier and
		// no more.
		chain := fresh().grow(15, 60)
		hard := chain.nextBits()
		chain.grow(1, 60)
		chain.grow(7, 6000)
		eased := chain.nextBits()
		chain.grow(3, 600)
		if hard == easy || eased == hard || eased == easy {
			t.Fatalf("set-up: the targets are %x, then %x, then %x", easy, hard, eased)
		}
		r.offer("twenty-six blocks over three changes of target", chain.from(801))
		r.lookups(808, 816, 824, 826)
	})

	if len(answers.Scripts) < 9 || made < 150 {
		t.Fatalf("too little was written: %d scripts, %d headers", len(answers.Scripts), made)
	}
	writeAnswerFile(t, "bitcoin_following.json", "Following Bitcoin's headers (bitcoinHeaderChain in bitcoin_headers.go): starting blocks that are and are not taken, and runs of headers of a small made-up Bitcoin with what the chain did with each: how far its newest block moved, the words it refused a header with, and the blocks it names when it asks for more", answers)
}
