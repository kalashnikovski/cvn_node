package node

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"go.etcd.io/bbolt"
)

type Block struct {
	Version      uint32        `json:"version"`
	Index        int64         `json:"current_height"`
	Timestamp    int64         `json:"timestamp"`
	Transactions []Transaction `json:"transactions"`
	PrevHash     string        `json:"prev_hash"`
	Hash         string        `json:"block_hash"`
	Difficulty   int           `json:"difficulty"`
	Nonce        int64         `json:"nonce"`
	GuardMatrix  string        `json:"guard_matrix"`
	UncleHash    string        `json:"uncle_hash"`
	UncleMiner   string        `json:"uncle_miner"`
}

type Transaction struct {
	Version          uint32       `json:"version"`
	ID               string       `json:"tx_id"`
	Inputs           []UTXOInput  `json:"inputs"`
	Outputs          []UTXOOutput `json:"outputs"`
	Signature        string       `json:"signature"`
	PublicKey        string       `json:"public_key"`
	Timestamp        int64        `json:"timestamp"`
	FreeWillOffering Amount       `json:"free_will_offering"`
	DataSizeKB       float64      `json:"data_size_kb"`
	Witness          string       `json:"witness"`
	Extra            []byte       `json:"extra,omitempty"`
}

type UTXOInput struct {
	SourceTxID string `json:"source_tx_id"`
	Index      int    `json:"output_index"`
	Signature  string `json:"signature"`
	// AmountUnits is the amount of the coin being spent, as the sender
	// believed it to be when signing. It is part of what is signed and must
	// match the coin exactly, so a wallet that was told the wrong amount
	// cannot be made to sign away the difference as a fee.
	AmountUnits int64 `json:"amount_units,omitempty"`
}

type UTXOOutput struct {
	Recipient string `json:"recipient"`
	Amount    Amount `json:"amount"`
}

type UTXORecord struct {
	Amount    Amount `json:"amount"`
	Recipient string `json:"recipient"`
	// Age is the height of the block that created the coin, or that last
	// swept it. Only kept on networks that sweep long-unmoved coins.
	Age int64 `json:"age,omitempty"`
	// HeldUnits is what a sweep took off Amount and set aside on the coin
	// for its owner (see sweep.go): a fifth, or all of a coin too small to
	// lose a fifth, and Amount is then nought. It is still the owner's:
	// spending the coin spends it too. At the coin's next sweep, one
	// interval later, it goes to the vault. Nought for a coin no sweep has
	// touched, and then it is not written at all.
	HeldUnits int64 `json:"held,omitempty"`
}

// SpendUnits is what spending the coin gives its owner: its amount and
// whatever is set aside on it. The two are never more together than the
// coin held before its last sweep, which was a valid amount, so the sum
// cannot run past what an amount may be.
func (r UTXORecord) SpendUnits() int64 { return r.Amount.Units() + r.HeldUnits }

type MempoolType struct {
	sync.RWMutex
	Transactions map[string]Transaction
}

var BlockchainFile = "cvn_testnet.db"
var CustomMinerAddress string
var IsSyncingActive int32 = 0

var BalanceCacheMutex sync.RWMutex

// StateBalanceCache holds every address's balance in units.
var StateBalanceCache = make(map[string]int64)
var MempoolMatrix = &MempoolType{Transactions: make(map[string]Transaction)}
var StateMutex sync.RWMutex

func CalculateHash(b Block) string {
	return CalculateHashWithTxDigest(b, BlockTransactionsDigest(b.Index, b.Transactions))
}

// CalculateHashWithTxDigest hashes a block header given the digest of its
// transactions. The miner computes that digest once per template instead of
// once per nonce.
func CalculateHashWithTxDigest(b Block, txHashStr string) string {
	digest := sha256.Sum256([]byte(blockHeaderEncoding(b, txHashStr)))
	return hex.EncodeToString(digest[:])
}

// blockAlreadyStored reports whether this exact block is the one stored at
// its height, as seen by the open database view.
func blockAlreadyStored(dbTx *bbolt.Tx, b Block) bool {
	bBlocks := dbTx.Bucket(blocksBucket)
	if bBlocks == nil || b.Hash == "" {
		return false
	}
	var stored Block
	if raw := bBlocks.Get([]byte(fmt.Sprintf("%016d", b.Index))); raw == nil || json.Unmarshal(raw, &stored) != nil {
		return false
	}
	return stored.Hash == b.Hash
}

