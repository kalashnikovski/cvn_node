//go:build multinode

package node

import (
	"encoding/json"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A PRIVATE MINER BETWEEN REAL NODES
//
// Two seeds, a public node that is not a seed, and a miner started the way a
// miner is started: with nothing said, which makes it private. The public
// node does not mine here, so that when the seeds are stopped only one node
// is making blocks and nothing has to be put back together afterwards.
//
// What must be true:
//
//   - The miner's blocks reach every node, though it is named by nobody: not
//     by a seed, not by the public node, to whoever asks.
//   - The public node is passed on by the seeds, once one has called it back.
//     A stranger that only says hello and accepts no connection is not.
//   - The miner opens connections to the seeds and not to the public node.
//   - When both seeds stop, the miner says so, turns to the public node, and
//     the public node comes to hold the miner's chain, which it can only have
//     had down the connection the miner opened to it.
//   - When the seeds come back the miner says that too, and every node ends
//     on one chain.
func TestMultiNodeAPrivateMinerIsNamedByNobody(t *testing.T) {
	c := newLocalCluster(t)
	_, _, address := newTestWallet(t)
	seedA := c.seed("seed-a", 1, []int{1, 2}).startNode()
	seedB := c.seed("seed-b", 2, []int{1, 2}).startNode()
	public := c.node("public-node", 12, []int{1, 2}, "--no-mining").startNode()
	miner := c.miner("private-miner", 11, []int{1, 2}, address).startNode()
	everyone := []*localNode{seedA, seedB, public, miner}
	c.waitForAgreement(2*time.Minute, 5, everyone...)

	// Whom a node names, to a stranger that asks as any node would.
	stranger := c.host(98)
	listOf := func(n *localNode) []string {
		dialer := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(stranger)}, Timeout: 3 * time.Second}
		conn, err := dialer.Dial("tcp", net.JoinHostPort(n.host, strconv.Itoa(Params.GossipPort)))
		if err != nil {
			return nil
		}
		defer conn.Close()
		writeFrame(conn, "PEER_PING:DISCOVERY_REQUEST")
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		answer, signature, err := readFrame(conn)
		if err != nil || !VerifyPayloadHMAC(answer, signature) || !strings.HasPrefix(string(answer), "PEER_LIST:") {
			return nil
		}
		var listed []string
		_ = json.Unmarshal([]byte(strings.TrimPrefix(string(answer), "PEER_LIST:")), &listed)
		return listed
	}
	names := func(list []string, host string) bool {
		for _, item := range list {
			if strings.HasPrefix(item, host+":") {
				return true
			}
		}
		return false
	}
	connectedTo := func(n, from *localNode) bool {
		return strings.Contains(n.log(), from.host+" subscribed to live block pushes")
	}

	c.eventually(2*time.Minute, "the seeds do not pass the public node on", func() bool {
		return names(listOf(seedA), public.host) && names(listOf(seedB), public.host)
	})
	for _, n := range []*localNode{seedA, seedB, public} {
		list := listOf(n)
		if list == nil {
			t.Errorf("%s gave no list", n.name)
		}
		if names(list, miner.host) {
			t.Errorf("%s names the private miner: %v", n.name, list)
		}
		if names(list, stranger) {
			t.Errorf("%s names a stranger that only said hello and accepts no connection: %v", n.name, list)
		}
	}
	if own := listOf(miner); len(own) == 0 || own[0] != peerListPrivateMark || names(own, public.host) {
		t.Errorf("asked directly, the private miner answers %v; want the mark that it is not to be passed on, and the seeds only", own)
	}
	if !strings.Contains(miner.log(), "[PRIVATE] This node is private") {
		t.Error("the miner, started with nothing said, does not say that it is private")
	}
	if !strings.Contains(public.log(), "[PUBLIC] This node is public") || !strings.Contains(seedA.log(), "[PUBLIC] This node is public") {
		t.Error("a node that does not mine does not say that it is public")
	}
	if !connectedTo(seedA, miner) || !connectedTo(seedB, miner) {
		t.Error("the private miner did not open a connection to each seed")
	}
	if connectedTo(public, miner) {
		t.Error("the private miner opened a connection to a node that is not a seed, while the seeds were answering")
	}
	t.Logf("with the seeds up: every node at block #%d, and the private miner named by nobody", miner.height())

	// THE SEEDS STOP.
	seedA.stopNode()
	seedB.stopNode()
	c.eventually(4*time.Minute, "the private miner did not turn to the public node when the seeds went quiet", func() bool {
		return strings.Contains(miner.log(), "No seed has answered") && connectedTo(public, miner)
	})
	// The public node holds what the miner made meanwhile. Nobody can
	// download from the miner; it came down the miner's own connection.
	reached := miner.height()
	c.waitForAgreement(3*time.Minute, reached, public, miner)
	if names(listOf(public), miner.host) {
		t.Error("the public node names the private miner that turned to it")
	}
	t.Logf("with the seeds stopped: the private miner turned to the public node, and both are past block #%d", reached)

	// THE SEEDS COME BACK.
	seedA.startNode()
	seedB.startNode()
	c.eventually(4*time.Minute, "the private miner did not say that a seed answers again", func() bool {
		return strings.Contains(miner.log(), "A seed answers again")
	})
	height, _ := c.waitForAgreement(4*time.Minute, reached+3, everyone...)
	for _, n := range []*localNode{seedA, seedB, public} {
		if names(listOf(n), miner.host) {
			t.Errorf("at the end %s names the private miner", n.name)
		}
	}
	t.Logf("with the seeds back: every node at block #%d", height)
}
