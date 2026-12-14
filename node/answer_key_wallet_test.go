//go:build answerkey

package node

// THE ANSWER KEY: GIVING, AND CHOOSING WHICH COINS A WALLET MOVES
//
// Like answer_key_test.go, this file is not part of the program and is built
// only when asked for by name. It writes down what these things say and do,
// none of which needs a node, a screen or a file:
//
//   - giving.go: what a sender may type as a gift (ParseGift), what the two
//     gift fields come to (giftFromWhatWasTyped), what the wallet says before
//     a gift is sent (giftInWords), and the transfer with a gift that is built
//     from the coins given (BuildSignedTransferWithGift);
//   - combine.go and renew.go: which coins are sorted into which groups
//     (planCombine, planRenewal), the soonest date among coins
//     (earliestSweepBlock), and how a number of blocks is said to a person
//     (describeBlocksAway);
//   - wallet.go: what a wallet says of its coins' seven-year dates
//     (describeCoinDates).
//
// Each of these reads the settings of the network (the smallest coin, whether
// the network sweeps, and how a coin is divided by a sweep), so every case is
// asked on a named set of settings, a "profile": the settings of devnet, of
// cvn_testnet, and of devnet with one figure changed. The figures of each
// profile are written with its answers.
//
// A transfer is dated by the clock when it is signed, and its signature is
// different each time. So for a transfer that was built the answer holds the
// date it was given, its identifier, its coins in, its outputs and its fee,
// and no signature: another program that builds the same transfer with the
// same date must come to the same identifier. The key is made from a phrase
// that is written in answer_key_test.go and holds nothing.
//
// Coins in plain lists are written out. Long lists are made by a rule that is
// written beside them (walletRule), which the other program makes again.
//
// To write the file:
//
//	CVN_ANSWER_KEY_DIR=FOLDER go test -tags answerkey -run 'TestWriteWalletAnswers$' -count=1 ./node/

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// Settings
// ---------------------------------------------------------------------------

type walletProfile struct {
	Name string `json:"name"`
	// The network whose settings are the start, and the three figures of its
	// economics that a profile may change.
	Base                string `json:"base"`
	MinOutputUnits      int64  `json:"min_output_units"`
	SweepIntervalBlocks int64  `json:"sweep_interval_blocks"`
	SweepDivisor        int64  `json:"sweep_divisor"`
	// What the program reads from them.
	SmallestCoinUnits int64 `json:"smallest_coin_units"`
	Sweeps            bool  `json:"sweeps"`
}

// walletRunOn runs something on the settings a profile names and puts the
// settings back afterwards.
func walletRunOn(t *testing.T, base string, change func(*GenesisEconomics), do func()) {
	t.Helper()
	saved := Params
	defer func() {
		Params = saved
		applyParams()
	}()
	if err := SelectNetwork(base); err != nil {
		t.Fatal(err)
	}
	economics := *Params.Economics
	change(&economics)
	Params.Economics = &economics
	do()
}

func walletProfiles(t *testing.T) []walletProfile {
	t.Helper()
	type definition struct {
		name, base string
		change     func(*GenesisEconomics)
	}
	nothing := func(*GenesisEconomics) {}
	definitions := []definition{
		{"devnet", "devnet", nothing},
		{"cvn_testnet", "cvn_testnet", nothing},
		{"devnet, smallest coin of one unit", "devnet", func(e *GenesisEconomics) { e.MinOutputUnits = 1 }},
		{"devnet, smallest coin of a hundredth of a CVN", "devnet", func(e *GenesisEconomics) { e.MinOutputUnits = 1000000 }},
		{"devnet, no sweep", "devnet", func(e *GenesisEconomics) { e.SweepIntervalBlocks = 0 }},
		{"devnet, a sweep that divides by nought", "devnet", func(e *GenesisEconomics) { e.SweepDivisor = 0 }},
		{"devnet, a sweep of a half", "devnet", func(e *GenesisEconomics) { e.SweepDivisor = 2 }},
	}
	var profiles []walletProfile
	for _, d := range definitions {
		walletRunOn(t, d.base, d.change, func() {
			profiles = append(profiles, walletProfile{
				Name: d.name, Base: d.base,
				MinOutputUnits:      Params.Economics.MinOutputUnits,
				SweepIntervalBlocks: Params.Economics.SweepIntervalBlocks,
				SweepDivisor:        Params.Economics.SweepDivisor,
				SmallestCoinUnits:   minimumOutputUnits(),
				Sweeps:              sweepEnabled(),
			})
		})
	}
	return profiles
}

func walletOnProfile(t *testing.T, p walletProfile, do func()) {
	t.Helper()
	walletRunOn(t, p.Base, func(e *GenesisEconomics) {
		e.MinOutputUnits, e.SweepIntervalBlocks, e.SweepDivisor = p.MinOutputUnits, p.SweepIntervalBlocks, p.SweepDivisor
	}, do)
}

// ---------------------------------------------------------------------------
// Coins
// ---------------------------------------------------------------------------

type walletCoin struct {
	TxID  string `json:"tx_id"`
	Index int    `json:"index"`
	Units int64  `json:"units"`
	// Unusable: the amount was read from a message and is not a usable
	// amount. Its units are nought.
	Unusable bool  `json:"unusable"`
	Held     int64 `json:"held_units"`
	SweepAt  int64 `json:"sweep_at"`
}

func (c walletCoin) coin() SpendableCoin {
	amount := UnitsAmount(c.Units)
	if c.Unusable {
		if err := json.Unmarshal([]byte("-1"), &amount); err != nil {
			panic(err)
		}
	}
	return SpendableCoin{TxID: c.TxID, Index: c.Index, Amount: amount, HeldUnits: c.Held, SweepAt: c.SweepAt}
}

func walletSpendable(coins []walletCoin) []SpendableCoin {
	out := make([]SpendableCoin, 0, len(coins))
	for _, c := range coins {
		out = append(out, c.coin())
	}
	return out
}

func walletName(c SpendableCoin) string { return utxoKey(c.TxID, c.Index) }

func walletNames(groups [][]SpendableCoin) [][]string {
	out := [][]string{}
	for _, group := range groups {
		names := []string{}
		for _, c := range group {
			names = append(names, walletName(c))
		}
		out = append(out, names)
	}
	return out
}

// walletRule makes a long list of coins by a rule that is simple to repeat.
// Coin i (from nought) is:
//
//	tx id    TxPrefix and the number (i*TxMultiplier) % Count, five digits
//	index    i % IndexModulus
//	units    UnitsBase + (i*UnitsStep) % UnitsModulus
//	sweep_at SweepBase + (i*SweepStep) % SweepModulus, when SweepModulus > 0
//	held     HeldUnits, for every HeldEvery'th coin, when HeldEvery > 0
//	unusable every UnusableEvery'th coin (its units are then nought), when > 0
type walletRule struct {
	Count         int64  `json:"count"`
	TxPrefix      string `json:"tx_prefix"`
	TxMultiplier  int64  `json:"tx_multiplier"`
	IndexModulus  int64  `json:"index_modulus"`
	UnitsBase     int64  `json:"units_base"`
	UnitsStep     int64  `json:"units_step"`
	UnitsModulus  int64  `json:"units_modulus"`
	SweepBase     int64  `json:"sweep_base"`
	SweepStep     int64  `json:"sweep_step"`
	SweepModulus  int64  `json:"sweep_modulus"`
	HeldEvery     int64  `json:"held_every"`
	HeldUnits     int64  `json:"held_units"`
	UnusableEvery int64  `json:"unusable_every"`
}

func (r walletRule) coins() []walletCoin {
	var out []walletCoin
	for i := int64(0); i < r.Count; i++ {
		c := walletCoin{
			TxID:  fmt.Sprintf("%s%05d", r.TxPrefix, (i*r.TxMultiplier)%r.Count),
			Index: int(i % r.IndexModulus),
			Units: r.UnitsBase + (i*r.UnitsStep)%r.UnitsModulus,
		}
		if r.SweepModulus > 0 {
			c.SweepAt = r.SweepBase + (i*r.SweepStep)%r.SweepModulus
		}
		if r.HeldEvery > 0 && i%r.HeldEvery == 0 {
			c.Held = r.HeldUnits
		}
		if r.UnusableEvery > 0 && i%r.UnusableEvery == 0 {
			c.Units, c.Unusable = 0, true
		}
		out = append(out, c)
	}
	return out
}

// walletBulk is a number of coins of one amount, made for a transfer: coin i
// is BULK_ and i in five digits, index nought.
type walletBulk struct {
	Count int64 `json:"count"`
	Units int64 `json:"units"`
}

func (b *walletBulk) coins() []walletCoin {
	var out []walletCoin
	if b == nil {
		return out
	}
	for i := int64(0); i < b.Count; i++ {
		out = append(out, walletCoin{TxID: fmt.Sprintf("BULK_%05d", i), Units: b.Units})
	}
	return out
}

// ---------------------------------------------------------------------------
// What is written
// ---------------------------------------------------------------------------

type walletConstants struct {
	CombineMaxTransfers int64 `json:"combine_max_transfers"`
	RenewHorizonBlocks  int64 `json:"renew_horizon_blocks"`
	RenewUrgentBlocks   int64 `json:"renew_urgent_blocks"`
	GiftShareSteps      int64 `json:"gift_share_steps"`
	TxMaxInputs         int64 `json:"tx_max_inputs"`
	MaxAmountUnits      int64 `json:"max_amount_units"`
}

