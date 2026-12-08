package audioinfo

import (
	"bytes"
	"encoding/binary"
	"math"
	"testing"
	"time"
)

// Byte-level builders for the synthetic files the tests read.

func u16le(v uint16) []byte { return binary.LittleEndian.AppendUint16(nil, v) }
func u32le(v uint32) []byte { return binary.LittleEndian.AppendUint32(nil, v) }
func u64le(v uint64) []byte { return binary.LittleEndian.AppendUint64(nil, v) }
func u16be(v uint16) []byte { return binary.BigEndian.AppendUint16(nil, v) }
func u32be(v uint32) []byte { return binary.BigEndian.AppendUint32(nil, v) }
func u64be(v uint64) []byte { return binary.BigEndian.AppendUint64(nil, v) }

func cat(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

func zeros(n int) []byte { return make([]byte, n) }

// id3v2Tag is an empty ID3v2 tag with size bytes of padding; footer adds
// the v2.4 footer flag and footer.
func id3v2Tag(size int, footer bool) []byte {
	version, flags := byte(3), byte(0)
	if footer {
		version, flags = 4, 0x10
	}
	synchsafe := []byte{byte(size >> 21 & 0x7F), byte(size >> 14 & 0x7F), byte(size >> 7 & 0x7F), byte(size & 0x7F)}
	tag := cat([]byte("ID3"), []byte{version, 0, flags}, synchsafe, zeros(size))
	if footer {
		tag = cat(tag, []byte("3DI"), []byte{version, 0, flags}, synchsafe)
	}
	return tag
}

// read runs Read over data and fails the test on error.
func read(t *testing.T, data []byte) Info {
	t.Helper()
	info, err := Read(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	return info
}

// expect compares an Info field by field (durations within a microsecond).
func expect(t *testing.T, got Info, format Format, d time.Duration, rate, channels int) {
	t.Helper()
	diff := got.Duration - d
	if got.Format != format || diff < -time.Microsecond || diff > time.Microsecond || got.SampleRate != rate || got.Channels != channels {
		t.Errorf("got %+v, want {Format:%s Duration:%v SampleRate:%d Channels:%d}", got, format, d, rate, channels)
	}
}

// seconds converts a sample count at rate into a duration.
func seconds(samples, rate float64) time.Duration {
	return time.Duration(math.Round(samples / rate * float64(time.Second)))
}
