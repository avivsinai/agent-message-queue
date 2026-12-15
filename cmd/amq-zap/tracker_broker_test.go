//go:build darwin || linux

package main

import (
	"encoding/pem"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// startTrackerBroker starts a loopback HTTPS smart-HTTP broker for one bare
// repo. The test-only Git launcher adds the CA trust argument; this models
// a host whose trust store already contains the CA. Never use outside a test.
func startTrackerBroker(t *testing.T, scratch string) (brokerURL string, caPath string, deny *atomic.Bool, reads, posts *atomic.Int32) {
	t.Helper()
	run := func(args ...string) string {
		c := exec.CommandContext(t.Context(), args[0], args[1:]...)
		c.Dir = scratch
		c.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + scratch}
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v %s", args[0], err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("git", "init", "--bare", "-q", filepath.Join(scratch, "repo.git"))

	deny = &atomic.Bool{}
	reads = &atomic.Int32{}
	posts = &atomic.Int32{}
	execPath := run("git", "--exec-path")
	backend := cgi.Handler{
		Path: filepath.Join(execPath, "git-http-backend"),
		Dir:  scratch,
		Env:  []string{"HOME=" + scratch, "GIT_PROJECT_ROOT=" + scratch, "GIT_HTTP_EXPORT_ALL=1"},
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repo.git/info/refs":
			reads.Add(1)
		case "/repo.git/git-upload-pack":
			posts.Add(1)
		default:
			http.NotFound(w, r)
			return
		}
		if deny.Load() {
			w.WriteHeader(403)
			return
		}
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)

	caPath = filepath.Join(scratch, "ca.pem")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	mustOK(t, os.WriteFile(caPath, certPEM, 0o600))
	return server.URL + "/repo.git", caPath, deny, reads, posts
}

// trackerFixture sets up a workspace with a .beads directory, a mock bd
// returning the given git+https remote URL, and a test-only Git launcher
// that trusts the broker CA. Returns the workspace directory.
func trackerFixture(t *testing.T, scratch, brokerURL, caPath string) string {
	t.Helper()
	// Mock bd: real bd 1.4 wraps HTTPS as git+https.
	bin := filepath.Join(scratch, "bin")
	mustOK(t, os.MkdirAll(bin, 0o700))
	wrapped := "git+" + brokerURL
	bdScript := "#!/bin/sh\nprintf '[{\"name\":\"shared\",\"url\":\"" + wrapped + "\",\"sql_url\":\"" + wrapped + "\",\"status\":\"ok\"}]\\n'\n"
	mustOK(t, os.WriteFile(filepath.Join(bin, "bd"), []byte(bdScript), 0o700))

	// Test-only Git launcher: adds CA trust. Models a host whose trust
	// store already contains the CA. Never use outside a test.
	t.Setenv("TEST_ONLY_CA", caPath)
	gitScript := "#!/bin/sh\nexec /usr/bin/git -c http.sslCAInfo=\"$TEST_ONLY_CA\" \"$@\"\n"
	mustOK(t, os.WriteFile(filepath.Join(bin, "git"), []byte(gitScript), 0o700))

	workspace := filepath.Join(scratch, "workspace")
	mustOK(t, os.MkdirAll(workspace, 0o700))
	mustOK(t, os.Mkdir(filepath.Join(workspace, ".beads"), 0o700))
	t.Setenv("NO_PROXY", "127.0.0.1,localhost")
	t.Setenv("no_proxy", "127.0.0.1,localhost")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return workspace
}

// TestTrackerBrokerProbeSucceeds proves the tracker check reaches a loopback
// HTTPS smart-HTTP broker through the real checkTracker path with a git+https
// URL (the shape bd 1.4 returns).
func TestTrackerBrokerProbeSucceeds(t *testing.T) {
	scratch, err := filepath.EvalSymlinks(t.TempDir())
	mustOK(t, err)
	brokerURL, caPath, _, reads, posts := startTrackerBroker(t, scratch)
	workspace := trackerFixture(t, scratch, brokerURL, caPath)
	t.Setenv("HOME", workspace)

	err = checkTracker(t.Context(), workspace, "shared", true)
	if err != nil {
		t.Fatalf("tracker check through broker: %v", err)
	}
	if reads.Load() == 0 {
		t.Fatal("expected info/refs request to broker")
	}
	if posts.Load() == 0 {
		t.Fatal("expected git-upload-pack request to broker")
	}
}

// TestTrackerBroker403RefusesProbe proves a 403 from the broker stops the
// tracker check with TRACKER_UNAVAILABLE.
func TestTrackerBroker403RefusesProbe(t *testing.T) {
	scratch, err := filepath.EvalSymlinks(t.TempDir())
	mustOK(t, err)
	brokerURL, caPath, deny, reads, _ := startTrackerBroker(t, scratch)
	workspace := trackerFixture(t, scratch, brokerURL, caPath)
	t.Setenv("HOME", workspace)

	deny.Store(true)
	err = checkTracker(t.Context(), workspace, "shared", true)
	if err == nil || !strings.Contains(err.Error(), "TRACKER_UNAVAILABLE") {
		t.Fatalf("expected TRACKER_UNAVAILABLE with 403 broker, got %v", err)
	}
	if reads.Load() == 0 {
		t.Fatal("expected at least one request to the 403 broker")
	}
}
