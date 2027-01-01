//go:build darwin || linux

package main

import (
	"bytes"
	"encoding/json"
	"errors"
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
// reports both real negotiated connections and typed resources; sibling config
// names do not alias; after stop it reports "not running" with exit 6; an older
// process generation file is refused; unchanged/malformed reloads do not bump
// config_generation.
func TestRelayStatusHappyPathAndLifecycle(t *testing.T) {
	k1, id1 := transportIdentity(t)
	k2, id2 := transportIdentity(t)
	bindPeers(t, id1, id2)

	limits := defaultRelayLimits()
	server, route := testRelay(t, limits, id1, id2)
	cfgPath := filepath.Join(server.config.dir, "relay.json")
	statusName := relayStatusFileName("relay.json")
	statusPath := filepath.Join(server.config.dir, statusName)

	_ = atRelay(t, k1, route)
	_ = atRelay(t, k2, route)
	server.writeStatus()

	// Verify state file permissions (0600 in 0700 dir).
	info, err := os.Stat(statusPath)
	if err != nil {
		t.Fatalf("stat status file: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("status file mode = %o, want 0600", perm)
	}

	// Regression (#3328 review): a different --config basename beside a healthy
	// relay must not report the healthy sibling.
	var out, errBuf bytes.Buffer
	otherCfg := filepath.Join(server.config.dir, "other.json")
	if code := run(t.Context(), []string{"status", "--config", otherCfg, "--json"}, &out, &errBuf); code != exitcode.ExitActionRequired {
		t.Fatalf("sibling config status exit = %d, want %d (stdout=%s)", code, exitcode.ExitActionRequired, out.String())
	}

	// JSON status with --require-pqc succeeds when both clients negotiated PQ TLS 1.3.
	out.Reset()
	errBuf.Reset()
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
	if report.SchemaVersion != statusSchemaVersion || report.Generation != 1 || report.ConfigGeneration != 1 {
		t.Fatalf("schema=%d gen=%d cfgGen=%d, want 1/1/1", report.SchemaVersion, report.Generation, report.ConfigGeneration)
	}
	if len(report.Connections) != 2 || report.ConnectionsTotal != 2 {
		t.Fatalf("connections = %d (total %d), want 2: %+v", len(report.Connections), report.ConnectionsTotal, report.Connections)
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

	// Regression (#3328 review): unchanged reload and retained malformed reload
	// must not advance config_generation; a real config change advances it once.
	if err := server.reload(server.config); err != nil {
		t.Fatalf("unchanged reload: %v", err)
	}
	if got := server.configGen.Load(); got != 1 {
		t.Fatalf("unchanged reload bumped configGen to %d, want 1", got)
	}
	if err := server.reloadWith(server.config, true); err != nil {
		t.Fatalf("retained reload: %v", err)
	}
	if got := server.configGen.Load(); got != 1 {
		t.Fatalf("retained reload bumped configGen to %d, want 1", got)
	}
	changed := *server.config
	changed.members = map[peer.ID]bool{id1: true, id2: true}
	changed.issuers = map[peer.ID]bool{id1: true}
	if err := server.reload(&changed); err != nil {
		t.Fatalf("changed reload: %v", err)
	}
	if got := server.configGen.Load(); got != 2 {
		t.Fatalf("changed reload configGen = %d, want 2", got)
	}

	// Regression (#3328 review): a refused duplicate relay start on the same
	// config and busy port must leave the live relay healthy, at gen 1, and
	// still able to publish fresh observations.
	dupCfg := &relayConfig{
		name: "relay.json", dir: server.config.dir, identity: identityName, cert: "cert.pem", key: "key.pem",
		listen: server.node.swarm.ListenAddresses()[0], members: map[peer.ID]bool{id1: true}, limits: limits,
	}
	if dup, dupErr := startRelay(dupCfg, newReporter(t.Output())); dupErr == nil {
		dup.close()
		t.Fatal("duplicate relay on busy port unexpectedly succeeded")
	}
	beforeObs := *report.ObservedAt
	time.Sleep(5 * time.Millisecond)
	server.writeStatus()
	out.Reset()
	errBuf.Reset()
	if code := run(t.Context(), []string{"status", "--config", cfgPath, "--json", "--require-pqc"}, &out, &errBuf); code != exitcode.ExitSuccess {
		t.Fatalf("status after refused duplicate start exit = %d, want 0 (stdout=%s)", code, out.String())
	}
	var afterDup statusReport
	if err := json.Unmarshal(out.Bytes(), &afterDup); err != nil {
		t.Fatalf("unmarshal after duplicate start: %v", err)
	}
	if !afterDup.Running || afterDup.Health != "healthy" || afterDup.Generation != 1 || afterDup.ObservedAt == nil || !afterDup.ObservedAt.After(beforeObs) {
		t.Fatalf("live relay status degraded after refused duplicate start: %+v (prev observed=%v)", afterDup, beforeObs)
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
	// status file with the older generation-1 file: status must refuse it.
	cfg2 := &relayConfig{
		name: "relay.json", dir: server.config.dir, identity: identityName, cert: "cert.pem", key: "key.pem",
		listen: ma.StringCast("/ip4/127.0.0.1/tcp/0/tls/ws"), members: map[peer.ID]bool{id1: true}, limits: limits,
	}
	server2, err := startRelay(cfg2, newReporter(t.Output()))
	if err != nil {
		t.Fatalf("start second relay: %v", err)
	}
	defer server2.close()
	if err := writeAtomicPrivate(server.config.dir, statusName, gen1Bytes); err != nil {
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
// and Noise), exact curve matching, truncated connection list, missing/future
// generation sidecar, incomplete required fields, no active connections, stale
// state, malformed state, and missing state.
func TestStatusFailClosedTable(t *testing.T) {
	now := time.Now().UTC()
	tls13 := "TLS 1.3"
	x25519 := "X25519"
	pqCurve := "X25519MLKEM768"
	fakePQCurve := "NotRealMLKEMCurve"
	pid := os.Getpid()

	validSnap := func(conns []connObservation, observed time.Time, mutate func(*statusSnapshot)) []byte {
		snap := statusSnapshot{
			Format:           statusFormatMarker,
			SchemaVersion:    statusSchemaVersion,
			Mode:             "relay",
			ConfigName:       "relay.json",
			PeerID:           "12D3KooWTestRelay",
			PID:              pid,
			Generation:       1,
			ConfigGeneration: 1,
			StartedAt:        now.Add(-time.Minute),
			ObservedAt:       observed,
			Ready:            boolPtr(true),
			PQC:              evaluatePQC(conns),
			ConnectionsTotal: intPtr(len(conns)),
			Connections:      conns,
			Resources: &statusResources{
				Circuits:     newResource(int64Ptr(0), int64Ptr(64), "circuits"),
				Reservations: newResource(int64Ptr(int64(len(conns))), int64Ptr(128), "reservations"),
				CircuitBytes: newResource(nil, int64Ptr(4<<30), "bytes"),
			},
		}
		if mutate != nil {
			mutate(&snap)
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
		genBody    string // empty means omit .gen file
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
			}}, now, nil),
			genBody:    genFilePrefix + "1\n",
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
			}}, now, nil),
			genBody:    genFilePrefix + "1\n",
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
			}}, now, nil),
			genBody:    genFilePrefix + "1\n",
			requirePQC: true,
			wantCode:   exitcode.ExitActionRequired,
			wantHealth: "unhealthy",
			wantPQC:    "fallback",
		},
		{
			// Regression (#3328 review): unknown curve containing "MLKEM" must not pass PQC.
			name: "non-allowlisted mlkem substring curve fails require-pqc",
			body: validSnap([]connObservation{{
				Peer:             "12D3KooWPeerC",
				Direction:        "inbound",
				Layer:            "member-to-relay",
				SecurityProtocol: "/tls/1.0.0",
				TLSVersion:       &tls13,
				TLSCurve:         &fakePQCurve,
				ObservedAt:       now,
			}}, now, nil),
			genBody:    genFilePrefix + "1\n",
			requirePQC: true,
			wantCode:   exitcode.ExitActionRequired,
			wantHealth: "unhealthy",
			wantPQC:    "fallback",
		},
		{
			// Regression (#3328 review): truncated connection list fails closed under --require-pqc.
			name: "truncated connection list fails require-pqc",
			body: validSnap([]connObservation{{
				Peer:             "12D3KooWPeerD",
				Direction:        "inbound",
				Layer:            "member-to-relay",
				SecurityProtocol: "/tls/1.0.0",
				TLSVersion:       &tls13,
				TLSCurve:         &pqCurve,
				PQC:              true,
				ObservedAt:       now,
			}}, now, func(s *statusSnapshot) {
				s.ConnectionsTotal = intPtr(300)
				s.ConnectionsTruncated = true
			}),
			genBody:    genFilePrefix + "1\n",
			requirePQC: true,
			wantCode:   exitcode.ExitActionRequired,
			wantHealth: "unknown",
			wantPQC:    "unknown",
		},
		{
			name:       "no active connections fails require-pqc",
			body:       validSnap([]connObservation{}, now, nil),
			genBody:    genFilePrefix + "1\n",
			requirePQC: true,
			wantCode:   exitcode.ExitActionRequired,
			wantHealth: "unknown",
			wantPQC:    "unknown",
		},
		{
			name:       "no active connections healthy without require-pqc",
			body:       validSnap([]connObservation{}, now, nil),
			genBody:    genFilePrefix + "1\n",
			requirePQC: false,
			wantCode:   exitcode.ExitSuccess,
			wantHealth: "healthy",
			wantPQC:    "unknown",
		},
		{
			// Regression (#3328 review): missing generation sidecar fails closed.
			name:       "missing generation sidecar fails closed",
			body:       validSnap([]connObservation{}, now, nil),
			genBody:    "",
			requirePQC: false,
			wantCode:   exitcode.ExitActionRequired,
			wantHealth: "unknown",
			wantPQC:    "unknown",
		},
		{
			// Regression (#3328 review): future generation fails closed.
			name: "future generation fails closed",
			body: validSnap([]connObservation{}, now, func(s *statusSnapshot) {
				s.Generation = 5
			}),
			genBody:    genFilePrefix + "1\n",
			requirePQC: false,
			wantCode:   exitcode.ExitActionRequired,
			wantHealth: "unknown",
			wantPQC:    "unknown",
		},
		{
			// Regression (#3328 review): missing required fields fail closed.
			name: "incomplete snapshot missing resources fails closed",
			body: validSnap([]connObservation{}, now, func(s *statusSnapshot) {
				s.Resources = nil
			}),
			genBody:    genFilePrefix + "1\n",
			requirePQC: false,
			wantCode:   exitcode.ExitActionRequired,
			wantHealth: "unknown",
			wantPQC:    "unknown",
		},
		{
			name:       "old stale file fails closed",
			body:       validSnap([]connObservation{}, now.Add(-2*statusMaxAge), nil),
			genBody:    genFilePrefix + "1\n",
			requirePQC: false,
			wantCode:   exitcode.ExitActionRequired,
			wantHealth: "unknown",
			wantPQC:    "unknown",
		},
		{
			name:       "malformed file fails closed",
			body:       []byte("{not-json"),
			genBody:    genFilePrefix + "1\n",
			requirePQC: false,
			wantCode:   exitcode.ExitActionRequired,
			wantHealth: "unknown",
			wantPQC:    "unknown",
		},
		{
			name:       "missing file fails closed",
			body:       nil,
			genBody:    "",
			requirePQC: false,
			wantCode:   exitcode.ExitActionRequired,
			wantHealth: "unknown",
			wantPQC:    "unknown",
		},
	}

	statusName := relayStatusFileName("relay.json")
	genName := genFileName(statusName)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := socketHome(t)
			cfgPath := filepath.Join(dir, "relay.json")
			if tc.genBody != "" {
				writeFile(t, filepath.Join(dir, genName), []byte(tc.genBody))
			}
			if tc.body != nil {
				writeFile(t, filepath.Join(dir, statusName), tc.body)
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

	// Regression (#3328 review): marshalBoundedStatus always keeps output within maxStatusBytes.
	var huge []connObservation
	for range 400 {
		huge = append(huge, connObservation{
			Peer:             "12D3KooWVeryLongPeerIdentifierForBoundCheck1234567890",
			Direction:        "inbound",
			Layer:            "member-to-relay",
			SecurityProtocol: "/tls/1.0.0",
			TLSVersion:       &tls13,
			TLSCurve:         &pqCurve,
			PQC:              true,
			ObservedAt:       now,
		})
	}
	bounded, err := marshalBoundedStatus(statusSnapshot{
		SchemaVersion:    statusSchemaVersion,
		Mode:             "relay",
		ConfigName:       "relay.json",
		PeerID:           "12D3KooWTestRelay",
		PID:              pid,
		Generation:       1,
		ConfigGeneration: 1,
		StartedAt:        now,
		ObservedAt:       now,
		Ready:            boolPtr(true),
		PQC:              "verified",
		ConnectionsTotal: intPtr(len(huge)),
		Connections:      huge,
		Resources: &statusResources{
			Circuits:     newResource(int64Ptr(0), int64Ptr(64), "circuits"),
			Reservations: newResource(int64Ptr(400), int64Ptr(512), "reservations"),
			CircuitBytes: newResource(nil, int64Ptr(4<<30), "bytes"),
		},
	}, maxStatusBytes)
	if err != nil {
		t.Fatalf("marshalBoundedStatus: %v", err)
	}
	if len(bounded) > maxStatusBytes {
		t.Fatalf("bounded status len = %d, exceeds %d", len(bounded), maxStatusBytes)
	}
}

