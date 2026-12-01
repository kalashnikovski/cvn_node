package node

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.etcd.io/bbolt"
)

// TRANSACTION RULES
//
//  1. The block hash commits to the full contents of every transaction, so
//     nothing in a block (including who the reward pays) can be changed
//     without redoing the proof of work.
//  2. Every transfer must be signed by the key that owns the coins it spends,
//     may only spend coins that exist and are unspent, and may not pay out
//     more than it takes in.
//  3. A transfer's ID is the hash of its contents, so it cannot be forged or
//     replayed under another ID.
//  4. The miner may add the transfers' fees to its reward.

const (
	TxMaxPerBlock      = 500
	TxMaxInputs        = 200
	TxMaxOutputs       = 50
	TxMaxAddressLength = 128

	// A block's reward transaction is made by the rules, not by a person:
	// it has no key and no signature. These two fixed texts stand in those
	// fields and say so. They are part of every block's identifier.
	CoinbasePublicKeyMarker = "NO_KEY_BLOCK_REWARD"
	CoinbaseSignatureMarker = "NO_SIGNATURE_BLOCK_REWARD"
)

var undoBucket = []byte("undo") // height -> coins that block spent, for rollbacks

// THE PART OF A BLOCK THAT MAY PAY
//
// A transfer pays when its fee is more than nought. In any block, the
// transfers that pay may take at most four fifths of the transaction slots
// and at most four fifths of the bytes a block may hold. The last fifth can
// hold only transfers that pay nothing, or stay empty.
//
// No rule can make a miner include anyone's free transfer: nothing in a
// block shows what was left out. What this rule does is take away the gain
// from leaving them out, since the room they would have had cannot be sold.
// It counts a transfer as paying by the fee it states. A sender and a miner
// who know each other can still settle outside the fee, and such a transfer
// counts as free.
//
// freeShareOfBlock is that last part: one in this many.
const freeShareOfBlock = 5

// paidTransferLimits is the most transfers in one block that may pay a fee,
// and the most bytes they may measure together (see transactionSizeBytes).
// A network with no limit on the size of a block has no limit in bytes
// here, shown as nought; only tests run such a network.
//
// The rule (ValidateBlockTransactions) and this program's own filling of
// blocks (fillBlockFromCandidates) both read these, so the program can never
// build a block that the rule refuses.
func paidTransferLimits() (count, sizeBytes int) {
	count = TxMaxPerBlock - TxMaxPerBlock/freeShareOfBlock
	if Params.MaxBlockBytes > 0 {
		sizeBytes = Params.MaxBlockBytes - Params.MaxBlockBytes/freeShareOfBlock
	}
	return count, sizeBytes
}

// IsTxForkHeight reports whether a block at this height follows the
// transaction rules: every block except the genesis block, which carries
// nothing but its own empty reward transaction.
func IsTxForkHeight(height int64) bool {
	return height >= 1
}

// SpentRecord is one coin a block consumed. It is kept so that removing the
// block (a reorg) can put the coin back.
type SpentRecord struct {
	Key    string     `json:"key"`
	Record UTXORecord `json:"record"`
}

// utxoLookup answers "does this coin exist, and who owns it?".
type utxoLookup func(key string) (UTXORecord, bool)

func utxoKey(txID string, index int) string {
	return fmt.Sprintf("%s_%d", txID, index)
}

// formatFloatExact writes a number so that the same number always gives the
// same text. It is used for the one non-amount number in a transfer.
func formatFloatExact(value float64) string {
	return strconv.FormatFloat(value, 'g', -1, 64)
}

// writeField appends a length-prefixed field, so no field's content can be
// mistaken for a separator or for part of a neighbouring field.
func writeField(builder *strings.Builder, value string) {
	builder.WriteString(strconv.Itoa(len(value)))
	builder.WriteByte(':')
	builder.WriteString(value)
	builder.WriteByte('|')
}

// transactionSigningBody is everything a sender commits to: who pays, which
// coins are spent, who receives how much. It excludes the ID and signatures.
func transactionSigningBody(tx Transaction) string {
	var builder strings.Builder
	// The network's name is part of what is signed, so a transfer made for
	// one CVN network is worthless on every other.
	writeField(&builder, "CVN_TX_V2")
	writeField(&builder, Params.Name)
	writeField(&builder, strconv.FormatUint(uint64(tx.Version), 10))
	writeField(&builder, tx.PublicKey)
	writeField(&builder, strconv.FormatInt(tx.Timestamp, 10))
	writeField(&builder, tx.FreeWillOffering.hashText())
	writeField(&builder, tx.Witness)
	writeField(&builder, strconv.Itoa(len(tx.Inputs)))
	for _, input := range tx.Inputs {
		writeField(&builder, input.SourceTxID)
		writeField(&builder, strconv.Itoa(input.Index))
		writeField(&builder, strconv.FormatInt(input.AmountUnits, 10))
	}
	writeField(&builder, strconv.Itoa(len(tx.Outputs)))
	for _, output := range tx.Outputs {
		writeField(&builder, output.Recipient)
		writeField(&builder, output.Amount.hashText())
	}
	return builder.String()
}

// ComputeTransactionID is the only valid ID for a transfer after the fork.
func ComputeTransactionID(tx Transaction) string {
	digest := sha256.Sum256([]byte(transactionSigningBody(tx)))
	return "TX_" + hex.EncodeToString(digest[:])
}

// transactionContentDigest covers every stored field of a transaction,
// signatures included. The block hash is built from these.
func transactionContentDigest(tx Transaction) string {
	var builder strings.Builder
	writeField(&builder, tx.ID)
	writeField(&builder, transactionSigningBody(tx))
	writeField(&builder, tx.Signature)
	// A transaction has no other fields (see checkTransferFormat).
	digest := sha256.Sum256([]byte(builder.String()))
	return hex.EncodeToString(digest[:])
}

// BlockTransactionsDigest is the transaction part of the block hash. It
// covers the full contents of every transaction. (The genesis block's is
// built from its one transaction's ID alone, as it always was.)
func BlockTransactionsDigest(height int64, transactions []Transaction) string {
	var builder strings.Builder
	if IsTxForkHeight(height) {
		builder.WriteString("CVN_BLOCK_TXS_V2|")
		for _, tx := range transactions {
			builder.WriteString(transactionContentDigest(tx))
			builder.WriteByte('-')
		}
	} else {
		for _, tx := range transactions {
			builder.WriteString(tx.ID + "-")
		}
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(builder.String())))
}

func validRecipient(recipient string) bool {
	// A coin can only be made out to a well-formed address. Anything else
	// could never be spent, and a field that took any text would be a place
	// to store data in the chain at no cost.
	return looksLikeWalletAddress(recipient)
}

