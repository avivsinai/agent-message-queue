package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

// config is the operator's settings file. Origin, Listen and Root are fixed
// for the life of a running door; the other fields apply without a restart.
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
	if c.Listen == "" {
		return errors.New("listen is required, for example :443")
	}
	for name, path := range map[string]string{"tls_cert": c.TLSCert, "tls_key": c.TLSKey, "root": c.Root, "amq": c.AMQ} {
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
