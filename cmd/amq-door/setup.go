package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
)

const (
	setupSchemaVersion = 1
	setupCmdTimeout    = 2 * time.Minute

	setupPlanned        = "planned"
	setupOK             = "ok"
	setupAuthRequired   = "auth_required"
	setupActionRequired = "action_required"
	setupFailed         = "failed"
	setupSkipped        = "skipped"
)

type setupOptions struct {
	ConfigPath string
	DryRun     bool
	Apply      bool
	AsJSON     bool
}

type setupReport struct {
	SchemaVersion int           `json:"schema_version"`
	Mode          string        `json:"mode"`
	Status        string        `json:"status"`
	Code          string        `json:"code,omitempty"`
	NextStep      string        `json:"next_step,omitempty"`
	Stages        []setupStage  `json:"stages"`
	Clients       []clientPlan  `json:"clients,omitempty"`
	Peers         []peerPlan    `json:"peers,omitempty"`
	Doctor        *doctorReport `json:"doctor,omitempty"`
}

type setupStage struct {
	Stage    int      `json:"stage"`
	Name     string   `json:"name"`
	Status   string   `json:"status"`
	Code     string   `json:"code,omitempty"`
	Actions  []string `json:"actions,omitempty"`
	Detail   string   `json:"detail,omitempty"`
	NextStep string   `json:"next_step,omitempty"`
}

// clientPlan summarizes one mailbox onboarding entry. OneTimeCode and
// BearerToken are populated only in memory for stdout when a new login is
// created and are never written to logs or files.
type clientPlan struct {
	Name        string `json:"name"`
	MCPURL      string `json:"mcp_url"`
	LoginMode   string `json:"login_mode"`
	Status      string `json:"status"`
	OneTimeCode string `json:"one_time_code,omitempty"`
	BearerToken string `json:"bearer_token,omitempty"`
	NextStep    string `json:"next_step,omitempty"`
}

type peerPlan struct {
	Host     string   `json:"host"`
	Project  string   `json:"project,omitempty"`
	AllowIn  []string `json:"allow_in,omitempty"`
	Status   string   `json:"status"`
	Commands []string `json:"commands,omitempty"`
	Note     string   `json:"note,omitempty"`
}

type setupDeps struct {
	Runner        commandRunner
	HTTPClient    *http.Client
	CertExists    func() bool
	ReadLocalFile func(path string) ([]byte, error)
}

var (
	uuidRE       = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	accountTagRE = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

func defaultSetupDeps() setupDeps {
	return setupDeps{
		Runner:        osCommandRunner{},
		HTTPClient:    newProbeClient(),
		CertExists:    func() bool { return certExists(cloudflareCertPath()) },
		ReadLocalFile: readLocalCredentialFile,
	}
}

func readLocalCredentialFile(p string) ([]byte, error) {
	info, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s must be a regular file", p)
	}
	return fsq.ReadRegularNoFollowBounded(p, 64<<10)
}

func runSetup(ctx context.Context, opts setupOptions, stdout, stderr io.Writer) int {
	if opts.ConfigPath == "" {
		_, _ = fmt.Fprintln(stderr, "amq-door: setup requires --config <edge.json>")
		return exitcode.ExitUsage
	}
	if opts.DryRun && opts.Apply {
		_, _ = fmt.Fprintln(stderr, "amq-door: choose either --dry-run or --apply, not both")
		return exitcode.ExitUsage
	}
	cfg, err := loadEdgeConfig(opts.ConfigPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "amq-door: %v\n", err)
		return exitcode.ExitUsage
	}
	report, code := executeSetup(ctx, cfg, opts.Apply, defaultSetupDeps())
	if opts.AsJSON {
		writePrettyJSON(stdout, report)
	} else {
		_, _ = io.WriteString(stdout, formatSetupText(report))
	}
	return code
}

func executeSetup(ctx context.Context, cfg *edgeConfig, apply bool, deps setupDeps) (setupReport, int) {
	mode := "dry_run"
	if apply {
		mode = "apply"
	}
	report := setupReport{
		SchemaVersion: setupSchemaVersion,
		Mode:          mode,
		Status:        setupPlanned,
		Stages:        []setupStage{},
	}
	if !apply {
		report.Stages = buildDryRunStages(cfg)
		report.Clients = buildClientPlans(cfg)
		report.Peers = buildPeerPlans(cfg)
		return report, exitcode.ExitSuccess
	}

	// Stage 1: Preflight tools, transport auth, and Cloudflare origin cert.
	s1 := runStagePreflight(ctx, cfg, deps)
	report.Stages = append(report.Stages, s1)
	if s1.Status != setupOK {
		report.Status = s1.Status
		report.Code = s1.Code
		report.NextStep = s1.NextStep
		return report, setupExitCode(report.Status)
	}

	// Stage 2: Idempotent host bootstrap & origin setup.
	s2 := runStageBootstrap(ctx, cfg, deps)
	report.Stages = append(report.Stages, s2)
	if s2.Status != setupOK {
		report.Status = s2.Status
		report.Code = s2.Code
		report.NextStep = s2.NextStep
		return report, setupExitCode(report.Status)
	}

	// Stage 3: Tunnel & DNS convergence.
	s3 := runStageTunnel(ctx, cfg, deps)
	report.Stages = append(report.Stages, s3)
	if s3.Status != setupOK && s3.Status != setupSkipped && s3.Status != setupActionRequired {
		report.Status = s3.Status
		report.Code = s3.Code
		report.NextStep = s3.NextStep
		return report, setupExitCode(report.Status)
	}

	// Stage 4: Client onboarding (idempotent mailbox login creation).
	s4, clients := runStageClients(ctx, cfg, deps)
	report.Stages = append(report.Stages, s4)
	report.Clients = clients
	if s4.Status != setupOK && s4.Status != setupSkipped {
		report.Status = s4.Status
		report.Code = s4.Code
		report.NextStep = s4.NextStep
		return report, setupExitCode(report.Status)
	}

	// Stage 5: Peer pairing orchestration + end-to-end doctor verification.
	s5, peers := runStagePeers(ctx, cfg, deps)
	report.Stages = append(report.Stages, s5)
	report.Peers = peers

	doc := runDoctorChecks(ctx, cfg, true, deps.Runner, deps.HTTPClient)
	report.Doctor = &doc

	switch {
	case !doc.OK:
		report.Status = setupActionRequired
		report.Code = "doctor_failed"
		report.NextStep = "resolve failed checks in doctor report and rerun amq-door doctor"
	case s3.Status == setupActionRequired:
		report.Status = setupActionRequired
		report.Code = s3.Code
		report.NextStep = s3.NextStep
	case s5.Status == setupActionRequired:
		report.Status = setupActionRequired
		report.Code = s5.Code
		report.NextStep = s5.NextStep
	default:
		report.Status = setupOK
	}
	return report, setupExitCode(report.Status)
}

