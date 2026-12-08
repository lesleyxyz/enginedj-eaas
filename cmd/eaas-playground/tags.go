package main

import (
	"bytes"
	"image"
	"image/jpeg"
	_ "image/png" // embedded covers are JPEG or PNG
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/dhowden/tag"
	"golang.org/x/image/draw"

	"enginedj-eaas/audioinfo"
	"enginedj-eaas/library"
)

// artworkSize is the thumbnail bound Engine DJ uses for list artwork: large
// covers are scaled to fit 256x256 so a 25-track page stays far below the
// 4 MB message limit of the players' gRPC client.
const artworkSize = 256

// describe returns the track a file announces (tags, duration) and its
// embedded artwork as a JPEG thumbnail (nil if none). Unreadable tags leave
// the file-name title.
func describe(path string) (library.Track, []byte) {
	base := filepath.Base(path)
	t := library.Track{
		Title:    strings.TrimSuffix(base, filepath.Ext(base)),
		Filename: base,
		Key:      library.NoKey,
	}
	if info, err := audioinfo.ReadFile(path); err == nil {
		t.Length = int(info.Duration.Seconds())
	}
	f, err := os.Open(path)
	if err != nil {
		return t, nil
	}
	defer f.Close()
	m, err := tag.ReadFrom(f)
	if err != nil {
		return t, nil
	}
	if s := strings.TrimSpace(m.Title()); s != "" {
		t.Title = s
	}
	t.Artist = strings.TrimSpace(m.Artist())
	t.Album = strings.TrimSpace(m.Album())
	t.Genre = strings.TrimSpace(m.Genre())
	t.Comment = strings.TrimSpace(m.Comment())
	t.Composer = strings.TrimSpace(m.Composer())
	t.Year = m.Year()
	raw := m.Raw()
	text := func(names ...string) string {
		for _, n := range names {
			if s, ok := raw[n].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
		return ""
	}
	t.Label = text("TPUB", "LABEL", "ORGANIZATION", "label", "organization")
	t.Remixer = text("TPE4")
	if bpm, err := strconv.ParseFloat(strings.ReplaceAll(text("TBPM", "BPM", "bpm"), ",", "."), 64); err == nil && bpm > 0 {
		t.BPM = &bpm
	}
	t.Key = parseKey(text("TKEY", "INITIALKEY", "KEY", "initialkey", "key"))
	var art []byte
	if p := m.Picture(); p != nil {
		art = thumbnail(p.Data)
	}
	return t, art
}

// thumbnail decodes a cover and re-encodes it as a JPEG no larger than
// artworkSize on its longer side; nil if it cannot be decoded.
func thumbnail(data []byte) []byte {
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w > artworkSize || h > artworkSize {
		if w >= h {
			w, h = artworkSize, max(1, h*artworkSize/w)
		} else {
			w, h = max(1, w*artworkSize/h), artworkSize
		}
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Src, nil)
		img = dst
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 80}); err != nil {
		return nil
	}
	return out.Bytes()
}

// musicalKeys maps musical key names (as written by tagging tools) to
// Engine's key index order (0 = C major/8B, 1 = A minor/8A, ...).
var musicalKeys = map[string]library.Key{
	"C": 0, "Am": 1, "G": 2, "Em": 3, "D": 4, "Bm": 5, "A": 6, "F#m": 7, "E": 8, "C#m": 9, "B": 10, "G#m": 11,
	"F#": 12, "D#m": 13, "Db": 14, "Bbm": 15, "Ab": 16, "Fm": 17, "Eb": 18, "Cm": 19, "Bb": 20, "Gm": 21, "F": 22, "Dm": 23,
	"Gb": 12, "Ebm": 13, "C#": 14, "A#m": 15, "G#": 16, "D#": 18, "A#": 20, "Dbm": 9, "Abm": 11, "Cb": 10, "E#": 22,
}

// parseKey accepts Camelot ("8A", "08A"), Open Key ("1m", "1d") and musical
// ("Am", "A minor", "C#", "Bbmaj") notations.
func parseKey(s string) library.Key {
	s = strings.TrimSpace(s)
	if s == "" {
		return library.NoKey
	}
	if k, ok := library.KeyFromCamelot(strings.ToUpper(strings.TrimLeft(s, "0"))); ok {
		return k
	}
	if n, err := strconv.Atoi(s[:len(s)-1]); err == nil && n >= 1 && n <= 12 {
		// Open Key: 1m = A minor (8A), 1d = C major (8B).
		camelot := (n+6)%12 + 1
		switch strings.ToLower(s[len(s)-1:]) {
		case "m":
			if k, ok := library.KeyFromCamelot(strconv.Itoa(camelot) + "A"); ok {
				return k
			}
		case "d":
			if k, ok := library.KeyFromCamelot(strconv.Itoa(camelot) + "B"); ok {
				return k
			}
		}
	}
	r := strings.NewReplacer("♯", "#", "♭", "b", " ", "")
	norm := r.Replace(s)
	lower := strings.ToLower(norm)
	minor := false
	for _, suffix := range []string{"minor", "min", "m"} {
		if strings.HasSuffix(lower, suffix) && len(norm) > len(suffix) {
			norm, minor = norm[:len(norm)-len(suffix)], true
			break
		}
	}
	if !minor {
		for _, suffix := range []string{"major", "maj"} {
			if strings.HasSuffix(strings.ToLower(norm), suffix) {
				norm = norm[:len(norm)-len(suffix)]
				break
			}
		}
	}
	if norm == "" {
		return library.NoKey
	}
	norm = strings.ToUpper(norm[:1]) + norm[1:]
	if minor {
		norm += "m"
	}
	if k, ok := musicalKeys[norm]; ok {
		return k
	}
	return library.NoKey
}
