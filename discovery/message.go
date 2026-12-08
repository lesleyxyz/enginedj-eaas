// Package discovery implements EAAS library discovery: the UDP request that
// Engine OS players and Engine DJ broadcast to port 11224, and the
// announcements library hosts answer with.
//
// Wire format (Engine DJ 5.1.0; accepted by an SC LIVE 4):
//
//	request       "EAAS" 0x01 0x00                       (exactly 6 bytes)
//	announcement  "EAAS" 0x01 0x01, then a big-endian Qt QDataStream (v18):
//	              QUuid   16 bytes, RFC 4122 byte order    host/source id
//	              QString u32 byte length + UTF-16BE      name
//	              QUrl    u32 length + encoded URL         grpc://<ip>:<port>
//	              QString                                  software version
//	              quint8                                   source type (1, 2)
//	              QString                                  key ("_" for the library)
//
// Engine DJ's decoder rejects a nil UUID, empty strings, an invalid URL,
// unknown types and trailing bytes; Parse applies the same rules.
package discovery

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net/url"
	"unicode/utf16"
)

// Port is the UDP port EAAS discovery uses on both ends.
const Port = 11224

// SourceType is the announcement's quint8 type field.
type SourceType uint8

const (
	// SourceLibrary announces the host's own library; its Key is "_".
	SourceLibrary SourceType = 1
	// SourceAdditional announces a further shared source; Engine DJ fills
	// Name and Key from a per-source map.
	SourceAdditional SourceType = 2
)

// LibraryKey is the Key Engine DJ sends with SourceLibrary announcements.
const LibraryKey = "_"

var (
	magic   = []byte("EAAS")
	request = []byte("EAAS\x01\x00")
)

// ErrNotEAAS reports a datagram without the EAAS version-1 header.
var ErrNotEAAS = errors.New("discovery: not an EAAS v1 datagram")

// Request returns the 6-byte discovery request.
func Request() []byte { return bytes.Clone(request) }

// IsRequest reports whether b is exactly a discovery request.
func IsRequest(b []byte) bool { return bytes.Equal(b, request) }

// Announcement is one library or source advertised by a host.
type Announcement struct {
	ID      [16]byte
	Name    string
	URL     string
	Version string
	Type    SourceType
	Key     string
}

// MarshalBinary encodes a datagram, refusing values Engine DJ would reject.
func (a Announcement) MarshalBinary() ([]byte, error) {
	if err := a.validate(); err != nil {
		return nil, err
	}
	out := append(bytes.Clone(magic), 1, 1)
	out = append(out, a.ID[:]...)
	out = appendQString(out, a.Name)
	out = binary.BigEndian.AppendUint32(out, uint32(len(a.URL)))
	out = append(out, a.URL...)
	out = appendQString(out, a.Version)
	out = append(out, byte(a.Type))
	return appendQString(out, a.Key), nil
}

// Parse decodes an announcement datagram with Engine DJ's validation rules.
func Parse(b []byte) (Announcement, error) {
	if len(b) < 6 || !bytes.Equal(b[:4], magic) || b[4] != 1 {
		return Announcement{}, ErrNotEAAS
	}
	if b[5] != 1 {
		return Announcement{}, fmt.Errorf("discovery: message type %d is not an announcement", b[5])
	}
	r := stream{buf: b, off: 6}
	var a Announcement
	copy(a.ID[:], r.take(16))
	a.Name = r.qstring()
	a.URL = string(r.qbytes())
	a.Version = r.qstring()
	a.Type = SourceType(r.u8())
	a.Key = r.qstring()
	if r.err != nil {
		return Announcement{}, fmt.Errorf("discovery: %w", r.err)
	}
	if r.off != len(b) {
		return Announcement{}, fmt.Errorf("discovery: %d trailing bytes", len(b)-r.off)
	}
	return a, a.validate()
}

func (a Announcement) validate() error {
	switch {
	case a.ID == [16]byte{}:
		return errors.New("discovery: announcement id is the nil UUID")
	case a.Name == "":
		return errors.New("discovery: announcement name is empty")
	case a.Version == "":
		return errors.New("discovery: announcement version is empty")
	case a.Key == "":
		return errors.New("discovery: announcement key is empty")
	case a.Type != SourceLibrary && a.Type != SourceAdditional:
		return fmt.Errorf("discovery: unknown source type %d", a.Type)
	}
	u, err := url.Parse(a.URL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("discovery: invalid url %q", a.URL)
	}
	return nil
}

func appendQString(out []byte, s string) []byte {
	units := utf16.Encode([]rune(s))
	out = binary.BigEndian.AppendUint32(out, uint32(2*len(units)))
	for _, u := range units {
		out = binary.BigEndian.AppendUint16(out, u)
	}
	return out
}

// stream reads QDataStream values and remembers the first error.
type stream struct {
	buf []byte
	off int
	err error
}

func (r *stream) take(n int) []byte {
	if r.err != nil {
		return nil
	}
	if n < 0 || r.off+n > len(r.buf) {
		r.err = fmt.Errorf("truncated at offset %d", r.off)
		return nil
	}
	b := r.buf[r.off : r.off+n]
	r.off += n
	return b
}

func (r *stream) u8() byte {
	if b := r.take(1); b != nil {
		return b[0]
	}
	return 0
}

// qbytes reads a QByteArray; 0xFFFFFFFF (null) reads as empty.
func (r *stream) qbytes() []byte {
	size := r.take(4)
	if size == nil {
		return nil
	}
	n := binary.BigEndian.Uint32(size)
	if n == 0xFFFFFFFF {
		return nil
	}
	return r.take(int(n))
}

func (r *stream) qstring() string {
	raw := r.qbytes()
	if len(raw)%2 != 0 {
		r.err = fmt.Errorf("odd QString byte length %d", len(raw))
		return ""
	}
	units := make([]uint16, len(raw)/2)
	for i := range units {
		units[i] = binary.BigEndian.Uint16(raw[2*i:])
	}
	return string(utf16.Decode(units))
}