func setupExitCode(status string) int {
	switch status {
	case setupPlanned, setupOK, setupSkipped:
		return exitcode.ExitSuccess
	case setupAuthRequired, setupActionRequired:
		return exitcode.ExitActionRequired
	default:
		return exitcode.ExitError
	}
}

func buildDryRunStages(cfg *edgeConfig) []setupStage {
	s1Actions := []string{"check required local tools: " + strings.Join(requiredToolsForEdge(cfg), ", ")}
	if cfg.Transport.Kind != transportLocal {
		s1Actions = append(s1Actions, "verify non-interactive remote reachability via "+cfg.Transport.Kind)
	}
	if cfg.Tunnel.Kind == tunnelCloudflare {
		s1Actions = append(s1Actions, "verify cloudflared origin certificate exists")
	}

	s2Actions := []string{
		fmt.Sprintf("verify amq, amq-door, amq-link, amq-bridge under %s", cfg.effectiveBinDir()),
		fmt.Sprintf("initialize queue root %s if absent", cfg.Door.Root),
		fmt.Sprintf("write door config.json (0600) for %s listening on %s", cfg.Origin, cfg.Door.Listen),
	}
	if cfg.Relay != nil {
		s2Actions = append(s2Actions,
			fmt.Sprintf("ensure relay identity and loopback TLS cert/CA in %s for %s", cfg.Relay.ConfigDir, cfg.effectiveRelayTLSName()),
			fmt.Sprintf("write relay.json (0600) listening on %s", cfg.Relay.Listen),
		)
	}
	if cfg.Transport.Kind != transportLocal {
		s2Actions = append(s2Actions, "validate and enable hardened systemd units")
	}

	s3Actions := []string{}
	s3Status := setupPlanned
	switch cfg.Tunnel.Kind {
	case tunnelCloudflare:
		s3Actions = append(s3Actions,
			fmt.Sprintf("ensure cloudflared tunnel %q exists", cfg.effectiveTunnelName()),
			fmt.Sprintf("stream tunnel credential over stdin to %s (never logged)", cfg.effectiveTunnelCredPath()),
			fmt.Sprintf("write and validate %s", cfg.effectiveTunnelConfigPath()),
			fmt.Sprintf("route DNS for %s", cfg.originHost()),
		)
		if cfg.RelayOrigin != "" {
			s3Actions = append(s3Actions, fmt.Sprintf("route DNS for %s", cfg.relayHost()))
		}
	case tunnelCaddy:
		s3Actions = append(s3Actions, fmt.Sprintf("emit Caddyfile reverse_proxy %s for %s", cfg.Door.Listen, cfg.originHost()))
	case tunnelTailscale:
		_, port, _ := netipSplit(cfg.Door.Listen)
		s3Actions = append(s3Actions, fmt.Sprintf("emit tailscale serve --bg %s command", port))
	default:
		s3Status = setupSkipped
		s3Actions = append(s3Actions, "no tunnel configured")
	}

	s4Actions := []string{}
	s4Status := setupPlanned
	if len(cfg.Clients) == 0 {
		s4Status = setupSkipped
		s4Actions = append(s4Actions, "no clients declared in manifest")
	} else {
		for _, cl := range cfg.Clients {
			mode := "oauth_code"
			if cl.Token {
				mode = "bearer_token"
			}
			s4Actions = append(s4Actions, fmt.Sprintf("ensure door mailbox %s (%s)", cl.Name, mode))
		}
	}

	s5Actions := []string{}
	if len(cfg.Peers) == 0 {
		s5Actions = append(s5Actions, "no peers declared in manifest")
	} else {
		for _, p := range cfg.Peers {
			s5Actions = append(s5Actions, fmt.Sprintf("print owner-terminal pairing and allow commands for peer %s", p.Host))
		}
	}
	s5Actions = append(s5Actions, "run amq-door doctor verification")

	return []setupStage{
		{Stage: 1, Name: "preflight", Status: setupPlanned, Actions: s1Actions},
		{Stage: 2, Name: "host_bootstrap", Status: setupPlanned, Actions: s2Actions},
		{Stage: 3, Name: "tunnel", Status: s3Status, Actions: s3Actions},
		{Stage: 4, Name: "clients", Status: s4Status, Actions: s4Actions},
		{Stage: 5, Name: "peers", Status: setupPlanned, Actions: s5Actions},
	}
}

func runStagePreflight(ctx context.Context, cfg *edgeConfig, deps setupDeps) setupStage {
	stage := setupStage{Stage: 1, Name: "preflight"}
	for _, tool := range requiredToolsForEdge(cfg) {
		if _, err := deps.Runner.LookPath(tool); err != nil {
			stage.Status = setupFailed
			stage.Code = "missing_tool"
			stage.Detail = fmt.Sprintf("required tool %s not found on PATH", tool)
			stage.NextStep = fmt.Sprintf("install %s and ensure it is on PATH", tool)
			return stage
		}
	}
	if cfg.Transport.Kind != transportLocal {
		tcheck := probeTransport(ctx, cfg, deps.Runner)
		if tcheck.Status != checkPass {
			if tcheck.Code == "auth_required" {
				stage.Status = setupAuthRequired
			} else {
				stage.Status = setupFailed
			}
			stage.Code = tcheck.Code
			stage.Detail = tcheck.Detail
			stage.NextStep = tcheck.NextStep
			return stage
		}
	}
	if cfg.Tunnel.Kind == tunnelCloudflare && !deps.CertExists() {
		stage.Status = setupAuthRequired
		stage.Code = "auth_required"
		stage.Detail = "cloudflared origin certificate not found"
		stage.NextStep = "cloudflared tunnel login"
		return stage
	}
	stage.Status = setupOK
	stage.Code = "ok"
	stage.Detail = "local tools and authentication checks passed"
	return stage
}