// CheckTransferStandalone checks everything about a transfer that does not
// need the coin database: shape, ID and signature. It returns the address
// that signed it.
func CheckTransferStandalone(tx Transaction) (string, error) {
	if len(tx.Inputs) == 0 {
		return "", fmt.Errorf("transfer spends no coins")
	}
	if len(tx.Inputs) > TxMaxInputs {
		return "", fmt.Errorf("transfer has %d inputs (limit %d)", len(tx.Inputs), TxMaxInputs)
	}
	if len(tx.Outputs) == 0 || len(tx.Outputs) > TxMaxOutputs {
		return "", fmt.Errorf("transfer has %d outputs (allowed 1-%d)", len(tx.Outputs), TxMaxOutputs)
	}
	if !tx.FreeWillOffering.ValidFee() {
		return "", fmt.Errorf("invalid fee field")
	}
	if math.IsNaN(tx.DataSizeKB) || math.IsInf(tx.DataSizeKB, 0) {
		return "", fmt.Errorf("invalid size field")
	}
	if len(tx.Extra) > 1024 || len(tx.Witness) > TxMaxAddressLength {
		return "", fmt.Errorf("oversized transfer fields")
	}
	if err := checkTransferFormat(tx); err != nil {
		return "", err
	}
	seenInputs := make(map[string]bool, len(tx.Inputs))
	for _, input := range tx.Inputs {
		if input.SourceTxID == "" || input.Index < 0 || len(input.SourceTxID) > 200 || len(input.Signature) > 300 {
			return "", fmt.Errorf("malformed input")
		}
		key := utxoKey(input.SourceTxID, input.Index)
		if seenInputs[key] {
			return "", fmt.Errorf("coin %s listed twice", key)
		}
		seenInputs[key] = true
	}
	for _, output := range tx.Outputs {
		if !validRecipient(output.Recipient) {
			return "", fmt.Errorf("invalid recipient address")
		}
		if !output.Amount.Spendable() || output.Amount.Units() < minimumOutputUnits() {
			return "", fmt.Errorf("an output must be at least %s CVN and no more than can exist", FormatUnits(minimumOutputUnits()))
		}
	}
	if len(tx.PublicKey) != 128 {
		return "", fmt.Errorf("public key must be 128 hex characters")
	}
	senderAddress, err := DeriveAddressFromPublicKey(tx.PublicKey)
	if err != nil {
		return "", err
	}
	if tx.Witness != senderAddress {
		return "", fmt.Errorf("the sender field must hold the sender's address and nothing else")
	}
	if tx.ID != ComputeTransactionID(tx) {
		return "", fmt.Errorf("transfer ID does not match its contents")
	}
	signatureParts := strings.Split(tx.Signature, "|")
	if len(signatureParts) != 2 || len(tx.Signature) > 300 {
		return "", fmt.Errorf("malformed signature")
	}
	if !VerifyTransactionSignature(tx.PublicKey, tx.ID, signatureParts[0], signatureParts[1]) {
		return "", fmt.Errorf("signature does not match the sender's key")
	}
	return senderAddress, nil
}

// checkTransferAgainstCoins checks a transfer against the coin set: every
// input must exist, be unspent (also within this block or mempool, via
// alreadySpent) and belong to the signer, and outputs may not exceed inputs.
// All amounts are whole units and the comparison is exact. It returns the fee
// in units and the coins consumed.
//
// A coin gives its spender its amount and whatever a sweep has set aside on
// it (UTXORecord.SpendUnits). That whole figure is what the input must state
// and what the sender signed for.
func checkTransferAgainstCoins(tx Transaction, lookup utxoLookup, alreadySpent map[string]bool) (int64, []SpentRecord, error) {
	senderAddress, err := CheckTransferStandalone(tx)
	if err != nil {
		return 0, nil, err
	}
	if _, exists := lookup(utxoKey(tx.ID, 0)); exists {
		return 0, nil, fmt.Errorf("transfer %s is already on the chain", tx.ID)
	}
	var inputUnits int64
	consumed := make([]SpentRecord, 0, len(tx.Inputs))
	for _, input := range tx.Inputs {
		key := utxoKey(input.SourceTxID, input.Index)
		if alreadySpent[key] {
			return 0, nil, fmt.Errorf("coin %s is already being spent", key)
		}
		record, exists := lookup(key)
		if !exists {
			return 0, nil, fmt.Errorf("coin %s does not exist or is already spent", key)
		}
		if strings.TrimSpace(record.Recipient) != senderAddress {
			return 0, nil, fmt.Errorf("coin %s does not belong to the signer", key)
		}
		if !record.Amount.ValidFee() || record.HeldUnits < 0 {
			return 0, nil, fmt.Errorf("coin %s has an unusable amount", key)
		}
		worth := record.SpendUnits()
		if input.AmountUnits != worth {
			if record.HeldUnits > 0 {
				return 0, nil, fmt.Errorf("coin %s holds %s CVN and %s CVN set aside for its owner, %s CVN in all, not the %s CVN the sender signed for",
					key, FormatUnits(record.Amount.Units()), FormatUnits(record.HeldUnits), FormatUnits(worth), FormatUnits(input.AmountUnits))
			}
			return 0, nil, fmt.Errorf("coin %s holds %s CVN, not the %s CVN the sender signed for", key, FormatUnits(worth), FormatUnits(input.AmountUnits))
		}
		if inputUnits, err = addUnits(inputUnits, worth); err != nil {
			return 0, nil, err
		}
		consumed = append(consumed, SpentRecord{Key: key, Record: record})
	}
	var outputUnits int64
	for _, output := range tx.Outputs {
		if outputUnits, err = addUnits(outputUnits, output.Amount.Units()); err != nil {
			return 0, nil, err
		}
	}
	if outputUnits > inputUnits {
		return 0, nil, fmt.Errorf("transfer pays out %s but only takes in %s", FormatUnits(outputUnits), FormatUnits(inputUnits))
	}
	// The fee a sender signs is the fee that is taken: no more can leave the
	// sender's coins than they agreed to.
	if tx.FreeWillOffering.Units() != inputUnits-outputUnits {
		return 0, nil, fmt.Errorf("transfer states a fee of %s CVN but leaves %s CVN unaccounted for", FormatUnits(tx.FreeWillOffering.Units()), FormatUnits(inputUnits-outputUnits))
	}
	return inputUnits - outputUnits, consumed, nil
}

