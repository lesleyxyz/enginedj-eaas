package audioinfo

import "fmt"

// flac reads the STREAMINFO block that must follow the "fLaC" marker:
// 20 bits sample rate, 3 bits channels-1, 5 bits bits-per-sample-1 and 36
// bits total samples (0 = unknown), all big-endian at bytes 10-17.
func (f *file) flac(base int64) (Info, error) {
	h, err := f.readFull(base+4, 4, "FLAC metadata block header")
	if err != nil {
		return Info{}, err
	}
	if blockType := h[0] & 0x7F; blockType != 0 {
		return Info{}, fmt.Errorf("audioinfo: flac: first metadata block is type %d, not STREAMINFO", blockType)
	}
	if length := int(h[1])<<16 | int(h[2])<<8 | int(h[3]); length < 34 {
		return Info{}, fmt.Errorf("audioinfo: flac: STREAMINFO is %d bytes, want 34", length)
	}
	b, err := f.readFull(base+8, 34, "STREAMINFO")
	if err != nil {
		return Info{}, err
	}
	packed := be64(b[10:18])
	rate := packed >> 44
	channels := (packed>>41)&0x7 + 1
	samples := packed & (1<<36 - 1)
	if rate == 0 {
		return Info{}, fmt.Errorf("audioinfo: flac: STREAMINFO sample rate is 0")
	}
	return Info{
		Format:     FLAC,
		Duration:   durationOf(float64(samples), float64(rate)),
		SampleRate: int(rate),
		Channels:   int(channels),
	}, nil
}
