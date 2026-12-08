package discovery

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"time"
)

// BeaconConfig describes what a host announces.
type BeaconConfig struct {
	// Port to listen on; 0 means Port (11224).
	Port int
	// Announce returns the announcements for a requester reached through the
	// local interface address local. Engine DJ sends one datagram per source,
	// with the gRPC URL built from that interface's address.
	Announce func(local netip.Addr) []Announcement
	// Networks lists the local prefixes the beacon serves. Requests from
	// outside every prefix are ignored, as Engine DJ does. Nil means the IPv4
	// prefixes of all up, non-loopback interfaces, re-read on each request.
	Networks func() []netip.Prefix
	// AnswerOwnAddresses also answers requests sent from one of the
	// Networks' own addresses. Engine DJ ignores those; enable it to discover
	// a server from the same host.
	AnswerOwnAddresses bool
	// OnError receives non-fatal send/receive errors (optional).
	OnError func(error)
}

// Beacon answers discovery requests until Close or context cancellation.
type Beacon struct {
	conn *net.UDPConn
	cfg  BeaconConfig
	done chan struct{}
}

// ListenBeacon binds 0.0.0.0:Port and serves requests in the background.
func ListenBeacon(ctx context.Context, cfg BeaconConfig) (*Beacon, error) {
	if cfg.Announce == nil {
		return nil, errors.New("discovery: BeaconConfig.Announce is required")
	}
	if cfg.Port == 0 {
		cfg.Port = Port
	}
	if cfg.Networks == nil {
		// Engine DJ re-reads interfaces every 5 s; enumerating them per
		// request is slow on Windows (~50 ms) and delays the reply.
		cfg.Networks = CachedInterfacePrefixes(5 * time.Second)
	}
	conn, err := listenShared(ctx, fmt.Sprintf("0.0.0.0:%d", cfg.Port))
	if err != nil {
		return nil, err
	}
	b := &Beacon{conn: conn, cfg: cfg, done: make(chan struct{})}
	go func() {
		<-ctx.Done()
		conn.Close()
	}()
	go b.serve()
	return b, nil
}

// Close stops the beacon and waits for its loop to exit.
func (b *Beacon) Close() error {
	err := b.conn.Close()
	<-b.done
	return err
}

func (b *Beacon) serve() {
	defer close(b.done)
	buf := make([]byte, 1500)
	for {
		n, from, err := b.conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			b.report(err)
			continue
		}
		if !IsRequest(buf[:n]) {
			continue
		}
		networks := b.cfg.Networks()
		remote := from.Addr().Unmap()
		if !b.cfg.AnswerOwnAddresses && isOwnAddress(remote, networks) {
			continue
		}
		local, ok := localAddressFor(remote, networks)
		if !ok {
			continue
		}
		for _, a := range b.cfg.Announce(local) {
			datagram, err := a.MarshalBinary()
			if err != nil {
				b.report(err)
				continue
			}
			if _, err := b.conn.WriteToUDPAddrPort(datagram, from); err != nil {
				b.report(err)
			}
		}
	}
}

func (b *Beacon) report(err error) {
	if b.cfg.OnError != nil {
		b.cfg.OnError(err)
	}
}

// localAddressFor picks the local address whose prefix contains remote.
func localAddressFor(remote netip.Addr, networks []netip.Prefix) (netip.Addr, bool) {
	for _, p := range networks {
		if p.Contains(remote) {
			return p.Addr(), true
		}
	}
	return netip.Addr{}, false
}

// CachedInterfacePrefixes returns InterfacePrefixes, re-reading the system's
// interfaces at most once per refresh interval.
func CachedInterfacePrefixes(refresh time.Duration) func() []netip.Prefix {
	var (
		mu      sync.Mutex
		cached  []netip.Prefix
		expires time.Time
	)
	return func() []netip.Prefix {
		mu.Lock()
		defer mu.Unlock()
		if now := time.Now(); now.After(expires) {
			cached, expires = InterfacePrefixes(), now.Add(refresh)
		}
		return cached
	}
}

func isOwnAddress(remote netip.Addr, networks []netip.Prefix) bool {
	for _, p := range networks {
		if p.Addr() == remote {
			return true
		}
	}
	return false
}

// InterfacePrefixes returns, for every interface that is up, running and
// broadcast-capable but not a loopback, its first IPv4 address with prefix —
// the networks Engine DJ serves (link-local 169.254/16 included).
func InterfacePrefixes() []netip.Prefix {
	var out []netip.Prefix
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	for _, iface := range ifaces {
		const want = net.FlagUp | net.FlagRunning | net.FlagBroadcast
		if iface.Flags&want != want || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipnet, ok := addr.(*net.IPNet)
			if !ok || ipnet.IP.To4() == nil {
				continue
			}
			ip, _ := netip.AddrFromSlice(ipnet.IP.To4())
			ones, _ := ipnet.Mask.Size()
			out = append(out, netip.PrefixFrom(ip, ones))
			break // first IPv4 address only
		}
	}
	return out
}
