// Package server is an EAAS library host: it answers discovery, serves the
// enginelibrary.v1 and networktrust.v1 gRPC services and the HTTP file server
// the way Engine DJ 5.1.0 does, on top of any library.Library backend.
package server

import (
	"crypto/rand"
	"log/slog"
	"net/netip"
	"os"

	"enginedj-eaas/library"
)

// Ports and identity defaults of Engine DJ 5.1.0. Players take the gRPC port
// from the discovery URL but always use HTTP port 50020 on the same host.
const (
	DefaultGRPCPort = 50010
	DefaultHTTPPort = 50020
	DefaultVersion  = "5.1.0.2acfe893c4"
)

// Config describes a server.
type Config struct {
	// Library is the backend to publish (required). If it also implements
	// library.Writer, PutEvents are persisted; if it implements
	// library.Watcher, its changes are pushed to players automatically.
	Library library.Library

	// ID is the announced source UUID; keep it stable across restarts so
	// players recognise the library. Zero means random (per process).
	ID [16]byte
	// Name is the announced host name; empty means os.Hostname().
	Name string
	// Version is the announced software version; empty means DefaultVersion.
	Version string

	GRPCPort      int // 0 means DefaultGRPCPort
	HTTPPort      int // 0 means DefaultHTTPPort; players assume 50020
	DiscoveryPort int // 0 means discovery.Port; negative disables the beacon

	// Networks returns the local prefixes to serve; requests from other
	// subnets are ignored. Nil means every up, non-loopback IPv4 interface.
	Networks func() []netip.Prefix
	// AnswerOwnAddresses also answers discovery requests sent from this
	// host's own addresses (Engine DJ ignores them; useful for local tests).
	AnswerOwnAddresses bool

	// Trust decides CreateTrust requests; nil accepts everyone. Trust is
	// never enforced on library calls, exactly like Engine DJ.
	Trust TrustPolicy

	// Compat selects Engine DJ quirks; the zero value reproduces them all.
	Compat Compat

	Logger *slog.Logger
}

// Compat toggles reproductions of Engine DJ 5.1.0 behaviour that a server
// might prefer to improve on. The zero value is faithful.
type Compat struct {
	// AllowBPMSearch makes SEARCH_QUERY_FIELD_BPM work. Engine DJ answers any
	// SearchTracks using it with ABORTED "Unable to read tracks".
	AllowBPMSearch bool
	// ReplaceDuplicateDeviceStreams lets a second EventStream with the same
	// device_id replace the first. Engine DJ rejects the newcomer with
	// ABORTED "Device id was already registered".
	ReplaceDuplicateDeviceStreams bool
	// FixPlayerFilters makes the search filter lists work on players:
	// KEY filters also match the Camelot names players send back from
	// GetSearchFilters (Engine DJ matches only key numbers, so a player's Key
	// categories come back empty, live run 2). It also drops an empty BPM
	// entry from GetSearchFilters, which players show as "No Bpm" and fail to
	// open; Engine DJ never lists one, but a library.FilterProvider might.
	FixPlayerFilters bool
	// BlankUnknownKey sends an empty key for tracks without one (NoKey, a
	// NULL key). Engine DJ sends "8B" for those (it maps NULL to key index
	// 0), so players show 8B until they analyse; stored keys outside 0..23
	// (library.UnnamedKey and the like) are sent empty either way.
	BlankUnknownKey bool
	// SingleWriteEvent sends each PutEvents change once to the other devices.
	// Engine DJ (observed) sends a copy to every device except the writer,
	// then another copy to every device including the writer.
	SingleWriteEvent bool
}

func (c *Config) withDefaults() Config {
	out := *c
	if out.ID == ([16]byte{}) {
		rand.Read(out.ID[:])
		out.ID[6] = out.ID[6]&0x0f | 0x40
		out.ID[8] = out.ID[8]&0x3f | 0x80
	}
	if out.Name == "" {
		out.Name, _ = os.Hostname()
		if out.Name == "" {
			out.Name = "EAAS Library"
		}
	}
	if out.Version == "" {
		out.Version = DefaultVersion
	}
	if out.GRPCPort == 0 {
		out.GRPCPort = DefaultGRPCPort
	}
	if out.HTTPPort == 0 {
		out.HTTPPort = DefaultHTTPPort
	}
	if out.Trust == nil {
		out.Trust = AcceptAll
	}
	if out.Logger == nil {
		out.Logger = slog.New(slog.DiscardHandler)
	}
	return out
}
