//go:build answerkey

package node

// THE ANSWER KEY: RECOVERY WORDS AND THE SAVED KEY
//
// Like answer_key_test.go, this file is not part of the program and is built
// only when asked for by name. It writes down what this program does with a
// private key written in hex, with recovery words, and with a key saved
// under a password (recovery_words.go, and publicKeyFromPrivateKey in
// app.go): what a text is taken for, what words it gives, what refusal is
// worded how, and what the saved file holds and what is done with a file
// that someone edited.
//
// Only keys made up for this file are used (fixed hex, or the SHA-256 hash
// of a phrase written here). No real wallet file is read: the saved key
// goes into a temporary folder, with one round of PBKDF2 where a wallet
// makes 600,000. Nothing here reads the clock or rolls dice that show in the
// file: the salt and nonce of a saved key are random, so the answers hold
// only what does not change (the address, the method, the lengths and the
// shape of the file).
//
// A text that is plain printable ASCII is written as it is ("text"). Any
// other text, which may not be valid UTF-8, is written as the hex of its
// bytes ("text_hex").
//
// To write the file:
//
//	CVN_ANSWER_KEY_DIR=FOLDER go test -tags answerkey -run 'TestWriteTheRecoveryAnswers$' -count=1 ./node/

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	recoveryOrder      = "ffffffff00000000ffffffffffffffffbce6faada7179e84f3b9cac2fc632551"
	recoveryOrderBelow = "ffffffff00000000ffffffffffffffffbce6faada7179e84f3b9cac2fc632550"
	recoveryOrderAbove = "ffffffff00000000ffffffffffffffffbce6faada7179e84f3b9cac2fc632552"
	// The backslash, written so that no escape appears in this file.
	recoveryBackslash = "\x5c"
	// What a wallet says of a password that does not open the lock.
	recoveryWrongPassword = "that is not the password of the key saved on this computer"
)

// recoveryText is a text as a person typed it.
type recoveryText struct {
	Text    string `json:"text"`
	TextHex string `json:"text_hex,omitempty"`
}

func recoveryPlain(text string) bool {
	for i := 0; i < len(text); i++ {
		c := text[i]
		if !(c >= 0x20 && c <= 0x7e || c == '\n' || c == '\t' || c == '\r') {
			return false
		}
	}
	return true
}

func recoveryTextOf(text string) recoveryText {
	if recoveryPlain(text) {
		return recoveryText{Text: text}
	}
	return recoveryText{TextHex: hex.EncodeToString([]byte(text))}
}

func recoveryPhraseKey(phrase string) string {
	sum := sha256.Sum256([]byte(phrase))
	return hex.EncodeToString(sum[:])
}

// recoveryDefaultFile is where the program keeps a saved key unless told
// otherwise. The program's refusals name the file by the variable, so with
// the temporary file in place they show its path; here they are written as
// they are with the file in its usual place.
var recoveryDefaultFile = "wallet_key.json"

func recoveryError(err error) string {
	return strings.ReplaceAll(answerError(err), savedKeyFile, recoveryDefaultFile)
}

// recoveryTry runs something and gives what it panicked with, if it did. A
// panic is an answer too.
func recoveryTry(do func()) (panicked string) {
	defer func() {
		if r := recover(); r != nil {
			panicked = fmt.Sprint(r)
		}
	}()
	do()
	return ""
}

type recoveryKeyAnswer struct {
	Note string `json:"note"`
	recoveryText
	Bytes       string `json:"bytes"`
	BytesError  string `json:"bytes_error"`
	Words       string `json:"words"`
	WordsError  string `json:"words_error"`
	Public      string `json:"public"`
	PublicError string `json:"public_error"`
	Panic       string `json:"panic,omitempty"`
}

type recoveryWordsAnswer struct {
	Note string `json:"note"`
	recoveryText
	Key   string `json:"key"`
	Error string `json:"error"`
	Panic string `json:"panic,omitempty"`
}

// recoveryTypedAnswer is what signingKeyFrom gives for a text.
type recoveryTypedAnswer struct {
	Note string `json:"note"`
	recoveryText
	Private string `json:"private"`
	Public  string `json:"public"`
	Error   string `json:"error"`
	Panic   string `json:"panic,omitempty"`
}

type recoverySavedAnswer struct {
	Note     string       `json:"note"`
	Key      string       `json:"key"`
	Password recoveryText `json:"password"`
	// What the file holds that does not change from run to run.
	Address            string `json:"address"`
	Method             string `json:"method"`
	Rounds             int    `json:"rounds"`
	SaltHexLength      int    `json:"salt_hex_length"`
	NonceHexLength     int    `json:"nonce_hex_length"`
	LockedKeyHexLength int    `json:"locked_key_hex_length"`
	About              string `json:"about"`
	// The file with its salt, nonce and locked key written as SALT, NONCE
	// and LOCKED.
	Shape    string                `json:"shape"`
	Found    bool                  `json:"found"`
	Attempts []recoveryTypedAnswer `json:"attempts"`
}

type recoverySaveAnswer struct {
	Note     string       `json:"note"`
	Key      string       `json:"key"`
	Password recoveryText `json:"password"`
	Address  string       `json:"address"`
	Error    string       `json:"error"`
	Wrote    bool         `json:"wrote"`
	Panic    string       `json:"panic,omitempty"`
}

type recoveryMarshalAnswer struct {
	Note       string `json:"note"`
	About      string `json:"about"`
	Address    string `json:"address"`
	Method     string `json:"method"`
	Rounds     int    `json:"rounds"`
	Salt       string `json:"salt"`
	Nonce      string `json:"nonce"`
	LockedKey  string `json:"locked_key"`
	WrittenHex string `json:"written_hex"`
}

type recoveryFileAnswer struct {
	Note string `json:"note"`
	recoveryText
	NoFile bool `json:"no_file"`
	// What readSavedKey makes of it.
	Found     bool   `json:"found"`
	Address   string `json:"address"`
	Method    string `json:"method"`
	Rounds    int    `json:"rounds"`
	Salt      string `json:"salt"`
	Nonce     string `json:"nonce"`
	LockedKey string `json:"locked_key"`
	// What openSavedKey("some password") gives: its error, or nothing if it
	// opened.
	Error  string `json:"error"`
	Opened bool   `json:"opened"`
	// Whether the lock itself was tried, which is the last thing done.
	ReachedLock bool `json:"reached_lock"`
	// What signingKeyFrom("some password") gives with this file in place.
	TypedSkipped bool   `json:"typed_skipped"`
	TypedPrivate string `json:"typed_private"`
	TypedPublic  string `json:"typed_public"`
	TypedError   string `json:"typed_error"`
	Panic        string `json:"panic,omitempty"`
}

type recoveryAnswers struct {
	Keys     []recoveryKeyAnswer     `json:"keys"`
	Words    []recoveryWordsAnswer   `json:"words"`
	Typed    []recoveryTypedAnswer   `json:"typed"`
	Saved    []recoverySavedAnswer   `json:"saved"`
	Saves    []recoverySaveAnswer    `json:"saves"`
	Marshals []recoveryMarshalAnswer `json:"marshals"`
	Files    []recoveryFileAnswer    `json:"files"`
}

// ---------------------------------------------------------------------------
// keys
// ---------------------------------------------------------------------------

func recoveryKeyAnswerFor(note, text string) recoveryKeyAnswer {
	answer := recoveryKeyAnswer{Note: note, recoveryText: recoveryTextOf(text)}
	answer.Panic = recoveryTry(func() {
		raw, err := privateKeyBytes(text)
		answer.Bytes, answer.BytesError = hex.EncodeToString(raw), recoveryError(err)
		words, err := recoveryWordsFromKey(text)
		answer.Words, answer.WordsError = words, recoveryError(err)
		public, err := publicKeyFromPrivateKey(text)
		answer.Public, answer.PublicError = public, recoveryError(err)
	})
	return answer
}