func ProcessIncomingNetworkBlock(incomingBlock Block) {
	if incomingBlock.Index <= 0 {
		return // the genesis block is never taken from the network
	}
	StateMutex.Lock()
	currentTip := GetLatestBlockInternal()
	StateMutex.Unlock()

	if atomic.LoadInt32(&IsSyncingActive) == 1 {
		// A pass is comparing chains; it will fetch whatever this block
		// belongs to.
		return
	}

	StateMutex.Lock()
	currentTip = GetLatestBlockInternal()
	StateMutex.Unlock()

	// A different block at our own height that does not share our tip's
	// parent belongs to another branch. (One that does share it is settled
	// by the sibling rule before this function is reached.) Which branch to
	// follow is decided by total work, in the re-sync, never by which block
	// arrived or was dated first; our own tip is not touched here.
	if incomingBlock.Index == currentTip.Index && incomingBlock.Hash != currentTip.Hash {
		requestSyncPassForBlock()
		return
	}
	if incomingBlock.Index < currentTip.Index {
		return
	}
	// A block that does not attach to our tip cannot be fully validated here:
	// its difficulty depends on a parent we do not have (or, on a fork, on a
	// different parent than the one we hold). It has already passed the
	// proof-of-work pre-check on the wire, so treat it as a sign that we are
	// behind or on a side branch and let the re-sync compare chains with peers.
	// Validating first made a node that fell two or more blocks behind reject
	// every later block and stay on its own branch for good.
	if incomingBlock.Index > currentTip.Index+1 {
		requestSyncPassForBlock()
		return
	}
	if incomingBlock.Index == currentTip.Index+1 && incomingBlock.PrevHash != currentTip.Hash {
		requestSyncPassForBlock()
		return
	}
	if incomingBlock.Index == currentTip.Index+1 && placeOnTip(incomingBlock) {
		inBackground(func() { BroadcastNewBlock(incomingBlock) })
	}
}

// placeOnTip checks a block that is to follow the newest block and stores
// it. Every block that is added one at a time comes through here: a block
// from a neighbour, a block this node's own miner found, and a block the
// fast miner handed in.
//
// It holds the chain still while it does: those three and a pass that is
// comparing chains (sync_pass.go) all add blocks, and each used to look at
// the newest block, then check, then store, with nothing to stop another
// doing the same in between. Two of them adding the same
// block at once could leave the pass believing its source had sent a bad
// block, and the source was then set aside for ten minutes. Under the lock
// each sees the chain as the other left it.
func placeOnTip(block Block) bool {
	placed, _ := placeOnTipJudged(block)
	return placed
}

// placeOnTipJudged is placeOnTip that also says what the check of the block
// found, for a caller that has someone to hold to it (see
// holdSenderToBlock). The verdict is blockNotJudged whenever the block was
// not checked at all: the chain was being changed, or the block does not
// stand on the newest block.
func placeOnTipJudged(block Block) (placed bool, verdict blockVerdict) {
	StateMutex.Lock()
	defer StateMutex.Unlock()
	if atomic.LoadInt32(&IsSyncingActive) == 1 {
		atomic.StoreInt32(&blockMissedDuringPass, 1)
		return false, blockNotJudged
	}
	tip := GetLatestBlockInternal()
	if block.Index != tip.Index+1 || block.PrevHash != tip.Hash {
		return false, blockNotJudged
	}
	verdict = judgeBlock(block)
	if verdict == blockSound && !SaveBlockToStorageInternal(block) {
		// Checked a moment ago and found sound, with the chain held still
		// in between, and yet it could not be stored. Storing makes the
		// same checks again, against the same coins, so what stopped it is
		// this node's own: a record it needs is damaged, or its disk is
		// full. The line above this one in the log says which.
		verdict = blockOwnDamage
	}
	if verdict == blockOwnDamage {
		ownTroubleWithBlock(block, tip.Hash)
	}
	return verdict == blockSound, verdict
}
func ProcessIncomingWireBlockWithDelay(incomingBlock Block) {
	processWireBlockFrom(incomingBlock, "")
}

