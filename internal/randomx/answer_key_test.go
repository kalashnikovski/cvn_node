//go:build answerkey

package randomx

// THE ANSWER KEY FOR THE PROOF-OF-WORK ENGINE
//
// This file is not part of the program. It is built only when asked for by
// name, and writes down what this engine works out at every stage of a
// RandomX hash: the memory a key is turned into, the eight small programs
// made from the key, items of the dataset, the three AES routines, the
// arithmetic of the four rounding modes, and for whole hashes the registers
// after each of the eight programs.
//
// A second engine written to the same design reads the file and must give
// the same answers, stage by stage, so that a difference is found where it
// arises and not only in the final hash.
//
// With CVN's settings:
//
//	CVN_ANSWER_KEY_DIR=FOLDER go test -tags answerkey -run TestWriteTheRandomXAnswers -count=1 ./internal/randomx/
//
// With RandomX's published settings (the file is then randomx_reference.json):
//
//	CVN_ANSWER_KEY_DIR=FOLDER go test -tags "answerkey randomx_reference" -run TestWriteTheRandomXAnswers -count=1 ./internal/randomx/

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"cvn_node/internal/randomx/internal/aes"
	"cvn_node/internal/randomx/internal/asm"
	"golang.org/x/crypto/blake2b"
)

type answerSuperscalarInstruction struct {
	Opcode byte   `json:"opcode"`
	Dst    uint8  `json:"dst"`
	Src    uint8  `json:"src"`
	Imm32  uint32 `json:"imm32"`
	Imm64  string `json:"imm64"`
}

type answerSuperscalarProgram struct {
	AddressRegister uint8                          `json:"address_register"`
	Instructions    []answerSuperscalarInstruction `json:"instructions"`
}

type answerItem struct {
	Number uint64   `json:"number,string"`
	Words  []string `json:"words"`
}

type answerCache struct {
	Key string `json:"key_hex"`
	// MemoryDigest is the SHA-256 of the whole cache, every 64-bit word
	// written lowest byte first.
	MemoryDigest string                     `json:"memory_sha256"`
	FirstWords   []string                   `json:"first_words"`
	SecondBlock  []string                   `json:"second_block_first_words"`
	LastWord     string                     `json:"last_word"`
	Programs     []answerSuperscalarProgram `json:"programs"`
	Items        []answerItem               `json:"items"`
}

type answerAfterProgram struct {
	// Registers is the register file after the program: r0 to r7, then f, e
	// and a, 256 bytes.
	Registers        string `json:"registers"`
	RoundingMode     uint8  `json:"rounding_mode"`
	ScratchpadDigest string `json:"scratchpad_sha256"`
	// ProgramDigest is the SHA-256 of the 2,176 bytes the program was made
	// from: 128 bytes of settings and 256 instructions of 8 bytes.
	ProgramDigest string `json:"program_bytes_sha256"`
}

type answerHash struct {
	Key   string `json:"key_hex"`
	Input string `json:"input_hex"`
	// Seed is the BLAKE2b-512 of the input.
	Seed                    string               `json:"seed"`
	ScratchpadDigestAtStart string               `json:"scratchpad_sha256_at_start"`
	SeedAfterScratchpad     string               `json:"seed_after_scratchpad"`
	AfterProgram            []answerAfterProgram `json:"after_program"`
	ScratchpadHash          string               `json:"scratchpad_hash"`
	Hash                    string               `json:"hash"`
}

// answerKeyWithADivisorOfTwo is a key whose second SuperscalarHash program
// multiplies by the reciprocal of 2 (see where it is used).
const answerKeyWithADivisorOfTwo = "CVN search for a key, number 2380390"

func answerWord(value uint64) string {
	var raw [8]byte
	binary.BigEndian.PutUint64(raw[:], value)
	return hex.EncodeToString(raw[:])
}

func answerDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// answerDice gives the same run of numbers every time (xorshift64*).
type answerDice struct{ state uint64 }