// ValidateBlockTransactions applies the transaction rules to every
// transaction in a block. lookup must describe the coin set as it is just
// before this block, and vaultBeforeUnits the vault balance at that point. It
// returns the block's accounting and the coins the block consumes.
func ValidateBlockTransactions(b Block, lookup utxoLookup, vaultBeforeUnits int64) (blockAccounting, []SpentRecord, error) {
	var none blockAccounting
	if len(b.Transactions) == 0 {
		return none, nil, fmt.Errorf("block has no reward transaction")
	}
	if len(b.Transactions) > TxMaxPerBlock {
		return none, nil, fmt.Errorf("block has %d transactions (limit %d)", len(b.Transactions), TxMaxPerBlock)
	}

	coinbase := b.Transactions[0]
	if len(coinbase.Inputs) != 0 {
		return none, nil, fmt.Errorf("reward transaction must not spend coins")
	}
	if !strings.HasPrefix(coinbase.ID, fmt.Sprintf("TX_COINBASE_H%d_", b.Index)) || len(coinbase.ID) > 200 {
		return none, nil, fmt.Errorf("reward transaction ID does not name height %d", b.Index)
	}
	// A reward may pay up to RewardMaxOutputs addresses, each of them once.
	// The reward eventually reaches zero, and a block with no fees then has
	// nothing to pay out, so no output at all is allowed too.
	if len(coinbase.Outputs) > RewardMaxOutputs {
		return none, nil, fmt.Errorf("reward transaction pays %d addresses (limit %d)", len(coinbase.Outputs), RewardMaxOutputs)
	}
	if err := checkRewardFormat(coinbase, b); err != nil {
		return none, nil, err
	}
	if Params.MaxBlockBytes > 0 {
		if size := blockSizeBytes(b); size > Params.MaxBlockBytes {
			return none, nil, fmt.Errorf("block is %d bytes (limit %d)", size, Params.MaxBlockBytes)
		}
	}
	var coinbaseUnits int64
	var err error
	rewarded := make(map[string]bool, len(coinbase.Outputs))
	for _, output := range coinbase.Outputs {
		if !validRecipient(output.Recipient) || !output.Amount.Spendable() {
			return none, nil, fmt.Errorf("invalid reward output")
		}
		// One coin for each address: paying an address twice in one
		// reward would only make more coins of the same amount.
		if rewarded[output.Recipient] {
			return none, nil, fmt.Errorf("reward transaction pays %s twice", output.Recipient)
		}
		rewarded[output.Recipient] = true
		// A reward coin obeys the same minimum as every other coin. What a
		// block cannot pay because of it stays in the vault.
		if output.Amount.Units() < minimumOutputUnits() {
			return none, nil, fmt.Errorf("a reward output must be at least %s CVN", FormatUnits(minimumOutputUnits()))
		}
		if coinbaseUnits, err = addUnits(coinbaseUnits, output.Amount.Units()); err != nil {
			return none, nil, err
		}
	}
	if _, exists := lookup(utxoKey(coinbase.ID, 0)); exists {
		return none, nil, fmt.Errorf("reward transaction ID already used")
	}

	seenIDs := map[string]bool{coinbase.ID: true}
	spentInBlock := make(map[string]bool)
	var totalFeeUnits int64
	var consumed []SpentRecord
	// The transfers that pay a fee are counted and measured as they are
	// checked (see paidTransferLimits). The reward transaction is not a
	// transfer and is in neither figure.
	paidLimit, paidBytesLimit := paidTransferLimits()
	paidCount, paidBytes := 0, 0
	for _, tx := range b.Transactions[1:] {
		if seenIDs[tx.ID] {
			return none, nil, fmt.Errorf("transaction %s appears twice", tx.ID)
		}
		seenIDs[tx.ID] = true
		feeUnits, spent, err := checkTransferAgainstCoins(tx, lookup, spentInBlock)
		if err != nil {
			return none, nil, fmt.Errorf("transfer %.20s rejected: %w", tx.ID, err)
		}
		if feeUnits > 0 {
			// The sum cannot run away: every transfer's size is part of
			// the block's, which is within the size limit where there is
			// one, and a block holds at most TxMaxPerBlock transactions.
			paidCount++
			paidBytes += transactionSizeBytes(tx)
			if paidCount > paidLimit {
				return none, nil, fmt.Errorf("block has more than %d transfers that pay a fee; the rest of a block is for transfers that pay nothing", paidLimit)
			}
			if paidBytesLimit > 0 && paidBytes > paidBytesLimit {
				return none, nil, fmt.Errorf("the transfers in the block that pay a fee measure more than %d bytes; the rest of a block is for transfers that pay nothing", paidBytesLimit)
			}
		}
		for _, record := range spent {
			spentInBlock[record.Key] = true
		}
		if totalFeeUnits, err = addUnits(totalFeeUnits, feeUnits); err != nil {
			return none, nil, err
		}
		consumed = append(consumed, spent...)
	}

	// The reward outputs may pay at most the newly issued reward, the vault's
	// payout for this block, and the transfers' fees. Exact, with no
	// tolerance.
	accounting := accountForBlock(b.Index, totalFeeUnits, vaultBeforeUnits)
	if coinbaseUnits > accounting.MinerAllowanceUnits() {
		return none, nil, fmt.Errorf("reward of %s exceeds the allowed %s", FormatUnits(coinbaseUnits), FormatUnits(accounting.MinerAllowanceUnits()))
	}
	return accounting, consumed, nil
}

// bucketLookup reads coins straight from the utxo bucket.
func bucketLookup(bUTXO *bbolt.Bucket) utxoLookup {
	return bucketLookupNoting(bUTXO, nil)
}

// coinDamage is what one check of a block found wrong with this node's own
// record of a coin: the first coin that is in the file and cannot be read,
// or is recorded with an amount no coin can have.
type coinDamage struct {
	key string
}

func (d *coinDamage) note(key string) {
	if d != nil && d.key == "" {
		d.key = key
	}
}

// found reports whether such a coin was met.
func (d *coinDamage) found() bool { return d != nil && d.key != "" }

// bucketLookupNoting is bucketLookup that also notes, in `damage`, a coin
// that is stored and cannot be read. What it answers about each coin is the
// same with or without the note: a coin that cannot be read is still
// answered as no coin, and a block that spends it is still not accepted.
// The note is there so that whoever checks the block can tell "the block
// spends a coin that does not exist", which is the block's fault, from "this
// node cannot read one of its own coins", which is not (see judgeBlock).
// Without it a node with one damaged coin refused the sound block that spent
// it, said the block was bad, and held it against whoever sent it.
func bucketLookupNoting(bUTXO *bbolt.Bucket, damage *coinDamage) utxoLookup {
	return func(key string) (UTXORecord, bool) {
		raw := bUTXO.Get([]byte(key))
		if raw == nil {
			return UTXORecord{}, false
		}
		var record UTXORecord
		if json.Unmarshal(raw, &record) != nil {
			damage.note(key)
			return UTXORecord{}, false
		}
		// Every coin was checked when it was made. One that reads as having
		// an amount no coin can have was not written that way.
		if !coinRecordSound(record) {
			damage.note(key)
		}
		return record, true
	}
}