// processWireBlockFrom deals with a block that came from another node.
// `from` is the address it came from, which is held to what the check of
// the block finds (see holdSenderToBlock). It is empty when there is nobody
// to hold.
func processWireBlockFrom(incomingBlock Block, from string) {
	if incomingBlock.Index <= 0 {
		return // the genesis block is never taken from the network
	}
	// For a block this node asked for after an announcement, the log says
	// how long it took to come and how long to check and store. Without
	// those two figures a slow block cannot be told from a slow node.
	sinceAsked, askedFor := noteAnnouncedBlockArrived(incomingBlock.Hash)
	if atomic.LoadInt32(&IsSyncingActive) == 1 {
		// The chain is being changed and this block cannot be placed now.
		// It is not kept, but it is not forgotten either: the pass asks
		// again as soon as it ends (see catchUpAfterMissedBlock).
		atomic.StoreInt32(&blockMissedDuringPass, 1)
		if askedFor {
			log.Printf("📦 [RELAY] Block #%d arrived %.1f seconds after it was asked for. The chain is being changed, so the pass will fetch it.\n", incomingBlock.Index, sinceAsked.Seconds())
		}
		return
	}
	// A block whose parent this node has asked a neighbour for, and which
	// has not come yet, is kept for a moment and placed once the parent is
	// here (see placeAfterItsParent).
	if placeAfterItsParentFrom(incomingBlock, from) {
		if askedFor {
			log.Printf("📦 [RELAY] Block #%d arrived %.1f seconds after it was asked for. It is kept until its parent is in place.\n", incomingBlock.Index, sinceAsked.Seconds())
		}
		return
	}
	began := time.Now()
	if placeWireBlock(incomingBlock, from) {
		// The copy was checked and refused. Whoever else announced this
		// block may hold a good copy, and is asked (see
		// announcedBlockWasNoGood).
		announcedBlockWasNoGood(blockAnnouncement{Height: incomingBlock.Index, Hash: incomingBlock.Hash})
	}
	if askedFor {
		outcome := "It was not placed on top of the chain."
		if _, tip := latestTipID(); tip == incomingBlock.Hash {
			outcome = fmt.Sprintf("Checking and storing it took %.1f seconds.", time.Since(began).Seconds())
		}
		log.Printf("📦 [RELAY] Block #%d (%d bytes) arrived %.1f seconds after it was asked for. %s\n", incomingBlock.Index, blockSizeBytes(incomingBlock), sinceAsked.Seconds(), outcome)
	}
}

// placeWireBlock puts a block that arrived from a neighbour where it belongs:
// on top of the chain, beside the newest block as its rival, or nowhere, in
// which case the node compares chains with others. `from` is the address it
// came from, or "" when that is not known (see processWireBlockFrom).
//
// It says whether the block was checked against the chain and refused. That
// is not said of a block left to a pass, of one that could not be checked
// for this node's own damage, or of a rival that lost by the rule of rivals:
// only of a copy that breaks a rule, which another node may hold whole.
func placeWireBlock(incomingBlock Block, from string) (refused bool) {
	if atomic.LoadInt32(&IsSyncingActive) == 1 {
		atomic.StoreInt32(&blockMissedDuringPass, 1)
		return false
	}
	StateMutex.Lock()
	currentTip := GetLatestBlockInternal()
	StateMutex.Unlock()
	if incomingBlock.Index == currentTip.Index+1 {
		if incomingBlock.PrevHash != currentTip.Hash {
			requestSyncPassForBlock()
			return false
		}
		placed, verdict := placeOnTipJudged(incomingBlock)
		holdSenderToBlock(from, incomingBlock, placed, verdict)
		if placed {
			inBackground(func() { BroadcastNewBlock(incomingBlock) })
		}
		return verdict == blockBreaksARule
	}
	if incomingBlock.Index == currentTip.Index && incomingBlock.Hash != currentTip.Hash &&
		incomingBlock.PrevHash == currentTip.PrevHash {
		// Two blocks on the same parent. More work wins, then the lower hash;
		// every node applies the same rule, so they all settle on one block.
		// If the incoming block wins, replace our tip with it now instead of
		// staying on our own block until the next height forces a re-sync.
		// The loser is simply dropped: there is no uncle share.
		// The gossip handler has already checked this block's proof of work
		// against the parent the two share (see blockCarriesBadWork), so it
		// is a real rival and the height is counted as a race.
		if siblingWins(currentTip, incomingBlock) {
			noteBlockRace(incomingBlock.Index, currentTip.Index, currentTip.Hash, incomingBlock.Hash)
			// Whoever sent the loser is on it, or was: it is sent the
			// winner, which it would otherwise not hear of until the next
			// block (see sendWinnerBack).
			sendWinnerBack(from, currentTip)
			return false
		}
		StateMutex.Lock()
		if atomic.LoadInt32(&IsSyncingActive) == 1 {
			// A pass began changing the chain since the check above. The
			// newest block is the pass's to change now.
			StateMutex.Unlock()
			atomic.StoreInt32(&blockMissedDuringPass, 1)
			return false
		}
		liveTip := GetLatestBlockInternal()
		adopted, verdict := false, blockNotJudged
		if liveTip.Hash == currentTip.Hash {
			if verdict = judgeBlock(incomingBlock); verdict == blockSound {
				if adopted = SaveBlockToStorageInternal(incomingBlock); !adopted {
					// Found sound and yet not stored: this node's own
					// trouble, as in placeOnTipJudged. (The rival beat the
					// newest block by the same count the store uses, so the
					// store did not turn it away as the weaker of the two.)
					verdict = blockOwnDamage
				}
			}
			if verdict == blockOwnDamage {
				// The owner is told. Nothing is held off for it: a rival of
				// the newest block starts no comparison of chains, and the
				// next block on top of the newest is checked as usual.
				sayBlockTrouble(incomingBlock)
			}
		}
		StateMutex.Unlock()
		holdSenderToBlock(from, incomingBlock, adopted, verdict)
		if adopted {
			noteBlockRace(incomingBlock.Index, currentTip.Index, incomingBlock.Hash, currentTip.Hash)
			fmt.Printf("🔄 [TIP SWITCH] Height %d: adopted competing block %.16s (more work or lower hash) over local %.16s\n", incomingBlock.Index, incomingBlock.Hash, currentTip.Hash)
		}
		return verdict == blockBreaksARule
	}
	ProcessIncomingNetworkBlock(incomingBlock)
	return false
}