type walletGiftAnswer struct {
	Profile     string `json:"profile"`
	Text        string `json:"text"`
	AmountUnits int64  `json:"amount_units"`
	GiftUnits   int64  `json:"gift_units"`
	Error       string `json:"error"`
}

type walletTypedAnswer struct {
	Profile     string `json:"profile"`
	GiftTo      string `json:"gift_to"`
	GiftText    string `json:"gift_text"`
	Recipient   string `json:"recipient"`
	AmountUnits int64  `json:"amount_units"`
	To          string `json:"to"`
	Units       int64  `json:"units"`
	Error       string `json:"error"`
}

type walletWordsAnswer struct {
	Profile     string `json:"profile"`
	AmountUnits int64  `json:"amount_units"`
	GiftUnits   int64  `json:"gift_units"`
	FeeUnits    int64  `json:"fee_units"`
	GiftTo      string `json:"gift_to"`
	Text        string `json:"text"`
}

type walletInputAnswer struct {
	Source string `json:"source_tx_id"`
	Index  int    `json:"index"`
	Units  int64  `json:"amount_units"`
}

type walletOutputAnswer struct {
	Recipient string `json:"recipient"`
	Units     int64  `json:"units"`
}

type walletTransferAnswer struct {
	Profile     string       `json:"profile"`
	Note        string       `json:"note"`
	PublicKey   string       `json:"public_key"`
	Recipient   string       `json:"recipient"`
	AmountUnits int64        `json:"amount_units"`
	GiftTo      string       `json:"gift_to"`
	GiftUnits   int64        `json:"gift_units"`
	FeeUnits    int64        `json:"fee_units"`
	Coins       []walletCoin `json:"coins"`
	Bulk        *walletBulk  `json:"bulk"`
	Error       string       `json:"error"`
	// Of a transfer that was built.
	Timestamp int64                `json:"timestamp"`
	ID        string               `json:"id"`
	Inputs    []walletInputAnswer  `json:"inputs"`
	Outputs   []walletOutputAnswer `json:"outputs"`
	Fee       int64                `json:"fee_units_in_transfer"`
}

type walletCombineAnswer struct {
	Note   string       `json:"note"`
	Coins  []walletCoin `json:"coins"`
	Rule   *walletRule  `json:"rule"`
	Groups [][]string   `json:"groups"`
}

type walletRenewalAnswer struct {
	Note          string       `json:"note"`
	Coins         []walletCoin `json:"coins"`
	Rule          *walletRule  `json:"rule"`
	TipHeight     int64        `json:"tip_height"`
	HorizonBlocks int64        `json:"horizon_blocks"`
	Groups        [][]string   `json:"groups"`
}

type walletEarliestAnswer struct {
	Note     string       `json:"note"`
	Coins    []walletCoin `json:"coins"`
	Earliest int64        `json:"earliest"`
}

type walletAwayAnswer struct {
	Blocks int64  `json:"blocks"`
	Text   string `json:"text"`
}

type walletDatesAnswer struct {
	Profile     string       `json:"profile"`
	Note        string       `json:"note"`
	Coins       []walletCoin `json:"coins"`
	Height      int64        `json:"height"`
	HeightKnown bool         `json:"height_known"`
	Lines       []string     `json:"lines"`
}

type walletAnswers struct {
	Constants     walletConstants        `json:"constants"`
	Profiles      []walletProfile        `json:"profiles"`
	Key           answerKey              `json:"key"`
	Gifts         []walletGiftAnswer     `json:"gifts"`
	Typed         []walletTypedAnswer    `json:"typed"`
	Words         []walletWordsAnswer    `json:"words"`
	GiftTransfers []walletTransferAnswer `json:"gift_transfers"`
	CombinePlans  []walletCombineAnswer  `json:"combine_plans"`
	RenewalPlans  []walletRenewalAnswer  `json:"renewal_plans"`
	Earliest      []walletEarliestAnswer `json:"earliest"`
	Away          []walletAwayAnswer     `json:"away"`
	Dates         []walletDatesAnswer    `json:"dates"`
}

func walletCoinsOrEmpty(coins []walletCoin) []walletCoin {
	if coins == nil {
		return []walletCoin{}
	}
	return coins
}

// ---------------------------------------------------------------------------
// Gifts
// ---------------------------------------------------------------------------

func walletGiftAnswers(t *testing.T, profiles []walletProfile) []walletGiftAnswer {
	t.Helper()
	nbsp, zeroWidth := string(rune(0xa0)), string(rune(0x200b))
	texts := []string{
		// An amount in CVN.
		"0.5", "1", "0.0001", "0.00009999", "0", "", "  ", "abc", "-1", ".", ".5", "5.", "1.000000001", "1e3",
		"21000000000", "2100000000", "2100000000.00000001", " 1 ", "a tenth", "0.50000000", "00.5", "1,5", "+1",
		"0x10", "1 000", "0.5 CVN", "10000000000000000000000", "0.00010000", "0.0001000000", " 0.0001",
		"0.00000001", nbsp + "1", zeroWidth + "1", "１", "0.00010001", "99999999999.99999999",
		// A share of the amount sent.
		"10%", "2.5%", "0.01%", "0.001%", "100%", "100.01%", "0%", "%", ".%", " 12.5 %", "12.5 %", "-5%", "1%%",
		"abc%", "10 %", "10.005%", "2.505%", "10.000%", "1e1%", "101%", "ten%", "+5%", "33.33%", "33.34%", "0.10%",
		".5%", "5.%", "100.00%", "99.99%", " %", "50%", "1%", "0.02%", "1000%", "10.5%", "５%", "５％", "0.0%", "00.01%",
		"0.01 %", "10%\t", "%10", "10%x", "5 5%", "0.0001%", "100.0001%", "99999999999%",
	}
	amounts := []int64{1, 9999, 10000, 1 * UnitsPerCVN, cvn("1234.56789012"), MaxAmountUnits, MaxAmountUnits + 1, 0, -1}
	fewer := []int64{10000, cvn("1234.56789012")}
	// Shares that come to just under, and exactly, the smallest coin.
	extras := []struct {
		text   string
		amount int64
	}{
		{"10%", 99999}, {"10%", 100000}, {"10%", 100009}, {"10%", 99990}, {"0.01%", 99999999}, {"0.01%", 100000000},
		{"0.01%", 199999999}, {"0.01%", 200000000}, {"33.33%", cvn("0.00030001")}, {"33.34%", cvn("0.00030001")},
		{"50%", cvn("0.0002")}, {"50%", cvn("0.00019999")}, {"50%", 19999}, {"50%", 20000}, {"100%", 9999},
		{"100%", 10000}, {"1%", 999999}, {"1%", 1000000}, {"1%", 1000001}, {"99.99%", 10001}, {"99.99%", 10002},
		{"99.99%", MaxAmountUnits}, {"50%", MaxAmountUnits}, {"100%", MaxAmountUnits}, {"0.01%", MaxAmountUnits},
		{"1%", MaxAmountUnits - 1}, {"33.33%", MaxAmountUnits - 1}, {"7.77%", 9223372036854775807 / 10000},
		{"7.77%", 9223372036854775807}, {"10%", math.MaxInt64}, {"10%", math.MinInt64}, {"0.0001", 0}, {"10%", 10000},
		{"10%", 123456789}, {"2.5%", 400000}, {"2.5%", 399999}, {"0.5", 1}, {"0.5", math.MaxInt64},
	}
	var answers []walletGiftAnswer
	ask := func(p walletProfile, text string, amount int64) {
		gift, err := ParseGift(text, amount)
		answers = append(answers, walletGiftAnswer{Profile: p.Name, Text: text, AmountUnits: amount, GiftUnits: gift, Error: answerError(err)})
	}
	for i, p := range profiles {
		walletOnProfile(t, p, func() {
			use := amounts
			if i > 0 {
				use = fewer
			}
			for _, text := range texts {
				for _, amount := range use {
					ask(p, text, amount)
				}
			}
			for _, e := range extras {
				ask(p, e.text, e.amount)
			}
		})
	}
	return answers
}