func runStageBootstrap(ctx context.Context, cfg *edgeConfig, deps setupDeps) setupStage {
	stage := setupStage{Stage: 2, Name: "host_bootstrap"}
	if cfg.Transport.Kind == transportLocal {
		return runLocalBootstrap(ctx, cfg, deps)
	}
	script, err := buildRemoteBootstrapScript(cfg)
	if err != nil {
		stage.Status = setupFailed
		stage.Code = "config_error"
		stage.Detail = err.Error()
		return stage
	}
	cctx, cancel := context.WithTimeout(ctx, setupCmdTimeout)
	defer cancel()
	bin, args := transportCommand(cfg.Transport, "sudo -n sh -eu")
	res, err := deps.Runner.Run(cctx, script, bin, args...)
	if err != nil {
		stage.Status = setupFailed
		stage.Code = "bootstrap_error"
		stage.Detail = err.Error()
		return stage
	}
	if res.ExitCode != 0 {
		combined := res.Stderr + "\n" + res.Stdout
		if looksLikeAuthRequired(combined) {
			stage.Status = setupAuthRequired
			stage.Code = "auth_required"
			stage.Detail = "remote host requires interactive authentication or sudo password"
			stage.NextStep = interactiveAuthHint(cfg.Transport, combined)
			return stage
		}
		stage.Status = setupFailed
		stage.Code = "bootstrap_error"
		stage.Detail = firstNonEmptyLine(combined, fmt.Sprintf("exit %d", res.ExitCode))
		return stage
	}
	stage.Status = setupOK
	stage.Code = "ok"
	stage.Detail = "host binaries, configs, origins, and units converged"
	return stage
}

func runLocalBootstrap(ctx context.Context, cfg *edgeConfig, deps setupDeps) setupStage {
	stage := setupStage{Stage: 2, Name: "host_bootstrap"}
	st, err := openState()
	if err != nil {
		stage.Status = setupFailed
		stage.Code = "bootstrap_error"
		stage.Detail = err.Error()
		return stage
	}
	if _, err := os.Lstat(cfg.Door.Root); errors.Is(err, os.ErrNotExist) {
		cctx, cancel := context.WithTimeout(ctx, setupCmdTimeout)
		defer cancel()
		res, runErr := deps.Runner.Run(cctx, "", cfg.Door.AMQ, "init", "--root", cfg.Door.Root, "--agents", "operator")
		if runErr != nil || res.ExitCode != 0 {
			stage.Status = setupFailed
			stage.Code = "bootstrap_error"
			stage.Detail = firstNonEmptyLine(res.Stderr, fmt.Sprintf("amq init failed: %v", runErr))
			return stage
		}
	}
	doorCfg := buildDoorConfigJSON(cfg)
	data, err := json.MarshalIndent(doorCfg, "", "  ")
	if err != nil {
		stage.Status = setupFailed
		stage.Code = "bootstrap_error"
		stage.Detail = err.Error()
		return stage
	}
	data = append(data, '\n')
	if _, err := fsq.WriteFileAtomicFollowLinks(st.dir, configName, data, 0o600); err != nil {
		stage.Status = setupFailed
		stage.Code = "bootstrap_error"
		stage.Detail = err.Error()
		return stage
	}
	stage.Status = setupOK
	stage.Code = "ok"
	stage.Detail = fmt.Sprintf("wrote %s (0600)", filepath.Join(st.dir, configName))
	return stage
}

func buildDoorConfigJSON(cfg *edgeConfig) config {
	return config{
		Origin:                     cfg.Origin,
		Listen:                     cfg.Door.Listen,
		TLSCert:                    cfg.Door.TLSCert,
		TLSKey:                     cfg.Door.TLSKey,
		Root:                       cfg.Door.Root,
		AMQ:                        cfg.Door.AMQ,
		Path:                       cfg.effectiveBinDir() + ":/usr/bin:/bin",
		RequestsPerMinute:          cfg.effectiveRequestsPerMinute(),
		OAuthClients:               cfg.Door.OAuthClients,
		DisableDynamicRegistration: cfg.Door.DisableDynamicRegistration,
	}
}

func buildRelayConfigJSON(cfg *edgeConfig, members []string) map[string]any {
	out := map[string]any{
		"version":     1,
		"identity":    "identity.pem",
		"certificate": "cert.pem",
		"key":         "key.pem",
		"listen":      cfg.Relay.Listen,
		"members":     members,
	}
	if len(cfg.Relay.Issuers) > 0 {
		out["pairing_issuers"] = cfg.Relay.Issuers
	}
	return out
}

