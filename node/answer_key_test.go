//go:build answerkey

package node

// THE ANSWER KEY
//
// This file is not part of the program. It is left out of every ordinary
// build and every ordinary test run, and is built only when asked for by
// name (see below).
//
// It writes down, as plain files, what this program answers to a fixed set
// of questions: the text a block or a transfer is hashed from, identifiers,
// verdicts on addresses and signatures, the next difficulty, rewards, and a
// small chain with the coins as they stand after every block.
//
// A second program written to the same rules reads those files and must give
// the same answers to the last character. Where this program does something
// odd, the odd answer is what is written down: the files record what the
// program does, not what it was meant to do.
//
// Everything here is fixed. The keys come from fixed phrases, signatures are
// the kind that come out the same every time, and dates are counted from the
// network's first block. Running it twice on the same code gives the same
// files, so a change in a file is a change in what the program answers.
//
// To write the files:
//
//	CVN_ANSWER_KEY_DIR=FOLDER go test -tags answerkey -run TestWriteTheAnswerKey -count=1 ./node/

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/asn1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"

	"go.etcd.io/bbolt"

	"cvn_node/internal/randomx"
)

func TestWriteTheAnswerKey(t *testing.T) {
	// A development network reads three settings from the environment. The
	// answers must not depend on what this machine happens to have set.
	for _, name := range []string{"CVN_DEVNET_SWEEP_BLOCKS", "CVN_DEVNET_VAULT_BLOCKS", "CVN_DEVNET_ANCHOR_HEIGHT"} {
		t.Setenv(name, "")
	}
	onNetwork(t, "devnet")
	writeAmountAnswers(t)
	writeAddressAnswers(t)
	writeSignatureAnswers(t)
	writeTransferAnswers(t)
	writeBlockAnswers(t)
	writeDifficultyAnswers(t)
	writeEconomicsAnswers(t)
	writeProofOfWorkAnswers(t)
	writeBitcoinAnswers(t)
	writeGenesisAnswers(t)
	writeSmallChainAnswers(t)
	writeAnchoredChainAnswers(t)
	writeReplacedChainAnswers(t)
	writeBranchKeyAnswers(t)
}

// TestWriteTheStateOfACopiedChain takes a chain copied out of a running node
// (tools/export_chain.py, beside the second program) and goes through it the
// way a node that downloads it does: every block is judged against every
// rule, RandomX included, and stored. It writes down what the rules keep at
// every 500th block and at the last one, so that a second program going
// through the same blocks has something to compare its own figures with.
//
//	CVN_COPIED_CHAIN_DIR=FOLDER go test -tags answerkey -run TestWriteTheStateOfACopiedChain -count=1 -timeout 60m ./node/
func TestWriteTheStateOfACopiedChain(t *testing.T) {
	dir := os.Getenv("CVN_COPIED_CHAIN_DIR")
	if dir == "" {
		t.Fatal("set CVN_COPIED_CHAIN_DIR to the folder the chain was copied to")
	}
	var manifest struct {
		Network      string `json:"network"`
		AnchorHeight int64  `json:"bitcoin_anchor_height"`
		AnchorHeader string `json:"bitcoin_anchor_header"`
		LastHeight   int64  `json:"last_height"`
		LastHash     string `json:"last_hash"`
		GenesisHash  string `json:"genesis_hash"`
		Files        []struct {
			File   string `json:"file"`
			SHA256 string `json:"sha256"`
		} `json:"files"`
	}
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Network != devnetParams.Name {
		t.Fatalf("this goes through a copy of the %s network only; the copy is of %q", devnetParams.Name, manifest.Network)
	}
	for _, name := range []string{"CVN_DEVNET_SWEEP_BLOCKS", "CVN_DEVNET_VAULT_BLOCKS", "CVN_DEVNET_ANCHOR_HEIGHT"} {
		t.Setenv(name, "")
	}
	if manifest.AnchorHeight > 0 {
		t.Setenv("CVN_DEVNET_ANCHOR_HEIGHT", fmt.Sprint(manifest.AnchorHeight))
	}
	startTestChain(t, manifest.Network, func() {
		// startTestChain puts a fast hash in the place of RandomX. A real
		// chain was mined with RandomX and is checked with it.
		Params.PowSchedule = devnetParams.PowSchedule
		Params.HeartbeatInitialDifficulty = devnetParams.HeartbeatInitialDifficulty
		if err := resolveGenesisAnchor([]string{"--genesis-anchor", manifest.AnchorHeader}); err != nil {
			t.Fatal(err)
		}
	})
	if own := GetLatestBlockInternal(); own.Index != 0 || own.Hash != manifest.GenesisHash {
		t.Fatalf("this program's first block is %s and the copied chain's is %s: they are not the same network", own.Hash, manifest.GenesisHash)
	}

	type settings struct {
		Name               string          `json:"name"`
		BitcoinHeight      int64           `json:"bitcoin_anchor_height"`
		BitcoinHeader      string          `json:"bitcoin_anchor_header"`
		GenesisTimestamp   int64           `json:"genesis_timestamp"`
		GenesisStatement   string          `json:"genesis_statement"`
		MaxBlockBytes      int             `json:"max_block_bytes"`
		ProofOfWork        string          `json:"proof_of_work"`
		MinDifficulty      int64           `json:"min_difficulty"`
		InitialDifficulty  int64           `json:"initial_difficulty"`
		KeyEpochBlocks     int64           `json:"key_epoch_blocks"`
		KeyLagBlocks       int64           `json:"key_lag_blocks"`
		ReliefNotInherited bool            `json:"relief_not_inherited"`
		ExponentialSteps   bool            `json:"exponential_steps"`
		Economics          answerEconomics `json:"economics"`
	}
	used := settings{Params.Name, Params.Anchor.BitcoinHeight, Params.Anchor.BitcoinHeader, Params.GenesisTimestamp, genesisStatement(),
		Params.MaxBlockBytes, powAlgorithmAt(1), minDifficultyAt(1), launchDifficulty(), Params.KeyEpochBlocks, Params.KeyLagBlocks,
		Params.ReliefNotInherited, Params.ExponentialSteps, answerEconomicsOf(*Params.Economics)}

	var checkpoints []answerTotals
	transfers := 0
	for _, file := range manifest.Files {
		data, err := os.ReadFile(filepath.Join(dir, file.File))
		if err != nil {
			t.Fatal(err)
		}
		if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != file.SHA256 {
			t.Fatalf("%s is not the file that was copied: its checksum differs", file.File)
		}
		var blocks []Block
		if err := decodeBlockBatchFromPeer(data, &blocks); err != nil {
			t.Fatalf("%s: %v", file.File, err)
		}
		for _, block := range blocks {
			if block.Index == 0 {
				if block.Hash != manifest.GenesisHash {
					t.Fatalf("%s starts with another first block than the list of files names", file.File)
				}
				continue
			}
			if block.Index > manifest.LastHeight {
				break
			}
			if verdict := judgeBlock(block); verdict != blockSound {
				t.Fatalf("block #%d of the copied chain was judged %s", block.Index, answerVerdictName(verdict))
			}
			if !SaveBlockToStorageInternal(block) {
				t.Fatalf("block #%d of the copied chain was not stored", block.Index)
			}
			transfers += len(block.Transactions) - 1
			if block.Index%500 == 0 || block.Index == manifest.LastHeight {
				totals, _ := answerTotalsNow(t)
				checkpoints = append(checkpoints, totals)
			}
		}
	}
	if tip := GetLatestBlockInternal(); tip.Index != manifest.LastHeight || tip.Hash != manifest.LastHash {
		t.Fatalf("the chain ends at block #%d %s where the list of files names #%d %s", tip.Index, tip.Hash, manifest.LastHeight, manifest.LastHash)
	}

	t.Setenv("CVN_ANSWER_KEY_DIR", dir)
	writeAnswerFile(t, "state.json",
		"What the rules keep at every 500th block and at the last block of the chain copied into this folder. This program went through every block from the first, judged each against every rule (judgeBlock), RandomX included, and stored it; all of them were sound. A second program that goes through the same blocks must reach the same figures.",
		struct {
			Settings    settings       `json:"settings"`
			GenesisHash string         `json:"genesis_hash"`
			LastHeight  int64          `json:"last_height"`
			LastHash    string         `json:"last_hash"`
			Transfers   int            `json:"transfers_in_all"`
			Checkpoints []answerTotals `json:"checkpoints"`
		}{used, manifest.GenesisHash, manifest.LastHeight, manifest.LastHash, transfers, checkpoints})
}

// ---------------------------------------------------------------------------
// Writing a file
// ---------------------------------------------------------------------------

type answerFile struct {
	About   string `json:"about"`
	Network string `json:"network"`
	// Commit is the version of this program the answers were taken from.
	Commit  string `json:"made_from_commit"`
	Answers any    `json:"answers"`
}