func recoveryKeyAnswers() []recoveryKeyAnswer {
	nbsp, emsp, nel, zwsp := "\xc2\xa0", "\xe2\x80\x83", "\xc2\x85", "\xe2\x80\x8b"
	zeros := strings.Repeat("0", 64)
	cases := []struct{ note, text string }{
		{"the key 1 as 1", "1"},
		{"the key 1 as 01", "01"},
		{"the key 1 as 0001", "0001"},
		{"the key 1 as 64 digits", zeros[:63] + "1"},
		{"the key 1 as 62 digits", zeros[:61] + "1"},
		{"the key 1 as 63 digits", zeros[:62] + "1"},
		{"the key 255 as ff", "ff"},
		{"the key 255 as 0ff", "0ff"},
		{"the key 255 as 00ff", "00ff"},
		{"the key 255 as 62 noughts then ff", zeros[:62] + "ff"},
		{"the key 255 in capitals, 64 digits", zeros[:62] + "FF"},
		{"a short key with its noughts in front, 56 digits", strings.Repeat("0", 8) + strings.Repeat("7a", 28)},
		{"a key of 62 digits that begins with a nought byte", "00" + strings.Repeat("7a", 31)},
		{"a key of 63 digits", "0" + strings.Repeat("7a3", 21)},
		{"a key of 60 digits", "0000" + strings.Repeat("7a", 30)},
		{"a key of 3 digits", "abc"},
		{"a key of 5 digits", "12345"},
		{"a key of 15 digits", "123456789abcdef"},
		{"a key of 63 digits, odd", strings.Repeat("f", 63)},
		{"capitals", "ABCDEF"},
		{"mixed capitals", "aBcD"},
		{"a whole key in capitals", strings.ToUpper(strings.Repeat("7a", 32))},
		{"a whole key in small letters", strings.Repeat("7a", 32)},
		{"a space round a key", " 1 "},
		{"line feeds round a key", "\n1\n"},
		{"a tab and a carriage return and a line feed round a key", "\t01\r\n"},
		{"a vertical tab and a form feed round a key", "\x0b1\x0c"},
		{"a no-break space round a key", nbsp + "1" + nbsp},
		{"an em space round a key", emsp + "ff" + emsp},
		{"a next-line character round a key", nel + "ff" + nel},
		{"a zero-width space round a key, which is not blank space", zwsp + "ff"},
		{"a space inside a key", "12 34"},
		{"a line feed inside a key", "12\n34"},
		{"a whole key with a space round it", " " + strings.Repeat("7a", 32) + " "},
		{"a whole key of 65 digits with a space round it", " " + zeros[:1] + strings.Repeat("7a", 32) + " "},
		{"the empty text", ""},
		{"blank space only", " \t\n"},
		{"one space", " "},
		{"65 digits", "1" + zeros},
		{"65 digits that begin with a nought", "0" + strings.Repeat("7a", 32)},
		{"66 digits that begin with 00", "00" + strings.Repeat("7a", 32)},
		{"66 digits, 33 bytes", "01" + zeros},
		{"68 digits", "0000" + strings.Repeat("7a", 32)},
		{"letters that are no digits", "xyz"},
		{"a g in a key", "g1"},
		{"a 0x in front", "0x01"},
		{"a minus sign", "-1"},
		{"a plus sign", "+1"},
		{"a key with a g at its end", strings.Repeat("7a", 31) + "7g"},
		{"a word", "password1"},
		{"a full-width digit", "\xef\xbc\x91"},
		{"a letter with an accent", "\xc3\xa9"},
		{"a byte that is not text", "\xff"},
		{"a byte that is not text after a key", "01\xff"},
		{"a key of all noughts as 0", "0"},
		{"a key of all noughts as 00", "00"},
		{"a key of all noughts as 64 digits", zeros},
		{"a key of all noughts as 63 digits", zeros[:63]},
		{"the order of the curve", recoveryOrder},
		{"the order of the curve in capitals", strings.ToUpper(recoveryOrder)},
		{"one below the order of the curve", recoveryOrderBelow},
		{"one above the order of the curve", recoveryOrderAbove},
		{"2 to the power 256, less one", strings.Repeat("f", 64)},
		{"2 to the power 255", "8" + zeros[:63]},
		{"2 to the power 255, less one", "7" + strings.Repeat("f", 63)},
		{"the key 2", "2"},
		{"the key 7f repeated", strings.Repeat("7f", 32)},
		{"the key 80 repeated", strings.Repeat("80", 32)},
		{"the key of all ones", strings.Repeat("ff", 32)},
		{"the key 5c repeated", strings.Repeat("5c", 32)},
		{"the key 3d repeated", strings.Repeat("3d", 32)},
		{"the BIP39 test key 68a79e", "68a79eaca2324873eacc50cb9c6eca8cc68ea5d936f98787c60c7ebc74e6ce7c"},
	}
	var answers []recoveryKeyAnswer
	for _, one := range cases {
		answers = append(answers, recoveryKeyAnswerFor(one.note, one.text))
	}
	for n := 1; n <= 20; n++ {
		answers = append(answers, recoveryKeyAnswerFor(fmt.Sprintf("the SHA-256 of the phrase 'recovery answers %d'", n), recoveryPhraseKey(fmt.Sprintf("recovery answers %d", n))))
	}
	return answers
}

// ---------------------------------------------------------------------------
// words
// ---------------------------------------------------------------------------

func recoveryWordsAnswerFor(note, text string) recoveryWordsAnswer {
	answer := recoveryWordsAnswer{Note: note, recoveryText: recoveryTextOf(text)}
	answer.Panic = recoveryTry(func() {
		key, err := keyFromRecoveryWords(text)
		answer.Key, answer.Error = key, recoveryError(err)
	})
	return answer
}

func recoveryReplaced(list []string, place int, word string) []string {
	out := append([]string{}, list...)
	out[place] = word
	return out
}

func recoverySwapped(list []string, a, b int) []string {
	out := append([]string{}, list...)
	out[a], out[b] = out[b], out[a]
	return out
}

func recoveryWordsOf(t *testing.T, key string) []string {
	t.Helper()
	words, err := recoveryWordsFromKey(key)
	if err != nil {
		t.Fatalf("set-up: the words of %s: %v", key, err)
	}
	return strings.Fields(words)
}

