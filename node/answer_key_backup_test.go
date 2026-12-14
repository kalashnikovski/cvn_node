//go:build answerkey

package node

// THE ANSWER KEY: BACKUPS OF THE CHAIN FILE
//
// Like answer_key_test.go, this file is not part of the program and is built
// only when asked for by name. It writes down what backup.go says and does
// that does not depend on how a chain file is laid out inside (the Rust
// program keeps its chain in another kind of file, so a backup made by one
// program cannot be read by the other, and nothing here asks it to be):
//
//   - what a report of a checked file says of itself, in the machine's own
//     time (the run sets time.Local to UTC, and for two cases to a distance
//     from it);
//   - what a backup is called for a height and a moment, and what every
//     backup of a network is called before its block number;
//   - which files in a folder are this network's backups and in what order
//     they come, and when the newest is old enough for another to be made.
//
// To write the file:
//
//	CVN_ANSWER_KEY_DIR=FOLDER go test -tags answerkey -run 'TestWriteBackupAnswers$' -count=1 ./node/

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

type backupReportAnswer struct {
	Note string `json:"note"`
	// How many seconds the machine's own time was ahead of UTC.
	EastOfUTC     int64  `json:"east_of_utc"`
	Height        int64  `json:"height"`
	TipTime       int64  `json:"tip_time"`
	CoinsUnits    int64  `json:"coins_units"`
	SetAsideUnits int64  `json:"set_aside_units"`
	VaultUnits    int64  `json:"vault_units"`
	Sentence      string `json:"sentence"`
}

type backupNameAnswer struct {
	// The chain file's name, and what every backup of its chain is called
	// before the block number.
	ChainFile string `json:"chain_file"`
	Prefix    string `json:"prefix"`
	Directory string `json:"directory"`
	// A backup of it: the height, the moment in seconds since 1970 (UTC),
	// and the name.
	Height int64  `json:"height"`
	Made   int64  `json:"made"`
	Name   string `json:"name"`
}

type backupFileAnswer struct {
	Name  string `json:"name"`
	IsDir bool   `json:"is_dir"`
	// When the file was last changed, in seconds since 1970.
	Changed int64 `json:"changed"`
}

type backupDueAnswer struct {
	EverySeconds int64 `json:"every_seconds"`
	Now          int64 `json:"now"`
	Due          bool  `json:"due"`
}

type backupFolderAnswer struct {
	Note      string             `json:"note"`
	ChainFile string             `json:"chain_file"`
	Files     []backupFileAnswer `json:"files"`
	// The folder is not there at all.
	NoFolder bool `json:"no_folder"`
	// The backups, newest first, by their names.
	Listed []string          `json:"listed"`
	Due    []backupDueAnswer `json:"due"`
}

type backupAnswers struct {
	Reports []backupReportAnswer `json:"reports"`
	Names   []backupNameAnswer   `json:"names"`
	Folders []backupFolderAnswer `json:"folders"`
}

// backupMoment is a fixed moment, in seconds since 1970.
func backupMoment(year int, month time.Month, day, hour, minute, second int) int64 {
	return time.Date(year, month, day, hour, minute, second, 0, time.UTC).Unix()
}

