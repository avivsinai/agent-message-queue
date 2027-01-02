package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

const (
	doctorSchemaVersion = 1
	probeMaxBytes       = 64 << 10
	probeTimeout        = 12 * time.Second
	cmdProbeTimeout     = 15 * time.Second

	checkPass = "pass"
	checkFail = "fail"
	checkWarn = "warn"
	checkSkip = "skip"
)

type doctorOptions struct {
	ConfigPath  string
	Origin      string
	RelayOrigin string
	AsJSON      bool
}

type doctorReport struct {
	SchemaVersion int           `json:"schema_version"`
	OK            bool          `json:"ok"`
	Origin        string        `json:"origin"`
	RelayOrigin   string        `json:"relay_origin,omitempty"`
	Checks        []doctorCheck `json:"checks"`
}

type doctorCheck struct {
	Name     string `json:"name"`
	Status   string `json:"status"`
	Code     string `json:"code,omitempty"`
	Detail   string `json:"detail"`
	NextStep string `json:"next_step,omitempty"`
}

// commandRunner executes a local or remote command without inheriting caller
// secrets or prompting on stdin. Tests inject a deterministic fake runner.
type commandResult struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

type commandRunner interface {
	LookPath(name string) (string, error)
	Run(ctx context.Context, stdin string, name string, args ...string) (commandResult, error)
}

type osCommandRunner struct{}

func (osCommandRunner) LookPath(name string) (string, error) {
	return exec.LookPath(name)
}

func (osCommandRunner) Run(ctx context.Context, stdin string, name string, args ...string) (commandResult, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	res := commandResult{Stdout: stdout.String(), Stderr: stderr.String()}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.Exited() {
		res.ExitCode = exitErr.ExitCode()
		return res, nil
	}
	return res, err
}

func newProbeClient() *http.Client {
	return &http.Client{
		Timeout: probeTimeout,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				MinVersion: tls.VersionTLS12,
			},
			DisableCompression: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func runDoctor(ctx context.Context, opts doctorOptions, stdout, stderr io.Writer) int {
	cfg, err := resolveDoctorTarget(opts)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "amq-door: %v\n", err)
		return exitcode.ExitUsage
	}
	report := runDoctorChecks(ctx, cfg, opts.ConfigPath != "", osCommandRunner{}, newProbeClient())
	if opts.AsJSON {
		writePrettyJSON(stdout, report)
	} else {
		_, _ = io.WriteString(stdout, formatDoctorText(report))
	}
	if !report.OK {
		return exitcode.ExitActionRequired
	}
	return exitcode.ExitSuccess
}

func resolveDoctorTarget(opts doctorOptions) (*edgeConfig, error) {
	hasCfg := opts.ConfigPath != ""
	hasOrigin := opts.Origin != ""
	if hasCfg == hasOrigin {
		return nil, errors.New("doctor requires exactly one of --config or --origin")
	}
	if hasCfg {
		if opts.RelayOrigin != "" {
			return nil, errors.New("doctor --relay applies only with --origin")
		}
		return loadEdgeConfig(opts.ConfigPath)
	}
	if _, err := validateOrigin(opts.Origin); err != nil {
		return nil, fmt.Errorf("origin: %w", err)
	}
	if opts.RelayOrigin != "" {
		if _, err := validateOrigin(opts.RelayOrigin); err != nil {
			return nil, fmt.Errorf("relay: %w", err)
		}
		if opts.RelayOrigin == opts.Origin {
			return nil, errors.New("relay must differ from origin")
		}
	}
	return &edgeConfig{
		SchemaVersion: edgeSchemaVersion,
		Origin:        opts.Origin,
		RelayOrigin:   opts.RelayOrigin,
		Transport:     edgeTransport{Kind: transportLocal},
		Tunnel:        edgeTunnel{Kind: tunnelNone},
	}, nil
}

