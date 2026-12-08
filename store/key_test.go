package store

import (
	"strconv"
	"strings"
	"testing"

	"enginedj-eaas/library"
)

// engineKeys lists Engine's 24 key indexes with their Camelot name and the
// spellings of their root (enharmonic equivalents included).
var engineKeys = []struct {
	key     library.Key
	camelot string
	roots   []string // with "#" for sharp and "b" for flat
	minor   bool
}{
	{0, "8B", []string{"C", "B#"}, false},
	{1, "8A", []string{"A"}, true},
	{2, "9B", []string{"G"}, false},
	{3, "9A", []string{"E", "Fb"}, true},
	{4, "10B", []string{"D"}, false},
	{5, "10A", []string{"B", "Cb"}, true},
	{6, "11B", []string{"A"}, false},
	{7, "11A", []string{"F#", "Gb"}, true},
	{8, "12B", []string{"E", "Fb"}, false},
	{9, "12A", []string{"C#", "Db"}, true},
	{10, "1B", []string{"B", "Cb"}, false},
	{11, "1A", []string{"G#", "Ab"}, true},
	{12, "2B", []string{"F#", "Gb"}, false},
	{13, "2A", []string{"D#", "Eb"}, true},
	{14, "3B", []string{"Db", "C#"}, false},
	{15, "3A", []string{"Bb", "A#"}, true},
	{16, "4B", []string{"Ab", "G#"}, false},
	{17, "4A", []string{"F", "E#"}, true},
	{18, "5B", []string{"Eb", "D#"}, false},
	{19, "5A", []string{"C", "B#"}, true},
	{20, "6B", []string{"Bb", "A#"}, false},
	{21, "6A", []string{"G"}, true},
	{22, "7B", []string{"F", "E#"}, false},
	{23, "7A", []string{"D"}, true},
}

// notations returns every way the tests spell a key.
func notations(camelot string, roots []string, minor bool) []string {
	n := camelot[:len(camelot)-1]
	letter := camelot[len(camelot)-1:]
	out := []string{camelot, "0" + camelot, strings.ToLower(camelot), " " + n + " " + letter + " "}

	// Open Key: 1d = C major (8B), 1m = A minor (8A).
	number, _ := strconv.Atoi(n)
	open := (number+4)%12 + 1
	mode := "d"
	if minor {
		mode = "m"
	}
	out = append(out, strconv.Itoa(open)+mode, strconv.Itoa(open)+strings.ToUpper(mode), "0"+strconv.Itoa(open)+mode)

	for _, root := range roots {
		unicode := root
		if len(root) == 2 {
			unicode = root[:1] + map[byte]string{'#': "♯", 'b': "♭"}[root[1]]
		}
		for _, r := range []string{root, unicode, strings.ToLower(root[:1]) + root[1:]} {
			if minor {
				out = append(out, r+"m", r+" minor", r+"min", r+"Minor", r+" MIN", r+" m")
			} else {
				out = append(out, r, r+" major", r+"maj", r+"Major", r+" MAJ", r+"M")
			}
		}
	}
	return out
}

func TestParseKeyAllNotations(t *testing.T) {
	if len(engineKeys) != 24 {
		t.Fatalf("%d keys in the table", len(engineKeys))
	}
	for _, k := range engineKeys {
		if got := k.key.Camelot(); got != k.camelot {
			t.Fatalf("table error: key %d is %s, not %s", k.key, got, k.camelot)
		}
		for _, s := range notations(k.camelot, k.roots, k.minor) {
			if got := ParseKey(s); got != k.key {
				t.Errorf("ParseKey(%q) = %d (%s), want %d (%s)", s, got, got.Camelot(), k.key, k.camelot)
			}
		}
	}
}

func TestParseKeyRequirementExamples(t *testing.T) {
	for in, want := range map[string]library.Key{
		"8A": 1, "08A": 1, "Am": 1, "A minor": 1, "Amin": 1, "A#m": 15, "Bbm": 15, "C": 0, "C major": 0, "Cmaj": 0,
		"1m": 1, "1d": 0, "B♭m": 15, "A♯m": 15, "Dm": 23, "7A": 23, "12m": 23,
	} {
		if got := ParseKey(in); got != want {
			t.Errorf("ParseKey(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestParseKeyRejects(t *testing.T) {
	for _, s := range []string{
		"", " ", "o", "H", "Hm", "X", "Am7", "A dorian", "A##", "Bbb", "A#b", "Cmajor minor", "Cmajr", "C maj7",
		"0A", "13A", "8C", "8", "A8", "8AB", "-1A", "1x", "13d", "0m", "Am/8A", "8A - Am", "♯A", "#",
	} {
		if got := ParseKey(s); got != library.NoKey {
			t.Errorf("ParseKey(%q) = %d (%s), want NoKey", s, got, got.Camelot())
		}
	}
}
