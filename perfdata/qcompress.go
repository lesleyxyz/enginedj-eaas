// Package perfdata encodes and decodes the binary performance-data blobs that
// travel in TrackPerformanceData (beat_grid, overview_waveform,
// overview_waveform_rgb). They are Engine library-database blobs in Qt's
// qCompress framing; the layouts here are pinned by blobs an SC LIVE 4 sent
// back through PutEvents (see testdata/).
package perfdata

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"io"
)

// Compress frames data the way Qt's qCompress does: a big-endian uint32 of
// the uncompressed length followed by a zlib stream. Empty input yields the
// 4-byte zero header with no stream, as Engine OS sends for "no data".
func Compress(data []byte) []byte {
	out := make([]byte, 4, 4+len(data)/2+16)
	binary.BigEndian.PutUint32(out, uint32(len(data)))
	if len(data) == 0 {
		return out
	}
	var buf bytes.Buffer
	w, _ := zlib.NewWriterLevel(&buf, zlib.DefaultCompression)
	w.Write(data)
	w.Close()
	return append(out, buf.Bytes()...)
}

// Decompress reverses Compress and checks the declared length.
func Decompress(blob []byte) ([]byte, error) {
	if len(blob) < 4 {
		return nil, fmt.Errorf("perfdata: qCompress blob too short (%d bytes)", len(blob))
	}
	declared := binary.BigEndian.Uint32(blob)
	if declared == 0 {
		return []byte{}, nil
	}
	r, err := zlib.NewReader(bytes.NewReader(blob[4:]))
	if err != nil {
		return nil, fmt.Errorf("perfdata: %w", err)
	}
	defer r.Close()
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("perfdata: %w", err)
	}
	if uint32(len(data)) != declared {
		return nil, fmt.Errorf("perfdata: qCompress declared %d bytes, inflated %d", declared, len(data))
	}
	return data, nil
}