func walletTypedAnswers(t *testing.T, profiles []walletProfile) []walletTypedAnswer {
	t.Helper()
	church, shop, other := testAddress("church"), testAddress("shop"), testAddress("somebody else")
	sender := answerKeyFor("wallet gift sender")
	nbsp, zeroWidth := string(rune(0xa0)), string(rune(0x200b))
	wrongSum := church[:len(church)-1] + answerOtherDigit(church[len(church)-1])
	ten := cvn("10")
	cases := []struct {
		giftTo, giftText, recipient string
		amount                      int64
	}{
		{"", "", shop, ten},
		{"  ", "  ", shop, ten},
		{"\t", "\n", shop, ten},
		{church, "", shop, ten},
		{church, "   ", shop, ten},
		{"", "1", shop, ten},
		{"  ", "1", shop, ten},
		{"", "10%", shop, ten},
		{"somebody", "1", shop, ten},
		{"somebody", "", shop, ten},
		{"", "somebody", shop, ten},
		{shop, "1", shop, ten},
		{" " + shop + " ", "1", shop, ten},
		{shop, "1", "  " + shop + "\t", ten},
		{" " + shop, "10%", " " + shop + " ", ten},
		{shop, "lots", shop, ten},
		{shop, "", shop, ten},
		{church, "0.5", shop, ten},
		{" " + church + " ", " 10% ", shop, ten},
		{church, "10%", shop, ten},
		{church, "10%", shop, 0},
		{church, "10%", shop, -1},
		{church, "10%", shop, MaxAmountUnits + 1},
		{church, "10%", shop, MaxAmountUnits},
		{church, "lots", shop, ten},
		{church, "0.00001", shop, ten},
		{church, "0.0001", shop, ten},
		{church, ".", shop, ten},
		{church, ".5", shop, ten},
		{church, "200%", shop, ten},
		{church, "0%", shop, ten},
		{church, "1%", shop, 1},
		{church, "1%", shop, cvn("0.01")},
		{church, "1%", shop, cvn("0.0100")},
		{"somebody", "lots", shop, ten},
		{"somebody", "10%", shop, 0},
		{strings.ToUpper(church), "1", shop, ten},
		{wrongSum, "1", shop, ten},
		{church + zeroWidth, "1", shop, ten},
		{nbsp + church + nbsp, nbsp + "1" + nbsp, shop, ten},
		{church, "1", "not an address", ten},
		{church, "1", "", ten},
		{church, "1", church, ten},
		{other, "5%", shop, cvn("1234.56789012")},
		{sender.Address, "1", shop, ten},
		{sender.Address, "1", sender.Address, ten},
		{church, "1", sender.Address, ten},
		{"CVN_", "1", shop, ten},
		{church[:len(church)-2], "1", shop, ten},
		{church + "0", "1", shop, ten},
	}
	var answers []walletTypedAnswer
	for _, p := range profiles[:2] {
		walletOnProfile(t, p, func() {
			for _, c := range cases {
				to, units, err := giftFromWhatWasTyped(c.giftTo, c.giftText, c.recipient, c.amount)
				answers = append(answers, walletTypedAnswer{
					Profile: p.Name, GiftTo: c.giftTo, GiftText: c.giftText, Recipient: c.recipient, AmountUnits: c.amount,
					To: to, Units: units, Error: answerError(err),
				})
			}
		})
	}
	// On a network with a larger smallest coin the same questions come to
	// other answers for the smallest gift.
	for _, p := range profiles[2:4] {
		walletOnProfile(t, p, func() {
			for _, c := range cases {
				to, units, err := giftFromWhatWasTyped(c.giftTo, c.giftText, c.recipient, c.amount)
				answers = append(answers, walletTypedAnswer{
					Profile: p.Name, GiftTo: c.giftTo, GiftText: c.giftText, Recipient: c.recipient, AmountUnits: c.amount,
					To: to, Units: units, Error: answerError(err),
				})
			}
		})
	}
	return answers
}

func walletWordsAnswers(t *testing.T, profiles []walletProfile) []walletWordsAnswer {
	t.Helper()
	church := testAddress("church")
	cases := []struct {
		amount, gift, fee int64
		giftTo            string
	}{
		{cvn("10"), cvn("1"), cvn("0.01"), church},
		{cvn("20"), cvn("2.5"), 0, church},
		{cvn("0.0001"), cvn("0.0001"), 1, church},
		{1234567890123, 987654321, 12345678, church},
		{MaxAmountUnits, 0, 0, church},
		{MaxAmountUnits, MaxAmountUnits, MaxAmountUnits, church},
		{0, 0, 0, ""},
		{-5, 3, -1, "the church down the road"},
		{math.MaxInt64, 1, 0, church},
		{cvn("100"), cvn("100"), cvn("100"), " " + church + " "},
	}
	var answers []walletWordsAnswer
	for _, p := range []walletProfile{profiles[0], profiles[1], profiles[2], profiles[3]} {
		walletOnProfile(t, p, func() {
			for _, c := range cases {
				answers = append(answers, walletWordsAnswer{
					Profile: p.Name, AmountUnits: c.amount, GiftUnits: c.gift, FeeUnits: c.fee, GiftTo: c.giftTo,
					Text: giftInWords(c.amount, c.gift, c.fee, c.giftTo),
				})
			}
		})
	}
	return answers
}

// ---------------------------------------------------------------------------
// Transfers with a gift
// ---------------------------------------------------------------------------

type walletTransferQuestion struct {
	note              string
	publicKey         string
	recipient, giftTo string
	amount, gift, fee int64
	coins             []walletCoin
	bulk              *walletBulk
}

