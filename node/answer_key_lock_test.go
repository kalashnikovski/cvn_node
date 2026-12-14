//go:build answerkey

package node

// THE ANSWER KEY: THE LOCK ON A SAVED KEY
//
// Like answer_key_test.go, this file is not part of the program and is built
// only when asked for by name. It writes down what the lock on a saved key
// (savedKeyCipher in recovery_words.go: PBKDF2 with SHA-256, then AES-256
// in GCM) makes of a password, a salt, a number of rounds, a nonce, a key
// and the address bound in, and what it opens to.
//
// The other tool for the saved key (answer_key_recovery_test.go) saves keys
// the way a wallet does, with a salt and a nonce drawn at random, so it can
// hold only what does not change. Here both are given, so every byte is
// the same each time. Only keys made up for this file are used (the SHA-256
// hash of a phrase written here). No wallet file is read or written.
//
// Everything is written as the hex of its bytes.
//
// To write the file:
//
//	CVN_ANSWER_KEY_DIR=FOLDER go test -tags answerkey -run 'TestWriteTheLockAnswers$' -count=1 ./node/

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"testing"
)

type lockSeal struct {
	Note     string `json:"note"`
	Password string `json:"password_hex"`
	Salt     string `json:"salt_hex"`
	Rounds   int    `json:"rounds"`
	Nonce    string `json:"nonce_hex"`
	Key      string `json:"key_hex"`
	Address  string `json:"address_hex"`
	// What the lock gave, or why no lock could be made.
	Locked string `json:"locked_hex"`
	Error  string `json:"error"`
}

type lockOpen struct {
	Note     string `json:"note"`
	Password string `json:"password_hex"`
	Salt     string `json:"salt_hex"`
	Rounds   int    `json:"rounds"`
	Nonce    string `json:"nonce_hex"`
	Locked   string `json:"locked_hex"`
	Address  string `json:"address_hex"`
	Opens    bool   `json:"opens"`
	Opened   string `json:"opened_hex"`
	Error    string `json:"error"`
}

type lockAnswers struct {
	Seals []lockSeal `json:"seals"`
	Opens []lockOpen `json:"opens"`
}

func lockPhrase(phrase string) []byte {
	sum := sha256.Sum256([]byte(phrase))
	return sum[:]
}

func lockBytes(value byte, count int) []byte {
	return bytes.Repeat([]byte{value}, count)
}

func lockSealOnce(note, password string, salt []byte, rounds int, nonce, key []byte, address string) lockSeal {
	answer := lockSeal{
		Note:     note,
		Password: hex.EncodeToString([]byte(password)),
		Salt:     hex.EncodeToString(salt),
		Rounds:   rounds,
		Nonce:    hex.EncodeToString(nonce),
		Key:      hex.EncodeToString(key),
		Address:  hex.EncodeToString([]byte(address)),
	}
	sealer, err := savedKeyCipher(password, salt, rounds)
	if err != nil {
		answer.Error = err.Error()
		return answer
	}
	answer.Locked = hex.EncodeToString(sealer.Seal(nil, nonce, key, []byte(address)))
	return answer
}

func lockOpenOnce(note, password string, salt []byte, rounds int, nonce, locked []byte, address string) lockOpen {
	answer := lockOpen{
		Note:     note,
		Password: hex.EncodeToString([]byte(password)),
		Salt:     hex.EncodeToString(salt),
		Rounds:   rounds,
		Nonce:    hex.EncodeToString(nonce),
		Locked:   hex.EncodeToString(locked),
		Address:  hex.EncodeToString([]byte(address)),
	}
	sealer, err := savedKeyCipher(password, salt, rounds)
	if err != nil {
		answer.Error = err.Error()
		return answer
	}
	opened, err := sealer.Open(nil, nonce, locked, []byte(address))
	if err != nil {
		answer.Error = err.Error()
		return answer
	}
	answer.Opens = true
	answer.Opened = hex.EncodeToString(opened)
	return answer
}

