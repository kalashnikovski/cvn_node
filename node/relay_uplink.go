package node

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// OUTBOUND RELAY
//
// A node behind a home router can open connections out, but nobody can connect
// in to it unless ports are forwarded. Blocks used to be delivered only by
// dialing each peer, so such a node never heard about new blocks in time and
// kept mining on a stale tip.
//
// Every node now keeps one long-lived connection open to each seed and public
// peer it knows (an "uplink") and asks the far end to push new blocks and
// transactions back down it. Because the firewalled node opened the connection
// itself, the router lets the replies through. No port forwarding is needed to
// receive blocks. A node that IS reachable still gets dialed by peers running
// older code, and serves these pushes to others.
//
// Peers running older code ignore RELAY_SUBSCRIBE; the uplink then simply acts
// as the usual keep-alive ping.
//
// The same connection is used the other way too: a node sends its own blocks
// and transfers up its uplinks, in place of opening a new connection to the
// far end for each one. What is sent, and when a block is announced in place
// of being sent, is in block_relay.go.

const (
	relayMaxUplinks        = 8
	relayPingInterval      = 15 * time.Second
	relayReadTimeout       = 45 * time.Second
	relayRetryAfterFailure = 2 * time.Minute
	// relayRetryASeed is the same wait for a seed, or a node this node's
	// owner named. Such a node is known to accept connections, so one that
	// could not be reached is down for the moment, or this node's own line
	// is. It used to be left alone for the two minutes too. A miner whose
	// line had been down for a while then sat out the rest of them after
	// the line came back, with no connection to any seed, and what it had
	// mined alone reached the seeds that much later (seen on the
	// development network, 30 November 2026).
	relayRetryASeed     = 20 * time.Second
	relayMaxSubscribers = 256
)

// localNodeInstanceID is random per process. It lets a node notice that an
// address it dialed is in fact itself (its own public IP).
var localNodeInstanceID = newNodeInstanceID()

// relayFeedAnnounced is 1 once the dashboard has been told that a live block
// feed is open.
var relayFeedAnnounced int32