func walletTransferQuestions(sender answerKey) []walletTransferQuestion {
	shop, church := testAddress("shop"), testAddress("church")
	wrongSum := church[:len(church)-1] + answerOtherDigit(church[len(church)-1])
	coin := func(id string, units int64) walletCoin { return walletCoin{TxID: id, Units: units} }
	unusable := walletCoin{TxID: "TX_BAD", Unusable: true}
	base := walletTransferQuestion{
		publicKey: sender.PublicKey, recipient: shop, giftTo: church,
		amount: cvn("10"), gift: cvn("1"), fee: 0,
		coins: []walletCoin{coin("TX_A", cvn("50"))},
	}
	var questions []walletTransferQuestion
	add := func(note string, change func(q *walletTransferQuestion)) {
		q := base
		q.note = note
		q.coins = append([]walletCoin(nil), base.coins...)
		if change != nil {
			change(&q)
		}
		questions = append(questions, q)
	}

	// Refusals, in the order the function makes them.
	add("the recipient is not an address", func(q *walletTransferQuestion) { q.recipient = "the shop down the road" })
	add("the recipient is empty", func(q *walletTransferQuestion) { q.recipient = "  " })
	add("the recipient is an address in capitals", func(q *walletTransferQuestion) { q.recipient = strings.ToUpper(shop) })
	add("neither address is one: the recipient is spoken of first", func(q *walletTransferQuestion) {
		q.recipient, q.giftTo = "nobody", "nowhere"
	})
	add("the recipient is bad and the public key is too", func(q *walletTransferQuestion) {
		q.recipient, q.publicKey = "nobody", "abc"
	})
	add("the address to give to is words", func(q *walletTransferQuestion) { q.giftTo = "the church down the road" })
	add("the address to give to is empty", func(q *walletTransferQuestion) { q.giftTo = "" })
	add("the address to give to is spaces", func(q *walletTransferQuestion) { q.giftTo = "   " })
	add("the address to give to has a wrong check", func(q *walletTransferQuestion) { q.giftTo = wrongSum })
	add("the address to give to is bad and the public key is too: the address first", func(q *walletTransferQuestion) {
		q.giftTo, q.publicKey = "nowhere", "abc"
	})
	add("the public key is too short", func(q *walletTransferQuestion) { q.publicKey = "abc" })
	add("the public key is empty", func(q *walletTransferQuestion) { q.publicKey = "" })
	add("the public key is 127 characters", func(q *walletTransferQuestion) { q.publicKey = sender.PublicKey[:127] })
	add("the public key is bad and the gift is for the recipient: the key first", func(q *walletTransferQuestion) {
		q.publicKey, q.giftTo = "abc", shop
	})
	add("the public key is bad and the gift is under the smallest coin: the key first", func(q *walletTransferQuestion) {
		q.publicKey, q.gift = "abc", 1
	})
	add("a gift for the address the transfer goes to", func(q *walletTransferQuestion) { q.giftTo = shop })
	add("a gift for the recipient, with spaces round both", func(q *walletTransferQuestion) {
		q.recipient, q.giftTo = " "+shop+" ", "  "+shop+"\t"
	})
	add("a gift for the recipient who is the sender too: the recipient is spoken of", func(q *walletTransferQuestion) {
		q.recipient, q.giftTo = sender.Address, sender.Address
	})
	add("a gift for the address it comes from", func(q *walletTransferQuestion) { q.giftTo = sender.Address })
	add("a gift for the address it comes from, with spaces round it", func(q *walletTransferQuestion) {
		q.giftTo = "  " + sender.Address + " "
	})
	add("a gift for the sender and an amount too small: the sender is spoken of", func(q *walletTransferQuestion) {
		q.giftTo, q.amount = sender.Address, 1
	})
	add("an amount one unit under the smallest coin of devnet", func(q *walletTransferQuestion) { q.amount = 9999 })
	add("an amount of nought", func(q *walletTransferQuestion) { q.amount = 0 })
	add("an amount below nought", func(q *walletTransferQuestion) { q.amount = -1 })
	add("an amount of exactly the smallest coin of devnet", func(q *walletTransferQuestion) { q.amount = 10000 })
	add("an amount of one unit", func(q *walletTransferQuestion) { q.amount = 1 })
	add("a gift one unit under the smallest coin of devnet", func(q *walletTransferQuestion) { q.gift = 9999 })
	add("a gift of nought", func(q *walletTransferQuestion) { q.gift = 0 })
	add("a gift below nought", func(q *walletTransferQuestion) { q.gift = -cvn("1") })
	add("a gift of exactly the smallest coin of devnet", func(q *walletTransferQuestion) { q.gift = 10000 })
	add("a gift of one unit", func(q *walletTransferQuestion) { q.gift = 1 })
	add("an amount and a gift both too small: the amount first", func(q *walletTransferQuestion) {
		q.amount, q.gift = 1, 1
	})
	add("a fee below nought", func(q *walletTransferQuestion) { q.fee = -1 })
	add("a fee below nought and a gift too small: the gift first", func(q *walletTransferQuestion) {
		q.fee, q.gift = -1, 1
	})
	add("a fee below nought and an amount too small: the amount first", func(q *walletTransferQuestion) {
		q.fee, q.amount = -1, 1
	})
	add("an amount of more than can exist", func(q *walletTransferQuestion) { q.amount = MaxAmountUnits + 1 })
	add("an amount and a gift that add up to more than can exist", func(q *walletTransferQuestion) {
		q.amount, q.gift = MaxAmountUnits, 10000
	})
	add("a gift of more than can exist", func(q *walletTransferQuestion) { q.gift = MaxAmountUnits + 1 })
	add("a gift of everything that can exist", func(q *walletTransferQuestion) { q.gift = MaxAmountUnits })
	add("a fee of more than can exist", func(q *walletTransferQuestion) { q.fee = MaxAmountUnits + 1 })
	add("a fee of everything that can exist", func(q *walletTransferQuestion) { q.fee = MaxAmountUnits })
	add("an amount, a gift and a fee that add up to more than can exist", func(q *walletTransferQuestion) {
		q.amount, q.gift, q.fee = MaxAmountUnits/2, MaxAmountUnits/2, 10
	})
	add("an amount, a gift and a fee that add up to exactly what can exist: no coin has it", func(q *walletTransferQuestion) {
		q.amount, q.gift, q.fee = MaxAmountUnits/2, MaxAmountUnits/2, 0
	})
	add("the sum is too large and there are no coins: the sum is spoken of", func(q *walletTransferQuestion) {
		q.amount, q.gift, q.coins = MaxAmountUnits, MaxAmountUnits, nil
	})
	add("no coins at all", func(q *walletTransferQuestion) { q.coins = nil })
	add("only coins that cannot be spent", func(q *walletTransferQuestion) {
		q.coins = []walletCoin{unusable, coin("TX_ZERO", 0), coin("TX_BELOW", -5), coin("TX_MORE", MaxAmountUnits+1)}
	})
	add("not enough coins: 50 held and 100 needed", func(q *walletTransferQuestion) { q.amount, q.gift = cvn("90"), cvn("10") })
	add("one unit short", func(q *walletTransferQuestion) { q.amount, q.gift = cvn("40"), cvn("10")+1 })
	add("an amount and a gift of exactly what is held", func(q *walletTransferQuestion) { q.amount, q.gift = cvn("45"), cvn("5") })
	add("a fee that is the last unit short", func(q *walletTransferQuestion) {
		q.amount, q.gift, q.fee = cvn("45"), cvn("5"), 1
	})
	add("several coins are not enough", func(q *walletTransferQuestion) {
		q.coins = []walletCoin{coin("TX_A", cvn("20")), coin("TX_B", cvn("20")), coin("TX_C", cvn("20"))}
		q.amount, q.gift, q.fee = cvn("50"), cvn("10"), cvn("0.5")
	})
	add("more than the most coins are needed", func(q *walletTransferQuestion) {
		q.coins, q.bulk = nil, &walletBulk{Count: 201, Units: cvn("1")}
		q.amount, q.gift = cvn("150"), cvn("51")
	})
	add("exactly the most coins are needed", func(q *walletTransferQuestion) {
		q.coins, q.bulk = nil, &walletBulk{Count: 201, Units: cvn("1")}
		q.amount, q.gift = cvn("150"), cvn("50")
	})
	add("one coin fewer than the most is needed", func(q *walletTransferQuestion) {
		q.coins, q.bulk = nil, &walletBulk{Count: 201, Units: cvn("1")}
		q.amount, q.gift = cvn("150"), cvn("49")
	})
	add("199 coins hold too little", func(q *walletTransferQuestion) {
		q.coins, q.bulk = nil, &walletBulk{Count: 199, Units: cvn("1")}
		q.amount, q.gift = cvn("150"), cvn("50")
	})
	add("200 coins hold too little", func(q *walletTransferQuestion) {
		q.coins, q.bulk = nil, &walletBulk{Count: 200, Units: cvn("1")}
		q.amount, q.gift = cvn("150"), cvn("51")
	})
	add("200 coins hold exactly enough", func(q *walletTransferQuestion) {
		q.coins, q.bulk = nil, &walletBulk{Count: 200, Units: cvn("1")}
		q.amount, q.gift = cvn("150"), cvn("50")
	})
	add("many coins and the first is enough", func(q *walletTransferQuestion) {
		q.coins, q.bulk = nil, &walletBulk{Count: 300, Units: cvn("50")}
	})
	add("200 coins, and a fee that needs one more", func(q *walletTransferQuestion) {
		q.coins, q.bulk = nil, &walletBulk{Count: 200, Units: cvn("1")}
		q.amount, q.gift, q.fee = cvn("150"), cvn("49"), cvn("1.5")
	})
	add("coins that cannot be spent are not counted towards the most", func(q *walletTransferQuestion) {
		q.coins = []walletCoin{unusable, unusable, unusable, coin("TX_A", cvn("50"))}
		q.bulk = nil
	})
	add("many coins that cannot be spent, then a good one", func(q *walletTransferQuestion) {
		q.coins = nil
		for i := 0; i < 250; i++ {
			q.coins = append(q.coins, walletCoin{TxID: fmt.Sprintf("TX_DEAD_%03d", i), Unusable: true})
		}
		q.coins = append(q.coins, coin("TX_GOOD", cvn("50")))
	})

	// Transfers that are built.
	add("one coin, change comes back", nil)
	add("exact change: nothing comes back", func(q *walletTransferQuestion) {
		q.amount, q.gift, q.fee = cvn("40"), cvn("9.99"), cvn("0.01")
	})
	add("change of one unit under the smallest coin goes to the fee", func(q *walletTransferQuestion) {
		q.amount, q.gift = cvn("49.9998"), 10001
	})
	add("change of exactly the smallest coin is a coin", func(q *walletTransferQuestion) {
		q.amount, q.gift = cvn("49.9998"), 10000
	})
	add("change of one unit over the smallest coin", func(q *walletTransferQuestion) {
		q.amount, q.gift = 4999975000, 14999
	})
	add("change under the smallest coin, with a fee named: both go to the miner", func(q *walletTransferQuestion) {
		q.amount, q.gift, q.fee = cvn("40"), cvn("9.9999"), 5000
	})
	add("change of nought and a fee named", func(q *walletTransferQuestion) {
		q.amount, q.gift, q.fee = cvn("40"), cvn("9"), cvn("1")
	})
	add("the example of the Go test: 49.9998 sent and 0.00015 given", func(q *walletTransferQuestion) {
		q.amount, q.gift = cvn("49.9998"), cvn("0.00015")
	})
	add("both at the smallest coin", func(q *walletTransferQuestion) { q.amount, q.gift = 10000, 10000 })
	add("a fee as large as the change", func(q *walletTransferQuestion) {
		q.amount, q.gift, q.fee = cvn("5"), cvn("4"), cvn("41")
	})
	add("a fee of one unit", func(q *walletTransferQuestion) { q.fee = 1 })
	add("a fee of the whole of what is left", func(q *walletTransferQuestion) {
		q.amount, q.gift, q.fee = cvn("10"), cvn("1"), cvn("39")
	})
	add("several coins and change", func(q *walletTransferQuestion) {
		q.coins = []walletCoin{coin("TX_A", cvn("20")), coin("TX_B", cvn("20")), coin("TX_C", cvn("20"))}
		q.amount, q.gift, q.fee = cvn("30"), cvn("10"), cvn("1")
	})
	add("several coins and exact change", func(q *walletTransferQuestion) {
		q.coins = []walletCoin{coin("TX_A", cvn("30")), coin("TX_B", cvn("20"))}
		q.amount, q.gift, q.fee = cvn("40"), cvn("9"), cvn("1")
	})
	add("coins given smallest first are all taken", func(q *walletTransferQuestion) {
		q.coins = []walletCoin{coin("TX_A", cvn("1")), coin("TX_B", cvn("3")), coin("TX_C", cvn("20")), coin("TX_D", cvn("50"))}
		q.amount, q.gift = cvn("60"), cvn("5")
	})
	add("coins given largest first are taken until they reach", func(q *walletTransferQuestion) {
		q.coins = []walletCoin{coin("TX_D", cvn("50")), coin("TX_C", cvn("20")), coin("TX_B", cvn("3")), coin("TX_A", cvn("1"))}
		q.amount, q.gift = cvn("60"), cvn("5")
	})
	add("coins in no order", func(q *walletTransferQuestion) {
		q.coins = []walletCoin{coin("TX_A", cvn("1")), coin("TX_D", cvn("50")), coin("TX_B", cvn("3")), coin("TX_C", cvn("20"))}
		q.amount, q.gift = cvn("10"), cvn("1")
	})
	add("a coin that cannot be spent in the middle is passed over", func(q *walletTransferQuestion) {
		q.coins = []walletCoin{coin("TX_A", cvn("30")), unusable, coin("TX_ZERO", 0), coin("TX_BELOW", -7), coin("TX_B", cvn("30"))}
		q.amount, q.gift = cvn("40"), cvn("10")
	})
	add("a coin that cannot be spent comes first", func(q *walletTransferQuestion) {
		q.coins = []walletCoin{unusable, coin("TX_MORE", MaxAmountUnits+1), coin("TX_A", cvn("50"))}
	})
	add("the same coin listed twice is taken twice", func(q *walletTransferQuestion) {
		q.coins = []walletCoin{coin("TX_A", cvn("30")), coin("TX_A", cvn("30"))}
		q.amount, q.gift = cvn("40"), cvn("10")
	})
	add("a coin that is one of several outputs", func(q *walletTransferQuestion) {
		q.coins = []walletCoin{{TxID: "TX_A_B", Index: 7, Units: cvn("50")}}
	})
	add("spaces round both addresses", func(q *walletTransferQuestion) {
		q.recipient, q.giftTo = " "+shop+" ", "\t"+church+"\n"
	})
	add("the recipient is the sender", func(q *walletTransferQuestion) { q.recipient = sender.Address })
	add("the sender holds the most there can be", func(q *walletTransferQuestion) {
		q.coins = []walletCoin{coin("TX_A", MaxAmountUnits)}
		q.amount, q.gift = MaxAmountUnits/2, MaxAmountUnits/4
	})
	add("an amount and a gift of exactly what can exist, from a coin of that size", func(q *walletTransferQuestion) {
		q.coins = []walletCoin{coin("TX_A", MaxAmountUnits)}
		q.amount, q.gift = MaxAmountUnits-cvn("1"), cvn("1")
	})
	add("200 coins are all taken", func(q *walletTransferQuestion) {
		q.coins, q.bulk = nil, &walletBulk{Count: 200, Units: cvn("1")}
		q.amount, q.gift = cvn("150"), cvn("49.99")
	})
	return questions
}

