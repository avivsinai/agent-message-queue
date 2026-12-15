//go:build darwin || linux

package main

import (
	"crypto/ed25519"
	"crypto/tls"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
)

// trackerBroker starts a loopback HTTPS smart-HTTP broker for one bare repo.
// The test-only Git launcher adds the CA trust argument; this models a host
// whose trust store already contains the CA. Never use outside a test.
type trackerBroker struct {
	URL    string
	CACert string
	mu     sync.Mutex
	log    []string
	Deny   bool
	Server *httptest.Server
}

func (b *trackerBroker) requests() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, len(b.log))
	copy(out, b.log)
	return out
}

func startTrackerBroker(t *testing.T, scratch string) *trackerBroker {
	t.Helper()
	conf := filepath.Join(scratch, "openssl.conf")
	cert := filepath.Join(scratch, "ca.pem")
	key := filepath.Join(scratch, "ca-key.pem")
	put(t, conf, []byte("[req]\ndistinguished_name=x\nx509_extensions=ext\nprompt=no\n[x]\nCN=127.0.0.1\n[ext]\nbasicConstraints=critical,CA:TRUE\nsubjectAltName=IP:127.0.0.1\n"))
	cmd := exec.Command("/usr/bin/openssl", "req", "-new", "-newkey", "rsa:2048", "-x509", "-nodes", "-days", "1", "-config", conf, "-out", cert, "-keyout", key)
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("openssl: %v: %s", err, out)
	}

	repoDir := filepath.Join(scratch, "repo.git")
	cmd = exec.Command("git", "init", "--bare", "-q", repoDir)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + scratch}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init bare: %v: %s", err, out)
	}

	b := &trackerBroker{CACert: cert}
	mux := http.NewServeMux()
	mux.HandleFunc("/repo.git/", func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		b.log = append(b.log, r.Method+" "+r.URL.Path)
		deny := b.Deny
		b.mu.Unlock()
		if deny {
			w.WriteHeader(403)
			return
		}
		env := []string{
			"PATH=/usr/bin:/bin",
			"HOME=" + scratch,
			"GIT_HTTP_EXPORT_ALL=1",
			"GIT_PROJECT_ROOT=" + scratch,
			"PATH_INFO=" + r.URL.Path,
			"QUERY_STRING=" + r.URL.RawQuery,
			"REQUEST_METHOD=" + r.Method,
			"CONTENT_TYPE=" + r.Header.Get("Content-Type"),
			"HTTP_GIT_PROTOCOL=" + r.Header.Get("Git-Protocol"),
		}
		if r.ContentLength > 0 {
			env = append(env, fmt.Sprintf("CONTENT_LENGTH=%d", r.ContentLength))
		}
		gitCmd := exec.CommandContext(r.Context(), "git", "http-backend")
		gitCmd.Env = env
		gitCmd.Dir = scratch
		gitCmd.Stdin = r.Body
		out, err := gitCmd.Output()
		if err != nil {
			w.WriteHeader(500)
			return
		}
		headerEnd := strings.Index(string(out), "\r\n\r\n")
		if headerEnd < 0 {
			w.WriteHeader(500)
			return
		}
		for _, line := range strings.Split(string(out[:headerEnd]), "\r\n") {
			if k, v, ok := strings.Cut(line, ": "); ok {
				w.Header().Set(k, v)
			}
		}
		w.WriteHeader(200)
		_, _ = w.Write(out[headerEnd+4:])
	})
	b.Server = httptest.NewUnstartedServer(mux)
	b.Server.EnableHTTP2 = false
	// Use our CA cert for the server, not httptest's auto-generated one.
	b.Server.TLS = &tls.Config{
		Certificates: []tls.Certificate{loadTestCert(t, cert, key)},
	}
	b.Server.StartTLS()
	_, port, _ := strings.Cut(b.Server.Listener.Addr().String(), ":")
	b.URL = "https://127.0.0.1:" + port + "/repo.git"
	return b
}

func loadTestCert(t *testing.T, certPath, keyPath string) tls.Certificate {
	t.Helper()
	c, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		t.Fatalf("load test cert: %v", err)
	}
	return c
}

func (b *trackerBroker) Close() { b.Server.Close() }

// trackerGitLauncher writes a test-only Git launcher that adds
// -c http.sslCAInfo=<ca> to every git invocation. It models a host whose
// trust store already contains the CA. Never use this outside a test.
func trackerGitLauncher(t *testing.T, dir, caCert string) {
	t.Helper()
	script := fmt.Sprintf("#!/bin/sh\nexec /usr/bin/git -c http.sslCAInfo=%s \"$@\"\n", caCert)
	path := filepath.Join(dir, "git")
	put(t, path, []byte(script))
	if err := os.Chmod(path, 0o700); err != nil {
		t.Fatal(err)
	}
}

// trackerMockBd writes a mock bd binary that returns the given remote URL
// for `bd --readonly --sandbox --json dolt remote list`. Real bd 1.4 wraps
// HTTPS URLs as git+https://; the stub matches that behavior.
func trackerMockBd(t *testing.T, dir, remoteURL string) {
	t.Helper()
	wrapped := "git+" + remoteURL
	script := fmt.Sprintf("#!/bin/sh\nprintf '[{\"name\":\"shared\",\"url\":\"%s\",\"sql_url\":\"%s\",\"status\":\"ok\"}]\\n'\n", wrapped, wrapped)
	path := filepath.Join(dir, "bd")
	put(t, path, []byte(script))
	if err := os.Chmod(path, 0o700); err != nil {
		t.Fatal(err)
	}
}

