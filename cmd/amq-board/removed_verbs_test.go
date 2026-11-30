package main

import (
	"io"
	"os"
	"strings"
	"testing"
)

// Removed verbs must exit 2 with the named removal reason and name no
// other command to run; there is no silent no-op. The bead that landed
// is agent-message-queue-32u3; agy review bead cb9 four-point contract
// covered here.
func TestRemovedVerbsExitUsageWithReason(t *testing.T) {
	cases := []string{
		"classify",
		"consolidate",
		"move",
		"move-alias",
		"adopt",
		"admit",
		"--refresh",
		"--refresh=true",
		"suggest",
		"suggestions",
		"adopt-suggestion",
		"ignore-suggestion",
		"cancel --scope task --task task-demo",
		"reopen --scope task --task task-demo",
		"cancel --scope=task --task task-demo",
		"reopen -scope task --task task-demo",
	}
	for _, verb := range cases {
		t.Run(verb, func(t *testing.T) {
			argv := strings.Fields(verb)
			stderr := captureStderr(t, func() {
				got := run(argv)
				if got != 2 {
					t.Errorf("run(%s): rc=%d, want 2", verb, got)
				}
			})
			if !strings.Contains(stderr, "removed in this release") {
				t.Errorf("%s: expected 'removed in this release', got %q", verb, stderr)
			}
			for _, named := range []string{"amq thread settle", "beads"} {
				if strings.Contains(stderr, named) {
					t.Errorf("%s: removal notice names %q, want no other command to run; got %q", verb, named, stderr)
				}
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