func recoveryWordsAnswers(t *testing.T) []recoveryWordsAnswer {
	var answers []recoveryWordsAnswer
	add := func(note, text string) {
		answers = append(answers, recoveryWordsAnswerFor(note, text))
	}
	nbsp, emsp, nel, zwsp := "\xc2\xa0", "\xe2\x80\x83", "\xc2\x85", "\xe2\x80\x8b"
	sources := []struct{ name, key string }{
		{"key 1", "1"},
		{"phrase 1", recoveryPhraseKey("recovery answers 1")},
		{"phrase 2", recoveryPhraseKey("recovery answers 2")},
		{"phrase 3", recoveryPhraseKey("recovery answers 3")},
		{"key 7f repeated", strings.Repeat("7f", 32)},
	}
	for index, source := range sources {
		list := recoveryWordsOf(t, source.key)
		words := strings.Join(list, " ")
		name := source.name + ": "
		join := func(separator string) string { return strings.Join(list, separator) }
		add(name+"as it is", words)
		add(name+"in capitals", strings.ToUpper(words))
		titled := make([]string, len(list))
		alternate := make([]string, len(list))
		for i, word := range list {
			titled[i] = strings.ToUpper(word[:1]) + word[1:]
			alternate[i] = word
			if i%2 == 1 {
				alternate[i] = strings.ToUpper(word)
			}
		}
		add(name+"each word with a capital", strings.Join(titled, " "))
		add(name+"every other word in capitals", strings.Join(alternate, " "))
		add(name+"several spaces between", join("   "))
		add(name+"tabs between", join("\t"))
		add(name+"line feeds between", join("\n"))
		add(name+"carriage returns and line feeds between", join("\r\n"))
		add(name+"a vertical tab and a form feed between", join("\x0b\x0c"))
		add(name+"mixed blank space between", join(" \t\n "))
		add(name+"blank space round them", " \t\n"+words+"\n\t ")
		add(name+"a no-break space between the first two", list[0]+nbsp+strings.Join(list[1:], " "))
		add(name+"a no-break space round them", nbsp+words+nbsp)
		add(name+"an em space between the last two", strings.Join(list[:23], " ")+emsp+list[23])
		add(name+"a next-line character between the first two", list[0]+nel+strings.Join(list[1:], " "))
		add(name+"a zero-width space between the first two, which is not blank space", list[0]+zwsp+strings.Join(list[1:], " "))
		add(name+"23 words", strings.Join(list[:23], " "))
		add(name+"25 words", words+" "+list[0])
		add(name+"one word", list[0])
		add(name+"misspelt in the first place", strings.Join(recoveryReplaced(list, 0, "covenent"), " "))
		add(name+"misspelt in the middle", strings.Join(recoveryReplaced(list, 11, "covenent"), " "))
		add(name+"misspelt in the last place", strings.Join(recoveryReplaced(list, 23, "covenent"), " "))
		add(name+"a word that is not English", strings.Join(recoveryReplaced(list, 6, "bonjour"), " "))
		add(name+"a word and a full stop", strings.Join(recoveryReplaced(list, 6, list[6]+"."), " "))
		add(name+"words joined by commas", join(", "))
		add(name+"words joined by hyphens", join("-"))
		add(name+"words with no space between", join(""))
		add(name+"a word cut short", strings.Join(recoveryReplaced(list, 3, list[3][:len(list[3])-1]), " "))
		add(name+"two words swapped, the first two", strings.Join(recoverySwapped(list, 0, 1), " "))
		add(name+"two words swapped, the tenth and the twentieth", strings.Join(recoverySwapped(list, 9, 19), " "))
		add(name+"two words swapped, the last two", strings.Join(recoverySwapped(list, 22, 23), " "))
		add(name+"two words swapped, the first and the last", strings.Join(recoverySwapped(list, 0, 23), " "))
		for _, word := range []string{"zoo", "abandon", "art", "legal", "zone", "access"} {
			add(name+"the last word replaced by "+word, strings.Join(recoveryReplaced(list, 23, word), " "))
			add(name+"the first word replaced by "+word, strings.Join(recoveryReplaced(list, 0, word), " "))
		}
		add(name+"a bad word first and a bad word third", strings.Join(recoveryReplaced(recoveryReplaced(list, 2, "xx"), 0, "yy"), " "))
		add(name+"a bad word in the twelfth place and in the last", strings.Join(recoveryReplaced(recoveryReplaced(list, 11, "xx"), 23, "yy"), " "))
		// A capital dotted I, which Go's ToLower turns into a plain i, and
		// the Kelvin sign, which it turns into a k.
		dotted := "\xc4\xb0"
		for place, word := range list {
			if strings.Contains(word, "i") {
				add(name+"a capital dotted I in place of the first i of word "+fmt.Sprint(place+1), strings.Join(recoveryReplaced(list, place, strings.Replace(word, "i", dotted, 1)), " "))
				add(name+"a capital dotted I in place of every i of word "+fmt.Sprint(place+1), strings.Join(recoveryReplaced(list, place, strings.ReplaceAll(word, "i", dotted)), " "))
				break
			}
		}
		for place, word := range list {
			if strings.Contains(word, "k") {
				add(name+"a Kelvin sign in place of the first k of word "+fmt.Sprint(place+1), strings.Join(recoveryReplaced(list, place, strings.Replace(word, "k", "\xe2\x84\xaa", 1)), " "))
				break
			}
		}
		for place, word := range list {
			if strings.Contains(word, "s") {
				add(name+"a long s in place of the first s of word "+fmt.Sprint(place+1), strings.Join(recoveryReplaced(list, place, strings.Replace(word, "s", "\xc5\xbf", 1)), " "))
				break
			}
		}
		add(name+"every i written as a capital dotted I", strings.ReplaceAll(words, "i", dotted))
		if index == 0 {
			// The refusal shows the word with Go's %q quoting.
			for _, odd := range []struct{ note, word string }{
				{"a double quote", "ab\"c"},
				{"a backslash", "ab" + recoveryBackslash + "c"},
				{"a backslash and a quote", recoveryBackslash + "\""},
				{"a byte 0x01", "ab\x01c"},
				{"a byte 0x1b", "ab\x1bc"},
				{"a byte 0x7f", "ab\x7fc"},
				{"a single quote", "ab'c"},
				{"a percent sign", "ab%c"},
				{"a letter with an accent, as in cafe", "caf\xc3\xa9"},
				{"a capital letter with an accent", "\xc3\x89cole"},
				{"a zero-width space inside a word", "ab" + zwsp + "c"},
				{"a soft hyphen inside a word", "ab\xc2\xadc"},
				{"a byte-order mark inside a word", "ab\xef\xbb\xbfc"},
				{"a private-use character", "ab\xee\x80\x80c"},
				{"an emoji", "ab\xf0\x9f\x98\x80"},
				{"a combining accent", "ab\xcc\x81c"},
				{"a character that has no meaning yet, U+0378", "ab\xcd\xb8c"},
				{"a right-to-left override", "ab\xe2\x80\xaec"},
				{"a tag character", "ab\xf3\xa0\x80\x81c"},
				{"a byte that is not text", "ab\xffc"},
				{"a lone byte e9", "\xe9"},
				{"a very long word", strings.Repeat("a", 300)},
				{"a Greek capital sigma", "\xce\xa3\xce\xa3"},
				{"a Cherokee letter", "\xe1\x8e\xa0"},
				{"a titlecase letter", "\xc7\x85"},
				{"a German sharp s in capitals", "\xe1\xba\x9e"},
			} {
				add(name+"a word with "+odd.note+" in the fourth place", strings.Join(recoveryReplaced(list, 3, odd.word), " "))
			}
			add(name+"a word with a double quote in the first place", strings.Join(recoveryReplaced(list, 0, "\"a"), " "))
			add(name+"a word with a double quote in the last place", strings.Join(recoveryReplaced(list, 23, "a\""), " "))
			add(name+"a line feed in the middle of the set, as typed on two lines", strings.Join(list[:12], " ")+"\n"+strings.Join(list[12:], " "))
			add(name+"the words twice over", words+" "+words)
		}
		if index == 1 {
			// Every word of the list in the last place: exactly eight are
			// taken, and only one of them is the right word.
			for number, word := range recoveryWordList {
				add(fmt.Sprintf("%s: word %d of the list in the last place", name, number+1), strings.Join(recoveryReplaced(list, 23, word), " "))
			}
		}
	}

	// The same word over and over.
	for _, word := range []string{"abandon", "zoo", "legal", "ability", "art"} {
		add("the word "+word+" 24 times", strings.TrimSpace(strings.Repeat(word+" ", 24)))
	}
	add("abandon 23 times and then art", strings.TrimSpace(strings.Repeat("abandon ", 23))+" art")
	add("abandon 23 times and then about", strings.TrimSpace(strings.Repeat("abandon ", 23))+" about")
	add("abandon 22 times and then art twice", strings.TrimSpace(strings.Repeat("abandon ", 22))+" art art")
	add("24 words that are not words", strings.TrimSpace(strings.Repeat("ab ", 24)))
	add("24 numbers", strings.TrimSpace(strings.Repeat("12 ", 24)))
	add("the empty text", "")
	add("blank space only", " \t\n ")
	add("a key in hex", recoveryPhraseKey("recovery answers 1"))
	add("a word that is all hex digits", "face")

	// The published BIP39 test values of the Go test
	// TestRecoveryWordsMatchThePublishedValues.
	for _, key := range []string{
		"0000000000000000000000000000000000000000000000000000000000000000",
		"7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f",
		"8080808080808080808080808080808080808080808080808080808080808080",
		"ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff",
		"68a79eaca2324873eacc50cb9c6eca8cc68ea5d936f98787c60c7ebc74e6ce7c",
	} {
		words, err := recoveryWordsFromKey(key)
		if err != nil {
			t.Fatalf("set-up: the published key %s: %v", key, err)
		}
		add("the published words of "+key, words)
		add("the published words of "+key+", in capitals", strings.ToUpper(words))
		add("the published words of "+key+", one short", strings.Join(strings.Fields(words)[:23], " "))
	}
	// The published test value of the Go test, as it is written there.
	add("the published words of 7f repeated, as the Go test writes them",
		"legal winner thank year wave sausage worth useful legal winner thank year wave sausage worth useful legal winner thank year wave sausage worth title")
	add("the published words of 80 repeated, as the Go test writes them",
		"letter advice cage absurd amount doctor acoustic avoid letter advice cage absurd amount doctor acoustic avoid letter advice cage absurd amount doctor acoustic bless")
	return answers
}

// ---------------------------------------------------------------------------
// what is typed
// ---------------------------------------------------------------------------

func recoveryTypedAnswerFor(note, text string) recoveryTypedAnswer {
	answer := recoveryTypedAnswer{Note: note, recoveryText: recoveryTextOf(text)}
	answer.Panic = recoveryTry(func() {
		private, public, err := signingKeyFrom(text)
		answer.Private, answer.Public, answer.Error = private, public, recoveryError(err)
	})
	return answer
}

