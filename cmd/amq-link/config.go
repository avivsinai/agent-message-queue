//go:build darwin || linux

package main

import (
	"crypto/x509"
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"
	ma "github.com/multiformats/go-multiaddr"

	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
)

const (
	settingsName = linkipc.SettingsName
	maxSettings  = linkipc.MaxSettings
	maxDirect    = linkipc.MaxDirect
)

// errMalformed marks a trusted file with invalid content, for which the last
// good settings stay in force.
var errMalformed = errors.New("malformed")

// member is one valid reading of link.json. Its zero value allows nothing.
type member struct {
	listen      []ma.Multiaddr
	relay       *relayRoute
	allowDirect bool // false for relay_only
	direct      map[peer.ID][]string
}

// relayRoute is the one relay this member may use.
type relayRoute struct {
	id    peer.ID
	addr  ma.Multiaddr
	name  string // the TLS name that the certificate must carry
	ca    string // the file of roots, or "" for the system's
	roots *x509.CertPool
	// raw is the text of the setting and the certificate file, to tell a
	// changed relay from an unchanged one.
	raw    string
	guests []string // Binding-scoped IDs to admit on this relay.
}

type memberFile linkipc.Routes

// loadMember reads the settings of this moment. An error that is not
// errMalformed comes with what it leaves allowed: nothing without link.json,
// and no relay without the file that proves the relay.
func loadMember() (*member, error) {
	data, err := linkipc.ReadPrivate(settingsName, maxSettings)
	if err != nil {
		return &member{}, fmt.Errorf("%s: %w", settingsName, err)
	}
	if data == nil {
		return &member{}, fmt.Errorf("%s is missing in the link directory", settingsName)
	}
	var file memberFile
	if err := linkipc.DecodeStrict(data, &file); err != nil {
		return nil, fmt.Errorf("%s: %w: %w", settingsName, errMalformed, err)
	}
	m, err := file.member()
	if err != nil {
		return nil, fmt.Errorf("%s: %w: %w", settingsName, errMalformed, err)
	}
	if m.relay == nil {
		return m, nil
	}
	if err := m.relay.loadRoots(); err != nil {
		m.relay = nil
		return m, fmt.Errorf("%s: %w", settingsName, err)
	}
	return m, nil
}

// Only a malformed but still trusted CA file may keep the previous relay.
func (r *relayRoute) loadRoots() error {
	roots, data, err := (linkipc.RelayRoute{CAFile: r.ca}).Roots()
	if errors.Is(err, linkipc.ErrMalformedCA) {
		return fmt.Errorf("%w: %w", errMalformed, err)
	}
	if err != nil {
		return err
	}
	r.roots = roots
	r.raw += string(data)
	return nil
}

// recheck returns m without a relay whose ca_file is missing or untrusted now.
func (m member) recheck() (*member, error) {
	if m.relay == nil {
		return &m, nil
	}
	err := (&relayRoute{ca: m.relay.ca}).loadRoots()
	if err == nil || errors.Is(err, errMalformed) {
		return &m, nil
	}
	m.relay = nil
	return &m, err
}

func (f memberFile) member() (*member, error) {
	if err := linkipc.Routes(f).Validate(); err != nil {
		return nil, err
	}
	m := &member{allowDirect: !f.RelayOnly, direct: map[peer.ID][]string{}}
	for _, text := range f.Listen {
		addr, err := listenAddr(text)
		if err != nil {
			return nil, err
		}
		m.listen = append(m.listen, addr)
	}
	for text, addrs := range f.Direct {
		id, err := peer.Decode(text)
		if err != nil {
			return nil, err
		}
		m.direct[id] = addrs
	}
	if f.Relay == nil {
		return m, nil
	}
	id, err := peer.Decode(f.Relay.TransportID)
	if err != nil {
		return nil, err
	}
	host, port, err := f.Relay.Endpoint()
	if err != nil {
		return nil, err
	}
	kind := "dns"
	if ip, err := netip.ParseAddr(host); err == nil {
		kind = ipKind(ip)
	}
	addr, err := ma.NewMultiaddr("/" + kind + "/" + host + "/tcp/" + port + "/tls/ws")
	if err != nil {
		return nil, fmt.Errorf("relay url: %w", err)
	}
	m.relay = &relayRoute{id: id, addr: addr, name: f.Relay.TLSName, ca: f.Relay.CAFile, raw: fmt.Sprintf("%q", *f.Relay)}
	return m, nil
}

func parsePeer(text string) (peer.ID, error) {
	if err := linkipc.CheckTransportID(text); err != nil {
		return "", err
	}
	return peer.Decode(text)
}

func ipKind(ip netip.Addr) string {
	if ip.Is4() {
		return "ip4"
	}
	return "ip6"
}

