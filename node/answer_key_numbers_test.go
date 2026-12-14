//go:build answerkey

package node

// THE ANSWER KEY: A NUMBER WRITTEN VERY LONG
//
// Like answer_key_test.go, this file is not part of the program and is built
// only when asked for by name. It writes down how this program reads a
// number with a fraction or an exponent out of a message, when the number
// is written at great length.
//
// A message has one such number: a transfer's size, which is not used and
// must be nought. It is not part of what is signed, so anybody can write it
// again on any sound transfer or block. Go's reader of numbers stops
// counting an exponent once it has reached 10,000, so a number such as
// 0.000...1e100000, which is one, is read as nought. A program that reads
// the same message must read it the same way (found by an outside review of
// the Rust version, 3 December 2026).
//
// To write the file:
//
//	CVN_ANSWER_KEY_DIR=FOLDER go test -tags answerkey -run TestWriteTheLongNumberAnswers -count=1 ./node/

import (
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"testing"
)

func TestWriteTheLongNumberAnswers(t *testing.T) {
	type numberAnswer struct {
		Note    string     `json:"note"`
		Number  []wirePart `json:"number"`  // the number as it is written, in pieces
		Length  int        `json:"length"`  // how many characters that is
		Outcome string     `json:"outcome"` // read, or refused
		Bits    string     `json:"bits"`    // the 64 bits of the number that was read, in hex
		Value   string     `json:"value"`   // the same, for a person to read
	}
	var answers []numberAnswer
	number := func(note string, parts ...wirePart) {
		text := string(wireBytes(parts))
		answer := numberAnswer{Note: note, Number: parts, Length: len(text), Outcome: "refused"}
		var transfer Transaction
		if err := decodeTransferFromPeer([]byte(`{"data_size_kb":`+text+`}`), &transfer); err == nil {
			answer.Outcome = "read"
			answer.Bits = fmt.Sprintf("%016x", math.Float64bits(transfer.DataSizeKB))
			answer.Value = fmt.Sprint(transfer.DataSizeKB)
		}
		answers = append(answers, answer)
	}
	noughts := func(count int) wirePart { return wireRepeat('0', count) }
	text := wireText

	// Short numbers, for comparison.
	for _, short := range []string{"0", "-0", "0.0", "1", "0.5", "1e-400", "1e400", "-1e400", "1e308", "1.7976931348623157e308", "1.7976931348623159e308", "4.9e-324", "2.4e-324", "2.5e-324", "1E5", "1e+5", "1e-5", "123456789012345678901234567890"} {
		number("written short: "+short, text(short))
	}

	// An exponent with noughts in front, and one of very many digits.
	for _, exponent := range []string{"0000000000000000000005", "00000000010000", "000000000100000", "0000000000000000000000000000000000000000308"} {
		number("an exponent with noughts in front: 1e"+exponent, text("1e"+exponent))
		number("an exponent with noughts in front: 1e-"+exponent, text("1e-"+exponent))
	}
	number("an exponent of 400 nines", text("1e"), wireRepeat('9', 400))
	number("an exponent of minus 400 nines", text("1e-"), wireRepeat('9', 400))
	number("nought with an exponent of 400 nines", text("0e"), wireRepeat('9', 400))
	number("nought with an exponent of minus 400 nines", text("0.0e-"), wireRepeat('9', 400))
	number("minus nought with an exponent of 100000", text("-0e100000"))
	number("a number of 100,000 nines", wireRepeat('9', 100000))
	number("nought, a point and 100,000 noughts", text("0."), noughts(100000))

	// Round every figure at which either reader stops counting an exponent.
	for _, e := range []int{4, 308, 400, 9999, 10000, 10001, 19999, 20000, 65535, 65536, 65537, 70000, 99999, 100000, 100001, 200000, 655360, 999999} {
		digits := fmt.Sprint(e)
		number("one with the exponent "+digits, text("1e"+digits))
		number("one with the exponent minus "+digits, text("1e-"+digits))
		number("one, written as a fraction with the exponent "+digits, text("0."), noughts(e-1), text("1e"+digits))
		number("one, written as a whole number with the exponent minus "+digits, text("1"), noughts(e), text("e-"+digits))
		number("one and a half, written as a fraction with the exponent "+digits, text("0."), noughts(e-1), text("15E+"+digits))
		number("minus one, written as a whole number with the exponent minus "+digits, text("-1"), noughts(e), text("e-"+digits))
		if e >= 400 {
			number("1e-400, written as a whole number with the exponent minus "+digits, text("1"), noughts(e-400), text("e-"+digits))
			number("1e300, written as a fraction with the exponent "+digits, text("0."), noughts(e-301), text("1e"+digits))
			number("1e-300, written as a whole number with the exponent minus "+digits, text("1"), noughts(e-300), text("e-"+digits))
			number("1e309, written as a fraction with the exponent "+digits, text("0."), noughts(e-310), text("1e"+digits))
		}
	}

	// A number written with more than 800 digits before its point.
	//
	// Go's reader of numbers looks first at a number's first 19 digits. When
	// those settle the answer it is done. When they do not, because the
	// number lies beside the half-way mark between two numbers the machine
	// can hold, it reads the number again into a store of 800 digits, and
	// then takes the point to stand after the 800th digit however many
	// digits there were. So such a number of 1,000 digits is read as one
	// 10^200 times smaller (found by a second review, 3 December 2026).
	//
	// The numbers here are made from half-way marks, worked out exactly: the
	// mark itself, a little above it and a little below it, written as whole
	// numbers of 700 to 5,000 digits with an exponent that makes up for the
	// length.
	halfWay := func(low float64) (digits string, point int) {
		const precision = 2400
		mark := new(big.Float).SetPrec(precision).SetFloat64(low)
		next := math.Nextafter(low, math.Inf(1))
		if math.IsInf(next, 1) {
			// Above the largest number there is the mark is half a step on.
			mark.Add(mark, new(big.Float).SetPrec(precision).SetMantExp(big.NewFloat(1), 970))
		} else {
			mark.Add(mark, new(big.Float).SetPrec(precision).SetFloat64(next))
			mark.Quo(mark, big.NewFloat(2))
		}
		written := mark.Text('f', 1100)
		whole, fraction, _ := strings.Cut(written, ".")
		fraction = strings.TrimRight(fraction, "0")
		all := strings.TrimLeft(whole+fraction, "0")
		if whole != "0" {
			return all, len(whole)
		}
		return all, -(len(fraction) - len(strings.TrimLeft(fraction, "0")))
	}
	for _, low := range []float64{0.92, 1, 0.1, 3, 1.0 / 3, 123456.789, 9007199254740992, 1e22, 6.02214076e23, 2.2250738585072014e-308, 5e-324, math.MaxFloat64} {
		mark, point := halfWay(low)
		name := fmt.Sprint(low)
		kinds := []struct{ what, digits string }{
			{"the half-way mark above " + name, mark},
			{"a little above the half-way mark above " + name, mark + "1"},
			{"a little below the half-way mark above " + name, mark[:len(mark)-1] + "49"},
		}
		for _, kind := range kinds {
			digits := kind.digits
			exponent := func(length int) wirePart { return text("e" + strconv.Itoa(point-length)) }
			for _, length := range []int{len(digits), 700, 799, 800, 801, 802, 1000, 5000} {
				if length < len(digits) || (length == len(digits) && length > 650) {
					continue
				}
				number(fmt.Sprintf("%s, as a whole number of %d digits", kind.what, length),
					text(digits), noughts(length-len(digits)), exponent(length))
			}
			if len(digits) > 790 {
				continue
			}
			number(kind.what+", as minus a whole number of 801 digits",
				text("-"+digits), noughts(801-len(digits)), exponent(801))
			for _, length := range []int{800, 801, 1000} {
				number(fmt.Sprintf("%s, with %d digits before the point and noughts after it", kind.what, length),
					text(digits), noughts(length-len(digits)), text(".000"), exponent(length))
				number(fmt.Sprintf("%s, with %d digits before the point and a one far after it", kind.what, length),
					text(digits), noughts(length-len(digits)), text(".0001"), exponent(length))
			}
			number(kind.what+", as a whole number of 1000 digits with a seven as its 901st",
				text(digits), noughts(900-len(digits)), text("7"), noughts(99), exponent(1000))
			number(kind.what+", as a fraction after 900 noughts",
				text("0."), noughts(900), text(digits), text("e"+strconv.Itoa(point+900)))
		}
	}

	// Twenty digits with exponents round the two figures at which Go's
	// reader answers without working the number out: too large to hold
	// above one, nought below the other.
	for _, e := range []int{-347, -346, -345, -344, -343, -342, 288, 289, 290, 291, 292} {
		for _, twenty := range []string{"98765432109876543211", "10000000000000000001", "17976931348623157081", "24703282292062327209", "49406564584124654418"} {
			digits := twenty + "e" + strconv.Itoa(e)
			number("twenty digits with an exponent: "+digits, text(digits))
		}
	}

	if len(answers) == 0 || !strings.Contains(answers[0].Note, "short") {
		t.Fatal("the tool made no answers")
	}
	writeAnswerFile(t, "long_numbers.json",
		"How a number with a fraction or an exponent is read out of a message when it is written at great length. Each number is the size of a transfer, in a message that holds nothing else.",
		map[string]any{"numbers": answers})
}