// lookupWithBlockUndone describes the coin set as it was before `applied`
// (the block currently at the tip) was stored: coins it created are hidden
// and coins it spent are visible again. Used to judge a competing block at
// the same height.
func lookupWithBlockUndone(dbTx *bbolt.Tx, bUTXO *bbolt.Bucket, applied Block) (utxoLookup, error) {
	return lookupWithBlockUndoneNoting(dbTx, bUTXO, applied, nil)
}

// lookupWithBlockUndoneNoting is lookupWithBlockUndone that also notes a
// coin it could not read (see bucketLookupNoting).
func lookupWithBlockUndoneNoting(dbTx *bbolt.Tx, bUTXO *bbolt.Bucket, applied Block, damage *coinDamage) (utxoLookup, error) {
	created := make(map[string]bool)
	for _, tx := range applied.Transactions {
		for outIdx := range tx.Outputs {
			created[utxoKey(tx.ID, outIdx)] = true
		}
	}
	restored := make(map[string]UTXORecord)
	spent, err := spentRecordsOf(dbTx, applied)
	if err != nil {
		return nil, err
	}
	for _, record := range spent {
		restored[record.Key] = record.Record
	}
	// Coins its sweep changed are seen as they were before it, with
	// whatever was set aside on them then.
	sweptCoins, err := loadSweepRecords(dbTx, applied.Index)
	if err != nil {
		return nil, err
	}
	for _, swept := range sweptCoins {
		restored[swept.Key] = swept.Before
	}
	direct := bucketLookupNoting(bUTXO, damage)
	return func(key string) (UTXORecord, bool) {
		if record, ok := restored[key]; ok {
			return record, true
		}
		if created[key] {
			return UTXORecord{}, false
		}
		return direct(key)
	}, nil
}

func undoKey(height int64) []byte {
	return []byte(fmt.Sprintf("%016d", height))
}

// loadUndoRecords returns the coins the block at `height` spent, as they
// were: nothing if it spent none. A record that is there and cannot be read
// is an error, for the reason given at loadSweepRecords.
func loadUndoRecords(dbTx *bbolt.Tx, height int64) ([]SpentRecord, error) {
	bUndo := dbTx.Bucket(undoBucket)
	if bUndo == nil {
		return nil, nil
	}
	raw := bUndo.Get(undoKey(height))
	if raw == nil {
		return nil, nil
	}
	var records []SpentRecord
	if err := json.Unmarshal(raw, &records); err != nil {
		return nil, fmt.Errorf("the record of the coins block #%d spent cannot be read: this node's database is damaged", height)
	}
	for _, record := range records {
		if !coinRecordSound(record.Record) {
			return nil, fmt.Errorf("the record of the coins block #%d spent holds a coin whose amount cannot be read: this node's database is damaged", height)
		}
	}
	return records, nil
}

// coinRecordSound reports whether a coin kept in a record can be put back
// as it is: its amount is an amount, and what is set aside on it is no less
// than nought and no more than can exist. An amount that is not written as
// an amount is read without an error, as an amount that is not valid, and
// would be written back as nought, so a record is asked this before any coin
// in it is used.
func coinRecordSound(coin UTXORecord) bool {
	return coin.Amount.ValidFee() && coin.HeldUnits >= 0 && coin.HeldUnits <= MaxAmountUnits
}

// spentRecordsOf returns the coins `block` spent, as they were, and holds
// the record to the block: it must list the coins the block's transfers
// name, every one of them, in the same order, and no other. A block names
// the coins it spends, and its identifier covers that, so a record that has
// gone missing, lost a coin or gained one is found out here and is never
// taken for the truth. Without this a block whose record was gone would be
// removed and the coins it spent never put back (outside review, round 10,
// second look, finding 1).
//
// What it cannot tell is whether a coin in the record is written as it was
// (its owner, its amount): no identifier covers that. Working a chain file
// out again from its blocks does (replayChainFile).
func spentRecordsOf(dbTx *bbolt.Tx, block Block) ([]SpentRecord, error) {
	spent, err := loadUndoRecords(dbTx, block.Index)
	if err != nil {
		return nil, err
	}
	damaged := fmt.Errorf("the record of the coins block #%d spent is missing or is not the coins the block names: this node's database is damaged", block.Index)
	at := 0
	for txIdx, transfer := range block.Transactions {
		if txIdx == 0 {
			continue // the reward spends nothing
		}
		for _, input := range transfer.Inputs {
			if at >= len(spent) || spent[at].Key != utxoKey(input.SourceTxID, input.Index) {
				return nil, damaged
			}
			at++
		}
	}
	if at != len(spent) {
		return nil, damaged
	}
	return spent, nil
}

func storeUndoRecords(dbTx *bbolt.Tx, height int64, records []SpentRecord) error {
	bUndo, err := dbTx.CreateBucketIfNotExists(undoBucket)
	if err != nil {
		return err
	}
	if len(records) == 0 {
		return bUndo.Delete(undoKey(height))
	}
	raw, err := json.Marshal(records)
	if err != nil {
		return err
	}
	return bUndo.Put(undoKey(height), raw)
}

// undoBlockCoinChanges reverses what storing `block` did to the coin set:
// coins its sweep touched are restored, the coins it created are removed and
// the coins it spent are put back.
// Must run inside the write transaction that removes or replaces the block.
//
// It returns an error if a record it needs is missing, cannot be read or
// does not fit the block, or a coin cannot be written. The caller must then
// give up the whole write: a block half undone leaves coins that belong to
// no chain (outside review, round 10, finding 2).
func undoBlockCoinChanges(dbTx *bbolt.Tx, bUTXO *bbolt.Bucket, block Block) error {
	// Read first, so that nothing has been changed if the record is damaged.
	spent, err := spentRecordsOf(dbTx, block)
	if err != nil {
		return err
	}
	// The sweep was the last thing the block did, so it is undone first.
	if err := undoSweep(dbTx, bUTXO, block.Index); err != nil {
		return err
	}
	for _, tx := range block.Transactions {
		for outIdx := range tx.Outputs {
			if err := bUTXO.Delete([]byte(utxoKey(tx.ID, outIdx))); err != nil {
				return err
			}
		}
	}
	for _, record := range spent {
		raw, err := json.Marshal(record.Record)
		if err != nil {
			return err
		}
		if err := bUTXO.Put([]byte(record.Key), raw); err != nil {
			return err
		}
	}
	if bUndo := dbTx.Bucket(undoBucket); bUndo != nil {
		return bUndo.Delete(undoKey(block.Index))
	}
	return nil
}

// ---------------------------------------------------------------------------
// Mempool
// ---------------------------------------------------------------------------

// MempoolMaxTransactions is how many transfers a node keeps waiting. A
// variable so tests can make the pool small.
var MempoolMaxTransactions = 5000

// MempoolMaxAge is how long a transfer may wait before it is dropped.
const MempoolMaxAge = 2 * time.Hour

var mempoolArrival = make(map[string]time.Time) // guarded by MempoolMatrix's lock

