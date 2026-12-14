//go:build answerkey

package node

// THE ANSWER KEY: A MESSAGE ON THE WIRE
//
// Like answer_key_test.go, this file is not part of the program and is built
// only when asked for by name. It writes down what this program does with a
// message between nodes: what a frame looks like, what the reader makes of a
// stream that is whole, cut short, too long or not a node's at all, and how
// the room that large messages share is counted.
//
// To write the file:
//
//	CVN_ANSWER_KEY_DIR=FOLDER go test -tags answerkey -run TestWriteTheWireAnswers -count=1 ./node/

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"sort"
	"strings"
	"testing"
	"time"
)

// wirePart is a piece of a stream: bytes written out in hex, or one byte
// repeated, so that a stream of megabytes is a line in the file.
type wirePart struct {
	Hex    string `json:"hex,omitempty"`
	Repeat string `json:"repeat,omitempty"` // one byte, in hex
	Count  int    `json:"count,omitempty"`
}

func (p wirePart) bytes() []byte {
	if p.Repeat != "" {
		one, _ := hex.DecodeString(p.Repeat)
		return bytes.Repeat(one, p.Count)
	}
	raw, _ := hex.DecodeString(p.Hex)
	return raw
}

func wireBytes(parts []wirePart) []byte {
	var all []byte
	for _, part := range parts {
		all = append(all, part.bytes()...)
	}
	return all
}

func wireHex(raw []byte) wirePart { return wirePart{Hex: hex.EncodeToString(raw)} }

func wireText(text string) wirePart { return wireHex([]byte(text)) }

func wireRepeat(b byte, count int) wirePart {
	return wirePart{Repeat: hex.EncodeToString([]byte{b}), Count: count}
}

func wireDigest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// wireHeader is the four bytes that state a payload's length.
func wireHeader(length uint32) []byte {
	return []byte{byte(length >> 24), byte(length >> 16), byte(length >> 8), byte(length)}
}

