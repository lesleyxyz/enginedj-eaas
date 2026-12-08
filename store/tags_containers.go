package store

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/dhowden/tag"
)

func isRIFFWave(head []byte) bool {
	switch string(head[:4]) {
	case "RIFF", "RF64", "BW64":
		return string(head[8:12]) == "WAVE"
	}
	return false
}

func isAIFF(head []byte) bool {
	return string(head[:4]) == "FORM" && (string(head[8:12]) == "AIFF" || string(head[8:12]) == "AIFC")
}

// chunks calls fn with the id, body offset and body size of each chunk of
// a RIFF (little-endian sizes) or IFF (big-endian) file until fn returns
// false. Bodies are padded to even sizes. In RF64/BW64 files a data chunk
// sized 0xFFFFFFFF takes its size from the ds64 chunk, so that the chunks
// after the audio are found.
func chunks(r io.ReaderAt, size int64, order binary.ByteOrder, fn func(id string, off, n int64) bool) {
	h := make([]byte, 8)
	ds64Data := int64(-1)
	for pos := int64(12); pos+8 <= size; {
		if _, err := r.ReadAt(h, pos); err != nil {
			return
		}
		id, n := string(h[:4]), int64(order.Uint32(h[4:]))
		switch {
		case id == "ds64" && n >= 16:
			b := make([]byte, 8) // after the 64-bit RIFF size
			if _, err := r.ReadAt(b, pos+16); err == nil {
				ds64Data = int64(binary.LittleEndian.Uint64(b)) // negative when absurd: ignored
			}
		case id == "data" && n == 0xFFFFFFFF && ds64Data >= 0:
			n = min(ds64Data, size) // no overflow below
		}
		if !fn(id, pos+8, min(n, size-pos-8)) {
			return
		}
		pos += 8 + n + n&1
	}
}

// riffTags reads the ID3v2 chunk ("id3 " or "ID3 ") of a WAV file and its
// LIST/INFO text fields.
func riffTags(r io.ReaderAt, size int64) (tag.Metadata, map[string]string, error) {
	var (
		m    tag.Metadata
		err  error = tag.ErrNoTagsFound
		info       = map[string]string{}
	)
	chunks(r, size, binary.LittleEndian, func(id string, off, n int64) bool {
		switch {
		case id == "id3 " || id == "ID3 ":
			m, err = tag.ReadID3v2Tags(io.NewSectionReader(r, off, n))
		case id == "LIST" && n >= 4:
			body := make([]byte, min(n, 1<<20))
			if _, rerr := r.ReadAt(body, off); rerr == nil && string(body[:4]) == "INFO" {
				readINFO(body[4:], info)
			}
		}
		return true
	})
	return m, info, err
}

// readINFO collects the sub-chunks of a LIST/INFO body.
func readINFO(b []byte, into map[string]string) {
	for len(b) >= 8 {
		id, n := string(b[:4]), int(binary.LittleEndian.Uint32(b[4:8]))
		if n > len(b)-8 {
			return
		}
		if v := cleanText(latin1OrUTF8(b[8 : 8+n])); v != "" {
			into[id] = v
		}
		b = b[min(8+n+n&1, len(b)):]
	}
}

// aiffTags reads the "ID3 " chunk of an AIFF file.
func aiffTags(r io.ReaderAt, size int64) (tag.Metadata, error) {
	var (
		m   tag.Metadata
		err error = tag.ErrNoTagsFound
	)
	chunks(r, size, binary.BigEndian, func(id string, off, n int64) bool {
		if id == "ID3 " || id == "id3 " {
			m, err = tag.ReadID3v2Tags(io.NewSectionReader(r, off, n))
			return false
		}
		return true
	})
	return m, err
}

// latin1OrUTF8 decodes text that is UTF-8 when valid, else ISO 8859-1.
func latin1OrUTF8(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	var sb strings.Builder
	for _, c := range b {
		sb.WriteRune(rune(c))
	}
	return sb.String()
}

// mp4Items returns the iTunes metadata items (moov/udta/meta/ilst) of an
// MP4 file: the value of each item's first data atom, keyed by the item
// type ("\xa9nam", "tmpo", "covr") or, for freeform "----" items, by the
// lowercased name ("initialkey", "label").
func mp4Items(r io.ReaderAt, size int64) map[string][]byte {
	items := map[string][]byte{}
	mp4Find(r, 0, size, []string{"moov", "udta", "meta"}, func(start, end int64) {
		// ISO meta boxes start with version and flags; QuickTime ones do not.
		h := make([]byte, 8)
		if _, err := r.ReadAt(h, start); err == nil && string(h[4:8]) != "hdlr" {
			start += 4
		}
		mp4Find(r, start, end, []string{"ilst"}, func(start, end int64) {
			mp4Boxes(r, start, end, func(typ string, start, end int64) bool {
				name, value := mp4Item(r, typ, start, end)
				if _, dup := items[name]; name != "" && !dup && value != nil {
					items[name] = value
				}
				return true
			})
		})
	})
	return items
}