func recoveryTypedAnswers(t *testing.T) []recoveryTypedAnswer {
	_ = os.Remove(savedKeyFile)
	if _, found := readSavedKey(); found {
		t.Fatal("set-up: a saved key is in place")
	}
	var answers []recoveryTypedAnswer
	add := func(note, text string) {
		answers = append(answers, recoveryTypedAnswerFor(note, text))
	}
	key := recoveryPhraseKey("recovery answers 1")
	list := recoveryWordsOf(t, key)
	words := strings.Join(list, " ")
	// A last word that makes the check fail.
	badCheck := ""
	for _, word := range recoveryWordList {
		tried := strings.Join(recoveryReplaced(list, 23, word), " ")
		if _, err := keyFromRecoveryWords(tried); err != nil && strings.Contains(err.Error(), "do not belong") {
			badCheck = tried
			break
		}
	}
	if badCheck == "" {
		t.Fatal("set-up: no last word fails the check")
	}
	zeros := strings.Repeat("0", 64)

	add("the empty text", "")
	add("blank space only", " \t\n")
	add("24 good words", words)
	add("24 good words, with blank space round them and capitals", "  "+strings.ToUpper(strings.Replace(words, " ", "  \n ", 5))+" ")
	add("24 words with a bad check", badCheck)
	add("24 words with a bad word", strings.Join(recoveryReplaced(list, 4, "covenent"), " "))
	add("24 words that are no words", strings.TrimSpace(strings.Repeat("ab ", 24)))
	add("24 words that are all hex digits, which are no words", strings.TrimSpace(strings.Repeat("dead ", 24)))
	add("two words", "correct horse")
	for _, count := range []int{1, 2, 12, 23} {
		add(fmt.Sprintf("%d words of a key", count), strings.Join(list[:count], " "))
	}
	add("25 words", words+" "+list[0])
	add("48 words", words+" "+words)
	add("a key of 64 digits", key)
	add("a key of 64 digits with a line feed round it", "\n"+key+"\n")
	add("a key of 64 digits in capitals", strings.ToUpper(key))
	add("the key 1", "1")
	add("the key 1, as 64 digits", zeros[:63]+"1")
	add("a short key, 19841207", "19841207")
	add("a short key in capitals", "ABCDEF")
	add("a key of 62 digits", "00"+strings.Repeat("7a", 31))
	add("a key of 63 digits", "0"+strings.Repeat("7a3", 21))
	add("a key of 56 digits", strings.Repeat("0", 8)+strings.Repeat("7a", 28))
	add("65 hex digits", "1"+zeros)
	add("66 hex digits", "01"+zeros)
	add("a text that is no hex and one word", "password1")
	add("a text that is no hex and one word, hunter2!", "hunter2!")
	add("a text that is no hex and one word, correct", "correct")
	add("one word of the list that is all hex digits", "face")
	add("one word of the list", "abandon")
	add("hex with blank space round it", " \t"+key+" \n")
	add("hex with a space inside it", "12 34")
	add("hex with a g at the end", key[:63]+"g")
	add("0x in front of a key", "0x"+key[:62])
	add("a key with a no-break space round it", "\xc2\xa0"+key+"\xc2\xa0")
	add("a key at the order of the curve", recoveryOrder)
	add("a key one below the order of the curve", recoveryOrderBelow)
	add("a key one above the order of the curve", recoveryOrderAbove)
	add("a key of 2 to the power 256, less one", strings.Repeat("f", 64))
	add("the key of all noughts, 64 digits", zeros)
	add("the key of all noughts, 1 digit", "0")
	add("the key 2", "2")
	add("the key 7f repeated", strings.Repeat("7f", 32))
	add("a byte that is not text", "\xff")
	add("a word with an accent, 24 times", strings.TrimSpace(strings.Repeat("caf\xc3\xa9 ", 24)))
	add("24 words with a no-break space between them", strings.Join(list, "\xc2\xa0"))
	add("24 words with a zero-width space between them", strings.Join(list, "\xe2\x80\x8b"))
	for _, vector := range []string{
		"0000000000000000000000000000000000000000000000000000000000000000",
		"ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff",
	} {
		published, _ := recoveryWordsFromKey(vector)
		add("the published words of "+vector[:4]+" repeated", published)
	}
	return answers
}

// ---------------------------------------------------------------------------
// a saved key
// ---------------------------------------------------------------------------

func recoveryAttempts(t *testing.T, savedKeyHex, password string) []recoveryTypedAnswer {
	t.Helper()
	other := recoveryPhraseKey("recovery answers other wallet")
	otherList := recoveryWordsOf(t, other)
	ownList := recoveryWordsOf(t, savedKeyHex)
	texts := []struct{ note, text string }{
		{"the password", password},
		{"the password with blank space round it", " \t" + password + "\n "},
		{"the password with a character added", password + "!"},
		{"the password with a character in front", "x" + password},
		{"the password in capitals", strings.ToUpper(password)},
		{"the password with its first character left off", string([]rune(password)[1:])},
		{"the password with its last character left off", string([]rune(password)[:len([]rune(password))-1])},
		{"a wrong password of 56 hex digits", strings.Repeat("ab12", 14)},
		{"a wrong password of 60 hex digits", strings.Repeat("ab12", 15)},
		{"a wrong password of 64 hex digits", strings.Repeat("ab12", 16)},
		{"a wrong password of 64 hex digits, in capitals", strings.ToUpper(strings.Repeat("ab12", 16))},
		{"a wrong password of 55 hex digits", strings.Repeat("ab12", 13) + "ab1"},
		{"a wrong password of 57 hex digits", strings.Repeat("ab12", 14) + "a"},
		{"a wrong password of 63 hex digits", strings.Repeat("ab12", 15) + "ab1"},
		{"a wrong password of 65 hex digits", "1" + strings.Repeat("0", 64)},
		{"a wrong password of 66 hex digits", "01" + strings.Repeat("0", 64)},
		{"a wrong password of 8 digits", "19841208"},
		{"a wrong password of 8 hex digits", "deadbeef"},
		{"a wrong password of 32 hex digits", strings.Repeat("ab12", 8)},
		{"a wrong password of a few letters", "wrong"},
		{"a wrong password of two words", "correct horse"},
		{"a wrong password of 56 digits with blank space round it", "  " + strings.Repeat("ab12", 14) + "\n"},
		{"the 24 words of another key", strings.Join(otherList, " ")},
		{"the 24 words of the saved key", strings.Join(ownList, " ")},
		{"the 24 words of the saved key, in capitals", strings.ToUpper(strings.Join(ownList, " "))},
		{"23 words of another key", strings.Join(otherList[:23], " ")},
		{"25 words of another key", strings.Join(otherList, " ") + " abandon"},
		{"24 words with a bad word", strings.Join(recoveryReplaced(otherList, 7, "covenent"), " ")},
		{"the saved key's own hex", savedKeyHex},
		{"the saved key's own hex, without its noughts in front", strings.TrimLeft(savedKeyHex, "0")},
		{"the saved key's own hex, in capitals", strings.ToUpper(savedKeyHex)},
		{"another key's hex, 64 digits", other},
		{"another key at the order of the curve", recoveryOrder},
		{"another key above the order of the curve", recoveryOrderAbove},
		{"the key of all noughts, 64 digits", strings.Repeat("0", 64)},
		{"the empty text", ""},
		{"blank space only", " \n\t"},
		{"a byte that is not text", "\xff"},
	}
	var answers []recoveryTypedAnswer
	for _, one := range texts {
		answers = append(answers, recoveryTypedAnswerFor(one.note, one.text))
	}
	return answers
}

