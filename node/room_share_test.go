package node

import (
	"net"
	"strings"
	"testing"
	"time"
)

// The strangers' room for large messages is shared out (roomShare, in
// gossip_mesh.go): one address holds at most one largest message's worth, and
// half of the room is kept for addresses that have delivered blocks.

// aStrangersRoom makes a room the way the program makes the strangers' room,
// so that a test never touches the real one.
func aStrangersRoom() *frameRoom {
	return &frameRoom{most: 16 << 20, share: strangerShareBytes, newcomersMost: newcomersRoomBytes}
}

// takeInPieces takes `total` bytes the way a connection does, a piece at a
// time, and reports whether every piece was taken.
func takeInPieces(share *roomShare, total int64) bool {
	for taken := int64(0); taken < total; {
		piece := int64(frameReadPieceBytes)
		if total-taken < piece {
			piece = total - taken
		}
		if !share.take(piece) {
			return false
		}
		taken += piece
	}
	return true
}

// theRoomHolds reads what a room holds, under its lock.
func theRoomHolds(room *frameRoom) (held, newcomersHeld int64, addresses int) {
	room.Lock()
	defer room.Unlock()
	return room.held, room.newcomersHeld, len(room.byAddress)
}

// An address with many connections gets no more of the room than one
// connection would. Otherwise one address could fill the room alone.
func TestOneAddressHoldsAtMostOneLargestMessageOfTheStrangersRoom(t *testing.T) {
	const key, other = "198.51.100.40", "198.51.100.41"
	standingOf(t, key, other)
	room := aStrangersRoom()
	first := &roomShare{room: room, key: key}
	second := &roomShare{room: room, key: key}
	elsewhere := &roomShare{room: room, key: other}

	if !takeInPieces(first, strangerShareBytes) {
		t.Fatal("the first connection could not take the largest message's worth of room")
	}
	if second.take(1) {
		t.Error("a second connection of the same address took a byte after the first held a full share; want it refused")
	}
	if !elsewhere.take(1) {
		t.Error("a connection of another address was refused a byte; want it given, since the room is not full")
	}
	elsewhere.give(1)

	first.give(first.held)
	if !second.take(1) {
		t.Error("the second connection was refused a byte after the first gave its room back; want it given")
	}
	second.give(second.held)
	if held, _, addresses := theRoomHolds(room); held != 0 || addresses != 0 {
		t.Errorf("after everything was given back the room holds %d bytes for %d addresses; want none", held, addresses)
	}
}

// Addresses with no good record may hold half the room between them. The
// other half is for those that have delivered blocks, so that whoever fills
// the first half with messages that lead nowhere cannot stop a large block
// from a node that has delivered before.
func TestHalfTheStrangersRoomIsKeptForAddressesThatHaveDeliveredBlocks(t *testing.T) {
	newcomers := []string{"198.51.100.50", "198.51.100.51", "198.51.100.52", "198.51.100.53", "198.51.100.54"}
	known := []string{"198.51.100.60", "198.51.100.61", "198.51.100.62", "198.51.100.63", "198.51.100.64"}
	standingOf(t, append(append([]string{}, newcomers...), known...)...)
	for _, address := range known {
		noteGoodBlockFrom(address)
	}
	room := aStrangersRoom()
	var holders []*roomShare
	hold := func(address string) *roomShare {
		share := &roomShare{room: room, key: address}
		holders = append(holders, share)
		return share
	}

	for _, address := range newcomers[:4] {
		if !takeInPieces(hold(address), strangerShareBytes) {
			t.Fatalf("%s, with no record, could not take a full share while the first half of the room was not full", address)
		}
	}
	if hold(newcomers[4]).take(1) {
		t.Error("a fifth address with no record took a byte; want it refused, since its half of the room is full")
	}
	for i, address := range known[:4] {
		if !takeInPieces(hold(address), strangerShareBytes) {
			t.Fatalf("known address number %d could not take a full share; want the other half of the room kept for it", i+1)
		}
	}
	if hold(known[4]).take(1) {
		t.Error("a fifth address with a good record took a byte when the whole room was full; want it refused")
	}
	if hold(newcomers[4]).take(1) {
		t.Error("an address with no record took a byte when the whole room was full; want it refused")
	}

	for _, holder := range holders {
		holder.give(holder.held)
	}
	room.Lock()
	held, newcomersHeld, addresses := room.held, room.newcomersHeld, len(room.byAddress)
	room.Unlock()
	if held != 0 || newcomersHeld != 0 || addresses != 0 {
		t.Errorf("after everything was given back the room holds %d bytes, %d of newcomers, for %d addresses; want none", held, newcomersHeld, addresses)
	}
}