func runDoctorChecks(ctx context.Context, cfg *edgeConfig, withConfig bool, runner commandRunner, client *http.Client) doctorReport {
	report := doctorReport{
		SchemaVersion: doctorSchemaVersion,
		OK:            true,
		Origin:        cfg.Origin,
		RelayOrigin:   cfg.RelayOrigin,
		Checks:        []doctorCheck{},
	}
	add := func(c doctorCheck) {
		report.Checks = append(report.Checks, c)
		if c.Status == checkFail {
			report.OK = false
		}
	}

	for _, name := range []string{"amq", "amq-door", "amq-link", "amq-bridge"} {
		if check, ok := shadowedTool(name); ok {
			add(check)
		}
	}

	if withConfig {
		for _, tool := range requiredToolsForEdge(cfg) {
			if _, err := runner.LookPath(tool); err != nil {
				add(doctorCheck{
					Name:     "tool:" + tool,
					Status:   checkFail,
					Code:     "missing_tool",
					Detail:   fmt.Sprintf("%s is not installed or not in PATH", tool),
					NextStep: fmt.Sprintf("install %s and ensure it is on PATH", tool),
				})
				continue
			}
			add(doctorCheck{Name: "tool:" + tool, Status: checkPass, Code: "ok", Detail: "found on PATH"})
		}

		add(probeTransport(ctx, cfg, runner))

		if cfg.Tunnel.Kind == tunnelCloudflare {
			certPath := cloudflareCertPath()
			if certExists(certPath) {
				add(doctorCheck{Name: "cloudflare_cert", Status: checkPass, Code: "ok", Detail: "origin certificate present"})
			} else {
				add(doctorCheck{
					Name:     "cloudflare_cert",
					Status:   checkWarn,
					Code:     "auth_required",
					Detail:   "cloudflared origin certificate not found (needed only for tunnel create/route)",
					NextStep: "cloudflared tunnel login",
				})
			}
		}

		if cfg.Transport.Kind == transportLocal {
			add(probeLocalDoorStatus())
			add(probeLocalBridgeStatus(ctx, cfg, runner))
		}
	}

	// Each endpoint may negotiate a different connection, especially a relay
	// behind its own proxy. Only report what this probe actually observed.
	addProbe := func(check doctorCheck, state *tls.ConnectionState) {
		add(check)
		if state == nil && check.Status == checkFail {
			return
		}
		name := check.Name + "_tls"
		if check.Name == "oauth_authorization_server" {
			name = "tls" // Preserve the original discovery check name.
		}
		add(probeTLS(name, state))
	}
	addProbe(probeAuthServerMetadata(ctx, cfg.Origin, client))
	addProbe(probeProtectedResourceMetadata(ctx, cfg.Origin, client))
	addProbe(probeMCPUnauthenticated(ctx, cfg.Origin, client))
	if cfg.RelayOrigin != "" {
		addProbe(probeRelayEndpoint(ctx, cfg.RelayOrigin, client))
	}

	return report
}