func (d *answerDice) next() uint64 {
	d.state ^= d.state >> 12
	d.state ^= d.state << 25
	d.state ^= d.state >> 27
	return d.state * 0x2545F4914F6CDD1D
}

func answerCacheOf(t *testing.T, cache *Cache, key []byte) answerCache {
	blocks := cache.GetMemory()
	hash := sha256.New()
	var raw [8]byte
	for b := range blocks {
		for _, word := range blocks[b] {
			binary.LittleEndian.PutUint64(raw[:], word)
			hash.Write(raw[:])
		}
	}
	out := answerCache{Key: hex.EncodeToString(key), MemoryDigest: hex.EncodeToString(hash.Sum(nil))}
	for i := 0; i < 4; i++ {
		out.FirstWords = append(out.FirstWords, answerWord(blocks[0][i]))
		out.SecondBlock = append(out.SecondBlock, answerWord(blocks[1][i]))
	}
	out.LastWord = answerWord(blocks[len(blocks)-1][len(blocks[0])-1])
	for i := range cache.programs {
		program := cache.programs[i]
		if len(program) == 0 {
			t.Fatal("the cache did not keep its programs: it must be made without the fast code generator")
		}
		written := answerSuperscalarProgram{AddressRegister: program.AddressRegister(), Instructions: []answerSuperscalarInstruction{}}
		for _, ins := range program.Program() {
			written.Instructions = append(written.Instructions, answerSuperscalarInstruction{ins.Opcode, ins.Dst, ins.Src, ins.Imm32, answerWord(ins.Imm64)})
		}
		out.Programs = append(out.Programs, written)
	}
	for _, number := range []uint64{0, 1, 2, 1000, 12345678, DatasetItemCount - 1, DatasetItemCount, 1 << 40} {
		var line RegisterLine
		cache.initDatasetItem(&line, number)
		item := answerItem{Number: number}
		for _, word := range line {
			item.Words = append(item.Words, answerWord(word))
		}
		out.Items = append(out.Items, item)
	}
	return out
}

// answerHashOf works a hash out step by step, the way CalculateHash does,
// and writes down what stands after each step.
func answerHashOf(vm *VM, key, input []byte) answerHash {
	s := vm.State
	out := answerHash{Key: hex.EncodeToString(key), Input: hex.EncodeToString(input)}
	s.HashState = blake2b.Sum512(input)
	out.Seed = hex.EncodeToString(s.HashState[:])
	vm.initScratchpad(s)
	out.ScratchpadDigestAtStart = answerDigest(s.Pad[:])
	out.SeedAfterScratchpad = hex.EncodeToString(s.HashState[:])

	runtime.LockOSThread()
	ResetRoundingMode(&s.RegisterFile)
	for chain := 0; chain < RANDOMX_PROGRAM_COUNT; chain++ {
		vm.run(s)
		out.AfterProgram = append(out.AfterProgram, answerAfterProgram{
			Registers: hex.EncodeToString(s.RegisterFile.Memory()[:]), RoundingMode: s.RegisterFile.FPRC,
			ScratchpadDigest: answerDigest(s.Pad[:]), ProgramDigest: answerDigest(s.Buffer[:]),
		})
		if chain < RANDOMX_PROGRAM_COUNT-1 {
			s.HashState = blake2b.Sum512(s.RegisterFile.Memory()[:])
		}
	}
	ResetRoundingMode(&s.RegisterFile)
	runtime.UnlockOSThread()

	aes.SoftAES{}.HashAes1Rx4(s.Pad[:], &s.HashState)
	out.ScratchpadHash = hex.EncodeToString(s.HashState[:])
	regMem := s.RegisterFile.Memory()
	copy(regMem[RegisterFileSize-RegistersCountFloat*2*8:], s.HashState[:])
	final := blake2b.Sum256(regMem[:])
	out.Hash = hex.EncodeToString(final[:])
	return out
}

