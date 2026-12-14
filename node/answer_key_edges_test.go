//go:build answerkey

package node

// THE ANSWER KEY: EDGES NO TEST TRIED
//
// Like answer_key_test.go, this file is not part of the program and is built
// only when asked for by name. An outside review of the Rust version of the
// rules (review R1, 3 December 2026) put small faults into that version, one
// at a time, and found faults its tests did not notice. For each, this file
// asks this program the question that would have noticed: how a message at
// the very edge of what a node reads is read, and whether a signature is
// good when a number of its key is written below nought.
//
// To write the file:
//
//	CVN_ANSWER_KEY_DIR=FOLDER go test -tags answerkey -run 'TestWriteTheEdgeAnswers$' -count=1 ./node/

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestWriteTheEdgeAnswers(t *testing.T) {
	onNetwork(t, "devnet")
	slash := string(rune(92))
	r := func(code int) string { return string(rune(code)) }

	type message struct {
		Note    string     `json:"note"`
		Kind    string     `json:"kind"`    // a transfer, or a block
		Message []wirePart `json:"message"` // as it is sent, in pieces
		Length  int        `json:"length"`
		// read, "too many list items", or "refused" by the reader.
		Outcome string `json:"outcome"`
		// What was read, written out again as this program writes it: its
		// length, a digest of it, and the text itself when it is short.
		WrittenLength int    `json:"written_length"`
		WrittenDigest string `json:"written_digest"`
		Written       string `json:"written,omitempty"`
	}
	var messages []message
	read := func(kind, note string, parts ...wirePart) {
		data := wireBytes(parts)
		made := message{Note: note, Kind: kind, Message: parts, Length: len(data), Outcome: "refused"}
		var err error
		var written []byte
		if kind == "block" {
			var block Block
			if err = decodeBlockFromPeer(data, &block); err == nil {
				written, _ = json.Marshal(block)
			}
		} else {
			var transfer Transaction
			if err = decodeTransferFromPeer(data, &transfer); err == nil {
				written, _ = json.Marshal(transfer)
			}
		}
		switch {
		case err == nil:
			made.Outcome = "read"
			made.WrittenLength = len(written)
			made.WrittenDigest = wireDigest(written)
			if len(written) <= 4000 {
				made.Written = string(written)
			}
		case errors.Is(err, errTooManyListItems):
			made.Outcome = "too many list items"
		}
		messages = append(messages, made)
	}
	text := wireText

	// A list given, then given again. What was read the first time is kept
	// under what is read the second time, unless an empty list or nothing
	// came between.
	first := `"inputs":[{"source_tx_id":"A","output_index":1,"signature":"S"},{"source_tx_id":"B","output_index":2}]`
	later := `"inputs":[{"output_index":7},{"output_index":8},{"output_index":9}]`
	read("transfer", "a list given twice", text("{"+first+","+later+"}"))
	read("transfer", "a list given, given empty, and given again longer", text("{"+first+`,"inputs":[],`+later+"}"))
	read("transfer", "a list given, given as nothing, and given again longer", text("{"+first+`,"inputs":null,`+later+"}"))
	read("transfer", "a list given, and given again shorter", text("{"+first+`,"inputs":[{"output_index":7}]}`))
	read("transfer", "a list given, given empty, and given again shorter", text("{"+first+`,"inputs":[],"inputs":[{"output_index":7}]}`))
	read("block", "a block's transactions given, given empty, and given again",
		text(`{"transactions":[{"tx_id":"A","witness":"W"},{"tx_id":"B"}],"transactions":[],"transactions":[{"timestamp":5},{"timestamp":6},{"timestamp":7}]}`))

	// A byte that is not a letter, as it stands inside a text.
	for _, raw := range []byte{0x00, 0x01, 0x1e, 0x1f, 0x20, 0x7f} {
		read("transfer", fmt.Sprintf("the byte %d inside a text", raw), text(`{"tx_id":"a`), wireHex([]byte{raw}), text(`b"}`))
	}
	read("transfer", "a tab inside a text", text("{\"tx_id\":\"a\tb\"}"))
	read("transfer", "a line end inside a text", text("{\"tx_id\":\"a\nb\"}"))

	// The two characters that end a line in some programs and not in others.
	read("transfer", "a line separator and a paragraph separator in a text", text(`{"tx_id":"a`+r(0x2028)+`b`+r(0x2029)+`c"}`))
	read("transfer", "the same two written as escapes", text(`{"tx_id":"a`+slash+`u2028b`+slash+`u2029c"}`))
	read("transfer", "the characters next to them", text(`{"tx_id":"`+r(0x2027)+r(0x202a)+r(0x85)+`"}`))

	// A character written in two halves, and halves that do not go together.
	u := func(codes ...string) string {
		out := ""
		for _, code := range codes {
			out += slash + "u" + code
		}
		return out
	}
	for _, halves := range []struct{ note, text string }{
		{"two halves that go together", u("d83d", "de00")},
		{"two second halves in a row", u("dc00", "dc00")},
		{"two first halves in a row", u("d800", "d800")},
		{"a second half and then a whole character in two halves", u("dc00", "d800", "dc00")},
		{"a first half and then a letter", u("d800") + "x"},
		{"a first half and then a letter written as an escape", u("d800", "0041")},
		{"a first half at the end of the text", u("d800")},
		{"a second half and then a first half", u("dfff", "d800")},
		{"the last first half and the first second half", u("dbff", "dc00")},
		{"the last first half and the last second half", u("dbff", "dfff")},
		{"capital letters in the escapes", slash + "uD83D" + slash + "uDE00"},
	} {
		read("transfer", halves.note, text(`{"tx_id":"`+halves.text+`"}`))
	}

	// One list item more than a message of its length may hold: one for
	// every 48 bytes, and sixteen besides.
	crowded := func(kind, field string, items, length int) []wirePart {
		start := `{"` + field + `":[` + strings.TrimSuffix(strings.Repeat("{},", items), ",") + `]`
		if length < len(start)+1 {
			t.Fatalf("%d items do not fit in %d bytes", items, length)
		}
		return []wirePart{text(start), wireRepeat(' ', length-len(start)-1), text("}")}
	}
	for _, edge := range []struct {
		items, length int
	}{{100, 4032}, {100, 4031}, {101, 4080}, {101, 4079}, {18, 96}, {18, 95}, {17, 63}} {
		read("transfer", fmt.Sprintf("%d list items in a transfer of %d bytes", edge.items, edge.length), crowded("transfer", "inputs", edge.items, edge.length)...)
	}
	for _, items := range []int{249, 250, 251, 252} {
		read("transfer", fmt.Sprintf("%d list items in a long transfer", items), crowded("transfer", "inputs", items, 20000)...)
	}
	for _, edge := range []struct {
		items, length int
	}{{100, 4032}, {100, 4031}} {
		read("block", fmt.Sprintf("%d list items in a block of %d bytes", edge.items, edge.length), crowded("block", "transactions", edge.items, edge.length)...)
	}
	// The most list items a block of the largest size can hold.
	for _, items := range []int{42920, 42921, 42922, 42923} {
		read("block", fmt.Sprintf("%d list items in a very long block", items), crowded("block", "transactions", items, 2070000)...)
	}

	// A signature, with a number of the key or of the signature written
	// below nought. The check takes a plus sign and noughts in front.
	type signed struct {
		Note      string `json:"note"`
		PublicKey string `json:"public_key"`
		Message   string `json:"message"`
		R         string `json:"r"`
		S         string `json:"s"`
		Good      bool   `json:"good"`
	}
	var signatures []signed
	// A key whose two numbers both begin with a nought, so that a sign can
	// stand in the nought's place and leave the number as long as it was.
	var key answerKey
	for n := 0; ; n++ {
		key = answerKeyFor(fmt.Sprintf("a key for the edges, number %d", n))
		if key.PublicKey[0] == '0' && key.PublicKey[64] == '0' {
			break
		}
		if n > 100000 {
			t.Fatal("no such key was found")
		}
	}
	const signedText = "a message for the edges"
	sigR, sigS := answerSign(key.PrivateKey, signedText)
	x, y := key.PublicKey[:64], key.PublicKey[64:]
	check := func(note, public, rText, sText string) {
		signatures = append(signatures, signed{note, public, signedText, rText, sText, VerifyTransactionSignature(public, signedText, rText, sText)})
	}
	check("as it was made", x+y, sigR, sigS)
	check("a minus sign in front of the key's first number", "-"+x[1:]+y, sigR, sigS)
	check("a minus sign in front of the key's second number", x+"-"+y[1:], sigR, sigS)
	check("a minus sign in front of both", "-"+x[1:]+"-"+y[1:], sigR, sigS)
	check("a plus sign in front of the key's first number", "+"+x[1:]+y, sigR, sigS)
	check("a plus sign in front of the key's second number", x+"+"+y[1:], sigR, sigS)
	check("a minus sign in front of the signature's first number", x+y, "-"+sigR, sigS)
	check("a minus sign in front of the signature's second number", x+y, sigR, "-"+sigS)
	check("a plus sign in front of the signature's first number", x+y, "+"+sigR, sigS)
	check("a minus nought in place of the key's first number", "-"+strings.Repeat("0", 63)+y, sigR, sigS)
	check("a signature whose first number is nought", x+y, "0", sigS)
	check("a signature whose second number is nought", x+y, sigR, "0")
	check("a signature whose second number is minus nought", x+y, sigR, "-0")
	if !signatures[0].Good {
		t.Fatal("the signature the tool made is not good")
	}

	writeAnswerFile(t, "edges.json",
		"Edges that no test tried until an outside review put faults into the Rust rules and found them unnoticed: a list given again after an empty one, bytes that are not letters inside a text, a character written in two halves that do not go together, one list item more than a message of its length may hold, and a signature whose key has a number written below nought.",
		map[string]any{"messages": messages, "signatures": signatures, "key": key.PublicKey})
}