func buildRemoteBootstrapScript(cfg *edgeConfig) (string, error) {
	binDir := cfg.effectiveBinDir()
	doorUser := cfg.Door.ServiceUser
	if doorUser == "" {
		doorUser = defaultDoorUser
	}
	doorCfgJSON, err := json.MarshalIndent(buildDoorConfigJSON(cfg), "", "  ")
	if err != nil {
		return "", err
	}
	q := hookfile.ShellQuote
	var b strings.Builder
	b.WriteString("set -eu\numask 077\n")
	fmt.Fprintf(&b, "bin_dir=%s\n", q(binDir))
	fmt.Fprintf(&b, "door_user=%s\n", q(doorUser))
	fmt.Fprintf(&b, "door_root=%s\n", q(cfg.Door.Root))
	fmt.Fprintf(&b, "door_home=%s\n", q(path.Dir(cfg.Door.Root)))
	b.WriteString(`for tool in amq amq-door amq-link amq-bridge; do
  if [ ! -x "$bin_dir/$tool" ]; then
    echo "missing pinned binary: $bin_dir/$tool" >&2
    exit 1
  fi
done
if ! id "$door_user" >/dev/null 2>&1; then
  useradd --system --home-dir "$door_home" --create-home --shell /usr/sbin/nologin "$door_user"
fi
install -d -m 0700 -o "$door_user" -g "$door_user" "$door_home" "$door_home/.amq" "$door_home/.amq/door"
if [ ! -e "$door_root" ] && [ ! -L "$door_root" ]; then
  runuser -u "$door_user" -- env -i HOME="$door_home" USER="$door_user" PATH="$bin_dir:/usr/bin:/bin" AMQ_NO_UPDATE_CHECK=1 "$bin_dir/amq" init --root "$door_root" --agents operator
fi
runuser -u "$door_user" -- sh -eu -c '
  umask 077
  dir=$1
  tmp=$(mktemp "$dir/.config.XXXXXXXX")
  trap "rm -f -- \"$tmp\"" EXIT
  cat > "$tmp"
  chmod 0600 "$tmp"
  mv -fT -- "$tmp" "$dir/config.json"
' write "$door_home/.amq/door" <<'AMQ_DOOR_CONFIG_EOF'
`)
	b.Write(doorCfgJSON)
	b.WriteString("\nAMQ_DOOR_CONFIG_EOF\n")

	if cfg.Relay != nil {
		relayUser := cfg.Relay.ServiceUser
		if relayUser == "" {
			relayUser = defaultRelayUser
		}
		members := cfg.Relay.Members
		if members == nil {
			members = []string{}
		}
		relayCfgJSON, err := json.MarshalIndent(buildRelayConfigJSON(cfg, members), "", "  ")
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "relay_user=%s\n", q(relayUser))
		fmt.Fprintf(&b, "relay_dir=%s\n", q(cfg.Relay.ConfigDir))
		fmt.Fprintf(&b, "relay_tls_name=%s\n", q(cfg.effectiveRelayTLSName()))
		fmt.Fprintf(&b, "relay_write_members=%t\n", len(cfg.Relay.Members) > 0)
		b.WriteString(`if ! id "$relay_user" >/dev/null 2>&1; then
  useradd --system --home-dir "$relay_dir" --no-create-home --shell /usr/sbin/nologin "$relay_user"
fi
install -d -m 0700 -o "$relay_user" -g "$relay_user" "$relay_dir"
if [ ! -e "$relay_dir/identity.pem" ] && [ ! -L "$relay_dir/identity.pem" ]; then
  runuser -u "$relay_user" -- "$bin_dir/amq-link" identity --new --file "$relay_dir/identity.pem"
fi
need_cert=false
if [ ! -s "$relay_dir/cert.pem" ] || [ ! -s "$relay_dir/key.pem" ]; then
  need_cert=true
elif ! openssl x509 -checkend 2592000 -noout -in "$relay_dir/cert.pem" >/dev/null 2>&1; then
  need_cert=true
fi
`)
		caOut := ""
		if cfg.Tunnel.Kind == tunnelCloudflare {
			caOut = cfg.effectiveTunnelCAPath()
			fmt.Fprintf(&b, "ca_out=%s\n", q(caOut))
			fmt.Fprintf(&b, "if [ ! -s \"$ca_out\" ]; then need_cert=true; fi\n")
		}
		b.WriteString(`if [ "$need_cert" = true ]; then
  cert_tmp=$(mktemp -d /tmp/amq-relay-cert.XXXXXXXX)
  trap 'rm -rf -- "$cert_tmp"' EXIT
  openssl req -new -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes \
    -days 400 -subj '/CN=AMQ loopback issuer' \
    -addext basicConstraints=critical,CA:TRUE,pathlen:0 \
    -addext keyUsage=critical,keyCertSign,cRLSign \
    -keyout "$cert_tmp/ca.key" -out "$cert_tmp/ca.pem"
  openssl req -new -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes \
    -subj "/CN=$relay_tls_name" -keyout "$cert_tmp/key.pem" -out "$cert_tmp/origin.csr"
  printf '%s\n' basicConstraints=critical,CA:FALSE keyUsage=critical,digitalSignature \
    extendedKeyUsage=serverAuth "subjectAltName=DNS:$relay_tls_name" > "$cert_tmp/ext"
  openssl x509 -req -in "$cert_tmp/origin.csr" -days 365 -CA "$cert_tmp/ca.pem" -CAkey "$cert_tmp/ca.key" \
    -CAcreateserial -extfile "$cert_tmp/ext" -out "$cert_tmp/cert.pem"
  openssl verify -CAfile "$cert_tmp/ca.pem" -purpose sslserver -verify_hostname "$relay_tls_name" "$cert_tmp/cert.pem"
  install -m 0600 -o "$relay_user" -g "$relay_user" "$cert_tmp/key.pem" "$relay_dir/key.pem"
  install -m 0600 -o "$relay_user" -g "$relay_user" "$cert_tmp/cert.pem" "$relay_dir/cert.pem"
`)
		if caOut != "" {
			b.WriteString(`  ca_dir=$(dirname "$ca_out")
  install -d -m 0700 "$ca_dir"
  if id cloudflared >/dev/null 2>&1; then
    chown cloudflared:cloudflared "$ca_dir"
    install -m 0644 -o cloudflared -g cloudflared "$cert_tmp/ca.pem" "$ca_out"
  else
    install -m 0644 "$cert_tmp/ca.pem" "$ca_out"
  fi
`)
		}
		b.WriteString("  rm -rf -- \"$cert_tmp\"\nfi\n")
		b.WriteString(`if [ "$relay_write_members" = true ] || [ ! -e "$relay_dir/relay.json" ]; then
  runuser -u "$relay_user" -- sh -eu -c '
    umask 077
    dir=$1
    tmp=$(mktemp "$dir/.relay.XXXXXXXX")
    trap "rm -f -- \"$tmp\"" EXIT
    cat > "$tmp"
    chmod 0600 "$tmp"
    mv -fT -- "$tmp" "$dir/relay.json"
  ' write "$relay_dir" <<'AMQ_RELAY_CONFIG_EOF'
`)
		b.Write(relayCfgJSON)
		b.WriteString("\nAMQ_RELAY_CONFIG_EOF\nfi\n")
	}

	b.WriteString("if command -v systemctl >/dev/null 2>&1; then\n")
	b.WriteString("cat > /etc/systemd/system/amq-door.service <<'AMQ_DOOR_UNIT_EOF'\n")
	b.WriteString(renderDoorSystemdUnit(cfg))
	b.WriteString("AMQ_DOOR_UNIT_EOF\n")
	units := []string{"/etc/systemd/system/amq-door.service"}
	if cfg.Relay != nil {
		b.WriteString("cat > /etc/systemd/system/amq-relay.service <<'AMQ_RELAY_UNIT_EOF'\n")
		b.WriteString(renderRelaySystemdUnit(cfg))
		b.WriteString("AMQ_RELAY_UNIT_EOF\n")
		units = append(units, "/etc/systemd/system/amq-relay.service")
	}
	fmt.Fprintf(&b, "  systemd-analyze verify %s\n", strings.Join(units, " "))
	b.WriteString("  systemctl daemon-reload\n")
	if cfg.Relay != nil {
		b.WriteString("  systemctl enable --now amq-relay.service amq-door.service\n")
	} else {
		b.WriteString("  systemctl enable --now amq-door.service\n")
	}
	b.WriteString("fi\n")
	return b.String(), nil
}

