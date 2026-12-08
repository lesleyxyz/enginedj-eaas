package audioinfo

import (
	"fmt"
	"math"
)

// aiff reads an AIFF or AIFF-C file: the COMM chunk holds the channel
// count, the number of sample frames and the sample rate as an 80-bit IEEE
// extended float. Chunks are big-endian and padded to even sizes.
func (f *file) aiff(base int64) (Info, error) {
	for pos := base + 12; pos+8 <= f.size; {
		h, err := f.readFull(pos, 8, "AIFF chunk header")
		if err != nil {
			return Info{}, err
		}
		id, size := string(h[:4]), int64(be32(h[4:8]))
		if id == "COMM" {
			b, err := f.readFull(pos+8, 18, "COMM chunk")
			if err != nil {
				return Info{}, err
			}
			channels := int(int16(be16(b[0:2])))
			frames := be32(b[2:6])
			rate := extendedFloat(b[8:18])
			if channels <= 0 || !validRate(rate) {
				return Info{}, fmt.Errorf("audioinfo: aiff: invalid COMM chunk (channels %d, rate %v)", channels, rate)
			}
			return Info{
				Format:     AIFF,
				Duration:   durationOf(float64(frames), rate),
				SampleRate: int(math.Round(rate)),
				Channels:   channels,
			}, nil
		}
		pos += 8 + size + size&1
	}
	return Info{}, fmt.Errorf("audioinfo: aiff: no COMM chunk")
}

// extendedFloat decodes an 80-bit IEEE 754 extended precision number (sign,
// 15-bit exponent, 64-bit mantissa with an explicit integer bit).
func extendedFloat(b []byte) float64 {
	exp := int(be16(b[0:2]) & 0x7FFF)
	mant := be64(b[2:10])
	if exp == 0 && mant == 0 {
		return 0
	}
	if exp == 0x7FFF {
		return math.Inf(1)
	}
	v := math.Ldexp(float64(mant), exp-16383-63)
	if b[0]&0x80 != 0 {
		v = -v
	}
	return v
}
