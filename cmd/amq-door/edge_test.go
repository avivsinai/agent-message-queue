package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

type fakeCall struct {
	stdin string
	name  string
	args  []string
}

type fakeRunner struct {
	missing map[string]bool
	calls   []fakeCall
	handle  func(call fakeCall) (commandResult, error)
}

func (f *fakeRunner) LookPath(name string) (string, error) {
	if f.missing[name] {
		return "", errors.New("not found")
	}
	return "/usr/local/bin/" + name, nil
}

func (f *fakeRunner) Run(_ context.Context, stdin, name string, args ...string) (commandResult, error) {
	call := fakeCall{stdin: stdin, name: name, args: slices.Clone(args)}
	f.calls = append(f.calls, call)
	if f.handle != nil {
		return f.handle(call)
	}
	return commandResult{ExitCode: 0}, nil
}

func newFakeDoorServer(t *testing.T, opts struct {
	issuerOverride string
	mcpStatus      int
	omitS256       bool
	relayStatus    int
}) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := srv.URL
		issuer := origin
		if opts.issuerOverride != "" {
			issuer = opts.issuerOverride
		}
		switch r.URL.Path {
		case "/.well-known/oauth-authorization-server":
			methods := []string{"S256"}
			if opts.omitS256 {
				methods = []string{"plain"}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                           issuer,
				"authorization_endpoint":           origin + "/authorize",
				"token_endpoint":                   origin + "/token",
				"registration_endpoint":            origin + "/register",
				"code_challenge_methods_supported": methods,
			})
		case "/.well-known/oauth-protected-resource":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"resource":              origin + "/mcp",
				"authorization_servers": []string{origin},
			})
		case "/mcp":
			status := opts.mcpStatus
			if status == 0 {
				status = http.StatusUnauthorized
			}
			w.WriteHeader(status)
		case "/":
			status := opts.relayStatus
			if status == 0 {
				status = http.StatusBadRequest
			}
			w.WriteHeader(status)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestInitGeneratesValidManifestAndGuardsOverwrite(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "edge.json")
	var stdout, stderr bytes.Buffer

	code := execute(t.Context(), []string{
		"init", "--out", out,
		"--origin", "https://door.example.com",
		"--relay", "https://relay.example.com",
		"--transport", "gcloud-iap",
		"--target", "edge-vm",
		"--project", "demo-project",
		"--zone", "us-central1-a",
		"--tunnel", "cloudflare",
		"--tunnel-name", "demo-tunnel",
		"--json",
	}, &stdout, &stderr)
	if code != exitcode.ExitSuccess {
		t.Fatalf("init exit=%d stderr=%s", code, stderr.String())
	}

	cfg, err := loadEdgeConfig(out)
	if err != nil {
		t.Fatalf("loadEdgeConfig: %v", err)
	}
	if cfg.Origin != "https://door.example.com" || cfg.RelayOrigin != "https://relay.example.com" {
		t.Fatalf("unexpected origins: %+v", cfg)
	}
	if cfg.Transport.Kind != transportGCloudIAP || cfg.Tunnel.Kind != tunnelCloudflare || cfg.Relay == nil {
		t.Fatalf("unexpected config shape: %+v", cfg)
	}
	if cfg.Door.Listen != defaultDoorListen || cfg.Relay.Listen != defaultRelayListen {
		t.Fatalf("expected loopback defaults, got door=%s relay=%s", cfg.Door.Listen, cfg.Relay.Listen)
	}
	info, err := os.Stat(out)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("manifest permissions = %v (err=%v), want 0600", info.Mode().Perm(), err)
	}

	// Refuse overwrite without --force.
	stdout.Reset()
	stderr.Reset()
	code = execute(t.Context(), []string{
		"init", "--out", out, "--origin", "https://door.example.com",
	}, &stdout, &stderr)
	if code != exitcode.ExitActionRequired {
		t.Fatalf("overwrite without --force exit=%d, want %d", code, exitcode.ExitActionRequired)
	}
}

