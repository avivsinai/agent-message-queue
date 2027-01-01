package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const (
	edgeSchemaVersion   = 1
	maxEdgeManifestSize = 256 << 10
	defaultDoorListen   = "127.0.0.1:8765"
	defaultRelayListen  = "127.0.0.1:8443"
	defaultBinDir       = "/usr/local/bin"
	defaultRemoteRoot   = "/srv/amq-door/.agent-mail"
	defaultLocalRoot    = "/var/lib/amq-door/.agent-mail"
	defaultRelayDir     = "/etc/amq-relay"
	defaultDoorUser     = "amq-door"
	defaultRelayUser    = "amq-relay"
	defaultTunnelName   = "amq-door"
	defaultTunnelConfig = "/etc/cloudflared/config.yml"
	defaultTunnelCred   = "/etc/cloudflared/tunnel.json"
	defaultTunnelCA     = "/etc/cloudflared/relay-ca.pem"
)

const (
	transportSSH       = "ssh"
	transportGCloudIAP = "gcloud-iap"
	transportLocal     = "local"

	tunnelCloudflare = "cloudflare"
	tunnelCaddy      = "caddy"
	tunnelTailscale  = "tailscale"
	tunnelNone       = "none"
)

// edgeConfig is a declarative, secret-free manifest describing one public
// amq-door edge, optional relay, ingress tunnel, hosted client mailboxes, and
// peer bridge pairings.
type edgeConfig struct {
	SchemaVersion int                `json:"schema_version"`
	Origin        string             `json:"origin"`
	RelayOrigin   string             `json:"relay_origin,omitempty"`
	Transport     edgeTransport      `json:"transport"`
	Tunnel        edgeTunnel         `json:"tunnel"`
	Door          edgeDoorSettings   `json:"door"`
	Relay         *edgeRelaySettings `json:"relay,omitempty"`
	Clients       []edgeClient       `json:"clients,omitempty"`
	Peers         []edgePeer         `json:"peers,omitempty"`
}

type edgeTransport struct {
	Kind    string `json:"kind"`
	Target  string `json:"target,omitempty"`
	User    string `json:"user,omitempty"`
	Project string `json:"project,omitempty"`
	Zone    string `json:"zone,omitempty"`
}

type edgeTunnel struct {
	Kind       string `json:"kind"`
	Name       string `json:"name,omitempty"`
	ConfigPath string `json:"config_path,omitempty"`
	CredPath   string `json:"cred_path,omitempty"`
	CAOutPath  string `json:"ca_out_path,omitempty"`
}

type edgeDoorSettings struct {
	Listen                     string         `json:"listen"`
	Root                       string         `json:"root"`
	AMQ                        string         `json:"amq"`
	BinDir                     string         `json:"bin_dir,omitempty"`
	ServiceUser                string         `json:"service_user,omitempty"`
	ConfigPath                 string         `json:"config_path,omitempty"`
	RequestsPerMinute          int            `json:"requests_per_minute,omitempty"`
	DisableDynamicRegistration bool           `json:"disable_dynamic_registration,omitempty"`
	OAuthClients               []staticClient `json:"oauth_clients,omitempty"`
	TLSCert                    string         `json:"tls_cert,omitempty"`
	TLSKey                     string         `json:"tls_key,omitempty"`
}

type edgeRelaySettings struct {
	Listen      string   `json:"listen"`
	ConfigDir   string   `json:"config_dir"`
	ServiceUser string   `json:"service_user,omitempty"`
	TLSName     string   `json:"tls_name,omitempty"`
	Members     []string `json:"members,omitempty"`
	Issuers     []string `json:"pairing_issuers,omitempty"`
}

type edgeClient struct {
	Name    string `json:"name"`
	Webhook string `json:"webhook,omitempty"`
	Token   bool   `json:"token,omitempty"`
}

type edgePeer struct {
	Host    string   `json:"host"`
	Project string   `json:"project,omitempty"`
	AllowIn []string `json:"allow_in,omitempty"`
}