// Inspect PATH without running an unselected executable. Repeated entries,
// symlinks and hard links to the same installation are harmless.
func shadowedTool(name string) (doctorCheck, bool) {
	selected, err := exec.LookPath(name)
	if err != nil {
		return doctorCheck{}, false
	}
	first, err := os.Stat(selected)
	if err != nil {
		return doctorCheck{}, false
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if !filepath.IsAbs(dir) {
			continue
		}
		path, err := exec.LookPath(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		if info, err := os.Stat(path); err == nil && !os.SameFile(first, info) {
			return doctorCheck{Name: "path:" + name, Status: checkWarn, Code: "shadowed_tool",
				Detail:   fmt.Sprintf("PATH selects %s before %s", selected, path),
				NextStep: "put the intended installation first on PATH and rerun doctor"}, true
		}
	}
	return doctorCheck{}, false
}

func probeTransport(ctx context.Context, cfg *edgeConfig, runner commandRunner) doctorCheck {
	if cfg.Transport.Kind == transportLocal {
		return doctorCheck{Name: "transport", Status: checkPass, Code: "ok", Detail: "local transport"}
	}
	if tool := transportBinary(cfg.Transport.Kind); tool != "" {
		if _, err := runner.LookPath(tool); err != nil {
			return doctorCheck{
				Name:     "transport",
				Status:   checkSkip,
				Code:     "missing_tool",
				Detail:   fmt.Sprintf("skipped because %s is not installed", tool),
				NextStep: fmt.Sprintf("install %s and ensure it is on PATH", tool),
			}
		}
	}
	pctx, cancel := context.WithTimeout(ctx, cmdProbeTimeout)
	defer cancel()
	bin, args := transportCommand(cfg.Transport, "true")
	res, err := runner.Run(pctx, "", bin, args...)
	if err != nil {
		return doctorCheck{
			Name:     "transport",
			Status:   checkFail,
			Code:     "transport_error",
			Detail:   err.Error(),
			NextStep: interactiveTransportCommand(cfg.Transport),
		}
	}
	if res.ExitCode == 0 {
		return doctorCheck{Name: "transport", Status: checkPass, Code: "ok", Detail: fmt.Sprintf("%s reachable", cfg.Transport.Kind)}
	}
	combined := res.Stderr + "\n" + res.Stdout
	if looksLikeAuthRequired(combined) {
		return doctorCheck{
			Name:     "transport",
			Status:   checkFail,
			Code:     "auth_required",
			Detail:   "remote transport requires interactive authentication or 2FA",
			NextStep: interactiveAuthHint(cfg.Transport, combined),
		}
	}
	return doctorCheck{
		Name:     "transport",
		Status:   checkFail,
		Code:     "transport_error",
		Detail:   firstNonEmptyLine(combined, fmt.Sprintf("exit %d", res.ExitCode)),
		NextStep: interactiveTransportCommand(cfg.Transport),
	}
}

func probeLocalDoorStatus() doctorCheck {
	home, err := amqhome.Dir()
	if err != nil {
		return doctorCheck{Name: "door_status", Status: checkFail, Code: "door_status_error", Detail: err.Error()}
	}
	report, code := evaluateStatus(filepath.Join(home, "door"), time.Now().UTC(), false)
	if code == exitcode.ExitSuccess && report.Healthy {
		return doctorCheck{Name: "door_status", Status: checkPass, Code: "ok", Detail: fmt.Sprintf("healthy (tls=%s pqc=%s)", report.TLSMode, report.PQCStatus)}
	}
	return doctorCheck{
		Name:     "door_status",
		Status:   checkWarn,
		Code:     "door_not_running",
		Detail:   fmt.Sprintf("%s: %s", report.State, report.Reason),
		NextStep: "amq-door up",
	}
}

func probeLocalBridgeStatus(ctx context.Context, cfg *edgeConfig, runner commandRunner) doctorCheck {
	if cfg.Door.Root == "" {
		return doctorCheck{Name: "bridge_status", Status: checkSkip, Detail: "no queue root configured"}
	}
	if _, err := runner.LookPath("amq-bridge"); err != nil {
		return doctorCheck{Name: "bridge_status", Status: checkSkip, Code: "missing_tool", Detail: "amq-bridge not on PATH"}
	}
	pctx, cancel := context.WithTimeout(ctx, cmdProbeTimeout)
	defer cancel()
	res, err := runner.Run(pctx, "", "amq-bridge", "status", "--root", cfg.Door.Root)
	if err != nil || res.ExitCode != 0 {
		detail := firstNonEmptyLine(res.Stderr+"\n"+res.Stdout, "bridge status unavailable")
		if err != nil {
			detail = err.Error()
		}
		return doctorCheck{Name: "bridge_status", Status: checkWarn, Code: "bridge_unavailable", Detail: detail}
	}
	return doctorCheck{Name: "bridge_status", Status: checkPass, Code: "ok", Detail: "bridge status OK"}
}

func probeTLS(name string, state *tls.ConnectionState) doctorCheck {
	check := doctorCheck{Name: name, Status: checkFail, Code: "hybrid_tls_required",
		Detail:   "TLS negotiation unavailable",
		NextStep: "enable TLS 1.3 with X25519MLKEM768 on the public TLS terminator and rerun doctor"}
	if state != nil {
		check.Detail = tlsVersionName(state.Version) + " " + curveName(state.CurveID)
		if state.Version == tls.VersionTLS13 && state.CurveID == tls.X25519MLKEM768 {
			check.Status, check.Code, check.NextStep = checkPass, "ok", ""
		}
	}
	return check
}

func httpGetBounded(ctx context.Context, client *http.Client, rawURL string, headers map[string]string) (int, []byte, *tls.ConnectionState, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, nil, nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, probeMaxBytes+1))
	if err != nil {
		return resp.StatusCode, nil, resp.TLS, err
	}
	if len(body) > probeMaxBytes {
		return resp.StatusCode, nil, resp.TLS, errors.New("response exceeded 64 KiB limit")
	}
	return resp.StatusCode, body, resp.TLS, nil
}