func TestEdgeConfigValidationRejectsBadInputsAndSecrets(t *testing.T) {
	base := func(mutate func(m map[string]any)) []byte {
		m := map[string]any{
			"schema_version": 1,
			"origin":         "https://door.example.com",
			"transport":      map[string]any{"kind": "ssh", "target": "edge.example.com"},
			"tunnel":         map[string]any{"kind": "cloudflare", "name": "edge"},
			"door": map[string]any{
				"listen": "127.0.0.1:8765",
				"root":   "/srv/amq-door/.agent-mail",
				"amq":    "/usr/local/bin/amq",
			},
		}
		mutate(m)
		data, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}

	secretVal := "super-secret-value-never-echo"
	cases := []struct {
		name      string
		raw       []byte
		wantErr   string
		forbidStr string
	}{
		{
			name:    "origin with path",
			raw:     base(func(m map[string]any) { m["origin"] = "https://door.example.com/mcp" }),
			wantErr: "origin",
		},
		{
			name:    "origin with explicit 443",
			raw:     base(func(m map[string]any) { m["origin"] = "https://door.example.com:443" }),
			wantErr: "origin",
		},
		{
			name:    "reserved client handle",
			raw:     base(func(m map[string]any) { m["clients"] = []map[string]any{{"name": "user"}} }),
			wantErr: "reserved",
		},
		{
			name:    "invalid peer host",
			raw:     base(func(m map[string]any) { m["peers"] = []map[string]any{{"host": "-bad"}} }),
			wantErr: "peers[0].host",
		},
		{
			name:    "non-loopback door without tls",
			raw:     base(func(m map[string]any) { m["door"].(map[string]any)["listen"] = "0.0.0.0:8765" }),
			wantErr: "loopback",
		},
		{
			name:      "secret field rejected without echo",
			raw:       base(func(m map[string]any) { m["client_secret"] = secretVal }),
			wantErr:   "secret_in_config",
			forbidStr: secretVal,
		},
		{
			name: "string token field rejected without echo",
			raw: base(func(m map[string]any) {
				m["clients"] = []map[string]any{{"name": "bot", "token": secretVal}}
			}),
			wantErr:   "secret_in_config",
			forbidStr: secretVal,
		},
		{
			name: "pem private key value rejected",
			raw: base(func(m map[string]any) {
				m["door"].(map[string]any)["config_path"] = "-----BEGIN " + "PRIVATE KEY-----\nfixture"
			}),
			wantErr: "secret_in_config",
		},
		{
			name: "gcloud-iap missing project and zone",
			raw: base(func(m map[string]any) {
				m["transport"] = map[string]any{"kind": "gcloud-iap", "target": "edge-vm"}
			}),
			wantErr: "project",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseEdgeConfig(tc.raw)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.wantErr)
			}
			if tc.forbidStr != "" && strings.Contains(err.Error(), tc.forbidStr) {
				t.Fatalf("error leaked secret value: %q", err.Error())
			}
		})
	}
}