type initOptions struct {
	Out         string
	Origin      string
	RelayOrigin string
	Transport   string
	Target      string
	User        string
	Project     string
	Zone        string
	Tunnel      string
	TunnelName  string
	Force       bool
}

type initResult struct {
	SchemaVersion int    `json:"schema_version"`
	Path          string `json:"path"`
	Origin        string `json:"origin"`
	RelayOrigin   string `json:"relay_origin,omitempty"`
	Transport     string `json:"transport"`
	Tunnel        string `json:"tunnel"`
}

var (
	unixUserRE    = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	sshTargetRE   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,252}$`)
	sshUserRE     = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,63}$`)
	cloudIDRE     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	dnsLabelRE    = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	labelRE       = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)
	forbiddenKeys = map[string]bool{
		"secret":        true,
		"client_secret": true,
		"tunnel_secret": true,
		"password":      true,
		"passwd":        true,
		"private_key":   true,
		"api_key":       true,
		"access_token":  true,
		"refresh_token": true,
		"bearer_token":  true,
		"auth_token":    true,
		"credential":    true,
		"credentials":   true,
		"authorization": true,
		"cert_pem":      true,
		"key_pem":       true,
		"account_tag":   true,
		"tunnelsecret":  true,
		"accounttag":    true,
	}
)

// validateOrigin enforces an exact lowercase https://HOST[:PORT] origin with
// no path, query, fragment, userinfo, or explicit :443 port.
func validateOrigin(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.Port() == "443" || raw != "https://"+strings.ToLower(u.Host) {
		return nil, errors.New("origin must be https://HOST or https://HOST:PORT in lower case, without a path and without :443")
	}
	if err := validateHostnameOrIP(u.Hostname()); err != nil {
		return nil, err
	}
	return u, nil
}

func validateHostnameOrIP(host string) error {
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Zone() != "" {
			return errors.New("hostname must not include an IPv6 zone")
		}
		return nil
	}
	return validateDNSName(host)
}

func validateDNSName(host string) error {
	if len(host) == 0 || len(host) > 253 || strings.HasSuffix(host, ".") {
		return fmt.Errorf("invalid hostname %q", host)
	}
	for _, label := range strings.Split(host, ".") {
		if !dnsLabelRE.MatchString(label) {
			return fmt.Errorf("invalid hostname %q", host)
		}
	}
	return nil
}

func validateCleanAbsPOSIX(name, value string) error {
	if value == "" || !strings.HasPrefix(value, "/") || path.Clean(value) != value || strings.ContainsAny(value, "\x00\r\n\t ") {
		return fmt.Errorf("%s must be a clean absolute path without whitespace", name)
	}
	return nil
}

// checkNoSecrets walks a raw decoded JSON manifest before strict decoding and
// refuses secret-bearing field names or credential-shaped values without
// echoing the offending value.
func checkNoSecrets(raw []byte) error {
	var root any
	if err := json.Unmarshal(raw, &root); err != nil {
		return err
	}
	return walkNoSecrets("$", root)
}

func walkNoSecrets(loc string, v any) error {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			childLoc := loc + "." + k
			lower := strings.ToLower(k)
			if forbiddenKeys[lower] {
				return fmt.Errorf("secret_in_config: field %s is not allowed in the edge manifest; keep secrets out of config files", childLoc)
			}
			if lower == "token" {
				if _, ok := val.(bool); !ok {
					return fmt.Errorf("secret_in_config: field %s must be a boolean, not a secret value", childLoc)
				}
			}
			if err := walkNoSecrets(childLoc, val); err != nil {
				return err
			}
		}
	case []any:
		for i, item := range x {
			if err := walkNoSecrets(fmt.Sprintf("%s[%d]", loc, i), item); err != nil {
				return err
			}
		}
	case string:
		upper := strings.ToUpper(x)
		if (strings.Contains(upper, "-----BEGIN ") && strings.Contains(upper, "PRIVATE KEY-----")) ||
			strings.HasPrefix(strings.TrimSpace(strings.ToLower(x)), "bearer ") {
			return fmt.Errorf("secret_in_config: field %s appears to contain a secret credential", loc)
		}
	}
	return nil
}