// Regression (#3328 review): swapping a live relay on a companion with status
// attached must not deadlock when relayLink.use closes the old peer while
// holding its mutex.
func TestMemberStatusRelaySwapDoesNotDeadlock(t *testing.T) {
	key, id := transportIdentity(t)
	dir, _ := bindPeers(t, id)

	_, route1 := testRelay(t, defaultRelayLimits(), id)
	_, route2 := testRelay(t, defaultRelayLimits(), id)

	c := atRelay(t, key, route1)
	c.attachStatus(dir)
	t.Cleanup(func() {
		if w := c.status.Load(); w != nil {
			w.close()
		}
	})

	done := make(chan error, 1)
	go func() {
		done <- c.link.use(route2)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("relayLink.use(route2): %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("relayLink.use deadlocked with status attached")
	}

	var out, errBuf bytes.Buffer
	if code := run(t.Context(), []string{"status", "--json"}, &out, &errBuf); code != exitcode.ExitSuccess {
		t.Fatalf("member status exit = %d, want 0 (stdout=%s stderr=%s)", code, out.String(), errBuf.String())
	}
}

// Regression (#3328 review): an unrelated file or configured certificate at
// <config>.status.json must never be overwritten on startup or deleted on
// close, while the relay still starts and serves normally; a genuine status
// file written by the relay is cleaned up on close.
func TestRelayStatusPreservesUnownedFileAndCleansOwned(t *testing.T) {
	_, id1 := transportIdentity(t)
	statusName := relayStatusFileName("relay.json")

	// Case 1: relay certificate is literally named relay.json.status.json.
	dir1 := socketHome(t)
	if err := createIdentity(filepath.Join(dir1, identityName)); err != nil {
		t.Fatal(err)
	}
	cert, key := certificate(t)
	certPath := filepath.Join(dir1, statusName)
	writeFile(t, certPath, cert)
	writeFile(t, filepath.Join(dir1, "key.pem"), key)
	cfg1 := &relayConfig{
		name: "relay.json", dir: dir1, identity: identityName, cert: statusName, key: "key.pem",
		listen: ma.StringCast("/ip4/127.0.0.1/tcp/0/tls/ws"), members: map[peer.ID]bool{id1: true}, limits: defaultRelayLimits(),
	}
	s1, err := startRelay(cfg1, newReporter(t.Output()))
	if err != nil {
		t.Fatalf("relay with colliding cert name failed to start: %v", err)
	}
	gotDuring, err := os.ReadFile(certPath)
	if err != nil || !bytes.Equal(gotDuring, cert) {
		t.Fatalf("colliding cert was modified during startup: err=%v equal=%v", err, bytes.Equal(gotDuring, cert))
	}
	s1.close()
	gotAfter, err := os.ReadFile(certPath)
	if err != nil || !bytes.Equal(gotAfter, cert) {
		t.Fatalf("colliding cert was deleted or modified on close: err=%v equal=%v", err, bytes.Equal(gotAfter, cert))
	}

	// Case 2: unrelated file sitting at relay.json.status.json (not named in config).
	dir2 := socketHome(t)
	if err := createIdentity(filepath.Join(dir2, identityName)); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir2, "cert.pem"), cert)
	writeFile(t, filepath.Join(dir2, "key.pem"), key)
	unowned := []byte("important operator note\n")
	unownedPath := filepath.Join(dir2, statusName)
	writeFile(t, unownedPath, unowned)
	cfg2 := &relayConfig{
		name: "relay.json", dir: dir2, identity: identityName, cert: "cert.pem", key: "key.pem",
		listen: ma.StringCast("/ip4/127.0.0.1/tcp/0/tls/ws"), members: map[peer.ID]bool{id1: true}, limits: defaultRelayLimits(),
	}
	s2, err := startRelay(cfg2, newReporter(t.Output()))
	if err != nil {
		t.Fatalf("relay with unowned file at status path failed to start: %v", err)
	}
	gotDuring2, err := os.ReadFile(unownedPath)
	if err != nil || !bytes.Equal(gotDuring2, unowned) {
		t.Fatalf("unowned file was modified during startup: err=%v", err)
	}
	s2.close()
	gotAfter2, err := os.ReadFile(unownedPath)
	if err != nil || !bytes.Equal(gotAfter2, unowned) {
		t.Fatalf("unowned file was deleted or modified on close: err=%v", err)
	}

	// Case 3: genuine status file written by the relay IS cleaned up on close.
	s3, _ := testRelay(t, defaultRelayLimits(), id1)
	ownedPath := filepath.Join(s3.config.dir, statusName)
	if _, err := os.Stat(ownedPath); err != nil {
		t.Fatalf("expected owned status file to exist while running: %v", err)
	}
	s3.close()
	if _, err := os.Stat(ownedPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected owned status file to be removed on close, got err=%v", err)
	}
}