func TestDoctorProbesPassAndFailClosed(t *testing.T) {
	good := newFakeDoorServer(t, struct {
		issuerOverride string
		mcpStatus      int
		omitS256       bool
		relayStatus    int
	}{})
	cfg := &edgeConfig{
		SchemaVersion: edgeSchemaVersion,
		Origin:        good.URL,
		RelayOrigin:   good.URL,
		Transport:     edgeTransport{Kind: transportSSH, Target: "edge.example.com"},
		Tunnel:        edgeTunnel{Kind: tunnelCloudflare, Name: "demo"},
		Door:          edgeDoorSettings{Listen: defaultDoorListen, Root: defaultRemoteRoot, AMQ: "/usr/local/bin/amq"},
		Relay:         &edgeRelaySettings{Listen: defaultRelayListen, ConfigDir: defaultRelayDir},
	}
	t.Setenv("TUNNEL_ORIGIN_CERT", filepath.Join(t.TempDir(), "missing-cert.pem"))

	report := runDoctorChecks(t.Context(), cfg, true, &fakeRunner{}, good.Client())
	if !report.OK {
		t.Fatalf("expected doctor OK, got %+v", report.Checks)
	}

	badIssuer := newFakeDoorServer(t, struct {
		issuerOverride string
		mcpStatus      int
		omitS256       bool
		relayStatus    int
	}{issuerOverride: "https://wrong.example.com"})
	r1 := runDoctorChecks(t.Context(), &edgeConfig{Origin: badIssuer.URL}, false, &fakeRunner{}, badIssuer.Client())
	if r1.OK || !hasCheckCode(r1.Checks, "issuer_mismatch") {
		t.Fatalf("expected issuer_mismatch failure, got %+v", r1)
	}

	openMCP := newFakeDoorServer(t, struct {
		issuerOverride string
		mcpStatus      int
		omitS256       bool
		relayStatus    int
	}{mcpStatus: http.StatusOK})
	r2 := runDoctorChecks(t.Context(), &edgeConfig{Origin: openMCP.URL}, false, &fakeRunner{}, openMCP.Client())
	if r2.OK || !hasCheckCode(r2.Checks, "mcp_not_401") {
		t.Fatalf("expected mcp_not_401 failure, got %+v", r2)
	}

	missingCF := runDoctorChecks(t.Context(), cfg, true, &fakeRunner{missing: map[string]bool{"cloudflared": true}}, good.Client())
	if missingCF.OK || !hasCheckCode(missingCF.Checks, "missing_tool") {
		t.Fatalf("expected missing_tool failure, got %+v", missingCF)
	}
}

func TestSetupDryRunNeverMutatesAndRejectsBothFlags(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "edge.json")
	cfg := &edgeConfig{
		SchemaVersion: edgeSchemaVersion,
		Origin:        "https://door.example.com",
		Transport:     edgeTransport{Kind: transportSSH, Target: "edge.example.com"},
		Tunnel:        edgeTunnel{Kind: tunnelCloudflare, Name: "demo"},
		Door:          edgeDoorSettings{Listen: defaultDoorListen, Root: defaultRemoteRoot, AMQ: "/usr/local/bin/amq"},
		Clients:       []edgeClient{{Name: "assistant"}},
	}
	runner := &fakeRunner{}
	report, code := executeSetup(t.Context(), cfg, false, setupDeps{
		Runner:     runner,
		HTTPClient: newProbeClient(),
		CertExists: func() bool { return false },
	})
	if code != exitcode.ExitSuccess || report.Mode != "dry_run" || report.Status != setupPlanned {
		t.Fatalf("dry-run code=%d report=%+v", code, report)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("dry-run invoked commands: %+v", runner.calls)
	}

	var stdout, stderr bytes.Buffer
	exitCode := execute(t.Context(), []string{"setup", "--config", cfgPath, "--dry-run", "--apply"}, &stdout, &stderr)
	if exitCode != exitcode.ExitUsage {
		t.Fatalf("both flags exit=%d, want %d", exitCode, exitcode.ExitUsage)
	}
}