func recoverySavedAnswers(t *testing.T) []recoverySavedAnswer {
	var answers []recoverySavedAnswer
	cases := []struct{ note, key, password string }{
		{"an ordinary password", recoveryPhraseKey("recovery answers saved 1"), "correct horse battery"},
		{"a password of 64 hex digits", strings.Repeat("3d", 32), strings.Repeat("ab12", 16)},
		{"a password of 56 hex digits", strings.Repeat("3d", 32), strings.Repeat("ab12", 14)},
		{"a password of 32 hex digits", strings.Repeat("3d", 32), strings.Repeat("ab12", 8)},
		{"a password of 8 digits", strings.Repeat("3d", 32), "19841207"},
		{"a password with blank space round it", recoveryPhraseKey("recovery answers saved 2"), "  spaced password \n"},
		{"a password of exactly 8 characters", recoveryPhraseKey("recovery answers saved 3"), "abcdefgh"},
		{"a password of 8 bytes that are 4 letters", recoveryPhraseKey("recovery answers saved 4"), "\xc3\xa9\xc3\xa9\xc3\xa9\xc3\xa9"},
		{"a password with accents", recoveryPhraseKey("recovery answers saved 5"), "caf\xc3\xa9 au lait"},
		{"a key that begins with noughts, saved as 62 digits", "00" + strings.Repeat("7a", 31), "correct horse battery"},
		{"the key 1, saved as 1", "1", "correct horse battery"},
		{"a key saved with capitals", strings.ToUpper(recoveryPhraseKey("recovery answers saved 6")), "correct horse battery"},
		{"a password that is 24 words of another key", recoveryPhraseKey("recovery answers saved 7"), strings.Join(recoveryWordsOf(t, recoveryPhraseKey("recovery answers other wallet")), " ")},
		{"a password that is 24 words of the key itself", recoveryPhraseKey("recovery answers saved 8"), strings.Join(recoveryWordsOf(t, recoveryPhraseKey("recovery answers saved 8")), " ")},
		{"a password that is one word", recoveryPhraseKey("recovery answers saved 9"), "abandonment"},
		{"a password of two words", recoveryPhraseKey("recovery answers saved 10"), "correct horse"},
		{"a password with a double quote in it", recoveryPhraseKey("recovery answers saved 11"), "pass\"word<&>1"},
		{"a long password", recoveryPhraseKey("recovery answers saved 12"), strings.Repeat("long password ", 20)},
	}
	for _, one := range cases {
		_ = os.Remove(savedKeyFile)
		address, err := saveKeyWithPassword(one.key, one.password)
		if err != nil {
			t.Fatalf("set-up: %s: %v", one.note, err)
		}
		data, err := os.ReadFile(savedKeyFile)
		if err != nil {
			t.Fatal(err)
		}
		var record savedKey
		if err := json.Unmarshal(data, &record); err != nil {
			t.Fatalf("set-up: %s: the file is not JSON: %v", one.note, err)
		}
		shape := string(data)
		for _, secret := range []struct{ value, mark string }{{record.Salt, "SALT"}, {record.Nonce, "NONCE"}, {record.LockedKey, "LOCKED"}} {
			if strings.Count(shape, secret.value) != 1 {
				t.Fatalf("set-up: %s: %s is not found once in the file", one.note, secret.mark)
			}
			shape = strings.Replace(shape, secret.value, secret.mark, 1)
		}
		_, found := readSavedKey()
		answer := recoverySavedAnswer{
			Note: one.note, Key: one.key, Password: recoveryTextOf(one.password),
			Address: address, Method: record.Method, Rounds: record.Rounds,
			SaltHexLength: len(record.Salt), NonceHexLength: len(record.Nonce), LockedKeyHexLength: len(record.LockedKey),
			About: record.About, Shape: shape, Found: found,
		}
		if record.Address != address {
			t.Fatalf("set-up: %s: the file's address is not the one given back", one.note)
		}
		answer.Attempts = recoveryAttempts(t, one.key, one.password)
		answers = append(answers, answer)
	}
	_ = os.Remove(savedKeyFile)
	return answers
}

func recoverySaveAnswers() []recoverySaveAnswer {
	var answers []recoverySaveAnswer
	zeros := strings.Repeat("0", 64)
	good := recoveryPhraseKey("recovery answers saved 1")
	add := func(note, key, password string) {
		_ = os.Remove(savedKeyFile)
		answer := recoverySaveAnswer{Note: note, Key: key, Password: recoveryTextOf(password)}
		answer.Panic = recoveryTry(func() {
			address, err := saveKeyWithPassword(key, password)
			answer.Address, answer.Error = address, recoveryError(err)
		})
		_, statErr := os.Stat(savedKeyFile)
		answer.Wrote = statErr == nil
		answers = append(answers, answer)
		_ = os.Remove(savedKeyFile)
	}
	for _, password := range []struct{ note, text string }{
		{"no password", ""},
		{"a password of 1 character", "a"},
		{"a password of 5 characters", "short"},
		{"a password of 7 characters", "abcdefg"},
		{"a password of 8 characters", "abcdefgh"},
		{"a password of 9 characters", "abcdefghi"},
		{"a password of 7 spaces", "       "},
		{"a password of 8 spaces", "        "},
		{"a password of 7 letters in 8 bytes", "caf\xc3\xa9abc"},
		{"a password of 4 letters in 8 bytes", "\xc3\xa9\xc3\xa9\xc3\xa9\xc3\xa9"},
		{"a password of 3 letters in 6 bytes", "\xc3\xa9\xc3\xa9\xc3\xa9"},
		{"a password of 7 bytes, 3 letters and a letter", "\xc3\xa9\xc3\xa9\xc3\xa9a"},
		{"a password of one emoji, 4 bytes", "\xf0\x9f\x98\x80"},
		{"a password of two emoji, 8 bytes", "\xf0\x9f\x98\x80\xf0\x9f\x98\x80"},
		{"a password of 8 bytes that are not text", "\xff\xfe\xfd\xfc\xfb\xfa\xf9\xf8"},
	} {
		add(password.note, good, password.text)
	}
	for _, key := range []struct{ note, text string }{
		{"the key 1", "1"},
		{"the key 1 as 01", "01"},
		{"the key 1 as 64 digits", zeros[:63] + "1"},
		{"a key of 3 digits", "abc"},
		{"a key in capitals", "ABCDEF"},
		{"a key with blank space round it", " \t" + good + "\n "},
		{"a whole key in capitals", strings.ToUpper(good)},
		{"a key of 62 digits", "00" + strings.Repeat("7a", 31)},
		{"the empty key", ""},
		{"a key that is no hex", "zz"},
		{"a key of 65 digits", "1" + zeros},
		{"a key of 66 digits, 33 bytes", "01" + zeros},
		{"the key of all noughts", zeros},
		{"the key of all noughts as 0", "0"},
		{"the order of the curve", recoveryOrder},
		{"one below the order of the curve", recoveryOrderBelow},
		{"one above the order of the curve", recoveryOrderAbove},
		{"2 to the power 256, less one", strings.Repeat("f", 64)},
		{"two above the order of the curve", "ffffffff00000000ffffffffffffffffbce6faada7179e84f3b9cac2fc632553"},
	} {
		add(key.note+", with a good password", key.text, "correct horse battery")
	}
	add("a bad key and a short password at once, to see which is refused first", "zz", "short")
	add("the order of the curve and a short password at once", recoveryOrder, "short")
	return answers
}

