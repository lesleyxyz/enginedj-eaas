package store

import (
	"strconv"
	"strings"

	"enginedj-eaas/library"
)

// ParseKey reads a musical key in any common tag notation and returns
// Engine's key index (0 = C major/8B, 1 = A minor/8A, … 23 = D minor/7A):
//
//   - Camelot: "8A", "08A", "8b" (A = minor, B = major)
//   - Open Key: "1m" (A minor), "1d" (C major) … "12m", "12d"
//   - musical: a root A–G, an optional sharp or flat ("#", "♯", "b", "♭")
//     and a mode: nothing, "M", "maj" or "major" for major; "m", "min" or
//     "minor" for minor ("Am", "A minor", "Amin", "Bbm", "F#", "C major")
//
// Case (except for the single-letter modes "M" and "m") and surrounding or
// inner spaces are ignored. Anything else, including the ID3 "o" (off
// key), yields library.NoKey.
func ParseKey(s string) library.Key {
	s = strings.Join(strings.Fields(s), "")
	if s == "" {
		return library.NoKey
	}
	if s[0] >= '0' && s[0] <= '9' {
		return parseNumberedKey(s)
	}
	return parseMusicalKey(s)
}

// parseNumberedKey reads Camelot ("8A") and Open Key ("1m") names.
func parseNumberedKey(s string) library.Key {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	n, err := strconv.Atoi(s[:i])
	if err != nil || n < 1 || n > 12 || i != len(s)-1 {
		return library.NoKey
	}
	var camelot int
	var minor bool
	switch s[i] {
	case 'A', 'a':
		camelot, minor = n, true
	case 'B', 'b':
		camelot = n
	case 'M', 'm': // Open Key 1m = A minor = 8A
		camelot, minor = (n+6)%12+1, true
	case 'D', 'd': // Open Key 1d = C major = 8B
		camelot = (n+6)%12 + 1
	default:
		return library.NoKey
	}
	return camelotKey(camelot, minor)
}

// camelotKey converts a Camelot wheel position to Engine's index: 8B is 0
// and each step around the wheel adds two (minor keys are odd).
func camelotKey(n int, minor bool) library.Key {
	k := 2 * ((n + 4) % 12)
	if minor {
		k++
	}
	return library.Key(k)
}

// Semitones above C of the natural notes.
var noteSemitones = map[byte]int{'C': 0, 'D': 2, 'E': 4, 'F': 5, 'G': 7, 'A': 9, 'B': 11}

func parseMusicalKey(s string) library.Key {
	semitone, ok := noteSemitones[asciiUpperByte(s[0])]
	if !ok {
		return library.NoKey
	}
	rest := s[1:]
	switch {
	case strings.HasPrefix(rest, "#"):
		semitone, rest = semitone+1, rest[1:]
	case strings.HasPrefix(rest, "♯"):
		semitone, rest = semitone+1, rest[len("♯"):]
	case strings.HasPrefix(rest, "b"):
		semitone, rest = semitone+11, rest[1:]
	case strings.HasPrefix(rest, "♭"):
		semitone, rest = semitone+11, rest[len("♭"):]
	}
	var minor bool
	switch mode := strings.ToLower(rest); {
	case rest == "M", mode == "", mode == "maj", mode == "major":
	case mode == "m", mode == "min", mode == "minor":
		minor = true
	default:
		return library.NoKey
	}
	// Minor keys sit with their relative major (three semitones up); the
	// Camelot number walks the circle of fifths with C major at 8.
	if minor {
		semitone += 3
	}
	fifths := semitone * 7 % 12
	return camelotKey((fifths+7)%12+1, minor)
}

func asciiUpperByte(c byte) byte {
	if 'a' <= c && c <= 'z' {
		return c - 'a' + 'A'
	}
	return c
}
