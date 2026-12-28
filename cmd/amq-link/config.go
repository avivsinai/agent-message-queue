//go:build darwin || linux

package main

import (
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"
	ma "github.com/multiformats/go-multiaddr"

	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
)

const (
	settingsName = "link.json"
	maxSettings  = 64 << 10
	maxDirect    = 4
	maxListen    = 4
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
	// raw is the text of every file read, to tell an edit from no edit.
	raw string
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
	raw string
}

type memberFile struct {
	Version int      `json:"version"`
	Listen  []string `json:"listen,omitempty"`
	Relay   *struct {
		URL     string `json:"url"`
		TLSName string `json:"tls_name"`
		Peer    string `json:"peer"`
		CAFile  string `json:"ca_file,omitempty"`
	} `json:"relay,omitempty"`
	RelayOnly bool                `json:"relay_only,omitempty"`
	Direct    map[string][]string `json:"direct,omitempty"`
}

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
	m.raw = string(data)
	if m.relay == nil {
		return m, nil
	}
	if err := m.relay.loadRoots(); err != nil {
		m.relay = nil
		return m, fmt.Errorf("%s: %w", settingsName, err)
	}
	m.raw += m.relay.raw
	return m, nil
}

// loadRoots reads the file that replaces the system's certificate authorities.
func (r *relayRoute) loadRoots() error {
	if r.ca == "" {
		return nil
	}
	data, err := linkipc.ReadPrivate(r.ca, maxSettings)
	if err != nil {
		return fmt.Errorf("relay ca_file: %w", err)
	}
	if data == nil {
		return fmt.Errorf("relay ca_file %s is missing in the link directory", r.ca)
	}
	r.roots = x509.NewCertPool()
	if !r.roots.AppendCertsFromPEM(data) {
		return fmt.Errorf("relay ca_file: %w: it has no certificate", errMalformed)
	}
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
	m.relay, m.raw = nil, ""
	return &m, err
}

func (f memberFile) member() (*member, error) {
	if f.Version != 1 {
		return nil, fmt.Errorf("version is %d, want 1", f.Version)
	}
	m := &member{allowDirect: !f.RelayOnly, direct: map[peer.ID][]string{}}
	if f.RelayOnly && (f.Relay == nil || len(f.Listen) > 0 || len(f.Direct) > 0) {
		return nil, errors.New("relay_only needs a relay and no listen or direct addresses")
	}
	if len(f.Listen) > maxListen {
		return nil, fmt.Errorf("at most %d listen addresses", maxListen)
	}
	for _, text := range f.Listen {
		addr, err := listenAddr(text)
		if err != nil {
			return nil, err
		}
		m.listen = append(m.listen, addr)
	}
	for text, addrs := range f.Direct {
		id, err := parsePeer(text)
		if err != nil {
			return nil, fmt.Errorf("direct %q: %w", text, err)
		}
		if len(addrs) < 1 || len(addrs) > maxDirect {
			return nil, fmt.Errorf("direct %s needs 1 to %d addresses", id, maxDirect)
		}
		for _, addr := range addrs {
			if _, _, err := splitHostPort(addr); err != nil {
				return nil, fmt.Errorf("direct %s: %w", id, err)
			}
		}
		m.direct[id] = addrs
	}
	if f.Relay == nil {
		return m, nil
	}
	id, err := parsePeer(f.Relay.Peer)
	if err != nil {
		return nil, fmt.Errorf("relay: %w", err)
	}
	if _, ok := m.direct[id]; ok {
		return nil, errors.New("the relay cannot also be a direct peer")
	}
	at, err := url.Parse(f.Relay.URL)
	if err != nil || at.Scheme != "wss" || at.User != nil || at.RawQuery != "" || at.Fragment != "" || strings.Trim(at.Path, "/") != "" {
		return nil, errors.New("relay url must be wss://host or wss://host:port")
	}
	port := at.Port()
	if port == "" {
		port = "443"
	}
	host, _, err := splitHostPort(net.JoinHostPort(at.Hostname(), port))
	if err != nil {
		return nil, fmt.Errorf("relay url: %w", err)
	}
	if !hostName(f.Relay.TLSName) {
		return nil, errors.New("relay tls_name must be a host name")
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
	if ca := f.Relay.CAFile; ca != "" && ca != filepath.Base(ca) {
		return nil, errors.New("relay ca_file must be a file name in the link directory")
	}
	return m, nil
}

func parsePeer(text string) (peer.ID, error) {
	if err := linkipc.CheckPeerID(text); err != nil {
		return "", err
	}
	return peer.Decode(text)
}

func splitHostPort(text string) (host, port string, err error) {
	host, port, err = net.SplitHostPort(text)
	if err != nil {
		return "", "", fmt.Errorf("%q must be host:port", text)
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return "", "", fmt.Errorf("%q needs a port from 1 to 65535", text)
	}
	if ip, err := netip.ParseAddr(host); err == nil && ip.Zone() == "" {
		return host, port, nil
	}
	if !hostName(host) {
		return "", "", fmt.Errorf("%q needs a host name or an IP address", text)
	}
	return host, port, nil
}

func hostName(s string) bool {
	return len(s) >= 1 && len(s) <= 253 && !strings.ContainsFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '.'
	})
}

func ipKind(ip netip.Addr) string {
	if ip.Is4() {
		return "ip4"
	}
	return "ip6"
}

func listenAddr(text string) (ma.Multiaddr, error) {
	at, err := netip.ParseAddrPort(text)
	if err != nil || at.Port() == 0 || at.Addr().Zone() != "" {
		return nil, fmt.Errorf("listen %q must be an IP address and a port", text)
	}
	return ma.NewMultiaddr(fmt.Sprintf("/%s/%s/tcp/%d", ipKind(at.Addr()), at.Addr(), at.Port()))
}

// relayConfig is one valid reading of the relay's own configuration.
type relayConfig struct {
	identity string
	cert     string
	key      string
	dir      string
	listen   ma.Multiaddr
	members  map[peer.ID]bool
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
		Limits      relayLimits `json:"limits"`
	}{Limits: defaultRelayLimits()}
	c := &relayConfig{dir: filepath.Clean(dir), members: map[peer.ID]bool{}}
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
		c.limits = file.Limits
		return c.limits.check()
	}()
	if err != nil {
		return nil, fmt.Errorf("relay configuration: %w: %w", errMalformed, err)
	}
	return c, nil
}