func walletTransferAnswers(t *testing.T, profiles []walletProfile, sender answerKey) []walletTransferAnswer {
	t.Helper()
	questions := walletTransferQuestions(sender)
	var answers []walletTransferAnswer
	for _, p := range profiles {
		walletOnProfile(t, p, func() {
			for _, q := range questions {
				coins := append(append([]walletCoin(nil), q.coins...), q.bulk.coins()...)
				tx, err := BuildSignedTransferWithGift(sender.PrivateKey, q.publicKey, q.recipient, q.amount, q.giftTo, q.gift, q.fee, walletSpendable(coins))
				a := walletTransferAnswer{
					Profile: p.Name, Note: q.note, PublicKey: q.publicKey, Recipient: q.recipient, AmountUnits: q.amount,
					GiftTo: q.giftTo, GiftUnits: q.gift, FeeUnits: q.fee, Coins: walletCoinsOrEmpty(q.coins), Bulk: q.bulk,
					Error: answerError(err), Inputs: []walletInputAnswer{}, Outputs: []walletOutputAnswer{},
				}
				if err == nil {
					a.Timestamp, a.ID, a.Fee = tx.Timestamp, tx.ID, tx.FreeWillOffering.Units()
					for _, input := range tx.Inputs {
						a.Inputs = append(a.Inputs, walletInputAnswer{Source: input.SourceTxID, Index: input.Index, Units: input.AmountUnits})
					}
					for _, output := range tx.Outputs {
						a.Outputs = append(a.Outputs, walletOutputAnswer{Recipient: output.Recipient, Units: output.Amount.Units()})
					}
				} else if tx.ID != "" || len(tx.Outputs) != 0 {
					t.Fatalf("%s: refused, and a transfer was built all the same", q.note)
				}
				answers = append(answers, a)
			}
		})
	}
	return answers
}

// ---------------------------------------------------------------------------
// Combining and renewing
// ---------------------------------------------------------------------------

func walletCombineAnswers(t *testing.T, profiles []walletProfile) []walletCombineAnswer {
	t.Helper()
	coin := func(id string, index int, units int64) walletCoin {
		return walletCoin{TxID: id, Index: index, Units: units}
	}
	bad := walletCoin{TxID: "TX_BAD", Unusable: true}
	// Coins of amounts that fall as i rises, the order a node lists them in
	// (the Go test's own list).
	falling := func(count int) []walletCoin {
		var out []walletCoin
		for i := 0; i < count; i++ {
			out = append(out, coin(fmt.Sprintf("TX_%05d", i), 0, int64(count-i)*1000000))
		}
		return out
	}
	// A rule for the coins of an owner who has been mining for a long time.
	rule := func(count int64, unusableEvery int64) *walletRule {
		return &walletRule{
			Count: count, TxPrefix: "TX_", TxMultiplier: 7919, IndexModulus: 3,
			UnitsBase: 1000, UnitsStep: 31, UnitsModulus: 97, UnusableEvery: unusableEvery,
		}
	}
	type combineCase struct {
		note  string
		coins []walletCoin
		rule  *walletRule
	}
	cases := []combineCase{
		{"no coins", nil, nil},
		{"one coin", []walletCoin{coin("TX_A", 0, 5000)}, nil},
		{"two coins", []walletCoin{coin("TX_A", 0, 5000), coin("TX_B", 0, 4000)}, nil},
		{"two coins of the same amount, the same name but for the index", []walletCoin{coin("TX_A", 1, 5000), coin("TX_A", 0, 5000)}, nil},
		{"three coins of the same amount, by name then index", []walletCoin{coin("TX_C", 0, 7), coin("TX_A", 2, 7), coin("TX_B", 1, 7), coin("TX_A", 10, 7), coin("TX_A", 1, 7)}, nil},
		{"names are compared as bytes", []walletCoin{coin("TX_b", 0, 7), coin("TX_B", 0, 7), coin("tx_a", 0, 7), coin("TX_10", 0, 7), coin("TX_9", 0, 7), coin("é", 0, 7), coin("", 0, 7), coin("TX_A_", 0, 7)}, nil},
		{"an index of ten comes after an index of two as a number", []walletCoin{coin("TX_A", 10, 7), coin("TX_A", 2, 7), coin("TX_A", -1, 7)}, nil},
		{"the same coin twice", []walletCoin{coin("TX_A", 0, 7), coin("TX_A", 0, 7), coin("TX_B", 0, 7)}, nil},
		{"one coin that cannot be spent and one that can", []walletCoin{bad, coin("TX_A", 0, 5000)}, nil},
		{"two that can be spent and one that cannot", []walletCoin{coin("TX_A", 0, 5000), bad, coin("TX_B", 0, 4000)}, nil},
		{"only coins that cannot be spent", []walletCoin{bad, bad, bad}, nil},
		{"coins of nought, below nought and above the most", []walletCoin{coin("TX_A", 0, 0), coin("TX_B", 0, -5), coin("TX_C", 0, MaxAmountUnits+1), coin("TX_D", 0, MaxAmountUnits), coin("TX_E", 0, 1)}, nil},
		{"coins of the smallest and the largest amount", []walletCoin{coin("TX_A", 0, MaxAmountUnits), coin("TX_B", 0, 1), coin("TX_C", 0, MaxAmountUnits-1)}, nil},
		{"a coin with something set aside and a date is no different", []walletCoin{{TxID: "TX_A", Units: 90, Held: 20, SweepAt: 5}, coin("TX_B", 0, 80)}, nil},
		{"199 coins", falling(199), nil},
		{"200 coins", falling(200), nil},
		{"201 coins", falling(201), nil},
		{"401 coins", falling(401), nil},
		{"the most one action sends: 5,000 coins and 500 more", falling(25*200 + 500), nil},
		{"as many coins as one action sends, exactly", falling(25 * 200), nil},
		{"one coin more than one action sends", falling(25*200 + 1), nil},
		{"401 coins by a rule", nil, rule(401, 0)},
		{"5,100 coins by a rule", nil, rule(5100, 0)},
		{"5,001 coins by a rule", nil, rule(5001, 0)},
		{"5,100 coins by a rule, some that cannot be spent", nil, rule(5100, 7)},
		{"250 coins by a rule, one in two that cannot be spent", nil, rule(250, 2)},
		{"1,000 coins by a rule, every one that cannot be spent but a few", nil, rule(1000, 1)},
	}
	var answers []walletCombineAnswer
	walletOnProfile(t, profiles[0], func() {
		for _, c := range cases {
			coins := append(append([]walletCoin(nil), c.coins...), func() []walletCoin {
				if c.rule == nil {
					return nil
				}
				return c.rule.coins()
			}()...)
			groups := walletNames(planCombine(walletSpendable(coins)))
			a := walletCombineAnswer{Note: c.note, Coins: walletCoinsOrEmpty(c.coins), Rule: c.rule, Groups: groups}
			answers = append(answers, a)
		}
	})
	return answers
}