// mp4Item reads one ilst item: its key and the value of its first data atom
// (after the 8 bytes of type and locale).
func mp4Item(r io.ReaderAt, typ string, start, end int64) (string, []byte) {
	name := typ
	var value []byte
	mp4Boxes(r, start, end, func(sub string, s, e int64) bool {
		if e-s > 16<<20 {
			return false
		}
		body := make([]byte, e-s)
		if _, err := r.ReadAt(body, s); err != nil {
			return false
		}
		switch {
		case sub == "name" && typ == "----" && len(body) >= 4:
			name = strings.ToLower(string(body[4:]))
		case sub == "data" && value == nil && len(body) >= 8:
			value = body[8:]
		}
		return true
	})
	if typ == "----" && name == "----" {
		return "", nil
	}
	return name, value
}

// mp4Find descends through path and calls fn with the first match's payload.
func mp4Find(r io.ReaderAt, start, end int64, path []string, fn func(start, end int64)) {
	mp4Boxes(r, start, end, func(typ string, s, e int64) bool {
		if typ != path[0] {
			return true
		}
		if len(path) == 1 {
			fn(s, e)
		} else {
			mp4Find(r, s, e, path[1:], fn)
		}
		return false
	})
}

// mp4Boxes calls fn with each box's type and payload bounds in [start,
// end) until fn returns false or a size is invalid.
func mp4Boxes(r io.ReaderAt, start, end int64, fn func(typ string, start, end int64) bool) {
	h := make([]byte, 16)
	for pos := start; pos+8 <= end; {
		if _, err := r.ReadAt(h[:8], pos); err != nil {
			return
		}
		size, header := int64(binary.BigEndian.Uint32(h[:4])), int64(8)
		switch size {
		case 0:
			size = end - pos
		case 1:
			if _, err := r.ReadAt(h[8:16], pos+8); err != nil {
				return
			}
			size, header = int64(binary.BigEndian.Uint64(h[8:16])), 16
		}
		if size < header {
			return
		}
		size = min(size, end-pos)
		if !fn(string(h[4:8]), pos+header, pos+size) {
			return
		}
		pos += size
	}
}

// mp4DepthLimit bounds the container atoms dhowden/tag descends into. It
// recurses once per moov, udta, meta or ilst header it reads (four in a
// normal file), so a damaged file made of such headers would exhaust the
// stack, which is a fatal error rather than a panic.
const mp4DepthLimit = 64

// errMP4TooDeep is what mp4Guard fails reads with.
var errMP4TooDeep = errors.New("MP4 atoms nested too deeply")

// mp4Containers are the atom names dhowden/tag descends into.
var mp4Containers = [][]byte{[]byte("moov"), []byte("udta"), []byte("meta"), []byte("ilst")}

// mp4Guard is the reader dhowden/tag gets for MP4 files: it fails every
// read once the data read so far held more than mp4DepthLimit container
// atom names, which bounds the recursion whatever the file holds. Reads are
// served in full, so that an atom name dhowden/tag reads arrives in one
// piece.
type mp4Guard struct {
	io.ReadSeeker
	names int
}

func (g *mp4Guard) Read(p []byte) (int, error) {
	if g.names > mp4DepthLimit {
		return 0, errMP4TooDeep
	}
	n, err := io.ReadFull(g.ReadSeeker, p)
	if errors.Is(err, io.ErrUnexpectedEOF) {
		err = nil // the last bytes; the next read reports io.EOF
	}
	for _, name := range mp4Containers {
		g.names += bytes.Count(p[:n], name)
	}
	return n, err
}

// FLAC pictures (PICTURE blocks and METADATA_BLOCK_PICTURE comments, also
// used in Ogg files) declare their data length up front, and dhowden/tag
// allocates that length before reading the data: a damaged length would
// make it reserve up to 4 GiB. The checks below walk the same structures
// with every length bounded by the bytes actually present, so that such
// files lose their tags instead.

// picturesOK reports whether dhowden/tag can read the pictures of a file
// starting with magic.
func picturesOK(r io.ReaderAt, magic string, size int64) bool {
	switch magic {
	case "fLaC":
		return flacPicturesOK(r, size)
	case "OggS":
		return oggPicturesOK(r, size)
	}
	return true
}