func loadEdgeConfig(filePath string) (*edgeConfig, error) {
	info, err := os.Lstat(filePath)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s must be a regular file", filePath)
	}
	data, err := fsq.ReadRegularNoFollowBounded(filePath, maxEdgeManifestSize)
	if err != nil {
		return nil, err
	}
	return parseEdgeConfig(data)
}

func parseEdgeConfig(data []byte) (*edgeConfig, error) {
	if err := checkNoSecrets(data); err != nil {
		return nil, err
	}
	var cfg edgeConfig
	if err := decodeStrict(data, &cfg); err != nil {
		return nil, err
	}
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func (c *edgeConfig) validate() error {
	if c.SchemaVersion != edgeSchemaVersion {
		return fmt.Errorf("schema_version must be %d", edgeSchemaVersion)
	}
	if _, err := validateOrigin(c.Origin); err != nil {
		return fmt.Errorf("origin: %w", err)
	}
	var relayHost string
	if c.RelayOrigin != "" {
		ru, err := validateOrigin(c.RelayOrigin)
		if err != nil {
			return fmt.Errorf("relay_origin: %w", err)
		}
		if c.RelayOrigin == c.Origin {
			return errors.New("relay_origin must differ from origin")
		}
		relayHost = ru.Hostname()
	}
	if err := c.validateTransport(); err != nil {
		return err
	}
	if err := c.validateTunnel(); err != nil {
		return err
	}
	if err := c.validateDoor(); err != nil {
		return err
	}
	if err := c.validateRelay(relayHost); err != nil {
		return err
	}
	if err := c.validateClients(); err != nil {
		return err
	}
	return c.validatePeers()
}

func (c *edgeConfig) validateTransport() error {
	t := c.Transport
	switch t.Kind {
	case transportLocal:
		if t.Target != "" || t.User != "" || t.Project != "" || t.Zone != "" {
			return errors.New("transport.target, user, project, and zone must be empty for transport=local")
		}
	case transportSSH:
		if !sshTargetRE.MatchString(t.Target) {
			return errors.New("transport.target must be a valid host name or IP for transport=ssh")
		}
		if t.User != "" && !sshUserRE.MatchString(t.User) {
			return errors.New("transport.user contains invalid characters")
		}
		if t.Project != "" || t.Zone != "" {
			return errors.New("transport.project and zone apply only to transport=gcloud-iap")
		}
	case transportGCloudIAP:
		if !cloudIDRE.MatchString(t.Target) {
			return errors.New("transport.target must be a valid instance name for transport=gcloud-iap")
		}
		if !cloudIDRE.MatchString(t.Project) {
			return errors.New("transport.project is required and must be a valid project ID for transport=gcloud-iap")
		}
		if !cloudIDRE.MatchString(t.Zone) {
			return errors.New("transport.zone is required and must be a valid zone for transport=gcloud-iap")
		}
		if t.User != "" && !sshUserRE.MatchString(t.User) {
			return errors.New("transport.user contains invalid characters")
		}
	default:
		return fmt.Errorf("transport.kind must be ssh, gcloud-iap, or local (got %q)", t.Kind)
	}
	return nil
}

func (c *edgeConfig) validateTunnel() error {
	t := c.Tunnel
	switch t.Kind {
	case tunnelCloudflare:
		if t.Name != "" && !labelRE.MatchString(t.Name) {
			return errors.New("tunnel.name must be 1..63 lowercase [a-z0-9._-] starting with [a-z0-9]")
		}
	case tunnelCaddy, tunnelTailscale, tunnelNone:
	default:
		return fmt.Errorf("tunnel.kind must be cloudflare, caddy, tailscale, or none (got %q)", t.Kind)
	}
	for name, p := range map[string]string{
		"tunnel.config_path": t.ConfigPath,
		"tunnel.cred_path":   t.CredPath,
		"tunnel.ca_out_path": t.CAOutPath,
	} {
		if p != "" {
			if err := validateCleanAbsPOSIX(name, p); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *edgeConfig) validateDoor() error {
	d := c.Door
	if d.TLSCert != "" && d.TLSKey == "" {
		return errors.New("door.tls_cert is set, so door.tls_key is required")
	}
	if d.TLSCert == "" && d.TLSKey != "" {
		return errors.New("door.tls_key is set, so door.tls_cert is required")
	}
	if d.TLSCert != "" {
		if d.Listen == "" {
			return errors.New("door.listen is required when TLS is terminated by the door")
		}
		if err := validateCleanAbsPOSIX("door.tls_cert", d.TLSCert); err != nil {
			return err
		}
		if err := validateCleanAbsPOSIX("door.tls_key", d.TLSKey); err != nil {
			return err
		}
	} else {
		if ap, err := netip.ParseAddrPort(d.Listen); err != nil || !ap.Addr().IsLoopback() || ap.Port() == 0 {
			return errors.New("without door.tls_cert and door.tls_key, door.listen must be a loopback address:port such as 127.0.0.1:8765")
		}
	}
	if err := validateCleanAbsPOSIX("door.root", d.Root); err != nil {
		return err
	}
	if err := validateCleanAbsPOSIX("door.amq", d.AMQ); err != nil {
		return err
	}
	if d.BinDir != "" {
		if err := validateCleanAbsPOSIX("door.bin_dir", d.BinDir); err != nil {
			return err
		}
	}
	if d.ConfigPath != "" {
		if err := validateCleanAbsPOSIX("door.config_path", d.ConfigPath); err != nil {
			return err
		}
	}
	if d.ServiceUser != "" && !unixUserRE.MatchString(d.ServiceUser) {
		return errors.New("door.service_user must be a valid POSIX user name")
	}
	if d.RequestsPerMinute < 0 {
		return errors.New("door.requests_per_minute must be non-negative")
	}
	return validateStaticClients(d.OAuthClients)
}

func (c *edgeConfig) validateRelay(relayHost string) error {
	if c.RelayOrigin == "" {
		if c.Relay != nil {
			return errors.New("relay settings require relay_origin")
		}
		return nil
	}
	if c.Relay == nil {
		return errors.New("relay settings are required when relay_origin is set")
	}
	r := c.Relay
	ap, err := netip.ParseAddrPort(r.Listen)
	if err != nil || ap.Port() == 0 {
		return errors.New("relay.listen must be a valid IP address:port")
	}
	if c.Tunnel.Kind != tunnelNone && !ap.Addr().IsLoopback() {
		return errors.New("relay.listen must be a loopback address:port when behind a tunnel or proxy")
	}
	if err := validateCleanAbsPOSIX("relay.config_dir", r.ConfigDir); err != nil {
		return err
	}
	if r.ServiceUser != "" && !unixUserRE.MatchString(r.ServiceUser) {
		return errors.New("relay.service_user must be a valid POSIX user name")
	}
	if r.TLSName != "" {
		if err := validateDNSName(r.TLSName); err != nil {
			return fmt.Errorf("relay.tls_name: %w", err)
		}
		if r.TLSName != relayHost {
			return fmt.Errorf("relay.tls_name %q must match relay_origin host %q", r.TLSName, relayHost)
		}
	}
	seen := map[string]bool{}
	for i, id := range r.Members {
		if err := linkipc.CheckTransportID(id); err != nil {
			return fmt.Errorf("relay.members[%d]: %w", i, err)
		}
		if seen[id] {
			return fmt.Errorf("relay.members[%d]: duplicate transport ID %q", i, id)
		}
		seen[id] = true
	}
	seenIssuers := map[string]bool{}
	for i, id := range r.Issuers {
		if !seen[id] || seenIssuers[id] {
			return fmt.Errorf("relay.pairing_issuers[%d]: must name distinct listed members", i)
		}
		seenIssuers[id] = true
	}
	return nil
}

func (c *edgeConfig) validateClients() error {
	seen := map[string]bool{}
	for i, cl := range c.Clients {
		if err := validateName(cl.Name); err != nil {
			return fmt.Errorf("clients[%d].name: %w", i, err)
		}
		if seen[cl.Name] {
			return fmt.Errorf("clients[%d].name: duplicate client %q", i, cl.Name)
		}
		seen[cl.Name] = true
		if cl.Webhook != "" {
			if err := validateWebhook(cl.Webhook); err != nil {
				return fmt.Errorf("clients[%d].webhook: %w", i, err)
			}
		}
	}
	return nil
}

func (c *edgeConfig) validatePeers() error {
	seen := map[string]bool{}
	for i, p := range c.Peers {
		if _, err := xferv3.ParseHost(p.Host); err != nil {
			return fmt.Errorf("peers[%d].host: %w", i, err)
		}
		if seen[p.Host] {
			return fmt.Errorf("peers[%d].host: duplicate peer %q", i, p.Host)
		}
		seen[p.Host] = true
		if p.Project != "" && !labelRE.MatchString(p.Project) {
			return fmt.Errorf("peers[%d].project: must be 1..63 lowercase [a-z0-9._-] starting with [a-z0-9]", i)
		}
		seenHandles := map[string]bool{}
		for j, h := range p.AllowIn {
			if err := validateName(h); err != nil {
				return fmt.Errorf("peers[%d].allow_in[%d]: %w", i, j, err)
			}
			if _, err := xferv3.ParseHandle(h); err != nil {
				return fmt.Errorf("peers[%d].allow_in[%d]: %w", i, j, err)
			}
			if seenHandles[h] {
				return fmt.Errorf("peers[%d].allow_in[%d]: duplicate handle %q", i, j, h)
			}
			seenHandles[h] = true
		}
	}
	return nil
}

func (c *edgeConfig) originHost() string {
	u, err := url.Parse(c.Origin)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

func (c *edgeConfig) relayHost() string {
	if c.RelayOrigin == "" {
		return ""
	}
	u, err := url.Parse(c.RelayOrigin)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

func (c *edgeConfig) effectiveBinDir() string {
	if c.Door.BinDir != "" {
		return c.Door.BinDir
	}
	return defaultBinDir
}

func (c *edgeConfig) effectiveRequestsPerMinute() int {
	if c.Door.RequestsPerMinute > 0 {
		return c.Door.RequestsPerMinute
	}
	return defaultPerMinute
}

func (c *edgeConfig) effectiveTunnelName() string {
	if c.Tunnel.Name != "" {
		return c.Tunnel.Name
	}
	return defaultTunnelName
}

func (c *edgeConfig) effectiveTunnelConfigPath() string {
	if c.Tunnel.ConfigPath != "" {
		return c.Tunnel.ConfigPath
	}
	return defaultTunnelConfig
}

func (c *edgeConfig) effectiveTunnelCredPath() string {
	if c.Tunnel.CredPath != "" {
		return c.Tunnel.CredPath
	}
	return defaultTunnelCred
}

func (c *edgeConfig) effectiveTunnelCAPath() string {
	if c.Tunnel.CAOutPath != "" {
		return c.Tunnel.CAOutPath
	}
	return defaultTunnelCA
}

func (c *edgeConfig) effectiveRelayTLSName() string {
	if c.Relay != nil && c.Relay.TLSName != "" {
		return c.Relay.TLSName
	}
	return c.relayHost()
}

func buildEdgeConfig(opts initOptions) (*edgeConfig, error) {
	if opts.Out == "" {
		return nil, errors.New("init requires --out <file>")
	}
	if opts.Origin == "" {
		return nil, errors.New("init requires --origin https://host")
	}
	transport := opts.Transport
	if transport == "" {
		if opts.Target != "" {
			transport = transportSSH
		} else {
			transport = transportLocal
		}
	}
	tunnelKind := opts.Tunnel
	if tunnelKind == "" {
		tunnelKind = tunnelNone
	}
	root := defaultRemoteRoot
	serviceUser := defaultDoorUser
	if transport == transportLocal {
		root = defaultLocalRoot
		serviceUser = ""
	}
	cfg := &edgeConfig{
		SchemaVersion: edgeSchemaVersion,
		Origin:        opts.Origin,
		RelayOrigin:   opts.RelayOrigin,
		Transport: edgeTransport{
			Kind:    transport,
			Target:  opts.Target,
			User:    opts.User,
			Project: opts.Project,
			Zone:    opts.Zone,
		},
		Tunnel: edgeTunnel{
			Kind: tunnelKind,
		},
		Door: edgeDoorSettings{
			Listen:            defaultDoorListen,
			Root:              root,
			AMQ:               path.Join(defaultBinDir, "amq"),
			BinDir:            defaultBinDir,
			ServiceUser:       serviceUser,
			RequestsPerMinute: defaultPerMinute,
		},
	}
	if tunnelKind == tunnelCloudflare {
		name := opts.TunnelName
		if name == "" {
			name = defaultTunnelName
		}
		cfg.Tunnel.Name = name
		cfg.Tunnel.ConfigPath = defaultTunnelConfig
		cfg.Tunnel.CredPath = defaultTunnelCred
		if opts.RelayOrigin != "" {
			cfg.Tunnel.CAOutPath = defaultTunnelCA
		}
	}
	if opts.RelayOrigin != "" {
		ru, err := validateOrigin(opts.RelayOrigin)
		if err != nil {
			return nil, fmt.Errorf("relay: %w", err)
		}
		relayUser := defaultRelayUser
		if transport == transportLocal {
			relayUser = ""
		}
		cfg.Relay = &edgeRelaySettings{
			Listen:      defaultRelayListen,
			ConfigDir:   defaultRelayDir,
			ServiceUser: relayUser,
			TLSName:     ru.Hostname(),
			Members:     []string{},
		}
	}
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func runInit(opts initOptions, asJSON bool, stdout, stderr io.Writer) int {
	cfg, err := buildEdgeConfig(opts)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "amq-door: %v\n", err)
		return exitcode.ExitUsage
	}
	outPath := opts.Out
	info, statErr := os.Lstat(outPath)
	switch {
	case statErr == nil && !opts.Force:
		_, _ = fmt.Fprintf(stderr, "amq-door: %s already exists (pass --force to overwrite)\n", outPath)
		return exitcode.ExitActionRequired
	case statErr == nil && !info.Mode().IsRegular():
		_, _ = fmt.Fprintf(stderr, "amq-door: %s is not a regular file\n", outPath)
		return exitcode.ExitUsage
	case statErr != nil && !errors.Is(statErr, os.ErrNotExist):
		_, _ = fmt.Fprintf(stderr, "amq-door: %v\n", statErr)
		return exitcode.ExitError
	}
	dir := filepath.Dir(outPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		_, _ = fmt.Fprintf(stderr, "amq-door: %v\n", err)
		return exitcode.ExitError
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "amq-door: %v\n", err)
		return exitcode.ExitError
	}
	data = append(data, '\n')
	if _, err := fsq.WriteFileAtomicFollowLinks(dir, filepath.Base(outPath), data, 0o600); err != nil {
		_, _ = fmt.Fprintf(stderr, "amq-door: %v\n", err)
		return exitcode.ExitError
	}
	res := initResult{
		SchemaVersion: edgeSchemaVersion,
		Path:          outPath,
		Origin:        cfg.Origin,
		RelayOrigin:   cfg.RelayOrigin,
		Transport:     cfg.Transport.Kind,
		Tunnel:        cfg.Tunnel.Kind,
	}
	if asJSON {
		writePrettyJSON(stdout, res)
	} else {
		_, _ = fmt.Fprintf(stdout, "wrote %s (origin=%s transport=%s tunnel=%s)\n", res.Path, res.Origin, res.Transport, res.Tunnel)
	}
	return exitcode.ExitSuccess
}

func writePrettyJSON(w io.Writer, v any) {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func requiredToolsForEdge(cfg *edgeConfig) []string {
	tools := []string{"amq", "amq-bridge", "amq-link"}
	if cfg.Tunnel.Kind == tunnelCloudflare && !slices.Contains(tools, "cloudflared") {
		tools = append(tools, "cloudflared")
	}
	switch cfg.Transport.Kind {
	case transportSSH:
		tools = append(tools, "ssh")
	case transportGCloudIAP:
		tools = append(tools, "gcloud")
	}
	return tools
}