func walletRenewalAnswers(t *testing.T, profiles []walletProfile) []walletRenewalAnswer {
	t.Helper()
	const tip = int64(1000000)
	dated := func(id string, index int, units, sweepAt int64) walletCoin {
		return walletCoin{TxID: id, Index: index, Units: units, SweepAt: sweepAt}
	}
	held := func(id string, units, heldUnits, sweepAt int64) walletCoin {
		return walletCoin{TxID: id, Units: units, Held: heldUnits, SweepAt: sweepAt}
	}
	fifty := cvn("50")
	rule := func(count, horizonWindow int64) *walletRule {
		return &walletRule{
			Count: count, TxPrefix: "TX_", TxMultiplier: 7919, IndexModulus: 3,
			UnitsBase: 1000, UnitsStep: 31, UnitsModulus: 97,
			SweepBase: tip, SweepStep: 37, SweepModulus: horizonWindow, HeldEvery: 11, HeldUnits: 500, UnusableEvery: 0,
		}
	}
	// The Go test's own coins.
	goCoins := []walletCoin{
		dated("far", 0, fifty, tip+renewHorizonBlocks+1),
		dated("soon", 0, fifty, tip+500),
		dated("edge", 0, fifty, tip+renewHorizonBlocks),
		dated("overdue-this-block", 0, fifty, tip),
		dated("no-date", 0, fifty, 0),
		{TxID: "unusable", Unusable: true, SweepAt: tip + 10},
	}
	type renewalCase struct {
		note    string
		coins   []walletCoin
		rule    *walletRule
		tip     int64
		horizon int64
	}
	cases := []renewalCase{
		{"no coins", nil, nil, tip, renewHorizonBlocks},
		{"the Go test's coins, within the horizon", goCoins, nil, tip, renewHorizonBlocks},
		{"the Go test's coins, a horizon of nought", goCoins, nil, tip, 0},
		{"the Go test's coins, a horizon below nought", goCoins, nil, tip, -1},
		{"the Go test's coins, a horizon of one unit", goCoins, nil, tip, 1},
		{"the Go test's coins, a horizon of the least that holds one", goCoins, nil, tip, 500},
		{"the Go test's coins, a horizon of one under", goCoins, nil, tip, 499},
		{"the Go test's coins, as large a horizon as there is", goCoins, nil, tip, math.MaxInt64},
		{"a single coin near its date", []walletCoin{dated("only", 0, fifty, tip+1)}, nil, tip, renewHorizonBlocks},
		{"a coin years from its date", []walletCoin{dated("far", 0, fifty, tip+renewHorizonBlocks*3)}, nil, tip, renewHorizonBlocks},
		{"a coin just inside the horizon", []walletCoin{dated("in", 0, fifty, tip+renewHorizonBlocks)}, nil, tip, renewHorizonBlocks},
		{"a coin just outside the horizon", []walletCoin{dated("out", 0, fifty, tip+renewHorizonBlocks+1)}, nil, tip, renewHorizonBlocks},
		{"a coin of the horizon's edge one block under", []walletCoin{dated("under", 0, fifty, tip+renewHorizonBlocks-1)}, nil, tip, renewHorizonBlocks},
		{"a date already past", []walletCoin{dated("past", 0, fifty, tip-5), dated("long past", 0, fifty, 1)}, nil, tip, renewHorizonBlocks},
		{"a date of one", []walletCoin{dated("one", 0, fifty, 1)}, nil, 0, renewHorizonBlocks},
		{"a coin with nothing set aside, far off, in the horizon of everything", []walletCoin{dated("far", 0, fifty, tip+renewHorizonBlocks*3)}, nil, tip, 0},
		{"a coin with something set aside, far off", []walletCoin{held("held far", fifty, cvn("10"), tip+renewHorizonBlocks*3)}, nil, tip, renewHorizonBlocks},
		{"a coin with something set aside, near", []walletCoin{held("held near", fifty, cvn("10"), tip+5)}, nil, tip, renewHorizonBlocks},
		{"a coin with something set aside and no date", []walletCoin{held("held undated", fifty, cvn("10"), 0)}, nil, tip, renewHorizonBlocks},
		{"a coin with something set aside and a date below nought", []walletCoin{held("held below", fifty, cvn("10"), -5)}, nil, tip, 0}, // never chosen
		{"a coin that cannot be spent and has something set aside", []walletCoin{{TxID: "bad held", Unusable: true, Held: 5, SweepAt: tip + 1}}, nil, tip, renewHorizonBlocks},
		{"a coin of nought with something set aside", []walletCoin{held("zero held", 0, 5, tip+1)}, nil, tip, renewHorizonBlocks},
		{"equal dates, by name then index", []walletCoin{dated("TX_B", 0, fifty, tip+5), dated("TX_A", 2, fifty, tip+5), dated("TX_A", 10, fifty, tip+5), dated("TX_A", 1, fifty, tip+5), dated("TX_C", 0, fifty, tip+4)}, nil, tip, renewHorizonBlocks},
		{"the same coin twice", []walletCoin{dated("TX_A", 0, fifty, tip+5), dated("TX_A", 0, fifty, tip+5)}, nil, tip, renewHorizonBlocks},
		{"dates in the order of a node", []walletCoin{dated("a", 0, fifty, tip+30), dated("b", 0, fifty, tip+20), dated("c", 0, fifty, tip+10)}, nil, tip, renewHorizonBlocks},
		{"dates and a coin that holds something far off among them", []walletCoin{dated("a", 0, fifty, tip+30), held("h", fifty, 100, tip+renewHorizonBlocks*2), dated("c", 0, fifty, tip+10)}, nil, tip, renewHorizonBlocks},
		{"a tip below nought", []walletCoin{dated("a", 0, fifty, 5), dated("b", 0, fifty, renewHorizonBlocks+1)}, nil, -100, renewHorizonBlocks},
		{"a date so far off that the distance leaves the numbers", []walletCoin{dated("a", 0, fifty, math.MaxInt64)}, nil, -5, renewHorizonBlocks},
		{"a tip so far below nought that the distance leaves the numbers, with a date past it", []walletCoin{dated("a", 0, fifty, 5)}, nil, math.MinInt64, renewHorizonBlocks},
		{"201 coins by a rule, everything", nil, rule(201, 500), tip, 0},
		{"201 coins by a rule, within the horizon of 250 blocks", nil, rule(201, 500), tip, 250},
		{"201 coins by a rule, a horizon below nought", nil, rule(201, 500), tip, -3},
		{"401 coins by a rule, everything", nil, rule(401, 500), tip, 0},
		{"5,100 coins by a rule, everything", nil, rule(5100, 500), tip, 0},
		{"5,100 coins by a rule, within a horizon of 250 blocks", nil, rule(5100, 500), tip, 250},
		{"5,100 coins by a rule, within a horizon of 499 blocks", nil, rule(5100, 500), tip, 499},
		{"5,100 coins by a rule, within the horizon of a year", nil, rule(5100, 500), tip, renewHorizonBlocks},
		{"5,001 coins by a rule, everything", nil, rule(5001, 500), tip, 0},
		{"5,000 coins by a rule, everything", nil, rule(5000, 500), tip, 0},
		{"200 coins by a rule, everything", nil, rule(200, 500), tip, 0},
		{"199 coins by a rule, everything", nil, rule(199, 500), tip, 0},
		{"1,000 coins by a rule on one date", nil, func() *walletRule { r := rule(1000, 500); r.SweepModulus = 1; return r }(), tip, 0},
	}
	var answers []walletRenewalAnswer
	walletOnProfile(t, profiles[0], func() {
		for _, c := range cases {
			coins := append([]walletCoin(nil), c.coins...)
			if c.rule != nil {
				coins = append(coins, c.rule.coins()...)
			}
			answers = append(answers, walletRenewalAnswer{
				Note: c.note, Coins: walletCoinsOrEmpty(c.coins), Rule: c.rule, TipHeight: c.tip, HorizonBlocks: c.horizon,
				Groups: walletNames(planRenewal(walletSpendable(coins), c.tip, c.horizon)),
			})
		}
	})
	return answers
}

func walletEarliestAnswers(t *testing.T) []walletEarliestAnswer {
	t.Helper()
	at := func(dates ...int64) []walletCoin {
		out := []walletCoin{}
		for i, date := range dates {
			out = append(out, walletCoin{TxID: fmt.Sprintf("TX_%d", i), Units: 1000, SweepAt: date})
		}
		return out
	}
	cases := []struct {
		note  string
		coins []walletCoin
	}{
		{"no coins", at()},
		{"one coin with no date", at(0)},
		{"two coins with no date", at(0, 0)},
		{"one coin with a date", at(500)},
		{"dates falling", at(900, 500, 100)},
		{"dates rising", at(100, 500, 900)},
		{"a date among coins with none", at(0, 700, 0, 300, 0)},
		{"a date below nought is not a date", at(-5, 400)},
		{"only dates below nought", at(-5, -1, -100)},
		{"equal dates", at(250, 250, 250)},
		{"a date of one", at(1, 0, 2)},
		{"very large dates", at(math.MaxInt64, math.MaxInt64-1)},
		{"a coin that cannot be spent still has its date", []walletCoin{{TxID: "bad", Unusable: true, SweepAt: 40}, {TxID: "ok", Units: 5, SweepAt: 60}}},
		{"a coin with something set aside has its date", []walletCoin{{TxID: "held", Units: 90, Held: 20, SweepAt: 30}, {TxID: "ok", Units: 5, SweepAt: 60}}},
	}
	var answers []walletEarliestAnswer
	for _, c := range cases {
		answers = append(answers, walletEarliestAnswer{Note: c.note, Coins: c.coins, Earliest: earliestSweepBlock(walletSpendable(c.coins))})
	}
	return answers
}

