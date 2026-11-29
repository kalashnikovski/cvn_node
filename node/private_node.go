package node

import (
	"fmt"
	"net"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// PRIVATE AND PUBLIC NODES
//
// A node that others can connect to has an address that others must know.
// That is the price of keeping a network together without its seeds, and
// somebody has to pay it. It need not be everybody. A miner at home receives
// blocks down a connection it opens itself (relay_uplink.go) and sends its
// own blocks up the same connection, so nobody ever needs to call it, and
// nobody needs its address.
//
// Until November 2026 every node was treated alike. Each asked its router to
// open the network's ports, and each node that said hello to a seed was put
// on the seed's list and handed to every node that asked, whether or not it
// could be reached. So the address of every miner at home was given to
// anyone who ran the program, or a few lines that speak like it.
//
// Now a node is one of two things, decided when it starts.
//
// A PRIVATE node, which a miner is unless told otherwise:
//   - does not ask its router to open any port;
//   - says, each time it says hello, that it is not to be passed on, and a
//     node of this version then keeps no note of it and names it to nobody;
//   - opens connections to the seeds and to nodes its owner named, and to no
//     other node, so that no stranger's node learns its address by being
//     connected to. If no seed has answered for a minute and a half it
//     connects to the public nodes it knows of as well, and says so on the
//     screen: staying on the network comes before staying unseen. (A miner
//     that is cut off waits two minutes before it mines alone, so it is
//     back in touch before it would.)
//
// A PUBLIC node, which a seed or a pool is unless told otherwise, and a miner
// started with --public:
//   - asks its router to open the ports, as every node used to;
//   - is passed on to others, but only once a node has called it back and had
//     an answer. An address that cannot be reached is of no use on a list.
//
// What a private node's address is still known to: the seeds it connects to,
// and whoever can watch its connection. A seed that runs an older version
// still lists it. None of this is a rule of the chain, and nodes of the two
// versions work together.

const (
	// peerPingText is what a node says to another to be told of others.
	peerPingText = "PEER_PING:DISCOVERY_REQUEST"
	// peerPingPrivateMark follows it when the sender is not to be passed on.
	// A node of an older version reads the whole as an ordinary hello.
	peerPingPrivateMark = ":PRIVATE"
	// peerListPrivateMark is the first entry of the list a private node
	// answers with, for the case that it was called: it says the same. It is
	// not an address, and a node of an older version passes it over.
	peerListPrivateMark = "do-not-list"

	// A node that answered a call is passed on for this long before it must
	// answer another.
	peerProofLasts = 30 * time.Minute
	// An address is called back to see whether it answers at most this often.
	peerCallBackEvery = 10 * time.Minute
	// How many such calls may be under way at once.
	peerCallBacksAtOnce = 8
	// A private node connects to other public nodes once no seed has
	// answered for this long.
	privateFallbackAfter = 90 * time.Second
)

// nodePrivate is 1 on a private node. It is set once, when the program
// starts (see Run); in the wallets and the tools it stays 0 and changes
// nothing.
var nodePrivate int32

func nodeIsPrivate() bool { return atomic.LoadInt32(&nodePrivate) == 1 }

func setNodePrivate(private bool) {
	value := int32(0)
	if private {
		value = 1
	}
	atomic.StoreInt32(&nodePrivate, value)
	atomic.StoreInt64(&lastSeedAnswer, time.Now().Unix())
}

// privacyRequested decides whether this node is private. A node that serves
// the network (a seed, a pool) is public unless started with --private; any
// other is private unless started with --public.
func privacyRequested(args []string, servesTheNetwork bool) (bool, error) {
	public, private := hasArgument(args, "--public"), hasArgument(args, "--private")
	if public && private {
		return false, fmt.Errorf("--public and --private were both given. Give one of the two")
	}
	if public {
		return false, nil
	}
	return private || !servesTheNetwork, nil
}

// privacyLine says on the screen which of the two this node is.
func privacyLine() string {
	if nodeIsPrivate() {
		return "🔒 [PRIVATE] This node is private. It does not ask the router to open ports, asks other nodes not to pass its address on, and connects to the seeds only. To let other nodes connect to it and help the network, start it with --public (on Windows: LaunchMinerPublic.bat)."
	}
	return "🌍 [PUBLIC] This node is public. Other nodes may connect to it and are told its address. To keep its address to the seeds, start it with --private."
}

// peerPing is this node's hello.
func peerPing() string {
	if nodeIsPrivate() {
		return peerPingText + peerPingPrivateMark
	}
	return peerPingText
}

// pingAsksNotToBeListed reports whether a hello carries the private mark.
func pingAsksNotToBeListed(message string) bool {
	return strings.HasSuffix(strings.TrimSpace(message), peerPingPrivateMark)
}

// listAsksNotToBeListed reports whether a peer list is a private node's.
func listAsksNotToBeListed(listed []string) bool {
	return len(listed) > 0 && strings.TrimSpace(listed[0]) == peerListPrivateMark
}

// peerProofs is what this node knows of which nodes accept connections.
var peerProofs = struct {
	sync.Mutex
	answered map[string]time.Time // address -> when it last answered a call from this node
	called   map[string]time.Time // address -> when it was last called back to see
}{answered: map[string]time.Time{}, called: map[string]time.Time{}}

var peerCallBackPlaces = make(chan struct{}, peerCallBacksAtOnce)

// notePeerAnswered records that a node answered a call from this node and
// did not ask to be left off the list: it accepts connections.
func notePeerAnswered(address string) {
	peerProofs.Lock()
	defer peerProofs.Unlock()
	if _, known := peerProofs.answered[address]; !known && len(peerProofs.answered) >= 2*MaxPeerMapCapacity {
		dropOldestLocked(peerProofs.answered)
	}
	peerProofs.answered[address] = time.Now()
}

// forgetPeerAnswered drops what was known of a node that now asks not to be
// passed on.
func forgetPeerAnswered(address string) {
	peerProofs.Lock()
	delete(peerProofs.answered, address)
	peerProofs.Unlock()
}

// peerHasAnswered reports whether a node answered a call recently enough to
// be passed on.
func peerHasAnswered(address string) bool {
	peerProofs.Lock()
	defer peerProofs.Unlock()
	at, known := peerProofs.answered[address]
	return known && time.Since(at) <= peerProofLasts
}

func dropOldestLocked(table map[string]time.Time) {
	oldest, oldestAt := "", time.Now()
	for address, at := range table {
		if at.Before(oldestAt) {
			oldest, oldestAt = address, at
		}
	}
	delete(table, oldest)
}

// peersToPassOn is the list this node gives a node that asks for others: the
// seeds, and the nodes it has heard from lately that have answered a call. A
// private node keeps no such list; it gives the seeds, under the mark that
// says it is not to be passed on itself.
func peersToPassOn() []string {
	seeds := seedGossipAddresses()
	if nodeIsPrivate() {
		return append([]string{peerListPrivateMark}, seeds...)
	}
	listed := make(map[string]bool, len(seeds))
	for _, seed := range seeds {
		listed[seed] = true
	}
	PeerMapMutex.RLock()
	heardFrom := make([]string, 0, len(ActivePeerMap))
	for address := range ActivePeerMap {
		heardFrom = append(heardFrom, address)
	}
	PeerMapMutex.RUnlock()
	var others []string
	for _, address := range heardFrom {
		if !listed[address] && peerHasAnswered(address) {
			listed[address] = true
			others = append(others, address)
		}
	}
	// In a fixed order, so that the list does not depend on the order a map
	// happens to be read in.
	sort.Strings(others)
	if len(others) > MaxPeerMapCapacity {
		others = others[:MaxPeerMapCapacity]
	}
	return append(seeds, others...)
}

// considerCallingBack calls a node that said hello, once in a while, to see
// whether it accepts connections. Only a node that does is passed on. The
// address is the one the hello really came from, at the network's port, so a
// stranger can have this node call nobody but the stranger.
func considerCallingBack(address string) {
	if nodeIsPrivate() {
		return // a private node passes nobody on, so it has nothing to find out
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil || isSeedHost(host) || isOwnGossipAddress(address) {
		return
	}
	// A program on this same machine is not a node to pass on to the world.
	// (A node given one loopback address to live at is one of several on a
	// machine, as in the tests with real nodes, and there they are called.)
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() && Params.ListenHost == "" {
		return
	}
	peerProofs.Lock()
	if at, called := peerProofs.called[address]; called && time.Since(at) < peerCallBackEvery {
		peerProofs.Unlock()
		return
	}
	if at, answered := peerProofs.answered[address]; answered && time.Since(at) < peerCallBackEvery {
		peerProofs.Unlock()
		return
	}
	select {
	case peerCallBackPlaces <- struct{}{}:
	default:
		peerProofs.Unlock()
		return // enough calls are under way; its next hello will do
	}
	if _, known := peerProofs.called[address]; !known && len(peerProofs.called) >= 2*MaxPeerMapCapacity {
		dropOldestLocked(peerProofs.called)
	}
	peerProofs.called[address] = time.Now()
	peerProofs.Unlock()
	inBackground(func() {
		defer func() { <-peerCallBackPlaces }()
		callPeerBack(address)
	})
}

// callPeerBack makes the call. Tests put something else here.
var callPeerBack = func(address string) { askPeer(address) }

// nodeAsksItsRouter reports whether this node asks its router to open the
// network's ports. A private node does not: it is not to be reached.
func nodeAsksItsRouter() bool { return !nodeIsPrivate() }

// lastSeedAnswer is when a seed, or a node the owner named, last answered
// this node (Unix seconds). A private node goes by it.
var lastSeedAnswer int64

// noteAnswerFrom records an answer from a node this one called.
func noteAnswerFrom(address string) {
	if isTrustedAddress(address) {
		atomic.StoreInt64(&lastSeedAnswer, time.Now().Unix())
	}
}

// seedsHaveGoneQuiet reports whether no seed has answered for so long that a
// private node may connect to other nodes as well.
func seedsHaveGoneQuiet() bool {
	return time.Since(time.Unix(atomic.LoadInt64(&lastSeedAnswer), 0)) > privateFallbackAfter
}

// isTrustedAddress reports whether an address (host and port, or a URL) is a
// seed's or one this node's owner named: with --connect, in miner_config.json,
// or among the network's own extra download addresses.
func isTrustedAddress(address string) bool {
	host := hostOfAddress(address)
	if host == "" {
		return false
	}
	if isSeedHost(host) {
		return true
	}
	named := append(append([]string{}, loadStaticMeshSeeds()...), operatorSyncSources...)
	named = append(named, Params.ExtraSyncURLs...)
	for _, other := range named {
		if hostOfAddress(other) == host {
			return true
		}
	}
	return false
}

// hostOfAddress takes the host out of "host:port", a URL, or a bare host.
func hostOfAddress(address string) string {
	address = strings.TrimSpace(address)
	if strings.Contains(address, "://") {
		if parsed, err := url.Parse(address); err == nil {
			return parsed.Hostname()
		}
		return ""
	}
	if host, _, err := net.SplitHostPort(address); err == nil {
		return host
	}
	return address
}

// mayCall reports whether this node may open a connection to an address. A
// public node may call anyone. A private node calls the seeds and the nodes
// its owner named; a node it calls learns its address, so it calls no other,
// unless the seeds have gone quiet. On a network with no seeds there is
// nobody else to call, and it calls whom it knows.
func mayCall(address string) bool {
	if !nodeIsPrivate() || len(Params.SeedHosts) == 0 {
		return true
	}
	return isTrustedAddress(address) || seedsHaveGoneQuiet()
}

// onlyThoseThisNodeMayCall leaves out the addresses a private node does not
// connect to.
func onlyThoseThisNodeMayCall(addresses []string) []string {
	var kept []string
	for _, address := range addresses {
		if mayCall(address) {
			kept = append(kept, address)
		}
	}
	return kept
}

// errPrivateNodeDoesNotCall is why a private node did not open a connection.
var errPrivateNodeDoesNotCall = fmt.Errorf("this node is private and connects to the seeds only")

// runPrivacyWatch says on the screen when a private node begins to connect to
// other nodes because the seeds have gone quiet, and when it stops.
func runPrivacyWatch() {
	widened := false
	for {
		time.Sleep(20 * time.Second)
		if !nodeIsPrivate() || len(Params.SeedHosts) == 0 {
			continue
		}
		quiet := seedsHaveGoneQuiet()
		switch {
		case quiet && !widened:
			widened = true
			announceNetworkStatus("🔓 [PRIVATE] No seed has answered for a minute and a half. Until one does, this node also connects to the other public nodes it knows of, and those see its address.")
		case !quiet && widened:
			widened = false
			announceNetworkStatus("🔒 [PRIVATE] A seed answers again. This node connects to the seeds only.")
		}
	}
}