func answerKeyDir(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("CVN_ANSWER_KEY_DIR")
	if dir == "" {
		t.Fatal("set CVN_ANSWER_KEY_DIR to the folder the answer key is to be written to")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeAnswerFile(t *testing.T, name, about string, answers any) {
	t.Helper()
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	// Written as they are, not as < and the like: the files are read
	// by people as well as by programs.
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", " ")
	file := answerFile{About: about, Network: Params.Name, Commit: os.Getenv("CVN_ANSWER_KEY_COMMIT"), Answers: answers}
	if err := encoder.Encode(file); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if err := os.WriteFile(filepath.Join(answerKeyDir(t), name), buffer.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %s (%d bytes)", name, buffer.Len())
}

func answerError(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// ---------------------------------------------------------------------------
// Keys, signatures and transfers that come out the same every time
// ---------------------------------------------------------------------------

// answerKey is a key made from a phrase that is written in this file. Anyone
// can make it again, so it must never hold coins of any worth.
type answerKey struct {
	Name       string `json:"name"`
	PrivateKey string `json:"private_key"`
	PublicKey  string `json:"public_key"`
	Address    string `json:"address"`
}

func answerKeyFor(name string) answerKey {
	seed := sha256.Sum256([]byte("CVN answer key, never to hold coins: " + name))
	curve := elliptic.P256()
	d := new(big.Int).SetBytes(seed[:])
	if d.Sign() == 0 || d.Cmp(curve.Params().N) >= 0 {
		panic("the phrase for " + name + " does not give a usable key; choose another name")
	}
	x, y := curve.ScalarBaseMult(seed[:])
	public := fmt.Sprintf("%064x%064x", x, y)
	address, err := DeriveAddressFromPublicKey(public)
	if err != nil {
		panic(err)
	}
	return answerKey{Name: name, PrivateKey: padHex64(d), PublicKey: public, Address: address}
}

// answerSign signs a message the way a wallet does (SignTransactionPayload),
// except that the signature is the one fixed by the key and the message
// (RFC 6979) where a wallet's differs every time. Both kinds are checked the
// same way.
func answerSign(privateKeyHex, message string) (string, string) {
	privateBytes, err := hex.DecodeString(privateKeyHex)
	if err != nil {
		panic(err)
	}
	curve := elliptic.P256()
	key := &ecdsa.PrivateKey{PublicKey: ecdsa.PublicKey{Curve: curve}, D: new(big.Int).SetBytes(privateBytes)}
	key.PublicKey.X, key.PublicKey.Y = curve.ScalarBaseMult(privateBytes)
	digest := sha256.Sum256([]byte(message))
	der, err := key.Sign(nil, digest[:], crypto.SHA256)
	if err != nil {
		panic(err)
	}
	var signature struct{ R, S *big.Int }
	if _, err := asn1.Unmarshal(der, &signature); err != nil {
		panic(err)
	}
	if signature.S.Cmp(signatureHalfOrder) > 0 {
		signature.S.Sub(curve.Params().N, signature.S)
	}
	return padHex64(signature.R), padHex64(signature.S)
}

// answerSigned gives a transfer its identifier and its signature.
func answerSigned(tx Transaction, key answerKey) Transaction {
	tx.ID = ComputeTransactionID(tx)
	r, s := answerSign(key.PrivateKey, tx.ID)
	tx.Signature = r + "|" + s
	return tx
}

func answerTransfer(key answerKey, timestamp int64, inputs []UTXOInput, outputs []UTXOOutput, feeUnits int64) Transaction {
	return answerSigned(Transaction{
		Version: 1, Inputs: inputs, Outputs: outputs, PublicKey: key.PublicKey,
		Timestamp: timestamp, FreeWillOffering: UnitsAmount(feeUnits), Witness: key.Address,
	}, key)
}

func answerPays(recipient string, units int64) UTXOOutput {
	return UTXOOutput{Recipient: recipient, Amount: UnitsAmount(units)}
}

// answerOtherDigit returns a hex digit that is not the one given.
func answerOtherDigit(digit byte) string {
	if digit == '0' {
		return "1"
	}
	return "0"
}

// answerDice gives the same run of numbers every time, on every machine and
// with every version of Go.
type answerDice struct{ state uint64 }

func (d *answerDice) next() uint64 {
	d.state += 0x9e3779b97f4a7c15
	z := d.state
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

func (d *answerDice) pick(choices []int64) int64 {
	return choices[d.next()%uint64(len(choices))]
}

// answerSwap replaces one piece of a message with another. The piece must be
// there exactly once, so that a case cannot quietly come to test nothing.
func answerSwap(t *testing.T, wire []byte, old, new string) []byte {
	t.Helper()
	if found := bytes.Count(wire, []byte(old)); found != 1 {
		t.Fatalf("%q is in the message %d times, not once", old, found)
	}
	return bytes.Replace(wire, []byte(old), []byte(new), 1)
}

func answerWire(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// answerJoined is one message followed by more bytes.
func answerJoined(wire []byte, more string) []byte {
	return append(append([]byte(nil), wire...), more...)
}

// ---------------------------------------------------------------------------
// Amounts
// ---------------------------------------------------------------------------

func writeAmountAnswers(t *testing.T) {
	type typed struct {
		Text  string `json:"text"`
		Units int64  `json:"units"`
		Error string `json:"error"`
	}
	var typedAnswers []typed
	for _, text := range []string{
		"1000", "0.5", "12.00000001", "  7 ", ".5", "5.", "0", "0.0", "0.00000001", "0.000000010",
		"0.123456789", "0.1234567800", "0.000000001", "2100000000", "2100000000.00000000",
		"2100000000.00000001", "2100000001", "99999999999", "100000000000", "00000000001", "000000000001",
		"", " ", ".", "..", "-1", "+1", "1e5", "1,5", "1.2.3", "abc", "1 000", "0x10", "\t3\n", "３",
	} {
		units, err := ParseCVN(text)
		typedAnswers = append(typedAnswers, typed{text, units, answerError(err)})
	}

	type shown struct {
		Units int64  `json:"units"`
		Text  string `json:"text"`
	}
	var shownAnswers []shown
	for _, units := range []int64{
		0, 1, 9, 10, 9999, 10000, 99999999, 100000000, 100000001, 150000000, 123456789, 5000000000,
		MaxAmountUnits, MaxAmountUnits + 1, -1, -150000000, math.MaxInt64,
		// The lowest number there is has no positive twin, and what is shown
		// for it is odd. No amount in the rules can be this number.
		math.MinInt64,
	} {
		shownAnswers = append(shownAnswers, shown{units, FormatUnits(units)})
	}

	// An amount as it arrives in a message: the value of one field.
	type read struct {
		Document    string `json:"document"`
		DecodeError string `json:"decode_error"`
		Units       int64  `json:"units"`
		Spendable   bool   `json:"spendable"`
		ValidFee    bool   `json:"valid_fee"`
	}
	var readAnswers []read
	readOne := func(document string) {
		var holder struct {
			Amount Amount `json:"amount"`
		}
		err := json.Unmarshal([]byte(document), &holder)
		readAnswers = append(readAnswers, read{document, answerError(err), holder.Amount.Units(), holder.Amount.Spendable(), holder.Amount.ValidFee()})
	}
	for _, value := range []string{
		"0", "1", "9999", "10000", "5000000000", "210000000000000000", "210000000000000001",
		"9223372036854775807", "9223372036854775808", "-1", "-0", "1.0", "1e3", "1E3", "0.5",
		`"5"`, `""`, "null", "true", "[]", "{}", " 7 ", "0007", "+7", "0x7",
	} {
		readOne(`{"amount":` + value + `}`)
	}
	readOne(`{}`)

	type sum struct {
		A     int64  `json:"a"`
		B     int64  `json:"b"`
		Sum   int64  `json:"sum"`
		Error string `json:"error"`
	}
	var sumAnswers []sum
	for _, pair := range [][2]int64{
		{0, 0}, {40, 2}, {MaxAmountUnits, 0}, {MaxAmountUnits - 1, 1}, {MaxAmountUnits, 1}, {MaxAmountUnits + 1, 0},
		{0, MaxAmountUnits + 1}, {-1, 5}, {5, -1}, {math.MaxInt64, 1}, {math.MaxInt64, math.MaxInt64}, {math.MinInt64, 0},
	} {
		total, err := addUnits(pair[0], pair[1])
		sumAnswers = append(sumAnswers, sum{pair[0], pair[1], total, answerError(err)})
	}

	writeAnswerFile(t, "amounts.json",
		"Amounts of CVN: reading one a person typed (ParseCVN), showing one (FormatUnits), reading one from a message (Amount.UnmarshalJSON, as the value of a field), and adding two (addUnits).",
		struct {
			UnitsPerCVN    int64   `json:"units_per_cvn"`
			MaxAmountUnits int64   `json:"max_amount_units"`
			Typed          []typed `json:"typed_by_a_person"`
			Shown          []shown `json:"shown_to_a_person"`
			Read           []read  `json:"read_from_a_message"`
			Sums           []sum   `json:"added"`
		}{UnitsPerCVN, MaxAmountUnits, typedAnswers, shownAnswers, readAnswers, sumAnswers})
}

// ---------------------------------------------------------------------------
// Addresses
// ---------------------------------------------------------------------------

func writeAddressAnswers(t *testing.T) {
	alice, bob, carol := answerKeyFor("alice"), answerKeyFor("bob"), answerKeyFor("carol")

	type derived struct {
		PublicKey string `json:"public_key"`
		Address   string `json:"address"`
		Error     string `json:"error"`
	}
	var derivedAnswers []derived
	for _, public := range []string{
		alice.PublicKey, bob.PublicKey, carol.PublicKey,
		strings.ToUpper(alice.PublicKey),
		strings.Repeat("0", 128),
		// Longer than a key: all of it is hashed.
		alice.PublicKey + "00",
		alice.PublicKey[:127],
		"",
		strings.Repeat("z", 128),
	} {
		address, err := DeriveAddressFromPublicKey(public)
		derivedAnswers = append(derivedAnswers, derived{public, address, answerError(err)})
	}

	type summed struct {
		Body     string `json:"body"`
		Checksum string `json:"checksum"`
	}
	var summedAnswers []summed
	for _, body := range []string{
		strings.Repeat("0", 40), strings.Repeat("f", 40), "0123456789abcdef0123456789abcdef01234567",
		alice.Address[4:44], "", "abc",
	} {
		summedAnswers = append(summedAnswers, summed{body, addressChecksum(body)})
	}

	type judged struct {
		Text    string `json:"text"`
		Address bool   `json:"is_an_address"`
	}
	var judgedAnswers []judged
	for _, text := range []string{
		alice.Address, bob.Address, testAddress("somebody"),
		alice.Address[:51] + answerOtherDigit(alice.Address[51]),
		alice.Address[:4] + answerOtherDigit(alice.Address[4]) + alice.Address[5:],
		alice.Address[:44],
		alice.Address[:51],
		alice.Address + "0",
		strings.ToUpper(alice.Address),
		"CVN_" + strings.ToUpper(alice.Address[4:]),
		"cvn_" + alice.Address[4:],
		alice.Address[4:],
		" " + alice.Address,
		alice.Address + " ",
		"CVN_" + strings.Repeat("0", 48),
		"CVN_" + strings.Repeat("0", 40) + addressChecksum(strings.Repeat("0", 40)),
		"CVN_", "", "NOBODY", "NONE",
	} {
		judgedAnswers = append(judgedAnswers, judged{text, looksLikeWalletAddress(text)})
	}

	type completed struct {
		Text      string `json:"text"`
		Completed string `json:"completed"`
		Changed   bool   `json:"changed"`
	}
	var completedAnswers []completed
	for _, text := range []string{
		alice.Address[:44], alice.Address, "CVN_" + strings.Repeat("a", 40), "CVN_" + strings.Repeat("A", 40),
		alice.Address[4:44], "CVN_abc", "",
	} {
		full, changed := completeOlderAddress(text)
		completedAnswers = append(completedAnswers, completed{text, full, changed})
	}

	type named struct {
		Name    string `json:"name"`
		Address string `json:"address"`
	}
	var namedAnswers []named
	for _, name := range []string{"miner", "recipient", "somebody", ""} {
		namedAnswers = append(namedAnswers, named{name, testAddress(name)})
	}

	writeAnswerFile(t, "addresses.json",
		"Addresses: the address of a public key (DeriveAddressFromPublicKey), the checksum of an address body (addressChecksum), whether a text is an address (looksLikeWalletAddress), filling in the checksum of an older address (completeOlderAddress), and the made-up addresses the tests pay to (testAddress: 'CVN_', then the first 20 bytes of SHA-256 of 'test owner NAME', then the checksum).",
		struct {
			Derived   []derived   `json:"address_of_a_public_key"`
			Summed    []summed    `json:"checksum_of_a_body"`
			Judged    []judged    `json:"is_it_an_address"`
			Completed []completed `json:"older_address_completed"`
			Named     []named     `json:"test_addresses"`
		}{derivedAnswers, summedAnswers, judgedAnswers, completedAnswers, namedAnswers})
}

// ---------------------------------------------------------------------------
// Signatures
// ---------------------------------------------------------------------------

func writeSignatureAnswers(t *testing.T) {
	alice, bob, carol := answerKeyFor("alice"), answerKeyFor("bob"), answerKeyFor("carol")
	order := elliptic.P256().Params().N
	message := "TX_" + strings.Repeat("ab", 32)
	r, s := answerSign(alice.PrivateKey, message)
	sNumber, _ := new(big.Int).SetString(s, 16)
	mirror := padHex64(new(big.Int).Sub(order, sNumber))
	yNumber, _ := new(big.Int).SetString(alice.PublicKey[64:], 16)
	offCurve := alice.PublicKey[:64] + padHex64(yNumber.Add(yNumber, big.NewInt(1)))
	noughts := strings.Repeat("0", 64)

	type checked struct {
		Name      string `json:"name"`
		PublicKey string `json:"public_key"`
		Message   string `json:"message"`
		R         string `json:"r"`
		S         string `json:"s"`
		Valid     bool   `json:"valid"`
	}
	var checkedAnswers []checked
	check := func(name, public, text, rText, sText string) {
		checkedAnswers = append(checkedAnswers, checked{name, public, text, rText, sText, VerifyTransactionSignature(public, text, rText, sText)})
	}
	check("a true signature", alice.PublicKey, message, r, s)
	check("its mirror image: the curve takes it, and the transfer format refuses it before this check is reached", alice.PublicKey, message, r, mirror)
	check("another message", alice.PublicKey, message+"0", r, s)
	check("an empty message", alice.PublicKey, "", r, s)
	check("another key", bob.PublicKey, message, r, s)
	check("the two numbers changed over", alice.PublicKey, message, s, r)
	check("the first number is nought", alice.PublicKey, message, noughts, s)
	check("the second number is nought", alice.PublicKey, message, r, noughts)
	check("the first number is the order of the curve", alice.PublicKey, message, padHex64(order), s)
	check("the second number is the order of the curve", alice.PublicKey, message, r, padHex64(order))
	check("the first number is missing", alice.PublicKey, message, "", s)
	check("the second number is missing", alice.PublicKey, message, r, "")
	check("the key is one digit short", alice.PublicKey[:127], message, r, s)
	check("the key has two digits too many", alice.PublicKey+"00", message, r, s)
	check("the key is not a point of the curve", offCurve, message, r, s)
	check("the key is all noughts", strings.Repeat("0", 128), message, r, s)
	check("the key is not hex", strings.Repeat("z", 128), message, r, s)
	// The cases below are forms the transfer format refuses before this
	// check is reached (checkTransferFormat). What the check itself says of
	// them is written down all the same.
	check("odd form: the key in capital letters", strings.ToUpper(alice.PublicKey), message, r, s)
	check("odd form: the numbers in capital letters", alice.PublicKey, message, strings.ToUpper(r), strings.ToUpper(s))
	check("odd form: a plus sign before the first number", alice.PublicKey, message, "+"+r, s)
	check("odd form: a minus sign before the first number", alice.PublicKey, message, "-"+r, s)
	check("odd form: 0x before the first number", alice.PublicKey, message, "0x"+r, s)
	check("odd form: a space before the first number", alice.PublicKey, message, " "+r, s)
	check("odd form: noughts before the first number", alice.PublicKey, message, "00"+r, s)
	check("odd form: the first number not hex", alice.PublicKey, message, strings.Repeat("g", 64), s)

	type signed struct {
		Key     string `json:"key"`
		Message string `json:"message"`
		R       string `json:"r"`
		S       string `json:"s"`
	}
	var signedAnswers []signed
	for _, key := range []answerKey{alice, bob, carol} {
		for _, text := range []string{message, "", "TX_" + strings.Repeat("0", 64), "a longer message, with spaces and a ✓ in it"} {
			rText, sText := answerSign(key.PrivateKey, text)
			if !VerifyTransactionSignature(key.PublicKey, text, rText, sText) {
				t.Fatalf("a fixed signature by %s was not accepted", key.Name)
			}
			signedAnswers = append(signedAnswers, signed{key.Name, text, rText, sText})
		}
	}
	// A wallet's own signature differs every time, so none is written down;
	// it is only checked here that the two kinds are judged alike.
	if rText, sText, err := SignTransactionPayload(alice.PrivateKey, message); err != nil || !VerifyTransactionSignature(alice.PublicKey, message, rText, sText) {
		t.Fatalf("a wallet's signature was not accepted: %v", err)
	}

	writeAnswerFile(t, "signatures.json",
		"Signatures. The curve is P-256 and what is signed is the SHA-256 hash of the message's bytes. A public key is its two coordinates, 64 hex digits each. Checking is VerifyTransactionSignature. The fixed signatures are the RFC 6979 ones (SHA-256), with the second number brought to its lower form; a wallet's own signatures differ every time and are checked the same way. The keys are made from phrases written in the program and must never hold coins.",
		struct {
			Order     string      `json:"order_of_the_curve"`
			HalfOrder string      `json:"half_the_order"`
			Keys      []answerKey `json:"keys"`
			KeyPhrase string      `json:"how_a_key_is_made"`
			Checked   []checked   `json:"checked"`
			Signed    []signed    `json:"fixed_signatures"`
		}{
			padHex64(order), padHex64(signatureHalfOrder), []answerKey{alice, bob, carol},
			"the private key is SHA-256 of 'CVN answer key, never to hold coins: NAME'",
			checkedAnswers, signedAnswers,
		})
}

// ---------------------------------------------------------------------------
// Transfers
// ---------------------------------------------------------------------------

type transferAnswer struct {
	Name string `json:"name"`
	// Wire is the transfer exactly as another node or a wallet would send it.
	// A message whose bytes are not valid text cannot be written here as it
	// is; it is given in WireHex, as hex, and Wire is left empty.
	Wire        string `json:"wire"`
	WireHex     string `json:"wire_hex"`
	DecodeError string `json:"decode_error"`
	// The rest is left empty when the message could not be read at all.
	SigningBody   string `json:"signing_body"`
	ComputedID    string `json:"computed_id"`
	ContentDigest string `json:"content_digest"`
	SizeBytes     int    `json:"size_bytes"`
	// Sender and Error are what CheckTransferStandalone says: the checks that
	// need no coins.
	Sender string `json:"sender"`
	Error  string `json:"error"`
	// WrittenAgain is the transfer as this program writes it out after
	// reading it.
	WrittenAgain string `json:"written_again"`
}

func answerForTransfer(name string, wire []byte) transferAnswer {
	answer := transferAnswer{Name: name, Wire: string(wire)}
	if !utf8.Valid(wire) {
		answer.Wire, answer.WireHex = "", hex.EncodeToString(wire)
	}
	var tx Transaction
	if err := decodeTransferFromPeer(wire, &tx); err != nil {
		answer.DecodeError = err.Error()
		return answer
	}
	answer.SigningBody = transactionSigningBody(tx)
	answer.ComputedID = ComputeTransactionID(tx)
	answer.ContentDigest = transactionContentDigest(tx)
	answer.SizeBytes = transactionSizeBytes(tx)
	sender, err := CheckTransferStandalone(tx)
	answer.Sender, answer.Error = sender, answerError(err)
	if again, err := json.Marshal(tx); err == nil {
		answer.WrittenAgain = string(again)
	}
	return answer
}

func writeTransferAnswers(t *testing.T) {
	alice, bob, carol := answerKeyFor("alice"), answerKeyFor("bob"), answerKeyFor("carol")
	const when = int64(1794614500)
	const fifty = 50 * UnitsPerCVN
	coin := func(n int) UTXOInput {
		return UTXOInput{SourceTxID: rewardTransactionID(int64(n), "answer key"), Index: 0, AmountUnits: fifty}
	}
	toBob := []UTXOOutput{answerPays(bob.Address, fifty)}

	var answers []transferAnswer
	add := func(name string, tx Transaction) {
		answers = append(answers, answerForTransfer(name, answerWire(t, tx)))
	}
	addWire := func(name string, wire []byte) { answers = append(answers, answerForTransfer(name, wire)) }
	// Some cases must be read and judged; one that stopped at reading would
	// test nothing of the rules.
	mustBeRead := func() {
		if last := answers[len(answers)-1]; last.DecodeError != "" {
			t.Fatalf("%q was meant to be read and was not: %s", last.Name, last.DecodeError)
		}
	}

	plain := answerTransfer(alice, when, []UTXOInput{coin(1)}, toBob, 0)
	add("one coin paid whole to one address, with no fee", plain)
	if answers[0].DecodeError != "" || answers[0].Error != "" {
		t.Fatalf("the plain transfer was refused: %s %s", answers[0].DecodeError, answers[0].Error)
	}
	withFee := answerTransfer(alice, when, []UTXOInput{coin(1)},
		[]UTXOOutput{answerPays(bob.Address, 20*UnitsPerCVN), answerPays(alice.Address, 30*UnitsPerCVN-100000)}, 100000)
	add("a payment with change and a fee", withFee)
	add("three coins in and three addresses paid", answerTransfer(carol, when+1,
		[]UTXOInput{coin(1), coin(2), {SourceTxID: plain.ID, Index: 3, AmountUnits: 12345678}},
		[]UTXOOutput{answerPays(bob.Address, 60*UnitsPerCVN), answerPays(alice.Address, 40*UnitsPerCVN), answerPays(carol.Address, 333333)}, 12345678-333333))
	add("an output of exactly the smallest coin allowed", answerTransfer(alice, when, []UTXOInput{coin(1)},
		[]UTXOOutput{answerPays(bob.Address, 10000), answerPays(alice.Address, fifty-10000)}, 0))
	add("an output one unit under the smallest coin allowed", answerTransfer(alice, when, []UTXOInput{coin(1)},
		[]UTXOOutput{answerPays(bob.Address, 9999), answerPays(alice.Address, fifty-9999)}, 0))
	add("an output of nought", answerTransfer(alice, when, []UTXOInput{coin(1)}, []UTXOOutput{answerPays(bob.Address, 0)}, 0))
	add("an output of more than can exist", answerTransfer(alice, when, []UTXOInput{coin(1)}, []UTXOOutput{answerPays(bob.Address, MaxAmountUnits+1)}, 0))
	add("a fee of more than can exist", answerTransfer(alice, when, []UTXOInput{coin(1)}, toBob, MaxAmountUnits+1))
	add("the same address paid twice", answerTransfer(alice, when, []UTXOInput{coin(1)},
		[]UTXOOutput{answerPays(bob.Address, 20*UnitsPerCVN), answerPays(bob.Address, 30*UnitsPerCVN)}, 0))

	add("no list of inputs", answerTransfer(alice, when, nil, toBob, 0))
	add("an empty list of inputs", answerTransfer(alice, when, []UTXOInput{}, toBob, 0))
	add("no outputs", answerTransfer(alice, when, []UTXOInput{coin(1)}, nil, 0))
	manyInputs := func(count int) []UTXOInput {
		var inputs []UTXOInput
		for n := 1; n <= count; n++ {
			inputs = append(inputs, coin(n))
		}
		return inputs
	}
	manyOutputs := func(count int) []UTXOOutput {
		var outputs []UTXOOutput
		for n := 0; n < count; n++ {
			outputs = append(outputs, answerPays(bob.Address, 1000000+int64(n)))
		}
		return outputs
	}
	add("as many inputs as a transfer may have", answerTransfer(alice, when, manyInputs(TxMaxInputs), toBob, 0))
	mustBeRead()
	add("one input too many", answerTransfer(alice, when, manyInputs(TxMaxInputs+1), toBob, 0))
	mustBeRead()
	add("as many outputs as a transfer may have", answerTransfer(alice, when, []UTXOInput{coin(1)}, manyOutputs(TxMaxOutputs), 0))
	mustBeRead()
	add("one output too many", answerTransfer(alice, when, []UTXOInput{coin(1)}, manyOutputs(TxMaxOutputs+1), 0))
	mustBeRead()
	add("more inputs and outputs together than any transfer can hold", answerTransfer(alice, when, manyInputs(TxMaxInputs), manyOutputs(TxMaxOutputs+1), 0))

	changed := func(change func(tx *Transaction)) Transaction {
		tx := plain
		tx.Inputs = append([]UTXOInput(nil), plain.Inputs...)
		tx.Outputs = append([]UTXOOutput(nil), plain.Outputs...)
		change(&tx)
		return tx
	}
	resigned := func(change func(tx *Transaction)) Transaction { return answerSigned(changed(change), alice) }

	add("version 2", resigned(func(tx *Transaction) { tx.Version = 2 }))
	add("version 0", resigned(func(tx *Transaction) { tx.Version = 0 }))
	add("the sender field names another address", resigned(func(tx *Transaction) { tx.Witness = bob.Address }))
	add("the sender field is empty", resigned(func(tx *Transaction) { tx.Witness = "" }))
	add("the sender field is longer than an address may be", resigned(func(tx *Transaction) { tx.Witness = strings.Repeat("a", TxMaxAddressLength+1) }))
	add("signed by another key than the one it names", changed(func(tx *Transaction) {
		r, s := answerSign(bob.PrivateKey, tx.ID)
		tx.Signature = r + "|" + s
	}))
	add("the identifier is not the transfer's own", changed(func(tx *Transaction) { tx.ID = "TX_" + strings.Repeat("0", 64) }))
	add("the amount paid was changed after signing", changed(func(tx *Transaction) { tx.Outputs[0].Amount = UnitsAmount(fifty - 1) }))
	add("the signature in its mirror form", changed(func(tx *Transaction) {
		parts := strings.Split(tx.Signature, "|")
		s, _ := new(big.Int).SetString(parts[1], 16)
		tx.Signature = parts[0] + "|" + padHex64(s.Sub(elliptic.P256().Params().N, s))
	}))
	add("the signature without its bar", changed(func(tx *Transaction) { tx.Signature = strings.Replace(tx.Signature, "|", "", 1) }))
	add("the signature in three parts", changed(func(tx *Transaction) { tx.Signature += "|" + strings.Repeat("0", 64) }))
	add("the signature in capital letters", changed(func(tx *Transaction) { tx.Signature = strings.ToUpper(tx.Signature) }))
	add("the signature a digit short", changed(func(tx *Transaction) { tx.Signature = tx.Signature[1:] }))
	add("the signature empty", changed(func(tx *Transaction) { tx.Signature = "" }))
	add("the public key in capital letters", resigned(func(tx *Transaction) { tx.PublicKey = strings.ToUpper(tx.PublicKey) }))
	add("the public key a digit short", resigned(func(tx *Transaction) { tx.PublicKey = tx.PublicKey[:127] }))
	add("the same coin listed twice", resigned(func(tx *Transaction) { tx.Inputs = []UTXOInput{coin(1), coin(1)} }))
	add("an input numbered below nought", resigned(func(tx *Transaction) { tx.Inputs[0].Index = -1 }))
	add("an input that names no transaction", resigned(func(tx *Transaction) { tx.Inputs[0].SourceTxID = "" }))
	add("an input whose transaction name is too long", resigned(func(tx *Transaction) { tx.Inputs[0].SourceTxID = strings.Repeat("a", 201) }))
	add("an input that carries a signature of its own", changed(func(tx *Transaction) { tx.Inputs[0].Signature = "x" }))
	add("an input that states no amount", resigned(func(tx *Transaction) { tx.Inputs[0].AmountUnits = 0 }))
	add("a recipient with a wrong checksum", resigned(func(tx *Transaction) {
		tx.Outputs[0].Recipient = bob.Address[:51] + answerOtherDigit(bob.Address[51])
	}))
	add("a recipient without its checksum", resigned(func(tx *Transaction) { tx.Outputs[0].Recipient = bob.Address[:44] }))
	add("a recipient in capital letters", resigned(func(tx *Transaction) { tx.Outputs[0].Recipient = strings.ToUpper(bob.Address) }))
	add("a recipient with a space after it", resigned(func(tx *Transaction) { tx.Outputs[0].Recipient = bob.Address + " " }))
	add("a size field that is not nought", changed(func(tx *Transaction) { tx.DataSizeKB = 0.5 }))
	add("three bytes of extra data", changed(func(tx *Transaction) { tx.Extra = []byte{0, 1, 2} }))
	add("more extra data than a transfer may carry", changed(func(tx *Transaction) { tx.Extra = bytes.Repeat([]byte{7}, 1025) }))
	add("dated nought", resigned(func(tx *Transaction) { tx.Timestamp = 0 }))
	add("dated before 1970", resigned(func(tx *Transaction) { tx.Timestamp = -5 }))

	// Signed for another network: the network's name is part of what is signed.
	devnetName := Params.Name
	Params.Name = "cvn_testnet"
	forOtherNetwork := answerTransfer(alice, when, []UTXOInput{coin(1)}, toBob, 0)
	Params.Name = devnetName
	add("signed for another network", forOtherNetwork)

	// The same transfer written in ways this program would not write it
	// itself. Each is a message somebody could send.
	wire := answerWire(t, plain)
	variant := func(name, old, new string) { addWire(name, answerSwap(t, wire, old, new)) }
	witness := `"witness":"` + alice.Address + `"}`
	variant("written with spaces and line ends between the parts", `"version":1,"tx_id"`, "\n \"version\" : 1 ,\r\n\t\"tx_id\"")
	variant("a field this program does not know", `{"version":1,`, `{"memo":"hello","version":1,`)
	variant("a field this program does not know, holding a list", `{"version":1,`, `{"memo":[1,2,{"a":null}],"version":1,`)
	variant("the version given twice, the last one right", `"version":1,"tx_id"`, `"version":2,"version":1,"tx_id"`)
	variant("the version given twice, the last one wrong", `"version":1,"tx_id"`, `"version":1,"version":2,"tx_id"`)
	variant("a field name with a capital letter", `"version":1,"tx_id"`, `"Version":1,"tx_id"`)
	variant("a field name all in capital letters", `"tx_id":"TX_`, `"TX_ID":"TX_`)
	variant("the fields in another order", `"version":1,"tx_id":"`+plain.ID+`",`, `"tx_id":"`+plain.ID+`","version":1,`)
	variant("a letter written as its number", `"tx_id":"TX_`, `"tx_id":"TX_`)
	variant("half of a two-part character in a field this program does not know", `{"version":1,`, `{"memo":"\ud800","version":1,`)
	variant("the version as a number with a point", `"version":1,"tx_id"`, `"version":1.0,"tx_id"`)
	variant("the version with an exponent", `"version":1,"tx_id"`, `"version":1e0,"tx_id"`)
	variant("the version below nought", `"version":1,"tx_id"`, `"version":-1,"tx_id"`)
	variant("the version too large for its field", `"version":1,"tx_id"`, `"version":4294967297,"tx_id"`)
	variant("the version with a nought in front", `"version":1,"tx_id"`, `"version":01,"tx_id"`)
	variant("the version in quotes", `"version":1,"tx_id"`, `"version":"1","tx_id"`)
	variant("the version left out", `"version":1,"tx_id"`, `"tx_id"`)
	variant("the version given as null", `"version":1,"tx_id"`, `"version":null,"tx_id"`)
	variant("the fee below nought", `"free_will_offering":0,`, `"free_will_offering":-1,`)
	variant("the fee with a point", `"free_will_offering":0,`, `"free_will_offering":0.0,`)
	variant("the fee in quotes", `"free_will_offering":0,`, `"free_will_offering":"0",`)
	variant("the fee given as null", `"free_will_offering":0,`, `"free_will_offering":null,`)
	variant("the fee left out", `"free_will_offering":0,`, ``)
	variant("the amount paid in quotes", `"amount":5000000000}`, `"amount":"5000000000"}`)
	variant("the amount paid with an exponent", `"amount":5000000000}`, `"amount":5e9}`)
	variant("the amount paid with a point", `"amount":5000000000}`, `"amount":5000000000.0}`)
	variant("the amount paid below nought", `"amount":5000000000}`, `"amount":-5000000000}`)
	variant("the amount paid with a space after it", `"amount":5000000000}`, `"amount":5000000000 }`)
	variant("the size field written -0", `"data_size_kb":0,`, `"data_size_kb":-0,`)
	variant("the size field written 0.0", `"data_size_kb":0,`, `"data_size_kb":0.0,`)
	variant("the size field too small to be told from nought", `"data_size_kb":0,`, `"data_size_kb":1e-400,`)
	variant("the size field too large for a number", `"data_size_kb":0,`, `"data_size_kb":1e400,`)
	variant("the size field in quotes", `"data_size_kb":0,`, `"data_size_kb":"0",`)
	variant("the date with a point", `"timestamp":1794614500,`, `"timestamp":1794614500.0,`)
	variant("the date in quotes", `"timestamp":1794614500,`, `"timestamp":"1794614500",`)
	variant("the date too large for a number", `"timestamp":1794614500,`, `"timestamp":99999999999999999999,`)
	variant("the input's number with a point", `"output_index":0,`, `"output_index":0.0,`)
	variant("the input's number too large for a number", `"output_index":0,`, `"output_index":9223372036854775808,`)
	variant("the amount the input states left out", `,"amount_units":5000000000}`, `}`)
	variant("the amount the input states below nought", `"amount_units":5000000000}`, `"amount_units":-5000000000}`)
	variant("extra data given as nothing", witness, `"witness":"`+alice.Address+`","extra":""}`)
	variant("extra data given as null", witness, `"witness":"`+alice.Address+`","extra":null}`)
	variant("extra data that is not base64", witness, `"witness":"`+alice.Address+`","extra":"***"}`)
	variant("extra data given as a list", witness, `"witness":"`+alice.Address+`","extra":[1,2]}`)
	addWire("something after the transfer", answerJoined(wire, " x"))
	addWire("blank space and a line end after the transfer", answerJoined(wire, " \r\n\t"))
	addWire("two transfers one after the other", answerJoined(wire, string(wire)))
	addWire("the transfer cut short", wire[:len(wire)-1])
	addWire("a list in place of a transfer", []byte(`[]`))
	addWire("null in place of a transfer", []byte(`null`))
	addWire("a number in place of a transfer", []byte(`7`))
	addWire("an empty transfer", []byte(`{}`))
	addWire("nothing at all", []byte(``))
	addWire("many lists in few bytes", []byte(`{"inputs":[`+strings.Repeat(`[],`, 199)+`[]]}`))

	feeWire := answerWire(t, withFee)
	addWire("a fee written with a point", answerSwap(t, feeWire, `"free_will_offering":100000,`, `"free_will_offering":100000.0,`))
	addWire("a fee one unit more than was signed", answerSwap(t, feeWire, `"free_will_offering":100000,`, `"free_will_offering":100001,`))

	// More ways of writing the same transfer. These try how a message is
	// read where the same thing is said twice, said as null, or said in
	// letters and bytes that only look like the ones expected.
	outputsOne := `"outputs":[{"recipient":"` + bob.Address + `","amount":5000000000}]`
	inputsOne := `"inputs":[` + string(answerWire(t, plain.Inputs[0])) + `]`
	signatureOne := `"signature":"` + plain.Signature + `"`
	variant("the version given, and then given as null", `"version":1,"tx_id"`, `"version":1,"version":null,"tx_id"`)
	variant("the version given as null, and then given", `"version":1,"tx_id"`, `"version":null,"version":1,"tx_id"`)
	variant("the outputs given twice, the first time two of them", outputsOne, `"outputs":[{"recipient":"X","amount":1},{"recipient":"Y","amount":2}],`+outputsOne)
	variant("the outputs given twice, the second time with no recipient", outputsOne, outputsOne+`,"outputs":[{"amount":5000000000}]`)
	variant("the outputs given twice, the second time with no amount", outputsOne, outputsOne+`,"outputs":[{"recipient":"`+bob.Address+`"}]`)
	variant("the outputs given three times: two, then one, then two that give only amounts", outputsOne,
		`"outputs":[{"recipient":"`+bob.Address+`","amount":1},{"recipient":"`+alice.Address+`","amount":2}],"outputs":[{"amount":3}],"outputs":[{"amount":5000000000},{"amount":7}]`)
	variant("the outputs given, and then given as null", outputsOne, outputsOne+`,"outputs":null`)
	variant("the outputs given, and then given as an empty list", outputsOne, outputsOne+`,"outputs":[]`)
	variant("the outputs given as null, and then given", outputsOne, `"outputs":null,`+outputsOne)
	variant("an output given as null", outputsOne, `"outputs":[null]`)
	variant("an output given as null after the same output given in full", outputsOne, outputsOne+`,"outputs":[null]`)
	variant("an output that gives its recipient twice", `{"recipient":"`+bob.Address+`",`, `{"recipient":"X","recipient":"`+bob.Address+`",`)
	variant("the inputs given twice, the second time stating no amount", inputsOne, inputsOne+`,"inputs":[{"source_tx_id":"`+plain.Inputs[0].SourceTxID+`"}]`)
	variant("the inputs given as an object", inputsOne, `"inputs":{}`)
	variant("an input given as a list", inputsOne, `"inputs":[[]]`)
	variant("an input given as a number", inputsOne, `"inputs":[7]`)
	variant("a field name with the Kelvin sign for its k", `"public_key":`, "\"public_Key\":")
	variant("a field name with the long s for its s", signatureOne, "\"ſignature\":\""+plain.Signature+`"`)
	variant("a field name with a letter written as its number", `"version":1,"tx_id"`, `"version":1,"tx_id"`)
	variant("a field name with a space after it", `"version":1,"tx_id"`, `"version ":1,"tx_id"`)
	variant("an empty field name", `{"version":1,`, `{"":7,"version":1,`)
	variant("a text field given as a number", witness, `"witness":7}`)
	variant("a text field given as null", witness, `"witness":null}`)
	variant("a text field given as a list", witness, `"witness":[]}`)
	variant("true where the version should be", `"version":1,"tx_id"`, `"version":true,"tx_id"`)
	variant("the date written -0", `"timestamp":1794614500,`, `"timestamp":-0,`)
	variant("the date with a plus sign", `"timestamp":1794614500,`, `"timestamp":+1794614500,`)
	variant("the size field written 0E0", `"data_size_kb":0,`, `"data_size_kb":0E0,`)
	variant("the size field with a very long exponent", `"data_size_kb":0,`, `"data_size_kb":0e999999999999,`)
	variant("the size field at the largest number there is", `"data_size_kb":0,`, `"data_size_kb":1.7976931348623157e308,`)
	variant("the size field a little over the largest number there is", `"data_size_kb":0,`, `"data_size_kb":1.7976931348623159e308,`)
	variant("the size field at the smallest number above nought", `"data_size_kb":0,`, `"data_size_kb":5e-324,`)
	variant("extra data with its padding", witness, `"witness":"`+alice.Address+`","extra":"AAE="}`)
	variant("extra data without its padding", witness, `"witness":"`+alice.Address+`","extra":"AAE"}`)
	variant("extra data with a line end in it", witness, `"witness":"`+alice.Address+`","extra":"AA\nEC\r\n"}`)
	variant("extra data with a space in it", witness, `"witness":"`+alice.Address+`","extra":"AA EC"}`)
	variant("extra data in the other base64 alphabet", witness, `"witness":"`+alice.Address+`","extra":"-_-_"}`)
	variant("extra data whose last digit has bits left over", witness, `"witness":"`+alice.Address+`","extra":"AAF="}`)
	variant("extra data that is only padding", witness, `"witness":"`+alice.Address+`","extra":"===="}`)
	variant("extra data as a list with a number too large for a byte", witness, `"witness":"`+alice.Address+`","extra":[256]}`)
	variant("extra data as a list with a number below nought", witness, `"witness":"`+alice.Address+`","extra":[-1]}`)
	variant("extra data as a list with a number with a point", witness, `"witness":"`+alice.Address+`","extra":[1.0]}`)
	variant("extra data as a list holding null", witness, `"witness":"`+alice.Address+`","extra":[null]}`)
	variant("extra data as a list holding a text", witness, `"witness":"`+alice.Address+`","extra":["a"]}`)
	variant("extra data as an empty list", witness, `"witness":"`+alice.Address+`","extra":[]}`)
	variant("extra data as an object", witness, `"witness":"`+alice.Address+`","extra":{}}`)
	variant("extra data as a number", witness, `"witness":"`+alice.Address+`","extra":7}`)
	variant("a comment in the message", `{"version":1,`, `{/* note */"version":1,`)
	variant("a comma after the last field", witness, `"witness":"`+alice.Address+`",}`)
	variant("a tab inside a text, not written as an escape", `"tx_id":"TX_`, "\"tx_id\":\"TX\t_")
	variant("a nought byte, written as an escape, in the identifier", `"tx_id":"TX_`, `"tx_id":"\u0000TX_`)
	variant("a two-part character written as two escapes", `{"version":1,`, `{"memo":"😀","version":1,`)
	variant("the second half of a two-part character alone", `{"version":1,`, `{"memo":"\ude00","version":1,`)
	variant("half of a two-part character in the sender field", witness, `"witness":"`+alice.Address+`\ud800"}`)
	variant("half of a two-part character followed by a letter written as its number", witness, `"witness":"`+alice.Address+`\ud800A"}`)
	variant("an escape this program does not know", `{"version":1,`, `{"memo":"\x41","version":1,`)
	variant("an escape with too few digits", `{"version":1,`, `{"memo":"\u12","version":1,`)
	variant("an escape with a capital letter among its digits", `"tx_id":"TX_`, `"tx_id":"TX_`)
	variant("a slash written as an escape", `"tx_id":"TX_`, `"tx_id":"TX\/_`)
	// Bytes that are not valid text. These are written down as hex.
	variant("a byte that is not text in a field this program does not know", `{"version":1,`, "{\"memo\":\"\xff\",\"version\":1,")
	variant("a byte that is not text in the identifier", `"tx_id":"TX_`, "\"tx_id\":\"\xffTX_")
	variant("a character cut short in the sender field", witness, `"witness":"`+alice.Address+"\xe2\x82\"}")
	variant("a character written the long way round in the sender field", witness, `"witness":"`+alice.Address+"\xc0\xaf\"}")
	variant("half of a two-part character as bytes in the sender field", witness, `"witness":"`+alice.Address+"\xed\xa0\x80\"}")
	variant("a byte that is not text in a field name", `"version":1,"tx_id"`, "\"version\xff\":1,\"tx_id\"")
	addWire("the mark some programs put before text", append([]byte("\xef\xbb\xbf"), wire...))
	// A field this program does not know may hold things inside things. How
	// deep they may go is a limit of the reader.
	deep := func(levels int) string { return strings.Repeat(`{"a":`, levels) + "1" + strings.Repeat("}", levels) }
	variant("a field this program does not know, 9,999 objects deep", `{"version":1,`, `{"memo":`+deep(9999)+`,"version":1,`)
	variant("a field this program does not know, 10,000 objects deep", `{"version":1,`, `{"memo":`+deep(10000)+`,"version":1,`)

	writeAnswerFile(t, "transfers.json",
		"Transfers. Each case is a message as another node or a wallet could send it. It is read the way a node reads one (decodeTransferFromPeer), and then: the text its sender signs (transactionSigningBody), the identifier that text gives (ComputeTransactionID: 'TX_' and the SHA-256 of the text), the digest that goes into a block's identifier (transactionContentDigest), its size as the block size limit counts it (transactionSizeBytes), what the checks that need no coins say of it (CheckTransferStandalone), and the transfer as this program writes it out again. A decode_error means the message was refused before any of that.",
		struct {
			Keys      []answerKey      `json:"keys"`
			MinOutput int64            `json:"smallest_output_units"`
			Cases     []transferAnswer `json:"cases"`
		}{[]answerKey{alice, bob, carol}, minimumOutputUnits(), answers})
}

// ---------------------------------------------------------------------------
// Blocks
// ---------------------------------------------------------------------------

type blockAnswer struct {
	Name string `json:"name"`
	// Wire and WireHex are as for a transfer.
	Wire        string `json:"wire"`
	WireHex     string `json:"wire_hex"`
	DecodeError string `json:"decode_error"`
	// The rest is left empty when the message could not be read at all.
	TransactionsDigest string `json:"transactions_digest"`
	HeaderEncoding     string `json:"header_encoding"`
	ComputedHash       string `json:"computed_hash"`
	HashIsItsOwn       bool   `json:"hash_is_its_own"`
	PowCommitment      string `json:"pow_commitment"`
	SizeBytes          int    `json:"size_bytes"`
	Work               string `json:"work"`
	FormatError        string `json:"format_error"`
	WrittenAgain       string `json:"written_again"`
}

func answerForBlock(name string, wire []byte) blockAnswer {
	answer := blockAnswer{Name: name, Wire: string(wire)}
	if !utf8.Valid(wire) {
		answer.Wire, answer.WireHex = "", hex.EncodeToString(wire)
	}
	var block Block
	if err := decodeBlockFromPeer(wire, &block); err != nil {
		answer.DecodeError = err.Error()
		return answer
	}
	answer.TransactionsDigest = BlockTransactionsDigest(block.Index, block.Transactions)
	answer.HeaderEncoding = blockHeaderEncoding(block, answer.TransactionsDigest)
	answer.ComputedHash = CalculateHash(block)
	answer.HashIsItsOwn = block.Hash == answer.ComputedHash
	answer.PowCommitment = powCommitment(block)
	answer.SizeBytes = blockSizeBytes(block)
	answer.Work = BlockWork(block).String()
	answer.FormatError = answerError(checkBlockFormat(block))
	if again, err := json.Marshal(block); err == nil {
		answer.WrittenAgain = string(again)
	}
	return answer
}

// answerReward is a block's reward transaction as a miner working alone
// writes it.
func answerReward(height, timestamp int64, miner string, units int64) Transaction {
	reward := Transaction{
		Version: 1, ID: rewardTransactionID(height, "answer key"), Witness: miner,
		PublicKey: CoinbasePublicKeyMarker, Signature: CoinbaseSignatureMarker, Timestamp: timestamp,
		Inputs: []UTXOInput{},
	}
	if units > 0 {
		reward.Outputs = []UTXOOutput{answerPays(miner, units)}
	}
	return reward
}

func writeBlockAnswers(t *testing.T) {
	alice, bob := answerKeyFor("alice"), answerKeyFor("bob")
	const when = int64(1794614700)
	const fifty = 50 * UnitsPerCVN
	base := Block{
		Version: 1, Index: 5, Timestamp: when, PrevHash: strings.Repeat("ab", 32), Difficulty: 65536, Nonce: 7,
		Transactions: []Transaction{answerReward(5, when, alice.Address, fifty)},
		UncleHash:    emptyUncleHash, UncleMiner: emptyUncleMiner,
	}
	base.Hash = CalculateHash(base)

	var answers []blockAnswer
	add := func(name string, block Block) { answers = append(answers, answerForBlock(name, answerWire(t, block))) }
	changed := func(change func(block *Block)) Block {
		block := base
		block.Transactions = append([]Transaction(nil), base.Transactions...)
		change(&block)
		return block
	}
	rehashed := func(change func(block *Block)) Block {
		block := changed(change)
		block.Hash = CalculateHash(block)
		return block
	}

	add("a block that holds only its reward", base)
	if answers[0].DecodeError != "" || answers[0].FormatError != "" || !answers[0].HashIsItsOwn {
		t.Fatalf("the plain block was refused: %s %s", answers[0].DecodeError, answers[0].FormatError)
	}
	spend := func(n int, key answerKey, to string) Transaction {
		return answerTransfer(key, when-10, []UTXOInput{{SourceTxID: rewardTransactionID(int64(n), "answer key"), Index: 0, AmountUnits: fifty}},
			[]UTXOOutput{answerPays(to, fifty-25000)}, 25000)
	}
	add("a block with two transfers", rehashed(func(block *Block) {
		block.Transactions = append(block.Transactions, spend(1, alice, bob.Address), spend(2, bob, alice.Address))
	}))
	add("the same two transfers in the other order", rehashed(func(block *Block) {
		block.Transactions = append(block.Transactions, spend(2, bob, alice.Address), spend(1, alice, bob.Address))
	}))
	add("this network's first block", buildGenesisBlock())
	add("a block at height nought with other text in its header", rehashed(func(block *Block) {
		block.Index, block.GuardMatrix = 0, "héllo ✓ | 12:34"
	}))
	add("header text in a block above the first", rehashed(func(block *Block) { block.GuardMatrix = "héllo ✓ | 12:34" }))
	add("an identifier that is not the block's own", changed(func(block *Block) { block.Hash = strings.Repeat("0", 64) }))
	add("version 2", rehashed(func(block *Block) { block.Version = 2 }))
	add("version 0", rehashed(func(block *Block) { block.Version = 0 }))
	add("a nonce below nought", rehashed(func(block *Block) { block.Nonce = -1 }))
	add("a nonce too large for the mining blob", rehashed(func(block *Block) { block.Nonce = 1 << 32 }))
	add("the largest nonce there is", rehashed(func(block *Block) { block.Nonce = math.MaxInt64 }))
	add("another uncle hash", rehashed(func(block *Block) { block.UncleHash = strings.Repeat("1", 64) }))
	add("an uncle miner", rehashed(func(block *Block) { block.UncleMiner = alice.Address }))
	add("an empty uncle miner", rehashed(func(block *Block) { block.UncleMiner = "" }))
	add("the parent's identifier in capital letters", rehashed(func(block *Block) { block.PrevHash = strings.ToUpper(block.PrevHash) }))
	add("the parent's identifier a digit short", rehashed(func(block *Block) { block.PrevHash = block.PrevHash[1:] }))
	add("the block's identifier in capital letters", changed(func(block *Block) { block.Hash = strings.ToUpper(block.Hash) }))
	add("a difficulty of nought", rehashed(func(block *Block) { block.Difficulty = 0 }))
	add("a difficulty below nought", rehashed(func(block *Block) { block.Difficulty = -5 }))
	add("a very large difficulty", rehashed(func(block *Block) { block.Difficulty = 1 << 62 }))
	add("dated before 1970", rehashed(func(block *Block) { block.Timestamp = -1 }))
	add("a height below nought", rehashed(func(block *Block) { block.Index = -3 }))
	add("no list of transactions", rehashed(func(block *Block) { block.Transactions = nil }))
	add("an empty list of transactions", rehashed(func(block *Block) { block.Transactions = []Transaction{} }))

	wire := answerWire(t, base)
	variant := func(name, old, new string) {
		answers = append(answers, answerForBlock(name, answerSwap(t, wire, old, new)))
	}
	variant("a field this program does not know", `{"version":1,"current_height"`, `{"memo":"hello","version":1,"current_height"`)
	variant("the nonce given twice, the last one right", `"nonce":7,`, `"nonce":8,"nonce":7,`)
	variant("the nonce given twice, the last one wrong", `"nonce":7,`, `"nonce":7,"nonce":8,`)
	variant("a field name with capital letters", `"current_height":5,`, `"Current_Height":5,`)
	variant("the difficulty with a point", `"difficulty":65536,`, `"difficulty":65536.0,`)
	variant("the difficulty too large for a number", `"difficulty":65536,`, `"difficulty":9223372036854775808,`)
	variant("the nonce too large for a number", `"nonce":7,`, `"nonce":9223372036854775808,`)
	variant("the height in quotes", `"current_height":5,`, `"current_height":"5",`)
	variant("the header text given as null", `"guard_matrix":"",`, `"guard_matrix":null,`)
	variant("the header text left out", `"guard_matrix":"",`, ``)
	variant("the uncle fields left out", `,"uncle_hash":"`+emptyUncleHash+`","uncle_miner":"NONE"}`, `}`)
	transactionsOne := `"transactions":[` + string(answerWire(t, base.Transactions[0])) + `]`
	variant("the transactions given as null", transactionsOne, `"transactions":null`)
	variant("the transactions given twice, the second time holding only a version", transactionsOne, transactionsOne+`,"transactions":[{"version":1}]`)
	variant("the transactions given twice, the second time an empty transaction", transactionsOne, transactionsOne+`,"transactions":[{}]`)
	variant("the transactions given twice, the first time two of them", transactionsOne, `"transactions":[{"tx_id":"A"},{"tx_id":"B"}],`+transactionsOne)
	variant("the transactions given, and then given as null", transactionsOne, transactionsOne+`,"transactions":null`)
	variant("a field name with the Kelvin sign for its k", `"block_hash":`, "\"blocK_hash\":")
	variant("a field name with the long s for its s", `"block_hash":`, "\"block_haſh\":")
	variant("a byte that is not text in the uncle miner", `"uncle_miner":"NONE"`, "\"uncle_miner\":\"NONE\xff\"")
	variant("a byte that is not text in the header text", `"guard_matrix":"",`, "\"guard_matrix\":\"\xff\",")
	deep := func(levels int) string { return strings.Repeat(`{"a":`, levels) + "1" + strings.Repeat("}", levels) }
	variant("a field this program does not know, 9,999 objects deep", `{"version":1,"current_height"`, `{"memo":`+deep(9999)+`,"version":1,"current_height"`)
	variant("a field this program does not know, 10,000 objects deep", `{"version":1,"current_height"`, `{"memo":`+deep(10000)+`,"version":1,"current_height"`)
	answers = append(answers, answerForBlock("something after the block", answerJoined(wire, "{}")))
	answers = append(answers, answerForBlock("null in place of a block", []byte(`null`)))
	answers = append(answers, answerForBlock("an empty block", []byte(`{}`)))

	type named struct {
		Height     int64  `json:"height"`
		Uniqueness string `json:"uniqueness"`
		ID         string `json:"id"`
	}
	var namedAnswers []named
	for _, c := range []named{{1, "answer key", ""}, {5, "answer key", ""}, {5, "", ""}, {0, "x", ""}, {-1, "x", ""}, {4905600, "miner 3 thread 7", ""}, {math.MaxInt64, "✓", ""}} {
		namedAnswers = append(namedAnswers, named{c.Height, c.Uniqueness, rewardTransactionID(c.Height, c.Uniqueness)})
	}

	// The shape of a reward transaction (checkRewardFormat), given the block
	// it is in.
	type rewardAnswer struct {
		Name   string      `json:"name"`
		Reward Transaction `json:"reward"`
		Height int64       `json:"block_height"`
		Date   int64       `json:"block_timestamp"`
		Error  string      `json:"error"`
	}
	var rewardAnswers []rewardAnswer
	reward := func(name string, change func(reward *Transaction)) {
		coinbase := answerReward(5, when, alice.Address, fifty)
		change(&coinbase)
		rewardAnswers = append(rewardAnswers, rewardAnswer{name, coinbase, base.Index, base.Timestamp, answerError(checkRewardFormat(coinbase, base))})
	}
	reward("a reward written the usual way", func(*Transaction) {})
	reward("a name ending in one digit", func(r *Transaction) { r.ID = "TX_COINBASE_H5_7" })
	reward("a name ending in 64 digits", func(r *Transaction) { r.ID = "TX_COINBASE_H5_" + strings.Repeat("a", 64) })
	reward("a name ending in 65 digits", func(r *Transaction) { r.ID = "TX_COINBASE_H5_" + strings.Repeat("a", 65) })
	reward("a name with nothing after the height", func(r *Transaction) { r.ID = "TX_COINBASE_H5_" })
	reward("a name ending in capital letters", func(r *Transaction) { r.ID = "TX_COINBASE_H5_AB" })
	reward("a name ending in something that is not hex", func(r *Transaction) { r.ID = "TX_COINBASE_H5_5_ab" })
	reward("a name for another height", func(r *Transaction) { r.ID = "TX_COINBASE_H6_ab" })
	reward("a name for a height that only starts the same", func(r *Transaction) { r.ID = "TX_COINBASE_H55_ab" })
	reward("version 2", func(r *Transaction) { r.Version = 2 })
	reward("a real key in place of the marker", func(r *Transaction) { r.PublicKey = alice.PublicKey })
	reward("a signature in place of the marker", func(r *Transaction) { r.Signature = strings.Repeat("0", 64) + "|" + strings.Repeat("0", 64) })
	reward("a size field that is not nought", func(r *Transaction) { r.DataSizeKB = 1 })
	reward("extra data", func(r *Transaction) { r.Extra = []byte("hello") })
	reward("a fee", func(r *Transaction) { r.FreeWillOffering = UnitsAmount(1) })
	reward("dated a second after its block", func(r *Transaction) { r.Timestamp++ })
	reward("a miner that is not an address", func(r *Transaction) { r.Witness = "NOBODY" })
	reward("no miner", func(r *Transaction) { r.Witness = "" })
	reward("no outputs at all", func(r *Transaction) { r.Outputs = nil })
	payMany := func(count int) func(r *Transaction) {
		return func(r *Transaction) {
			r.Outputs = nil
			for n := 0; n < count; n++ {
				r.Outputs = append(r.Outputs, answerPays(testAddress(fmt.Sprintf("miner %d", n)), 1000000))
			}
		}
	}
	reward("as many outputs as a reward may have", payMany(RewardMaxOutputs))
	reward("one output too many", payMany(RewardMaxOutputs+1))

	writeAnswerFile(t, "blocks.json",
		"Blocks. Each case is a message as another node could send it, read the way a node reads one (decodeBlockFromPeer). Then: the digest of its transactions (BlockTransactionsDigest), the text its identifier is the SHA-256 of (blockHeaderEncoding), that identifier (CalculateHash), the same with the nonce set to nought, which is what mining commits to (powCommitment), its size as the size limit counts it (blockSizeBytes), the work it counts for (BlockWork), and what the check of its shape says (checkBlockFormat). The shape check does not look at the transactions; reward_format does that for the reward, and small_chain.json has whole blocks judged against a chain.",
		struct {
			Cases   []blockAnswer  `json:"cases"`
			Named   []named        `json:"reward_names"`
			Rewards []rewardAnswer `json:"reward_format"`
		}{answers, namedAnswers, rewardAnswers})
}

// ---------------------------------------------------------------------------
// Difficulty
// ---------------------------------------------------------------------------

func writeDifficultyAnswers(t *testing.T) {
	type target struct {
		Difficulty int    `json:"difficulty"`
		Target     string `json:"target"`
	}
	var targets []target
	for _, difficulty := range []int{-1, 0, 1, 2, 3, 7, 4999, 5000, 65536, 2500000, 40000000, 1 << 32, HeartbeatMaxDifficulty, math.MaxInt64} {
		targets = append(targets, target{difficulty, HeartbeatTargetHex(difficulty)})
	}

	// Whether a hash meets a difficulty, on this network, whose lowest
	// difficulty is 5000.
	type met struct {
		Name       string `json:"name"`
		Hash       string `json:"hash"`
		Height     int64  `json:"height"`
		Difficulty int    `json:"difficulty"`
		Meets      bool   `json:"meets"`
	}
	var metAnswers []met
	meets := func(name, hash string, height int64, difficulty int) {
		metAnswers = append(metAnswers, met{name, hash, height, difficulty, HashMeetsDifficulty(hash, height, difficulty)})
	}
	exact := HeartbeatTargetHex(5000)
	exactNumber, _ := new(big.Int).SetString(exact, 16)
	meets("exactly the target", exact, 5, 5000)
	meets("one more than the target", padHex64(new(big.Int).Add(exactNumber, big.NewInt(1))), 5, 5000)
	meets("one less than the target", padHex64(new(big.Int).Sub(exactNumber, big.NewInt(1))), 5, 5000)
	meets("all noughts", strings.Repeat("0", 64), 5, 5000)
	meets("all f", strings.Repeat("f", 64), 5, 5000)
	meets("a difficulty below the network's lowest", strings.Repeat("0", 64), 5, 4999)
	meets("the genesis block's height", strings.Repeat("0", 64), 0, 5000)
	meets("a hash one digit short", strings.Repeat("0", 63), 5, 5000)
	meets("a hash one digit long", strings.Repeat("0", 65), 5, 5000)
	meets("odd form: the target itself in capital letters", strings.ToUpper(exact), 5, 5000)
	meets("odd form: all capital F, which no hash this program makes can be", strings.Repeat("F", 64), 5, 5000)
	highest := HeartbeatTargetHex(HeartbeatMaxDifficulty)
	highestNumber, _ := new(big.Int).SetString(highest, 16)
	meets("exactly the target of the highest difficulty there is", highest, 5, HeartbeatMaxDifficulty)
	meets("one more than the target of the highest difficulty there is", padHex64(new(big.Int).Add(highestNumber, big.NewInt(1))), 5, HeartbeatMaxDifficulty)

	// e to the power of a fraction, times 2^64, as the rule works it out.
	type factor struct {
		Numerator   int64  `json:"numerator"`
		Denominator int64  `json:"denominator"`
		Factor      string `json:"factor"`
	}
	scale := HeartbeatTargetSeconds * HeartbeatWindow * HeartbeatDriftDamping
	var factors []factor
	for _, numerator := range []int64{-91800, -90000, -88200, -45000, -9000, -1800, -200, -1, 0, 1, 200, 1800, 8800, 9000, 10600} {
		factors = append(factors, factor{numerator, scale, expStepFactor(numerator, scale).String()})
	}
	for _, pair := range [][2]int64{{1, 1}, {-1, 1}, {1, 2}, {-1, 2}, {1, 3}, {-2, 3}, {5, 1}, {-5, 1}, {0, 7}, {7, 1000000007}} {
		factors = append(factors, factor{pair[0], pair[1], expStepFactor(pair[0], pair[1]).String()})
	}

	// The arithmetic of the rule, given everything it reads.
	type retarget struct {
		ExponentialSteps   bool  `json:"exponential_steps"`
		ParentDifficulty   int64 `json:"parent_difficulty"`
		ParentSolveSeconds int64 `json:"parent_solve_seconds"`
		GapSeconds         int64 `json:"gap_seconds"`
		DriftSeconds       int64 `json:"drift_seconds"`
		MinimumDifficulty  int64 `json:"minimum_difficulty"`
		Difficulty         int64 `json:"difficulty"`
	}
	var retargets []retarget
	savedSteps := Params.ExponentialSteps
	work := func(exponential bool, parent, solve, gap, drift, minimum int64) {
		Params.ExponentialSteps = exponential
		retargets = append(retargets, retarget{exponential, parent, solve, gap, drift, minimum, heartbeatRetargetAnchored(parent, solve, gap, drift, minimum)})
	}
	for _, exponential := range []bool{true, false} {
		// On time, early, late, and at each edge of the rule.
		for _, solve := range []int64{math.MinInt64, -5, 0, 1, 2, 44, 45, 46, 90, 494, 495, 496, 100000, math.MaxInt64} {
			work(exponential, 2500000, solve, 0, 0, 5000)
		}
		for _, gap := range []int64{math.MinInt64, -1, 0, 359, 360, 361, 539, 540, 719, 720, 360 + 180*38, 360 + 180*39, 360 + 180*40, 1000000000, math.MaxInt64} {
			work(exponential, 2500000, 45, gap, 0, 5000)
			work(exponential, HeartbeatMaxDifficulty, 45, gap, 0, 5000)
		}
		for _, drift := range []int64{math.MinInt64, -1000000, -1801, -1800, -1799, -45, -1, 0, 1, 45, 1799, 1800, 1801, 1000000, math.MaxInt64} {
			work(exponential, 2500000, 45, 0, drift, 5000)
			work(exponential, 2500000, 30, 0, drift, 5000)
		}
		for _, parent := range []int64{math.MinInt64, -5, 0, 1, 2, 10, 19, 20, 21, 4999, 5000, 5001, 65535, 65536, 1 << 40, HeartbeatMaxDifficulty - 1, HeartbeatMaxDifficulty, HeartbeatMaxDifficulty + 1, 1 << 62, math.MaxInt64} {
			work(exponential, parent, 1, 0, 0, 1)
			work(exponential, parent, 45, 0, 0, 1)
			work(exponential, parent, 495, 0, 0, 1)
			work(exponential, parent, 44, 0, -45, 5000)
		}
		for _, minimum := range []int64{math.MinInt64, -1, 0, 1, 5000, 65536, HeartbeatMaxDifficulty, HeartbeatMaxDifficulty + 1, math.MaxInt64} {
			work(exponential, 5000, 495, 720, 0, minimum)
		}
	}
	dice := &answerDice{state: 20261202}
	parents := []int64{1, 5000, 5001, 6000, 65536, 100000, 2500000, 40000000, 123456789, 1 << 40, 1 << 50, HeartbeatMaxDifficulty - 1, HeartbeatMaxDifficulty}
	solves := []int64{1, 2, 10, 30, 44, 45, 46, 60, 90, 200, 400, 494, 495, 496, 3000}
	gaps := []int64{0, 0, 0, 0, 45, 300, 359, 360, 400, 539, 540, 900, 3000, 100000}
	drifts := []int64{-100000, -1800, -900, -45, -1, 0, 0, 0, 1, 45, 900, 1800, 100000}
	minimums := []int64{1, 5000, 5000, 65536}
	for n := 0; n < 300; n++ {
		work(n%6 != 5, dice.pick(parents), dice.pick(solves), dice.pick(gaps), dice.pick(drifts), dice.pick(minimums))
	}
	for n := 0; n < 200; n++ {
		parent := 5000 + int64(dice.next()%(1<<40))
		solve := 1 + int64(dice.next()%600)
		gap := int64(dice.next() % 1200)
		drift := int64(dice.next()%20001) - 10000
		work(true, parent, solve, gap, drift, 5000)
	}
	Params.ExponentialSteps = savedSteps

	type ramp struct {
		Height     int64 `json:"height"`
		GapSeconds int64 `json:"gap_seconds"`
		Counted    int64 `json:"counted_as"`
	}
	var ramps []ramp
	for _, height := range []int64{0, 1, 20, 21, 22, 24, 40, 59, 60, 61, 1000} {
		for _, gap := range []int64{-5, 0, 45, 359, 360, 539, 540, 1079, 1080, 5000, 100000} {
			ramps = append(ramps, ramp{height, gap, launchRampGap(height, gap)})
		}
	}

	writeAnswerFile(t, "difficulty.json",
		"The difficulty rule, in the parts that need no chain: the largest hash a difficulty allows (HeartbeatTargetHex), whether a hash meets a difficulty (HashMeetsDifficulty), e to a power in whole numbers (expStepFactor), the arithmetic of the rule (heartbeatRetargetAnchored, with the exponential steps every network uses and without them), and how late a block just after the launch window may count as being (launchRampGap). The rule applied to a real run of blocks is in small_chain.json, where every block is followed by the difficulty the next one would need.",
		struct {
			TargetSeconds       int64      `json:"target_seconds"`
			Window              int64      `json:"window"`
			MaxSolveSeconds     int64      `json:"max_solve_seconds"`
			MinDifficulty       int64      `json:"min_difficulty_where_none_is_named"`
			MaxDifficulty       int64      `json:"max_difficulty"`
			StallAfterSeconds   int64      `json:"stall_after_seconds"`
			StallStepSeconds    int64      `json:"stall_step_seconds"`
			MaxFutureSeconds    int64      `json:"max_future_drift_seconds"`
			LaunchBlocks        int64      `json:"launch_blocks"`
			RampBlocks          int64      `json:"ramp_blocks"`
			DriftDamping        int64      `json:"drift_damping"`
			DriftLimitPercent   int64      `json:"drift_limit_percent"`
			FractionBits        int64      `json:"fraction_bits"`
			MinDifficultyDevnet int64      `json:"min_difficulty_on_this_network"`
			Targets             []target   `json:"targets"`
			Met                 []met      `json:"hash_meets_difficulty"`
			Factors             []factor   `json:"e_to_a_power"`
			Retargets           []retarget `json:"retarget"`
			Ramps               []ramp     `json:"launch_ramp"`
		}{
			HeartbeatTargetSeconds, HeartbeatWindow, HeartbeatMaxSolveSeconds, HeartbeatMinDifficulty, HeartbeatMaxDifficulty,
			HeartbeatStallAfterSeconds, HeartbeatStallStepSeconds, HeartbeatMaxFutureDriftSeconds, HeartbeatLaunchBlocks, HeartbeatRampBlocks,
			HeartbeatDriftDamping, HeartbeatDriftLimitPercent, expFractionBits, minDifficultyAt(5),
			targets, metAnswers, factors, retargets, ramps,
		})
}

// ---------------------------------------------------------------------------
// Rewards, the vault, the sweep and the limits
// ---------------------------------------------------------------------------

type answerEconomics struct {
	BlockSeconds        int64 `json:"block_seconds"`
	EpochBlocks         int64 `json:"epoch_blocks"`
	EmissionEpochs      int64 `json:"emission_epochs"`
	InitialRewardUnits  int64 `json:"initial_reward_units"`
	SweepIntervalBlocks int64 `json:"sweep_interval_blocks"`
	SweepDivisor        int64 `json:"sweep_divisor"`
	VaultPayoutBlocks   int64 `json:"vault_payout_blocks"`
	MinOutputUnits      int64 `json:"min_output_units"`
	ReorgLimitBlocks    int64 `json:"reorg_limit_blocks"`
}

func answerEconomicsOf(e GenesisEconomics) answerEconomics {
	return answerEconomics{e.BlockSeconds, e.EpochBlocks, e.EmissionEpochs, e.InitialRewardUnits, e.SweepIntervalBlocks, e.SweepDivisor, e.VaultPayoutBlocks, e.MinOutputUnits, e.ReorgLimitBlocks}
}

func writeEconomicsAnswers(t *testing.T) {
	economics := *Params.Economics
	epoch := economics.EpochBlocks

	type reward struct {
		Height int64 `json:"height"`
		Units  int64 `json:"units"`
	}
	var rewards []reward
	for _, height := range []int64{math.MinInt64, -1, 0, 1, 2, epoch - 1, epoch, epoch + 1, 2 * epoch, 2*epoch + 1, 3 * epoch, 3*epoch + 1,
		4*epoch + 1, 5*epoch + 1, 6 * epoch, 6*epoch + 1, 7*epoch - 1, 7 * epoch, 7*epoch + 1, 8 * epoch, 1000000000000, math.MaxInt64} {
		rewards = append(rewards, reward{height, BlockRewardUnits(height)})
	}

	type swept struct {
		Units    int64 `json:"units"`
		SetAside int64 `json:"set_aside"`
		Stays    int64 `json:"stays"`
	}
	var sweeps []swept
	for _, units := range []int64{math.MinInt64, -1, 0, 1, 4, 5, 6, 9999, 10000, 12497, 12498, 12499, 12500, 12501, 12502, 12503, 12504, 12505,
		100000, 123456789, 5000000000, 10000000000, MaxAmountUnits, math.MaxInt64} {
		setAside, stays := sweepAmounts(units)
		sweeps = append(sweeps, swept{units, setAside, stays})
	}

	type accounted struct {
		Height           int64 `json:"height"`
		FeeUnits         int64 `json:"fee_units"`
		VaultBeforeUnits int64 `json:"vault_before_units"`
		RewardUnits      int64 `json:"reward_units"`
		VaultPayoutUnits int64 `json:"vault_payout_units"`
		MinerFeeUnits    int64 `json:"miner_fee_units"`
		VaultAfterUnits  int64 `json:"vault_after_units"`
		MinerAllowance   int64 `json:"miner_allowance_units"`
	}
	var accounts []accounted
	for _, c := range [][3]int64{
		{1, 0, 0}, {1, 12345, 0}, {1, 0, 1}, {1, 0, economics.VaultPayoutBlocks - 1}, {1, 0, economics.VaultPayoutBlocks},
		{1, 0, economics.VaultPayoutBlocks + 1}, {1, 777, 2*economics.VaultPayoutBlocks + 5}, {epoch + 1, 0, 123456789012345},
		{7*epoch + 1, 50000, 98112000000000000}, {7*epoch + 1, 0, 0}, {0, 0, 1000000000000}, {5, 0, MaxAmountUnits},
	} {
		a := accountForBlock(c[0], c[1], c[2])
		accounts = append(accounts, accounted{c[0], c[1], c[2], a.RewardUnits, a.VaultPayoutUnits, a.MinerFeeUnits, a.VaultAfterUnits, a.MinerAllowanceUnits()})
	}

	paidCount, paidBytes := paidTransferLimits()
	writeAnswerFile(t, "economics.json",
		"The reward at a height (BlockRewardUnits), what a sweep sets aside on a coin and what stays (sweepAmounts), where every unit of a block comes from and goes to (accountForBlock), and the limits that go with them, on this network's own figures.",
		struct {
			Economics            answerEconomics `json:"economics"`
			EmissionEndHeight    int64           `json:"emission_end_height"`
			TotalSupplyUnits     int64           `json:"total_supply_units"`
			MaxBlockBytes        int             `json:"max_block_bytes"`
			RewardReserveBytes   int             `json:"block_reward_reserve_bytes"`
			TransferBudgetBytes  int             `json:"block_transfer_budget_bytes"`
			TxMaxPerBlock        int             `json:"max_transactions_in_a_block"`
			TxMaxInputs          int             `json:"max_inputs"`
			TxMaxOutputs         int             `json:"max_outputs"`
			TxMaxAddressLength   int             `json:"max_address_length"`
			RewardMaxOutputs     int             `json:"max_reward_outputs"`
			RewardIDSuffixMax    int             `json:"max_reward_name_suffix"`
			FreeShareOfBlock     int             `json:"free_share_of_a_block_one_in"`
			PaidTransfersAtMost  int             `json:"paid_transfers_at_most"`
			PaidBytesAtMost      int             `json:"paid_bytes_at_most"`
			SmallestOutputUnits  int64           `json:"smallest_output_units"`
			ReorgOf100Allowed    bool            `json:"reorg_of_100_allowed"`
			ReorgOf101Allowed    bool            `json:"reorg_of_101_allowed"`
			RewardKeyMarker      string          `json:"reward_public_key_marker"`
			RewardSigMarker      string          `json:"reward_signature_marker"`
			GenesisTransactionID string          `json:"genesis_transaction_id"`
			GenesisRecipient     string          `json:"genesis_recipient"`
			EmptyUncleHash       string          `json:"empty_uncle_hash"`
			EmptyUncleMiner      string          `json:"empty_uncle_miner"`
			Rewards              []reward        `json:"reward_at_height"`
			Sweeps               []swept         `json:"sweep_amounts"`
			Accounts             []accounted     `json:"account_for_block"`
		}{
			answerEconomicsOf(economics), economics.EmissionEndHeight(), economics.TotalSupplyUnits(), Params.MaxBlockBytes,
			blockRewardReserveBytes, blockTransferBudgetBytes(), TxMaxPerBlock, TxMaxInputs, TxMaxOutputs, TxMaxAddressLength,
			RewardMaxOutputs, rewardIDSuffixMax, freeShareOfBlock, paidCount, paidBytes, minimumOutputUnits(),
			reorgDepthAllowed(100), reorgDepthAllowed(101), CoinbasePublicKeyMarker, CoinbaseSignatureMarker,
			genesisTransactionID, genesisRecipient, emptyUncleHash, emptyUncleMiner, rewards, sweeps, accounts,
		})
}

// ---------------------------------------------------------------------------
// Proof of work
// ---------------------------------------------------------------------------

func writeProofOfWorkAnswers(t *testing.T) {
	type keyed struct {
		Height    int64 `json:"height"`
		KeyHeight int64 `json:"key_height"`
	}
	var keyHeights []keyed
	for _, height := range []int64{-1, 0, 1, 2, 100, 101, 102, 1919, 1920, 1921, 2019, 2020, 2021, 2022, 3939, 3940, 3941, 3942, 5861, 100000, math.MaxInt64} {
		keyHeights = append(keyHeights, keyed{height, powKeyHeight(height)})
	}

	type era struct {
		Height        int64  `json:"height"`
		Algorithm     string `json:"algorithm"`
		MinDifficulty int64  `json:"min_difficulty"`
	}
	var eras []era
	for _, height := range []int64{0, 1, 2, 1920, 1000000} {
		eras = append(eras, era{height, powAlgorithmAt(height), minDifficultyAt(height)})
	}

	type blob struct {
		Commitment string `json:"commitment"`
		Nonce      uint32 `json:"nonce"`
		Blob       string `json:"blob"`
		Made       bool   `json:"made"`
	}
	var blobs []blob
	commitment := strings.Repeat("0123456789abcdef", 4)
	for _, c := range []blob{
		{commitment, 0, "", false}, {commitment, 1, "", false}, {commitment, 0x01020304, "", false}, {commitment, math.MaxUint32, "", false},
		{strings.ToUpper(commitment), 5, "", false}, {commitment[2:], 5, "", false}, {commitment + "00", 5, "", false},
		{"", 5, "", false}, {strings.Repeat("z", 64), 5, "", false},
	} {
		made, ok := powBlob(c.Commitment, c.Nonce)
		blobs = append(blobs, blob{c.Commitment, c.Nonce, hex.EncodeToString(made), ok})
	}

	// RandomX itself, with CVN's two settings (see internal/randomx). These
	// are worked out with the low-memory engine a node checks blocks with;
	// the full-memory engine a miner uses gives the same hashes.
	type hashed struct {
		Key   string `json:"key"`
		Input string `json:"input"`
		// Hash is RandomX's 32 bytes in the order it gives them. WorkValue is
		// the same bytes in the opposite order: the number the hash stands
		// for, which is what is compared with a target.
		Hash      string `json:"hash"`
		WorkValue string `json:"work_value"`
	}
	reverse := func(text string) string {
		raw, _ := hex.DecodeString(text)
		for i, j := 0, len(raw)-1; i < j; i, j = i+1, j-1 {
			raw[i], raw[j] = raw[j], raw[i]
		}
		return hex.EncodeToString(raw)
	}
	keyOne := sha256.Sum256([]byte("CVN answer key: RandomX key one"))
	keyTwo := sha256.Sum256([]byte("CVN answer key: RandomX key two"))
	blobOf := func(nonce uint32) []byte {
		made, _ := powBlob(commitment, nonce)
		return made
	}
	var hashes []hashed
	for _, key := range [][]byte{keyOne[:], keyTwo[:]} {
		engine, err := newRxLight(key)
		if err != nil {
			t.Fatalf("no RandomX engine could be made (each needs about 256 MB of memory): %v", err)
		}
		for _, input := range [][]byte{blobOf(0), blobOf(1), blobOf(math.MaxUint32), {}, []byte("CVN"), bytes.Repeat([]byte{0xa5}, 200)} {
			value := engine.hash(input)
			hashes = append(hashes, hashed{hex.EncodeToString(key), hex.EncodeToString(input), reverse(value), value})
			// The node's own check must give the same, by its own engine.
			if checked, ok := randomXVerify(key, input); len(input) > 0 && (!ok || checked != value) {
				t.Fatalf("the node's check and the engine disagree on input %x", input)
			}
		}
		engine.close()
	}

	// The node's check answers nothing at all for an empty key or an empty
	// input, whatever RandomX itself would make of them.
	type unanswered struct {
		Key      string `json:"key"`
		Input    string `json:"input"`
		Answered bool   `json:"answered"`
	}
	var unanswereds []unanswered
	for _, c := range [][2][]byte{{keyOne[:], {}}, {{}, blobOf(0)}, {{}, {}}} {
		_, ok := randomXVerify(c[0], c[1])
		unanswereds = append(unanswereds, unanswered{hex.EncodeToString(c[0]), hex.EncodeToString(c[1]), ok})
	}

	// A whole block's proof, checked against a key block named by its
	// identifier (blockProofJudged). None of these nonces is likely to be a
	// winning one; real winning blocks are in the exported chain.
	type proved struct {
		Block      Block  `json:"block"`
		KeyBlock   string `json:"key_block_hash"`
		Difficulty int    `json:"difficulty"`
		Blob       string `json:"blob"`
		WorkValue  string `json:"work_value"`
		Target     string `json:"target"`
		Valid      bool   `json:"valid"`
		Checked    bool   `json:"checked"`
	}
	alice := answerKeyFor("alice")
	const when = int64(1794614700)
	var proofs []proved
	for _, nonce := range []int64{0, 1, 2, 4294967295, 4294967296, -1} {
		block := Block{
			Version: 1, Index: 5, Timestamp: when, PrevHash: strings.Repeat("ab", 32), Difficulty: 5000, Nonce: nonce,
			Transactions: []Transaction{answerReward(5, when, alice.Address, 50*UnitsPerCVN)},
			UncleHash:    emptyUncleHash, UncleMiner: emptyUncleMiner,
		}
		block.Hash = CalculateHash(block)
		entry := proved{Block: block, KeyBlock: hex.EncodeToString(keyOne[:]), Difficulty: 5000, Target: HeartbeatTargetHex(5000)}
		entry.Valid, entry.Checked = blockProofJudged(block, 5000, entry.KeyBlock)
		if nonce >= 0 && nonce < powNonceLimit {
			made, _ := powBlob(powCommitment(block), uint32(nonce))
			entry.Blob = hex.EncodeToString(made)
			entry.WorkValue, _ = randomXVerify(keyOne[:], made)
		}
		proofs = append(proofs, entry)
	}

	writeAnswerFile(t, "proof_of_work.json",
		"Proof of work. Which earlier block's identifier is the RandomX key at a height (powKeyHeight), the algorithm and lowest difficulty at a height (powAlgorithmAt, minDifficultyAt), the 43 bytes that are hashed (powBlob: a 1, six noughts, the 32-byte commitment, and the nonce as four bytes, lowest first), RandomX hashes under CVN's two settings, and a block's whole proof judged (blockProofJudged). All bytes are written as hex.",
		struct {
			KeyEpochBlocks   int64        `json:"key_epoch_blocks"`
			KeyLagBlocks     int64        `json:"key_lag_blocks"`
			BlobSize         int          `json:"blob_size"`
			BlobNonceOffset  int          `json:"blob_nonce_offset"`
			NonceLimit       int64        `json:"nonce_limit"`
			ArgonSalt        string       `json:"randomx_argon_salt_hex"`
			DatasetBaseSize  int64        `json:"randomx_dataset_base_size"`
			DatasetExtraSize int64        `json:"randomx_dataset_extra_size"`
			KeyHeights       []keyed      `json:"key_height"`
			Eras             []era        `json:"at_height"`
			Blobs            []blob       `json:"blobs"`
			Hashes           []hashed     `json:"randomx"`
			Unanswered       []unanswered `json:"node_check_gives_no_answer"`
			Proofs           []proved     `json:"block_proofs"`
		}{
			Params.KeyEpochBlocks, Params.KeyLagBlocks, powBlobSize, powBlobNonceOffset, powNonceLimit,
			hex.EncodeToString([]byte(randomx.RANDOMX_ARGON_SALT)), randomx.RANDOMX_DATASET_BASE_SIZE, randomx.RANDOMX_DATASET_EXTRA_SIZE,
			keyHeights, eras, blobs, hashes, unanswereds, proofs,
		})
}

// ---------------------------------------------------------------------------
// Bitcoin headers
// ---------------------------------------------------------------------------

func writeBitcoinAnswers(t *testing.T) {
	type compact struct {
		Bits   uint32 `json:"bits"`
		Target string `json:"target"`
		Usable bool   `json:"usable"`
		// Back is the target written in the compact form again.
		Back uint32 `json:"written_back"`
	}
	var compacts []compact
	for _, bits := range []uint32{
		0x1d00ffff, 0x170859cc, 0x17021673, 0x1b0404cb, 0x03000001, 0x03123456, 0x04123456, 0x05009234,
		0x02000001, 0x20000001, 0x207fffff, 0x21000001, 0x1d800000, 0x1d000000, 0x00000000, 0xffffffff, 0x037fffff, 0x04008000,
	} {
		entry := compact{Bits: bits}
		if target, ok := compactTarget(bits); ok {
			entry.Usable, entry.Target, entry.Back = true, target.Text(16), compactFromTarget(target)
		}
		compacts = append(compacts, entry)
	}

	type written struct {
		Target string `json:"target"`
		Bits   uint32 `json:"bits"`
	}
	var writtens []written
	for _, text := range []string{"0", "1", "7f", "80", "ff", "7fff", "8000", "7fffff", "800000", "ffffff", "1000000", "12345678", "ffffffff",
		"80000000000000000000", "ffff0000000000000000000000000000000000000000000000000000", strings.Repeat("f", 64)} {
		target, _ := new(big.Int).SetString(text, 16)
		writtens = append(writtens, written{text, compactFromTarget(target)})
	}

	type next struct {
		LastBits  uint32 `json:"last_bits"`
		FirstTime int64  `json:"first_time"`
		LastTime  int64  `json:"last_time"`
		Bits      uint32 `json:"bits"`
	}
	var nexts []next
	const start = int64(1794000000)
	period := bitcoinPeriodSeconds
	for _, c := range []next{
		{0x17021673, start, start + period, 0}, {0x17021673, start, start + period - 600, 0},
		{0x17021673, start, start + period/2, 0}, {0x17021673, start, start + period*2, 0},
		{0x17021673, start, start + period/4, 0}, {0x17021673, start, start + period/4 - 1, 0},
		{0x17021673, start, start + 1, 0}, {0x17021673, start, start - 1000, 0},
		{0x17021673, start, start + period*4, 0}, {0x17021673, start, start + period*4 + 1, 0},
		{0x17021673, start, start + period*40, 0}, {0x1d00ffff, start, start + period*4, 0},
		{0x1d00ffff, start, start + period, 0}, {0x1c7fffff, start, start + period*3, 0},
		{0x1d800000, start, start + period, 0},
	} {
		nexts = append(nexts, next{c.LastBits, c.FirstTime, c.LastTime, nextBitcoinBits(c.LastBits, c.FirstTime, c.LastTime)})
	}

	// A header offered as the block a network starts from (parseBitcoinHeader).
	type anchor struct {
		Name      string `json:"name"`
		Header    string `json:"header"`
		Hash      string `json:"hash"`
		Timestamp int64  `json:"timestamp"`
		Error     string `json:"error"`
	}
	var anchors []anchor
	offer := func(name, header string) {
		hash, timestamp, err := parseBitcoinHeader(header)
		anchors = append(anchors, anchor{name, header, hash, timestamp, answerError(err)})
	}
	offer("Bitcoin block 800,000", testHeaderA)
	offer("Bitcoin block 800,001", testHeaderB)
	offer("Bitcoin block 975,744, which this program follows Bitcoin's headers from", bitcoinStart.Header)
	offer("the same in capital letters with blank space around it", "  "+strings.ToUpper(testHeaderA)+"\r\n")
	offer("Bitcoin's very first block: real, with far too little work", bitcoinFirstHeader)
	offer("two digits short", testHeaderA[:158])
	offer("two digits long", testHeaderA+"00")
	offer("a character that is not hex", "zz"+testHeaderA[2:])
	offer("one digit of the nonce changed", testHeaderA[:159]+answerOtherDigit(testHeaderA[159]))
	offer("one digit of the date changed", testHeaderA[:137]+answerOtherDigit(testHeaderA[137])+testHeaderA[138:])
	offer("empty", "")

	// A header as it is followed, one after another (decodeBitcoinHeader).
	type followed struct {
		Header string `json:"header"`
		Hash   string `json:"hash"`
		Prev   string `json:"prev"`
		Time   int64  `json:"time"`
		Bits   uint32 `json:"bits"`
		Meets  bool   `json:"meets_its_target"`
		Work   string `json:"work"`
	}
	var followeds []followed
	for _, text := range []string{testHeaderA, testHeaderB, bitcoinStart.Header, bitcoinFirstHeader} {
		raw, _ := hex.DecodeString(text)
		header, err := decodeBitcoinHeader(raw)
		if err != nil {
			t.Fatal(err)
		}
		followeds = append(followeds, followed{text, header.hashHex(), reversedHex(header.prev), header.time, header.bits, header.meetsItsTarget(), header.work().String()})
	}

	writeAnswerFile(t, "bitcoin.json",
		"Bitcoin block headers, which a network's first block is tied to. A target in Bitcoin's compact form (compactTarget) and back (compactFromTarget), the target of the next 2,016 blocks (nextBitcoinBits), a header offered as the block a network starts from (parseBitcoinHeader), and a header as it is followed (decodeBitcoinHeader). Following a run of headers from one node to the next (bitcoinHeaderChain) is not here yet. Targets are written as hex without leading noughts, and work as a decimal number.",
		struct {
			PeriodBlocks      int64      `json:"period_blocks"`
			PeriodSeconds     int64      `json:"period_seconds"`
			EasiestBits       uint32     `json:"easiest_bits"`
			AnchorEasiestBits uint32     `json:"anchor_easiest_bits"`
			ClockAllowance    int64      `json:"clock_allowance_seconds"`
			StartHeight       int64      `json:"followed_from_height"`
			Compacts          []compact  `json:"compact_to_target"`
			Writtens          []written  `json:"target_to_compact"`
			Nexts             []next     `json:"next_bits"`
			Anchors           []anchor   `json:"offered_as_an_anchor"`
			Followeds         []followed `json:"followed"`
		}{
			bitcoinPeriodBlocks, bitcoinPeriodSeconds, bitcoinEasiestBits, bitcoinAnchorEasiestBits, bitcoinClockAllowance,
			bitcoinStart.Height, compacts, writtens, nexts, anchors, followeds,
		})
}

// ---------------------------------------------------------------------------
// The first block
// ---------------------------------------------------------------------------

func writeGenesisAnswers(t *testing.T) {
	type genesis struct {
		Name             string `json:"name"`
		NetworkName      string `json:"network_name"`
		BitcoinHeight    int64  `json:"bitcoin_height"`
		BitcoinHeader    string `json:"bitcoin_header"`
		NotBefore        int64  `json:"not_before"`
		Error            string `json:"error"`
		BitcoinHash      string `json:"bitcoin_hash"`
		GenesisTimestamp int64  `json:"genesis_timestamp"`
		// DifficultyClockStart is the date the difficulty rule counts every
		// earlier date as (difficultyClockStart).
		DifficultyClockStart int64  `json:"difficulty_clock_start"`
		Statement            string `json:"statement"`
		Block                *Block `json:"block"`
	}
	var answers []genesis
	saved := Params
	defer func() { Params = saved; applyParams() }()

	built := buildGenesisBlock()
	answers = append(answers, genesis{
		Name: "the development network as it is released: a statement in place of an anchor", NetworkName: Params.Name,
		GenesisTimestamp: Params.GenesisTimestamp, DifficultyClockStart: difficultyClockStart(), Statement: genesisStatement(), Block: &built,
	})

	anchored := func(name string, height int64, header string, notBefore int64) {
		Params = saved
		Params.Anchor = GenesisAnchor{BitcoinHeight: height, NotBefore: notBefore}
		Params.GenesisTimestamp = 0
		entry := genesis{Name: name, NetworkName: Params.Name, BitcoinHeight: height, BitcoinHeader: header, NotBefore: notBefore}
		if err := useAnchorHeader(header); err != nil {
			entry.Error = err.Error()
		} else {
			block := buildGenesisBlock()
			entry.BitcoinHash, entry.GenesisTimestamp = Params.Anchor.BitcoinHash, Params.GenesisTimestamp
			entry.DifficultyClockStart, entry.Statement, entry.Block = difficultyClockStart(), genesisStatement(), &block
		}
		answers = append(answers, entry)
	}
	anchored("started from Bitcoin block 800,000", 800000, testHeaderA, 0)
	anchored("started from Bitcoin block 800,001", 800001, testHeaderB, 0)
	anchored("the same header given in capital letters", 800000, strings.ToUpper(testHeaderA), 0)
	anchored("announced at the very second the Bitcoin block is dated", 800000, testHeaderA, testHeaderTime)
	anchored("a Bitcoin block dated a second before the announcement", 800000, testHeaderA, testHeaderTime+1)
	anchored("a header with too little work", 800000, bitcoinFirstHeader, 0)
	Params = saved

	writeAnswerFile(t, "genesis.json",
		"A network's first block (buildGenesisBlock). The development network as released carries a statement in place of an anchor. A network started from a Bitcoin block takes its date from that block's header, less two hours, and writes the block's height and hash into its own first block (useAnchorHeader, genesisStatement). The cases here are all on the network named 'devnet', with the anchor changed.",
		answers)
}

// ---------------------------------------------------------------------------
// A small chain
// ---------------------------------------------------------------------------

type answerCoin struct {
	Key         string `json:"key"`
	AmountUnits int64  `json:"amount_units"`
	Recipient   string `json:"recipient"`
	Age         int64  `json:"age"`
	HeldUnits   int64  `json:"held_units"`
}

type answerProbe struct {
	SecondsAfter int64 `json:"seconds_after"`
	Difficulty   int   `json:"difficulty"`
}

// answerTotals is everything the rules keep, as it stands after a block,
// without the coins one by one.
type answerTotals struct {
	Height        int64  `json:"height"`
	TipHash       string `json:"tip_hash"`
	TotalWork     string `json:"total_work"`
	VaultUnits    int64  `json:"vault_units"`
	SetAsideUnits int64  `json:"set_aside_units"`
	// Balances are what each address's coins give when spent.
	Balances map[string]int64 `json:"balances"`
	// CoinCount and CoinSetDigest describe every unspent coin. The digest is
	// the SHA-256 of one line for each coin, in the order of their keys as
	// bytes: key|amount|recipient|age|held and a line end.
	CoinCount     int    `json:"coin_count"`
	CoinSetDigest string `json:"coin_set_digest"`
	// NextDifficulty is the difficulty the next block would need if it were
	// dated this many seconds after this one.
	NextDifficulty []answerProbe `json:"next_difficulty"`
}

// answerState is the totals and what one block did to the coins.
type answerState struct {
	answerTotals
	// CoinsWritten are the coins this block made or changed, as they now
	// stand, and CoinsRemoved the keys of the coins it took away.
	CoinsWritten []answerCoin `json:"coins_written"`
	CoinsRemoved []string     `json:"coins_removed"`
}

// answerTotalsNow reads the totals, and every coin, as they stand.
func answerTotalsNow(t *testing.T) (answerTotals, []answerCoin) {
	t.Helper()
	tip := GetLatestBlockInternal()
	coins := answerCoinsNow(t)
	totals := answerTotals{
		Height: tip.Index, TipHash: tip.Hash, TotalWork: chainWorkThrough(tip.Index).String(),
		VaultUnits: VaultBalanceUnits(), CoinCount: len(coins), CoinSetDigest: answerCoinSetDigest(coins),
		Balances: make(map[string]int64),
	}
	RebuildStateBalanceCacheInternal()
	BalanceCacheMutex.RLock()
	for address, units := range StateBalanceCache {
		totals.Balances[address] = units
	}
	BalanceCacheMutex.RUnlock()
	totals.SetAsideUnits = SetAsideTotalUnits()
	for _, seconds := range []int64{1, 45, 359, 360, 539, 540, 1079, 1080, 5000, 100000} {
		totals.NextDifficulty = append(totals.NextDifficulty, answerProbe{seconds, CalculateNextDifficulty(tip, tip.Timestamp+seconds)})
	}
	return totals, coins
}

type answerChainBlock struct {
	Note  string      `json:"note"`
	Block Block       `json:"block"`
	After answerState `json:"after"`
}

type answerRefusedBlock struct {
	Name string `json:"name"`
	// OnHeight and OnHash name the newest block of the chain at the moment
	// this block was offered.
	OnHeight int64  `json:"on_height"`
	OnHash   string `json:"on_hash"`
	Block    Block  `json:"block"`
	// Verdict is what the node says of the block: breaks_a_rule, or
	// not_judged for a block that is not accepted and not held against
	// whoever sent it.
	Verdict string `json:"verdict"`
	// TransactionsError is what the rules for a block's transactions alone
	// say of it (ValidateBlockTransactions), whether or not the verdict was
	// reached there. Empty when they have no complaint.
	TransactionsError string `json:"transactions_error"`
}

type answerChain struct {
	t       *testing.T
	coins   map[string]answerCoin
	blocks  []answerChainBlock
	refused []answerRefusedBlock
}

func answerVerdictName(verdict blockVerdict) string {
	switch verdict {
	case blockSound:
		return "sound"
	case blockBreaksARule:
		return "breaks_a_rule"
	case blockOwnDamage:
		return "own_damage"
	default:
		return "not_judged"
	}
}

func answerCoinsNow(t *testing.T) []answerCoin {
	t.Helper()
	var coins []answerCoin
	err := GlobalBoltEngine.View(func(dbTx *bbolt.Tx) error {
		return dbTx.Bucket(utxoBucket).ForEach(func(key, value []byte) error {
			var record UTXORecord
			if err := json.Unmarshal(value, &record); err != nil {
				return fmt.Errorf("coin %s: %w", key, err)
			}
			coins = append(coins, answerCoin{string(key), record.Amount.Units(), record.Recipient, record.Age, record.HeldUnits})
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Slice(coins, func(i, j int) bool { return coins[i].Key < coins[j].Key })
	return coins
}

func answerCoinSetDigest(coins []answerCoin) string {
	hash := sha256.New()
	for _, coin := range coins {
		fmt.Fprintf(hash, "%s|%d|%s|%d|%d\n", coin.Key, coin.AmountUnits, coin.Recipient, coin.Age, coin.HeldUnits)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// state reads everything the rules keep, and what changed since it was last
// read.
func (c *answerChain) state() answerState {
	totals, coins := answerTotalsNow(c.t)
	state := answerState{answerTotals: totals, CoinsWritten: []answerCoin{}, CoinsRemoved: []string{}}

	now := make(map[string]answerCoin, len(coins))
	for _, coin := range coins {
		now[coin.Key] = coin
		if before, had := c.coins[coin.Key]; !had || before != coin {
			state.CoinsWritten = append(state.CoinsWritten, coin)
		}
	}
	for key := range c.coins {
		if _, still := now[key]; !still {
			state.CoinsRemoved = append(state.CoinsRemoved, key)
		}
	}
	sort.Strings(state.CoinsRemoved)
	c.coins = now
	return state
}

// answerMined finds the first nonce, counting up from nought, that gives the
// block the work its difficulty asks for.
func answerMined(block Block) Block {
	digest := BlockTransactionsDigest(block.Index, block.Transactions)
	target := HeartbeatTargetHex(block.Difficulty)
	for nonce := int64(0); ; nonce++ {
		block.Nonce = nonce
		block.Hash = CalculateHashWithTxDigest(block, digest)
		if block.Hash <= target {
			return block
		}
	}
}

// build makes the next block without storing it. With no `shape` it is the
// block an honest miner working alone would make: it claims everything the
// block allows. `shape` may change anything before the block is mined.
func (c *answerChain) build(gapSeconds int64, miner string, transfers []Transaction, shape func(block *Block, allowedUnits int64)) Block {
	tip := GetLatestBlockInternal()
	height, timestamp := tip.Index+1, tip.Timestamp+gapSeconds
	var feeUnits int64
	for _, tx := range transfers {
		feeUnits += tx.FreeWillOffering.Units()
	}
	allowed := accountForBlock(height, feeUnits, VaultBalanceUnits()).MinerAllowanceUnits()
	claimed := allowed
	if claimed < minimumOutputUnits() {
		// Too little to make a coin of: it stays in the vault.
		claimed = 0
	}
	block := Block{
		Version: 1, Index: height, Timestamp: timestamp, PrevHash: tip.Hash,
		Difficulty:   CalculateNextDifficulty(tip, timestamp),
		Transactions: append([]Transaction{answerReward(height, timestamp, miner, claimed)}, transfers...),
		UncleHash:    emptyUncleHash, UncleMiner: emptyUncleMiner,
	}
	if shape != nil {
		shape(&block, allowed)
	}
	return answerMined(block)
}

// add makes the next block, has the node judge it, and stores it.
func (c *answerChain) add(note string, gapSeconds int64, miner string, transfers []Transaction, shape func(block *Block, allowedUnits int64)) Block {
	c.t.Helper()
	block := c.build(gapSeconds, miner, transfers, shape)
	if verdict := judgeBlock(block); verdict != blockSound {
		c.t.Fatalf("block #%d (%s) was meant to be sound and was judged %s", block.Index, note, answerVerdictName(verdict))
	}
	if !SaveBlockToStorageInternal(block) {
		c.t.Fatalf("block #%d (%s) was not stored", block.Index, note)
	}
	c.blocks = append(c.blocks, answerChainBlock{Note: note, Block: block, After: c.state()})
	return block
}

// until adds plain blocks, 45 seconds apart, until the chain is `height` high.
func (c *answerChain) until(height int64, miner string) {
	c.t.Helper()
	for GetLatestBlockInternal().Index < height {
		c.add("", 45, miner, nil, nil)
	}
	if at := GetLatestBlockInternal().Index; at != height {
		c.t.Fatalf("the chain is %d blocks high where the script expects %d", at, height)
	}
}

// refuse has the node judge a block that must not be accepted, and writes
// down what it said.
func (c *answerChain) refuse(name string, block Block) {
	c.t.Helper()
	tip := GetLatestBlockInternal()
	verdict := judgeBlock(block)
	if verdict == blockSound {
		c.t.Fatalf("the block that %s was meant to be refused and was judged sound", name)
	}
	entry := answerRefusedBlock{Name: name, OnHeight: tip.Index, OnHash: tip.Hash, Block: block, Verdict: answerVerdictName(verdict)}
	if block.Index == tip.Index+1 && block.PrevHash == tip.Hash {
		err := GlobalBoltEngine.View(func(dbTx *bbolt.Tx) error {
			vaultBefore, err := readVaultUnits(dbTx, tip.Index, tip.Hash)
			if err != nil {
				return err
			}
			_, _, ruleErr := ValidateBlockTransactions(block, bucketLookup(dbTx.Bucket(utxoBucket)), vaultBefore)
			entry.TransactionsError = answerError(ruleErr)
			return nil
		})
		if err != nil {
			c.t.Fatal(err)
		}
	}
	if now := GetLatestBlockInternal(); now.Hash != tip.Hash {
		c.t.Fatalf("judging the block that %s moved the chain", name)
	}
	c.refused = append(c.refused, entry)
}

// answerCoinInput names a coin of the chain to spend, stating what it gives
// its spender. A coin that is not there is stated as nought.
func answerCoinInput(txID string, index int) UTXOInput {
	input := UTXOInput{SourceTxID: txID, Index: index}
	_ = GlobalBoltEngine.View(func(dbTx *bbolt.Tx) error {
		var record UTXORecord
		if raw := dbTx.Bucket(utxoBucket).Get([]byte(utxoKey(txID, index))); raw != nil && json.Unmarshal(raw, &record) == nil {
			input.AmountUnits = record.SpendUnits()
		}
		return nil
	})
	return input
}

// writeAnchoredChainAnswers writes a short chain on a network that starts
// from a Bitcoin block. Such a network's first block is dated two hours
// before the Bitcoin block's own time, and blocks may be dated inside those
// two hours. For the difficulty rule all such dates count as the Bitcoin
// block's time (difficultyClock): no time passes between them, so difficulty
// can only rise, however the blocks are dated.
func writeAnchoredChainAnswers(t *testing.T) {
	// The chain written before this one is done with. Its file is closed
	// here, so that this chain's does not take its place while it is open.
	if GlobalBoltEngine != nil {
		GlobalBoltEngine.Close()
		GlobalBoltEngine = nil
	}
	startTestChain(t, "devnet", func() {
		Params.Anchor = GenesisAnchor{BitcoinHeight: 800000}
		Params.GenesisTimestamp = 0
		if err := useAnchorHeader(testHeaderA); err != nil {
			t.Fatal(err)
		}
		Params.PowSchedule = []PowEra{{FromHeight: 1, Algorithm: PowSHA256, MinDifficulty: 16}}
		Params.HeartbeatInitialDifficulty = 4096
	})
	alice := answerKeyFor("alice")
	chain := &answerChain{t: t, coins: make(map[string]answerCoin)}
	genesis := GetLatestBlockInternal()
	afterGenesis := chain.state()

	chain.add("the first block, dated before the Bitcoin block's own time", 45, alice.Address, nil, nil)
	chain.until(10, alice.Address)
	chain.add("dated 6,500 seconds on and still before the Bitcoin block's own time: for the difficulty rule no time has passed", 6500, alice.Address, nil, nil)
	chain.add("dated 280 seconds on, which is 30 seconds after the Bitcoin block's own time", 280, alice.Address, nil, nil)
	chain.until(25, alice.Address)
	chain.add("dated 400 seconds after its parent, after the launch window", 400, alice.Address, nil, nil)
	chain.until(30, alice.Address)
	if last := GetLatestBlockInternal(); chain.blocks[10].Block.Timestamp >= difficultyClockStart() || last.Timestamp <= difficultyClockStart() {
		t.Fatalf("the chain was meant to cross the Bitcoin block's own time after block 11")
	}

	type settings struct {
		Name                 string          `json:"name"`
		BitcoinHeight        int64           `json:"bitcoin_anchor_height"`
		BitcoinHeader        string          `json:"bitcoin_anchor_header"`
		GenesisTimestamp     int64           `json:"genesis_timestamp"`
		DifficultyClockStart int64           `json:"difficulty_clock_start"`
		GenesisStatement     string          `json:"genesis_statement"`
		MaxBlockBytes        int             `json:"max_block_bytes"`
		ProofOfWork          string          `json:"proof_of_work"`
		MinDifficulty        int64           `json:"min_difficulty"`
		InitialDifficulty    int64           `json:"initial_difficulty"`
		ReliefNotInherited   bool            `json:"relief_not_inherited"`
		ExponentialSteps     bool            `json:"exponential_steps"`
		Economics            answerEconomics `json:"economics"`
	}
	writeAnswerFile(t, "anchored_chain.json",
		"A chain of thirty blocks on a network that starts from a Bitcoin block. The first eleven blocks are dated inside the two hours before that Bitcoin block's own time, where every date counts, for the difficulty rule alone, as the Bitcoin block's time. Every block was judged sound by the node and stored, and is followed by what the rules keep and by the difficulty the next block would need at several dates. It is mined with plain SHA-256 where a real network uses RandomX.",
		struct {
			Settings     settings           `json:"settings"`
			Genesis      Block              `json:"genesis"`
			AfterGenesis answerState        `json:"after_genesis"`
			Blocks       []answerChainBlock `json:"blocks"`
		}{
			settings{Params.Name, Params.Anchor.BitcoinHeight, Params.Anchor.BitcoinHeader, Params.GenesisTimestamp, difficultyClockStart(),
				genesisStatement(), Params.MaxBlockBytes, powAlgorithmAt(1), minDifficultyAt(1), launchDifficulty(),
				Params.ReliefNotInherited, Params.ExponentialSteps, answerEconomicsOf(*Params.Economics)},
			genesis, afterGenesis, chain.blocks,
		})
}

func writeSmallChainAnswers(t *testing.T) {
	// A small economy, so that what takes years on the launch figures is
	// seen within a hundred blocks: the reward halves every 30 blocks and
	// ends after 90, a coin is swept after 25 blocks unmoved, and the vault
	// pays out a fiftieth of itself with every block.
	economics := GenesisEconomics{
		BlockSeconds: 45, EpochBlocks: 30, EmissionEpochs: 3, InitialRewardUnits: 50 * UnitsPerCVN,
		SweepIntervalBlocks: 25, SweepDivisor: 5, VaultPayoutBlocks: 50, MinOutputUnits: 10000, ReorgLimitBlocks: 100,
	}
	// startTestChain mines with plain SHA-256 in place of RandomX. The
	// difficulty starts at 4,096 and may fall as low as 16, so that it has
	// room to move both ways: a chain that sat at its lowest difficulty
	// would show nothing of how late blocks are relieved.
	startTestChain(t, "devnet", func() {
		Params.Economics = &economics
		Params.PowSchedule = []PowEra{{FromHeight: 1, Algorithm: PowSHA256, MinDifficulty: 16}}
		Params.HeartbeatInitialDifficulty = 4096
	})
	alice, bob, carol := answerKeyFor("alice"), answerKeyFor("bob"), answerKeyFor("carol")
	chain := &answerChain{t: t, coins: make(map[string]answerCoin)}
	genesis := GetLatestBlockInternal()
	afterGenesis := chain.state()

	rewardOf := func(height int64) string { return chain.blocks[height-1].Block.Transactions[0].ID }
	dated := func() int64 { return GetLatestBlockInternal().Timestamp }
	const cvnUnits = UnitsPerCVN

	// The launch window: blocks 1 to 20.
	chain.add("the first block after the genesis block", 45, alice.Address, nil, nil)
	chain.until(4, alice.Address)
	chain.add("dated one second after its parent, inside the launch window", 1, alice.Address, nil, nil)
	chain.until(7, alice.Address)
	chain.add("dated 500 seconds after its parent: no relief is given inside the launch window", 500, alice.Address, nil, nil)
	chain.until(20, alice.Address)
	chain.add("the first block after the launch window", 45, alice.Address, nil, nil)

	// Block 22: a payment with a fee, change, and three small coins.
	pay := answerTransfer(alice, dated(), []UTXOInput{answerCoinInput(rewardOf(1), 0)}, []UTXOOutput{
		answerPays(bob.Address, 20*cvnUnits), answerPays(bob.Address, 10000), answerPays(carol.Address, 12499), answerPays(carol.Address, 12498),
		answerPays(alice.Address, 30*cvnUnits-10000-12499-12498-100000),
	}, 100000)
	chain.add("a transfer that pays a fee, with change and three small coins; mined by another address", 45, carol.Address, []Transaction{pay}, nil)

	// Block 23: two transfers, one that pays a fee and one that does not.
	split := answerTransfer(bob, dated(), []UTXOInput{answerCoinInput(pay.ID, 0)}, []UTXOOutput{
		answerPays(alice.Address, 5*cvnUnits), answerPays(carol.Address, 5*cvnUnits), answerPays(bob.Address, 10*cvnUnits-10000),
	}, 10000)
	whole := answerTransfer(alice, dated(), []UTXOInput{answerCoinInput(rewardOf(2), 0)}, []UTXOOutput{answerPays(bob.Address, 50*cvnUnits)}, 0)
	chain.add("two transfers, one that pays a fee and one that pays none", 45, alice.Address, []Transaction{split, whole}, nil)

	chain.add("dated 400 seconds after its parent: mined at a halved difficulty", 400, alice.Address, nil, nil)
	chain.add("the block after a late one: the relief is not inherited", 45, alice.Address, nil, nil)
	chain.until(26, alice.Address)
	chain.add("dated 5000 seconds after its parent, soon after the launch window: only part of the relief is given", 5000, alice.Address, nil, nil)
	chain.until(29, alice.Address)
	for n := 0; n < 3; n++ {
		chain.add("dated one second after its parent", 1, alice.Address, nil, nil)
	}
	chain.until(34, alice.Address)
	chain.add("dated 3000 seconds after its parent: a long stall", 3000, alice.Address, nil, nil)
	chain.until(39, alice.Address)

	chain.add("a reward shared between three addresses, as a pool pays its miners", 45, alice.Address, nil, func(block *Block, allowed int64) {
		block.Transactions[0].Outputs = []UTXOOutput{
			answerPays(alice.Address, allowed/2), answerPays(bob.Address, allowed/4), answerPays(carol.Address, allowed-allowed/2-allowed/4),
		}
	})
	chain.add("a miner that claims one CVN less than the block allows: the rest goes to the vault", 45, alice.Address, nil, func(block *Block, allowed int64) {
		block.Transactions[0].Outputs = []UTXOOutput{answerPays(alice.Address, allowed-cvnUnits)}
	})
	chain.add("a miner that claims nothing at all: the whole reward goes to the vault", 45, bob.Address, nil, func(block *Block, allowed int64) {
		block.Transactions[0].Outputs = nil
	})
	chain.until(44, alice.Address)

	// Block 45: a coin that a sweep has touched is spent, fifth and all.
	swept := answerCoinInput(rewardOf(3), 0)
	chain.add("a swept coin is spent: its amount and the fifth set aside on it go together", 45, alice.Address,
		[]Transaction{answerTransfer(alice, dated(), []UTXOInput{swept}, []UTXOOutput{answerPays(bob.Address, swept.AmountUnits)}, 0)}, nil)

	// Blocks that must be refused, offered on top of block 45.
	spendable := answerCoinInput(rewardOf(44), 0)
	other := answerCoinInput(rewardOf(43), 0)
	payBob := func(input UTXOInput, units, feeUnits int64) Transaction {
		outputs := []UTXOOutput{answerPays(bob.Address, units)}
		if change := input.AmountUnits - units - feeUnits; change > 0 {
			outputs = append(outputs, answerPays(alice.Address, change))
		}
		return answerTransfer(alice, dated(), []UTXOInput{input}, outputs, feeUnits)
	}
	offer := func(name string, gapSeconds int64, transfers []Transaction, shape func(block *Block, allowedUnits int64)) {
		chain.refuse(name, chain.build(gapSeconds, alice.Address, transfers, shape))
	}

	offer("pays its miner one unit more than is allowed", 45, nil, func(block *Block, allowed int64) {
		block.Transactions[0].Outputs = []UTXOOutput{answerPays(alice.Address, allowed+1)}
	})
	offer("states a difficulty one higher than the rule gives", 45, nil, func(block *Block, allowed int64) { block.Difficulty++ })
	offer("states a difficulty one lower than the rule gives", 45, nil, func(block *Block, allowed int64) { block.Difficulty-- })
	offer("is dated the same second as its parent", 0, nil, nil)
	offer("is dated before its parent", -10, nil, nil)
	{
		block := chain.build(45, alice.Address, nil, nil)
		block.Hash = block.Hash[:63] + answerOtherDigit(block.Hash[63])
		chain.refuse("carries an identifier that is not its own", block)
	}
	{
		block := chain.build(45, alice.Address, nil, nil)
		target := HeartbeatTargetHex(block.Difficulty)
		for nonce := int64(0); ; nonce++ {
			block.Nonce = nonce
			block.Hash = CalculateHash(block)
			if block.Hash > target {
				break
			}
		}
		chain.refuse("does not carry the work its difficulty asks for", block)
	}
	offer("names a parent this node does not hold", 45, nil, func(block *Block, allowed int64) { block.PrevHash = strings.Repeat("0", 64) })
	offer("is version 2", 45, nil, func(block *Block, allowed int64) { block.Version = 2 })
	offer("names an uncle miner", 45, nil, func(block *Block, allowed int64) { block.UncleMiner = alice.Address })
	offer("has no transactions at all", 45, nil, func(block *Block, allowed int64) { block.Transactions = nil })
	offer("has a reward dated a second after the block", 45, nil, func(block *Block, allowed int64) { block.Transactions[0].Timestamp++ })
	offer("has a reward named for another height", 45, nil, func(block *Block, allowed int64) {
		block.Transactions[0].ID = rewardTransactionID(block.Index+1, "answer key")
	})
	offer("has a reward that pays one address twice", 45, nil, func(block *Block, allowed int64) {
		block.Transactions[0].Outputs = []UTXOOutput{answerPays(alice.Address, allowed/2), answerPays(alice.Address, allowed/2)}
	})
	offer("has a reward output under the smallest coin allowed", 45, nil, func(block *Block, allowed int64) {
		block.Transactions[0].Outputs = []UTXOOutput{answerPays(alice.Address, allowed-9999), answerPays(bob.Address, 9999)}
	})
	offer("has a reward that spends a coin", 45, nil, func(block *Block, allowed int64) {
		block.Transactions[0].Inputs = []UTXOInput{spendable}
	})
	offer("has a transfer where its reward should be", 45, nil, func(block *Block, allowed int64) {
		block.Transactions = []Transaction{payBob(spendable, cvnUnits, 0)}
	})
	offer("has two rewards", 45, nil, func(block *Block, allowed int64) {
		second := block.Transactions[0]
		second.ID = rewardTransactionID(block.Index, "another miner")
		block.Transactions = append(block.Transactions, second)
	})
	offer("spends one coin in two transfers", 45, []Transaction{payBob(spendable, cvnUnits, 0), payBob(spendable, 2*cvnUnits, 0)}, nil)
	offer("holds the same transfer twice", 45, []Transaction{payBob(spendable, cvnUnits, 0), payBob(spendable, cvnUnits, 0)}, nil)
	offer("spends a coin that does not exist", 45,
		[]Transaction{payBob(UTXOInput{SourceTxID: rewardOf(44), Index: 1, AmountUnits: cvnUnits}, cvnUnits, 0)}, nil)
	offer("spends a coin that was spent in an earlier block", 45,
		[]Transaction{payBob(UTXOInput{SourceTxID: rewardOf(1), Index: 0, AmountUnits: 50 * cvnUnits}, cvnUnits, 0)}, nil)
	{
		first := payBob(spendable, cvnUnits, 0)
		second := answerTransfer(bob, dated(), []UTXOInput{{SourceTxID: first.ID, Index: 0, AmountUnits: cvnUnits}}, []UTXOOutput{answerPays(carol.Address, cvnUnits)}, 0)
		offer("spends a coin made earlier in the same block", 45, []Transaction{first, second}, nil)
	}
	offer("spends another owner's coin", 45,
		[]Transaction{answerTransfer(bob, dated(), []UTXOInput{spendable}, []UTXOOutput{answerPays(bob.Address, spendable.AmountUnits)}, 0)}, nil)
	{
		stated := spendable
		stated.AmountUnits--
		offer("has a transfer that states one unit less than its coin holds", 45, []Transaction{payBob(stated, cvnUnits, 0)}, nil)
		stated.AmountUnits += 2
		offer("has a transfer that states one unit more than its coin holds", 45, []Transaction{payBob(stated, cvnUnits, 0)}, nil)
	}
	offer("has a transfer that pays out more than it takes in", 45,
		[]Transaction{answerTransfer(alice, dated(), []UTXOInput{spendable}, []UTXOOutput{answerPays(bob.Address, spendable.AmountUnits+1)}, 0)}, nil)
	offer("has a transfer that states a smaller fee than it leaves", 45,
		[]Transaction{answerTransfer(alice, dated(), []UTXOInput{spendable}, []UTXOOutput{answerPays(bob.Address, spendable.AmountUnits-5000)}, 4999)}, nil)
	offer("has a transfer that states a larger fee than it leaves", 45,
		[]Transaction{answerTransfer(alice, dated(), []UTXOInput{spendable}, []UTXOOutput{answerPays(bob.Address, spendable.AmountUnits-5000)}, 5001)}, nil)
	offer("has a transfer changed after it was signed", 45, []Transaction{payBob(spendable, cvnUnits, 0)}, func(block *Block, allowed int64) {
		changed := block.Transactions[1]
		changed.Outputs = append([]UTXOOutput(nil), changed.Outputs...)
		changed.Outputs[0].Amount = UnitsAmount(cvnUnits + 1)
		block.Transactions[1] = changed
	})
	offer("has a miner that claims the fee of a transfer twice over", 45, []Transaction{payBob(other, cvnUnits, 70000)}, func(block *Block, allowed int64) {
		block.Transactions[0].Outputs = []UTXOOutput{answerPays(alice.Address, allowed+70000)}
	})

	// The chain goes on.
	chain.add("a transfer of two coins and a fee, after the refused blocks", 45, alice.Address,
		[]Transaction{answerTransfer(alice, dated(), []UTXOInput{spendable, other}, []UTXOOutput{answerPays(carol.Address, spendable.AmountUnits+other.AmountUnits-70000)}, 70000)}, nil)
	chain.until(59, alice.Address)

	// Block 60: a coin that a sweep set aside whole is taken back before its
	// second date. Its amount is nought, and what was set aside is all of it.
	wholeAside := answerCoinInput(pay.ID, 3)
	chain.add("a small coin that a sweep set aside whole is taken back by its owner", 45, alice.Address,
		[]Transaction{answerTransfer(carol, dated(), []UTXOInput{wholeAside}, []UTXOOutput{answerPays(carol.Address, wholeAside.AmountUnits)}, 0)}, nil)
	chain.until(64, alice.Address)
	three := []UTXOInput{answerCoinInput(rewardOf(61), 0), answerCoinInput(rewardOf(62), 0), answerCoinInput(rewardOf(63), 0)}
	threeUnits := three[0].AmountUnits + three[1].AmountUnits + three[2].AmountUnits
	chain.add("three coins spent in one transfer", 45, bob.Address,
		[]Transaction{answerTransfer(alice, dated(), three,
			[]UTXOOutput{answerPays(bob.Address, 30*cvnUnits), answerPays(alice.Address, threeUnits-30*cvnUnits-250000)}, 250000)}, nil)
	chain.until(90, alice.Address)
	chain.add("the first block with no new reward: its miner has the vault's payout", 45, alice.Address, nil, nil)
	chain.until(94, alice.Address)
	twiceSwept := answerCoinInput(whole.ID, 0)
	chain.add("a coin swept twice is spent, with a fee, when there is no new reward", 45, carol.Address,
		[]Transaction{answerTransfer(bob, dated(), []UTXOInput{twiceSwept}, []UTXOOutput{answerPays(alice.Address, twiceSwept.AmountUnits-500000)}, 500000)}, nil)
	chain.until(100, alice.Address)

	type settings struct {
		Name               string          `json:"name"`
		GenesisTimestamp   int64           `json:"genesis_timestamp"`
		GenesisStatement   string          `json:"genesis_statement"`
		MaxBlockBytes      int             `json:"max_block_bytes"`
		ProofOfWork        string          `json:"proof_of_work"`
		MinDifficulty      int64           `json:"min_difficulty"`
		InitialDifficulty  int64           `json:"initial_difficulty"`
		ReliefNotInherited bool            `json:"relief_not_inherited"`
		ExponentialSteps   bool            `json:"exponential_steps"`
		Economics          answerEconomics `json:"economics"`
	}
	writeAnswerFile(t, "small_chain.json",
		"A chain of one hundred blocks on a small economy, and blocks that must be refused. Every block was judged sound by the node (judgeBlock) and stored, and is followed by everything the rules keep as it then stood: the vault, every address's balance, the coins the block made, changed or took away, and the difficulty the next block would need at several dates. The refused blocks were each offered on top of block 45 and are in no chain. This chain is mined with plain SHA-256 where a real network uses RandomX: a block's identifier itself must be at or below the target. One rule is not tried here because it reads the clock: a block may not be dated more than 120 seconds ahead of the node's own time.",
		struct {
			Settings     settings             `json:"settings"`
			Keys         []answerKey          `json:"keys"`
			Genesis      Block                `json:"genesis"`
			AfterGenesis answerState          `json:"after_genesis"`
			Blocks       []answerChainBlock   `json:"blocks"`
			Refused      []answerRefusedBlock `json:"refused"`
		}{
			settings{Params.Name, Params.GenesisTimestamp, genesisStatement(), Params.MaxBlockBytes, powAlgorithmAt(1), minDifficultyAt(1),
				launchDifficulty(), Params.ReliefNotInherited, Params.ExponentialSteps, answerEconomicsOf(economics)},
			[]answerKey{alice, bob, carol}, genesis, afterGenesis, chain.blocks, chain.refused,
		})
}

// ---------------------------------------------------------------------------
// Replacing blocks
// ---------------------------------------------------------------------------

// answerOffer is a block handed to the node, what the node said of it, and
// whether it was then stored.
type answerOffer struct {
	Block Block `json:"block"`
	// Verdict is what the node says of the block (judgeBlock).
	Verdict string `json:"verdict"`
	// RulesAsked says whether the rules for a block's transactions could be
	// asked about this block: only a block for the place after the newest
	// block, or for the newest block's own place on the same parent, can be
	// held against the coins. TransactionsError is what they said, and is
	// empty when they had no complaint.
	RulesAsked        bool   `json:"rules_asked"`
	TransactionsError string `json:"transactions_error"`
	// ProofAlone is whether the block passes the check made of a block of
	// another branch, with no state to hold it against: its identifier is
	// its own and it carries the work of the difficulty it claims
	// (candidateBlockProofValid).
	ProofAlone bool `json:"proof_alone"`
	// StoreTried says whether the block was handed to the store
	// (SaveBlockToStorageInternal), whatever the verdict was, and Stored
	// whether the store took it. The store checks less than the verdict
	// does: it does not look at a block's date or work out its difficulty.
	StoreTried bool `json:"store_tried"`
	Stored     bool `json:"stored"`
}

// answerRollBack is every block above a height taken off the chain
// (rollbackChainToHeightLocked). Removed names the blocks taken off, oldest
// first.
type answerRollBack struct {
	ToHeight int64    `json:"to_height"`
	Removed  []string `json:"removed"`
}

// answerPutBack is blocks put on the chain in place of whatever stands above
// a height (restoreChainLocked): everything above the height is taken off,
// and the blocks are stored one after another until one is refused.
type answerPutBack struct {
	AncestorHeight int64   `json:"ancestor_height"`
	Blocks         []Block `json:"blocks"`
}

// answerMeasure is another node's branch measured (measureCandidateBranch).
// The blocks in Served are what the other node has. Asked for the blocks
// from a height on, it answers with those in Served at that height or above,
// in the order they are written here, and with no more than BatchSize of
// them at once (nought: all of them).
type answerMeasure struct {
	AncestorHeight int64   `json:"ancestor_height"`
	AncestorHash   string  `json:"ancestor_hash"`
	PeerTipHeight  int64   `json:"peer_tip_height"`
	WorkToBeat     string  `json:"work_to_beat"`
	BatchSize      int     `json:"batch_size"`
	Served         []Block `json:"served"`
	Work           string  `json:"work"`
	Beats          bool    `json:"beats"`
}

// answerEvent is one thing done to the chain, and everything the rules keep
// as it stood afterwards. Exactly one of the four is set.
type answerEvent struct {
	Note     string          `json:"note"`
	Offer    *answerOffer    `json:"offer"`
	RollBack *answerRollBack `json:"roll_back"`
	PutBack  *answerPutBack  `json:"put_back"`
	Measure  *answerMeasure  `json:"measure"`
	After    answerState     `json:"after"`
}

// answerProofHash is one RandomX hash the node may ask for while it goes
// through a script: the key and what is hashed, as hex, and RandomX's 32
// bytes in the order it gives them.
type answerProofHash struct {
	Key   string `json:"key"`
	Input string `json:"input"`
	Hash  string `json:"hash"`
}

// answerChainSettings are the settings a second program needs to stand on
// the same network as the chain that was written down.
type answerChainSettings struct {
	Name               string          `json:"name"`
	GenesisTimestamp   int64           `json:"genesis_timestamp"`
	GenesisStatement   string          `json:"genesis_statement"`
	MaxBlockBytes      int             `json:"max_block_bytes"`
	ProofOfWork        string          `json:"proof_of_work"`
	MinDifficulty      int64           `json:"min_difficulty"`
	InitialDifficulty  int64           `json:"initial_difficulty"`
	ReliefNotInherited bool            `json:"relief_not_inherited"`
	ExponentialSteps   bool            `json:"exponential_steps"`
	KeyEpochBlocks     int64           `json:"key_epoch_blocks"`
	KeyLagBlocks       int64           `json:"key_lag_blocks"`
	Economics          answerEconomics `json:"economics"`
}

func answerChainSettingsNow() answerChainSettings {
	return answerChainSettings{Params.Name, Params.GenesisTimestamp, genesisStatement(), Params.MaxBlockBytes, powAlgorithmAt(1), minDifficultyAt(1),
		launchDifficulty(), Params.ReliefNotInherited, Params.ExponentialSteps, Params.KeyEpochBlocks, Params.KeyLagBlocks, answerEconomicsOf(*Params.Economics)}
}

// answerScript is a run of things done to a chain, each written down with
// the state it left.
type answerScript struct {
	t      *testing.T
	chain  *answerChain
	events []answerEvent
	// mine finds a nonce for a block.
	mine func(Block) Block
	// hashes holds every RandomX hash the node may work out on the way, on a
	// chain mined with RandomX. It is nil on a chain mined with SHA-256.
	hashes map[string]answerProofHash
}

func newAnswerScript(t *testing.T, randomX bool) *answerScript {
	s := &answerScript{t: t, chain: &answerChain{t: t, coins: make(map[string]answerCoin)}, mine: answerMined}
	if randomX {
		s.hashes = make(map[string]answerProofHash)
		s.mine = answerMinedWithProof
	}
	return s
}

// answerMinedWithProof finds the first nonce, counting up from nought, that
// gives the block the proof of work its height asks for. The chain must hold
// the block that is the RandomX key at that height.
func answerMinedWithProof(block Block) Block {
	digest := BlockTransactionsDigest(block.Index, block.Transactions)
	for nonce := int64(0); ; nonce++ {
		block.Nonce = nonce
		block.Hash = CalculateHashWithTxDigest(block, digest)
		if BlockProofValid(block, block.Difficulty) {
			return block
		}
	}
}

// answerVaultAfter is the vault as it stood after a block the chain holds.
func answerVaultAfter(t *testing.T, block Block) int64 {
	t.Helper()
	var units int64
	err := GlobalBoltEngine.View(func(dbTx *bbolt.Tx) error {
		var err error
		units, err = readVaultUnits(dbTx, block.Index, block.Hash)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return units
}

// noteProof writes down the RandomX hash of a block's mining blob under the
// key that is the identifier of `keyBlockHash`, if there is such a hash.
func (s *answerScript) noteProof(block Block, keyBlockHash string) {
	if s.hashes == nil || block.Nonce < 0 || block.Nonce >= powNonceLimit {
		return
	}
	key, err := hex.DecodeString(keyBlockHash)
	if err != nil || len(key) == 0 {
		return
	}
	blob, ok := powBlob(powCommitment(block), uint32(block.Nonce))
	if !ok {
		return
	}
	value, ok := randomXVerify(key, blob)
	if !ok {
		s.t.Fatalf("no RandomX engine could be made (each needs about 256 MB of memory)")
	}
	raw, _ := hex.DecodeString(value)
	for i, j := 0, len(raw)-1; i < j; i, j = i+1, j-1 {
		raw[i], raw[j] = raw[j], raw[i]
	}
	entry := answerProofHash{hex.EncodeToString(key), hex.EncodeToString(blob), hex.EncodeToString(raw)}
	s.hashes[entry.Key+"|"+entry.Input] = entry
}

// proofHashes are the RandomX hashes written down, in a fixed order.
func (s *answerScript) proofHashes() []answerProofHash {
	list := make([]answerProofHash, 0, len(s.hashes))
	for _, entry := range s.hashes {
		list = append(list, entry)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Key != list[j].Key {
			return list[i].Key < list[j].Key
		}
		return list[i].Input < list[j].Input
	})
	return list
}

// blockOn makes a block on a block the chain holds, without storing it.
// With no `shape` it is the block an honest miner working alone would make.
func (s *answerScript) blockOn(parent Block, gapSeconds int64, miner string, transfers []Transaction, shape func(block *Block, allowedUnits int64)) Block {
	height, timestamp := parent.Index+1, parent.Timestamp+gapSeconds
	var feeUnits int64
	for _, tx := range transfers {
		feeUnits += tx.FreeWillOffering.Units()
	}
	allowed := accountForBlock(height, feeUnits, answerVaultAfter(s.t, parent)).MinerAllowanceUnits()
	claimed := allowed
	if claimed < minimumOutputUnits() {
		claimed = 0
	}
	block := Block{
		Version: 1, Index: height, Timestamp: timestamp, PrevHash: parent.Hash,
		Difficulty:   CalculateNextDifficulty(parent, timestamp),
		Transactions: append([]Transaction{answerReward(height, timestamp, miner, claimed)}, transfers...),
		UncleHash:    emptyUncleHash, UncleMiner: emptyUncleMiner,
	}
	if shape != nil {
		shape(&block, allowed)
	}
	return s.mine(block)
}

// rulesSay asks the rules for a block's transactions about a block, where
// the coins it must be held against are known.
func (s *answerScript) rulesSay(block Block) (asked bool, complaint string) {
	tip := GetLatestBlockInternal()
	err := GlobalBoltEngine.View(func(dbTx *bbolt.Tx) error {
		bUTXO := dbTx.Bucket(utxoBucket)
		var lookup utxoLookup
		switch {
		case block.Index == tip.Index+1 && block.PrevHash == tip.Hash:
			lookup = bucketLookup(bUTXO)
		case block.Index >= 1 && block.Index == tip.Index && block.PrevHash == tip.PrevHash:
			undone, err := lookupWithBlockUndone(dbTx, bUTXO, tip)
			if err != nil {
				return err
			}
			lookup = undone
		default:
			return nil
		}
		vaultBefore, err := readVaultUnits(dbTx, block.Index-1, block.PrevHash)
		if err != nil {
			return err
		}
		_, _, ruleErr := ValidateBlockTransactions(block, lookup, vaultBefore)
		asked, complaint = true, answerError(ruleErr)
		return nil
	})
	if err != nil {
		s.t.Fatal(err)
	}
	return asked, complaint
}

// offer hands a block to the node and writes down what came of it. The
// script says what it expects, so that a case which no longer tries what it
// was written to try stops the run.
func (s *answerScript) offer(note string, block Block, store bool, wantVerdict string, wantStored bool) {
	s.t.Helper()
	s.noteProof(block, GetBlockByHeightFromDB(powKeyHeight(block.Index)).Hash)
	entry := &answerOffer{Block: block, Verdict: answerVerdictName(judgeBlock(block)), StoreTried: store}
	entry.RulesAsked, entry.TransactionsError = s.rulesSay(block)
	entry.ProofAlone = candidateBlockProofValid(block)
	if store {
		entry.Stored = SaveBlockToStorageInternal(block)
	}
	if entry.Verdict != wantVerdict || entry.Stored != wantStored {
		s.t.Fatalf("%s: block #%d was judged %s and stored=%v; the script expects %s and stored=%v (the rules said: %q)",
			note, block.Index, entry.Verdict, entry.Stored, wantVerdict, wantStored, entry.TransactionsError)
	}
	s.events = append(s.events, answerEvent{Note: note, Offer: entry, After: s.chain.state()})
}

// add makes the next block, has the node judge it, and stores it.
func (s *answerScript) add(note string, gapSeconds int64, miner string, transfers []Transaction, shape func(block *Block, allowedUnits int64)) Block {
	s.t.Helper()
	block := s.blockOn(GetLatestBlockInternal(), gapSeconds, miner, transfers, shape)
	s.offer(note, block, true, "sound", true)
	return block
}

// until adds plain blocks, 45 seconds apart, until the chain is `height` high.
func (s *answerScript) until(height int64, miner string) {
	s.t.Helper()
	for GetLatestBlockInternal().Index < height {
		s.add("a plain block", 45, miner, nil, nil)
	}
	if at := GetLatestBlockInternal().Index; at != height {
		s.t.Fatalf("the chain is %d blocks high where the script expects %d", at, height)
	}
}

// rollBack takes every block above a height off the chain.
func (s *answerScript) rollBack(note string, toHeight int64) []Block {
	StateMutex.Lock()
	removed := rollbackChainToHeightLocked(toHeight)
	StateMutex.Unlock()
	// The transfers of the removed blocks go back to waiting, in the
	// background. Nothing written down here reads the waiting transfers; the
	// script only waits, so that it does everything in one order every time.
	backgroundWork.Wait()
	entry := &answerRollBack{ToHeight: toHeight, Removed: []string{}}
	for _, block := range removed {
		entry.Removed = append(entry.Removed, block.Hash)
	}
	s.events = append(s.events, answerEvent{Note: note, RollBack: entry, After: s.chain.state()})
	return removed
}

// putBack takes off whatever stands above a height and stores these blocks
// in its place, as far as they are accepted.
func (s *answerScript) putBack(note string, ancestorHeight int64, blocks []Block) {
	StateMutex.Lock()
	restoreChainLocked(ancestorHeight, blocks)
	StateMutex.Unlock()
	backgroundWork.Wait()
	entry := &answerPutBack{AncestorHeight: ancestorHeight, Blocks: append([]Block{}, blocks...)}
	s.events = append(s.events, answerEvent{Note: note, PutBack: entry, After: s.chain.state()})
}

// measure has the node measure a branch another node serves.
func (s *answerScript) measure(note string, ancestorHeight int64, ancestorHash string, peerTipHeight int64, toBeat *big.Int, batchSize int, served []Block) (*big.Int, bool) {
	fetch := func(start int64) []Block {
		var batch []Block
		for _, block := range served {
			if block.Index >= start && (batchSize == 0 || len(batch) < batchSize) {
				batch = append(batch, block)
			}
		}
		return batch
	}
	if s.hashes != nil {
		// A block's key block is either one the node holds or one of the
		// branch. The hash under each is written down, so that the second
		// program has an answer whichever it takes, and is held to taking
		// the one this program took by the work that comes out.
		servedAt := make(map[int64]string)
		for _, block := range served {
			if _, had := servedAt[block.Index]; !had {
				servedAt[block.Index] = block.Hash
			}
		}
		for _, block := range served {
			keyHeight := powKeyHeight(block.Index)
			s.noteProof(block, GetBlockByHeightFromDB(keyHeight).Hash)
			s.noteProof(block, servedAt[keyHeight])
		}
	}
	work, beats := measureCandidateBranch(fetch, ancestorHeight, ancestorHash, peerTipHeight, toBeat)
	entry := &answerMeasure{ancestorHeight, ancestorHash, peerTipHeight, toBeat.String(), batchSize, append([]Block{}, served...), work.String(), beats}
	s.events = append(s.events, answerEvent{Note: note, Measure: entry, After: s.chain.state()})
	return work, beats
}

// writeReplacedChainAnswers writes a chain on which blocks are replaced: a
// second block for the newest block's place, blocks taken off and put back,
// and another branch measured. The sweep comes every six blocks here, so
// that nearly every block taken off has a sweep to undo.
func writeReplacedChainAnswers(t *testing.T) {
	if GlobalBoltEngine != nil {
		GlobalBoltEngine.Close()
		GlobalBoltEngine = nil
	}
	economics := GenesisEconomics{
		BlockSeconds: 45, EpochBlocks: 30, EmissionEpochs: 3, InitialRewardUnits: 50 * UnitsPerCVN,
		SweepIntervalBlocks: 6, SweepDivisor: 5, VaultPayoutBlocks: 50, MinOutputUnits: 10000, ReorgLimitBlocks: 100,
	}
	startTestChain(t, "devnet", func() {
		Params.Economics = &economics
		Params.PowSchedule = []PowEra{{FromHeight: 1, Algorithm: PowSHA256, MinDifficulty: 16}}
		Params.HeartbeatInitialDifficulty = 4096
	})
	alice, bob, carol, dave, erin := answerKeyFor("alice"), answerKeyFor("bob"), answerKeyFor("carol"), answerKeyFor("dave"), answerKeyFor("erin")
	s := newAnswerScript(t, false)
	genesis := GetLatestBlockInternal()
	afterGenesis := s.chain.state()

	const cvnUnits = UnitsPerCVN
	tip := GetLatestBlockInternal
	rewardOf := func(height int64) string { return rewardTransactionID(height, "answer key") }
	// named gives a block's reward a name of its own. Blocks made without it
	// all name their reward alike at one height, as two miners running the
	// same software with the same settings would.
	named := func(name string) func(*Block, int64) {
		return func(block *Block, _ int64) { block.Transactions[0].ID = rewardTransactionID(block.Index, name) }
	}
	// rival makes blocks for one place, each with another name for its
	// reward, until one comes up that wins (or loses) against `against` when
	// both have done the same work: the lower identifier wins. Which block
	// wins is then no matter of luck in what follows.
	rival := func(against Block, wins bool, build func(shape func(*Block, int64)) Block) Block {
		t.Helper()
		for try := 0; try < 200; try++ {
			candidate := build(named(fmt.Sprintf("rival %d", try)))
			if candidate.Difficulty != against.Difficulty {
				t.Fatalf("the two blocks for the place of block #%d were meant to have the same difficulty", against.Index)
			}
			if siblingWins(candidate, against) == wins {
				return candidate
			}
		}
		t.Fatal("no block came up with the identifier the script needs")
		return Block{}
	}
	coinIsThere := func(txID string, index int) bool {
		for _, coin := range answerCoinsNow(t) {
			if coin.Key == utxoKey(txID, index) {
				return true
			}
		}
		return false
	}
	digestNow := func() string { return answerCoinSetDigest(answerCoinsNow(t)) }

	s.add("the first block after the genesis block", 45, alice.Address, nil, nil)
	s.until(3, alice.Address)

	// Three blocks for the place of block 4, with the same work.
	parent := tip()
	three := []Block{s.blockOn(parent, 45, bob.Address, nil, nil), s.blockOn(parent, 45, carol.Address, nil, nil), s.blockOn(parent, 45, dave.Address, nil, nil)}
	sort.Slice(three, func(i, j int) bool { return siblingWins(three[i], three[j]) })
	best, middle, worst := three[0], three[1], three[2]
	s.offer("block 4: the middle one of three blocks made for the same place by three miners. All three name their reward alike, so the coin each makes has the same name", middle, true, "sound", true)
	s.offer("the worst of the three: it is sound, and it is not stored, because the block in its place has the lower identifier", worst, true, "sound", false)
	s.offer("the best of the three takes the place of the block stored first, and that block's coin is gone", best, true, "sound", true)
	s.offer("the block that was replaced is offered again: sound, and not stored", middle, true, "sound", false)
	s.offer("the newest block itself is offered again: sound, and not stored a second time", best, true, "sound", false)

	// Block 5: a payment with a fee, change, and three small coins.
	pay := answerTransfer(alice, tip().Timestamp, []UTXOInput{answerCoinInput(rewardOf(1), 0)}, []UTXOOutput{
		answerPays(bob.Address, 20*cvnUnits), answerPays(bob.Address, 10000), answerPays(carol.Address, 12499), answerPays(carol.Address, 12498),
		answerPays(alice.Address, 30*cvnUnits-10000-12499-12498-100000),
	}, 100000)
	s.add("block 5: a payment with a fee, change and three small coins", 45, alice.Address, []Transaction{pay}, nil)

	// The place of block 6: transfers that spend the same coin.
	parent = tip()
	split := answerTransfer(bob, parent.Timestamp, []UTXOInput{answerCoinInput(pay.ID, 0)}, []UTXOOutput{
		answerPays(alice.Address, 5*cvnUnits), answerPays(carol.Address, 5*cvnUnits), answerPays(bob.Address, 10*cvnUnits-10000),
	}, 10000)
	otherWay := answerTransfer(bob, parent.Timestamp, []UTXOInput{answerCoinInput(pay.ID, 0)}, []UTXOOutput{answerPays(dave.Address, 20*cvnUnits-20000)}, 20000)
	onward := answerTransfer(alice, parent.Timestamp, []UTXOInput{{SourceTxID: split.ID, Index: 0, AmountUnits: 5 * cvnUnits}}, []UTXOOutput{answerPays(alice.Address, 5*cvnUnits)}, 0)
	first := s.blockOn(parent, 45, carol.Address, []Transaction{split}, nil)
	spendsItsCoin := rival(first, true, func(shape func(*Block, int64)) Block {
		return s.blockOn(parent, 45, dave.Address, []Transaction{onward}, shape)
	})
	sameTransfer := rival(first, false, func(shape func(*Block, int64)) Block {
		return s.blockOn(parent, 45, dave.Address, []Transaction{split}, shape)
	})
	winner := rival(first, true, func(shape func(*Block, int64)) Block {
		return s.blockOn(parent, 45, dave.Address, []Transaction{otherWay}, shape)
	})
	s.offer("block 6, with a transfer that spends a coin of block 5", first, true, "sound", true)
	s.offer("a block for the place of block 6 that spends a coin block 6 made: before block 6 there is no such coin. Its identifier is the lower, so the store takes block 6 off before it finds this out, and must leave everything as it was", spendsItsCoin, true, "breaks_a_rule", false)
	s.offer("a block for the place of block 6 that carries the same transfer: sound, but its identifier is the higher", sameTransfer, true, "sound", false)
	s.offer("a block for the place of block 6 whose transfer spends the same coin another way: it takes the place, and the coins the first transfer made are gone", winner, true, "sound", true)
	s.offer("block 6 as it first was is offered again: sound, and not stored", first, true, "sound", false)

	s.add("block 7 claims 30 of the 50 it may, and the rest goes to the vault. No coin is due for the sweep yet: the coin of block 1 was spent", 45, alice.Address, nil, func(block *Block, _ int64) {
		block.Transactions[0].Outputs = []UTXOOutput{answerPays(alice.Address, 30*cvnUnits)}
	})

	// The place of block 8: the coin its sweep changes is spent by the rival.
	parent = tip()
	early := answerTransfer(alice, parent.Timestamp, []UTXOInput{answerCoinInput(rewardOf(2), 0)}, []UTXOOutput{answerPays(bob.Address, 50*cvnUnits-30000)}, 30000)
	first = s.blockOn(parent, 45, alice.Address, nil, nil)
	winner = rival(first, true, func(shape func(*Block, int64)) Block {
		return s.blockOn(parent, 45, bob.Address, []Transaction{early}, shape)
	})
	s.offer("block 8: its sweep sets aside a fifth of the coin of block 2", first, true, "sound", true)
	s.offer("a block for the place of block 8 that spends the coin block 8 swept, as it stood before that sweep: it takes the place, and the sweep is undone", winner, true, "sound", true)

	s.add("block 9, mined by another address", 45, bob.Address, nil, nil)
	s.until(12, alice.Address)
	wholeAside := answerCoinInput(pay.ID, 2)
	if wholeAside.AmountUnits != 12499 {
		t.Fatalf("the small coin was meant to be set aside whole by block 11 and still be there; it gives %d units", wholeAside.AmountUnits)
	}
	wholeBack := answerTransfer(carol, tip().Timestamp, []UTXOInput{wholeAside}, []UTXOOutput{answerPays(carol.Address, wholeAside.AmountUnits)}, 0)
	s.add("block 13: a small coin that the sweep of block 11 set aside whole is taken back by its owner", 45, alice.Address, []Transaction{wholeBack}, nil)
	// Blocks 14 and 15 each touch a coin that block 13 touched. When blocks
	// 13 to 17 are taken off together further down, these coins come out
	// right only if the newest block is undone first.
	passedOn := answerCoinInput(wholeBack.ID, 0)
	s.add("block 14: the coin block 13 made is spent at once", 45, alice.Address,
		[]Transaction{answerTransfer(carol, tip().Timestamp, []UTXOInput{passedOn}, []UTXOOutput{answerPays(dave.Address, passedOn.AmountUnits)}, 0)}, nil)
	sweptThenSpent := answerCoinInput(rewardOf(7), 0)
	if sweptThenSpent.AmountUnits != 30*cvnUnits {
		t.Fatalf("the coin of block 7 was meant to give 30 CVN with its fifth; it gives %d units", sweptThenSpent.AmountUnits)
	}
	s.add("block 15: a coin that the sweep of block 13 changed is spent, with the fifth that sweep set aside on it", 45, alice.Address,
		[]Transaction{answerTransfer(alice, tip().Timestamp, []UTXOInput{sweptThenSpent}, []UTXOOutput{answerPays(bob.Address, sweptThenSpent.AmountUnits-40000)}, 40000)}, nil)
	s.until(16, alice.Address)

	// The place of block 17: its sweep takes two small coins off the coins,
	// and the rival spends one of them.
	parent = tip()
	lastChance := answerCoinInput(pay.ID, 1)
	takenBack := answerTransfer(bob, parent.Timestamp, []UTXOInput{lastChance}, []UTXOOutput{answerPays(bob.Address, lastChance.AmountUnits)}, 0)
	first = s.blockOn(parent, 45, alice.Address, nil, nil)
	winner = rival(first, true, func(shape func(*Block, int64)) Block {
		return s.blockOn(parent, 45, carol.Address, []Transaction{takenBack}, shape)
	})
	s.offer("block 17: its sweep takes two small coins, set aside whole at block 11 and not taken back, off the coins and into the vault", first, true, "sound", true)
	if coinIsThere(pay.ID, 1) || coinIsThere(pay.ID, 3) {
		t.Fatal("the sweep of block 17 was meant to take the two small coins off the coins")
	}
	s.offer("a block for the place of block 17 in which the owner of one of those coins takes it back: the coin the sweep took is there again for it to spend", winner, true, "sound", true)
	s.offer("block 17 as it first was is offered again: sound, and not stored", first, true, "sound", false)

	// Blocks taken off and put back.
	atSeventeen, tipAtSeventeen := digestNow(), tip().Hash
	ours := s.rollBack("blocks 13 to 17 are taken off: every sweep and every transfer in them is undone, newest first", 12)
	if len(ours) != 5 || ours[0].Index != 13 {
		t.Fatalf("five blocks were meant to be taken off, from block 13; %d were", len(ours))
	}
	s.putBack("the same blocks are put back", 12, ours)
	if digestNow() != atSeventeen || tip().Hash != tipAtSeventeen {
		t.Fatal("putting the blocks back did not give back the same chain and the same coins")
	}
	for _, nothing := range []struct {
		note string
		to   int64
	}{
		{"nothing stands above the newest block, so nothing is taken off", 17},
		{"nor above a height the chain has not reached", 30},
		{"asked to go below the first block of all, the node takes nothing off: the first block has no record of a sweep to undo, and a rollback is all or nothing", -1},
	} {
		if removed := s.rollBack(nothing.note, nothing.to); len(removed) != 0 || tip().Hash != tipAtSeventeen {
			t.Fatalf("%s: %d blocks were taken off", nothing.note, len(removed))
		}
	}

	// Another branch from block 14.
	ours = s.rollBack("blocks 15 to 17 are taken off, to try another branch", 14)
	ancestor := tip()
	var theirs []Block
	theirs = append(theirs, s.add("the other branch, block 15", 20, dave.Address, nil, named("the other branch")))
	lastChance = answerCoinInput(pay.ID, 1)
	theirs = append(theirs, s.add("the other branch, block 16: the small coin is taken back here, one block before the sweep would take it", 20, dave.Address,
		[]Transaction{answerTransfer(bob, tip().Timestamp, []UTXOInput{lastChance}, []UTXOOutput{answerPays(erin.Address, lastChance.AmountUnits)}, 0)}, named("the other branch")))
	theirs = append(theirs, s.add("the other branch, block 17", 20, dave.Address, nil, named("the other branch")))
	theirs = append(theirs, s.add("the other branch, block 18", 20, dave.Address, nil, named("the other branch")))
	if removed := s.rollBack("the other branch is taken off again", 14); len(removed) != 4 {
		t.Fatalf("the four blocks of the other branch were meant to be taken off; %d were", len(removed))
	}
	s.putBack("and our blocks are put back", 14, ours)
	if digestNow() != atSeventeen || tip().Hash != tipAtSeventeen {
		t.Fatal("after the other branch was tried and given up, the chain and the coins are not what they were")
	}

	// The other branch, measured while ours is in place.
	oursWork, theirsWork := sumBlockWork(ours), sumBlockWork(theirs)
	peerTip := theirs[len(theirs)-1].Index
	everything := new(big.Int).Lsh(big.NewInt(1), 100)
	measured := func(note string, ancestorHeight int64, ancestorHash string, peerTipHeight int64, toBeat *big.Int, batchSize int, served []Block, wantWork *big.Int, wantBeats bool) {
		t.Helper()
		if work, beats := s.measure(note, ancestorHeight, ancestorHash, peerTipHeight, toBeat, batchSize, served); work.Cmp(wantWork) != 0 || beats != wantBeats {
			t.Fatalf("%s: measured %s, beats=%v; the script expects %s, beats=%v", note, work, beats, wantWork, wantBeats)
		}
	}
	changed := func(at int, change func(block *Block)) []Block {
		copied := append([]Block{}, theirs...)
		change(&copied[at])
		return copied
	}
	nought := big.NewInt(0)
	firstTwo := sumBlockWork(theirs[:2])
	s.measure("the other branch, four blocks, against the work of our three", ancestor.Index, ancestor.Hash, peerTip, oursWork, 0, theirs)
	measured("a branch must hold more work, not as much: against exactly its own work it does not win", ancestor.Index, ancestor.Hash, peerTip, theirsWork, 0, theirs, theirsWork, false)
	measured("against one less than its own work it wins", ancestor.Index, ancestor.Hash, peerTip, new(big.Int).Sub(theirsWork, big.NewInt(1)), 0, theirs, theirsWork, true)
	measured("with nothing to beat, the first block settles it and no more is added", ancestor.Index, ancestor.Hash, peerTip, nought, 0, theirs, BlockWork(theirs[0]), true)
	measured("the other node hands over one block at a time", ancestor.Index, ancestor.Hash, peerTip, everything, 1, theirs, theirsWork, false)
	measured("the other node hands its blocks over newest first", ancestor.Index, ancestor.Hash, peerTip, everything, 0, []Block{theirs[3], theirs[2], theirs[1], theirs[0]}, theirsWork, false)
	measured("the other node says its chain ends two blocks above the shared block: no more than that is counted", ancestor.Index, ancestor.Hash, ancestor.Index+2, everything, 0, theirs, firstTwo, false)
	measured("the other node says its chain ends at the shared block: nothing is asked for", ancestor.Index, ancestor.Hash, ancestor.Index, everything, 0, theirs, nought, false)
	measured("the second block claims a thousand times the difficulty its identifier shows: counting stops before it", ancestor.Index, ancestor.Hash, peerTip, everything, 0,
		changed(1, func(block *Block) { block.Difficulty *= 1000 }), BlockWork(theirs[0]), false)
	measured("the first block is missing, so the branch does not stand on the shared block", ancestor.Index, ancestor.Hash, peerTip, everything, 0, theirs[1:], nought, false)
	measured("the third block's date was changed after it was mined: its identifier is no longer its own", ancestor.Index, ancestor.Hash, peerTip, everything, 0,
		changed(2, func(block *Block) { block.Timestamp++ }), firstTwo, false)
	measured("the third block is missing", ancestor.Index, ancestor.Hash, peerTip, everything, 0, []Block{theirs[0], theirs[1], theirs[3]}, firstTwo, false)
	measured("the shared block is said to be another block than the one the branch stands on", ancestor.Index, ours[0].Hash, peerTip, everything, 0, theirs, nought, false)
	measured("the last two blocks, measured from the second block of the other branch: under SHA-256 nothing is asked of the node's own chain, which holds another block at that height", theirs[1].Index, theirs[1].Hash, peerTip, everything, 0, theirs[2:], sumBlockWork(theirs[2:]), false)
	spaced := s.blockOn(ancestor, 45, erin.Address, nil, func(block *Block, _ int64) { block.PrevHash += " " })
	measured("a block that names its parent with a space after the identifier, and was mined that way: the space is passed over when the branch is measured", ancestor.Index, ancestor.Hash, spaced.Index, everything, 0, []Block{spaced}, BlockWork(spaced), false)
	measured("the first block of all is never taken from another node: a branch offered from below it earns nothing", -1, genesis.PrevHash, peerTip, everything, 0, append([]Block{genesis, GetBlockByHeightFromDB(1)}, theirs...), nought, false)

	// A switch to the other branch that fails part-way.
	ours = s.rollBack("our blocks 15 to 17 are taken off again, to follow the other branch", 14)
	s.offer("the other branch's block 15 is stored", theirs[0], true, "sound", true)
	s.offer("and its block 16", theirs[1], true, "sound", true)
	bad := s.blockOn(tip(), 20, dave.Address, nil, func(block *Block, allowed int64) {
		block.Transactions[0].ID = rewardTransactionID(block.Index, "the other branch")
		block.Transactions[0].Outputs = []UTXOOutput{answerPays(dave.Address, allowed+10*cvnUnits)}
	})
	s.offer("a block 17 for the other branch that pays its miner ten more than it may", bad, true, "breaks_a_rule", false)
	s.putBack("so the other branch is given up, and our blocks are put back", 14, ours)
	if digestNow() != atSeventeen || tip().Hash != tipAtSeventeen {
		t.Fatal("after the failed switch, the chain and the coins are not what they were")
	}
	s.putBack("a run of blocks with a bad one in the middle is put in place of ours: it is kept as far as the bad block, and the good blocks after it are not looked at", 14,
		[]Block{theirs[0], theirs[1], bad, theirs[2], theirs[3]})
	if tip().Hash != theirs[1].Hash {
		t.Fatalf("the run was meant to be kept as far as block 16; the newest block is #%d", tip().Index)
	}
	s.putBack("and ours are put back once more", 14, ours)
	if digestNow() != atSeventeen || tip().Hash != tipAtSeventeen {
		t.Fatal("the chain and the coins are not what they were")
	}

	// Blocks that are for no place the node can judge them in.
	s.offer("a block the chain already holds lower down is offered again: not judged, and not stored", GetBlockByHeightFromDB(10), true, "not_judged", false)
	s.offer("the first block of all is offered: it is the one the node builds itself, so it is sound, and it is never stored again", genesis, true, "sound", false)
	s.offer("a block for the newest block's place that names a parent the node does not hold: not judged. The store takes the newest block off, finds that this one does not attach, and must leave everything as it was",
		s.blockOn(GetBlockByHeightFromDB(16), 45, erin.Address, nil, func(block *Block, _ int64) { block.PrevHash = strings.Repeat("ab", 32) }), true, "not_judged", false)
	following := s.blockOn(tip(), 45, alice.Address, nil, nil)
	twoAbove := Block{
		Version: 1, Index: following.Index + 1, Timestamp: following.Timestamp + 45, PrevHash: following.Hash, Difficulty: following.Difficulty,
		Transactions: []Transaction{answerReward(following.Index+1, following.Timestamp+45, alice.Address, 50*cvnUnits)},
		UncleHash:    emptyUncleHash, UncleMiner: emptyUncleMiner,
	}
	s.offer("a block two above the newest, whose parent the node does not hold: not judged, and not stored", s.mine(twoAbove), true, "not_judged", false)
	s.offer("a block for the place after the newest that names its parent with a space after the identifier: that is not the form of an identifier", s.blockOn(tip(), 45, erin.Address, nil, func(block *Block, _ int64) { block.PrevHash += " " }), true, "breaks_a_rule", false)
	if tip().Hash != tipAtSeventeen || digestNow() != atSeventeen {
		t.Fatal("a block that was not stored changed the chain or the coins")
	}

	// Past the launch window, where a block's date sets its difficulty.
	s.until(22, alice.Address)
	parent = tip()
	first = s.blockOn(parent, 400, alice.Address, nil, nil)
	var onTime Block
	for try := 0; ; try++ {
		if try == 200 {
			t.Fatal("no block came up with the identifier the script needs")
		}
		onTime = s.blockOn(parent, 45, bob.Address, nil, named(fmt.Sprintf("rival %d", try)))
		if onTime.Hash > first.Hash {
			break
		}
	}
	if onTime.Difficulty <= first.Difficulty {
		t.Fatalf("a block dated 45 seconds after its parent was meant to need more work than one dated 400 seconds after: %d and %d", onTime.Difficulty, first.Difficulty)
	}
	s.offer("block 23, dated 400 seconds after its parent, and so mined at a lower difficulty", first, true, "sound", true)
	s.offer("a block for the place of block 23 dated 45 seconds after the parent, at the full difficulty: more work wins, though its identifier is the higher", onTime, true, "sound", true)
	parent = tip()
	first = s.blockOn(parent, 45, alice.Address, nil, nil)
	var slow Block
	for try := 0; ; try++ {
		if try == 200 {
			t.Fatal("no block came up with the identifier the script needs")
		}
		slow = s.blockOn(parent, 400, bob.Address, nil, named(fmt.Sprintf("rival %d", try)))
		if slow.Hash < first.Hash {
			break
		}
	}
	if slow.Difficulty >= first.Difficulty {
		t.Fatalf("a block dated 400 seconds after its parent was meant to need less work than one dated 45 seconds after: %d and %d", slow.Difficulty, first.Difficulty)
	}
	s.offer("block 24, dated 45 seconds after its parent", first, true, "sound", true)
	s.offer("a block for the place of block 24 dated 400 seconds after the parent, and so at a lower difficulty: it has the lower identifier and still loses", slow, true, "sound", false)
	s.add("block 25", 45, alice.Address, nil, nil)
	s.until(26, alice.Address)

	// What the store alone does with a block the node's verdict refuses.
	parent = GetBlockByHeightFromDB(25)
	doubled := s.blockOn(parent, 45, bob.Address, nil, func(block *Block, _ int64) {
		block.Transactions[0].ID = rewardTransactionID(block.Index, "twice the work")
		block.Difficulty *= 2
	})
	s.offer("a block for the place of block 26 that claims twice the difficulty the rule gives, and has done that work. The node's verdict is that it breaks a rule, and a node asks for the verdict first. The store alone does not work out difficulty: handed the block all the same, it takes it, for having more work", doubled, true, "breaks_a_rule", true)
	s.add("the chain goes on from there", 45, alice.Address, nil, nil)
	s.offer("the block that lost the place of block 24 is offered again, three blocks later. It stands on a block the chain holds and spends nothing, and it is for a place below the newest: not judged, and not stored", slow, true, "not_judged", false)
	backgroundWork.Wait()

	type compared struct {
		PeerHeight  int64   `json:"peer_height"`
		PeerWork    *string `json:"peer_work"`
		LocalHeight int64   `json:"local_height"`
		LocalWork   string  `json:"local_work"`
		Better      bool    `json:"better"`
	}
	var comparisons []compared
	eighty := strings.Repeat("9", 80)
	for _, c := range []struct {
		peerHeight  int64
		peerWork    string
		localHeight int64
		localWork   string
	}{
		{8, "900", 9, "700"}, {9, "700", 8, "900"}, {9, "", 8, "900"}, {8, "", 9, "700"}, {0, "900", 8, "700"}, {-3, "900", 8, "700"}, {-3, "", -8, "700"},
		{5, "700", 5, "700"}, {5, "701", 5, "700"}, {5, "", 5, "700"}, {6, "", 5, "700"}, {1, "1", 1000000, "0"},
		{7, eighty, 9, "340282366920938463463374607431768211455"}, {7, "340282366920938463463374607431768211455", 9, "340282366920938463463374607431768211455"},
	} {
		entry := compared{PeerHeight: c.peerHeight, LocalHeight: c.localHeight, LocalWork: c.localWork}
		localWork, _ := new(big.Int).SetString(c.localWork, 10)
		var peerWork *big.Int
		if c.peerWork != "" {
			peerWork, _ = new(big.Int).SetString(c.peerWork, 10)
			work := c.peerWork
			entry.PeerWork = &work
		}
		entry.Better = peerChainIsBetter(c.peerHeight, peerWork, c.localHeight, localWork)
		comparisons = append(comparisons, entry)
	}

	writeAnswerFile(t, "replaced_chain.json",
		"A chain on which blocks are replaced. Each event is one thing done to the chain, followed by everything the rules keep as it then stood. An offer is a block handed to the node: what it said of the block (judgeBlock), what the rules for a block's transactions said where the coins to hold it against are known, and whether the store took it (SaveBlockToStorageInternal). A block for the newest block's own place, on the same parent, is judged against the coins as they stood before the newest block, and takes that place if it has more work, or the same work and the lower identifier. A roll_back takes every block above a height off the chain, newest first (rollbackChainToHeightLocked): the coins a block's sweep changed are put back as they were, the coins the block made are removed, and the coins it spent are put back. A put_back takes off whatever stands above a height and stores other blocks there, as far as they are accepted (restoreChainLocked). A measure adds up the work of a branch another node serves (measureCandidateBranch). The sweep comes every six blocks on this chain. It is mined with plain SHA-256 where a real network uses RandomX. peer_comparison is whether another node's chain is to be preferred, by the work it reports or, when it reports none, by its height (peerChainIsBetter).",
		struct {
			Settings       answerChainSettings `json:"settings"`
			Keys           []answerKey         `json:"keys"`
			Genesis        Block               `json:"genesis"`
			AfterGenesis   answerState         `json:"after_genesis"`
			Events         []answerEvent       `json:"events"`
			PeerComparison []compared          `json:"peer_comparison"`
		}{answerChainSettingsNow(), []answerKey{alice, bob, carol, dave, erin}, genesis, afterGenesis, s.events, comparisons})
}

// writeBranchKeyAnswers writes a short chain mined with RandomX on which
// another branch parts from the node's own below a block whose identifier is
// a RandomX key. The blocks of that branch above the key block were mined
// with the branch's own key block, and must be measured with it.
//
// The key changes every four blocks here and is two blocks behind, so the
// genesis block is the key for blocks 1 to 6, block 4 for blocks 7 to 10,
// and block 8 for blocks 11 to 14.
func writeBranchKeyAnswers(t *testing.T) {
	if GlobalBoltEngine != nil {
		GlobalBoltEngine.Close()
		GlobalBoltEngine = nil
	}
	startTestChain(t, "devnet", func() {
		Params.PowSchedule = []PowEra{{FromHeight: 1, Algorithm: PowRandomX, MinDifficulty: 16}}
		Params.HeartbeatInitialDifficulty = 16
		Params.KeyEpochBlocks = 4
		Params.KeyLagBlocks = 2
	})
	if powKeyHeight(6) != 0 || powKeyHeight(7) != 4 || powKeyHeight(10) != 4 || powKeyHeight(11) != 8 {
		t.Fatal("the key heights are not the ones this script was written for")
	}
	alice, bob := answerKeyFor("alice"), answerKeyFor("bob")
	s := newAnswerScript(t, true)
	genesis := GetLatestBlockInternal()
	afterGenesis := s.chain.state()
	tip := GetLatestBlockInternal

	s.add("the first block after the genesis block", 45, alice.Address, nil, nil)
	s.until(3, alice.Address)
	ancestor := tip()
	for tip().Index < 10 {
		s.add("our branch", 45, alice.Address, nil, nil)
	}
	ours := s.rollBack("our blocks 4 to 10 are taken off", 3)
	var theirs []Block
	for tip().Index < 12 {
		theirs = append(theirs, s.add("the other branch", 40, bob.Address, nil, func(block *Block, _ int64) {
			block.Transactions[0].ID = rewardTransactionID(block.Index, "the other branch")
		}))
	}
	if len(ours) != 7 || len(theirs) != 9 || ours[0].Hash == theirs[0].Hash {
		t.Fatalf("the two branches were not built as the script expects: %d and %d blocks", len(ours), len(theirs))
	}
	s.rollBack("the other branch is taken off", 3)
	s.putBack("and ours is put back", 3, ours)
	if tip().Hash != ours[len(ours)-1].Hash {
		t.Fatal("our branch was not put back")
	}

	oursWork, theirsWork := sumBlockWork(ours), sumBlockWork(theirs)
	everything := new(big.Int).Lsh(big.NewInt(1), 100)
	measured := func(note string, ancestorHeight int64, ancestorHash string, toBeat *big.Int, served []Block, wantWork *big.Int) {
		t.Helper()
		if work, _ := s.measure(note, ancestorHeight, ancestorHash, 12, toBeat, 0, served); work.Cmp(wantWork) != 0 {
			t.Fatalf("%s: measured %s; the script expects %s", note, work, wantWork)
		}
	}
	s.measure("the other branch against the work of ours. It parts from ours below block 4, so its blocks 7 to 10 are checked with its own block 4 as the key, and its blocks 11 and 12 with its own block 8", ancestor.Index, ancestor.Hash, 12, oursWork, 0, theirs)
	measured("the same with far more to beat, so that every block is measured", ancestor.Index, ancestor.Hash, everything, theirs, theirsWork)
	forged := append([]Block{}, theirs...)
	forged[0].Hash = strings.Repeat("ab", 32)
	measured("the first block of the other branch is given another identifier: nothing is counted", ancestor.Index, ancestor.Hash, everything, forged, big.NewInt(0))
	measured("the other branch from block 7 on, offered as standing on its own block 6, while the node holds our block 4. The key for block 7 is a block at or below the one said to be shared, so the node takes its own block 4, which is not the block these were mined with", theirs[2].Index, theirs[2].Hash, everything, theirs[3:], big.NewInt(0))
	s.putBack("blocks 4 to 6 of the other branch are put in place of ours", 3, theirs[:3])
	if tip().Hash != theirs[2].Hash {
		t.Fatal("the first three blocks of the other branch were not put in place")
	}
	measured("now the node holds the other branch's block 4, and the same blocks prove their work", theirs[2].Index, theirs[2].Hash, everything, theirs[3:], sumBlockWork(theirs[3:]))
	s.putBack("the rest of the other branch is stored on top: blocks 7 to 12, each judged by the store with the key block the chain then holds", 6, theirs[3:])
	if tip().Hash != theirs[len(theirs)-1].Hash {
		t.Fatal("the rest of the other branch was not stored")
	}
	backgroundWork.Wait()

	writeAnswerFile(t, "branch_keys.json",
		"A short chain mined with RandomX, on which another branch parts from the node's own below a block whose identifier is a RandomX key. The events are of the kinds explained in replaced_chain.json. On this network the key changes every four blocks and is two blocks behind: the genesis block is the key for blocks 1 to 6, block 4 for blocks 7 to 10, and block 8 for blocks 11 to 14. When a branch is measured, a block whose key block is above the shared block is checked with the branch's own block at that height; a block whose key block is at or below the shared block is checked with the block the node holds there. randomx holds every RandomX hash the node may ask for on the way: for each block of a measured branch, the hash under the key block the node holds and under the key block of the branch, so that a second program has an answer whichever it takes and is held to the right one by the work that comes out. Bytes are written as hex, a hash in the order RandomX gives its bytes.",
		struct {
			Settings     answerChainSettings `json:"settings"`
			Genesis      Block               `json:"genesis"`
			AfterGenesis answerState         `json:"after_genesis"`
			Events       []answerEvent       `json:"events"`
			RandomX      []answerProofHash   `json:"randomx"`
		}{answerChainSettingsNow(), genesis, afterGenesis, s.events, s.proofHashes()})
}