// AdmitTransactionToMempool is the only way a transfer enters the mempool.
// It applies the same checks a block would, against the current coin set and
// against transfers already waiting, so junk never gets stored or gossiped.
func AdmitTransactionToMempool(tx Transaction) error {
	if _, err := CheckTransferStandalone(tx); err != nil {
		return err
	}
	if GlobalBoltEngine == nil {
		return fmt.Errorf("node is not ready")
	}
	nextHeight := GetLatestBlockInternal().Index + 1

	MempoolMatrix.Lock()
	defer MempoolMatrix.Unlock()
	if MempoolMatrix.Transactions == nil {
		MempoolMatrix.Transactions = make(map[string]Transaction)
	}
	if _, known := MempoolMatrix.Transactions[tx.ID]; known {
		return fmt.Errorf("already known")
	}
	if budget := blockTransferBudgetBytes(); budget > 0 && transactionSizeBytes(tx) > budget {
		return fmt.Errorf("transfer is %d bytes, more than a block can hold (%d)", transactionSizeBytes(tx), budget)
	}
	// Which waiting transfers spend a coin this one spends? Coins belong to
	// one key, so any such transfer is the same owner's.
	wanted := make(map[string]bool, len(tx.Inputs))
	for _, input := range tx.Inputs {
		wanted[utxoKey(input.SourceTxID, input.Index)] = true
	}
	replaced := make(map[string]bool)
	pendingSpends := make(map[string]bool)
	for id, waiting := range MempoolMatrix.Transactions {
		conflicts := false
		for _, input := range waiting.Inputs {
			if wanted[utxoKey(input.SourceTxID, input.Index)] {
				conflicts = true
				break
			}
		}
		if conflicts {
			replaced[id] = true
			continue
		}
		for _, input := range waiting.Inputs {
			pendingSpends[utxoKey(input.SourceTxID, input.Index)] = true
		}
	}
	var checkErr error
	var feeUnits int64
	var spent []SpentRecord
	_ = GlobalBoltEngine.View(func(dbTx *bbolt.Tx) error {
		bUTXO := dbTx.Bucket(utxoBucket)
		if bUTXO == nil {
			checkErr = fmt.Errorf("coin database missing")
			return nil
		}
		feeUnits, spent, checkErr = checkTransferAgainstCoins(tx, bucketLookup(bUTXO), pendingSpends)
		return nil
	})
	if checkErr != nil {
		return checkErr
	}
	// An owner may replace their own waiting transfer with one that pays
	// more. Without this, someone whose transfer is stuck, or was dropped by
	// other nodes, could not offer a higher fee: their own node would still
	// hold the old one and refuse the new one as a double spend.
	if len(replaced) > 0 {
		var replacedFees int64
		for id := range replaced {
			replacedFees += mempoolEntries[id].fee
		}
		if feeUnits <= replacedFees {
			return fmt.Errorf("these coins are already being spent by a waiting transfer; to replace it, pay a higher fee than its %s CVN", FormatUnits(replacedFees))
		}
		for id := range replaced {
			removeFromMempoolLocked(id)
		}
	}
	entry := mempoolEntry{fee: feeUnits}
	if feeUnits == 0 && sweepEnabled() {
		entry.settled = mempoolCandidate{spent: spent}.spendsOnlySettledCoins(nextHeight)
	}
	if len(MempoolMatrix.Transactions) >= MempoolMaxTransactions && !makeRoomInMempool(entry) {
		return fmt.Errorf("mempool is full; a transfer paying a higher fee than the lowest one waiting would be taken")
	}
	MempoolMatrix.Transactions[tx.ID] = tx
	mempoolArrival[tx.ID] = time.Now()
	mempoolEntries[tx.ID] = entry
	return nil
}

// mempoolEntry is what the pool remembers about a waiting transfer besides
// the transfer itself.
type mempoolEntry struct {
	fee int64
	// settled is true for a fee-less transfer whose coins are all old enough
	// for a miner's free lane (see freeLaneMinAgeBlocks).
	settled bool
}

// mempoolEntries is guarded by MempoolMatrix's lock.
var mempoolEntries = make(map[string]mempoolEntry)

// mempoolFreeShare is the part of the pool kept for fee-less transfers of
// settled coins: one place in this many, matching the miner's free lane.
const mempoolFreeShare = 5

// removeFromMempoolLocked forgets a waiting transfer. The caller holds
// MempoolMatrix's lock.
func removeFromMempoolLocked(id string) {
	delete(MempoolMatrix.Transactions, id)
	delete(mempoolArrival, id)
	delete(mempoolEntries, id)
}

// makeRoomInMempool removes one waiting transfer to make room for a new one,
// and reports whether it did. The caller holds MempoolMatrix's lock.
//
// A full pool must not turn everything away, or anyone could keep it full of
// fee-less transfers and shut everyone else out for nothing. Nor may the
// smallest possible fee sweep every fee-less transfer out, or "zero is
// allowed" would mean nothing. So:
//
//   - A transfer that has waited too long goes first, whatever arrives.
//   - A fee-less transfer of young coins has no claim: it never pushes
//     anything out, and is the first to go.
//   - A fifth of the pool is kept for fee-less transfers of settled coins.
//     While they hold less than that, one of them takes the place of the
//     cheapest paying transfer; while they hold more, a paying transfer
//     takes the place of the newest of them.
//   - Otherwise a paying transfer takes the place of a cheaper paying one.
func makeRoomInMempool(incoming mempoolEntry) bool {
	type pick struct {
		id      string
		arrived time.Time
		fee     int64
		found   bool
	}
	var expired, newestYoung, newestSettled, cheapestPaid pick
	settledCount := 0
	for id := range MempoolMatrix.Transactions {
		entry, arrived := mempoolEntries[id], mempoolArrival[id]
		if time.Since(arrived) > MempoolMaxAge {
			expired = pick{id: id, found: true}
			break
		}
		later := func(p pick) bool {
			return !p.found || arrived.After(p.arrived) || (arrived.Equal(p.arrived) && id > p.id)
		}
		switch {
		case entry.fee > 0:
			if !cheapestPaid.found || entry.fee < cheapestPaid.fee || (entry.fee == cheapestPaid.fee && later(cheapestPaid)) {
				cheapestPaid = pick{id, arrived, entry.fee, true}
			}
		case entry.settled:
			settledCount++
			if later(newestSettled) {
				newestSettled = pick{id, arrived, 0, true}
			}
		default:
			if later(newestYoung) {
				newestYoung = pick{id, arrived, 0, true}
			}
		}
	}
	reserved := MempoolMaxTransactions / mempoolFreeShare
	var victim pick
	switch {
	case expired.found:
		victim = expired
	case incoming.fee == 0 && !incoming.settled:
		// no claim on anyone's place
	case newestYoung.found:
		victim = newestYoung
	case incoming.fee == 0:
		if settledCount < reserved {
			victim = cheapestPaid
		}
	case newestSettled.found && settledCount > reserved:
		victim = newestSettled
	case cheapestPaid.found && cheapestPaid.fee < incoming.fee:
		victim = cheapestPaid
	}
	if !victim.found {
		return false
	}
	removeFromMempoolLocked(victim.id)
	return true
}

