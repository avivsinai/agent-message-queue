package main

import (
	"io"
	"os"
	"strings"
	"testing"
)

// Removed verbs must exit 2 with a clear reason that names the feature
// removed and points at the deterministic replacement; there is no
// silent no-op. The bead that landed is agent-message-queue-32u3; agy
// review bead cb9 four-point contract covered here.
func TestRemovedVerbsExitUsageWithReason(t *testing.T) {
	cases := []string{
		"classify",
		"suggest",
		"suggestions",
		"adopt-suggestion",
		"ignore-suggestion",
	}
	for _, verb := range cases {
		t.Run(verb, func(t *testing.T) {
			stderr := captureStderr(t, func() {
				got := run([]string{verb})
				if got != 2 {
					t.Errorf("run(%s): rc=%d, want 2", verb, got)
				}
			})
			if !strings.Contains(stderr, "removed in this release") {
				t.Errorf("%s: expected 'removed in this release', got %q", verb, stderr)
			}
			if !strings.Contains(stderr, "amq thread settle") && !strings.Contains(stderr, "beads") {
				t.Errorf("%s: deterministic replacement not named, got %q", verb, stderr)
			}
		})
	}
}

// captureStderr swaps os.Stderr for a pipe and returns what was written.
// Only called in tests; production code writes through the captured
// but never reassigns.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	done := make(chan string, 1)
	go func() {
		drawn, _ := io.ReadAll(r)
		done <- string(drawn)
	}()
	fn()
	_ = w.Close()
	os.Stderr = old
	return <-done
}
