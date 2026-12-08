// Package audioinfo reads the duration, sample rate and channel count of an
// audio file from its headers, without decoding any audio. It understands
// WAV (RIFF, RF64/BW64), AIFF/AIFC, FLAC, MP3 and MP4/M4A; anything else is
// reported as an UnsupportedFormatError.
package audioinfo

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"time"
)

// Format names a container format audioinfo reads.
type Format string

// Formats Read recognises.
const (
	WAV  Format = "wav"
	AIFF Format = "aiff"
	FLAC Format = "flac"
	MP3  Format = "mp3"
	MP4  Format = "mp4"
)

// Info describes an audio stream.
type Info struct {
	Format Format
	// Duration is the playing time; zero when the header does not tell
	// (a FLAC stream without a sample count, a fragmented MP4).
	Duration   time.Duration
	SampleRate int // Hz
	Channels   int
}

// ErrUnsupported is matched (errors.Is) by every UnsupportedFormatError.
var ErrUnsupported = errors.New("audioinfo: unsupported format")

// UnsupportedFormatError reports input that is none of the formats
// audioinfo reads.
type UnsupportedFormatError struct {
	// Magic holds the first bytes of the input (after any ID3v2 tag).
	Magic []byte
}

func (e *UnsupportedFormatError) Error() string {
	return fmt.Sprintf("audioinfo: unsupported format (data starts with %q)", e.Magic)
}

// Is makes errors.Is(err, ErrUnsupported) true.
func (e *UnsupportedFormatError) Is(target error) bool { return target == ErrUnsupported }

// ReadFile is Read on the named file.
func ReadFile(name string) (Info, error) {
	f, err := os.Open(name)
	if err != nil {
		return Info{}, err
	}
	defer f.Close()
	return Read(f)
}

// Read identifies the format of r by its content and reads its header.
// Leading ID3v2 tags (common before MP3 and some FLAC files) are skipped.
func Read(r io.ReadSeeker) (Info, error) {
	size, err := r.Seek(0, io.SeekEnd)
	if err != nil {
		return Info{}, fmt.Errorf("audioinfo: %w", err)
	}
	f := &file{r: r, size: size}
	start, err := f.skipID3v2(0)
	if err != nil {
		return Info{}, err
	}
	head := f.peek(start, 12)
	switch {
	case len(head) == 12 && isRIFF(head[:4]) && string(head[8:12]) == "WAVE":
		return f.wav(start)
	case len(head) == 12 && string(head[:4]) == "FORM" && (string(head[8:12]) == "AIFF" || string(head[8:12]) == "AIFC"):
		return f.aiff(start)
	case len(head) >= 4 && string(head[:4]) == "fLaC":
		return f.flac(start)
	case len(head) >= 8 && isMP4Start(head[4:8]):
		return f.mp4(start)
	case len(head) >= 4 && string(head[:4]) == "OggS":
		// Ogg pages carry arbitrary bytes; never scan them for MPEG frames.
		return Info{}, &UnsupportedFormatError{Magic: head}
	}
	if info, ok, err := f.mp3(start); ok || err != nil {
		return info, err
	}
	return Info{}, &UnsupportedFormatError{Magic: head}
}

// file is a size-aware reader with offset-based helpers. Reads past the end
// of the data return short slices instead of failing.
type file struct {
	r    io.ReadSeeker
	size int64
}

// read returns up to n bytes at off (fewer at the end of the data).
func (f *file) read(off int64, n int) ([]byte, error) {
	if off < 0 || off >= f.size || n <= 0 {
		return nil, nil
	}
	if rest := f.size - off; int64(n) > rest {
		n = int(rest)
	}
	if _, err := f.r.Seek(off, io.SeekStart); err != nil {
		return nil, fmt.Errorf("audioinfo: %w", err)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(f.r, buf); err != nil {
		return nil, fmt.Errorf("audioinfo: %w", err)
	}
	return buf, nil
}

// peek is read that treats I/O errors as missing data.
func (f *file) peek(off int64, n int) []byte {
	b, _ := f.read(off, n)
	return b
}

// readFull returns exactly n bytes at off or an error naming what was read.
func (f *file) readFull(off int64, n int, what string) ([]byte, error) {
	b, err := f.read(off, n)
	if err != nil {
		return nil, err
	}
	if len(b) < n {
		return nil, fmt.Errorf("audioinfo: truncated %s", what)
	}
	return b, nil
}

// skipID3v2 returns the offset after any ID3v2 tags starting at off.
func (f *file) skipID3v2(off int64) (int64, error) {
	for {
		h := f.peek(off, 10)
		if len(h) < 10 || string(h[:3]) != "ID3" || h[3] == 0xFF || h[4] == 0xFF {
			return off, nil
		}
		var size int64
		for _, b := range h[6:10] {
			if b&0x80 != 0 {
				return off, nil // not a synchsafe size: not a tag
			}
			size = size<<7 | int64(b)
		}
		next := off + 10 + size
		if h[5]&0x10 != 0 { // footer present
			next += 10
		}
		if next > f.size {
			return 0, fmt.Errorf("audioinfo: ID3v2 tag runs past the end of the data")
		}
		off = next
	}
}

func isRIFF(id []byte) bool {
	switch string(id) {
	case "RIFF", "RF64", "BW64":
		return true
	}
	return false
}

// isMP4Start reports whether a first box type marks an ISO BMFF / QuickTime
// file (files written without ftyp start with one of the others).
func isMP4Start(typ []byte) bool {
	switch string(typ) {
	case "ftyp", "moov", "mdat", "wide", "free", "skip":
		return true
	}
	return false
}

// maxSampleRate bounds the rates headers may claim; anything above is
// damage (the formats' own fields go up to 2^32 Hz or float infinities).
const maxSampleRate = 10_000_000

// validRate reports whether a header's sample rate is usable.
func validRate(rate float64) bool { return rate >= 1 && rate <= maxSampleRate }

// durationOf converts a sample count at rate Hz into a duration; 0 (unknown)
// when the values are not usable or the duration overflows.
func durationOf(samples float64, rate float64) time.Duration {
	if !(rate > 0) || !(samples > 0) {
		return 0
	}
	d := math.Round(samples / rate * float64(time.Second))
	if math.IsNaN(d) || d >= math.MaxInt64 {
		return 0
	}
	return time.Duration(d)
}

func be16(b []byte) uint16 { return binary.BigEndian.Uint16(b) }
func be32(b []byte) uint32 { return binary.BigEndian.Uint32(b) }
func be64(b []byte) uint64 { return binary.BigEndian.Uint64(b) }
func le16(b []byte) uint16 { return binary.LittleEndian.Uint16(b) }
func le32(b []byte) uint32 { return binary.LittleEndian.Uint32(b) }
func le64(b []byte) uint64 { return binary.LittleEndian.Uint64(b) }

// hasPrefixAt reports whether b holds prefix at offset i.
func hasPrefixAt(b []byte, i int, prefix string) bool {
	return i >= 0 && i+len(prefix) <= len(b) && bytes.Equal(b[i:i+len(prefix)], []byte(prefix))
}