// MempoolPendingSpends lists coins that waiting transfers are about to spend.
func MempoolPendingSpends() map[string]bool {
	pending := make(map[string]bool)
	MempoolMatrix.RLock()
	for _, waiting := range MempoolMatrix.Transactions {
		for _, input := range waiting.Inputs {
			pending[utxoKey(input.SourceTxID, input.Index)] = true
		}
	}
	MempoolMatrix.RUnlock()
	return pending
}

// HOW A MINER FILLS A BLOCK
//
// One thing here is a rule of the network: the transfers that pay a fee may
// take at most four fifths of a block (see paidTransferLimits). Everything
// else is the behaviour of this program's miner. Which transfers go into a
// block is the miner's choice, and what it left out cannot be seen from the
// block.
//
// A block's transfer slots, and its bytes, are split into two lanes.
//
//   - The paid lane, four fifths of the room a miner has for transfers:
//     transfers that pay a fee, highest fee first.
//   - The free lane, one fifth: transfers that pay no fee, longest-waiting
//     first, and only if every coin they spend is at least a day old
//     (freeLaneMinAgeBlocks). The age condition stops the free lane being
//     used to flood the chain by passing the same coins back and forth.
//
// Room the paid lane does not use goes to free transfers. Room the free lane
// does not use goes to paying transfers only as far as the rule allows:
// never more than 400 of them in a block, nor more than four fifths of its
// bytes. Whatever is still free after that takes fee-less transfers of
// younger coins, so that on a quiet network every transfer confirms in the
// next block, as it always has. With many paying transfers waiting and no
// free ones, the last fifth of the block stays empty.
//
// The free lane needs coin ages, which only networks with the Sabbatical
// sweep record. On other networks blocks are filled highest fee first,
// within the same rule.

// freeLaneShare is the part of the room for transfers that this program's
// miner keeps for fee-less transfers of settled coins: one in this many
// slots and bytes. It is the same share the rule keeps from paying
// transfers.
const freeLaneShare = freeShareOfBlock

// freeLaneMinAgeBlocks is how old every coin a fee-less transfer spends must
// be for the free lane: one day of blocks. A variable so tests can shorten it.
var freeLaneMinAgeBlocks = int64(1920)

// mempoolCandidate is a waiting transfer that is valid on the current chain.
type mempoolCandidate struct {
	tx      Transaction
	fee     int64
	spent   []SpentRecord
	arrived time.Time
	size    int
}

// spendsOnlySettledCoins reports whether every coin the transfer spends is
// at least freeLaneMinAgeBlocks old at the given height.
func (c mempoolCandidate) spendsOnlySettledCoins(height int64) bool {
	for _, record := range c.spent {
		if height-record.Record.Age < freeLaneMinAgeBlocks {
			return false
		}
	}
	return true
}

// SelectMempoolTransactionsForBlock returns the waiting transfers a miner
// puts in its next block, at most `limit` of them, with their total fee in
// units. Transfers that have become invalid (confirmed, double-spent or too
// old) are dropped from the mempool on the way.
func SelectMempoolTransactionsForBlock(limit int) ([]Transaction, int64) {
	if GlobalBoltEngine == nil {
		return nil, 0
	}
	nextHeight := GetLatestBlockInternal().Index + 1
	MempoolMatrix.Lock()
	defer MempoolMatrix.Unlock()
	if len(MempoolMatrix.Transactions) == 0 {
		return nil, 0
	}

	var candidates []mempoolCandidate
	_ = GlobalBoltEngine.View(func(dbTx *bbolt.Tx) error {
		bUTXO := dbTx.Bucket(utxoBucket)
		if bUTXO == nil {
			return nil
		}
		lookup := bucketLookup(bUTXO)
		for id, tx := range MempoolMatrix.Transactions {
			if time.Since(mempoolArrival[id]) > MempoolMaxAge {
				delete(MempoolMatrix.Transactions, id)
				delete(mempoolArrival, id)
				delete(mempoolEntries, id)
				continue
			}
			fee, spent, err := checkTransferAgainstCoins(tx, lookup, nil)
			if err != nil {
				delete(MempoolMatrix.Transactions, id)
				delete(mempoolArrival, id)
				delete(mempoolEntries, id)
				continue
			}
			candidates = append(candidates, mempoolCandidate{tx: tx, fee: fee, spent: spent, arrived: mempoolArrival[id], size: transactionSizeBytes(tx)})
		}
		return nil
	})
	return fillBlockFromCandidates(candidates, limit, blockTransferBudgetBytes(), nextHeight, sweepEnabled())
}

// selectionLife is how long one choice of transfers is reused for the same
// tip.
const selectionLife = 5 * time.Second

var selectionCache struct {
	sync.Mutex
	tipHash string
	limit   int
	made    time.Time
	chosen  []Transaction
	fee     int64
}

// selectionForTip returns the transfers to put in a block on top of the
// given tip. Choosing them means checking every waiting transfer against the
// coin set, so it is done once per tip (and again every few seconds, to pick
// up new arrivals) and shared: every mining thread used to do it for itself,
// one after another, and with a full pool the last thread had barely started
// hashing before the next block arrived.
func selectionForTip(tipHash string, limit int) ([]Transaction, int64) {
	selectionCache.Lock()
	defer selectionCache.Unlock()
	if selectionCache.tipHash != tipHash || selectionCache.limit != limit || time.Since(selectionCache.made) > selectionLife {
		selectionCache.chosen, selectionCache.fee = SelectMempoolTransactionsForBlock(limit)
		selectionCache.tipHash, selectionCache.limit, selectionCache.made = tipHash, limit, time.Now()
	}
	return append([]Transaction(nil), selectionCache.chosen...), selectionCache.fee
}

