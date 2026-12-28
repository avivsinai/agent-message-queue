package linkipc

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
)

const (
	IdentityName = "identity.pem"
	SettingsName = "link.json"
	MaxSettings  = 64 << 10
	MaxDirect    = 4
	maxListen    = 4
)

// Routes is the private configuration shared by setup and the companion.
// Direct entries belong to individual remote transport identities.
type Routes struct {
	Version   int                 `json:"version"`
	Listen    []string            `json:"listen,omitempty"`
	Share     []string            `json:"share,omitempty"` // Last confirmed public addresses for setup only.
	Relay     *RelayRoute         `json:"relay,omitempty"`
	RelayOnly bool                `json:"relay_only,omitempty"`
	Direct    map[string][]string `json:"direct,omitempty"`
}

// PublicRelay identifies the server the operator chose. Only these fields
// can travel in a setup offer.
type PublicRelay struct {
	URL         string `json:"url"`
	TLSName     string `json:"tls_name"`
	TransportID string `json:"transport_id"`
}

// RelayRoute adds this computer's private trust store to the public route.
type RelayRoute struct {
	PublicRelay
	CAFile string `json:"ca_file,omitempty"`
}

// Validate checks the network policy without touching the network or local files.
func (f Routes) Validate() error {
	if f.Version != 1 {
		return fmt.Errorf("version is %d, want 1", f.Version)
	}
	if f.RelayOnly && (f.Relay == nil || len(f.Listen) > 0 || len(f.Direct) > 0) {
		return errors.New("relay_only needs a relay and no listen or direct addresses")
	}
	if len(f.Listen) > maxListen {
		return fmt.Errorf("at most %d listen addresses", maxListen)
	}
	for _, text := range f.Listen {
		_, err := ListenEndpoint(text)
		if err != nil {
			return err
		}
	}
	if len(f.Share) > MaxDirect {
		return fmt.Errorf("at most %d addresses to share", MaxDirect)
	}
	for _, addr := range f.Share {
		if _, _, err := SplitHostPort(addr); err != nil {
			return fmt.Errorf("share: %w", err)
		}
	}
	for text, addrs := range f.Direct {
		err := CheckTransportID(text)
		if err != nil {
			return fmt.Errorf("direct %q: %w", text, err)
		}
		if len(addrs) < 1 || len(addrs) > MaxDirect {
			return fmt.Errorf("direct %s needs 1 to %d addresses", text, MaxDirect)
		}
		for _, addr := range addrs {
			if _, _, err := SplitHostPort(addr); err != nil {
				return fmt.Errorf("direct %s: %w", text, err)
			}
		}
	}
	if f.Relay == nil {
		return nil
	}

	if _, ok := f.Direct[f.Relay.TransportID]; ok {
		return errors.New("the relay cannot also be a direct peer")
	}
	if err := f.Relay.checkCAName(); err != nil {
		return err
	}
	_, _, err := f.Relay.Endpoint()
	return err
}

// Endpoint validates a relay without resolving its name or contacting it.
func (r PublicRelay) Endpoint() (host, port string, err error) {
	if err := CheckTransportID(r.TransportID); err != nil {
		return "", "", fmt.Errorf("relay: %w", err)
	}
	at, err := url.Parse(r.URL)
	if err != nil || at.Scheme != "wss" || at.User != nil || at.RawQuery != "" || at.Fragment != "" || strings.Trim(at.Path, "/") != "" {
		return "", "", errors.New("relay url must be wss://host or wss://host:port")
	}
	port = at.Port()
	if port == "" {
		port = "443"
	}
	host, _, err = SplitHostPort(net.JoinHostPort(at.Hostname(), port))
	if err != nil {
		return "", "", fmt.Errorf("relay url: %w", err)
	}
	if !hostName(r.TLSName) {
		return "", "", errors.New("relay tls_name must be a host name")
	}
	return host, port, nil
}

// SplitHostPort validates one public direct or relay address.
func SplitHostPort(text string) (host, port string, err error) {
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

// ListenEndpoint requires a literal IP address and a nonzero port.
func ListenEndpoint(text string) (netip.AddrPort, error) {
	at, err := netip.ParseAddrPort(text)
	if err != nil || at.Port() == 0 || at.Addr().Zone() != "" {
		return netip.AddrPort{}, fmt.Errorf("listen %q must be an IP address and a port", text)
	}
	return at, nil
}

// ErrMalformedCA distinguishes a trusted but invalid edit from lost trust.
var ErrMalformedCA = errors.New("relay ca_file has no certificate")

func (r RelayRoute) checkCAName() error {
	if ca := r.CAFile; ca != "" && (ca != filepath.Base(ca) || ca == "." || ca == "..") {
		return errors.New("relay ca_file must be a file name in the link directory")
	}
	return nil
}

// Roots loads only the CA selected in the local settings. The returned bytes
// let a reader notice a replacement even when the file name is unchanged.
func (r RelayRoute) Roots() (*x509.CertPool, []byte, error) {
	ca := r.CAFile
	if ca == "" {
		return nil, nil, nil
	}
	if err := r.checkCAName(); err != nil {
		return nil, nil, err
	}
	data, err := ReadPrivate(ca, MaxSettings)
	if err != nil {
		return nil, nil, fmt.Errorf("relay ca_file: %w", err)
	}
	if data == nil {
		return nil, nil, fmt.Errorf("relay ca_file %s is missing in the link directory", ca)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(data) {
		return nil, nil, ErrMalformedCA
	}
	return roots, data, nil
}