func recoveryMarshalAnswers() []recoveryMarshalAnswer {
	var answers []recoveryMarshalAnswer
	base := savedKey{
		About: "A CVN private key, locked with a password.", Address: "CVN_" + strings.Repeat("ab", 24), Method: savedKeyMethod, Rounds: 600000,
		Salt: strings.Repeat("00ff", 8), Nonce: strings.Repeat("a1", 12), LockedKey: strings.Repeat("c3", 48),
	}
	add := func(note string, change func(record *savedKey)) {
		record := base
		change(&record)
		data, err := json.MarshalIndent(record, "", "  ")
		if err != nil {
			panic(err)
		}
		data = append(data, '\n')
		answers = append(answers, recoveryMarshalAnswer{
			Note: note, About: record.About, Address: record.Address, Method: record.Method, Rounds: record.Rounds,
			Salt: record.Salt, Nonce: record.Nonce, LockedKey: record.LockedKey, WrittenHex: hex.EncodeToString(data),
		})
	}
	add("a plain record", func(r *savedKey) {})
	add("the record the program writes", func(r *savedKey) {
		r.About = "A CVN private key, locked with a password. It cannot be opened without the password. It is not a backup: keep your 24 recovery words on paper."
	})
	add("every field empty", func(r *savedKey) { *r = savedKey{} })
	add("a less-than sign in the address", func(r *savedKey) { r.Address = "CVN_<x>" })
	add("an ampersand in the address", func(r *savedKey) { r.Address = "CVN_a&b" })
	add("a greater-than sign in the about", func(r *savedKey) { r.About = "a > b" })
	add("a double quote in the address", func(r *savedKey) { r.Address = "CVN_\"quoted\"" })
	add("a backslash in the about", func(r *savedKey) { r.About = "a" + recoveryBackslash + "b" })
	add("a letter with an accent in the about", func(r *savedKey) { r.About = "caf\xc3\xa9" })
	add("a letter with an accent in the address", func(r *savedKey) { r.Address = "CVN_\xc3\xa9" })
	add("a line feed, a tab and a carriage return in the about", func(r *savedKey) { r.About = "one\ntwo\tthree\rfour" })
	add("a byte 0x01 in the about", func(r *savedKey) { r.About = "a\x01b" })
	add("a byte 0x08 and 0x0c in the about", func(r *savedKey) { r.About = "a\x08b\x0cc" })
	add("a byte 0x1f in the about", func(r *savedKey) { r.About = "a\x1fb" })
	add("a byte 0x7f in the about", func(r *savedKey) { r.About = "a\x7fb" })
	add("a line separator in the about", func(r *savedKey) { r.About = "a\xe2\x80\xa8b" })
	add("a paragraph separator in the about", func(r *savedKey) { r.About = "a\xe2\x80\xa9b" })
	add("an emoji in the about", func(r *savedKey) { r.About = "a\xf0\x9f\x98\x80b" })
	add("a next-line character in the about", func(r *savedKey) { r.About = "a\xc2\x85b" })
	add("a no-break space in the about", func(r *savedKey) { r.About = "a\xc2\xa0b" })
	add("a byte-order mark in the about", func(r *savedKey) { r.About = "a\xef\xbb\xbfb" })
	add("a slash in the about", func(r *savedKey) { r.About = "a/b" })
	add("all of them in the address", func(r *savedKey) { r.Address = "<&>\"" + recoveryBackslash + "\xc3\xa9\n\xe2\x80\xa8" })
	add("a method with a comma and a space", func(r *savedKey) { r.Method = "pbkdf2-sha256, aes-256-gcm" })
	add("rounds 0", func(r *savedKey) { r.Rounds = 0 })
	add("rounds 1", func(r *savedKey) { r.Rounds = 1 })
	add("rounds -1", func(r *savedKey) { r.Rounds = -1 })
	add("rounds the greatest whole number", func(r *savedKey) { r.Rounds = 9223372036854775807 })
	add("rounds the least whole number", func(r *savedKey) { r.Rounds = -9223372036854775808 })
	add("rounds 50000000", func(r *savedKey) { r.Rounds = 50000000 })
	add("a long salt, nonce and locked key", func(r *savedKey) {
		r.Salt, r.Nonce, r.LockedKey = strings.Repeat("ab", 100), strings.Repeat("cd", 100), strings.Repeat("ef", 100)
	})
	return answers
}

// ---------------------------------------------------------------------------
// a saved file that someone wrote
// ---------------------------------------------------------------------------

type recoveryField struct{ name, value string }

// recoveryRecordText is a record as JSON, with the fields it is given in
// place of the usual ones, without those named in drop, and with extra text
// before the closing brace.
func recoveryRecordText(changes map[string]string, drop []string, extra string) string {
	fields := []recoveryField{
		{"about", `"A made-up saved key for tests."`},
		{"address", `"CVN_made_up_address"`},
		{"method", `"` + savedKeyMethod + `"`},
		{"rounds", `1000`},
		{"salt", `"00112233445566778899aabbccddeeff"`},
		{"nonce", `"0123456789abcdef01234567"`},
		{"locked_key", `"` + strings.Repeat("ab12", 24) + `"`},
	}
	var parts []string
	for _, field := range fields {
		skip := false
		for _, name := range drop {
			if name == field.name {
				skip = true
			}
		}
		if skip {
			continue
		}
		value := field.value
		if changed, ok := changes[field.name]; ok {
			value = changed
		}
		parts = append(parts, `"`+field.name+`":`+value)
	}
	return "{" + strings.Join(parts, ",") + extra + "}"
}

