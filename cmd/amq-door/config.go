package main

import (
	"bytes"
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
	Origin            string `json:"origin"`
	Listen            string `json:"listen"`
	TLSCert           string `json:"tls_cert"`
	TLSKey            string `json:"tls_key"`
	Root              string `json:"root"`
	AMQ               string `json:"amq"`
	Path              string `json:"path"`
	RequestsPerMinute int    `json:"requests_per_minute"`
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
