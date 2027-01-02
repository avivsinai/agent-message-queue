package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// startLoopbackDoor starts an in-process amq-door HTTP(S) listener with a real
// .up lock, doorMetrics, ConnState observer, and private status.json state file
// under <home>/.amq/door.
func startLoopbackDoor(t *testing.T, directTLS bool) (homeDir string, st *state, addr string, certPool *tls.Config, d *door, stop func()) {
	t.Helper()
	homeDir = t.TempDir()
	amqDir := filepath.Join(homeDir, ".amq")
	doorDir := filepath.Join(amqDir, "door")
	for _, dir := range []string{amqDir, doorDir, filepath.Join(doorDir, "seats"), filepath.Join(doorDir, "locks"), filepath.Join(doorDir, "results")} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	st = &state{dir: doorDir}
	generation := newGeneration()
	release, ok, err := acquireUpLock(filepath.Join(st.dir, "locks", upLockName), generation)
	if err != nil || !ok {
		t.Fatalf("acquireUpLock: ok=%v err=%v", ok, err)
	}

	cfg := &config{
		Origin:            "https://127.0.0.1",
		Root:              t.TempDir(),
		RequestsPerMinute: defaultPerMinute,
	}
	var cert atomic.Pointer[tls.Certificate]
	if directTLS {
		source := httptest.NewTLSServer(nil)
		source.Close()
		pair := source.TLS.Certificates[0]
		cert.Store(&pair)
		cfg.TLSCert = "/dummy/cert.pem"
		cfg.TLSKey = "/dummy/key.pem"
		certPool = &tls.Config{
			MinVersion: tls.VersionTLS13,
			ServerName: "127.0.0.1",
			RootCAs:    source.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs,
		}
	}

	d = &door{
		state: st,
		log:   log.New(io.Discard, "", 0),
	}
	d.metrics.init(generation, time.Now().UTC(), directTLS)
	d.config.Store(cfg)

	srv := &http.Server{
		Handler:   d.handler([]byte("status-test-key")),
		ErrorLog:  log.New(io.Discard, "", 0),
		ConnState: d.metrics.connState,
	}
	if directTLS {
		srv.TLSConfig = doorTLSConfig(&cert)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		release()
		t.Fatal(err)
	}
	if err := d.writeStatus(time.Now()); err != nil {
		_ = ln.Close()
		release()
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		if directTLS {
			_ = srv.ServeTLS(ln, "", "")
		} else {
			_ = srv.Serve(ln)
		}
	}()

	stopped := false
	stop = func() {
		if stopped {
			return
		}
		stopped = true
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = srv.Shutdown(ctx)
		cancel()
		<-done
		_ = os.Remove(filepath.Join(st.dir, statusFileName))
		release()
	}
	t.Cleanup(stop)
	return homeDir, st, ln.Addr().String(), certPool, d, stop
}

func runDoorStatusCLI(t *testing.T, homeDir string, args ...string) (string, int) {
	t.Helper()
	t.Setenv("HOME", homeDir)
	t.Setenv("AMQ_HOME", "")
	var stdout, stderr bytes.Buffer
	code := execute(context.Background(), append([]string{"status"}, args...), &stdout, &stderr)
	if stderr.Len() != 0 {
		t.Fatalf("unexpected stderr from status %v: %q", args, stderr.String())
	}
	return stdout.String(), code
}