func recoveryFileAnswers(t *testing.T) []recoveryFileAnswer {
	var answers []recoveryFileAnswer
	lockedHex := strings.Repeat("ab12", 24)
	cases := []struct {
		note    string
		content string
		noFile  bool
	}{
		{note: "no file", noFile: true},
		{note: "an empty file", content: ""},
		{note: "one line feed", content: "\n"},
		{note: "an empty object", content: "{}"},
		{note: "not JSON", content: "this is not json"},
		{note: "a list", content: "[]"},
		{note: "a list of records", content: "[" + recoveryRecordText(nil, nil, "") + "]"},
		{note: "null", content: "null"},
		{note: "a number", content: "7"},
		{note: "a text", content: `"text"`},
		{note: "a good record", content: recoveryRecordText(nil, nil, "")},
		{note: "a good record, written as the program writes it", content: "{\n  \"about\": \"A made-up saved key for tests.\",\n  \"address\": \"CVN_made_up_address\",\n  \"method\": \"" + savedKeyMethod + "\",\n  \"rounds\": 1000,\n  \"salt\": \"00112233445566778899aabbccddeeff\",\n  \"nonce\": \"0123456789abcdef01234567\",\n  \"locked_key\": \"" + lockedHex + "\"\n}\n"},
		{note: "a good record with blank space round it", content: " \n\t" + recoveryRecordText(nil, nil, "") + " \r\n\n"},
		{note: "a good record with a byte-order mark", content: "\xef\xbb\xbf" + recoveryRecordText(nil, nil, "")},
		{note: "a good record with something after it", content: recoveryRecordText(nil, nil, "") + " x"},
		{note: "a good record twice", content: recoveryRecordText(nil, nil, "") + recoveryRecordText(nil, nil, "")},
		{note: "a good record with a comma at its end", content: recoveryRecordText(nil, nil, ",")},
		{note: "a good record with a comment", content: recoveryRecordText(nil, nil, "") + " // comment"},
		{note: "a good record in single quotes", content: strings.ReplaceAll(recoveryRecordText(nil, nil, ""), `"`, `'`)},
		{note: "a good record cut short", content: recoveryRecordText(nil, nil, "")[:60]},
		{note: "locked_key empty", content: recoveryRecordText(map[string]string{"locked_key": `""`}, nil, "")},
		{note: "locked_key missing", content: recoveryRecordText(nil, []string{"locked_key"}, "")},
		{note: "locked_key null", content: recoveryRecordText(map[string]string{"locked_key": `null`}, nil, "")},
		{note: "locked_key a number", content: recoveryRecordText(map[string]string{"locked_key": `5`}, nil, "")},
		{note: "locked_key a list", content: recoveryRecordText(map[string]string{"locked_key": `["ab"]`}, nil, "")},
		{note: "locked_key not hex", content: recoveryRecordText(map[string]string{"locked_key": `"zz"`}, nil, "")},
		{note: "locked_key of an odd number of digits", content: recoveryRecordText(map[string]string{"locked_key": `"abc"`}, nil, "")},
		{note: "locked_key a space", content: recoveryRecordText(map[string]string{"locked_key": `" "`}, nil, "")},
		{note: "locked_key of one byte", content: recoveryRecordText(map[string]string{"locked_key": `"00"`}, nil, "")},
		{note: "locked_key in capitals", content: recoveryRecordText(map[string]string{"locked_key": `"` + strings.ToUpper(lockedHex) + `"`}, nil, "")},
		{note: "locked_key with a 0x in front", content: recoveryRecordText(map[string]string{"locked_key": `"0xab"`}, nil, "")},
		{note: "method changed", content: recoveryRecordText(map[string]string{"method": `"pbkdf2-sha256, aes-128-gcm"`}, nil, "")},
		{note: "method in capitals", content: recoveryRecordText(map[string]string{"method": `"PBKDF2-SHA256, AES-256-GCM"`}, nil, "")},
		{note: "method with a space at its end", content: recoveryRecordText(map[string]string{"method": `"` + savedKeyMethod + ` "`}, nil, "")},
		{note: "method empty", content: recoveryRecordText(map[string]string{"method": `""`}, nil, "")},
		{note: "method missing", content: recoveryRecordText(nil, []string{"method"}, "")},
		{note: "method null", content: recoveryRecordText(map[string]string{"method": `null`}, nil, "")},
		{note: "method a number", content: recoveryRecordText(map[string]string{"method": `5`}, nil, "")},
		{note: "rounds 0", content: recoveryRecordText(map[string]string{"rounds": `0`}, nil, "")},
		{note: "rounds -1", content: recoveryRecordText(map[string]string{"rounds": `-1`}, nil, "")},
		{note: "rounds -0", content: recoveryRecordText(map[string]string{"rounds": `-0`}, nil, "")},
		{note: "rounds 1", content: recoveryRecordText(map[string]string{"rounds": `1`}, nil, "")},
		{note: "rounds 600000", content: recoveryRecordText(map[string]string{"rounds": `600000`}, nil, "")},
		{note: "rounds 50000000", content: recoveryRecordText(map[string]string{"rounds": `50000000`}, nil, "")},
		{note: "rounds 50000001", content: recoveryRecordText(map[string]string{"rounds": `50000001`}, nil, "")},
		{note: "rounds 2000000000", content: recoveryRecordText(map[string]string{"rounds": `2000000000`}, nil, "")},
		{note: "rounds 4294967296", content: recoveryRecordText(map[string]string{"rounds": `4294967296`}, nil, "")},
		{note: "rounds the greatest whole number", content: recoveryRecordText(map[string]string{"rounds": `9223372036854775807`}, nil, "")},
		{note: "rounds one more than the greatest whole number", content: recoveryRecordText(map[string]string{"rounds": `9223372036854775808`}, nil, "")},
		{note: "rounds the least whole number", content: recoveryRecordText(map[string]string{"rounds": `-9223372036854775808`}, nil, "")},
		{note: "rounds a fraction", content: recoveryRecordText(map[string]string{"rounds": `1.5`}, nil, "")},
		{note: "rounds a whole number written with a fraction", content: recoveryRecordText(map[string]string{"rounds": `1000.0`}, nil, "")},
		{note: "rounds with an exponent", content: recoveryRecordText(map[string]string{"rounds": `1e3`}, nil, "")},
		{note: "rounds with a capital exponent", content: recoveryRecordText(map[string]string{"rounds": `1E3`}, nil, "")},
		{note: "rounds with a nought in front", content: recoveryRecordText(map[string]string{"rounds": `01000`}, nil, "")},
		{note: "rounds with a plus sign", content: recoveryRecordText(map[string]string{"rounds": `+1000`}, nil, "")},
		{note: "rounds a text", content: recoveryRecordText(map[string]string{"rounds": `"1000"`}, nil, "")},
		{note: "rounds a list", content: recoveryRecordText(map[string]string{"rounds": `[1000]`}, nil, "")},
		{note: "rounds true", content: recoveryRecordText(map[string]string{"rounds": `true`}, nil, "")},
		{note: "rounds null", content: recoveryRecordText(map[string]string{"rounds": `null`}, nil, "")},
		{note: "rounds missing", content: recoveryRecordText(nil, []string{"rounds"}, "")},
		{note: "rounds given twice, the second 0", content: recoveryRecordText(nil, nil, `,"rounds":0`)},
		{note: "rounds given twice, the first 0", content: recoveryRecordText(map[string]string{"rounds": `0`}, nil, `,"rounds":1000`)},
		{note: "rounds given twice, the second null", content: recoveryRecordText(nil, nil, `,"rounds":null`)},
		{note: "rounds given twice, the second a text", content: recoveryRecordText(nil, nil, `,"rounds":"x"`)},
		{note: "salt not hex", content: recoveryRecordText(map[string]string{"salt": `"zz"`}, nil, "")},
		{note: "salt of an odd number of digits", content: recoveryRecordText(map[string]string{"salt": `"abc"`}, nil, "")},
		{note: "salt empty", content: recoveryRecordText(map[string]string{"salt": `""`}, nil, "")},
		{note: "salt missing", content: recoveryRecordText(nil, []string{"salt"}, "")},
		{note: "salt null", content: recoveryRecordText(map[string]string{"salt": `null`}, nil, "")},
		{note: "salt a number", content: recoveryRecordText(map[string]string{"salt": `12`}, nil, "")},
		{note: "salt in capitals", content: recoveryRecordText(map[string]string{"salt": `"00112233445566778899AABBCCDDEEFF"`}, nil, "")},
		{note: "salt with a space inside", content: recoveryRecordText(map[string]string{"salt": `"00 11"`}, nil, "")},
		{note: "salt with a space round it", content: recoveryRecordText(map[string]string{"salt": `" 0011 "`}, nil, "")},
		{note: "salt of one byte", content: recoveryRecordText(map[string]string{"salt": `"00"`}, nil, "")},
		{note: "salt of 1000 bytes", content: recoveryRecordText(map[string]string{"salt": `"` + strings.Repeat("ab", 1000) + `"`}, nil, "")},
		{note: "nonce not hex", content: recoveryRecordText(map[string]string{"nonce": `"zz"`}, nil, "")},
		{note: "nonce of 11 bytes", content: recoveryRecordText(map[string]string{"nonce": `"` + strings.Repeat("ab", 11) + `"`}, nil, "")},
		{note: "nonce of 13 bytes", content: recoveryRecordText(map[string]string{"nonce": `"` + strings.Repeat("ab", 13) + `"`}, nil, "")},
		{note: "nonce of 12 bytes in capitals", content: recoveryRecordText(map[string]string{"nonce": `"` + strings.Repeat("AB", 12) + `"`}, nil, "")},
		{note: "nonce of 24 digits and an odd digit", content: recoveryRecordText(map[string]string{"nonce": `"` + strings.Repeat("ab", 12) + `a"`}, nil, "")},
		{note: "nonce empty", content: recoveryRecordText(map[string]string{"nonce": `""`}, nil, "")},
		{note: "nonce missing", content: recoveryRecordText(nil, []string{"nonce"}, "")},
		{note: "nonce null", content: recoveryRecordText(map[string]string{"nonce": `null`}, nil, "")},
		{note: "address empty", content: recoveryRecordText(map[string]string{"address": `""`}, nil, "")},
		{note: "address missing", content: recoveryRecordText(nil, []string{"address"}, "")},
		{note: "address null", content: recoveryRecordText(map[string]string{"address": `null`}, nil, "")},
		{note: "address a number", content: recoveryRecordText(map[string]string{"address": `5`}, nil, "")},
		{note: "address with escapes", content: recoveryRecordText(map[string]string{"address": `"CVN_` + recoveryBackslash + `n` + recoveryBackslash + `"x` + recoveryBackslash + recoveryBackslash + `"`}, nil, "")},
		{note: "address with a letter written as an escape", content: recoveryRecordText(map[string]string{"address": `"CVN_` + recoveryBackslash + `u0041"`}, nil, "")},
		{note: "address with a lone surrogate written as an escape", content: recoveryRecordText(map[string]string{"address": `"CVN_` + recoveryBackslash + `ud800x"`}, nil, "")},
		{note: "address with a pair of surrogates written as escapes", content: recoveryRecordText(map[string]string{"address": `"CVN_` + recoveryBackslash + `ud83d` + recoveryBackslash + `ude00"`}, nil, "")},
		{note: "address with a letter with an accent", content: recoveryRecordText(map[string]string{"address": "\"CVN_\xc3\xa9\""}, nil, "")},
		{note: "address with a byte that is not text", content: recoveryRecordText(map[string]string{"address": "\"CVN_\xff\""}, nil, "")},
		{note: "address with a bad escape", content: recoveryRecordText(map[string]string{"address": `"CVN_` + recoveryBackslash + `x"`}, nil, "")},
		{note: "address with a line feed in it", content: recoveryRecordText(map[string]string{"address": "\"CVN_\n\""}, nil, "")},
		{note: "address with a space round it", content: recoveryRecordText(map[string]string{"address": `" CVN_made_up_address "`}, nil, "")},
		{note: "address given twice, the second different", content: recoveryRecordText(nil, nil, `,"address":"CVN_other"`)},
		{note: "about a list", content: recoveryRecordText(map[string]string{"about": `["a"]`}, nil, "")},
		{note: "about missing", content: recoveryRecordText(nil, []string{"about"}, "")},
		{note: "LOCKED_KEY in capitals as the name", content: strings.Replace(recoveryRecordText(nil, nil, ""), `"locked_key"`, `"LOCKED_KEY"`, 1)},
		{note: "Locked_Key as the name", content: strings.Replace(recoveryRecordText(nil, nil, ""), `"locked_key"`, `"Locked_Key"`, 1)},
		{note: "ROUNDS in capitals as the name", content: strings.Replace(recoveryRecordText(map[string]string{"rounds": `0`}, nil, ""), `"rounds"`, `"ROUNDS"`, 1)},
		{note: "METHOD in capitals as the name", content: strings.Replace(recoveryRecordText(map[string]string{"method": `"x"`}, nil, ""), `"method"`, `"METHOD"`, 1)},
		{note: "the name locked_key with a space at its end", content: strings.Replace(recoveryRecordText(nil, nil, ""), `"locked_key"`, `"locked_key "`, 1)},
		{note: "the name lockedkey with no underscore", content: strings.Replace(recoveryRecordText(nil, nil, ""), `"locked_key"`, `"lockedkey"`, 1)},
		{note: "the name locked-key with a hyphen", content: strings.Replace(recoveryRecordText(nil, nil, ""), `"locked_key"`, `"locked-key"`, 1)},
		{note: "the name locked_key with its underscore written as an escape", content: strings.Replace(recoveryRecordText(nil, nil, ""), `"locked_key"`, `"locked`+recoveryBackslash+`u005fkey"`, 1)},
		{note: "the name locked_key with its first letter written as an escape", content: strings.Replace(recoveryRecordText(nil, nil, ""), `"locked_key"`, `"`+recoveryBackslash+`u006cocked_key"`, 1)},
		{note: "the name rounds with a capital Kelvin sign", content: strings.Replace(recoveryRecordText(map[string]string{"rounds": `0`}, nil, ""), `"rounds"`, "\"rounds\xe2\x84\xaa\"", 1)},
		{note: "locked_key given twice, the second empty", content: recoveryRecordText(nil, nil, `,"locked_key":""`)},
		{note: "locked_key given twice, the first empty", content: recoveryRecordText(map[string]string{"locked_key": `""`}, nil, `,"locked_key":"`+lockedHex+`"`)},
		{note: "locked_key given twice, the second null", content: recoveryRecordText(nil, nil, `,"locked_key":null`)},
		{note: "locked_key given twice, the second not hex", content: recoveryRecordText(nil, nil, `,"locked_key":"zz"`)},
		{note: "locked_key given in capitals as well", content: recoveryRecordText(nil, nil, `,"LOCKED_KEY":""`)},
		{note: "an extra field", content: recoveryRecordText(nil, nil, `,"extra":"x"`)},
		{note: "an extra field that is a list", content: recoveryRecordText(nil, nil, `,"extra":[1,2,{"b":null,"c":[[]]}]`)},
		{note: "an extra field that is an object", content: recoveryRecordText(nil, nil, `,"extra":{"locked_key":"","rounds":0}`)},
		{note: "an extra field with a huge number", content: recoveryRecordText(nil, nil, `,"extra":1e999`)},
		{note: "an extra field that is not well formed", content: recoveryRecordText(nil, nil, `,"extra":[1,}`)},
		{note: "an extra field in front", content: `{"extra":1,` + strings.TrimPrefix(recoveryRecordText(nil, nil, ""), "{")},
		{note: "an extra field with the same name twice", content: recoveryRecordText(nil, nil, `,"extra":1,"extra":2`)},
		{note: "an extra field that is a very deep list", content: recoveryRecordText(nil, nil, `,"extra":`+strings.Repeat("[", 20)+strings.Repeat("]", 20))},
		{note: "an extra field that is a list nested 20000 deep", content: recoveryRecordText(nil, nil, `,"extra":`+strings.Repeat("[", 20000)+strings.Repeat("]", 20000))},
		{note: "an empty name", content: recoveryRecordText(nil, nil, `,"":1`)},
		{note: "a record in which every field is null", content: `{"about":null,"address":null,"method":null,"rounds":null,"salt":null,"nonce":null,"locked_key":null}`},
		{note: "a record that holds only a locked key", content: `{"locked_key":"ab"}`},
		{note: "a record that holds a locked key and the method", content: `{"method":"` + savedKeyMethod + `","rounds":1,"locked_key":"ab"}`},
		{note: "a record with its fields in another order", content: `{"locked_key":"` + lockedHex + `","nonce":"0123456789abcdef01234567","salt":"00112233445566778899aabbccddeeff","rounds":1000,"method":"` + savedKeyMethod + `","address":"CVN_made_up_address","about":"x"}`},
	}
	for _, one := range cases {
		_ = os.Remove(savedKeyFile)
		if !one.noFile {
			if err := os.WriteFile(savedKeyFile, []byte(one.content), 0600); err != nil {
				t.Fatal(err)
			}
		}
		answer := recoveryFileAnswer{Note: one.note, recoveryText: recoveryTextOf(one.content), NoFile: one.noFile}
		answer.Panic = recoveryTry(func() {
			record, found := readSavedKey()
			answer.Found = found
			answer.Address, answer.Method, answer.Rounds = record.Address, record.Method, record.Rounds
			answer.Salt, answer.Nonce, answer.LockedKey = record.Salt, record.Nonce, record.LockedKey
			key, err := openSavedKey("some password")
			answer.Error, answer.Opened = recoveryError(err), err == nil && key != ""
			answer.ReachedLock = err == nil || err.Error() == recoveryWrongPassword
			// A lock of many rounds is slow: it is not made twice.
			answer.TypedSkipped = found && record.Method == savedKeyMethod && record.Rounds > 100000 && record.Rounds <= 50000000
			if !answer.TypedSkipped {
				private, public, err := signingKeyFrom("some password")
				answer.TypedPrivate, answer.TypedPublic, answer.TypedError = private, public, recoveryError(err)
			}
		})
		answers = append(answers, answer)
	}
	_ = os.Remove(savedKeyFile)
	return answers
}