func TestWriteTheLockAnswers(t *testing.T) {
	onNetwork(t, "devnet")

	key := lockPhrase("a key made up for the lock answers")
	otherKey := lockPhrase("another key made up for the lock answers")
	salt := lockBytes(0x11, 16)
	nonce := lockBytes(0x22, 12)
	address := "CVN_cc2c4c6d95d3180600e9bb6acebf10697dcd0248e8a5e9dd"
	password := "correct horse battery"
	// A password with letters outside ASCII, built from numbers so that
	// this file holds none.
	accented := string([]rune{0x70, 0xe4, 0x73, 0x73, 0x77, 0xf6, 0x72, 0x64, 0x2d, 0x43a, 0x43b, 0x44e, 0x447, 0x2d, 0x1f511})

	var answers lockAnswers
	seal := func(note, password string, salt []byte, rounds int, nonce, key []byte, address string) lockSeal {
		answer := lockSealOnce(note, password, salt, rounds, nonce, key, address)
		answers.Seals = append(answers.Seals, answer)
		return answer
	}
	open := func(note, password string, salt []byte, rounds int, nonce, locked []byte, address string) {
		answers.Opens = append(answers.Opens, lockOpenOnce(note, password, salt, rounds, nonce, locked, address))
	}

	// What goes into the lock, one thing changed at a time.
	plain := seal("an ordinary password, one round", password, salt, 1, nonce, key, address)
	seal("another key", password, salt, 1, nonce, otherKey, address)
	seal("another address", password, salt, 1, nonce, key, "CVN_abababababababababababababababababababababababab")
	seal("no address", password, salt, 1, nonce, key, "")
	seal("an address with blank space round it", password, salt, 1, nonce, key, " "+address+" ")
	seal("another nonce", password, salt, 1, lockBytes(0x23, 12), key, address)
	seal("another salt", password, lockBytes(0x12, 16), 1, nonce, key, address)
	seal("no salt", password, nil, 1, nonce, key, address)
	seal("a salt of one byte", password, lockBytes(0x11, 1), 1, nonce, key, address)
	seal("a salt of 64 bytes", password, lockBytes(0x11, 64), 1, nonce, key, address)
	seal("a salt of 65 bytes", password, lockBytes(0x11, 65), 1, nonce, key, address)
	for _, rounds := range []int{2, 3, 10, 1000, 4096} {
		seal(fmt.Sprintf("%d rounds", rounds), password, salt, rounds, nonce, key, address)
	}
	seal("the rounds of a wallet", password, salt, 600000, nonce, key, address)
	seal("no rounds", password, salt, 0, nonce, key, address)
	seal("fewer rounds than none", password, salt, -5, nonce, key, address)
	seal("no password", "", salt, 1, nonce, key, address)
	seal("a password of eight characters", "12345678", salt, 1, nonce, key, address)
	seal("a password with a space after it", password+" ", salt, 1, nonce, key, address)
	seal("a password in capitals", "CORRECT HORSE BATTERY", salt, 1, nonce, key, address)
	seal("a password with letters outside ASCII", accented, salt, 10, nonce, key, address)
	seal("a password of 64 bytes", string(lockBytes('a', 64)), salt, 1, nonce, key, address)
	seal("a password of 65 bytes", string(lockBytes('a', 65)), salt, 1, nonce, key, address)
	seal("a password of 200 bytes", string(lockBytes('a', 200)), salt, 2, nonce, key, address)
	seal("nothing to lock", password, salt, 1, nonce, nil, address)
	seal("a key of 31 bytes", password, salt, 1, nonce, key[:31], address)
	seal("a key of 33 bytes", password, salt, 1, nonce, append(append([]byte{}, key...), 0x01), address)
	seal("a key of 48 bytes", password, salt, 1, nonce, append(append([]byte{}, key...), otherKey[:16]...), address)

	// What each of them opens to, with what it was locked with.
	for _, sealed := range answers.Seals {
		if sealed.Error != "" {
			continue
		}
		pass, _ := hex.DecodeString(sealed.Password)
		saltBytes, _ := hex.DecodeString(sealed.Salt)
		nonceBytes, _ := hex.DecodeString(sealed.Nonce)
		locked, _ := hex.DecodeString(sealed.Locked)
		bound, _ := hex.DecodeString(sealed.Address)
		open("opened as it was locked: "+sealed.Note, string(pass), saltBytes, sealed.Rounds, nonceBytes, locked, string(bound))
	}

	// And with one thing wrong.
	locked, _ := hex.DecodeString(plain.Locked)
	open("the wrong password", "correct horse batterz", salt, 1, nonce, locked, address)
	open("no password", "", salt, 1, nonce, locked, address)
	open("the password with a space after it", password+" ", salt, 1, nonce, locked, address)
	open("another salt", password, lockBytes(0x12, 16), 1, nonce, locked, address)
	open("another number of rounds", password, salt, 2, nonce, locked, address)
	open("no rounds, which is one round", password, salt, 0, nonce, locked, address)
	open("another nonce", password, salt, 1, lockBytes(0x23, 12), locked, address)
	open("another address", password, salt, 1, nonce, locked, "CVN_abababababababababababababababababababababababab")
	open("no address", password, salt, 1, nonce, locked, "")
	open("the address with a space after it", password, salt, 1, nonce, locked, address+" ")
	for _, at := range []int{0, 15, 31, 32, 47} {
		spoilt := append([]byte{}, locked...)
		spoilt[at] ^= 0x01
		open(fmt.Sprintf("byte %d of what was locked changed", at), password, salt, 1, nonce, spoilt, address)
	}
	open("what was locked, without its last byte", password, salt, 1, nonce, locked[:len(locked)-1], address)
	open("what was locked, with one byte more", password, salt, 1, nonce, append(append([]byte{}, locked...), 0x00), address)
	open("only the 16 bytes of the check", password, salt, 1, nonce, locked[len(locked)-16:], address)
	open("15 bytes", password, salt, 1, nonce, locked[:15], address)
	open("nothing at all", password, salt, 1, nonce, nil, address)

	writeAnswerFile(t, "lock.json",
		"What the lock on a saved key makes of a password, a salt, a number of rounds, a nonce, a key and the address bound in, and what it opens to. Everything is the hex of its bytes.",
		answers)
}