func walletAwayAnswers() []walletAwayAnswer {
	// Every boundary, as blocks (45 seconds each): 160 blocks are two hours,
	// 3,840 are two days, 115,200 are sixty days, 1,401,600 are two years.
	blocks := []int64{
		math.MinInt64, math.MinInt64 + 1, -1000000, -5, -1, 0, 1, 2, 3, 22, 23, 24, 40, 41, 80, 159, 160, 161,
		800, 1000, 1920, 3839, 3840, 3841, 19200, 114999, 115199, 115200, 115201, 172800, 700800, 1401599, 1401600,
		1401601, 4905600, 9811200, 100000000, 4000000000, 1000000000000, 1000000000000000, 1000000000000000000,
		math.MaxInt64 / 45 / 365 / 86400, math.MaxInt64 / 45 / 1000,
		// Where the sum of blocks and 45 leaves the numbers, and just short of it.
		math.MaxInt64 / 45, math.MaxInt64/45 - 1, math.MaxInt64/45 + 1, math.MaxInt64/45 + 2, math.MaxInt64/45 - 2,
		math.MaxInt64/45 - 400000, math.MaxInt64/45 - 349440, math.MaxInt64/45 - 349441, math.MaxInt64/45 - 349439,
		math.MaxInt64 / 90, math.MaxInt64/90 + 1, math.MaxInt64 / 2, math.MaxInt64/2 + 1, math.MaxInt64 - 1, math.MaxInt64,
		// Near the point where 45 times the blocks becomes more than the
		// numbers hold and goes round to below nought, and round again.
		math.MaxInt64/45 + 4000000, math.MaxInt64/45 + 100000000, 2 * (math.MaxInt64/45 + 1), 3 * (math.MaxInt64 / 45),
	}
	var answers []walletAwayAnswer
	for _, b := range blocks {
		answers = append(answers, walletAwayAnswer{Blocks: b, Text: describeBlocksAway(b)})
	}
	return answers
}

// ---------------------------------------------------------------------------
// What a wallet says of its coins' dates
// ---------------------------------------------------------------------------

func walletDatesAnswers(t *testing.T, profiles []walletProfile) []walletDatesAnswer {
	t.Helper()
	fifty := cvn("50")
	plain := func(id string, units, sweepAt int64) walletCoin {
		return walletCoin{TxID: id, Units: units, SweepAt: sweepAt}
	}
	held := func(id string, units, heldUnits, sweepAt int64) walletCoin {
		return walletCoin{TxID: id, Units: units, Held: heldUnits, SweepAt: sweepAt}
	}
	type datesCase struct {
		profile int
		note    string
		coins   []walletCoin
		height  int64
		known   bool
	}
	urgent := renewUrgentBlocks
	cases := []datesCase{
		{0, "no coins", nil, 1000, true},
		{0, "a coin with no date", []walletCoin{plain("a", fifty, 0)}, 1000, true},
		{0, "a coin with no date and a coin that cannot be spent", []walletCoin{plain("a", fifty, 0), {TxID: "b", Unusable: true}}, 1000, true},
		{0, "one coin that loses a fifth", []walletCoin{plain("a", fifty, 9000)}, 1000, true},
		{0, "one coin that loses a fifth, the height not known", []walletCoin{plain("a", fifty, 9000)}, 0, false},
		{0, "one coin that loses a fifth, the height not known and a height given", []walletCoin{plain("a", fifty, 9000)}, 1000, false},
		{0, "one coin too small to lose a fifth", []walletCoin{plain("a", 10000, 9000)}, 1000, true},
		{0, "a coin just too small to lose a fifth", []walletCoin{plain("a", 12498, 9000)}, 1000, true},
		{0, "a coin just large enough to lose a fifth", []walletCoin{plain("a", 12499, 9000)}, 1000, true},
		{0, "a coin of nought with a date", []walletCoin{plain("a", 0, 9000)}, 1000, true},
		{0, "a coin that cannot be spent with a date", []walletCoin{{TxID: "a", Unusable: true, SweepAt: 9000}}, 1000, true},
		{0, "both kinds at one date", []walletCoin{plain("a", fifty, 9000), plain("b", 10000, 9000)}, 1000, true},
		{0, "both kinds at one date, the small one first", []walletCoin{plain("b", 10000, 9000), plain("a", fifty, 9000)}, 1000, true},
		{0, "two coins of the first kind at one date", []walletCoin{plain("a", fifty, 9000), plain("b", fifty, 9000)}, 1000, true},
		{0, "two coins of the second kind at one date", []walletCoin{plain("a", 10000, 9000), plain("b", 10001, 9000)}, 1000, true},
		{0, "a later date is ignored", []walletCoin{plain("a", fifty, 9000), plain("b", 10000, 9500)}, 1000, true},
		{0, "an earlier date after a later one forgets what was noted of the later", []walletCoin{plain("a", 10000, 9500), plain("b", fifty, 9000)}, 1000, true},
		{0, "an earlier date after two kinds of a later one", []walletCoin{plain("a", 10000, 9500), plain("b", fifty, 9500), plain("c", fifty, 9000)}, 1000, true},
		{0, "a coin of the same date as the earliest comes after a later one", []walletCoin{plain("a", fifty, 9500), plain("b", 10000, 9000), plain("c", fifty, 9000)}, 1000, true},
		{0, "a coin with no date among dated ones", []walletCoin{plain("a", fifty, 0), plain("b", fifty, 9000), plain("c", fifty, 0)}, 1000, true},
		{0, "something set aside, and what is left loses a fifth", []walletCoin{held("a", fifty, cvn("10"), 9000)}, 1000, true},
		{0, "something set aside, and what is left is set aside whole", []walletCoin{held("a", 20000, 8000, 9000)}, 1000, true},
		{0, "something set aside, and what is left just loses a fifth", []walletCoin{held("a", 22499, 10000, 9000)}, 1000, true},
		{0, "something set aside, and what is left just does not", []walletCoin{held("a", 22498, 10000, 9000)}, 1000, true},
		{0, "something set aside on two coins, one of each kind", []walletCoin{held("a", fifty, cvn("10"), 9000), held("b", 20000, 8000, 9500)}, 1000, true},
		{0, "something set aside on two coins, one of each kind, the other way round", []walletCoin{held("b", 20000, 8000, 9500), held("a", fifty, cvn("10"), 9000)}, 1000, true},
		{0, "something set aside whole and nothing is left", []walletCoin{held("a", 100000, 100000, 9000)}, 1000, true},
		{0, "something set aside whole, and another coin with something left", []walletCoin{held("a", 100000, 100000, 9000), held("b", fifty, cvn("10"), 9500)}, 1000, true},
		{0, "something set aside and no date", []walletCoin{held("a", fifty, cvn("10"), 0)}, 1000, true},
		{0, "something set aside and no date, and one with a date", []walletCoin{held("a", fifty, cvn("10"), 0), held("b", fifty, cvn("5"), 9500)}, 1000, true},
		{0, "something set aside, the height not known", []walletCoin{held("a", fifty, cvn("10"), 9000)}, 0, false},
		{0, "something set aside on a coin that cannot be spent", []walletCoin{{TxID: "a", Unusable: true, Held: 100, SweepAt: 9000}}, 1000, true},
		{0, "something set aside is more than the coin", []walletCoin{held("a", 100, 200, 9000)}, 1000, true},
		{0, "something set aside, and a coin to be taken in a few days", []walletCoin{held("a", fifty, cvn("10"), 9000), plain("b", fifty, 8000)}, 1000, true},
		{0, "something set aside soonest, a plain coin later", []walletCoin{held("a", fifty, cvn("10"), 5000), plain("b", fifty, 8000)}, 1000, true},
		{0, "something set aside later, a plain coin sooner", []walletCoin{held("a", fifty, cvn("10"), 8000), plain("b", fifty, 5000)}, 1000, true},
		{0, "something set aside and a plain coin at the same date", []walletCoin{held("a", fifty, cvn("10"), 5000), plain("b", fifty, 5000)}, 1000, true},
		{0, "the earliest of three coins with something set aside", []walletCoin{held("a", fifty, 5, 9000), held("b", fifty, 5, 7000), held("c", fifty, 5, 8000)}, 1000, true},
		{0, "a date exactly the urgent number of blocks away", []walletCoin{plain("a", fifty, 9000)}, 9000 - urgent, true},
		{0, "a date one block more than the urgent number away", []walletCoin{plain("a", fifty, 9000)}, 9000 - urgent - 1, true},
		{0, "a date one block less than the urgent number away", []walletCoin{plain("a", fifty, 9000)}, 9000 - urgent + 1, true},
		{0, "a date now", []walletCoin{plain("a", fifty, 9000)}, 9000, true},
		{0, "a date past", []walletCoin{plain("a", fifty, 9000)}, 9500, true},
		{0, "a date a long way past", []walletCoin{plain("a", fifty, 9000)}, 9000000, true},
		{0, "the height not known, and a date that would be urgent", []walletCoin{plain("a", fifty, 9000)}, 9000, false},
		{0, "something set aside exactly the urgent number of blocks away", []walletCoin{held("a", fifty, cvn("10"), 9000)}, 9000 - urgent, true},
		{0, "something set aside one block more than the urgent number away", []walletCoin{held("a", fifty, cvn("10"), 9000)}, 9000 - urgent - 1, true},
		{0, "something set aside, and the next date urgent", []walletCoin{held("a", fifty, cvn("10"), 90000), plain("b", fifty, 9000)}, 9000 - urgent, true},
		{0, "something set aside, urgent, and the next date far", []walletCoin{held("a", fifty, cvn("10"), 9000), plain("b", fifty, 90000)}, 9000 - urgent, true},
		{0, "a date of block nought", []walletCoin{plain("a", fifty, 1)}, 0, true},
		{0, "a date a few blocks away", []walletCoin{plain("a", fifty, 1020)}, 1000, true},
		{0, "a date a few minutes away", []walletCoin{plain("a", fifty, 1100)}, 1000, true},
		{0, "a date some hours away", []walletCoin{plain("a", fifty, 1000+1000)}, 1000, true},
		{0, "a date some days away", []walletCoin{plain("a", fifty, 1000+15000)}, 1000, true},
		{0, "a date some months away", []walletCoin{plain("a", fifty, 1000+500000)}, 1000, true},
		{0, "a date some years away", []walletCoin{plain("a", fifty, 1000+4905600)}, 1000, true},
		{0, "the set aside part some months away and the next date some years away", []walletCoin{held("a", fifty, cvn("10"), 1000+500000), plain("b", fifty, 1000+4905600)}, 1000, true},
		{0, "the largest date, and a height below nought", []walletCoin{plain("a", fifty, math.MaxInt64)}, -5, true},
		{0, "something set aside, the largest date, and a height below nought", []walletCoin{held("a", fifty, 5, math.MaxInt64)}, -5, true},
		{0, "a date of one and the smallest height", []walletCoin{plain("a", fifty, 1)}, math.MinInt64, true},
		{0, "a very large sum set aside", []walletCoin{held("a", MaxAmountUnits, MaxAmountUnits-1, 9000), held("b", MaxAmountUnits, MaxAmountUnits-1, 9000)}, 1000, true},
		{0, "an amount of the most and nothing set aside", []walletCoin{plain("a", MaxAmountUnits, 9000)}, 1000, true},
		{0, "several amounts set aside add up", []walletCoin{held("a", fifty, cvn("10"), 9000), held("b", fifty, cvn("0.5"), 9100), held("c", fifty, 1, 9200)}, 1000, true},
		{0, "the amounts set aside are written with their decimals", []walletCoin{held("a", fifty, 123456789, 9000)}, 1000, true},
		{1, "one coin that loses a fifth", []walletCoin{plain("a", fifty, 9000)}, 1000, true},
		{1, "both kinds at one date", []walletCoin{plain("a", fifty, 9000), plain("b", 10000, 9000)}, 1000, true},
		{1, "something set aside, and what is left loses a fifth", []walletCoin{held("a", fifty, cvn("10"), 9000)}, 1000, true},
		{1, "something set aside of both kinds", []walletCoin{held("a", fifty, cvn("10"), 9000), held("b", 20000, 8000, 9500)}, 1000, true},
		// The smallest coin of one unit: the part set aside is one unit or more.
		{2, "a coin of four units", []walletCoin{plain("a", 4, 9000)}, 1000, true},
		{2, "a coin of five units", []walletCoin{plain("a", 5, 9000)}, 1000, true},
		{2, "a coin of one unit", []walletCoin{plain("a", 1, 9000)}, 1000, true},
		{2, "a coin of fifty CVN and a coin of four units", []walletCoin{plain("a", fifty, 9000), plain("b", 4, 9000)}, 1000, true},
		{2, "something set aside, what is left is four units", []walletCoin{held("a", 14, 10, 9000)}, 1000, true},
		{2, "something set aside, what is left is five units", []walletCoin{held("a", 15, 10, 9000)}, 1000, true},
		{2, "something set aside, what is left is one unit", []walletCoin{held("a", 11, 10, 9000)}, 1000, true},
		// A smallest coin of a hundredth of a CVN.
		{3, "a coin of 1,200,000 units", []walletCoin{plain("a", 1200000, 9000)}, 1000, true},
		{3, "a coin of 1,250,000 units", []walletCoin{plain("a", 1250000, 9000)}, 1000, true},
		{3, "a coin of 1,249,999 units", []walletCoin{plain("a", 1249999, 9000)}, 1000, true},
		{3, "something set aside, what is left is 1,249,999 units", []walletCoin{held("a", 2249999, 1000000, 9000)}, 1000, true},
		{3, "something set aside, what is left is 1,250,000 units", []walletCoin{held("a", 2250000, 1000000, 9000)}, 1000, true},
		// A network that does not sweep.
		{4, "one coin with a date", []walletCoin{plain("a", fifty, 9000)}, 1000, true},
		{4, "one small coin with a date", []walletCoin{plain("a", 10000, 9000)}, 1000, true},
		{4, "something set aside, and what is left", []walletCoin{held("a", fifty, cvn("10"), 9000)}, 1000, true},
		{4, "something set aside, and what is left is small", []walletCoin{held("a", 20000, 8000, 9000)}, 1000, true},
		{4, "something set aside and a plain coin", []walletCoin{held("a", fifty, cvn("10"), 9000), plain("b", 10000, 8000)}, 1000, true},
		// A sweep that divides by nought.
		{5, "one coin with a date", []walletCoin{plain("a", fifty, 9000)}, 1000, true},
		{5, "something set aside, and what is left", []walletCoin{held("a", fifty, cvn("10"), 9000)}, 1000, true},
		// A sweep of a half.
		{6, "one coin that loses a half", []walletCoin{plain("a", fifty, 9000)}, 1000, true},
		{6, "a coin of 19,999 units", []walletCoin{plain("a", 19999, 9000)}, 1000, true},
		{6, "a coin of 20,000 units", []walletCoin{plain("a", 20000, 9000)}, 1000, true},
		{6, "a coin of 20,001 units", []walletCoin{plain("a", 20001, 9000)}, 1000, true},
		{6, "something set aside, and what is left is 19,999 units", []walletCoin{held("a", 29999, 10000, 9000)}, 1000, true},
		{6, "something set aside, and what is left is 20,000 units", []walletCoin{held("a", 30000, 10000, 9000)}, 1000, true},
		{6, "something set aside of both kinds", []walletCoin{held("a", 30000, 10000, 9000), held("b", fifty, cvn("10"), 9100)}, 1000, true},
	}
	var answers []walletDatesAnswer
	for _, c := range cases {
		p := profiles[c.profile]
		walletOnProfile(t, p, func() {
			lines := describeCoinDates(walletSpendable(c.coins), c.height, c.known)
			if lines == nil {
				lines = []string{}
			}
			answers = append(answers, walletDatesAnswer{
				Profile: p.Name, Note: c.note, Coins: walletCoinsOrEmpty(c.coins), Height: c.height, HeightKnown: c.known, Lines: lines,
			})
		})
	}
	return answers
}