func renderDoorSystemdUnit(cfg *edgeConfig) string {
	user := cfg.Door.ServiceUser
	if user == "" {
		user = defaultDoorUser
	}
	binDir := cfg.effectiveBinDir()
	home := path.Dir(cfg.Door.Root)
	return fmt.Sprintf(`[Unit]
Description=AMQ Door MCP Server
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=%s
Group=%s
Environment=HOME=%s
Environment=PATH=%s:/usr/bin:/bin
Environment=AMQ_NO_UPDATE_CHECK=1
ExecStart=%s/amq-door up --no-self-upgrade
Restart=on-failure
RestartSec=5
NoNewPrivileges=yes
PrivateTmp=yes
ProtectSystem=strict
ProtectHome=read-only
ReadWritePaths=%s %s/.amq

[Install]
WantedBy=multi-user.target
`, user, user, home, binDir, binDir, cfg.Door.Root, home)
}

func renderRelaySystemdUnit(cfg *edgeConfig) string {
	user := cfg.Relay.ServiceUser
	if user == "" {
		user = defaultRelayUser
	}
	binDir := cfg.effectiveBinDir()
	return fmt.Sprintf(`[Unit]
Description=AMQ Link Relay Server
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=%s
Group=%s
ExecStart=%s/amq-link relay --config %s/relay.json
Restart=on-failure
RestartSec=5
NoNewPrivileges=yes
PrivateTmp=yes
ProtectSystem=strict
ProtectHome=yes
ReadWritePaths=%s

[Install]
WantedBy=multi-user.target
`, user, user, binDir, cfg.Relay.ConfigDir, cfg.Relay.ConfigDir)
}

func runStageTunnel(ctx context.Context, cfg *edgeConfig, deps setupDeps) setupStage {
	stage := setupStage{Stage: 3, Name: "tunnel"}
	switch cfg.Tunnel.Kind {
	case tunnelNone:
		stage.Status = setupSkipped
		stage.Detail = "tunnel=none; manage TLS directly or via your own reverse proxy"
		return stage
	case tunnelCaddy:
		stage.Status = setupActionRequired
		stage.Code = "manual_ingress"
		stage.Detail = fmt.Sprintf("configure Caddy with:\n%s\nreverse_proxy %s", cfg.originHost(), cfg.Door.Listen)
		stage.NextStep = "reload Caddy and verify with amq-door doctor"
		return stage
	case tunnelTailscale:
		_, port, _ := netipSplit(cfg.Door.Listen)
		stage.Status = setupActionRequired
		stage.Code = "manual_ingress"
		stage.Detail = fmt.Sprintf("run tailscale serve --bg %s (tailnet-only)", port)
		stage.NextStep = "confirm tailscale serve/funnel exposure and rerun amq-door doctor"
		return stage
	case tunnelCloudflare:
		return runCloudflareTunnelStage(ctx, cfg, deps)
	default:
		stage.Status = setupFailed
		stage.Code = "config_error"
		stage.Detail = fmt.Sprintf("unsupported tunnel kind %q", cfg.Tunnel.Kind)
		return stage
	}
}

func runCloudflareTunnelStage(ctx context.Context, cfg *edgeConfig, deps setupDeps) setupStage {
	stage := setupStage{Stage: 3, Name: "tunnel"}
	tunnelName := cfg.effectiveTunnelName()
	cctx, cancel := context.WithTimeout(ctx, setupCmdTimeout)
	defer cancel()

	// Find or create the tunnel.
	listRes, err := deps.Runner.Run(cctx, "", "cloudflared", "tunnel", "list", "--output", "json")
	if err != nil || listRes.ExitCode != 0 {
		combined := listRes.Stderr + "\n" + listRes.Stdout
		if looksLikeAuthRequired(combined) {
			stage.Status = setupAuthRequired
			stage.Code = "auth_required"
			stage.Detail = "cloudflared requires interactive login"
			stage.NextStep = "cloudflared tunnel login"
			return stage
		}
		stage.Status = setupFailed
		stage.Code = "tunnel_error"
		stage.Detail = firstNonEmptyLine(combined, fmt.Sprintf("cloudflared tunnel list failed: %v", err))
		return stage
	}
	uuid := findTunnelUUID(listRes.Stdout, tunnelName)
	if uuid == "" {
		createRes, cerr := deps.Runner.Run(cctx, "", "cloudflared", "tunnel", "create", "--output", "json", tunnelName)
		if cerr != nil || createRes.ExitCode != 0 {
			combined := createRes.Stderr + "\n" + createRes.Stdout
			if looksLikeAuthRequired(combined) {
				stage.Status = setupAuthRequired
				stage.Code = "auth_required"
				stage.Detail = "cloudflared requires interactive login"
				stage.NextStep = "cloudflared tunnel login"
				return stage
			}
			stage.Status = setupFailed
			stage.Code = "tunnel_error"
			stage.Detail = firstNonEmptyLine(combined, fmt.Sprintf("cloudflared tunnel create failed: %v", cerr))
			return stage
		}
		uuid = parseCreatedTunnelUUID(createRes.Stdout)
		if uuid == "" {
			stage.Status = setupFailed
			stage.Code = "tunnel_error"
			stage.Detail = "could not parse tunnel UUID from cloudflared tunnel create output"
			return stage
		}
	}

	home, err := os.UserHomeDir()
	if err != nil {
		stage.Status = setupFailed
		stage.Code = "tunnel_error"
		stage.Detail = err.Error()
		return stage
	}
	credBytes, err := deps.ReadLocalFile(filepath.Join(home, ".cloudflared", uuid+".json"))
	if err != nil {
		stage.Status = setupAuthRequired
		stage.Code = "auth_required"
		stage.Detail = fmt.Sprintf("local tunnel credential file for %s is missing or unreadable", uuid)
		stage.NextStep = fmt.Sprintf("ensure ~/.cloudflared/%s.json exists for tunnel %s", uuid, tunnelName)
		return stage
	}
	if err := validateTunnelCredential(credBytes, uuid); err != nil {
		stage.Status = setupFailed
		stage.Code = "tunnel_credential_invalid"
		stage.Detail = err.Error()
		return stage
	}

	configYML := buildCloudflaredConfig(cfg, uuid)
	if cfg.Transport.Kind != transportLocal {
		// Stream tunnel credential strictly over stdin; never place secrets in argv or logs.
		remoteCmd := buildRemoteTunnelCommand(cfg, configYML)
		bin, args := transportCommand(cfg.Transport, remoteCmd)
		res, rerr := deps.Runner.Run(cctx, string(credBytes), bin, args...)
		if rerr != nil || res.ExitCode != 0 {
			combined := res.Stderr + "\n" + res.Stdout
			if looksLikeAuthRequired(combined) {
				stage.Status = setupAuthRequired
				stage.Code = "auth_required"
				stage.Detail = "remote transport requires interactive authentication"
				stage.NextStep = interactiveAuthHint(cfg.Transport, combined)
				return stage
			}
			stage.Status = setupFailed
			stage.Code = "tunnel_error"
			stage.Detail = firstNonEmptyLine(combined, fmt.Sprintf("remote tunnel install failed: %v", rerr))
			return stage
		}
	}

	hosts := []string{cfg.originHost()}
	if cfg.RelayOrigin != "" {
		hosts = append(hosts, cfg.relayHost())
	}
	for _, host := range hosts {
		rres, rerr := deps.Runner.Run(cctx, "", "cloudflared", "tunnel", "route", "dns", uuid, host)
		if rerr != nil || rres.ExitCode != 0 {
			combined := strings.ToLower(rres.Stderr + "\n" + rres.Stdout)
			if strings.Contains(combined, "already exists") {
				continue
			}
			stage.Status = setupFailed
			stage.Code = "dns_route_error"
			stage.Detail = firstNonEmptyLine(rres.Stderr+"\n"+rres.Stdout, fmt.Sprintf("route dns %s failed: %v", host, rerr))
			return stage
		}
	}
	stage.Status = setupOK
	stage.Code = "ok"
	stage.Detail = fmt.Sprintf("tunnel %s (%s) configured and DNS routed for %s", tunnelName, uuid, strings.Join(hosts, ", "))
	return stage
}