// fillBlockFromCandidates chooses which of the valid waiting transfers go
// into a block of at most `limit` transfers and `budgetBytes` bytes (zero
// meaning no byte limit). With `lanes` off it is highest fee first. However
// it is called, it never chooses more paying transfers, or more bytes of
// them, than a block may hold by rule.
func fillBlockFromCandidates(candidates []mempoolCandidate, limit, budgetBytes int, nextHeight int64, lanes bool) ([]Transaction, int64) {
	var paid, freeSettled, freeYoung []mempoolCandidate
	for _, entry := range candidates {
		switch {
		case entry.fee > 0 || !lanes:
			paid = append(paid, entry)
		case entry.spendsOnlySettledCoins(nextHeight):
			freeSettled = append(freeSettled, entry)
		default:
			freeYoung = append(freeYoung, entry)
		}
	}
	sort.Slice(paid, func(i, j int) bool {
		if paid[i].fee != paid[j].fee {
			return paid[i].fee > paid[j].fee
		}
		return paid[i].tx.ID < paid[j].tx.ID
	})
	longestWaitingFirst := func(list []mempoolCandidate) {
		sort.Slice(list, func(i, j int) bool {
			if !list[i].arrived.Equal(list[j].arrived) {
				return list[i].arrived.Before(list[j].arrived)
			}
			return list[i].tx.ID < list[j].tx.ID
		})
	}
	longestWaitingFirst(freeSettled)
	longestWaitingFirst(freeYoung)

	var selected []Transaction
	var totalFeeUnits int64
	usedBytes := 0
	chosen := make(map[string]bool)
	taken := make(map[string]bool)
	// What the rule allows of transfers that pay, and how much of it the
	// block holds so far.
	paidLimit, paidBytesLimit := paidTransferLimits()
	paidCount, paidBytes := 0, 0
	// fill adds transfers from a list until the block holds countLimit
	// transfers; one that would take it past byteLimit is passed over, since
	// a smaller one further down may still fit. A transfer that pays, and
	// would take the paying part of the block past what the rule allows, is
	// passed over in the same way: the list goes on, because a free
	// transfer behind it may still go in. Whether a transfer pays is told
	// by its own fee, never by which list it stands in.
	fill := func(list []mempoolCandidate, countLimit, byteLimit int) {
		for _, entry := range list {
			if len(selected) >= countLimit {
				return
			}
			if chosen[entry.tx.ID] || (byteLimit > 0 && usedBytes+entry.size > byteLimit) {
				continue
			}
			if entry.fee > 0 && (paidCount >= paidLimit || (paidBytesLimit > 0 && paidBytes+entry.size > paidBytesLimit)) {
				continue
			}
			conflict := false
			for _, record := range entry.spent {
				if taken[record.Key] {
					conflict = true
					break
				}
			}
			if conflict {
				continue
			}
			for _, record := range entry.spent {
				taken[record.Key] = true
			}
			chosen[entry.tx.ID] = true
			selected = append(selected, entry.tx)
			totalFeeUnits += entry.fee
			usedBytes += entry.size
			if entry.fee > 0 {
				paidCount++
				paidBytes += entry.size
			}
		}
	}
	if !lanes {
		fill(paid, limit, budgetBytes)
		return selected, totalFeeUnits
	}
	fill(paid, limit-limit/freeLaneShare, budgetBytes-budgetBytes/freeLaneShare) // the paid lane
	fill(freeSettled, limit, budgetBytes)                                        // the free lane, plus what the paid lane left
	fill(paid, limit, budgetBytes)                                               // paid transfers into what the free lane left, as far as the rule allows
	fill(freeYoung, limit, budgetBytes)                                          // anything still free
	return selected, totalFeeUnits
}

// RemoveConfirmedFromMempool drops transfers a stored block has included.
func RemoveConfirmedFromMempool(block Block) {
	if len(block.Transactions) <= 1 {
		return
	}
	MempoolMatrix.Lock()
	for _, tx := range block.Transactions[1:] {
		delete(MempoolMatrix.Transactions, tx.ID)
		delete(mempoolArrival, tx.ID)
		delete(mempoolEntries, tx.ID)
	}
	MempoolMatrix.Unlock()
}

// ---------------------------------------------------------------------------
// Wallet helpers
// ---------------------------------------------------------------------------

// SpendableCoin is one unspent output owned by an address.
type SpendableCoin struct {
	TxID  string `json:"tx_id"`
	Index int    `json:"output_index"`
	// Amount is what spending the coin gives: its amount and anything a
	// sweep has set aside on it. It is the figure a transfer must state.
	Amount Amount `json:"amount"`
	// HeldUnits is the part of Amount that a sweep has set aside on the
	// coin. It is its owner's until the block named by SweepAt; spending
	// the coin before the end of that block takes it back.
	HeldUnits int64 `json:"held_units,omitempty"`
	// SweepAt is the block at whose end the sweep will next change this
	// coin if it has not been spent by then: what is set aside goes to the
	// vault, and a fifth of the rest is set aside, or all of it if it is
	// too small to lose a fifth. It is 0 only on a network that does not
	// sweep (see nextSweepHeight).
	SweepAt int64 `json:"sweep_at,omitempty"`
}

// ListSpendableCoins returns the unspent coins of an address, leaving out
// any that a waiting transfer is already spending.
func ListSpendableCoins(address string) []SpendableCoin {
	address = strings.TrimSpace(address)
	coins := make([]SpendableCoin, 0)
	if GlobalBoltEngine == nil || address == "" {
		return coins
	}
	pending := MempoolPendingSpends()
	_ = GlobalBoltEngine.View(func(dbTx *bbolt.Tx) error {
		bUTXO := dbTx.Bucket(utxoBucket)
		if bUTXO == nil {
			return nil
		}
		cursor := bUTXO.Cursor()
		for k, v := cursor.First(); k != nil; k, v = cursor.Next() {
			var record UTXORecord
			// What counts is what spending the coin gives. A coin a sweep
			// has set aside whole has an amount of nought and is still its
			// owner's to spend.
			if json.Unmarshal(v, &record) != nil || strings.TrimSpace(record.Recipient) != address || !coinRecordSound(record) || !UnitsAmount(record.SpendUnits()).Spendable() {
				continue
			}
			key := string(k)
			if pending[key] {
				continue
			}
			separator := strings.LastIndex(key, "_")
			if separator <= 0 {
				continue
			}
			index, err := strconv.Atoi(key[separator+1:])
			if err != nil {
				continue
			}
			coins = append(coins, SpendableCoin{TxID: key[:separator], Index: index, Amount: UnitsAmount(record.SpendUnits()), HeldUnits: record.HeldUnits, SweepAt: nextSweepHeight(record)})
		}
		return nil
	})
	sort.Slice(coins, func(i, j int) bool {
		if coins[i].Amount.Units() != coins[j].Amount.Units() {
			return coins[i].Amount.Units() > coins[j].Amount.Units()
		}
		return coins[i].TxID < coins[j].TxID
	})
	return coins
}

