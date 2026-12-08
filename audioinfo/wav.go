package audioinfo

import "fmt"

// WAVE format tags whose data is a plain sequence of fixed-size frames.
const (
	wavePCM        = 0x0001
	waveIEEEFloat  = 0x0003
	waveALaw       = 0x0006
	waveMuLaw      = 0x0007
	waveExtensible = 0xFFFE
)

// wav reads a RIFF/WAVE file (or its 64-bit RF64/BW64 variant): the fmt
// chunk gives rate and channels, the data chunk size the frame count. For
// compressed formats the fact chunk's sample count is used, else the byte
// rate.
func (f *file) wav(base int64) (Info, error) {
	head, err := f.readFull(base, 12, "WAV header")
	if err != nil {
		return Info{}, err
	}
	rf64 := string(head[:4]) != "RIFF"

	var (
		haveFmt                bool
		format, channels       uint16
		blockAlign             uint16
		rate, byteRate         uint32
		dataSize, ds64DataSize int64 = -1, -1
		factSamples            int64 = -1
	)
	for pos := base + 12; pos+8 <= f.size; {
		h, err := f.readFull(pos, 8, "WAV chunk header")
		if err != nil {
			return Info{}, err
		}
		id, size := string(h[:4]), int64(le32(h[4:8]))
		body := pos + 8
		switch id {
		case "ds64":
			b, err := f.readFull(body, 24, "ds64 chunk")
			if err != nil {
				return Info{}, err
			}
			ds64DataSize = int64(le64(b[8:16]))
		case "fmt ":
			b, err := f.readFull(body, min(int(size), 40), "fmt chunk")
			if err != nil {
				return Info{}, err
			}
			if len(b) < 16 {
				return Info{}, fmt.Errorf("audioinfo: wav: fmt chunk too short (%d bytes)", len(b))
			}
			format, channels = le16(b[0:2]), le16(b[2:4])
			rate, byteRate, blockAlign = le32(b[4:8]), le32(b[8:12]), le16(b[12:14])
			if format == waveExtensible && len(b) >= 26 {
				format = le16(b[24:26]) // first two bytes of the SubFormat GUID
			}
			haveFmt = true
		case "fact":
			if b, err := f.readFull(body, 4, "fact chunk"); err == nil {
				factSamples = int64(le32(b))
			}
		case "data":
			n := size
			switch {
			case rf64 && size == 0xFFFFFFFF && ds64DataSize >= 0:
				n = ds64DataSize
			case size == 0xFFFFFFFF: // streaming writers that never patched the header
				n = f.size - body
			}
			dataSize = min(n, f.size-body)
		}
		if id == "data" && haveFmt {
			break
		}
		if rf64 && id == "data" && size == 0xFFFFFFFF {
			size = dataSize
		}
		pos = body + size + size&1
	}
	if !haveFmt {
		return Info{}, fmt.Errorf("audioinfo: wav: no fmt chunk")
	}
	if dataSize < 0 {
		return Info{}, fmt.Errorf("audioinfo: wav: no data chunk")
	}
	if !validRate(float64(rate)) || channels == 0 {
		return Info{}, fmt.Errorf("audioinfo: wav: invalid fmt chunk (rate %d, channels %d)", rate, channels)
	}
	info := Info{Format: WAV, SampleRate: int(rate), Channels: int(channels)}
	switch {
	case isFramed(format) && blockAlign > 0:
		info.Duration = durationOf(float64(dataSize/int64(blockAlign)), float64(rate))
	case factSamples >= 0:
		info.Duration = durationOf(float64(factSamples), float64(rate))
	case byteRate > 0:
		info.Duration = durationOf(float64(dataSize), float64(byteRate))
	}
	return info, nil
}

func isFramed(format uint16) bool {
	switch format {
	case wavePCM, waveIEEEFloat, waveALaw, waveMuLaw:
		return true
	}
	return false
}