func TestSetupAuthRequiredFailsClosed(t *testing.T) {
	sshCfg := &edgeConfig{
		SchemaVersion: edgeSchemaVersion,
		Origin:        "https://door.example.com",
		Transport:     edgeTransport{Kind: transportSSH, Target: "edge.example.com", User: "ops"},
		Tunnel:        edgeTunnel{Kind: tunnelCloudflare, Name: "demo"},
		Door:          edgeDoorSettings{Listen: defaultDoorListen, Root: defaultRemoteRoot, AMQ: "/usr/local/bin/amq"},
	}
	runner := &fakeRunner{
		handle: func(c fakeCall) (commandResult, error) {
			return commandResult{Stderr: "Permission denied (publickey,keyboard-interactive).", ExitCode: 255}, nil
		},
	}
	report, code := executeSetup(t.Context(), sshCfg, true, setupDeps{
		Runner:     runner,
		HTTPClient: newProbeClient(),
		CertExists: func() bool { return true },
	})
	if code != exitcode.ExitActionRequired || report.Status != setupAuthRequired || report.Code != "auth_required" {
		t.Fatalf("expected auth_required exit 6, got code=%d report=%+v", code, report)
	}
	if report.NextStep != "ssh ops@edge.example.com" {
		t.Fatalf("unexpected next_step %q", report.NextStep)
	}

	// Passing SSH transport but missing cloudflared cert.pem also returns auth_required.
	report2, code2 := executeSetup(t.Context(), sshCfg, true, setupDeps{
		Runner:     &fakeRunner{},
		HTTPClient: newProbeClient(),
		CertExists: func() bool { return false },
	})
	if code2 != exitcode.ExitActionRequired || report2.Status != setupAuthRequired || report2.NextStep != "cloudflared tunnel login" {
		t.Fatalf("expected cloudflared auth_required, got code=%d report=%+v", code2, report2)
	}
}

func TestSetupApplyStreamsTunnelSecretAndHandlesClientsAndPeers(t *testing.T) {
	srv := newFakeDoorServer(t, struct {
		issuerOverride string
		mcpStatus      int
		omitS256       bool
		relayStatus    int
	}{})
	const tunnelUUID = "11111111-2222-3333-4444-555555555555"
	fixtureCred := base64.StdEncoding.EncodeToString([]byte("unit-test-fixture-" + strings.Repeat("0", 16)))
	credJSON := `{"AccountTag":"0123456789abcdef0123456789abcdef","TunnelSecret":"` + fixtureCred + `","TunnelID":"` + tunnelUUID + `"}`

	cfg := &edgeConfig{
		SchemaVersion: edgeSchemaVersion,
		Origin:        srv.URL,
		RelayOrigin:   srv.URL,
		Transport:     edgeTransport{Kind: transportSSH, Target: "edge.example.com"},
		Tunnel:        edgeTunnel{Kind: tunnelCloudflare, Name: "demo-edge"},
		Door:          edgeDoorSettings{Listen: defaultDoorListen, Root: defaultRemoteRoot, AMQ: "/usr/local/bin/amq"},
		Relay:         &edgeRelaySettings{Listen: defaultRelayListen, ConfigDir: defaultRelayDir},
		Clients:       []edgeClient{{Name: "fresh-bot"}, {Name: "existing-bot"}},
		Peers:         []edgePeer{{Host: "workstation", Project: "demo", AllowIn: []string{"fresh-bot"}}},
	}

	var sawSecretInArgv bool
	var sawSecretOnStdin bool
	runner := &fakeRunner{
		handle: func(c fakeCall) (commandResult, error) {
			for _, a := range c.args {
				if strings.Contains(a, fixtureCred) {
					sawSecretInArgv = true
				}
			}
			if strings.Contains(c.stdin, fixtureCred) {
				sawSecretOnStdin = true
			}
			joined := strings.Join(c.args, " ")
			switch {
			case c.name == "cloudflared" && joined == "tunnel list --output json":
				return commandResult{Stdout: `[{"id":"` + tunnelUUID + `","name":"demo-edge"}]`}, nil
			case c.name == "cloudflared" && strings.HasPrefix(joined, "tunnel route dns "):
				return commandResult{Stderr: "already exists", ExitCode: 1}, nil
			case strings.Contains(joined, "amq-door") && strings.Contains(joined, "add") && strings.Contains(joined, "fresh-bot"):
				return commandResult{Stdout: "Mailbox: fresh-bot\nAddress: " + srv.URL + "/mcp\nLogin code: fresh-bot.abcde-fghij-klmno-pqrst\n"}, nil
			case strings.Contains(joined, "amq-door") && strings.Contains(joined, "add") && strings.Contains(joined, "existing-bot"):
				return commandResult{Stderr: "amq-door: existing-bot has a login; run amq-door remove existing-bot first\n", ExitCode: 1}, nil
			default:
				return commandResult{ExitCode: 0}, nil
			}
		},
	}

	report, code := executeSetup(t.Context(), cfg, true, setupDeps{
		Runner:        runner,
		HTTPClient:    srv.Client(),
		CertExists:    func() bool { return true },
		ReadLocalFile: func(string) ([]byte, error) { return []byte(credJSON), nil },
	})
	if sawSecretInArgv {
		t.Fatal("tunnel secret appeared in command argv")
	}
	if !sawSecretOnStdin {
		t.Fatal("expected tunnel credential streamed over stdin")
	}
	if code != exitcode.ExitActionRequired || report.Code != "peer_action_required" {
		t.Fatalf("expected peer_action_required exit 6, got code=%d report=%+v", code, report)
	}
	if report.Doctor == nil || !report.Doctor.OK {
		t.Fatalf("expected green doctor report, got %+v", report.Doctor)
	}
	if len(report.Clients) != 2 || report.Clients[0].Status != "created" || report.Clients[0].OneTimeCode == "" || report.Clients[1].Status != "exists" {
		t.Fatalf("unexpected client plans: %+v", report.Clients)
	}
	serialized, _ := json.Marshal(report)
	if strings.Contains(string(serialized), fixtureCred) {
		t.Fatal("tunnel secret leaked into setup report JSON")
	}
}