// ---------------------------------------------------------------------------
// The tool
// ---------------------------------------------------------------------------

func TestWriteTheRecoveryAnswers(t *testing.T) {
	for _, name := range []string{"CVN_DEVNET_SWEEP_BLOCKS", "CVN_DEVNET_VAULT_BLOCKS", "CVN_DEVNET_ANCHOR_HEIGHT"} {
		t.Setenv(name, "")
	}
	onNetwork(t, "devnet")

	// The saved key goes into a folder of its own, with one round of PBKDF2
	// where a wallet makes 600,000. Nothing of the real wallet is touched.
	oldFile, oldRounds := savedKeyFile, savedKeyRounds
	if oldFile != recoveryDefaultFile {
		t.Fatalf("the saved key is usually kept in %q, not %q", recoveryDefaultFile, oldFile)
	}
	t.Cleanup(func() { savedKeyFile, savedKeyRounds = oldFile, oldRounds })
	savedKeyFile, savedKeyRounds = filepath.Join(t.TempDir(), "wallet_key.json"), 1

	var answers recoveryAnswers
	answers.Keys = recoveryKeyAnswers()
	answers.Words = recoveryWordsAnswers(t)
	answers.Typed = recoveryTypedAnswers(t)
	answers.Saved = recoverySavedAnswers(t)
	answers.Saves = recoverySaveAnswers()
	answers.Marshals = recoveryMarshalAnswers()
	answers.Files = recoveryFileAnswers(t)

	if len(answers.Keys) < 80 || len(answers.Words) < 2300 || len(answers.Typed) < 50 || len(answers.Saved) < 15 ||
		len(answers.Saves) < 30 || len(answers.Marshals) < 25 || len(answers.Files) < 100 {
		t.Fatalf("too little was written: %d keys, %d words, %d typed, %d saved, %d saves, %d marshals, %d files",
			len(answers.Keys), len(answers.Words), len(answers.Typed), len(answers.Saved), len(answers.Saves), len(answers.Marshals), len(answers.Files))
	}
	for _, answer := range answers.Keys {
		if answer.Panic != "" {
			t.Logf("a key text made the program panic: %s: %s", answer.Note, answer.Panic)
		}
	}
	t.Logf("%d keys, %d words, %d typed, %d saved, %d saves, %d marshals, %d files",
		len(answers.Keys), len(answers.Words), len(answers.Typed), len(answers.Saved), len(answers.Saves), len(answers.Marshals), len(answers.Files))
	writeAnswerFile(t, "recovery.json", "What this program does with a private key written in hex, with recovery words and with a key saved under a password (recovery_words.go, publicKeyFromPrivateKey in app.go): what a text is taken for, the words a key gives, the refusals and their wording, what a saved file holds (not its salt, nonce or locked key, which are random), how a saved file is written, and what is made of files that someone wrote", answers)
}
