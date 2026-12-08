package store

import (
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"enginedj-eaas/library"

	"github.com/dhowden/tag"
)

// fileTags is the metadata Import takes from an audio file's tags.
type fileTags struct {
	title, artist, album, genre, comment, label, composer, remixer string

	year    int
	bpm     *float64
	key     library.Key
	picture []byte // embedded picture as stored (JPEG, PNG, …)
}

// tagSource is an open audio file.
type tagSource interface {
	io.ReadSeeker
	io.ReaderAt
}

// readTags reads the tags of an audio file: ID3v1/v2 (also as a chunk of
// WAV and AIFF files), MP4 atoms and Vorbis comments (FLAC, Ogg) through
// github.com/dhowden/tag, plus the frames it leaves raw (BPM, key, label,
// remixer) and RIFF INFO lists. A file without readable tags returns empty
// tags and the reason; damaged tags never panic.
func readTags(r tagSource, size int64) (t fileTags, err error) {
	defer func() {
		if p := recover(); p != nil {
			t, err = fileTags{key: library.NoKey}, fmt.Errorf("store: tags: unreadable (%v)", p)
		}
	}()
	t = fileTags{key: library.NoKey}
	head := make([]byte, 12)
	n, _ := r.ReadAt(head, 0)
	head = head[:n]
	if n >= 4 && !picturesOK(r, string(head[:4]), size) {
		return t, fmt.Errorf("store: tags: damaged picture metadata")
	}

	var (
		m     tag.Metadata
		other bool // tags found outside dhowden/tag
	)
	switch {
	case n == 12 && isRIFFWave(head):
		var info map[string]string
		m, info, err = riffTags(r, size)
		t.fromRIFFInfo(info)
		other = len(info) > 0
	case n == 12 && isAIFF(head):
		m, err = aiffTags(r, size)
	default:
		isMP4 := n >= 8 && string(head[4:8]) == "ftyp"
		var src io.ReadSeeker = r
		if isMP4 {
			src = &mp4Guard{ReadSeeker: r}
		}
		if _, err = src.Seek(0, io.SeekStart); err == nil {
			m, err = tag.ReadFrom(src)
		}
		if err != nil && n >= 3 && string(head[:3]) == "ID3" {
			// A damaged ID3v2 tag: an ID3v1 tag at the end may still help.
			if v1, v1err := tag.ReadID3v1Tags(r); v1err == nil {
				m, err = v1, nil
			}
		}
		if isMP4 {
			// dhowden/tag misreads tmpo and the freeform atoms, rejects
			// files with implicitly typed cover art and finds nothing when a
			// 64-bit mdat precedes moov: read the atoms directly too.
			items := mp4Items(r, size)
			t.fromMP4(items)
			other = len(items) > 0
		}
	}
	if m == nil {
		if other {
			return t, nil
		}
		if err == nil {
			err = tag.ErrNoTagsFound
		}
		return t, fmt.Errorf("store: tags: %w", err)
	}
	t.fromMetadata(m)
	return t, nil
}

// fromMetadata fills t from what dhowden/tag decoded; values already set
// (from a RIFF INFO list) are only replaced by non-empty ones.
func (t *fileTags) fromMetadata(m tag.Metadata) {
	set := func(field *string, v string) {
		if v = cleanText(v); v != "" {
			*field = v
		}
	}
	set(&t.title, m.Title())
	set(&t.artist, m.Artist())
	set(&t.album, m.Album())
	set(&t.genre, m.Genre())
	if p := m.Picture(); p != nil && len(p.Data) > 0 && t.picture == nil {
		t.picture = p.Data
	}
	raw := m.Raw()
	switch m.Format() {
	case tag.ID3v2_2, tag.ID3v2_3, tag.ID3v2_4:
		set(&t.composer, m.Composer())
		set(&t.comment, id3Comment(raw))
		set(&t.label, rawText(raw, "TPUB", "TPB"))
		set(&t.remixer, rawText(raw, "TPE4", "TP4"))
		t.setBPM(rawText(raw, "TBPM", "TBP"))
		t.setKey(rawText(raw, "TKEY", "TKE"))
		t.setYear(m.Year(), rawText(raw, "TDRC", "TYER", "TYE", "TDOR", "TORY", "TOR"))
		if p := id3FrontCover(raw); p != nil {
			t.picture = p
		}
	case tag.VORBIS:
		set(&t.comment, m.Comment())
		set(&t.composer, rawText(raw, "composer")) // m.Composer() falls back to the artist
		set(&t.label, rawText(raw, "label", "organization", "publisher"))
		set(&t.remixer, rawText(raw, "remixer", "mixartist"))
		t.setBPM(rawText(raw, "bpm", "tempo"))
		t.setKey(rawText(raw, "initialkey", "key"))
		t.setYear(0, rawText(raw, "date", "year", "originaldate"))
	default: // MP4 (BPM and key come from fromMP4), ID3v1
		set(&t.comment, m.Comment())
		set(&t.composer, m.Composer())
		t.setYear(m.Year(), "")
	}
}

