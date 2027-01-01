package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/ownedfile"
)

const (
	configName          = "config.json"
	mcpPath             = "/mcp"
	defaultPath         = "/usr/local/bin:/usr/bin:/bin"
	defaultPerMinute    = 120
	maxPrivateFileBytes = 1 << 20
)

// config is the operator's settings file. Origin, Listen, Root and the answer
// of endsTLS are fixed for the life of a running door; the rest applies without
// a restart.
type config struct {
	Origin                     string         `json:"origin"`
	Listen                     string         `json:"listen"`
	TLSCert                    string         `json:"tls_cert"`
	TLSKey                     string         `json:"tls_key"`
	Root                       string         `json:"root"`
	AMQ                        string         `json:"amq"`
	Path                       string         `json:"path"`
	RequestsPerMinute          int            `json:"requests_per_minute"`
	OAuthClients               []staticClient `json:"oauth_clients,omitempty"`
	DisableDynamicRegistration bool           `json:"disable_dynamic_registration,omitempty"`
}

// staticClient is an operator-configured OAuth 2.1 client for directories that
// issue fixed credentials instead of using dynamic client registration. Only
// the SHA-256 hex digest of the secret is stored; plaintext secrets are refused.
type staticClient struct {
	ClientID     string   `json:"client_id"`
	SecretHash   string   `json:"client_secret_sha256,omitempty"`
	AuthMethod   string   `json:"token_endpoint_auth_method,omitempty"`
	RedirectURIs []string `json:"redirect_uris"`
}

func (sc staticClient) effectiveAuthMethod() string {
	if sc.AuthMethod != "" {
		return sc.AuthMethod
	}
	if sc.SecretHash != "" {
		return "client_secret_basic"
	}
	return "none"
}

func validSHA256Hex(s string) bool {
	if len(s) != 64 || s != strings.ToLower(s) {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func (c *config) resource() string { return c.Origin + mcpPath }

func (c *config) host() string { return strings.TrimPrefix(c.Origin, "https://") }

// endsTLS reports whether the door ends TLS itself. If not, a proxy on this
// computer does, and Listen is a loopback address.
func (c *config) endsTLS() bool { return c.TLSCert != "" }

func loadConfig(dir string) (*config, error) {
	path := filepath.Join(dir, configName)
	data, err := readOwned(path)
	if err != nil {
		return nil, fmt.Errorf("read the door settings: %w", err)
	}
	c := &config{Path: defaultPath, RequestsPerMinute: defaultPerMinute}
	if err := decodeStrict(data, c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

func (c *config) validate() error {
	origin, err := url.Parse(c.Origin)
	if err != nil || origin.Scheme != "https" || origin.Host == "" || origin.Port() == "443" || c.Origin != "https://"+strings.ToLower(origin.Host) {
		return errors.New("origin must be https://HOST or https://HOST:PORT in lower case, without a path and without :443")
	}
	paths := map[string]string{"root": c.Root, "amq": c.AMQ}
	switch {
	case c.TLSCert != "" && c.TLSKey == "":
		return errors.New("tls_cert is set, so tls_key is required")
	case c.TLSCert == "" && c.TLSKey != "":
		return errors.New("tls_key is set, so tls_cert is required")
	case c.endsTLS():
		if c.Listen == "" {
			return errors.New("listen is required, for example :443")
		}
		paths["tls_cert"], paths["tls_key"] = c.TLSCert, c.TLSKey
	default:
		if listen, err := netip.ParseAddrPort(c.Listen); err != nil || !listen.Addr().IsLoopback() {
			return errors.New("without tls_cert and tls_key, listen must be a loopback address such as 127.0.0.1:8765, for a proxy on this computer that ends TLS")
		}
	}
	for name, path := range paths {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return fmt.Errorf("%s must be a clean absolute path", name)
		}
	}
	for _, dir := range filepath.SplitList(c.Path) {
		if !filepath.IsAbs(dir) {
			return errors.New("path must list absolute directories only")
		}
	}
	if c.RequestsPerMinute < 1 {
		return errors.New("requests_per_minute must be at least 1")
	}
	if err := validateStaticClients(c.OAuthClients); err != nil {
		return err
	}
	root, err := os.Stat(c.Root)
	if err != nil {
		return err
	}
	if !root.IsDir() {
		return errors.New("root is not a directory")
	}
	if err := ownedfile.ValidatePathOwnership("root", c.Root, root); err != nil {
		return err
	}
	program, err := os.Stat(c.AMQ)
	if err != nil {
		return err
	}
	if !program.Mode().IsRegular() || program.Mode().Perm()&0o111 == 0 {
		return errors.New("amq is not a program")
	}
	return nil
}

func validateStaticClients(clients []staticClient) error {
	seenClients := map[string]bool{}
	for i, sc := range clients {
		if sc.ClientID == "" || len(sc.ClientID) > 200 || strings.ContainsAny(sc.ClientID, " \t\r\n\x00:") {
			return fmt.Errorf("oauth_clients[%d]: client_id must be 1..200 non-whitespace characters without ':'", i)
		}
		if seenClients[sc.ClientID] {
			return fmt.Errorf("oauth_clients[%d]: duplicate client_id %q", i, sc.ClientID)
		}
		seenClients[sc.ClientID] = true
		if len(sc.RedirectURIs) == 0 || len(sc.RedirectURIs) > maxRedirects || !allValid(sc.RedirectURIs) {
			return fmt.Errorf("oauth_clients[%d]: give 1 to %d valid redirect_uris", i, maxRedirects)
		}
		method := sc.effectiveAuthMethod()
		switch method {
		case "none":
			if sc.SecretHash != "" {
				return fmt.Errorf("oauth_clients[%d]: client_secret_sha256 must be empty when token_endpoint_auth_method is none", i)
			}
		case "client_secret_basic", "client_secret_post":
			if !validSHA256Hex(sc.SecretHash) {
				return fmt.Errorf("oauth_clients[%d]: client_secret_sha256 must be a 64-character lowercase hex SHA-256 digest", i)
			}
		default:
			return fmt.Errorf("oauth_clients[%d]: unsupported token_endpoint_auth_method %q", i, sc.AuthMethod)
		}
	}
	return nil
}

func readOwned(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if err := ownedfile.ValidatePathOwnership("file", path, info); err != nil {
		return nil, err
	}
	return fsq.ReadRegularNoFollowBounded(path, maxPrivateFileBytes)
}

func decodeStrict(data []byte, into any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return err
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return errors.New("text after the JSON value")
	}
	return nil
}
