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

// Engine DJ's client timing: a request every 2 s, a source is dropped after
// four 3 s checks without an answer.
const (
	RequestInterval = 2 * time.Second
	ExpiryTimeout   = 12 * time.Second
)

// Source is an announcement seen from a particular host.
type Source struct {
	Announcement
	From     netip.AddrPort
	LastSeen time.Time
}

// EventKind classifies discoverer events.
type EventKind int

const (
	Found EventKind = iota
	Changed
	Lost
)

func (k EventKind) String() string { return [...]string{"found", "changed", "lost"}[k] }

// Event reports a source appearing, changing or expiring.
type Event struct {
	Kind   EventKind
	Source Source
}

// DiscovererConfig tunes a discoverer; the zero value matches Engine DJ.
type DiscovererConfig struct {
	Port      int           // destination port, default Port
	Interval  time.Duration // default RequestInterval
	Expiry    time.Duration // default ExpiryTimeout
	Broadcast netip.Addr    // default 255.255.255.255
	// Locals are the local IPv4 addresses to send from; default: the
	// addresses of InterfacePrefixes. Responses from these are ignored
	// unless IncludeSelf is set (Engine DJ's -localEaas).
	Locals      []netip.Addr
	IncludeSelf bool
	// IgnoreIDs drops announcements carrying one of these ids (a host's own).
	IgnoreIDs [][16]byte
}

// Discover broadcasts requests and streams events until ctx ends. The
// channel is closed when discovery stops.
func Discover(ctx context.Context, cfg DiscovererConfig) (<-chan Event, error) {
	if cfg.Port == 0 {
		cfg.Port = Port
	}
	if cfg.Interval == 0 {
		cfg.Interval = RequestInterval
	}
	if cfg.Expiry == 0 {
		cfg.Expiry = ExpiryTimeout
	}
	if !cfg.Broadcast.IsValid() {
		cfg.Broadcast = netip.AddrFrom4([4]byte{255, 255, 255, 255})
	}
	if cfg.Locals == nil {
		for _, p := range InterfacePrefixes() {
			cfg.Locals = append(cfg.Locals, p.Addr())
		}
	}
	if len(cfg.Locals) == 0 {
		return nil, errors.New("discovery: no local IPv4 address to send from")
	}

	type datagram struct {
		data []byte
		from netip.AddrPort
	}
	incoming := make(chan datagram, 64)
	var conns []*net.UDPConn
	var readers sync.WaitGroup
	for _, local := range cfg.Locals {
		conn, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(local, 0)))
		if err != nil {
			for _, c := range conns {
				c.Close()
			}
			return nil, fmt.Errorf("discovery: bind %s: %w", local, err)
		}
		conns = append(conns, conn)
		readers.Add(1)
		go func() {
			defer readers.Done()
			buf := make([]byte, 2048)
			for {
				n, from, err := conn.ReadFromUDPAddrPort(buf)
				if err != nil {
					if errors.Is(err, net.ErrClosed) {
						return
					}
					continue
				}
				select {
				case incoming <- datagram{append([]byte(nil), buf[:n]...), from}:
				case <-ctx.Done():
					return
				}
			}
		}()
	}

	isLocal := map[netip.Addr]bool{}
	for _, l := range cfg.Locals {
		isLocal[l] = true
	}
	ignored := map[[16]byte]bool{}
	for _, id := range cfg.IgnoreIDs {
		ignored[id] = true
	}

	events := make(chan Event, 16)
	go func() {
		defer close(events)
		defer readers.Wait()
		defer func() {
			for _, c := range conns {
				c.Close()
			}
		}()
		destination := net.UDPAddrFromAddrPort(netip.AddrPortFrom(cfg.Broadcast, uint16(cfg.Port)))
		send := func() {
			for _, c := range conns {
				c.WriteToUDP(Request(), destination)
			}
		}
		emit := func(e Event) bool {
			select {
			case events <- e:
				return true
			case <-ctx.Done():
				return false
			}
		}
		type key struct {
			host netip.Addr
			id   [16]byte
			k    string
		}
		known := map[key]Source{}
		ticker := time.NewTicker(cfg.Interval)
		defer ticker.Stop()
		send()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				send()
				now := time.Now()
				for k, s := range known {
					if now.Sub(s.LastSeen) > cfg.Expiry {
						delete(known, k)
						if !emit(Event{Lost, s}) {
							return
						}
					}
				}
			case d := <-incoming:
				a, err := Parse(d.data)
				if err != nil || ignored[a.ID] || (isLocal[d.from.Addr().Unmap()] && !cfg.IncludeSelf) {
					continue
				}
				k := key{d.from.Addr().Unmap(), a.ID, a.Key}
				previous, seen := known[k]
				s := Source{Announcement: a, From: d.from, LastSeen: time.Now()}
				known[k] = s
				switch {
				case !seen:
					if !emit(Event{Found, s}) {
						return
					}
				case previous.Announcement != a:
					if !emit(Event{Changed, s}) {
						return
					}
				}
			}
		}
	}()
	return events, nil
}