// ---------------------------------------------------------------------------
// The file
// ---------------------------------------------------------------------------

func TestWriteWalletAnswers(t *testing.T) {
	// The directory is asked for first: with none named there is nothing to
	// write, and the cases below are not run.
	answerKeyDir(t)
	profiles := walletProfiles(t)
	sender := answerKeyFor("wallet gift sender")
	answers := walletAnswers{
		Constants: walletConstants{
			CombineMaxTransfers: combineMaxTransfers, RenewHorizonBlocks: renewHorizonBlocks,
			RenewUrgentBlocks: renewUrgentBlocks, GiftShareSteps: giftShareSteps, TxMaxInputs: TxMaxInputs,
			MaxAmountUnits: MaxAmountUnits,
		},
		Profiles:      profiles,
		Key:           sender,
		Gifts:         walletGiftAnswers(t, profiles),
		Typed:         walletTypedAnswers(t, profiles),
		Words:         walletWordsAnswers(t, profiles),
		GiftTransfers: walletTransferAnswers(t, profiles, sender),
		CombinePlans:  walletCombineAnswers(t, profiles),
		RenewalPlans:  walletRenewalAnswers(t, profiles),
		Earliest:      walletEarliestAnswers(t),
		Away:          walletAwayAnswers(),
		Dates:         walletDatesAnswers(t, profiles),
	}
	t.Logf("gifts %d, typed %d, words %d, gift_transfers %d, combine_plans %d, renewal_plans %d, earliest %d, away %d, dates %d",
		len(answers.Gifts), len(answers.Typed), len(answers.Words), len(answers.GiftTransfers), len(answers.CombinePlans),
		len(answers.RenewalPlans), len(answers.Earliest), len(answers.Away), len(answers.Dates))
	writeAnswerFile(t, "wallet.json",
		"What the wallet's own sums and sentences say: what may be typed as a gift and what the two gift fields come to, the sentence shown before a gift is sent, the transfers with a gift that are built (their identifier, coins, outputs and fee, but not their signature, which differs every time) and refused, which coins are combined or renewed and in what groups, how a number of blocks is told to a person, and what a wallet says of its coins' seven-year dates. Every case names the profile of settings it was asked on; the figures of each profile are in the file. A list of coins made by a rule is written with the rule.",
		answers)
}
