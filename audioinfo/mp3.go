package audioinfo

import "math"

// mp3SearchWindow bounds how far past the start (and any ID3v2 tag) the
// first MPEG audio frame is looked for.
const mp3SearchWindow = 64 << 10

// Bit rates in kbit/s by table and bitrate index (0 = free format,
// 15 = invalid).
var mpegBitrates = [5][16]int{
	{0, 32, 64, 96, 128, 160, 192, 224, 256, 288, 320, 352, 384, 416, 448, 0}, // MPEG-1 layer I
	{0, 32, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 384, 0},    // MPEG-1 layer II
	{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 0},     // MPEG-1 layer III
	{0, 32, 48, 56, 64, 80, 96, 112, 128, 144, 160, 176, 192, 224, 256, 0},    // MPEG-2/2.5 layer I
	{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160, 0},         // MPEG-2/2.5 layers II, III
}

// Sample rates by version bits (0 = MPEG-2.5, 2 = MPEG-2, 3 = MPEG-1).
var mpegRates = [4][3]int{{11025, 12000, 8000}, {}, {22050, 24000, 16000}, {44100, 48000, 32000}}

// mpegFrame is a decoded MPEG audio frame header.
type mpegFrame struct {
	mpeg1    bool
	layer    int // 1, 2 or 3
	crc      bool
	bitrate  int // bit/s; 0 for free format
	rate     int // Hz
	channels int
	length   int // bytes, header included
	samples  int // per frame
	// free is set for free-format frames, whose length is measured
	// (freeformat); unpadded is that length without the padding slot.
	free     bool
	unpadded int
}

// parseMPEGFrame decodes a 4-byte frame header; free-format and reserved
// values are rejected.
func parseMPEGFrame(h []byte) (mpegFrame, bool) {
	fr, ok := decodeMPEGHeader(h)
	return fr, ok && !fr.free
}

// decodeMPEGHeader is parseMPEGFrame that also accepts free-format
// headers, returned with free set and no bit rate or length.
func decodeMPEGHeader(h []byte) (mpegFrame, bool) {
	if len(h) < 4 || h[0] != 0xFF || h[1]&0xE0 != 0xE0 {
		return mpegFrame{}, false
	}
	version := int(h[1]>>3) & 3
	layerBits := int(h[1]>>1) & 3
	bitrateIndex := int(h[2] >> 4)
	rateIndex := int(h[2]>>2) & 3
	if version == 1 || layerBits == 0 || bitrateIndex == 15 || rateIndex == 3 {
		return mpegFrame{}, false
	}
	fr := mpegFrame{
		mpeg1:    version == 3,
		layer:    4 - layerBits,
		crc:      h[1]&1 == 0,
		rate:     mpegRates[version][rateIndex],
		channels: 2,
	}
	if h[3]>>6 == 3 {
		fr.channels = 1
	}
	table := 4
	switch {
	case fr.mpeg1:
		table = fr.layer - 1
	case fr.layer == 1:
		table = 3
	}
	fr.bitrate = mpegBitrates[table][bitrateIndex] * 1000
	padding := int(h[2]>>1) & 1
	switch {
	case fr.layer == 1:
		fr.samples = 384
		fr.length = (12*fr.bitrate/fr.rate + padding) * 4
	case fr.layer == 2 || fr.mpeg1:
		fr.samples = 1152
		fr.length = 144*fr.bitrate/fr.rate + padding
	default: // MPEG-2/2.5 layer III
		fr.samples = 576
		fr.length = 72*fr.bitrate/fr.rate + padding
	}
	if bitrateIndex == 0 {
		fr.free, fr.length = true, 0
		return fr, true
	}
	return fr, fr.length > 4
}

// paddingSlot is the size of the padding a frame header may announce.
func (fr mpegFrame) paddingSlot() int {
	if fr.layer == 1 {
		return 4
	}
	return 1
}

// maxFreeFrame bounds the length of a free-format frame (640 kbit/s at
// 32 kHz, the most layer III allows, makes 2880-byte frames), and
// maxFreeTries the free-format headers measured per file, so that data
// full of such headers costs little.
const (
	maxFreeFrame = 8 << 10
	maxFreeTries = 32
)