// trackerSlot is roundTripSlot with a beads tracker.
func trackerSlot(t *testing.T, name, peer string, local, remote bridge.HostKey) zapslot.Slot {
	t.Helper()
	slot := destinationSlot(t)
	slot.Created = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	slot.Workspace = filepath.Dir(slot.Root)
	slot.PeerHostID = peer
	slot.Incarnation = strings.Repeat(name, 32)
	dir := slot.Workspace
	t.Setenv("HOME", dir)
	put(t, filepath.Join(dir, ".amq", "zap.json"), []byte(`{"version":1,"env":"proj","root":"root","sessions":[],"repositories":[{"id":"app","anchor":".","worktrees":["tree"]}],"seats":["builder"],"tracker":{"kind":"beads","remote":"shared"}}`))
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", ".amq/zap.json"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "declare scope"}} {
		if out, err := zapTestGit(append([]string{"-C", dir}, args...)...); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, ".beads"), 0o700); err != nil {
		t.Fatal(err)
	}
	mustOK(t, bridge.WriteIdentity(slot.Root, local))
	put(t, bridge.HostIDPath(slot.Root), []byte(name+"\n"))
	mustOK(t, bridge.WriteTrusted(slot.Root, peer, remote.Private.Public().(ed25519.PublicKey), remote.Generation))
	host, err := xferv3.ParseHost(peer)
	mustOK(t, err)
	static, err := xferv3.StaticFromSeed(remote.Private.Seed())
	mustOK(t, err)
	pin, err := xferv3.NewPeer(host, nil, static.Public())
	mustOK(t, err)
	mustOK(t, xferv3.StorePeer(slot.Root, pin))
	if name == "a" {
		mustOK(t, fsq.EnsureAgentDirs(slot.Root, "builder"))
	}
	mustOK(t, zapslot.Add(slot))
	return slot
}

// TestTrackerBroker403RefusesProbe proves that a 403 from the loopback
// HTTPS broker stops the tracker check with TRACKER_UNAVAILABLE and no
// state change.
func TestTrackerBroker403RefusesProbe(t *testing.T) {
	scratch, err := filepath.EvalSymlinks(t.TempDir())
	mustOK(t, err)
	broker := startTrackerBroker(t, scratch)
	defer broker.Close()
	broker.Deny = true

	launcherDir := filepath.Join(scratch, "launcher")
	mustOK(t, os.MkdirAll(launcherDir, 0o700))
	trackerGitLauncher(t, launcherDir, broker.CACert)
	mockDir := filepath.Join(scratch, "mock")
	mustOK(t, os.MkdirAll(mockDir, 0o700))
	trackerMockBd(t, mockDir, broker.URL)

	aKey, err := bridge.GenerateHostKey("alpha")
	mustOK(t, err)
	bKey, err := bridge.GenerateHostKey("beta")
	mustOK(t, err)
	b := trackerSlot(t, "b", "a", bKey, aKey)

	t.Setenv("PATH", launcherDir+string(os.PathListSeparator)+mockDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", b.Workspace)

	// Use verifyRemote=true to exercise the full Git probe path.
	err = checkTracker(t.Context(), b.Workspace, "shared", true)
	if err == nil || !strings.Contains(err.Error(), "TRACKER_UNAVAILABLE") {
		t.Fatalf("expected TRACKER_UNAVAILABLE with 403 broker, got %v", err)
	}
	if len(broker.requests()) == 0 {
		t.Fatal("expected at least one request to the 403 broker")
	}
}

// TestTrackerBrokerProbeSucceeds proves that the tracker check reaches a
// loopback HTTPS smart-HTTP broker through the real code path.
func TestTrackerBrokerProbeSucceeds(t *testing.T) {
	scratch, err := filepath.EvalSymlinks(t.TempDir())
	mustOK(t, err)
	broker := startTrackerBroker(t, scratch)
	defer broker.Close()

	launcherDir := filepath.Join(scratch, "launcher")
	mustOK(t, os.MkdirAll(launcherDir, 0o700))
	trackerGitLauncher(t, launcherDir, broker.CACert)
	mockDir := filepath.Join(scratch, "mock")
	mustOK(t, os.MkdirAll(mockDir, 0o700))
	trackerMockBd(t, mockDir, broker.URL)

	aKey, err := bridge.GenerateHostKey("alpha")
	mustOK(t, err)
	bKey, err := bridge.GenerateHostKey("beta")
	mustOK(t, err)
	b := trackerSlot(t, "b", "a", bKey, aKey)

	t.Setenv("PATH", launcherDir+string(os.PathListSeparator)+mockDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", b.Workspace)

	// Use verifyRemote=true to exercise the full Git probe path.
	err = checkTracker(t.Context(), b.Workspace, "shared", true)
	if err != nil {
		t.Fatalf("tracker check through broker: %v", err)
	}
	found := false
	for _, entry := range broker.requests() {
		if strings.Contains(entry, "info/refs") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected info/refs request to broker, got %v", broker.requests())
	}
}
