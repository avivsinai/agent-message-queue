//go:build darwin || linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// bd 1.4 wraps an HTTPS tracker URL as git+https://. checkTrackerRemote
// must normalize it to https before the allowed-protocol check.
func TestTrackerNormalizesGitPlusHTTPS(t *testing.T) {
	// No broker needed: the probe will fail to connect, but the URL must
	// pass scheme validation and reach ZapTrackerRemoteReachable.
	err := checkTrackerRemote(t.Context(), "git+https://127.0.0.1:1/repo.git")
	if err == nil || !strings.Contains(err.Error(), "TRACKER_UNAVAILABLE") {
		t.Fatalf("expected TRACKER_UNAVAILABLE from unreachable host, got %v", err)
	}
	if strings.Contains(err.Error(), "expected a Git SSH or HTTPS") {
		t.Fatalf("git+https was not normalized to https: %v", err)
	}
}

// The observed bd 1.4 diagnostic was discarded before the typed plan error.
func TestTrackerReportsSchemaMismatch(t *testing.T) {
	const diagnostic = `{"error":"schema version mismatch: database is at v2147483647, binary knows up to v74 (2147483573 migrations ahead)","hint":"upgrade bd","schema_skew":{"current_version":2147483647,"delta":2147483573,"required_version":74},"schema_version":1}`
	for _, remote := range []string{"", "shared"} {
		t.Run("remote="+remote, func(t *testing.T) {
			dir, bin := t.TempDir(), t.TempDir()
			mustOK(t, os.Mkdir(filepath.Join(dir, ".beads"), 0o700))
			t.Setenv("PATH", bin)
			mustOK(t, os.WriteFile(filepath.Join(bin, "bd"), []byte("#!/bin/sh\nprintf '%s\\n' '"+diagnostic+"' >&2\nexit 1\n"), 0o700))
			err := checkTracker(t.Context(), dir, remote, true)
			if err == nil || !strings.HasPrefix(err.Error(), "TRACKER_SCHEMA_MISMATCH: upgrade bd on ") {
				t.Fatalf("checkTracker = %v", err)
			}
			if strings.Contains(err.Error(), "schema version mismatch") || strings.Contains(err.Error(), "2147483647") {
				t.Fatalf("refusal exposed tracker output: %v", err)
			}
		})
	}
}