// answerArithmetic works out sums, differences, products, quotients and
// square roots in each of the four rounding modes, with the processor
// itself set to that mode, on the kinds of numbers a RandomX program meets.
func answerArithmetic() map[string][][]string {
	dice := &answerDice{state: 0x9E3779B97F4A7C15}
	bits := func(f float64) string { return answerWord(math.Float64bits(f)) }
	fromInt := func() float64 { return float64(int32(dice.next())) }
	small := func() float64 { return SmallPositiveFloatBits(dice.next()) }
	masked := func() float64 { return MaskRegisterExponentMantissa(fromInt(), ExponentMask(dice.next())) }

	type pair struct{ a, b float64 }
	var sums, products, quotients []pair
	var roots []float64
	for i := 0; i < 300; i++ {
		sums = append(sums, pair{fromInt(), small()}, pair{fromInt(), fromInt()})
		products = append(products, pair{masked(), small()})
		quotients = append(quotients, pair{masked(), masked()})
		roots = append(roots, masked())
	}
	// Runs of the same operation, so that the numbers leave the range they
	// start in: a sum that grows, a product that grows until it is too large
	// to hold, a quotient that shrinks, a root taken again and again.
	for run := 0; run < 12; run++ {
		f, e, g, r := fromInt(), masked(), masked(), masked()
		for step := 0; step < 40; step++ {
			a, m := small(), masked()
			sums = append(sums, pair{f, a})
			products = append(products, pair{e, a})
			quotients = append(quotients, pair{g, m})
			roots = append(roots, r)
			// The runs are carried forward in the usual mode, so that the
			// same operands are tried in all four.
			f, e, g, r = f+a, e*a, g/m, math.Sqrt(r)
		}
	}
	for _, edge := range []pair{
		{0, 0}, {1, 1}, {1, -1}, {-1, 1}, {1, math.SmallestNonzeroFloat64}, {-1, math.SmallestNonzeroFloat64}, {1, -math.SmallestNonzeroFloat64},
		{math.MaxFloat64, math.MaxFloat64}, {-math.MaxFloat64, -math.MaxFloat64}, {math.MaxFloat64, 1}, {1 << 53, 1}, {-(1 << 53), -1}, {0.1, 0.2}, {-0.1, 0.3},
	} {
		sums = append(sums, edge)
	}
	for _, edge := range []pair{{math.MaxFloat64, 2}, {math.MaxFloat64, 1.0000000000000002}, {3, 1.0 / 3}, {1.0000000000000002, 1.0000000000000002}, {1e-200, 1e-200}, {5e-324, 3}} {
		products = append(products, edge)
	}
	for _, edge := range []pair{{1, 3}, {2, 3}, {1, 10}, {math.MaxFloat64, 0.5}, {5e-324, 3}, {1, math.MaxFloat64}, {9, 3}} {
		quotients = append(quotients, edge)
	}
	roots = append(roots, 2, 3, 4, 0.5, 1e300, 1e-300, 5e-324, math.MaxFloat64, 1.0000000000000002, 0, math.Inf(1))
	// Sums that come out as exactly nought. Rounding down, such a sum is
	// minus nought, unless both numbers added were plus nought. A program
	// can meet this: two equal numbers from the scratchpad, one taken from
	// the other.
	minusNought := math.Copysign(0, -1)
	for i := 0; i < 40; i++ {
		x := fromInt()
		sums = append(sums, pair{x, -x}, pair{-x, x}, pair{x, x})
	}
	sums = append(sums, pair{0, minusNought}, pair{minusNought, 0}, pair{minusNought, minusNought}, pair{5, 0}, pair{0, 5}, pair{minusNought, 5}, pair{5, minusNought})
	products = append(products, pair{math.Inf(1), small()}, pair{math.MaxFloat64, small()}, pair{math.MaxFloat64, 1})
	quotients = append(quotients, pair{math.Inf(1), masked()}, pair{math.MaxFloat64, masked()}, pair{math.MaxFloat64, 1})

	out := make(map[string][][]string)
	runtime.LockOSThread()
	for mode := uint8(0); mode < 4; mode++ {
		name := string('0' + mode)
		asm.SetRoundingMode(mode)
		for _, p := range sums {
			out["add_"+name] = append(out["add_"+name], []string{bits(p.a), bits(p.b), bits(p.a + p.b)})
			out["sub_"+name] = append(out["sub_"+name], []string{bits(p.a), bits(p.b), bits(p.a - p.b)})
		}
		for _, p := range products {
			out["mul_"+name] = append(out["mul_"+name], []string{bits(p.a), bits(p.b), bits(p.a * p.b)})
		}
		for _, p := range quotients {
			out["div_"+name] = append(out["div_"+name], []string{bits(p.a), bits(p.b), bits(p.a / p.b)})
		}
		for _, a := range roots {
			out["sqrt_"+name] = append(out["sqrt_"+name], []string{bits(a), bits(math.Sqrt(a))})
		}
	}
	asm.SetRoundingMode(uint8(0))
	runtime.UnlockOSThread()
	return out
}

