package audioinfo

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestUnsupportedFormats(t *testing.T) {
	for name, data := range map[string][]byte{
		"empty":      nil,
		"tiny":       []byte("ab"),
		"ogg vorbis": cat([]byte("OggS\x00\x02"), zeros(20), []byte("\x01vorbis"), frames(mpeg1L3Stereo128k, 417, 3)),
		"midi":       cat([]byte("MThd"), u32be(6), zeros(6)),
		"riff avi":   cat([]byte("RIFF"), u32le(4), []byte("AVI ")),
		"form 8svx":  cat([]byte("FORM"), u32be(4), []byte("8SVX")),
	} {
		_, err := Read(bytes.NewReader(data))
		var unsupported *UnsupportedFormatError
		if !errors.As(err, &unsupported) || !errors.Is(err, ErrUnsupported) {
			t.Errorf("%s: err = %v, want UnsupportedFormatError matching ErrUnsupported", name, err)
			continue
		}
		if want := data[:min(len(data), 12)]; !bytes.Equal(unsupported.Magic, want) {
			t.Errorf("%s: Magic = %q, want %q", name, unsupported.Magic, want)
		}
	}
}

func TestOtherErrorsAreNotUnsupported(t *testing.T) {
	if _, err := Read(bytes.NewReader([]byte("fLaC\x01\x00\x00\x02xx"))); err == nil || errors.Is(err, ErrUnsupported) {
		t.Errorf("malformed FLAC: err = %v, want a format error", err)
	}
	if _, err := ReadFile(filepath.Join(t.TempDir(), "missing.wav")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing file: err = %v", err)
	}
	// An ID3v2 tag that claims more bytes than there are.
	tag := id3v2Tag(10, false)
	tag[9] = 0x7F
	if _, err := Read(bytes.NewReader(tag)); err == nil || errors.Is(err, ErrUnsupported) {
		t.Errorf("oversized ID3v2 tag: err = %v", err)
	}
}

func TestReadFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.flac")
	data := cat([]byte("fLaC"), flacBlock(0, true, streamInfo(44100, 2, 16, 44100*3)))
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, info, FLAC, 3*time.Second, 44100, 2)
}

func TestSkipID3v2(t *testing.T) {
	// Two stacked tags (one with a footer) before a WAV payload; a "tag"
	// with a non-synchsafe size is not a tag.
	wav := riffFile("RIFF", riffChunk("fmt ", fmtChunk(wavePCM, 1, 1000, 8)), riffChunk("data", zeros(500)))
	expect(t, read(t, cat(id3v2Tag(20, true), id3v2Tag(5, false), wav)), WAV, 500*time.Millisecond, 1000, 1)

	bogus := cat([]byte("ID3\x03\x00\x00\x00\x00\x80\x00"), wav)
	f := &file{r: bytes.NewReader(bogus), size: int64(len(bogus))}
	if off, err := f.skipID3v2(0); off != 0 || err != nil {
		t.Errorf("non-synchsafe size: skipped to %d (%v)", off, err)
	}
}