func hasCheckCode(checks []doctorCheck, code string) bool {
	for _, c := range checks {
		if c.Code == code {
			return true
		}
	}
	return false
}

func TestDoctorRequiresHybridTLSOnEachPublicEndpoint(t *testing.T) {
	server := newFakeDoorServer(t, struct {
		issuerOverride string
		mcpStatus      int
		omitS256       bool
		relayStatus    int
	}{})
	cfg := &edgeConfig{Origin: server.URL, RelayOrigin: server.URL}
	for _, group := range []tls.CurveID{tls.X25519MLKEM768, tls.X25519} {
		client := server.Client()
		tr := client.Transport.(*http.Transport).Clone()
		tr.TLSClientConfig.CurvePreferences = []tls.CurveID{group}
		t.Cleanup(tr.CloseIdleConnections)
		r := runDoctorChecks(t.Context(), cfg, false, &fakeRunner{}, &http.Client{Transport: tr})
		want := checkPass
		if group == tls.X25519 {
			want = checkFail
		}
		if r.OK != (want == checkPass) {
			t.Fatalf("group %s: %+v", group, r)
		}
		for _, name := range []string{"tls", "oauth_protected_resource_tls", "mcp_unauthenticated_tls", "relay_endpoint_tls"} {
			if !slices.ContainsFunc(r.Checks, func(c doctorCheck) bool {
				return c.Name == name && c.Status == want && strings.HasSuffix(c.Detail, " "+group.String())
			}) {
				t.Fatalf("missing %s for %s: %+v", name, group, r.Checks)
			}
		}
	}
	for _, state := range []*tls.ConnectionState{nil, {Version: tls.VersionTLS13}, {Version: tls.VersionTLS12, CurveID: tls.X25519MLKEM768}} {
		if c := probeTLS("tls", state); c.Status != checkFail || c.NextStep == "" {
			t.Fatalf("unexpected TLS result: %+v", c)
		}
	}
}

func TestDoctorWarnsOnlyForDistinctExecutables(t *testing.T) {
	first, alias, second := t.TempDir(), t.TempDir(), t.TempDir()
	const name = "amq-link"
	a, b := filepath.Join(first, name), filepath.Join(second, name)
	if err := os.WriteFile(a, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(a, filepath.Join(alias, name)); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", strings.Join([]string{first, first, alias, second}, string(os.PathListSeparator)))
	if c, ok := shadowedTool(name); ok {
		t.Fatalf("same executable: %+v", c)
	}
	if err := os.WriteFile(b, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	if c, ok := shadowedTool(name); !ok || c.Status != checkWarn || !strings.Contains(c.Detail, a+" before "+b) {
		t.Fatalf("missing warning: %+v", c)
	}
}