func classifyHTTPError(err error) string {
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "x509:") || strings.Contains(msg, "tls:") || strings.Contains(msg, "certificate") {
		return "tls_error"
	}
	return "network_error"
}

func probeAuthServerMetadata(ctx context.Context, origin string, client *http.Client) (doctorCheck, *tls.ConnectionState) {
	const name = "oauth_authorization_server"
	code, body, state, err := httpGetBounded(ctx, client, origin+"/.well-known/oauth-authorization-server", nil)
	if err != nil {
		return doctorCheck{Name: name, Status: checkFail, Code: classifyHTTPError(err), Detail: err.Error()}, state
	}
	if code != http.StatusOK {
		return doctorCheck{Name: name, Status: checkFail, Code: "http_error", Detail: fmt.Sprintf("expected HTTP 200, got %d", code)}, state
	}
	var meta struct {
		Issuer                string   `json:"issuer"`
		AuthorizationEndpoint string   `json:"authorization_endpoint"`
		TokenEndpoint         string   `json:"token_endpoint"`
		RegistrationEndpoint  string   `json:"registration_endpoint"`
		CodeChallengeMethods  []string `json:"code_challenge_methods_supported"`
	}
	if err := json.Unmarshal(body, &meta); err != nil {
		return doctorCheck{Name: name, Status: checkFail, Code: "invalid_metadata", Detail: fmt.Sprintf("invalid JSON: %v", err)}, state
	}
	if meta.Issuer != origin {
		return doctorCheck{
			Name:     name,
			Status:   checkFail,
			Code:     "issuer_mismatch",
			Detail:   fmt.Sprintf("issuer %q does not match origin %q", meta.Issuer, origin),
			NextStep: "ensure reverse proxy preserves the Host header and door origin matches the public URL",
		}, state
	}
	if meta.AuthorizationEndpoint != origin+"/authorize" || meta.TokenEndpoint != origin+"/token" {
		return doctorCheck{
			Name:   name,
			Status: checkFail,
			Code:   "endpoint_mismatch",
			Detail: "authorization_endpoint or token_endpoint does not match origin",
		}, state
	}
	if !slices.Contains(meta.CodeChallengeMethods, "S256") {
		return doctorCheck{
			Name:   name,
			Status: checkFail,
			Code:   "pkce_missing",
			Detail: "code_challenge_methods_supported must include S256",
		}, state
	}
	regNote := "dynamic registration disabled"
	if meta.RegistrationEndpoint != "" {
		if meta.RegistrationEndpoint != origin+"/register" {
			return doctorCheck{
				Name:   name,
				Status: checkFail,
				Code:   "endpoint_mismatch",
				Detail: "registration_endpoint does not match origin",
			}, state
		}
		regNote = "dynamic registration enabled"
	}
	return doctorCheck{Name: name, Status: checkPass, Code: "ok", Detail: fmt.Sprintf("issuer and PKCE S256 valid (%s)", regNote)}, state
}