// fromMP4 fills t from MP4 items read directly: the BPM (tmpo, or a
// freeform BPM), key, label and remixer that dhowden/tag misses, and every
// other field, which fromMetadata then replaces with what dhowden/tag read.
func (t *fileTags) fromMP4(items map[string][]byte) {
	text := func(names ...string) string {
		for _, n := range names {
			if v := cleanText(string(items[n])); v != "" {
				return v
			}
		}
		return ""
	}
	if v := items["tmpo"]; len(v) > 0 && len(v) <= 8 {
		var n uint64
		for _, b := range v {
			n = n<<8 | uint64(b)
		}
		t.setBPM(strconv.FormatUint(n, 10))
	}
	if t.bpm == nil {
		t.setBPM(text("bpm"))
	}
	t.setKey(text("initialkey", "key"))
	t.label = text("label", "publisher")
	t.remixer = text("remixer", "mixartist")
	t.title, t.artist, t.album = text("\xa9nam"), text("\xa9ART", "\xa9art"), text("\xa9alb")
	t.genre, t.comment, t.composer = text("\xa9gen"), text("\xa9cmt"), text("\xa9wrt")
	t.setYear(0, text("\xa9day"))
	if p := items["covr"]; len(p) > 0 {
		t.picture = p
	}
}

// fromRIFFInfo takes the fields of a WAV file's LIST/INFO chunk.
func (t *fileTags) fromRIFFInfo(info map[string]string) {
	t.title, t.artist, t.album = info["INAM"], info["IART"], info["IPRD"]
	t.genre, t.comment = info["IGNR"], info["ICMT"]
	t.setYear(0, info["ICRD"])
}

func (t *fileTags) setBPM(s string) {
	if bpm, ok := parseBPM(s); ok {
		t.bpm = &bpm
	}
}

func (t *fileTags) setKey(s string) {
	if k := ParseKey(s); k != library.NoKey {
		t.key = k
	}
}

// setYear keeps a plausible year: the decoded one, else the leading digits
// of a raw date ("2019", "2019-05-01", "2019-05").
func (t *fileTags) setYear(decoded int, raw string) {
	switch {
	case decoded > 0 && decoded < 10000:
		t.year = decoded
	case leadingYear(raw) > 0:
		t.year = leadingYear(raw)
	}
}

// parseBPM reads a tempo such as "128", "127.98" or "127,98" (leading
// number only); values outside (0, 1000) are rejected.
func parseBPM(s string) (float64, bool) {
	s = strings.ReplaceAll(strings.TrimSpace(s), ",", ".")
	end := 0
	for end < len(s) && (s[end] >= '0' && s[end] <= '9' || s[end] == '.') {
		end++
	}
	v, err := strconv.ParseFloat(s[:end], 64)
	if err != nil || v <= 0 || v >= 1000 {
		return 0, false
	}
	return v, true
}

func leadingYear(s string) int {
	s = strings.TrimSpace(s)
	if len(s) < 4 {
		return 0
	}
	y, err := strconv.Atoi(s[:4])
	if err != nil || y <= 0 {
		return 0
	}
	return y
}

// rawText returns the first non-empty text frame among names.
func rawText(raw map[string]any, names ...string) string {
	for _, n := range names {
		if s, ok := raw[n].(string); ok {
			if s = cleanText(s); s != "" {
				return s
			}
		}
	}
	return ""
}

// id3Comment picks the user comment among COMM frames: the one without a
// description, else the first that is not an iTunes data frame (iTunNORM,
// iTunSMPB, …).
func id3Comment(raw map[string]any) string {
	var fallback string
	for _, key := range sortedKeys(raw, "COMM", "COM") {
		c, ok := raw[key].(*tag.Comm)
		if !ok {
			continue
		}
		text := c.Text
		if text == "" {
			text = c.Description
		}
		switch {
		case c.Description == "":
			return text
		case fallback == "" && !strings.HasPrefix(c.Description, "iTun"):
			fallback = text
		}
	}
	return fallback
}

// id3FrontCover returns the front cover among several APIC frames.
func id3FrontCover(raw map[string]any) []byte {
	for _, key := range sortedKeys(raw, "APIC", "PIC") {
		if p, ok := raw[key].(*tag.Picture); ok && p.Type == "Cover (front)" && len(p.Data) > 0 {
			return p.Data
		}
	}
	return nil
}

// sortedKeys lists the raw frame keys dhowden/tag gives repeated frames
// ("COMM", "COMM_0", "COMM_1" …) in frame order.
func sortedKeys(raw map[string]any, names ...string) []string {
	var keys []string
	for k := range raw {
		for _, n := range names {
			if k == n || strings.HasPrefix(k, n+"_") {
				keys = append(keys, k)
			}
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if len(keys[i]) != len(keys[j]) {
			return len(keys[i]) < len(keys[j])
		}
		return keys[i] < keys[j]
	})
	return keys
}

// cleanText trims spaces and the NUL padding some taggers leave.
func cleanText(s string) string {
	return strings.TrimSpace(strings.Trim(s, "\x00"))
}
