package node

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"os"
	"sync/atomic"
	"time"
)

// getNetworkAuthSecret is the key every message between nodes of one network
// is signed with. It is not a secret: it is in the source. It lets a node
// drop, cheaply and before reading it, anything that was not written for
// this network, such as a message from a node of another CVN network or the
// stray traffic every open port receives.
func getNetworkAuthSecret() []byte {
	secret := os.Getenv("CVN_NETWORK_AUTH_TOKEN")
	if secret == "" {
		// Secure default baseline token for standard P2P mesh network communication
		return []byte(Params.AuthKey)
	}
	return []byte(secret)
}

// ComputePayloadHMAC signs an outbound packet string natively using SHA-256
func ComputePayloadHMAC(payload []byte) []byte {
	h := hmac.New(sha256.New, getNetworkAuthSecret())
	h.Write(payload)
	return h.Sum(nil)
}

// VerifyPayloadHMAC protects the JSON unmarshaling pipeline from unauthenticated flooding
func VerifyPayloadHMAC(payload []byte, receivedMac []byte) bool {
	expectedMac := ComputePayloadHMAC(payload)
	// Use constant-time comparison to prevent timing attacks
	return subtle.ConstantTimeCompare(receivedMac, expectedMac) == 1
}

func VerifyIncomingWireBlock(b Block) bool {
	if b.Index <= 0 {
		return false // the genesis block is never taken from the network
	}
	// The shape and the size first. Both are read off the block itself, cost
	// next to nothing, and are the first things the full check refuses a
	// block for. Without them a block several times the size limit, padded
	// in a field only the first block may use, passed here, and a node could
	// be made to hold many of them at once (outside review, round 12,
	// finding 2).
	if checkBlockFormat(b) != nil {
		return false
	}
	if Params.MaxBlockBytes > 0 && blockSizeBytes(b) > Params.MaxBlockBytes {
		return false
	}
	// Cheap pre-check only: the hash must carry the work the block claims.
	// Whether the claimed difficulty is the right one needs the parent and
	// is decided in ValidateBlockSignatures.
	if powAlgorithmAt(b.Index) == PowRandomX {
		// A RandomX proof is too costly to check for every block that
		// arrives. Here only the cheap part is checked; the proof itself
		// is verified in ValidateBlockSignatures, after the block has
		// been shown to attach and to claim the right difficulty.
		return b.Hash == CalculateHash(b) && int64(b.Difficulty) >= minDifficultyAt(b.Index)
	}
	return b.Hash == CalculateHash(b) && HashMeetsDifficulty(b.Hash, b.Index, b.Difficulty)
}

// peerBanDuration is how long a peer that sent a block with invalid work is
// refused.
const peerBanDuration = 10 * time.Minute

// blockCarriesBadWork reports whether a block that claims to extend this
// node's own tip is certainly invalid in a way no honest node could relay:
// its identifier is not its own, it claims the wrong difficulty, or its
// proof of work does not meet that difficulty. All three follow from the
// block and its parent alone, never from this node's clock, and honest nodes
// only pass on blocks they have checked and stored. A block that does not
// attach to our tip, or stand beside it on the same parent, cannot be judged
// here and is never held against a peer.
func blockCarriesBadWork(b Block) bool {
	// While the chain is being changed, what this reads from it may be
	// half-way between two states, and nothing is certain enough to hold
	// against a peer.
	if atomic.LoadInt32(&IsSyncingActive) == 1 || !IsHeartbeatHeight(b.Index) {
		return false
	}
	// The chain is held still while the block this one builds on, and the
	// difficulty asked of it, are read. They used to be read with nothing
	// held. A chain that changed between the two readings gave a figure
	// worked out from two different chains, and the honest sender of a
	// sound block was shut out for it (outside review, round 13,
	// finding 1).
	StateMutex.RLock()
	if atomic.LoadInt32(&IsSyncingActive) == 1 {
		StateMutex.RUnlock()
		return false
	}
	tip := GetLatestBlockInternal()
	// The block this one builds on, if we hold it: our tip, or our tip's
	// parent when the block is a rival to our tip.
	var parent Block
	attaches := false
	switch {
	case tip.Hash == "":
	case b.Index == tip.Index+1 && b.PrevHash == tip.Hash:
		parent, attaches = tip, true
	case b.Index == tip.Index && b.PrevHash == tip.PrevHash && b.Hash != tip.Hash && tip.Index > 0:
		parent = GetBlockByHeightFromDB(tip.Index - 1)
		attaches = parent.Hash == b.PrevHash
	}
	expected, certain := 0, false
	if attaches {
		expected = CalculateNextDifficulty(parent, b.Timestamp)
		// A difficulty that does not match is certain only if every block
		// the rule reads was there to be read (see
		// difficultyRecordsReadable).
		certain = b.Difficulty == expected || difficultyRecordsReadable(parent)
	}
	StateMutex.RUnlock()
	if !attaches || !certain {
		return false
	}
	if b.Difficulty != expected || b.Hash != CalculateHash(b) {
		return true
	}
	// A proof that could not be checked here (no key block, no memory for
	// an engine) is not a false proof. It used to count as one, so that a
	// node short of memory shut out every node that sent it the next block,
	// its seeds among them.
	valid, checked := blockProofJudged(b, expected, "")
	return checked && !valid
}