func TestWriteTheWireAnswers(t *testing.T) {
	t.Setenv("CVN_NETWORK_AUTH_TOKEN", "")

	// --- The settings of each network -----------------------------------
	type networkSettings struct {
		Name       string `json:"name"`
		AuthKey    string `json:"auth_key"`
		GossipPort int    `json:"gossip_port"`
		SyncPort   int    `json:"sync_port"`
	}
	var networks []networkSettings
	for _, name := range []string{"cvn_testnet", "devnet"} {
		func() {
			saved := Params
			defer func() { Params = saved; applyParams() }()
			if err := SelectNetwork(name); err != nil {
				t.Fatal(err)
			}
			networks = append(networks, networkSettings{Name: Params.Name, AuthKey: Params.AuthKey, GossipPort: Params.GossipPort, SyncPort: Params.SyncPort})
		}()
	}
	onNetwork(t, "devnet")

	limits := map[string]int64{
		"max_payload_frame_size":       MaxPayloadFrameSize,
		"frame_counted_over_bytes":     frameCountedOverBytes,
		"frame_read_piece_bytes":       frameReadPieceBytes,
		"small_answer_bytes":           smallAnswerBytes,
		"stranger_share_bytes":         strangerShareBytes,
		"newcomers_room_bytes":         newcomersRoomBytes,
		"strangers_room_bytes":         strangersFrameRoom.most,
		"seeds_room_bytes":             seedsFrameRoom.most,
		"frames_without_room_at_most":  framesWithoutRoomAtMost,
		"default_read_timeout_seconds": int64(DefaultReadTimeout / time.Second),
	}

	// --- What a frame looks like ----------------------------------------
	type frameAnswer struct {
		Note      string     `json:"note"`
		Network   string     `json:"network"`
		Token     string     `json:"token,omitempty"` // CVN_NETWORK_AUTH_TOKEN, when set
		Payload   []wirePart `json:"payload"`
		Sent      bool       `json:"sent"`
		Length    int        `json:"frame_length"`
		Signature string     `json:"signature,omitempty"`
		Frame     string     `json:"frame,omitempty"`        // in hex, for a short frame
		Digest    string     `json:"frame_sha256,omitempty"` // of any frame that was sent
	}
	var frames []frameAnswer
	frameOf := func(note, network, token string, payload []wirePart) {
		saved := Params
		defer func() { Params = saved; applyParams() }()
		if err := SelectNetwork(network); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CVN_NETWORK_AUTH_TOKEN", token)
		defer t.Setenv("CVN_NETWORK_AUTH_TOKEN", "")
		raw := wireBytes(payload)
		var sent bytes.Buffer
		writeFrame(&sent, string(raw))
		answer := frameAnswer{Note: note, Network: network, Token: token, Payload: payload, Sent: sent.Len() > 0, Length: sent.Len()}
		if answer.Sent {
			answer.Signature = hex.EncodeToString(ComputePayloadHMAC(raw))
			answer.Digest = wireDigest(sent.Bytes())
			if sent.Len() <= 512 {
				answer.Frame = hex.EncodeToString(sent.Bytes())
			}
		}
		frames = append(frames, answer)
	}
	for _, network := range []string{"devnet", "cvn_testnet"} {
		frameOf("a ping", network, "", []wirePart{wireText("PEER_PING:hello")})
		frameOf("nothing at all", network, "", []wirePart{wireText("")})
		frameOf("a word and a colon", network, "", []wirePart{wireText("BLOCK_BROADCAST:")})
		frameOf("text that is not ASCII", network, "", []wirePart{wireText("TX_BROADCAST:{\"witness\":\"café ☃\"}")})
		frameOf("bytes that are not text", network, "", []wirePart{wireHex([]byte{0, 1, 2, 0xff, 0xfe, 0x80, '\n', '\r'})})
		frameOf("exactly the size that is not counted", network, "", []wirePart{wireRepeat('b', frameCountedOverBytes)})
		frameOf("one byte over the size that is not counted", network, "", []wirePart{wireRepeat('c', frameCountedOverBytes+1)})
		frameOf("exactly the largest a node reads", network, "", []wirePart{wireRepeat('d', MaxPayloadFrameSize)})
		frameOf("one byte more than a node reads", network, "", []wirePart{wireRepeat('e', MaxPayloadFrameSize+1)})
	}
	frameOf("a ping under a key from the environment", "devnet", "another key, set by the owner", []wirePart{wireText("PEER_PING:hello")})
	frameOf("a ping under a key from the environment that is one space", "devnet", " ", []wirePart{wireText("PEER_PING:hello")})

	// --- Whether a signature is good ------------------------------------
	type verifyAnswer struct {
		Note    string `json:"note"`
		Payload string `json:"payload"` // in hex
		Mac     string `json:"mac"`     // in hex
		Good    bool   `json:"good"`
	}
	var verified []verifyAnswer
	checkMac := func(note string, payload, mac []byte) {
		verified = append(verified, verifyAnswer{Note: note, Payload: hex.EncodeToString(payload), Mac: hex.EncodeToString(mac), Good: VerifyPayloadHMAC(payload, mac)})
	}
	ping := []byte("PEER_PING:hello")
	good := ComputePayloadHMAC(ping)
	checkMac("the signature itself", ping, good)
	flipped := append([]byte(nil), good...)
	flipped[31] ^= 1
	checkMac("its last bit changed", ping, flipped)
	flipped = append([]byte(nil), good...)
	flipped[0] ^= 0x80
	checkMac("its first bit changed", ping, flipped)
	checkMac("its last byte left off", ping, good[:31])
	checkMac("a byte added", ping, append(append([]byte(nil), good...), 0))
	checkMac("no signature", ping, nil)
	checkMac("32 bytes of nought", ping, make([]byte, 32))
	checkMac("the signature of another payload", []byte("PEER_PING:hellp"), good)
	checkMac("the signature of nothing, on nothing", nil, ComputePayloadHMAC(nil))

	// --- What the reader makes of a stream -------------------------------
	type readResult struct {
		Outcome   string `json:"outcome"` // "read", "no room", or an error
		Error     string `json:"error,omitempty"`
		LooksLike string `json:"looks_like,omitempty"`
		Length    int    `json:"payload_length"`
		Digest    string `json:"payload_sha256,omitempty"`
		Signature string `json:"signature,omitempty"`
		Held      int64  `json:"held"`
		RoomHeld  int64  `json:"room_held"`
	}
	type readAnswer struct {
		Note   string     `json:"note"`
		Stream []wirePart `json:"stream"`
		// The room the reader counts against: "none", "small answer", or a
		// room of so many bytes with so many held before the reading began.
		Room       string       `json:"room"`
		RoomMost   int64        `json:"room_most,omitempty"`
		RoomHeld   int64        `json:"room_held_before,omitempty"`
		Results    []readResult `json:"results"`
		GivenBack  bool         `json:"given_back"` // each message's room is given back before the next is read
		ReadsAfter int          `json:"-"`
	}
	var reads []readAnswer
	readStream := func(note string, stream []wirePart, roomKind string, most, heldBefore int64, giveBack bool) {
		server, client := net.Pipe()
		defer server.Close()
		raw := wireBytes(stream)
		go func() {
			_, _ = client.Write(raw)
			client.Close()
		}()
		answer := readAnswer{Note: note, Stream: stream, Room: roomKind, RoomMost: most, RoomHeld: heldBefore, GivenBack: giveBack}
		var room *frameRoom
		if roomKind == "room" {
			room = &frameRoom{most: most, held: heldBefore}
		}
		for reading := 0; reading < 12; reading++ {
			_ = server.SetReadDeadline(time.Now().Add(20 * time.Second))
			var payload, signature []byte
			var held int64
			var err error
			switch roomKind {
			case "none":
				payload, signature, err = readFrame(server)
			case "small answer":
				payload, signature, err = readSmallFrame(server)
			default:
				payload, signature, held, err = readFrameWithin(server, room)
			}
			result := readResult{Length: len(payload), Held: held}
			if room != nil {
				result.RoomHeld = room.held
			}
			var tooLarge frameTooLarge
			switch {
			case err == nil:
				result.Outcome = "read"
				result.Digest = wireDigest(payload)
				result.Signature = hex.EncodeToString(signature)
				if giveBack && room != nil {
					room.give(held)
				}
			case err == errNoRoomForFrame:
				result.Outcome = "no room"
				result.Error = err.Error()
			case errors.As(err, &tooLarge):
				result.Outcome = "too large"
				result.Error = err.Error()
				result.LooksLike = tooLarge.looksLike()
			case err == io.EOF:
				result.Outcome = "end"
				result.Error = err.Error()
			case err == io.ErrUnexpectedEOF:
				result.Outcome = "cut short"
				result.Error = err.Error()
			default:
				t.Fatalf("%s: the reader gave an error this tool does not know: %v", note, err)
			}
			answer.Results = append(answer.Results, result)
			if err != nil && err != errNoRoomForFrame {
				break
			}
		}
		reads = append(reads, answer)
	}
	framed := func(payload []wirePart) []wirePart {
		raw := wireBytes(payload)
		head := append(wireHeader(uint32(len(raw))), ComputePayloadHMAC(raw)...)
		return append([]wirePart{wireHex(head)}, payload...)
	}
	join := func(streams ...[]wirePart) []wirePart {
		var all []wirePart
		for _, stream := range streams {
			all = append(all, stream...)
		}
		return all
	}
	pingFrame := framed([]wirePart{wireText("PEER_PING:next")})
	large := func(b byte, count int) []wirePart { return framed([]wirePart{wireRepeat(b, count)}) }

	for _, kind := range []string{"none", "small answer", "room"} {
		most := int64(0)
		if kind == "room" {
			most = 1 << 20
		}
		readStream("one message and then the end", pingFrame, kind, most, 0, true)
		readStream("two messages and then the end", join(pingFrame, framed([]wirePart{wireText("PEER_LIST:[]")})), kind, most, 0, true)
		readStream("a message with nothing in it", framed([]wirePart{wireText("")}), kind, most, 0, true)
		readStream("nothing at all", nil, kind, most, 0, true)
		readStream("two bytes of a length and then the end", []wirePart{wireHex([]byte{0, 0})}, kind, most, 0, true)
		readStream("a length and then the end", []wirePart{wireHex(wireHeader(14))}, kind, most, 0, true)
		readStream("a length and half a signature", []wirePart{wireHex(wireHeader(14)), wireRepeat(7, 16)}, kind, most, 0, true)
		readStream("a length, a signature and no payload", []wirePart{wireHex(wireHeader(14)), wireRepeat(7, 32)}, kind, most, 0, true)
		readStream("a payload cut short", []wirePart{wireHex(wireHeader(14)), wireRepeat(7, 32), wireText("PEER_PI")}, kind, most, 0, true)
		readStream("a length one over the limit", []wirePart{wireHex(wireHeader(MaxPayloadFrameSize + 1)), wireRepeat(7, 40)}, kind, most, 0, true)
		readStream("the largest length there is", []wirePart{wireHex([]byte{0xff, 0xff, 0xff, 0xff}), wireRepeat(7, 40)}, kind, most, 0, true)
		readStream("a web browser", []wirePart{wireText("GET / HTTP/1.1\r\nHost: example\r\n\r\n")}, kind, most, 0, true)
		readStream("a web form", []wirePart{wireText("POST /submit HTTP/1.1\r\n\r\n")}, kind, most, 0, true)
		readStream("a secure connection", []wirePart{wireHex([]byte{0x16, 0x03, 0x01, 0x02, 0x00, 0x01, 0x00, 0x01, 0xfc, 0x03, 0x03})}, kind, most, 0, true)
		readStream("a remote shell", []wirePart{wireText("SSH-2.0-OpenSSH_9.6\r\n")}, kind, most, 0, true)
		readStream("a message of exactly the size that is not counted", join(large('b', frameCountedOverBytes), pingFrame), kind, most, 0, true)
		readStream("a message one byte over the size that is not counted", join(large('c', frameCountedOverBytes+1), pingFrame), kind, most, 0, true)
		readStream("a message of exactly the size a short answer may have", join(large('s', smallAnswerBytes), pingFrame), kind, most, 0, true)
		readStream("a message one byte over the size a short answer may have", join(large('t', smallAnswerBytes+1), pingFrame), kind, most, 0, true)
		readStream("a message of the largest size", join(large('d', MaxPayloadFrameSize), pingFrame), kind, most, 0, true)
		readStream("a large message cut short half-way", []wirePart{wireHex(wireHeader(4 * frameCountedOverBytes)), wireRepeat(7, 32), wireRepeat('h', 2*frameCountedOverBytes)}, kind, most, 0, true)
	}
	// A room that is too small, has something in it already, or fills up.
	readStream("a large message into a room of nought", join(large('n', 3*frameCountedOverBytes), pingFrame), "room", 0, 0, true)
	readStream("a large message one byte larger than the room", join(large('o', 3*frameCountedOverBytes), pingFrame), "room", 3*frameCountedOverBytes-1, 0, true)
	readStream("a large message that fits exactly", join(large('p', 3*frameCountedOverBytes), pingFrame), "room", 3*frameCountedOverBytes, 0, true)
	readStream("a large message into a room with seven bytes held", join(large('q', 3*frameCountedOverBytes), pingFrame), "room", 3*frameCountedOverBytes+6, 7, true)
	readStream("a large message cut short, with five bytes held before", []wirePart{wireHex(wireHeader(4 * frameCountedOverBytes)), wireRepeat(7, 32), wireRepeat('h', 2*frameCountedOverBytes)}, "room", 1<<20, 5, true)
	readStream("a large message of which nothing arrives", []wirePart{wireHex(wireHeader(4 * frameCountedOverBytes)), wireRepeat(7, 32)}, "room", 1<<20, 0, true)
	readStream("a large message that finds no room and ends before the rest of it", []wirePart{wireHex(wireHeader(4 * frameCountedOverBytes)), wireRepeat(7, 32), wireRepeat('h', 2*frameCountedOverBytes)}, "room", 0, 0, true)
	readStream("a large message that finds no room part-way and ends before the rest of it", []wirePart{wireHex(wireHeader(8 * frameCountedOverBytes)), wireRepeat(7, 32), wireRepeat('h', 5*frameCountedOverBytes)}, "room", 3*frameCountedOverBytes, 0, true)
	threeLarge := join(large('x', 40000), large('y', 40000), large('z', 40000), pingFrame)
	readStream("three large messages, each given back before the next", threeLarge, "room", 100000, 0, true)
	readStream("three large messages, none given back", threeLarge, "room", 100000, 0, false)
	readStream("a small message into a room of nought", pingFrame, "room", 0, 0, true)

	// --- What four bytes that are not a length look like ------------------
	type lookAnswer struct {
		Header    string `json:"header"` // in hex
		LooksLike string `json:"looks_like"`
	}
	var looks []lookAnswer
	for _, header := range []string{"GET ", "POST", "HEAD", "PUT ", "OPTI", "CONN", "get ", "DELE", "PATC", "SSH-", "SSH ", "ssh-", "SSX-", "SSh-", "SS\x00\x00", "XSH-", "\x16\x00\x03\x03", "\x16\x03\x01\x02", "\x16\x03\x03\x00", "\x16\x02\x01\x02", "\x17\x03\x03\x00", "\xff\xff\xff\xff", "\x00\x20\x00\x01", "CVN!"} {
		var four [4]byte
		copy(four[:], header)
		looks = append(looks, lookAnswer{Header: hex.EncodeToString(four[:]), LooksLike: frameTooLarge{header: four}.looksLike()})
	}

	// --- How a room is counted --------------------------------------------
	type roomStep struct {
		Do       string `json:"do"` // take, give, take_for, give_for
		Key      string `json:"key,omitempty"`
		Newcomer bool   `json:"newcomer,omitempty"`
		Bytes    int64  `json:"bytes"`
		// What came of it.
		Taken         bool             `json:"taken"`
		Held          int64            `json:"held"`
		NewcomersHeld int64            `json:"newcomers_held"`
		ByAddress     map[string]int64 `json:"by_address"`
	}
	type roomScript struct {
		Note          string     `json:"note"`
		Most          int64      `json:"most"`
		Share         int64      `json:"share"`
		NewcomersMost int64      `json:"newcomers_most"`
		Steps         []roomStep `json:"steps"`
	}
	var rooms []roomScript
	runRoom := func(note string, most, share, newcomersMost int64, steps []roomStep) {
		room := &frameRoom{most: most, share: share, newcomersMost: newcomersMost}
		for i := range steps {
			step := &steps[i]
			switch step.Do {
			case "take":
				step.Taken = room.take(step.Bytes)
			case "give":
				room.give(step.Bytes)
			case "take_for":
				step.Taken = room.takeFor(step.Key, step.Newcomer, step.Bytes)
			case "give_for":
				room.giveFor(step.Key, step.Newcomer, step.Bytes)
			default:
				t.Fatalf("%s: no such step as %q", note, step.Do)
			}
			step.Held, step.NewcomersHeld = room.held, room.newcomersHeld
			step.ByAddress = map[string]int64{}
			keys := make([]string, 0, len(room.byAddress))
			for key := range room.byAddress {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				step.ByAddress[key] = room.byAddress[key]
			}
		}
		rooms = append(rooms, roomScript{Note: note, Most: most, Share: share, NewcomersMost: newcomersMost, Steps: steps})
	}
	take := func(bytes int64) roomStep { return roomStep{Do: "take", Bytes: bytes} }
	give := func(bytes int64) roomStep { return roomStep{Do: "give", Bytes: bytes} }
	takeFor := func(key string, newcomer bool, bytes int64) roomStep {
		return roomStep{Do: "take_for", Key: key, Newcomer: newcomer, Bytes: bytes}
	}
	giveFor := func(key string, newcomer bool, bytes int64) roomStep {
		return roomStep{Do: "give_for", Key: key, Newcomer: newcomer, Bytes: bytes}
	}
	runRoom("a room as a whole", 100, 0, 0, []roomStep{
		take(60), take(40), take(1), give(30), take(31), take(30), give(1000), take(10), give(0), give(-5), take(-1), take(0), take(90), take(1),
	})
	runRoom("a room shared out among addresses", 1000, 300, 500, []roomStep{
		takeFor("a", true, 200), takeFor("a", true, 100), takeFor("a", true, 1), // an address's share
		takeFor("b", true, 200), takeFor("c", true, 1), // the newcomers' part is full
		takeFor("c", false, 300), takeFor("d", false, 200), takeFor("d", false, 1), // the room is full
		giveFor("a", true, 150), takeFor("c", true, 1), takeFor("e", true, 150), takeFor("e", true, 1),
		giveFor("a", true, 1000), // more than it holds
		giveFor("b", false, 200), // given back on the other count
		giveFor("c", false, 300), giveFor("d", false, 200), giveFor("e", true, 150), giveFor("c", true, 1),
		giveFor("nobody", true, 5), giveFor("b", true, 0), giveFor("b", true, -3),
		takeFor("f", true, -1), takeFor("f", true, 0), takeFor("f", false, 300), takeFor("f", false, 1),
	})
	runRoom("the room for strangers, as the program has it", strangersFrameRoom.most, strangersFrameRoom.share, strangersFrameRoom.newcomersMost, []roomStep{
		takeFor("203.0.113.1", true, MaxPayloadFrameSize), takeFor("203.0.113.1", true, 1),
		takeFor("203.0.113.2", true, MaxPayloadFrameSize), takeFor("203.0.113.3", true, MaxPayloadFrameSize), takeFor("203.0.113.4", true, MaxPayloadFrameSize),
		takeFor("203.0.113.5", true, 1), // the fifth newcomer finds the newcomers' half full
		takeFor("203.0.113.6", false, MaxPayloadFrameSize), takeFor("203.0.113.7", false, MaxPayloadFrameSize),
		takeFor("203.0.113.8", false, MaxPayloadFrameSize), takeFor("203.0.113.9", false, MaxPayloadFrameSize),
		takeFor("203.0.113.10", false, 1), // and now the room itself is full
		giveFor("203.0.113.1", true, MaxPayloadFrameSize), takeFor("203.0.113.5", true, MaxPayloadFrameSize),
	})
	// Counts are 64-bit numbers that wrap round. Nothing a node reads comes
	// near that, since it takes room 32 KiB at a time, but another program
	// that keeps the same counts must wrap the same way in every build.
	const most64 = int64(1<<63 - 1)
	runRoom("counts so large that they wrap round", 100, 50, 60, []roomStep{
		take(10), take(most64), give(most64),
		takeFor("a", true, 1), takeFor("a", true, most64), giveFor("a", true, most64), giveFor("a", true, 1),
	})
	runRoom("a room with no shares, used through the shared door", 100, 0, 0, []roomStep{
		takeFor("a", true, 60), takeFor("b", true, 40), takeFor("c", false, 1), giveFor("a", true, 60), takeFor("c", true, 60),
	})

	// --- The name the limits keep for an address --------------------------
	type keyAnswer struct {
		Host string `json:"host"`
		Key  string `json:"key"`
	}
	var keys []keyAnswer
	for _, host := range []string{
		"203.0.113.9", "::ffff:203.0.113.9", "0:0:0:0:0:ffff:203.0.113.9", "0:0:0:0:0:ffff:cb00:7109",
		"2001:db8:1:2:3:4:5:6", "2001:db8:1:2::", "2001:db8:1:2:ffff:ffff:ffff:ffff", "2001:DB8:1:2::9", "2001:db8:1:3::9",
		"::1", "::", "fe80::1", "fe80::1%eth0", "127.0.0.1", "0.0.0.0", "255.255.255.255",
		"seed1.covenantstandard.online", "localhost", "", " 203.0.113.9", "203.0.113.9 ", "203.0.113.09", "203.0.113", "1.2.3.4.5", "[::1]",
	} {
		keys = append(keys, keyAnswer{Host: host, Key: minerAddressKey(host)})
	}

	if strings.TrimSpace(Params.AuthKey) == "" {
		t.Fatal("the network has no message key")
	}
	writeAnswerFile(t, "wire.json",
		"A message between nodes: frames, signatures, what the reader makes of a stream, and how the room for large messages is counted.",
		map[string]any{
			"networks":     networks,
			"limits":       limits,
			"frames":       frames,
			"verified":     verified,
			"reads":        reads,
			"looks_like":   looks,
			"rooms":        rooms,
			"address_keys": keys,
		})
}