func TestWriteTheRandomXAnswers(t *testing.T) {
	dir := os.Getenv("CVN_ANSWER_KEY_DIR")
	if dir == "" {
		t.Skip("CVN_ANSWER_KEY_DIR is not set: there is nowhere to write the answers")
	}
	name, settings := "randomx_cvn.json", "CVN's settings"
	if RANDOMX_ARGON_SALT == "RandomX\x03" {
		name, settings = "randomx_reference.json", "RandomX's published settings"
	}

	// The engine in its plainest form: no code generator and the AES
	// routines written out in Go. The fast forms must give the same hashes,
	// which is checked at the end.
	const plain = RANDOMX_FLAG_DEFAULT
	cache, err := NewCache(plain)
	if err != nil {
		t.Fatal(err)
	}
	defer cache.Close()
	fastCache, err := NewCache(GetFlags())
	if err != nil {
		t.Fatal(err)
	}
	defer fastCache.Close()

	keyThree := sha256.Sum256([]byte("CVN answer key: RandomX key one"))
	longKey := make([]byte, 75)
	for i := range longKey {
		longKey[i] = byte(i*7 + 1)
	}
	blockHeader, _ := hex.DecodeString("0b0b98bea7e805e0010a2126d287a2a0cc833d312cb786385a7c2f9de69d25537f584a9bc9977b00000000666fd8753bf61a8631f12984e3fd44f4014eca629276817b56f32e9b68bd82f416")
	type work struct {
		key    []byte
		inputs [][]byte
	}
	var caches []answerCache
	var hashes []answerHash
	for _, w := range []work{
		{[]byte("test key 000"), [][]byte{[]byte("This is a test"), []byte("Lorem ipsum dolor sit amet"), []byte("sed do eiusmod tempor incididunt ut labore et dolore magna aliqua")}},
		{[]byte("test key 001"), [][]byte{[]byte("sed do eiusmod tempor incididunt ut labore et dolore magna aliqua"), blockHeader}},
		{keyThree[:], [][]byte{[]byte("CVN"), {}, make([]byte, 43)}},
		// A key longer than 60 bytes: the programs are made from its first
		// 60 bytes only, the memory from all of it.
		{longKey, [][]byte{[]byte("a key of 75 bytes")}},
		// A key found by searching four million: its second program
		// multiplies by the reciprocal of 2. This engine keeps such a
		// divisor. RandomX's reference program draws again for nought and
		// for every power of two, so for this key it makes other programs
		// and other hashes, whatever the settings. What is written down
		// here is what this engine does.
		{[]byte(answerKeyWithADivisorOfTwo), [][]byte{[]byte("a key that draws a divisor of two")}},
	} {
		cache.Init(w.key)
		fastCache.Init(w.key)
		caches = append(caches, answerCacheOf(t, cache, w.key))
		if string(w.key) == answerKeyWithADivisorOfTwo {
			found := false
			for _, ins := range cache.programs[1].Program() {
				found = found || (ins.Opcode == S_IMUL_RCP && ins.Imm32 == 2)
			}
			if !found {
				t.Fatal("the key chosen for it no longer draws a divisor of two in its second program")
			}
		}
		vm, err := NewVM(plain, cache, nil)
		if err != nil {
			t.Fatal(err)
		}
		fastVM, err := NewVM(GetFlags(), fastCache, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, input := range w.inputs {
			written := answerHashOf(vm, w.key, input)
			var whole, fast [RANDOMX_HASH_SIZE]byte
			vm.CalculateHash(input, &whole)
			fastVM.CalculateHash(input, &fast)
			if written.Hash != hex.EncodeToString(whole[:]) || whole != fast {
				t.Fatalf("key %x, input %x: step by step the hash is %s, in one go %x, and by the fast engine %x", w.key, input, written.Hash, whole, fast)
			}
			hashes = append(hashes, written)
		}
		vm.Close()
		fastVM.Close()
	}

	state := [64]byte{}
	for i := range state {
		state[i] = byte(i)
	}
	type aesAnswers struct {
		State      string `json:"state"`
		Fill1R     string `json:"fill_1r_128_bytes"`
		StateAfter string `json:"state_after_fill_1r"`
		Fill4R     string `json:"fill_4r_128_bytes"`
		HashInput  string `json:"hash_input"`
		Hash1R     string `json:"hash_1r"`
	}
	var routines aesAnswers
	routines.State = hex.EncodeToString(state[:])
	working := state
	filled := make([]byte, 128)
	aes.SoftAES{}.FillAes1Rx4(&working, filled)
	routines.Fill1R, routines.StateAfter = hex.EncodeToString(filled), hex.EncodeToString(working[:])
	working = state
	aes.SoftAES{}.FillAes4Rx4(&working, filled)
	routines.Fill4R = hex.EncodeToString(filled)
	input := make([]byte, 192)
	for i := range input {
		input[i] = byte(i * 7)
	}
	var hashed [64]byte
	aes.SoftAES{}.HashAes1Rx4(input, &hashed)
	routines.HashInput, routines.Hash1R = hex.EncodeToString(input), hex.EncodeToString(hashed[:])

	file := struct {
		About          string                `json:"about"`
		Settings       string                `json:"settings"`
		ArgonSalt      string                `json:"argon_salt_hex"`
		DatasetExtra   uint64                `json:"dataset_extra_size"`
		DatasetItems   uint64                `json:"dataset_item_count,string"`
		MadeFromCommit string                `json:"made_from_commit"`
		Caches         []answerCache         `json:"caches"`
		Hashes         []answerHash          `json:"hashes"`
		AES            aesAnswers            `json:"aes"`
		Arithmetic     map[string][][]string `json:"arithmetic"`
	}{
		About:    "What the RandomX engine of the Go program works out at each stage of a hash, with " + settings + ". caches: for a key, a digest of the 256 MiB of memory made from it, the eight SuperscalarHash programs made from it, and items of the dataset worked out from both. hashes: for a key and an input, what stands after each step: the seed, the scratchpad as first filled, the registers and the scratchpad after each of the eight programs, and the hash. aes: the three AES routines on fixed bytes. arithmetic: sums, differences, products, quotients and square roots in each of the four rounding modes (0 to the nearest, 1 down, 2 up, 3 towards nought), worked out with the processor itself set to that mode; each entry is the operands and the result, as the 64 bits of each number. All 64-bit words are written with the highest digit first; bytes are written in their own order.",
		Settings: settings, ArgonSalt: hex.EncodeToString([]byte(RANDOMX_ARGON_SALT)), DatasetExtra: RANDOMX_DATASET_EXTRA_SIZE, DatasetItems: DatasetItemCount,
		MadeFromCommit: os.Getenv("CVN_ANSWER_KEY_COMMIT"), Caches: caches, Hashes: hashes, AES: routines, Arithmetic: answerArithmetic(),
	}
	raw, err := json.MarshalIndent(file, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %s (%d bytes)", name, len(raw))
}