// banPeer refuses a peer's connections for peerBanDuration. Whatever good
// record it had is gone (see peer_standing.go).
func banPeer(ip, reason string) {
	if ip == "" {
		return
	}
	ip = limitKey(ip)
	if isNeverRefused(ip) {
		// A seed, or a node this node's owner named. It passes on only
		// what it has checked, so the likelier reason is on this side: a
		// release that reads the rules differently, or a file that is
		// damaged. And a miner that shut its seeds out would have nobody
		// left to talk to: every seed passes on the same block, so all of
		// them would go at once. The owner is told instead.
		sayTrustedNodeKept(ip, reason)
		return
	}
	refusePeer(ip, peerBanDuration)
	forgetGoodRecord(ip)
	noteNetworkEvent(fmt.Sprintf("🚫 [PEERS] %s %s. Refusing it for %d minutes.", ip, reason, int(peerBanDuration/time.Minute)))
}

// peerIsBanned reports whether a peer is currently refused.
func peerIsBanned(ip string) bool {
	ip = limitKey(ip)
	BlacklistMutex.Lock()
	defer BlacklistMutex.Unlock()
	until, banned := MaliciousIPBlacklist[ip]
	return banned && time.Now().Before(until)
}

// pruneNetworkTables forgets what no longer matters about addresses that
// connected to this node: expired refusals, counts of malformed messages,
// rate limits not used for a while, and sync sources whose time set aside is
// over. Without it these tables grow for as long as the node runs.
func pruneNetworkTables(now time.Time) {
	BlacklistMutex.Lock()
	for ip, until := range MaliciousIPBlacklist {
		if now.After(until) {
			delete(MaliciousIPBlacklist, ip)
			// The file of refusals is written again without it.
			atomic.StoreInt32(&refusedPeersChanged, 1)
		}
	}
	BlacklistMutex.Unlock()
	pruneGoodRecords(now)

	IPRegistryMutex.Lock()
	for ip := range IPMalformedTrack {
		delete(IPMalformedTrack, ip)
	}
	IPRegistryMutex.Unlock()

	IPTokensMutex.Lock()
	for ip, limiter := range IPTokensMap {
		limiter.Lock()
		idle := now.Sub(limiter.lastRefill) > 30*time.Minute
		limiter.Unlock()
		if idle {
			delete(IPTokensMap, ip)
		}
	}
	IPTokensMutex.Unlock()

	syncSetAside.Lock()
	for source, until := range syncSetAside.until {
		if now.After(until) {
			delete(syncSetAside.until, source)
		}
	}
	syncSetAside.Unlock()
}

// runTableJanitor prunes those tables every ten minutes.
func runTableJanitor() {
	for {
		time.Sleep(10 * time.Minute)
		pruneNetworkTables(time.Now())
	}
}