// freeFormat measures a free-format frame at off: its length is the
// distance to the next header with the same fields (padding aside), and it
// counts only when the frame after that starts where the unpadded or
// padded length predicts, or the data ends there.
func (f *file) freeFormat(off int64, fr mpegFrame) (mpegFrame, bool) {
	b := f.peek(off, 2*maxFreeFrame+4)
	if len(b) < 4 {
		return fr, false
	}
	same := func(i int) bool {
		return i+4 <= len(b) && b[i] == 0xFF && b[i+1] == b[1] && b[i+2]&^2 == b[2]&^2 && b[i+3]>>6 == b[3]>>6
	}
	slot := fr.paddingSlot()
	pad := (int(b[2]>>1) & 1) * slot
	for next := 5; next <= maxFreeFrame && next+4 <= len(b); next++ {
		if !same(next) {
			continue
		}
		unpadded := next - pad
		if unpadded <= 4 {
			continue
		}
		after := next + unpadded + (int(b[next+2]>>1)&1)*slot
		if !same(after) && off+int64(after) != f.size {
			continue
		}
		fr.length, fr.unpadded = next, unpadded
		return fr, true
	}
	return fr, false
}

// sideInfoSize is the layer III side information length that precedes a
// Xing/Info header.
func (fr mpegFrame) sideInfoSize() int {
	switch {
	case fr.mpeg1 && fr.channels == 1:
		return 17
	case fr.mpeg1:
		return 32
	case fr.channels == 1:
		return 9
	default:
		return 17
	}
}

// mp3 locates the first MPEG audio frame (confirmed by the header of the
// frame after it; free-format frames by the two after it) and derives the duration from a Xing/Info or VBRI header
// when present, else from the bit rate and the audio size. ok is false when
// no frame is found: the data is not MP3.
func (f *file) mp3(base int64) (info Info, ok bool, err error) {
	window, err := f.read(base, mp3SearchWindow+4)
	if err != nil {
		return Info{}, false, err
	}
	freeTries := 0
	for i := 0; i+4 <= len(window); i++ {
		if window[i] != 0xFF {
			continue
		}
		fr, valid := decodeMPEGHeader(window[i:])
		if !valid {
			continue
		}
		at := base + int64(i)
		if fr.free {
			if freeTries++; freeTries > maxFreeTries {
				continue
			}
			if fr, valid = f.freeFormat(at, fr); !valid {
				continue
			}
		} else if !f.confirmFrame(at, fr) {
			continue
		}
		return f.mp3Info(at, fr), true, nil
	}
	return Info{}, false, nil
}

// confirmFrame checks that the frame at off is followed by another frame
// with the same version, layer and rate, or ends exactly at the end of the
// data.
func (f *file) confirmFrame(off int64, fr mpegFrame) bool {
	next := off + int64(fr.length)
	if next == f.size {
		return true
	}
	h := f.peek(next, 4)
	if len(h) < 4 {
		return false
	}
	nf, ok := parseMPEGFrame(h)
	return ok && nf.mpeg1 == fr.mpeg1 && nf.layer == fr.layer && nf.rate == fr.rate
}

func (f *file) mp3Info(off int64, fr mpegFrame) Info {
	info := Info{Format: MP3, SampleRate: fr.rate, Channels: fr.channels}
	head := f.peek(off, min(fr.length, 200))
	if frames := vbrFrameCount(head, fr); frames > 0 {
		info.Duration = durationOf(float64(frames)*float64(fr.samples), float64(fr.rate))
		return info
	}
	audio := f.audioEnd() - off
	if fr.free { // as many frames as unpadded frames fit (padding fills the rest)
		info.Duration = durationOf(math.Max(0, float64(audio))/float64(fr.unpadded)*float64(fr.samples), float64(fr.rate))
		return info
	}
	info.Duration = durationOf(math.Max(0, float64(audio)*8), float64(fr.bitrate))
	return info
}

// vbrFrameCount reads the frame count of a Xing/Info header (after the side
// information, with or without a CRC) or of a VBRI header (32 bytes after
// the frame header); 0 when there is none.
func vbrFrameCount(head []byte, fr mpegFrame) uint32 {
	for _, at := range []int{4 + fr.sideInfoSize(), 6 + fr.sideInfoSize()} {
		if !hasPrefixAt(head, at, "Xing") && !hasPrefixAt(head, at, "Info") {
			continue
		}
		if at+12 <= len(head) && be32(head[at+4:])&1 != 0 {
			return be32(head[at+8:])
		}
		return 0
	}
	if hasPrefixAt(head, 36, "VBRI") && 36+18 <= len(head) {
		return be32(head[36+14:])
	}
	return 0
}

// audioEnd is the end of the MPEG data: the size minus an ID3v1 tag and an
// APEv2 tag at the end of the file.
func (f *file) audioEnd() int64 {
	end := f.size
	if t := f.peek(end-128, 3); string(t) == "TAG" {
		end -= 128
	}
	if footer := f.peek(end-32, 32); len(footer) == 32 && string(footer[:8]) == "APETAGEX" {
		tagSize := int64(le32(footer[12:16])) // items + footer
		if le32(footer[20:24])&(1<<31) != 0 {
			tagSize += 32 // header present
		}
		if tagSize <= end {
			end -= tagSize
		}
	}
	return end
}