// BuildSignedTransfer assembles and signs a transfer that pays amountUnits to
// `recipient` plus feeUnits to the miner, returning change to the sender. All
// amounts are whole units.
func BuildSignedTransfer(privateKeyHex, publicKeyHex, recipient string, amountUnits, feeUnits int64, coins []SpendableCoin) (Transaction, error) {
	recipient = strings.TrimSpace(recipient)
	if !validRecipient(recipient) {
		return Transaction{}, fmt.Errorf("invalid recipient address")
	}
	if amountUnits < minimumOutputUnits() {
		return Transaction{}, fmt.Errorf("amount must be at least %s CVN", FormatUnits(minimumOutputUnits()))
	}
	if feeUnits < 0 {
		return Transaction{}, fmt.Errorf("fee cannot be negative")
	}
	senderAddress, err := DeriveAddressFromPublicKey(publicKeyHex)
	if err != nil {
		return Transaction{}, err
	}
	requiredUnits, err := addUnits(amountUnits, feeUnits)
	if err != nil {
		return Transaction{}, err
	}
	var inputs []UTXOInput
	var gatheredUnits int64
	for _, coin := range coins {
		if len(inputs) >= TxMaxInputs {
			break
		}
		if !coin.Amount.Spendable() {
			continue
		}
		inputs = append(inputs, walletInput(coin))
		gatheredUnits += coin.Amount.Units()
		if gatheredUnits >= requiredUnits {
			break
		}
	}
	if gatheredUnits < requiredUnits {
		if len(inputs) >= TxMaxInputs {
			return Transaction{}, fmt.Errorf("this amount needs more than %d coins in one transfer; the largest %d add up to %s CVN, so send it in smaller parts", TxMaxInputs, TxMaxInputs, FormatUnits(gatheredUnits))
		}
		return Transaction{}, fmt.Errorf("not enough coins are ready to spend: this needs %s CVN and %s CVN are ready. "+
			"If you have just combined your coins or sent a transfer, your coins are tied up in it until the next block confirms it, usually within a minute or two. "+
			"Your balance is not lost; try again after the next block", FormatUnits(requiredUnits), FormatUnits(gatheredUnits))
	}
	outputs := []UTXOOutput{{Recipient: recipient, Amount: UnitsAmount(amountUnits)}}
	// Change too small to be a valid output is left for the miner as part of
	// the fee, so the wallet never builds a transfer the network would refuse.
	if changeUnits := gatheredUnits - requiredUnits; changeUnits >= minimumOutputUnits() {
		outputs = append(outputs, UTXOOutput{Recipient: senderAddress, Amount: UnitsAmount(changeUnits)})
	} else {
		feeUnits += changeUnits
	}
	return signTransfer(privateKeyHex, publicKeyHex, senderAddress, inputs, outputs, feeUnits)
}

// walletInput names a coin to spend and states its amount, which the sender
// signs.
func walletInput(coin SpendableCoin) UTXOInput {
	return UTXOInput{SourceTxID: coin.TxID, Index: coin.Index, AmountUnits: coin.Amount.Units()}
}

// signTransfer turns chosen inputs and outputs into a signed transfer.
func signTransfer(privateKeyHex, publicKeyHex, senderAddress string, inputs []UTXOInput, outputs []UTXOOutput, feeUnits int64) (Transaction, error) {
	tx := Transaction{
		Version:          1,
		Inputs:           inputs,
		Outputs:          outputs,
		PublicKey:        publicKeyHex,
		Timestamp:        time.Now().Unix(),
		FreeWillOffering: UnitsAmount(feeUnits),
		Witness:          senderAddress,
	}
	tx.ID = ComputeTransactionID(tx)
	r, s, err := SignTransactionPayload(privateKeyHex, tx.ID)
	if err != nil {
		return Transaction{}, err
	}
	tx.Signature = r + "|" + s
	if _, err := CheckTransferStandalone(tx); err != nil {
		return Transaction{}, fmt.Errorf("keys do not produce a valid signature: %w", err)
	}
	return tx, nil
}

// walletNodeGateways are the nodes a wallet asks, in order: the node on this
// machine first, then the public seeds.
func walletNodeGateways() []string {
	return append(localSyncURLs(), seedSyncURLs()...)
}

// FetchSpendableCoinsOverHTTP asks a node for an address's unspent coins and
// returns them with the node that answered.
func FetchSpendableCoinsOverHTTP(address string) ([]SpendableCoin, string, error) {
	client := &http.Client{Timeout: 6 * time.Second}
	tooLong := false
	for _, gateway := range walletNodeGateways() {
		resp, err := client.Get(gateway + "/utxos?address=" + strings.TrimSpace(address))
		if err != nil {
			continue
		}
		if resp.StatusCode != http.StatusOK {
			// A node that has not updated yet does not offer this lookup.
			resp.Body.Close()
			continue
		}
		var coins []SpendableCoin
		decodeErr := decodeAnswerWithin(resp.Body, coinListLimitBytes, &coins)
		resp.Body.Close()
		if decodeErr == errAnswerTooLarge {
			tooLong = true
		}
		if decodeErr != nil {
			continue
		}
		return coins, gateway, nil
	}
	if tooLong {
		return nil, "", fmt.Errorf("a node's list of this address's coins was longer than the wallet reads (%d MB, or %d coins), and no other node answered. Nothing was sent", coinListLimitBytes>>20, answerListItemsAtMost)
	}
	return nil, "", fmt.Errorf("no updated node answered; start your node or check your connection")
}

// SubmitTransferOverHTTP hands a signed transfer to a node's mempool.
func SubmitTransferOverHTTP(gateway string, tx Transaction) error {
	payload, err := json.Marshal(tx)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 8 * time.Second}
	resp, err := client.Post(gateway+"/transaction", "application/json", bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("could not reach the node: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusCreated || resp.StatusCode == http.StatusOK {
		return nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	var reply map[string]string
	if json.Unmarshal(body, &reply) == nil && reply["error"] != "" {
		return fmt.Errorf("node refused the transfer: %s", reply["error"])
	}
	return fmt.Errorf("node refused the transfer (status %d)", resp.StatusCode)
}

// SendTransferFromWallet builds, signs and submits a transfer in one step.
func SendTransferFromWallet(privateKeyHex, publicKeyHex, recipient string, amountUnits, feeUnits int64) (Transaction, error) {
	// The rules let coins be sent to any text at all, and coins sent to
	// something that is not a wallet address are gone for good. A wallet
	// does not let its user do that by accident.
	if recipient = strings.TrimSpace(recipient); !looksLikeWalletAddress(recipient) {
		return Transaction{}, fmt.Errorf("%q is not a CVN wallet address on this network. An address is %s. Check it against the one you were given, character by character. Nothing was sent", recipient, addressFormDescription())
	}
	senderAddress, err := DeriveAddressFromPublicKey(strings.TrimSpace(publicKeyHex))
	if err != nil {
		return Transaction{}, err
	}
	coins, gateway, err := FetchSpendableCoinsOverHTTP(senderAddress)
	if err != nil {
		return Transaction{}, err
	}
	tx, err := BuildSignedTransfer(strings.TrimSpace(privateKeyHex), strings.TrimSpace(publicKeyHex), recipient, amountUnits, feeUnits, coins)
	if err != nil {
		return Transaction{}, err
	}
	if err := SubmitTransferOverHTTP(gateway, tx); err != nil {
		return Transaction{}, err
	}
	return tx, nil
}