// runChainLagWatchdog is a safety net for a node that has silently fallen
// behind or onto a side branch (for example blocks missed while it was
// starting up). Once a minute it asks a few peers for their height and starts
// a re-sync if any is well ahead.
func runChainLagWatchdog() {
	const lagThresholdBlocks = 3
	for {
		time.Sleep(60 * time.Second)
		if atomic.LoadInt32(&IsSyncingActive) == 1 {
			continue
		}
		gateways := reachableSeedSyncURLs()
		gateways = append(gateways, cachedPeerHTTPGateways(gateways)...)
		// And the nodes that cannot be called but can be asked down a
		// connection that is open (see chain_ask.go): a private miner that is
		// ahead of this node is noticed here too.
		gateways = append(gateways, wireSources()...)
		StateMutex.RLock()
		localHeight := GetLatestBlockInternal().Index
		StateMutex.RUnlock()
		localWork := TotalChainWork()
		for _, gateway := range gateways {
			remoteHeight, remoteWork := peerChainStatus(gateway)
			if remoteHeight >= localHeight+lagThresholdBlocks {
				log.Printf("🩺 [LAG WATCHDOG] %s is at height #%d, we are at #%d. Starting catch-up.\n", gateway, remoteHeight, localHeight)
				go TriggerActiveReSyncPass()
				break
			}
			// A chain can hold more work without being longer. A peer one or two
			// blocks ahead is normal propagation and is left to gossip.
			if remoteWork != nil && remoteHeight > 0 && remoteHeight <= localHeight && remoteWork.Cmp(localWork) > 0 {
				log.Printf("🩺 [LAG WATCHDOG] %s holds more total work at height #%d than our chain at #%d. Comparing chains.\n", gateway, remoteHeight, localHeight)
				go TriggerActiveReSyncPass()
				break
			}
		}
	}
}

// CalculateNextDifficulty returns the difficulty required of the block that
// follows lastBlock and is dated nextBlockTimestamp.
func CalculateNextDifficulty(lastBlock Block, nextBlockTimestamp int64) int {
	return CalculateHeartbeatDifficulty(lastBlock, nextBlockTimestamp)
}

// blockVerdict is what a node can say of a block it was asked to check.
type blockVerdict int

const (
	// blockNotJudged comes first, so that it is what a verdict is before
	// anything has set it. A path that forgot to give a verdict must never
	// read as "sound".
	//
	// blockNotJudged: the block was not accepted, and that says nothing
	// against it or against whoever sent it. It does not stand on a block
	// this node holds, or it is dated ahead of this node's clock and may be
	// good in a moment, or this node took the very same block another way.
	// A block whose proof of work fails is put here too: that is dealt with
	// where the block came in, before this check (see blockCarriesBadWork).
	blockNotJudged blockVerdict = iota
	// blockSound: the block keeps every rule, and may be stored.
	blockSound
	// blockBreaksARule: the block stands on a block this node holds, and
	// breaks a rule that every node reads the same way off the block and
	// the chain below it. No honest node passes such a block on.
	blockBreaksARule
	// blockOwnDamage: the block could not be checked because something in
	// this node's own file is missing or cannot be read. The block is not
	// accepted, and is not at fault.
	blockOwnDamage
)