func validateTunnelCredential(raw []byte, wantUUID string) error {
	var cred struct {
		AccountTag   string `json:"AccountTag"`
		TunnelSecret string `json:"TunnelSecret"`
		TunnelID     string `json:"TunnelID"`
	}
	if err := json.Unmarshal(raw, &cred); err != nil {
		return errors.New("tunnel credential is not valid JSON")
	}
	if cred.TunnelID != wantUUID || !accountTagRE.MatchString(cred.AccountTag) || len(cred.TunnelSecret) == 0 {
		return errors.New("tunnel credential fields do not match tunnel UUID")
	}
	return nil
}

func findTunnelUUID(rawJSON, name string) string {
	var tunnels []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(rawJSON), &tunnels); err != nil {
		return ""
	}
	for _, t := range tunnels {
		if t.Name == name && uuidRE.MatchString(t.ID) {
			return t.ID
		}
	}
	return ""
}

func parseCreatedTunnelUUID(rawJSON string) string {
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(rawJSON), &created); err != nil {
		return ""
	}
	if uuidRE.MatchString(created.ID) {
		return created.ID
	}
	return ""
}

func buildCloudflaredConfig(cfg *edgeConfig, uuid string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "tunnel: %s\n", uuid)
	fmt.Fprintf(&b, "credentials-file: %s\n", cfg.effectiveTunnelCredPath())
	b.WriteString("metrics: 127.0.0.1:20241\n")
	b.WriteString("ingress:\n")
	fmt.Fprintf(&b, "  - hostname: %s\n", cfg.originHost())
	fmt.Fprintf(&b, "    service: http://%s\n", cfg.Door.Listen)
	if cfg.Relay != nil && cfg.RelayOrigin != "" {
		fmt.Fprintf(&b, "  - hostname: %s\n", cfg.relayHost())
		fmt.Fprintf(&b, "    service: https://%s\n", cfg.Relay.Listen)
		b.WriteString("    originRequest:\n")
		fmt.Fprintf(&b, "      originServerName: %s\n", cfg.effectiveRelayTLSName())
		fmt.Fprintf(&b, "      caPool: %s\n", cfg.effectiveTunnelCAPath())
	}
	b.WriteString("  - service: http_status:404\n")
	return b.String()
}

func buildRemoteTunnelCommand(cfg *edgeConfig, configYML string) string {
	credPath := cfg.effectiveTunnelCredPath()
	cfgPath := cfg.effectiveTunnelConfigPath()
	q := hookfile.ShellQuote
	return fmt.Sprintf(
		"sudo -n sh -eu -c %s tunnel %s %s %s %s",
		q(`umask 077
cred=$1; cfg=$2; yml=$3; bin=$4
tmp_cred=''; tmp_cfg=''
trap 'rm -f -- "${tmp_cred:-}" "${tmp_cfg:-}"' EXIT
dir=$(dirname "$cred")
install -d -m 0700 "$dir"
tmp_cred=$(mktemp "$dir/.cred.XXXXXXXX")
cat > "$tmp_cred"
chmod 0600 "$tmp_cred"
mv -fT -- "$tmp_cred" "$cred"
tmp_cred=''
cdir=$(dirname "$cfg")
install -d -m 0700 "$cdir"
tmp_cfg=$(mktemp "$cdir/.cfg.XXXXXXXX")
printf '%s' "$yml" > "$tmp_cfg"
chmod 0600 "$tmp_cfg"
mv -fT -- "$tmp_cfg" "$cfg"
tmp_cfg=''
cf=$(command -v cloudflared || printf '%s/cloudflared' "$bin")
if id cloudflared >/dev/null 2>&1; then
  chown cloudflared:cloudflared "$dir" "$cdir" "$cred" "$cfg"
  runuser -u cloudflared -- "$cf" tunnel --config "$cfg" ingress validate
else
  "$cf" tunnel --config "$cfg" ingress validate
fi
if command -v systemctl >/dev/null 2>&1; then
  systemctl try-restart cloudflared.service || true
fi`),
		q(credPath),
		q(cfgPath),
		q(configYML),
		q(cfg.effectiveBinDir()),
	)
}