// TestDoorStatusHappyPath verifies the local status contract end-to-end:
// observed loopback TLS 1.3 + X25519MLKEM768 connection, private 0600 state
// file, older process generation refusal, and "not running" after stop.
func TestDoorStatusHappyPath(t *testing.T) {
	homeDir, st, addr, clientTLS, d, stop := startLoopbackDoor(t, true)

	// Verify state file permissions: mode 0600 inside 0700 folder.
	info, err := os.Lstat(filepath.Join(st.dir, statusFileName))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("status.json mode = %#o, want 0600", perm)
	}

	// Make a real loopback TLS 1.3 request so ConnState observes X25519MLKEM768.
	client := &http.Client{
		Transport: &http.Transport{TLSClientConfig: clientTLS},
		Timeout:   2 * time.Second,
	}
	resp, err := client.Get("https://" + addr + "/.well-known/oauth-protected-resource")
	if err != nil {
		t.Fatalf("loopback HTTPS request failed: %v", err)
	}
	_ = resp.Body.Close()
	if err := d.writeStatus(time.Now()); err != nil {
		t.Fatal(err)
	}

	// Verify CLI --json and short text forms against the running loopback door.
	for _, args := range [][]string{{"--json"}, {"--json", "--require-pqc"}} {
		outJSON, cliCode := runDoorStatusCLI(t, homeDir, args...)
		if cliCode != exitcode.ExitSuccess {
			t.Fatalf("CLI %v exit code = %d, want 0\n%s", args, cliCode, outJSON)
		}
		var rep statusReport
		if err := json.Unmarshal([]byte(outJSON), &rep); err != nil {
			t.Fatalf("CLI %v invalid JSON: %v\n%s", args, err, outJSON)
		}
		if !rep.Healthy || !rep.Running || rep.State != stateHealthy {
			t.Fatalf("CLI %v: unexpected report state: %+v", args, rep)
		}
		if rep.TLSMode != tlsModeDirect || rep.PQCStatus != pqcStatusVerified {
			t.Fatalf("CLI %v: tls_mode=%q pqc_status=%q", args, rep.TLSMode, rep.PQCStatus)
		}
		if len(rep.Connections) != 1 {
			t.Fatalf("CLI %v: connections = %+v, want 1 observed tuple", args, rep.Connections)
		}
		got := rep.Connections[0]
		if got.TLSVersion != "TLS 1.3" || got.Curve != "X25519MLKEM768" || !got.PQC || got.Total < 1 {
			t.Fatalf("CLI %v: observed connection = %+v, want TLS 1.3 / X25519MLKEM768 / pqc=true", args, got)
		}
		if rep.Resources == nil || rep.Resources.InFlightRequests.Limit == nil || *rep.Resources.InFlightRequests.Limit != maxRequests ||
			rep.Resources.InFlightRequests.Unit != "requests" || rep.Resources.MailboxRate.Unit != "requests/min" ||
			rep.Resources.AMQProcesses.Unit != "processes" {
			t.Fatalf("CLI %v: unexpected resources: %+v", args, rep.Resources)
		}
	}
	outText, cliCode := runDoorStatusCLI(t, homeDir)
	if cliCode != exitcode.ExitSuccess || !strings.Contains(outText, "healthy") || !strings.Contains(outText, "X25519MLKEM768") {
		t.Fatalf("CLI text: code=%d out=%q", cliCode, outText)
	}

	// Refuse a state file written by an older process generation while still running.
	now := time.Now().UTC()
	older := d.metrics.snapshot(now, d.config.Load(), 0, 0)
	older.Generation = "older-generation-id"
	if err := writePrivate(st.dir, statusFileName, older); err != nil {
		t.Fatal(err)
	}
	outOlder, cliCode := runDoorStatusCLI(t, homeDir, "--json")
	var rep statusReport
	if err := json.Unmarshal([]byte(outOlder), &rep); err != nil {
		t.Fatalf("older generation JSON: %v\n%s", err, outOlder)
	}
	if cliCode != exitcode.ExitActionRequired || rep.Healthy || rep.State != stateUnknown {
		t.Fatalf("older generation: code=%d report=%+v, want exit 6 / unknown", cliCode, rep)
	}
	if !strings.Contains(rep.Reason, "older process generation") {
		t.Fatalf("older generation reason = %q, want mention of older process generation", rep.Reason)
	}

	// After stop, status reports "not running" and fails with exit 6.
	stop()
	outStoppedJSON, cliCode := runDoorStatusCLI(t, homeDir, "--json")
	if cliCode != exitcode.ExitActionRequired {
		t.Fatalf("after stop --json exit code = %d, want 6", cliCode)
	}
	var stoppedRep statusReport
	if err := json.Unmarshal([]byte(outStoppedJSON), &stoppedRep); err != nil {
		t.Fatalf("after stop --json invalid JSON: %v\n%s", err, outStoppedJSON)
	}
	if stoppedRep.State != stateNotRunning || stoppedRep.Healthy || stoppedRep.Running {
		t.Fatalf("after stop --json parsed = %+v", stoppedRep)
	}
	outStoppedText, cliCode := runDoorStatusCLI(t, homeDir)
	if cliCode != exitcode.ExitActionRequired || !strings.Contains(outStoppedText, "not running") {
		t.Fatalf("after stop text: code=%d out=%q", cliCode, outStoppedText)
	}
}

