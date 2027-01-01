//go:build darwin || linux

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"
	ma "github.com/multiformats/go-multiaddr"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

// Happy-path contract for `amq-link status`: a running relay with two clients
// reports both real negotiated connections and typed resources; after stop it
// reports "not running" with exit 6; an older process generation file is refused.
func TestRelayStatusHappyPathAndLifecycle(t *testing.T) {
	k1, id1 := transportIdentity(t)
	k2, id2 := transportIdentity(t)
	bindPeers(t, id1, id2)

	limits := defaultRelayLimits()
	server, route := testRelay(t, limits, id1, id2)
	cfgPath := filepath.Join(server.config.dir, "relay.json")
	statusPath := filepath.Join(server.config.dir, relayStatusName)

	_ = atRelay(t, k1, route)
	_ = atRelay(t, k2, route)

	// Verify state file permissions (0600 in 0700 dir).
	info, err := os.Stat(statusPath)
	if err != nil {
		t.Fatalf("stat status file: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("status file mode = %o, want 0600", perm)
	}

	// JSON status with --require-pqc succeeds when both clients negotiated PQ TLS 1.3.
	var out, errBuf bytes.Buffer
	code := run(t.Context(), []string{"status", "--config", cfgPath, "--json", "--require-pqc"}, &out, &errBuf)
	if code != exitcode.ExitSuccess {
		t.Fatalf("status --json --require-pqc exit = %d, want 0 (stdout=%s stderr=%s)", code, out.String(), errBuf.String())
	}
	var report statusReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatalf("unmarshal status JSON: %v", err)
	}
	if !report.Running || report.Health != "healthy" || report.PQC != "verified" {
		t.Fatalf("unexpected report: running=%v health=%q pqc=%q reason=%q", report.Running, report.Health, report.PQC, report.Reason)
	}
	if report.SchemaVersion != statusSchemaVersion || report.Generation != 1 {
		t.Fatalf("schema=%d gen=%d, want 1 and 1", report.SchemaVersion, report.Generation)
	}
	if len(report.Connections) != 2 {
		t.Fatalf("connections = %d, want 2: %+v", len(report.Connections), report.Connections)
	}
	seen := map[string]bool{}
	for _, c := range report.Connections {
		seen[c.Peer] = true
		if c.SecurityProtocol != "/tls/1.0.0" {
			t.Errorf("peer %s security_protocol = %q, want /tls/1.0.0", c.Peer, c.SecurityProtocol)
		}
		if c.TLSVersion == nil || *c.TLSVersion != "TLS 1.3" {
			t.Errorf("peer %s tls_version = %v, want TLS 1.3", c.Peer, c.TLSVersion)
		}
		if c.TLSCurve == nil || !isPQCCurve(*c.TLSCurve) {
			t.Errorf("peer %s tls_curve = %v, want MLKEM curve", c.Peer, c.TLSCurve)
		}
		if c.TransportTLSVersion == nil || *c.TransportTLSVersion != "TLS 1.3" {
			t.Errorf("peer %s transport_tls_version = %v, want TLS 1.3", c.Peer, c.TransportTLSVersion)
		}
		if c.TransportTLSCurve == nil || !isPQCCurve(*c.TransportTLSCurve) {
			t.Errorf("peer %s transport_tls_curve = %v, want MLKEM curve", c.Peer, c.TransportTLSCurve)
		}
		if !c.PQC {
			t.Errorf("peer %s pqc = false, want true", c.Peer)
		}
	}
	if !seen[id1.String()] || !seen[id2.String()] {
		t.Fatalf("expected both peers %s and %s in connections, got %v", id1, id2, seen)
	}
	if report.Resources == nil || report.Resources.Reservations == nil || report.Resources.Circuits == nil || report.Resources.CircuitBytes == nil {
		t.Fatalf("missing typed resources: %+v", report.Resources)
	}
	if *report.Resources.Reservations.Used != 2 || *report.Resources.Reservations.Limit != limits.Reservations || report.Resources.Reservations.Unit != "reservations" {
		t.Fatalf("unexpected reservations resource: %+v", report.Resources.Reservations)
	}
	if *report.Resources.Reservations.Headroom != limits.Reservations-2 {
		t.Fatalf("reservations headroom = %d, want %d", *report.Resources.Reservations.Headroom, limits.Reservations-2)
	}
	if report.Resources.CircuitBytes.Used != nil || report.Resources.CircuitBytes.Headroom != nil || report.Resources.CircuitBytes.Unit != "bytes" {
		t.Fatalf("unmeasured circuit_bytes should leave used/headroom nil: %+v", report.Resources.CircuitBytes)
	}

	// Short text form succeeds and lists both clients.
	out.Reset()
	errBuf.Reset()
	if code := run(t.Context(), []string{"status", "--config", cfgPath}, &out, &errBuf); code != exitcode.ExitSuccess {
		t.Fatalf("status text exit = %d, want 0", code)
	}
	text := out.String()
	if !strings.Contains(text, "healthy") || !strings.Contains(text, id1.String()) || !strings.Contains(text, id2.String()) {
		t.Fatalf("unexpected text output:\n%s", text)
	}

	// Save generation-1 state file before stopping.
	gen1Bytes, err := os.ReadFile(statusPath)
	if err != nil {
		t.Fatalf("read gen1 status: %v", err)
	}

	// Stop the relay: status must say "not running" and exit 6.
	server.close()
	out.Reset()
	errBuf.Reset()
	if code := run(t.Context(), []string{"status", "--config", cfgPath}, &out, &errBuf); code != exitcode.ExitActionRequired {
		t.Fatalf("stopped status exit = %d, want %d (stdout=%s stderr=%s)", code, exitcode.ExitActionRequired, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "not running") {
		t.Fatalf("stopped status text = %q, want 'not running'", out.String())
	}

	// Start a second relay in the same directory (generation 2), then replace
	// relay-status.json with the older generation-1 file: status must refuse it.
	cfg2 := &relayConfig{
		dir: server.config.dir, identity: identityName, cert: "cert.pem", key: "key.pem",
		listen: ma.StringCast("/ip4/127.0.0.1/tcp/0/tls/ws"), members: map[peer.ID]bool{id1: true}, limits: limits,
	}
	server2, err := startRelay(cfg2, newReporter(t.Output()))
	if err != nil {
		t.Fatalf("start second relay: %v", err)
	}
	defer server2.close()
	if err := writeAtomicPrivate(server.config.dir, relayStatusName, gen1Bytes); err != nil {
		t.Fatalf("write stale gen1 status: %v", err)
	}
	out.Reset()
	errBuf.Reset()
	if code := run(t.Context(), []string{"status", "--config", cfgPath, "--json"}, &out, &errBuf); code != exitcode.ExitActionRequired {
		t.Fatalf("older generation status exit = %d, want %d (stdout=%s)", code, exitcode.ExitActionRequired, out.String())
	}
	var staleReport statusReport
	if err := json.Unmarshal(out.Bytes(), &staleReport); err != nil {
		t.Fatalf("unmarshal older gen report: %v", err)
	}
	if staleReport.Health != "unknown" || !strings.Contains(staleReport.Reason, "older process generation") {
		t.Fatalf("unexpected older gen report: %+v", staleReport)
	}
}

// Fail-closed table contract for `amq-link status`: fallback protocols (X25519
// and Noise), no active connections, stale state, malformed state, and missing state.
func TestStatusFailClosedTable(t *testing.T) {
	now := time.Now().UTC()
	tls13 := "TLS 1.3"
	x25519 := "X25519"
	pid := os.Getpid()

	validSnap := func(conns []connObservation, observed time.Time) []byte {
		snap := statusSnapshot{
			SchemaVersion:    statusSchemaVersion,
			Mode:             "relay",
			PeerID:           "12D3KooWTestRelay",
			PID:              pid,
			Generation:       1,
			ConfigGeneration: 1,
			StartedAt:        now.Add(-time.Minute),
			ObservedAt:       observed,
			Ready:            true,
			Connections:      conns,
			Resources: statusResources{
				Circuits:     newResource(int64Ptr(0), int64Ptr(64), "circuits"),
				Reservations: newResource(int64Ptr(int64(len(conns))), int64Ptr(128), "reservations"),
			},
		}
		b, err := json.Marshal(snap)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	cases := []struct {
		name       string
		body       []byte // nil means file absent
		requirePQC bool
		wantCode   int
		wantHealth string
		wantPQC    string
	}{
		{
			name: "x25519 fallback fails require-pqc",
			body: validSnap([]connObservation{{
				Peer:             "12D3KooWPeerA",
				Direction:        "inbound",
				Layer:            "member-to-relay",
				SecurityProtocol: "/tls/1.0.0",
				TLSVersion:       &tls13,
				TLSCurve:         &x25519,
				ObservedAt:       now,
			}}, now),
			requirePQC: true,
			wantCode:   exitcode.ExitActionRequired,
			wantHealth: "unhealthy",
			wantPQC:    "fallback",
		},
		{
			name: "x25519 fallback allowed without require-pqc",
			body: validSnap([]connObservation{{
				Peer:             "12D3KooWPeerA",
				Direction:        "inbound",
				Layer:            "member-to-relay",
				SecurityProtocol: "/tls/1.0.0",
				TLSVersion:       &tls13,
				TLSCurve:         &x25519,
				ObservedAt:       now,
			}}, now),
			requirePQC: false,
			wantCode:   exitcode.ExitSuccess,
			wantHealth: "healthy",
			wantPQC:    "fallback",
		},
		{
			name: "noise fallback fails require-pqc",
			body: validSnap([]connObservation{{
				Peer:             "12D3KooWPeerB",
				Direction:        "inbound",
				Layer:            "member-to-relay",
				SecurityProtocol: "/noise",
				ObservedAt:       now,
			}}, now),
			requirePQC: true,
			wantCode:   exitcode.ExitActionRequired,
			wantHealth: "unhealthy",
			wantPQC:    "fallback",
		},
		{
			name:       "no active connections fails require-pqc",
			body:       validSnap([]connObservation{}, now),
			requirePQC: true,
			wantCode:   exitcode.ExitActionRequired,
			wantHealth: "unknown",
			wantPQC:    "unknown",
		},
		{
			name:       "no active connections healthy without require-pqc",
			body:       validSnap([]connObservation{}, now),
			requirePQC: false,
			wantCode:   exitcode.ExitSuccess,
			wantHealth: "healthy",
			wantPQC:    "unknown",
		},
		{
			name:       "old stale file fails closed",
			body:       validSnap([]connObservation{}, now.Add(-2*statusMaxAge)),
			requirePQC: false,
			wantCode:   exitcode.ExitActionRequired,
			wantHealth: "unknown",
			wantPQC:    "unknown",
		},
		{
			name:       "malformed file fails closed",
			body:       []byte("{not-json"),
			requirePQC: false,
			wantCode:   exitcode.ExitActionRequired,
			wantHealth: "unknown",
			wantPQC:    "unknown",
		},
		{
			name:       "missing file fails closed",
			body:       nil,
			requirePQC: false,
			wantCode:   exitcode.ExitActionRequired,
			wantHealth: "unknown",
			wantPQC:    "unknown",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := socketHome(t)
			cfgPath := filepath.Join(dir, "relay.json")
			if tc.body != nil {
				writeFile(t, filepath.Join(dir, relayStatusName), tc.body)
			}
			args := []string{"status", "--config", cfgPath, "--json"}
			if tc.requirePQC {
				args = append(args, "--require-pqc")
			}
			var out, errBuf bytes.Buffer
			code := run(t.Context(), args, &out, &errBuf)
			if code != tc.wantCode {
				t.Fatalf("exit = %d, want %d (stdout=%s stderr=%s)", code, tc.wantCode, out.String(), errBuf.String())
			}
			var report statusReport
			if err := json.Unmarshal(out.Bytes(), &report); err != nil {
				t.Fatalf("unmarshal report: %v (stdout=%s)", err, out.String())
			}
			if report.Health != tc.wantHealth || report.PQC != tc.wantPQC {
				t.Fatalf("health=%q pqc=%q, want health=%q pqc=%q (reason=%q)",
					report.Health, report.PQC, tc.wantHealth, tc.wantPQC, report.Reason)
			}
		})
	}
}