func backupReportAnswers(t *testing.T) []backupReportAnswer {
	t.Helper()
	saved := time.Local
	defer func() { time.Local = saved }()

	type reportCase struct {
		note string
		east int64
		r    chainFileReport
	}
	noon := backupMoment(2026, time.October, 14, 12, 0, 0)
	cases := []reportCase{
		{"a short chain, no coins set aside", 0, chainFileReport{Height: 7, TipTime: noon, CoinsUnits: 7*5000000000 - 99000000, VaultUnits: 99000000}},
		{"the first block", 0, chainFileReport{Height: 0, TipTime: backupMoment(2026, time.January, 1, 0, 0, 0)}},
		{"a day with one digit, and an hour and a minute with one digit", 0, chainFileReport{Height: 12, TipTime: backupMoment(2026, time.March, 2, 3, 4, 5), CoinsUnits: 600000000000}},
		{"what is set aside is told", 0, chainFileReport{Height: 90000, TipTime: noon, CoinsUnits: 4500000000000, SetAsideUnits: 123456789, VaultUnits: 5000000000}},
		{"what is set aside is nought, so nothing is told of it", 0, chainFileReport{Height: 31, TipTime: noon, CoinsUnits: 1550000000, SetAsideUnits: 0, VaultUnits: 0}},
		{"a day with two digits, at the end of a year", 0, chainFileReport{Height: 4000, TipTime: backupMoment(2027, time.December, 31, 23, 59, 59), CoinsUnits: 100, VaultUnits: 1}},
		{"a leap day", 0, chainFileReport{Height: 123456, TipTime: backupMoment(2028, time.February, 29, 23, 0, 0), CoinsUnits: 210000000000000, VaultUnits: 12345678}},
		{"midnight", 0, chainFileReport{Height: 5, TipTime: backupMoment(2026, time.July, 4, 0, 0, 0), CoinsUnits: 5, VaultUnits: 5}},
		{"every month has its name: September", 0, chainFileReport{Height: 8, TipTime: backupMoment(2026, time.September, 9, 9, 9, 9), CoinsUnits: 1, VaultUnits: 0}},
		{"the most there can be", 0, chainFileReport{Height: 9007199254740991, TipTime: backupMoment(2100, time.January, 1, 0, 0, 0), CoinsUnits: 210000000000000000, SetAsideUnits: 1, VaultUnits: 100000000}},
		{"a machine five and a half hours ahead of UTC", 19800, chainFileReport{Height: 7, TipTime: backupMoment(2026, time.October, 14, 22, 45, 0), CoinsUnits: 3500000000, VaultUnits: 0}},
		{"a machine eight hours behind UTC, over a change of day", -28800, chainFileReport{Height: 7, TipTime: backupMoment(2026, time.November, 1, 3, 30, 0), CoinsUnits: 3500000000, SetAsideUnits: 5, VaultUnits: 0}},
		{"the Unix day itself", 0, chainFileReport{Height: 1, TipTime: 0, CoinsUnits: 0, VaultUnits: 0}},
	}
	var answers []backupReportAnswer
	for _, c := range cases {
		time.Local = time.FixedZone("answer", int(c.east))
		answers = append(answers, backupReportAnswer{
			Note: c.note, EastOfUTC: c.east, Height: c.r.Height, TipTime: c.r.TipTime,
			CoinsUnits: c.r.CoinsUnits, SetAsideUnits: c.r.SetAsideUnits, VaultUnits: c.r.VaultUnits,
			Sentence: c.r.String(),
		})
	}
	return answers
}

// backupNameFor is what writeBackup calls a backup of a chain at a height,
// made at a moment: its own expression, with the moment given and not read.
func backupNameFor(prefix string, height, made int64) string {
	return fmt.Sprintf("%s%08d_%s.db", prefix, height, time.Unix(made, 0).UTC().Format("20060102-150405"))
}

func backupNameAnswers(t *testing.T) []backupNameAnswer {
	t.Helper()
	saved := BlockchainFile
	defer func() { BlockchainFile = saved }()

	var answers []backupNameAnswer
	for _, file := range []string{"cvn_devnet.db", "cvn_testnet.db", filepath.Join("data", "cvn_mainnet.db"), "chain.db", "odd.name", "chain.db.db"} {
		BlockchainFile = file
		for _, c := range []struct{ height, made int64 }{
			{0, 0},
			{7, backupMoment(2026, time.October, 14, 12, 0, 0)},
			{12345678, backupMoment(2027, time.December, 31, 23, 59, 59)},
			{123456789, backupMoment(2028, time.February, 29, 0, 0, 1)},
		} {
			answers = append(answers, backupNameAnswer{
				ChainFile: filepath.ToSlash(file), Prefix: backupNamePrefix(),
				Directory: filepath.ToSlash(backupDirectory()),
				Height:    c.height, Made: c.made, Name: backupNameFor(backupNamePrefix(), c.height, c.made),
			})
		}
	}
	return answers
}

// theRealNameLooksLikeTheFormula makes a backup of a real test chain and
// holds the name it was given to the shape the answers are written in.
func theRealNameLooksLikeTheFormula(t *testing.T) {
	t.Helper()
	buildChainForBackup(t)
	path, report, err := writeBackup(filepath.Join(t.TempDir(), "backups"), 7)
	if err != nil {
		t.Fatal(err)
	}
	shape := regexp.MustCompile("^" + regexp.QuoteMeta(backupNamePrefix()) + fmt.Sprintf("%08d", report.Height) + `_\d{8}-\d{6}\.db$`)
	if !shape.MatchString(filepath.Base(path)) {
		t.Fatalf("the backup is called %s, which is not what backupNameFor writes", filepath.Base(path))
	}
}