func buildClientPlans(cfg *edgeConfig) []clientPlan {
	plans := make([]clientPlan, 0, len(cfg.Clients))
	for _, cl := range cfg.Clients {
		mode := "oauth_code"
		if cl.Token {
			mode = "bearer_token"
		}
		plans = append(plans, clientPlan{
			Name:      cl.Name,
			MCPURL:    cfg.Origin + mcpPath,
			LoginMode: mode,
			Status:    setupPlanned,
		})
	}
	return plans
}

func runStageClients(ctx context.Context, cfg *edgeConfig, deps setupDeps) (setupStage, []clientPlan) {
	stage := setupStage{Stage: 4, Name: "clients"}
	if len(cfg.Clients) == 0 {
		stage.Status = setupSkipped
		stage.Detail = "no clients declared in manifest"
		return stage, nil
	}
	plans := make([]clientPlan, 0, len(cfg.Clients))
	created := 0
	existing := 0
	for _, cl := range cfg.Clients {
		mode := "oauth_code"
		if cl.Token {
			mode = "bearer_token"
		}
		plan := clientPlan{Name: cl.Name, MCPURL: cfg.Origin + mcpPath, LoginMode: mode}
		addArgs := []string{"add", cl.Name}
		if cl.Token {
			addArgs = append(addArgs, "--token")
		}
		if cl.Webhook != "" {
			addArgs = append(addArgs, "--webhook", cl.Webhook)
		}
		cctx, cancel := context.WithTimeout(ctx, setupCmdTimeout)
		var res commandResult
		var err error
		if cfg.Transport.Kind == transportLocal {
			res, err = deps.Runner.Run(cctx, "", path.Join(cfg.effectiveBinDir(), "amq-door"), addArgs...)
		} else {
			doorUser := cfg.Door.ServiceUser
			if doorUser == "" {
				doorUser = defaultDoorUser
			}
			doorHome := path.Dir(cfg.Door.Root)
			quoted := make([]string, len(addArgs))
			for i, a := range addArgs {
				quoted[i] = hookfile.ShellQuote(a)
			}
			cmd := fmt.Sprintf("sudo -n -H -u %s -- env HOME=%s PATH=%s:/usr/bin:/bin AMQ_NO_UPDATE_CHECK=1 %s %s",
				hookfile.ShellQuote(doorUser),
				hookfile.ShellQuote(doorHome),
				hookfile.ShellQuote(cfg.effectiveBinDir()),
				hookfile.ShellQuote(path.Join(cfg.effectiveBinDir(), "amq-door")),
				strings.Join(quoted, " "),
			)
			bin, args := transportCommand(cfg.Transport, cmd)
			res, err = deps.Runner.Run(cctx, "", bin, args...)
		}
		cancel()
		if err != nil {
			stage.Status = setupFailed
			stage.Code = "client_error"
			stage.Detail = fmt.Sprintf("amq-door add %s: %v", cl.Name, err)
			return stage, plans
		}
		combined := res.Stderr + "\n" + res.Stdout
		if res.ExitCode != 0 {
			if strings.Contains(combined, "has a login") {
				plan.Status = "exists"
				plan.NextStep = fmt.Sprintf("already active; run amq-door remove %s only to rotate or revoke", cl.Name)
				existing++
				plans = append(plans, plan)
				continue
			}
			if looksLikeAuthRequired(combined) {
				stage.Status = setupAuthRequired
				stage.Code = "auth_required"
				stage.Detail = "remote transport requires interactive authentication"
				stage.NextStep = interactiveAuthHint(cfg.Transport, combined)
				return stage, plans
			}
			stage.Status = setupFailed
			stage.Code = "client_error"
			stage.Detail = fmt.Sprintf("amq-door add %s failed: %s", cl.Name, firstNonEmptyLine(res.Stderr, fmt.Sprintf("exit %d", res.ExitCode)))
			return stage, plans
		}
		code, tok := parseAddSecrets(res.Stdout)
		if cl.Token {
			if tok == "" {
				stage.Status = setupFailed
				stage.Code = "client_error"
				stage.Detail = fmt.Sprintf("amq-door add %s returned no bearer token", cl.Name)
				return stage, plans
			}
			plan.BearerToken = tok
			plan.NextStep = "store bearer token in client secret store; shown once"
		} else {
			if code == "" {
				stage.Status = setupFailed
				stage.Code = "client_error"
				stage.Detail = fmt.Sprintf("amq-door add %s returned no login code", cl.Name)
				return stage, plans
			}
			plan.OneTimeCode = code
			plan.NextStep = "enter one-time login code on the OAuth login page within 15 minutes; shown once"
		}
		plan.Status = "created"
		created++
		plans = append(plans, plan)
	}
	stage.Status = setupOK
	stage.Code = "ok"
	stage.Detail = fmt.Sprintf("clients ready (%d created, %d existing)", created, existing)
	return stage, plans
}

func parseAddSecrets(stdout string) (loginCode, bearerToken string) {
	for _, line := range strings.Split(stdout, "\n") {
		if v, ok := strings.CutPrefix(line, "Login code: "); ok {
			loginCode = strings.TrimSpace(v)
		} else if v, ok := strings.CutPrefix(line, "Token: "); ok {
			bearerToken = strings.TrimSpace(v)
		}
	}
	return loginCode, bearerToken
}

func buildPeerPlans(cfg *edgeConfig) []peerPlan {
	plans := make([]peerPlan, 0, len(cfg.Peers))
	for _, p := range cfg.Peers {
		cmds := []string{}
		if cfg.RelayOrigin != "" && p.Project != "" && len(p.AllowIn) > 0 {
			cmds = append(cmds, fmt.Sprintf(
				"amq-bridge link invite --root %s --project %s --allow %s --laptop <agent> --relay wss://%s --tls-name %s --relay-id <relay-id>",
				hookfile.ShellQuote(cfg.Door.Root),
				hookfile.ShellQuote(p.Project),
				hookfile.ShellQuote(strings.Join(p.AllowIn, ",")),
				cfg.relayHost(),
				cfg.effectiveRelayTLSName(),
			))
		} else {
			cmds = append(cmds, "amq-bridge link setup")
		}
		for _, handle := range p.AllowIn {
			cmds = append(cmds, fmt.Sprintf("amq-bridge link allow --root %s --peer %s %s", hookfile.ShellQuote(cfg.Door.Root), p.Host, handle))
		}
		plans = append(plans, peerPlan{
			Host:     p.Host,
			Project:  p.Project,
			AllowIn:  p.AllowIn,
			Status:   setupActionRequired,
			Commands: cmds,
			Note:     "owner-terminal pairing and explicit allow grants required; route hosted assistants only to non-autonomous triage mailboxes",
		})
	}
	return plans
}