// FLAC metadata block types holding pictures.
const (
	flacVorbisComment = 4
	flacPicture       = 6
)

// flacPicturesOK checks the PICTURE and VORBIS_COMMENT blocks of a FLAC
// stream (blocks are at most 16 MiB).
func flacPicturesOK(r io.ReaderAt, size int64) bool {
	h := make([]byte, 4)
	for pos := int64(4); pos+4 <= size; {
		if _, err := r.ReadAt(h, pos); err != nil {
			return false
		}
		typ, n := h[0]&0x7F, int64(h[1])<<16|int64(h[2])<<8|int64(h[3])
		if typ == flacPicture || typ == flacVorbisComment {
			if n > size-pos-4 {
				return false
			}
			body := make([]byte, n)
			if _, err := r.ReadAt(body, pos+4); err != nil {
				return false
			}
			if typ == flacPicture && !pictureOK(body) || typ == flacVorbisComment && !vorbisPicturesOK(body) {
				return false
			}
		}
		if h[0]&0x80 != 0 { // last block
			return true
		}
		pos += 4 + n
	}
	return true
}

// oggScanLimit bounds the bytes oggPicturesOK reads to find the comment
// header (the second packet of a stream, normally within the first pages).
const oggScanLimit = 64 << 20

// oggPicturesOK finds the packet dhowden/tag takes for the comments (the
// first one starting with "\x03vorbis" or "OpusTags") and checks it.
func oggPicturesOK(r io.ReaderAt, size int64) bool {
	partial := map[uint32][]byte{} // unfinished packet per stream
	h := make([]byte, 27)
	for pos := int64(0); pos+27 <= size; {
		if pos > oggScanLimit {
			return false
		}
		if _, err := r.ReadAt(h, pos); err != nil || string(h[:4]) != "OggS" {
			return true // dhowden/tag stops here with an error
		}
		segments := make([]byte, h[26])
		if _, err := r.ReadAt(segments, pos+27); err != nil {
			return true
		}
		total := 0
		for _, n := range segments {
			total += int(n)
		}
		page := make([]byte, total)
		if _, err := r.ReadAt(page, pos+27+int64(len(segments))); err != nil {
			return true
		}
		pos += 27 + int64(len(segments)) + int64(total)
		serial := binary.LittleEndian.Uint32(h[14:18])
		var packet []byte
		if h[5]&1 != 0 { // continues the previous packet
			packet = partial[serial]
		}
		for _, n := range segments {
			packet, page = append(packet, page[:n]...), page[n:]
			if n == 255 {
				continue
			}
			for _, prefix := range []string{"\x03vorbis", "OpusTags"} {
				if comments, ok := bytes.CutPrefix(packet, []byte(prefix)); ok {
					return vorbisPicturesOK(comments)
				}
			}
			packet = nil
		}
		partial[serial] = packet
	}
	return true
}

// vorbisPicturesOK checks a Vorbis comment structure (vendor string, count,
// comments; little-endian lengths) and the pictures of its
// METADATA_BLOCK_PICTURE comments.
func vorbisPicturesOK(b []byte) bool {
	next := func() ([]byte, bool) {
		if len(b) < 4 {
			return nil, false
		}
		n := uint64(binary.LittleEndian.Uint32(b))
		if n > uint64(len(b)-4) {
			return nil, false
		}
		v := b[4 : 4+n]
		b = b[4+n:]
		return v, true
	}
	if _, ok := next(); !ok { // vendor
		return false
	}
	if len(b) < 4 {
		return false
	}
	count := binary.LittleEndian.Uint32(b)
	b = b[4:]
	for range count {
		c, ok := next()
		if !ok {
			return false
		}
		key, value, _ := bytes.Cut(c, []byte("="))
		if !bytes.EqualFold(key, []byte("METADATA_BLOCK_PICTURE")) {
			continue
		}
		if data, err := base64.StdEncoding.DecodeString(string(value)); err == nil && !pictureOK(data) {
			return false
		}
	}
	return true
}

// pictureOK reports whether a FLAC picture structure (picture type, MIME
// type, description, four dimensions, data; big-endian lengths) fits in b.
func pictureOK(b []byte) bool {
	if len(b) < 4 {
		return false
	}
	b = b[4:]
	for range 2 { // MIME type, description
		if len(b) < 4 {
			return false
		}
		n := uint64(binary.BigEndian.Uint32(b))
		if n > uint64(len(b)-4) {
			return false
		}
		b = b[4+n:]
	}
	if len(b) < 20 {
		return false
	}
	return uint64(binary.BigEndian.Uint32(b[16:20])) <= uint64(len(b)-20)
}