func backupFolderAnswers(t *testing.T) []backupFolderAnswer {
	t.Helper()
	saved := BlockchainFile
	defer func() { BlockchainFile = saved }()
	BlockchainFile = filepath.Join("somewhere", "cvn_devnet.db")

	day := int64(24 * 3600)
	base := backupMoment(2026, time.October, 14, 12, 0, 0)
	type fileCase struct {
		name  string
		isDir bool
		at    int64
	}
	cases := []struct {
		note     string
		noFolder bool
		files    []fileCase
		nows     []int64
		everies  []int64
	}{
		{
			note: "no folder at all", noFolder: true,
			nows: []int64{base}, everies: []int64{day},
		},
		{
			note: "an empty folder", nows: []int64{base}, everies: []int64{day},
		},
		{
			note: "three backups of this network, written in no order",
			files: []fileCase{
				{"cvn_devnet_block00000009_20261013-120000.db", false, base - 1*day},
				{"cvn_devnet_block00000003_20261011-120000.db", false, base - 3*day},
				{"cvn_devnet_block00000006_20261012-120000.db", false, base - 2*day},
			},
			nows:    []int64{base, base - 1*day, base - 1*day + 3600, base + 3600, base - 5*day},
			everies: []int64{3600, day, 2 * day},
		},
		{
			note: "what is passed over: a folder with a backup's name, another network's backups, a file that does not end in .db, a file being written, a file of no relation",
			files: []fileCase{
				{"cvn_devnet_block00000009_20261013-120000.db", false, base - 10*3600},
				{"cvn_devnet_block00000011_20261014-110000.db", true, base - 3600},
				{"cvn_testnet_block00000020_20261014-110000.db", false, base - 60},
				{"cvn_devnet_block00000010_20261014-110000.bak", false, base - 30},
				{"cvn_devnet_block.writing", false, base - 20},
				{"readme.txt", false, base - 10},
				{"cvn_devnet_block", false, base - 5},
			},
			nows:    []int64{base, base + 14*3600},
			everies: []int64{3600, 10 * 3600, 11 * 3600, day},
		},
		{
			note: "the newest backup is not the one with the highest block or the latest name",
			files: []fileCase{
				{"cvn_devnet_block00000100_20261014-100000.db", false, base - 5*day},
				{"cvn_devnet_block00000005_20261001-100000.db", false, base - 30},
			},
			nows:    []int64{base},
			everies: []int64{60, 3600},
		},
	}
	var answers []backupFolderAnswer
	for _, c := range cases {
		directory := filepath.Join(t.TempDir(), "backups")
		if !c.noFolder {
			if err := os.MkdirAll(directory, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		answer := backupFolderAnswer{Note: c.note, ChainFile: filepath.ToSlash(BlockchainFile), NoFolder: c.noFolder}
		for _, f := range c.files {
			path := filepath.Join(directory, f.name)
			if f.isDir {
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			changed := time.Unix(f.at, 0)
			if err := os.Chtimes(path, changed, changed); err != nil {
				t.Fatal(err)
			}
			answer.Files = append(answer.Files, backupFileAnswer{Name: f.name, IsDir: f.isDir, Changed: f.at})
		}
		for _, path := range listBackups(directory) {
			answer.Listed = append(answer.Listed, strings.TrimPrefix(filepath.ToSlash(path), filepath.ToSlash(directory)+"/"))
		}
		if answer.Listed == nil {
			answer.Listed = []string{}
		}
		for _, every := range c.everies {
			for _, now := range c.nows {
				answer.Due = append(answer.Due, backupDueAnswer{
					EverySeconds: every, Now: now,
					Due: backupIsDue(directory, time.Duration(every)*time.Second, time.Unix(now, 0)),
				})
			}
		}
		answers = append(answers, answer)
	}
	return answers
}

func TestWriteBackupAnswers(t *testing.T) {
	// The directory is asked for first: with none named there is nothing to
	// write, and the cases below are not run.
	answerKeyDir(t)
	answers := backupAnswers{
		Reports: backupReportAnswers(t),
		Names:   backupNameAnswers(t),
		Folders: backupFolderAnswers(t),
	}
	theRealNameLooksLikeTheFormula(t)
	writeAnswerFile(t, "backups.json",
		"What the program says of a file that passed the check of a backup (in the machine's own time, which is UTC but for two cases that name their distance from it), what a backup is called for a height and a moment, and which files in a folder are a network's backups, in what order, and when another is due. Nothing here depends on how a chain file is laid out inside.",
		answers)
}