// ValidateBlockSignatures reports whether a block keeps every rule.
func ValidateBlockSignatures(b Block) bool { return judgeBlock(b) == blockSound }

// judgeBlock checks a block against every rule and says why it failed, if
// it did.
//
// Which blocks are sound is exactly what ValidateBlockSignatures always
// decided: the checks are the same, in the same order, and each still ends
// the same way. What is new is the reason, so that a node can tell a block
// that breaks a rule from a block it could not check, and holds only the
// first against anyone (see holdSenderToBlock and own_damage.go).
func judgeBlock(b Block) blockVerdict {
	// There is exactly one genesis block, and the program builds it itself
	// (see genesis.go). Nothing else at height 0, or below it, is a block.
	if b.Index <= 0 {
		if b.Index == 0 && b.Hash == buildGenesisBlock().Hash && b.Hash == CalculateHash(b) {
			return blockSound
		}
		return blockNotJudged
	}
	if err := checkBlockFormat(b); err != nil {
		fmt.Printf("🚨 CONSENSUS REJECTION: Block #%d: %v\n", b.Index, err)
		return blockBreaksARule
	}
	// A block is judged against its parent, which must be the block we hold
	// at the height below.
	parentBlock := GetBlockByHeightFromDB(b.Index - 1)
	if parentBlock.Hash == "" {
		return blockNotJudged
	}
	// The checks that follow measure the block against the block this node
	// holds at the height below. A failure says something about the block
	// only if that is the block it names as its parent. A block from another
	// branch fails them for no fault of its own, and is not accepted either
	// way (it is turned away further down, where its coins would be looked
	// up).
	broken := blockBreaksARule
	if parentBlock.Hash != b.PrevHash {
		broken = blockNotJudged
	}
	// A block must move time forward, and may not be dated far ahead of the
	// clock: a later date is what eases difficulty. (Dates that always move
	// forward also keep every block later than the median of those before
	// it, the rule older chains state separately.)
	if b.Timestamp <= parentBlock.Timestamp {
		fmt.Printf("🚨 CONSENSUS REJECTION: Block #%d is not dated after its parent.\n", b.Index)
		return broken
	}
	if b.Timestamp > time.Now().Unix()+HeartbeatMaxFutureDriftSeconds {
		// The one check that reads this node's clock. The same block is
		// good a little later, so this is never held against it.
		fmt.Printf("🚨 CONSENSUS REJECTION: Block #%d is dated more than %d s ahead of this node's clock.\n", b.Index, HeartbeatMaxFutureDriftSeconds)
		return blockNotJudged
	}
	expectedDiff := CalculateNextDifficulty(parentBlock, b.Timestamp)
	if b.Difficulty != expectedDiff {
		fmt.Printf("🚨 REJECTION: Incoming block #%d uses invalid difficulty %d (Expected exactly: %d)\n", b.Index, b.Difficulty, expectedDiff)
		if broken == blockBreaksARule && !difficultyRecordsReadable(parentBlock) {
			// The figure the block was measured against was worked out
			// without a block the rule reads: one of the blocks below is
			// not in this node's file, or cannot be read, and the rule
			// then goes on with a figure of its own. So the comparison
			// says nothing about the block. It used to be read as a block
			// that breaks a rule, and whoever sent it was shut out
			// (outside review, round 13, finding 2).
			fmt.Printf("🚨 Block #%d could not be checked: a block below it that the difficulty rule reads is missing from this node's own file or cannot be read. The block is not at fault: this node's database is damaged.\n", b.Index)
			return blockOwnDamage
		}
		return broken
	}
	// The cheap check first: the identifier must be the block's own. Only then
	// the proof of work, which under RandomX costs real time.
	if b.Hash != CalculateHash(b) {
		return broken
	}
	if valid, checked := blockProofJudged(b, expectedDiff, ""); !valid {
		if !checked && broken == blockBreaksARule {
			// The proof could not be worked out at all: the block whose
			// identifier is the key for this height is not in this node's
			// file, or no checking engine could be made (each needs about
			// 256 MB). That is this node's own trouble.
			fmt.Printf("🚨 Block #%d could not be checked: its proof of work could not be worked out here (the key block is missing from this node's own file, or there is no memory for a checking engine). The block is not at fault.\n", b.Index)
			return blockOwnDamage
		}
		return blockNotJudged
	}
	if len(b.Transactions) == 0 {
		return broken
	}
	// Transfers can only be judged against the coin set just before this
	// block. That is known when the block sits on our tip, or competes with
	// our tip for the same parent; anything else is settled by a re-sync.
	if GlobalBoltEngine == nil {
		return blockNotJudged
	}
	verdict := blockSound
	var accounting blockAccounting
	tipBlock := GetLatestBlockInternal()
	_ = GlobalBoltEngine.View(func(dbTx *bbolt.Tx) error {
		bUTXO := dbTx.Bucket(utxoBucket)
		if bUTXO == nil {
			verdict = blockNotJudged
			return nil
		}
		// What the lookups below find that this node cannot read.
		var damage coinDamage
		var lookup utxoLookup
		switch {
		case b.Index == tipBlock.Index+1 && b.PrevHash == tipBlock.Hash:
			lookup = bucketLookupNoting(bUTXO, &damage)
		case b.Index == tipBlock.Index && b.PrevHash == tipBlock.PrevHash:
			var undoneErr error
			if lookup, undoneErr = lookupWithBlockUndoneNoting(dbTx, bUTXO, tipBlock, &damage); undoneErr != nil {
				// Not a fault in the block: this node cannot say what
				// its coins were before its newest block.
				fmt.Printf("🚨 A block for the place of block #%d could not be judged: %v\n", b.Index, undoneErr)
				verdict = blockOwnDamage
				return nil
			}
		default:
			// A second copy of a block we already hold, arriving after the
			// chain has moved on past it, lands here too. That is not a
			// bad block and is not reported as one.
			if !blockAlreadyStored(dbTx, b) {
				fmt.Printf("🚨 CONSENSUS REJECTION: Block #%d does not attach to the local tip, so its transfers cannot be checked.\n", b.Index)
			}
			verdict = blockNotJudged
			return nil
		}
		// In both cases above the block's parent is stored at the height below it.
		vaultBefore, vaultErr := readVaultUnits(dbTx, b.Index-1, b.PrevHash)
		if vaultErr != nil {
			// The record is this node's own, of a block it holds.
			fmt.Printf("🚨 CONSENSUS REJECTION: Block #%d: %v\n", b.Index, vaultErr)
			verdict = blockOwnDamage
			return nil
		}
		checked, _, err := ValidateBlockTransactions(b, lookup, vaultBefore)
		if err != nil {
			switch {
			case blockAlreadyStored(dbTx, b):
				// The same block often arrives from several peers at once. If
				// another copy was stored between our reading the tip and
				// opening this view, this copy is judged against a coin set
				// that already holds its own coins and fails. That is a
				// duplicate, not a bad block, and is not reported as one.
				verdict = blockNotJudged
			case damage.found():
				// One of the coins the check looked up is in this node's file
				// and cannot be read. Whatever the check then said of the
				// block ("coin does not exist") is not to be believed.
				fmt.Printf("🚨 Block #%d could not be checked: coin %s is in this node's own file and cannot be read. The block is not at fault: this node's database is damaged.\n", b.Index, damage.key)
				verdict = blockOwnDamage
			default:
				fmt.Printf("🚨 CONSENSUS REJECTION: Block #%d: %v\n", b.Index, err)
				verdict = broken
			}
			return nil
		}
		accounting = checked
		return nil
	})
	if verdict != blockSound {
		return verdict
	}
	// Reward check, in whole units with no tolerance.
	if len(b.Transactions) == 0 {
		return broken
	}
	coinbaseOutputs := b.Transactions[0].Outputs
	var totalCoinbaseUnits int64
	for _, out := range coinbaseOutputs {
		if out.Amount.Units() < 0 || out.Amount.Units() > MaxAmountUnits {
			return broken
		}
		totalCoinbaseUnits += out.Amount.Units()
	}
	// What the block pays apart from fees: the new reward plus the vault's
	// payout. Its miner may add the fees of the block's transfers.
	rewardUnits := accounting.SubsidyUnits()
	minerFeeUnits := accounting.MinerFeeUnits
	if totalCoinbaseUnits > rewardUnits+minerFeeUnits {
		fmt.Printf("🚨 EMISSION BLOCKED: Block pays %s, allowed %s.\n", FormatUnits(totalCoinbaseUnits), FormatUnits(rewardUnits+minerFeeUnits))
		return broken
	}
	return blockSound
}