// A message is counted on the footing it began on. If its address earns a
// good record while the message is being read, what is given back is taken
// off the same count it was put on, and nothing is left over or below nought.
func TestRoomIsGivenBackOnTheCountItWasTakenOn(t *testing.T) {
	const key = "198.51.100.70"
	standingOf(t, key)
	room := aStrangersRoom()
	share := &roomShare{room: room, key: key}

	if !share.take(1000) {
		t.Fatal("set-up: a share of 1000 bytes was refused")
	}
	if _, newcomersHeld, _ := theRoomHolds(room); newcomersHeld != 1000 {
		t.Fatalf("an address with no record took 1000 bytes and the newcomers hold %d; want 1000", newcomersHeld)
	}
	noteGoodBlockFrom(key)
	share.give(1000)

	if held, newcomersHeld, addresses := theRoomHolds(room); held != 0 || newcomersHeld != 0 || addresses != 0 {
		t.Errorf("after giving back, the room holds %d bytes, %d of newcomers, for %d addresses; want none", held, newcomersHeld, addresses)
	}
	// The next message begins on its own footing: the address now has a record.
	if !share.take(10) {
		t.Fatal("a share of 10 bytes was refused")
	}
	if _, newcomersHeld, _ := theRoomHolds(room); newcomersHeld != 0 {
		t.Errorf("a message from an address with a good record counted %d bytes against newcomers; want 0", newcomersHeld)
	}
	share.give(10)
	if held, newcomersHeld, _ := theRoomHolds(room); held != 0 || newcomersHeld != 0 {
		t.Errorf("after giving back, the room holds %d bytes and the newcomers %d; want 0 and 0", held, newcomersHeld)
	}
}

// A message that finds no room is taken off the connection and not kept. The
// connection is still good, and the message after it is read in the usual way.
func TestALargeMessageOverItsAddressShareIsNotKeptAndTheNextMessageIsStillRead(t *testing.T) {
	const key = "198.51.100.80"
	standingOf(t, key)
	room := aStrangersRoom()
	holder := &roomShare{room: room, key: key}
	reader := &roomShare{room: room, key: key}
	if !holder.take(strangerShareBytes) {
		t.Fatal("set-up: the first connection could not take its share")
	}
	t.Cleanup(func() { holder.give(holder.held) })

	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	large := strings.Repeat("d", 300<<10)
	sendFramesOn(client, false, large, "PEER_PING:next")
	_ = server.SetReadDeadline(time.Now().Add(10 * time.Second))

	payload, _, taken, err := readFrameWithin(server, reader)
	if err != errNoRoomForFrame || payload != nil || taken != 0 {
		t.Fatalf("a large message over its address's share gave %d bytes, held %d, error %v; want errNoRoomForFrame and nothing held", len(payload), taken, err)
	}
	payload, signature, _, err := readFrameWithin(server, reader)
	if err != nil || string(payload) != "PEER_PING:next" || !VerifyPayloadHMAC(payload, signature) {
		t.Fatalf("the message after the refused one gave %q and %v; want it read whole and signed", payload, err)
	}
	if held, _, _ := theRoomHolds(room); held != strangerShareBytes {
		t.Errorf("the room holds %d bytes; want only the %d the first connection holds", held, int64(strangerShareBytes))
	}
}

// A seed has a room of its own. Anyone else draws on the strangers' room, by
// the name the limits on an address go by: an IPv4 address itself, and the
// first 64 bits of an IPv6 address.
func TestASeedDrawsOnTheSeedsRoomAndAStrangerOnItsOwnShare(t *testing.T) {
	saved := Params.SeedHosts
	Params.SeedHosts = []string{"203.0.113.5"}
	t.Cleanup(func() { Params.SeedHosts = saved })

	if got := roomShareFor("203.0.113.5"); got != roomTaker(seedsFrameRoom) {
		t.Errorf("a seed draws on %T %v; want the seeds' room", got, got)
	}
	got, isShare := roomShareFor("198.51.100.7").(*roomShare)
	if !isShare {
		t.Fatal("a stranger draws on something that is not a share of the strangers' room")
	}
	if got.room != strangersFrameRoom || got.key != limitKey("198.51.100.7") {
		t.Errorf("a stranger's share is of room %p with key %q; want the strangers' room and key %q", got.room, got.key, limitKey("198.51.100.7"))
	}
	v6, isShare := roomShareFor("2001:db8:1:2:3:4:5:6").(*roomShare)
	if !isShare {
		t.Fatal("an IPv6 stranger draws on something that is not a share of the strangers' room")
	}
	if !strings.HasSuffix(v6.key, "/64") || v6.key != "2001:db8:1:2::/64" {
		t.Errorf("an IPv6 stranger's key is %q; want its first 64 bits, 2001:db8:1:2::/64", v6.key)
	}
}