func newNodeInstanceID() string {
	raw := make([]byte, 12)
	if _, err := rand.Read(raw); err != nil {
		return fmt.Sprintf("node-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(raw)
}

// ---------------------------------------------------------------------------
// Serving side: peers that asked us to push to them.
// ---------------------------------------------------------------------------

var (
	relaySubscribers      = make(map[net.Conn]string) // connection -> remote IP
	relaySubscribersMutex sync.RWMutex
)

func registerRelaySubscriber(conn net.Conn, remoteIP string) {
	relaySubscribersMutex.Lock()
	_, already := relaySubscribers[conn]
	if already || len(relaySubscribers) < relayMaxSubscribers {
		relaySubscribers[conn] = remoteIP
	}
	relaySubscribersMutex.Unlock()
	if !already {
		log.Printf("📡 [RELAY] %s subscribed to live block pushes.\n", remoteIP)
	}
}

func unregisterRelaySubscriber(conn net.Conn) {
	relaySubscribersMutex.Lock()
	delete(relaySubscribers, conn)
	relaySubscribersMutex.Unlock()
}

// ---------------------------------------------------------------------------
// Dialing side: our own uplinks.
// ---------------------------------------------------------------------------

type relayUplinkState struct {
	live bool // far end confirmed it will push to us
}

var (
	relayUplinks       = make(map[string]*relayUplinkState)
	relayRetryNotUntil = make(map[string]time.Time)
	relaySelfAddresses = make(map[string]bool)
	relayCandidates    = make(map[string]time.Time) // public peers learned from peer lists
	relayUplinkMutex   sync.Mutex
)

// relayRetryWait is how long a node that could not be called is left alone.
func relayRetryWait(address string) time.Duration {
	if isTrustedAddress(address) {
		return relayRetryASeed
	}
	return relayRetryAfterFailure
}

// RelayUplinkLiveCount is how many peers are currently pushing blocks to us.
func RelayUplinkLiveCount() int {
	relayUplinkMutex.Lock()
	defer relayUplinkMutex.Unlock()
	count := 0
	for _, uplink := range relayUplinks {
		if uplink.live {
			count++
		}
	}
	return count
}

func runRelayUplinkManager() {
	for {
		wanted := seedsAndCachedPeers()
		PeerMapMutex.RLock()
		for address := range ActivePeerMap {
			wanted = append(wanted, address)
		}
		PeerMapMutex.RUnlock()

		relayUplinkMutex.Lock()
		for address, learnedAt := range relayCandidates {
			if time.Since(learnedAt) > 10*time.Minute {
				delete(relayCandidates, address)
				continue
			}
			wanted = append(wanted, address)
		}
		for _, address := range wanted {
			address = strings.TrimSpace(address)
			if address == "" || relaySelfAddresses[address] || relayUplinks[address] != nil {
				continue
			}
			// A private node opens connections to the seeds only (see
			// private_node.go). A node it may not call is passed over here,
			// and not noted as one that failed, so that it is called at once
			// should the seeds go quiet.
			if !mayCall(address) {
				continue
			}
			if time.Now().Before(relayRetryNotUntil[address]) {
				continue
			}
			// Nor a node that is shut out for what it sent (see
			// peer_standing.go).
			if host, _, err := net.SplitHostPort(address); err == nil && peerIsBanned(host) {
				continue
			}
			if len(relayUplinks) >= relayMaxUplinks {
				break
			}
			relayUplinks[address] = &relayUplinkState{}
			go runRelayUplink(address, localNodeInstanceID)
		}
		relayUplinkMutex.Unlock()

		time.Sleep(10 * time.Second)
	}
}

// runRelayUplink holds one uplink open until it breaks. announcedID is the
// instance ID sent to the far end (always localNodeInstanceID outside tests).
func runRelayUplink(address string, announcedID string) {
	wasLive := false
	everConnected := false
	defer func() {
		// Worked out before the lock is taken: it may read the list of
		// nodes this node's owner named.
		wait := relayRetryWait(address)
		relayUplinkMutex.Lock()
		delete(relayUplinks, address)
		if !everConnected {
			// Unreachable (most likely a firewalled peer): do not hammer it.
			relayRetryNotUntil[address] = time.Now().Add(wait)
		}
		relayUplinkMutex.Unlock()
		if wasLive {
			log.Printf("🔌 [RELAY] Live block feed from %s closed; reconnecting.\n", address)
		}
	}()

	conn, err := dialPeer(address, 3*time.Second)
	if err != nil {
		return
	}
	defer conn.Close()

	// This connection also carries this node's own blocks and transfers to
	// the far end (see block_relay.go).
	farHost, _, _ := net.SplitHostPort(address)
	registerUplinkConnection(conn, farHost)
	defer forgetRelayConnection(conn)

	writeFrame(conn, "RELAY_SUBSCRIBE:"+announcedID)
	// A far end running an older version does not know this line and lets
	// it pass; it is then sent whole blocks, as before.
	writeFrame(conn, "RELAY_FEATURES:"+relayFeaturesSaid)
	writeFrame(conn, peerPing())

	stopPinging := make(chan struct{})
	defer close(stopPinging)
	go func() {
		ticker := time.NewTicker(relayPingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stopPinging:
				return
			case <-ticker.C:
				if !mayCall(address) {
					// A private node opened this connection while the seeds
					// were quiet. They answer again, so it is closed. It used
					// to stay open for good, and the node at the other end
					// went on seeing this node's address and every block it
					// found (outside review, round 12).
					conn.Close()
					return
				}
				writeFrame(conn, peerPing())
			}
		}
	}()

	// What arrives on a connection this node opened is held to the same
	// allowance as what arrives on one opened to it. It was held to none:
	// a stranger had only to say hello, wait to be called, and could then
	// send announcements as fast as the line carried them, each one a read
	// of the database, an entry in a table and a line in the log.
	who := limitKey(farHost)
	rateLimiter := GetIPRateLimiter(who)
	transferLimiter := GetIPRateLimiter("transfers|" + who)

	// And to the same room for large messages (see frameRoom), counted
	// against the same address as the connections it opened to this node.
	room := roomShareFor(farHost)
	var held int64
	defer func() { room.give(held) }()

	for {
		room.give(held)
		held = 0
		_ = conn.SetReadDeadline(time.Now().Add(relayReadTimeout))
		payload, signature, taken, err := readFrameWithin(conn, room)
		held = taken
		if err == errNoRoomForFrame {
			noteFrameWithoutRoom(farHost)
			continue
		}
		if err != nil || !VerifyPayloadHMAC(payload, signature) {
			return
		}
		// Only now has the far end shown that it is a node of this network.
		// A far end that took the call and said nothing used to count as
		// one that had connected, and was called again every ten seconds
		// for good, holding one of this node's eight connections (outside
		// review, round 13, finding 10).
		everConnected = true
		// A node that has been shut out since this connection was opened is
		// heard no further on it, and is not called again while that lasts
		// (see runRelayUplinkManager).
		if peerIsBanned(farHost) {
			return
		}
		msg := strings.TrimSpace(string(payload))
		if strings.HasPrefix(msg, "TX_BROADCAST:") {
			if !transferLimiter.Allow() {
				continue
			}
		} else if !rateLimiter.Allow() {
			continue
		}

		switch {
		case strings.HasPrefix(msg, "RELAY_FEATURES:"):
			if strings.Contains(msg, relayFeatureAnnounce) && noteConnectionAnnounces(conn) {
				// The far end is told which block this node has on top. If it
				// does not hold that block it asks for it, and so learns that
				// this node is ahead of it or on another branch. A seed that
				// was restarted used to learn nothing of the blocks a private
				// miner found while it was away, until the miner found
				// another (outside review, round 12).
				announceTipDown(conn)
			}

		case strings.HasPrefix(msg, "CHAIN_ASK:"):
			// A question about this node's chain (see chain_ask.go). It is
			// answered here and nowhere else: this node opened this
			// connection. For a private node the node asking is a seed, or
			// one its owner named; for a public node it is any node it
			// called, which is why the answers are paced and few at once.
			answerChainQuestion(conn, strings.TrimPrefix(msg, "CHAIN_ASK:"))

		case strings.HasPrefix(msg, "BLOCK_ANNOUNCE:"):
			handleBlockAnnouncement(conn, who, strings.TrimPrefix(msg, "BLOCK_ANNOUNCE:"))

		case strings.HasPrefix(msg, "BLOCK_REQUEST:"):
			handleBlockRequest(conn, strings.TrimPrefix(msg, "BLOCK_REQUEST:"))

		case strings.HasPrefix(msg, "RELAY_ACK:"):
			if strings.TrimSpace(strings.TrimPrefix(msg, "RELAY_ACK:")) == announcedID {
				// We dialed our own public address.
				relayUplinkMutex.Lock()
				relaySelfAddresses[address] = true
				relayUplinkMutex.Unlock()
				forgetCachedPeer(address)
				return
			}
			noteRelayIdentity(conn, strings.TrimSpace(strings.TrimPrefix(msg, "RELAY_ACK:")))
			noteAnswerFrom(address)
			if !wasLive {
				wasLive = true
				relayUplinkMutex.Lock()
				if uplink := relayUplinks[address]; uplink != nil {
					uplink.live = true
				}
				relayUplinkMutex.Unlock()
				// The first feed is news; the hundredth is not.
				if atomic.CompareAndSwapInt32(&relayFeedAnnounced, 0, 1) {
					announceNetworkStatus(fmt.Sprintf("📡 [RELAY] Live block feed open through %s (no port forwarding needed to receive blocks).", address))
				} else {
					noteNetworkEvent(fmt.Sprintf("📡 [RELAY] Live block feed open through %s.", address))
				}
			}

		case strings.HasPrefix(msg, "PEER_LIST:"):
			// The far end answered our ping with a signed list: it is alive.
			noteHeardFrom(address)
			noteAnswerFrom(address)
			listed, err := decodePeerList([]byte(strings.TrimPrefix(msg, "PEER_LIST:")))
			if err == nil && listAsksNotToBeListed(listed) {
				// A private node that happened to be within reach. It is not
				// remembered for another day and not passed on to others.
				forgetPeerAnswered(address)
				forgetCachedPeer(address)
			} else {
				rememberReachablePeer(address)
				if err == nil {
					// It answered a call: it accepts connections.
					notePeerAnswered(address)
				}
			}
			if err == nil {
				relayUplinkMutex.Lock()
				for _, entry := range listed {
					// Only an address at the network's own port, written one
					// way (see listedPeerAddress).
					peer, wellFormed := listedPeerAddress(entry)
					if !wellFormed || strings.HasPrefix(peer, "127.0.0.1") || len(relayCandidates) >= MaxPeerMapCapacity {
						continue
					}
					relayCandidates[peer] = time.Now()
				}
				relayUplinkMutex.Unlock()
			}

		case strings.HasPrefix(msg, "BLOCK_BROADCAST:"):
			var incomingBlock Block
			if decodeBlockFromPeer([]byte(strings.TrimPrefix(msg, "BLOCK_BROADCAST:")), &incomingBlock) != nil {
				continue
			}
			if !VerifyIncomingWireBlock(incomingBlock) {
				// Malformed, as judged by a check every node applies alike:
				// it counts against the sender, as on an inbound connection.
				if IsHeartbeatHeight(incomingBlock.Index) {
					if host, _, err := net.SplitHostPort(address); err == nil {
						flagMalformedIP(host)
					}
				}
				continue
			}
			if blockCarriesBadWork(incomingBlock) {
				// Drop this feed and do not open it again while the ban lasts.
				if host, _, err := net.SplitHostPort(address); err == nil {
					banPeer(host, "sent a block with invalid proof of work")
				}
				relayUplinkMutex.Lock()
				relayRetryNotUntil[address] = time.Now().Add(peerBanDuration)
				relayUplinkMutex.Unlock()
				return
			}
			askForMissingParent(conn, who, incomingBlock)
			go processWireBlockFrom(incomingBlock, who)

		case strings.HasPrefix(msg, "TX_BROADCAST:"):
			var incomingTx Transaction
			if decodeTransferFromPeer([]byte(strings.TrimPrefix(msg, "TX_BROADCAST:")), &incomingTx) != nil {
				continue
			}
			queueIncomingTransfer(incomingTx, who)
		}
	}
}