// TestDoorStatusFailureAndFallbackCases covers fallback TLS (X25519),
// proxy-terminated unknown TLS, no observed connection, old/stale file, and
// malformed state file.
func TestDoorStatusFailureAndFallbackCases(t *testing.T) {
	cases := []struct {
		name              string
		setup             func(t *testing.T) (dir string, now time.Time)
		wantCode          int
		wantState         string
		wantPQCStatus     string
		wantPQCReqCode    int
		wantReasonContain string
	}{
		{
			name: "fallback protocol X25519",
			setup: func(t *testing.T) (string, time.Time) {
				_, st, addr, clientTLS, d, _ := startLoopbackDoor(t, true)
				clientTLS.CurvePreferences = []tls.CurveID{tls.X25519}
				if conn, err := tls.Dial("tcp", addr, clientTLS); err == nil {
					_ = conn.Close()
					t.Fatal("door accepted classical-only key exchange")
				}
				// Status must still classify observations from older listeners.
				now := time.Now().UTC()
				a, b := net.Pipe()
				defer func() { _ = a.Close() }()
				defer func() { _ = b.Close() }()
				d.metrics.observeConn(a, tlsKey{version: tls.VersionName(tls.VersionTLS13), curve: tls.X25519.String()}, now)
				if err := d.writeStatus(now); err != nil {
					t.Fatal(err)
				}
				return st.dir, now
			},
			wantCode:          exitcode.ExitSuccess,
			wantState:         stateHealthy,
			wantPQCStatus:     pqcStatusNonPQC,
			wantPQCReqCode:    exitcode.ExitActionRequired,
			wantReasonContain: "non-PQC",
		},
		{
			name: "proxy-terminated unknown",
			setup: func(t *testing.T) (string, time.Time) {
				_, st, addr, _, d, _ := startLoopbackDoor(t, false)
				client := &http.Client{Timeout: 2 * time.Second}
				req, err := http.NewRequest(http.MethodGet, "http://"+addr+"/.well-known/oauth-protected-resource", nil)
				if err != nil {
					t.Fatal(err)
				}
				req.Host = "127.0.0.1"
				resp, err := client.Do(req)
				if err != nil {
					t.Fatalf("proxy-mode loopback request failed: %v", err)
				}
				_ = resp.Body.Close()
				now := time.Now().UTC()
				if err := d.writeStatus(now); err != nil {
					t.Fatal(err)
				}
				return st.dir, now
			},
			wantCode:          exitcode.ExitSuccess,
			wantState:         stateHealthy,
			wantPQCStatus:     pqcStatusUnknown,
			wantPQCReqCode:    exitcode.ExitActionRequired,
			wantReasonContain: "proxy",
		},
		{
			name: "no connection observed",
			setup: func(t *testing.T) (string, time.Time) {
				_, st, _, _, _, _ := startLoopbackDoor(t, true)
				return st.dir, time.Now().UTC()
			},
			wantCode:          exitcode.ExitSuccess,
			wantState:         stateHealthy,
			wantPQCStatus:     pqcStatusUnknown,
			wantPQCReqCode:    exitcode.ExitActionRequired,
			wantReasonContain: "no TLS connection",
		},
		{
			name: "old state file",
			setup: func(t *testing.T) (string, time.Time) {
				_, st, _, _, _, _ := startLoopbackDoor(t, true)
				return st.dir, time.Now().UTC().Add(maxStatusAge + 10*time.Second)
			},
			wantCode:          exitcode.ExitActionRequired,
			wantState:         stateUnknown,
			wantPQCStatus:     pqcStatusUnknown,
			wantPQCReqCode:    exitcode.ExitActionRequired,
			wantReasonContain: "stale",
		},
		{
			name: "malformed state file",
			setup: func(t *testing.T) (string, time.Time) {
				_, st, _, _, _, _ := startLoopbackDoor(t, true)
				path := filepath.Join(st.dir, statusFileName)
				if err := os.WriteFile(path, []byte("{not-json"), 0o600); err != nil {
					t.Fatal(err)
				}
				return st.dir, time.Now().UTC()
			},
			wantCode:          exitcode.ExitActionRequired,
			wantState:         stateUnknown,
			wantPQCStatus:     pqcStatusUnknown,
			wantPQCReqCode:    exitcode.ExitActionRequired,
			wantReasonContain: "malformed",
		},
		{
			name: "missing required fields",
			setup: func(t *testing.T) (string, time.Time) {
				_, st, _, _, d, _ := startLoopbackDoor(t, true)
				now := time.Now().UTC()
				snap := d.metrics.snapshot(now, d.config.Load(), 0, 0)
				snap.Resources = nil
				if err := writePrivate(st.dir, statusFileName, snap); err != nil {
					t.Fatal(err)
				}
				return st.dir, now
			},
			wantCode:          exitcode.ExitActionRequired,
			wantState:         stateUnknown,
			wantPQCStatus:     pqcStatusUnknown,
			wantPQCReqCode:    exitcode.ExitActionRequired,
			wantReasonContain: "malformed",
		},
		{
			name: "non-standard curve substring rejected as non-PQC",
			setup: func(t *testing.T) (string, time.Time) {
				_, st, _, _, d, _ := startLoopbackDoor(t, true)
				now := time.Now().UTC()
				snap := d.metrics.snapshot(now, d.config.Load(), 0, 0)
				snap.Connections = []tlsObservation{{
					TLSVersion:     "TLS 1.3",
					Curve:          "FAKE_MLKEM_CURVE",
					PQC:            true,
					Active:         1,
					Total:          1,
					LastObservedAt: now,
				}}
				if err := writePrivate(st.dir, statusFileName, snap); err != nil {
					t.Fatal(err)
				}
				return st.dir, now
			},
			wantCode:          exitcode.ExitSuccess,
			wantState:         stateHealthy,
			wantPQCStatus:     pqcStatusNonPQC,
			wantPQCReqCode:    exitcode.ExitActionRequired,
			wantReasonContain: "non-PQC",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir, now := tc.setup(t)

			rep, code := evaluateStatus(dir, now, false)
			if code != tc.wantCode {
				t.Fatalf("requirePQC=false: code=%d, want %d (report=%+v)", code, tc.wantCode, rep)
			}
			if rep.State != tc.wantState || rep.PQCStatus != tc.wantPQCStatus {
				t.Fatalf("requirePQC=false: state=%q pqc=%q, want state=%q pqc=%q", rep.State, rep.PQCStatus, tc.wantState, tc.wantPQCStatus)
			}

			pqcRep, pqcCode := evaluateStatus(dir, now, true)
			if pqcCode != tc.wantPQCReqCode {
				t.Fatalf("requirePQC=true: code=%d, want %d (report=%+v)", pqcCode, tc.wantPQCReqCode, pqcRep)
			}
			if tc.wantReasonContain != "" && !strings.Contains(pqcRep.Reason, tc.wantReasonContain) {
				t.Fatalf("requirePQC=true: reason=%q, want substring %q", pqcRep.Reason, tc.wantReasonContain)
			}
		})
	}
}

// Regression for PR #3338 review: acquireUpLock must retry briefly past a
// transient shared lock taken by amq-door status so polling cannot refuse up.
func TestAcquireUpLockRetriesPastTransientSharedLock(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), upLockName)
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := lock.TryLockShared(f); err != nil || !ok {
		_ = f.Close()
		t.Fatalf("TryLockShared: ok=%v err=%v", ok, err)
	}
	released := make(chan struct{})
	go func() {
		defer close(released)
		time.Sleep(50 * time.Millisecond)
		_ = lock.Unlock(f)
		_ = f.Close()
	}()

	release, ok, err := acquireUpLock(lockPath, "gen-after-probe")
	<-released
	if err != nil || !ok {
		t.Fatalf("acquireUpLock failed during transient shared lock: ok=%v err=%v", ok, err)
	}
	defer release()
}