func runStagePeers(ctx context.Context, cfg *edgeConfig, deps setupDeps) (setupStage, []peerPlan) {
	stage := setupStage{Stage: 5, Name: "peers"}
	if len(cfg.Peers) == 0 {
		stage.Status = setupOK
		stage.Code = "ok"
		stage.Detail = "no peers declared in manifest"
		return stage, nil
	}
	plans := buildPeerPlans(cfg)
	// Check whether paired hosts already exist (read-only); keep status
	// action_required whenever owner-terminal pairing or allow grants remain.
	if cfg.Transport.Kind == transportLocal {
		cctx, cancel := context.WithTimeout(ctx, cmdProbeTimeout)
		res, err := deps.Runner.Run(cctx, "", "amq-bridge", "status", "--root", cfg.Door.Root)
		cancel()
		if err == nil && res.ExitCode == 0 {
			for i := range plans {
				if strings.Contains(res.Stdout, plans[i].Host) {
					plans[i].Note = "peer appears in bridge status; verify allow_in grants match owner intent"
				}
			}
		}
	}
	stage.Status = setupActionRequired
	stage.Code = "peer_action_required"
	stage.Detail = fmt.Sprintf("%d peer(s) require owner-terminal pairing/allow confirmation", len(plans))
	stage.NextStep = "run the printed amq-bridge link commands in an interactive owner terminal, then rerun amq-door doctor"
	return stage, plans
}

func transportBinary(kind string) string {
	switch kind {
	case transportSSH:
		return "ssh"
	case transportGCloudIAP:
		return "gcloud"
	default:
		return ""
	}
}

func transportCommand(t edgeTransport, remoteCmd string) (string, []string) {
	switch t.Kind {
	case transportSSH:
		target := t.Target
		if t.User != "" {
			target = t.User + "@" + target
		}
		return "ssh", []string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=10", "-o", "StrictHostKeyChecking=yes", target, remoteCmd}
	case transportGCloudIAP:
		target := t.Target
		if t.User != "" {
			target = t.User + "@" + target
		}
		return "gcloud", []string{
			"compute", "ssh", target,
			"--project=" + t.Project,
			"--zone=" + t.Zone,
			"--tunnel-through-iap",
			"--strict-host-key-checking=yes",
			"--quiet",
			"--command=" + remoteCmd,
			"--", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10",
		}
	default:
		return "", nil
	}
}

func interactiveTransportCommand(t edgeTransport) string {
	switch t.Kind {
	case transportSSH:
		target := t.Target
		if t.User != "" {
			target = t.User + "@" + target
		}
		return "ssh " + target
	case transportGCloudIAP:
		target := t.Target
		if t.User != "" {
			target = t.User + "@" + target
		}
		return fmt.Sprintf("gcloud compute ssh %s --project=%s --zone=%s --tunnel-through-iap", target, t.Project, t.Zone)
	default:
		return ""
	}
}

func interactiveAuthHint(t edgeTransport, output string) string {
	lower := strings.ToLower(output)
	if t.Kind == transportGCloudIAP && (strings.Contains(lower, "gcloud auth login") || strings.Contains(lower, "reauthentication")) {
		return "gcloud auth login"
	}
	return interactiveTransportCommand(t)
}

func looksLikeAuthRequired(output string) bool {
	lower := strings.ToLower(output)
	for _, needle := range []string{
		"keyboard-interactive",
		"permission denied",
		"publickey",
		"reauthentication required",
		"gcloud auth login",
		"two-factor",
		"2fa",
		"verification code",
		"security key",
		"a password is required",
		"sudo: a terminal is required",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

func netipSplit(listen string) (host, port string, ok bool) {
	ap, err := netip.ParseAddrPort(listen)
	if err != nil {
		return "", "", false
	}
	return ap.Addr().String(), fmt.Sprintf("%d", ap.Port()), true
}

func formatSetupText(r setupReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "amq-door setup (%s): %s", r.Mode, r.Status)
	if r.Code != "" {
		fmt.Fprintf(&b, " [%s]", r.Code)
	}
	b.WriteString("\n")
	for _, s := range r.Stages {
		fmt.Fprintf(&b, "  stage %d (%s): %s", s.Stage, s.Name, s.Status)
		if s.Detail != "" {
			fmt.Fprintf(&b, " - %s", s.Detail)
		}
		b.WriteString("\n")
		for _, a := range s.Actions {
			fmt.Fprintf(&b, "    - %s\n", a)
		}
		if s.NextStep != "" {
			fmt.Fprintf(&b, "    next: %s\n", s.NextStep)
		}
	}
	for _, cl := range r.Clients {
		fmt.Fprintf(&b, "  client %s (%s, %s): %s\n", cl.Name, cl.LoginMode, cl.Status, cl.MCPURL)
		if cl.OneTimeCode != "" {
			fmt.Fprintf(&b, "    one-time login code: %s\n", cl.OneTimeCode)
		}
		if cl.BearerToken != "" {
			fmt.Fprintf(&b, "    bearer token: %s\n", cl.BearerToken)
		}
		if cl.NextStep != "" {
			fmt.Fprintf(&b, "    next: %s\n", cl.NextStep)
		}
	}
	for _, p := range r.Peers {
		fmt.Fprintf(&b, "  peer %s: %s (%s)\n", p.Host, p.Status, p.Note)
		for _, c := range p.Commands {
			fmt.Fprintf(&b, "    %s\n", c)
		}
	}
	if r.Doctor != nil {
		b.WriteString(formatDoctorText(*r.Doctor))
	}
	if r.NextStep != "" {
		fmt.Fprintf(&b, "next: %s\n", r.NextStep)
	}
	return b.String()
}
