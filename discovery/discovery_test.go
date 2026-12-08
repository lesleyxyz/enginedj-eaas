package discovery

import (
	"bytes"
	"context"
	"encoding/hex"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// Captured from an SC LIVE 4 (re/evidence/captures/sclive4-passive-01.pcapng).
const sclive4Request = "454141530100"

// The announcement eaas-probe sent and the SC LIVE 4 accepted (it listed the
// library and connected to the URL).
const acceptedAnnouncement = "4541415301016d2a9b1e0eaa4c0b9e5a50be0000eaa5000000140045004100410053002000500072006f0062006500000018677270633a2f2f3139322e3136382e312e343a35303031300000000a0035002e0031002e00300100000002005f"

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRequestGolden(t *testing.T) {
	captured := mustHex(t, sclive4Request)
	if !IsRequest(captured) || !bytes.Equal(Request(), captured) {
		t.Fatalf("request bytes differ from the SC LIVE 4 capture")
	}
	for _, bad := range [][]byte{append(captured, 0), captured[:5], []byte("EAAS\x01\x01"), []byte("EAAS\x02\x00")} {
		if IsRequest(bad) {
			t.Errorf("IsRequest(%x) = true", bad)
		}
	}
}

func TestAnnouncementGolden(t *testing.T) {
	wire := mustHex(t, acceptedAnnouncement)
	a, err := Parse(wire)
	if err != nil {
		t.Fatal(err)
	}
	want := Announcement{
		ID:      [16]byte{0x6d, 0x2a, 0x9b, 0x1e, 0x0e, 0xaa, 0x4c, 0x0b, 0x9e, 0x5a, 0x50, 0xbe, 0x00, 0x00, 0xea, 0xa5},
		Name:    "EAAS Probe",
		URL:     "grpc://192.168.1.4:50010",
		Version: "5.1.0",
		Type:    SourceLibrary,
		Key:     LibraryKey,
	}
	if a != want {
		t.Fatalf("parsed %+v\nwant   %+v", a, want)
	}
	encoded, err := want.MarshalBinary()
	if err != nil || !bytes.Equal(encoded, wire) {
		t.Fatalf("re-encoding differs: %x (%v)", encoded, err)
	}
}

func TestAnnouncementValidation(t *testing.T) {
	valid := Announcement{ID: [16]byte{1}, Name: "host", URL: "grpc://10.0.0.1:50010", Version: "5.1.0", Type: SourceLibrary, Key: "_"}
	for name, mutate := range map[string]func(*Announcement){
		"nil id":       func(a *Announcement) { a.ID = [16]byte{} },
		"empty name":   func(a *Announcement) { a.Name = "" },
		"bad url":      func(a *Announcement) { a.URL = "not a url" },
		"no version":   func(a *Announcement) { a.Version = "" },
		"empty key":    func(a *Announcement) { a.Key = "" },
		"unknown type": func(a *Announcement) { a.Type = 3 },
	} {
		a := valid
		mutate(&a)
		if _, err := a.MarshalBinary(); err == nil {
			t.Errorf("%s: MarshalBinary accepted %+v", name, a)
		}
	}
	wire, _ := valid.MarshalBinary()
	if _, err := Parse(append(wire, 0)); err == nil || !strings.Contains(err.Error(), "trailing") {
		t.Errorf("trailing byte accepted: %v", err)
	}
	if _, err := Parse(wire[:len(wire)-1]); err == nil {
		t.Error("truncated datagram accepted")
	}
	if _, err := Parse(mustHex(t, sclive4Request)); err == nil {
		t.Error("a request parsed as an announcement")
	}
	// Non-ASCII names survive the UTF-16 round trip.
	unicode := valid
	unicode.Name = "Ἐγγ Café ♫ 🎧"
	wire, _ = unicode.MarshalBinary()
	if back, err := Parse(wire); err != nil || back.Name != unicode.Name {
		t.Errorf("unicode name round trip: %q, %v", back.Name, err)
	}
}

func freeUDPPort(t *testing.T) int {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).Port
}

func TestBeaconAndDiscovererLoopback(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	port := freeUDPPort(t)
	loopback := netip.MustParseAddr("127.0.0.1")
	id := [16]byte{0xaa, 0xbb}

	beaconCtx, stopBeacon := context.WithCancel(ctx)
	beacon, err := ListenBeacon(beaconCtx, BeaconConfig{
		Port:               port,
		Networks:           func() []netip.Prefix { return []netip.Prefix{netip.PrefixFrom(loopback, 8)} },
		AnswerOwnAddresses: true, // requester and beacon share 127.0.0.1
		Announce: func(local netip.Addr) []Announcement {
			return []Announcement{{ID: id, Name: "Test Host", URL: "grpc://" + local.String() + ":50010", Version: "5.1.0", Type: SourceLibrary, Key: LibraryKey}}
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	events, err := Discover(ctx, DiscovererConfig{
		Port: port, Interval: 50 * time.Millisecond, Expiry: 300 * time.Millisecond,
		Broadcast: loopback, Locals: []netip.Addr{loopback}, IncludeSelf: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	found := <-events
	if found.Kind != Found || found.Source.Name != "Test Host" || found.Source.URL != "grpc://127.0.0.1:50010" || found.Source.ID != id {
		t.Fatalf("first event = %+v", found)
	}
	stopBeacon()
	beacon.Close()
	select {
	case lost := <-events:
		if lost.Kind != Lost || lost.Source.ID != id {
			t.Fatalf("after stopping the beacon got %+v", lost)
		}
	case <-ctx.Done():
		t.Fatal("source never expired")
	}
}

func TestBeaconIgnoresOwnAddressByDefault(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	port := freeUDPPort(t)
	answered := make(chan struct{}, 1)
	beacon, err := ListenBeacon(ctx, BeaconConfig{
		Port:     port,
		Networks: func() []netip.Prefix { return []netip.Prefix{netip.MustParsePrefix("127.0.0.1/8")} },
		Announce: func(netip.Addr) []Announcement { answered <- struct{}{}; return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer beacon.Close()
	c, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Write(Request())
	select {
	case <-answered:
		t.Fatal("beacon answered a request from its own address (Engine DJ ignores those)")
	case <-time.After(300 * time.Millisecond):
	}
}

func TestBeaconIgnoresForeignSubnets(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	port := freeUDPPort(t)
	answered := make(chan struct{}, 1)
	beacon, err := ListenBeacon(ctx, BeaconConfig{
		Port:     port,
		Networks: func() []netip.Prefix { return []netip.Prefix{netip.MustParsePrefix("10.99.0.1/24")} },
		Announce: func(netip.Addr) []Announcement { answered <- struct{}{}; return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer beacon.Close()
	c, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Write(Request())
	select {
	case <-answered:
		t.Fatal("beacon answered a requester outside its networks")
	case <-time.After(300 * time.Millisecond):
	}
}
