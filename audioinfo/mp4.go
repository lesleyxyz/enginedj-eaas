package audioinfo

import (
	"fmt"
	"math"
)

// mp4Track is what mp4 collects from one trak box.
type mp4Track struct {
	handler   string
	timescale uint32
	duration  uint64
	rate      float64 // from the sample entry
	fixedRate bool    // rate came from a 16.16 field (sample entry versions 0 and 1)
	channels  int
}

// sampleRate is the track's rate in Hz. A 16.16 rate cannot hold rates
// above 65535 Hz: writers then store 0, 65535 or the rate's low 16 bits,
// and audio tracks carry the real rate as their timescale.
func (t *mp4Track) sampleRate() float64 {
	overflowed := t.fixedRate && t.timescale > math.MaxUint16 &&
		(t.rate == float64(t.timescale&math.MaxUint16) || t.rate >= math.MaxUint16)
	if t.rate <= 0 || math.IsNaN(t.rate) || math.IsInf(t.rate, 0) || overflowed {
		return float64(t.timescale)
	}
	return t.rate
}

// mp4 reads an ISO base media (MP4/M4A) or QuickTime file: moov/mvhd for
// the movie duration and, from the first sound track, trak/mdia/mdhd for
// its duration and the stsd sample entry for rate and channels. Box sizes
// may be 32-bit, 64-bit (size 1) or "to the end" (size 0).
func (f *file) mp4(base int64) (Info, error) {
	var movie, sound *mp4Track
	err := f.boxes(base, f.size, func(typ string, start, end int64) error {
		if typ != "moov" || movie != nil {
			return nil
		}
		movie = &mp4Track{}
		return f.boxes(start, end, func(typ string, start, end int64) error {
			switch typ {
			case "mvhd":
				var err error
				movie.timescale, movie.duration, err = f.mp4TimeHeader(start, end, "mvhd")
				return err
			case "trak":
				if sound != nil {
					return nil
				}
				t, err := f.mp4Trak(start, end)
				if err == nil && t.handler == "soun" {
					sound = t
				}
				return err
			}
			return nil
		})
	})
	switch {
	case err != nil:
		return Info{}, err
	case movie == nil:
		return Info{}, fmt.Errorf("audioinfo: mp4: no moov box")
	case sound == nil:
		return Info{}, fmt.Errorf("audioinfo: mp4: no sound track")
	}
	rate := sound.sampleRate()
	if sound.channels <= 0 || !validRate(rate) {
		return Info{}, fmt.Errorf("audioinfo: mp4: no usable sound sample description (rate %v, channels %d)", rate, sound.channels)
	}
	info := Info{Format: MP4, Channels: sound.channels, SampleRate: int(math.Round(rate))}
	// The movie duration is the presentation length (edit lists applied,
	// encoder priming excluded); the media duration is the fallback.
	if known(movie.duration) {
		info.Duration = durationOf(float64(movie.duration), float64(movie.timescale))
	}
	if info.Duration == 0 && known(sound.duration) {
		info.Duration = durationOf(float64(sound.duration), float64(sound.timescale))
	}
	return info, nil
}

// known reports whether a duration field holds a value (all ones means
// "unknown").
func known(d uint64) bool { return d != math.MaxUint64 && d != math.MaxUint32 }

// mp4Trak reads trak/mdia: hdlr (handler type), mdhd (timescale, duration)
// and minf/stbl/stsd (the first sample entry).
func (f *file) mp4Trak(start, end int64) (*mp4Track, error) {
	t := &mp4Track{}
	err := f.findBox(start, end, []string{"mdia"}, func(start, end int64) error {
		return f.boxes(start, end, func(typ string, start, end int64) error {
			switch typ {
			case "hdlr":
				b, err := f.readFull(start, 12, "hdlr box")
				if err != nil {
					return err
				}
				t.handler = string(b[8:12])
			case "mdhd":
				var err error
				t.timescale, t.duration, err = f.mp4TimeHeader(start, end, "mdhd")
				return err
			case "minf":
				return f.findBox(start, end, []string{"stbl", "stsd"}, func(start, end int64) error {
					return f.mp4SampleEntry(start, end, t)
				})
			}
			return nil
		})
	})
	return t, err
}

// mp4TimeHeader decodes the timescale and duration of an mvhd or mdhd box
// (version 0: 32-bit times, version 1: 64-bit times).
func (f *file) mp4TimeHeader(start, end int64, what string) (uint32, uint64, error) {
	b, err := f.read(start, int(min(end-start, 32)))
	if err != nil {
		return 0, 0, err
	}
	switch {
	case len(b) >= 20 && b[0] == 0:
		return be32(b[12:16]), uint64(be32(b[16:20])), nil
	case len(b) >= 32 && b[0] == 1:
		return be32(b[20:24]), be64(b[24:32]), nil
	}
	return 0, 0, fmt.Errorf("audioinfo: mp4: unreadable %s box (%d bytes)", what, len(b))
}

// mp4SampleEntry reads the first entry of an stsd box as an audio sample
// entry: channel count and 16.16 sample rate for versions 0 and 1, a 64-bit
// float rate and 32-bit channel count for QuickTime version 2.
func (f *file) mp4SampleEntry(start, end int64, t *mp4Track) error {
	// stsd: version/flags, entry count, then entries (size, type, fields).
	b, err := f.read(start, int(min(end-start, 16+44)))
	if err != nil {
		return err
	}
	if len(b) < 16+28 || be32(b[4:8]) == 0 {
		return nil
	}
	e := b[16:] // the entry's fields after its size and type
	if be16(e[8:10]) == 2 {
		if len(e) >= 44 {
			t.rate = math.Float64frombits(be64(e[32:40]))
			t.channels = int(be32(e[40:44]))
		}
		return nil
	}
	t.channels = int(be16(e[16:18]))
	t.rate, t.fixedRate = float64(be32(e[24:28]))/65536, true
	return nil
}

// boxes calls fn for each box in [start, end) with the bounds of its
// payload. A box claiming more than the space left (a truncated file) is
// cut at end.
func (f *file) boxes(start, end int64, fn func(typ string, start, end int64) error) error {
	for pos := start; pos+8 <= end; {
		h, err := f.readFull(pos, 8, "mp4 box header")
		if err != nil {
			return err
		}
		size, typ, header := int64(be32(h[:4])), string(h[4:8]), int64(8)
		switch size {
		case 0:
			size = end - pos
		case 1:
			large, err := f.readFull(pos+8, 8, "mp4 64-bit box size")
			if err != nil {
				return err
			}
			size, header = int64(be64(large)), 16
		}
		if size < header {
			return fmt.Errorf("audioinfo: mp4: box %q at %d has invalid size %d", typ, pos, size)
		}
		size = min(size, end-pos)
		if err := fn(typ, pos+header, pos+size); err != nil {
			return err
		}
		pos += size
	}
	return nil
}

// findBox descends through path (nested box types) and calls fn with the
// payload of the first match.
func (f *file) findBox(start, end int64, path []string, fn func(start, end int64) error) error {
	found := false
	return f.boxes(start, end, func(typ string, s, e int64) error {
		if found || typ != path[0] {
			return nil
		}
		found = true
		if len(path) == 1 {
			return fn(s, e)
		}
		return f.findBox(s, e, path[1:], fn)
	})
}
