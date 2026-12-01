package node

import (
	"fmt"
	"sync"
	"time"
)

// WHAT A NODE DOES WHEN ITS OWN FILE IS DAMAGED
//
// A node checks every block against what it has stored: the coins, the
// blocks below, the records that let a block be taken off again. If one of
// those is in the file and cannot be read, the node cannot say whether the
// block is good. It does not accept it. That part was always so.
//
// What it used to do besides was wrong in two ways, both written down after
// outside review round 10 and left until now.
//
// A coin that could not be read was taken for no coin. A sound block that
// spent it was refused with "coin does not exist", as if the block were at
// fault, and the node that had sent the block was set aside for sending a
// chain that did not hold up.
//
// And a node that could not take its own blocks off (the record of what one
// of them spent was gone) went on as if it had: it asked for the other
// chain's blocks, found that they did not fit, blamed whoever sent them, and
// did the whole thing again at the next pass, a minute later, for ever.
//
// Now the node tells the two apart (see judgeBlock). When the trouble is its
// own it says so, in the log and in the miner's window, holds nobody else to
// it, and tries again only after ownDamageRetry. Its chain stays as it was.
// It will fall behind, and its owner has to put back a backup or let it
// download the chain again: nothing here can mend a damaged file.
//
// None of this is a rule of the chain. No block is accepted that was not
// accepted before, and none refused that was not refused before.

// ownDamageRetry is how long a node that found its own file damaged waits
// before it tries the same thing again. A damaged file does not mend itself,
// but a disk that was full for a moment does, and the block that could not
// be checked may not have been on the best chain at all.
const ownDamageRetry = 10 * time.Minute

var ownDamage = struct {
	sync.Mutex
	// A block could not be checked or stored: when, and which block this
	// node had on top at the time.
	blockAt  time.Time
	blockTip string
	// This node's own blocks could not be taken off: when, and the highest
	// block it could not get back to.
	rollbackAt time.Time
	rollbackTo int64
	// When each kind of trouble was last said aloud.
	saidAt map[string]time.Time
}{saidAt: make(map[string]time.Time)}

// sayOwnDamage tells the node's owner that its own file is in the way, at
// most once in ownDamageRetry for each kind of trouble. The lines that say
// exactly what could not be read are printed where it was found; this one is
// the one that reaches the miner's window, and says what to do.
func sayOwnDamage(kind, what string) {
	ownDamage.Lock()
	said := ownDamage.saidAt[kind]
	if time.Since(said) < ownDamageRetry {
		ownDamage.Unlock()
		return
	}
	ownDamage.saidAt[kind] = time.Now()
	ownDamage.Unlock()
	announceNetworkStatus(fmt.Sprintf("🚨 [DATABASE] %s. No other node is at fault, and this node keeps its chain. It tries again in %d minutes and will fall behind until this is put right. If its disk is full, make room and it carries on by itself. If not, its file is damaged: stop the node, then put back a backup (--restore-backup), or move %s away and start it again to download the chain.",
		what, int(ownDamageRetry/time.Minute), Params.DatabaseFile))
}

// ownTroubleWithBlock is called when a block could not be checked or stored
// because of this node's own file, while tipHash was its newest block.
func ownTroubleWithBlock(block Block, tipHash string) {
	noteBlockNotCheckable(tipHash)
	sayBlockTrouble(block)
}

// sayBlockTrouble tells the owner that a block could not be checked or
// stored because of this node's own file, and holds nothing off.
func sayBlockTrouble(block Block) {
	sayOwnDamage("block", fmt.Sprintf("This node could not check or store block #%d: something in its own file is missing or cannot be read, or its disk is full (the line above says what)", block.Index))
}

// noteBlockNotCheckable records that a block could not be checked or stored
// because of this node's own file, while tipHash was its newest block.
func noteBlockNotCheckable(tipHash string) {
	ownDamage.Lock()
	defer ownDamage.Unlock()
	// The time is not moved on by a second block that meets the same
	// trouble, or the next try would never come.
	if ownDamage.blockTip == tipHash && time.Since(ownDamage.blockAt) < ownDamageRetry {
		return
	}
	ownDamage.blockAt, ownDamage.blockTip = time.Now(), tipHash
}

// blockCheckHeldOff reports whether this node lately failed to check or
// store a block on top of the block it still has on top. Comparing chains
// again before ownDamageRetry is up would fetch the same blocks and stop at
// the same place.
func blockCheckHeldOff(tipHash string) bool {
	ownDamage.Lock()
	defer ownDamage.Unlock()
	return ownDamage.blockTip != "" && ownDamage.blockTip == tipHash && time.Since(ownDamage.blockAt) < ownDamageRetry
}

// noteRollbackRefused records that this node could not take its own blocks
// off down to block `to`.
func noteRollbackRefused(to int64) {
	ownDamage.Lock()
	defer ownDamage.Unlock()
	if time.Since(ownDamage.rollbackAt) < ownDamageRetry && to <= ownDamage.rollbackTo {
		return
	}
	ownDamage.rollbackAt, ownDamage.rollbackTo = time.Now(), to
}

// rollbackHeldOff reports whether this node lately failed to take its own
// blocks off down to block `to` or to one above it. Whatever stopped it is
// still in the file, between that block and the newest, and going back
// further only passes it again. A switch that needs fewer blocks taken off
// is still tried.
func rollbackHeldOff(to int64) bool {
	ownDamage.Lock()
	defer ownDamage.Unlock()
	return !ownDamage.rollbackAt.IsZero() && time.Since(ownDamage.rollbackAt) < ownDamageRetry && to <= ownDamage.rollbackTo
}

// forgetOwnDamage clears what is remembered here. The program never calls
// it: a restart is what clears it. Tests do.
func forgetOwnDamage() {
	ownDamage.Lock()
	ownDamage.blockAt, ownDamage.blockTip = time.Time{}, ""
	ownDamage.rollbackAt, ownDamage.rollbackTo = time.Time{}, 0
	ownDamage.saidAt = make(map[string]time.Time)
	ownDamage.Unlock()
}