func probeProtectedResourceMetadata(ctx context.Context, origin string, client *http.Client) (doctorCheck, *tls.ConnectionState) {
	const name = "oauth_protected_resource"
	code, body, state, err := httpGetBounded(ctx, client, origin+"/.well-known/oauth-protected-resource", nil)
	if err != nil {
		return doctorCheck{Name: name, Status: checkFail, Code: classifyHTTPError(err), Detail: err.Error()}, state
	}
	if code != http.StatusOK {
		return doctorCheck{Name: name, Status: checkFail, Code: "http_error", Detail: fmt.Sprintf("expected HTTP 200, got %d", code)}, state
	}
	var meta struct {
		Resource             string   `json:"resource"`
		AuthorizationServers []string `json:"authorization_servers"`
	}
	if err := json.Unmarshal(body, &meta); err != nil {
		return doctorCheck{Name: name, Status: checkFail, Code: "invalid_metadata", Detail: fmt.Sprintf("invalid JSON: %v", err)}, state
	}
	if meta.Resource != origin+mcpPath || !slices.Equal(meta.AuthorizationServers, []string{origin}) {
		return doctorCheck{
			Name:   name,
			Status: checkFail,
			Code:   "resource_mismatch",
			Detail: fmt.Sprintf("resource=%q authorization_servers=%v do not match %s", meta.Resource, meta.AuthorizationServers, origin),
		}, state
	}
	return doctorCheck{Name: name, Status: checkPass, Code: "ok", Detail: "resource and authorization server valid"}, state
}

func probeMCPUnauthenticated(ctx context.Context, origin string, client *http.Client) (doctorCheck, *tls.ConnectionState) {
	const name = "mcp_unauthenticated"
	code, _, state, err := httpGetBounded(ctx, client, origin+mcpPath, nil)
	if err != nil {
		return doctorCheck{Name: name, Status: checkFail, Code: classifyHTTPError(err), Detail: err.Error()}, state
	}
	if code != http.StatusUnauthorized {
		return doctorCheck{
			Name:     name,
			Status:   checkFail,
			Code:     "mcp_not_401",
			Detail:   fmt.Sprintf("expected HTTP 401 on unauthenticated /mcp, got %d", code),
			NextStep: "verify edge routing sends /mcp directly to amq-door without bypassing bearer auth",
		}, state
	}
	return doctorCheck{Name: name, Status: checkPass, Code: "ok", Detail: "unauthenticated /mcp refused with 401"}, state
}

func probeRelayEndpoint(ctx context.Context, relayOrigin string, client *http.Client) (doctorCheck, *tls.ConnectionState) {
	const name = "relay_endpoint"
	key := make([]byte, 16)
	_, _ = rand.Read(key)
	headers := map[string]string{
		"Connection":            "Upgrade",
		"Upgrade":               "websocket",
		"Sec-WebSocket-Version": "13",
		"Sec-WebSocket-Key":     base64.StdEncoding.EncodeToString(key),
	}
	code, _, state, err := httpGetBounded(ctx, client, relayOrigin+"/", headers)
	if err != nil {
		return doctorCheck{Name: name, Status: checkFail, Code: classifyHTTPError(err), Detail: err.Error()}, state
	}
	switch code {
	case http.StatusSwitchingProtocols:
		return doctorCheck{Name: name, Status: checkPass, Code: "ok", Detail: "TLS and WebSocket upgrade succeeded (101)"}, state
	case http.StatusBadRequest, http.StatusUpgradeRequired:
		return doctorCheck{Name: name, Status: checkPass, Code: "ok", Detail: fmt.Sprintf("TLS and relay origin reachable (HTTP %d)", code)}, state
	default:
		return doctorCheck{
			Name:     name,
			Status:   checkFail,
			Code:     "relay_unreachable",
			Detail:   fmt.Sprintf("unexpected relay response HTTP %d", code),
			NextStep: "verify relay service, origin TLS certificate, and tunnel ingress",
		}, state
	}
}

func formatDoctorText(r doctorReport) string {
	var b strings.Builder
	state := "OK"
	if !r.OK {
		state = "FAIL"
	}
	fmt.Fprintf(&b, "amq-door doctor: %s (%s)\n", state, r.Origin)
	for _, c := range r.Checks {
		line := fmt.Sprintf("  [%s] %s: %s", strings.ToUpper(c.Status), c.Name, c.Detail)
		if c.NextStep != "" {
			line += " -> " + c.NextStep
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}

func cloudflareCertPath() string {
	if custom := os.Getenv("TUNNEL_ORIGIN_CERT"); custom != "" {
		return custom
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".cloudflared", "cert.pem")
}

func certExists(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

func firstNonEmptyLine(text, fallback string) string {
	for _, line := range strings.Split(text, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}
	return fallback
}