func listenAddr(text string) (ma.Multiaddr, error) {
	at, err := linkipc.ListenEndpoint(text)
	if err != nil {
		return nil, err
	}
	return ma.NewMultiaddr(fmt.Sprintf("/%s/%s/tcp/%d", ipKind(at.Addr()), at.Addr(), at.Port()))
}

// relayConfig is one valid reading of the relay's own configuration.
type relayConfig struct {
	name     string
	identity string
	cert     string
	key      string
	dir      string
	listen   ma.Multiaddr
	members  map[peer.ID]bool
	issuers  map[peer.ID]bool
	limits   relayLimits
}

// relayLimits bounds what the relay spends. Every value is positive.
type relayLimits struct {
	ReservationSeconds int64 `json:"reservation_seconds"`
	Reservations       int64 `json:"reservations"`
	ReservationsPerIP  int64 `json:"reservations_per_ip"`
	Circuits           int64 `json:"circuits"`
	CircuitsPerMember  int64 `json:"circuits_per_member"`
	CircuitSeconds     int64 `json:"circuit_seconds"`
	CircuitBytes       int64 `json:"circuit_bytes"`
	MemoryBytes        int64 `json:"memory_bytes"`
}

// defaultRelayLimits lets a slot of 4 GiB move in up to one hour.
func defaultRelayLimits() relayLimits {
	return relayLimits{
		ReservationSeconds: 3600, Reservations: 128, ReservationsPerIP: 32,
		Circuits: 64, CircuitsPerMember: 16,
		CircuitSeconds: 3600, CircuitBytes: 4 << 30, MemoryBytes: 512 << 20,
	}
}

func (l relayLimits) check() error {
	for _, bound := range []struct {
		name           string
		value, low, up int64
	}{
		{"reservation_seconds", l.ReservationSeconds, 60, 24 * 3600},
		{"reservations", l.Reservations, 1, 4096},
		{"reservations_per_ip", l.ReservationsPerIP, 1, l.Reservations},
		{"circuits", l.Circuits, 1, 4096},
		{"circuits_per_member", l.CircuitsPerMember, 1, l.Circuits},
		{"circuit_seconds", l.CircuitSeconds, 1, int64(7 * 24 * time.Hour / time.Second)},
		{"circuit_bytes", l.CircuitBytes, 1, 1 << 50},
		{"memory_bytes", l.MemoryBytes, 64 << 20, 1 << 40},
	} {
		if bound.value < bound.low || bound.value > bound.up {
			return fmt.Errorf("limits.%s must be from %d to %d", bound.name, bound.low, bound.up)
		}
	}
	return nil
}

func loadRelay(path string) (*relayConfig, error) {
	dir, name := filepath.Split(path)
	data, err := linkipc.ReadOwned(filepath.Clean(dir), name, maxSettings, 0o600)
	if err != nil {
		return nil, fmt.Errorf("relay configuration: %w", err)
	}
	if data == nil {
		return nil, fmt.Errorf("relay configuration %s is missing", path)
	}
	file := struct {
		Version     int         `json:"version"`
		Identity    string      `json:"identity"`
		Certificate string      `json:"certificate"`
		Key         string      `json:"key"`
		Listen      string      `json:"listen"`
		Members     []string    `json:"members"`
		Issuers     []string    `json:"pairing_issuers"`
		Limits      relayLimits `json:"limits"`
	}{Limits: defaultRelayLimits()}
	c := &relayConfig{name: name, dir: filepath.Clean(dir), members: map[peer.ID]bool{}}
	err = func() error {
		if err := linkipc.DecodeStrict(data, &file); err != nil {
			return err
		}
		if file.Version != 1 {
			return fmt.Errorf("version is %d, want 1", file.Version)
		}
		for _, name := range []string{file.Identity, file.Certificate, file.Key} {
			if name == "" || name != filepath.Base(name) || name == "." || name == ".." {
				return errors.New("identity, certificate and key must be file names beside the configuration")
			}
		}
		c.identity, c.cert, c.key = file.Identity, file.Certificate, file.Key
		addr, err := listenAddr(file.Listen)
		if err != nil {
			return err
		}
		c.listen = addr.Encapsulate(ma.StringCast("/tls/ws"))
		for _, text := range file.Members {
			id, err := parsePeer(text)
			if err != nil {
				return fmt.Errorf("member %q: %w", text, err)
			}
			if c.members[id] {
				return fmt.Errorf("member %s is listed twice", id)
			}
			c.members[id] = true
		}
		c.issuers = make(map[peer.ID]bool)
		for _, text := range file.Issuers {
			id, err := parsePeer(text)
			if err != nil || !c.members[id] || c.issuers[id] {
				return errors.New("pairing_issuers must name distinct listed members")
			}
			c.issuers[id] = true
		}
		c.limits = file.Limits
		return c.limits.check()
	}()
	if err != nil {
		return nil, fmt.Errorf("relay configuration: %w: %w", errMalformed, err)
	}
	return c, nil
}
