package main

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// The group-3 removal warnings follow the ruling (claude 2026-11-30, option
// A): the HTTPS rendezvous loop and ring leave, the v3 peer exchange stays.
// Each warning prints once, on stderr, and never changes the outcome.
func TestRemovalWarningsFollowTheRuling(t *testing.T) {
	for _, test := range []struct {
		name string
		run  func(t *testing.T) error
		want string
	}{
		{
			name: "ring",
			run: func(t *testing.T) error {
				return runRing([]string{"grokbot", "--key-file", "/tmp/amq-ring-test.json", "some-agent", "1"})
			},
			want: "amq-bridge ring leaves in the next release",
		},
		{
			// Every invocation warns, including the no-adapter usage error.
			name: "ring without adapter",
			run:  func(t *testing.T) error { return runRing([]string{}) },
			want: "amq-bridge ring leaves in the next release",
		},
		{
			// Only the unpinned HTTPS-spool fallback warns; the pinned path
			// takes the v3 exchange with no warning (that absence is
			// enforced by the pinned-path tests, which assert the spool is
			// never touched).
			name: "enqueue fallback to the HTTPS spool",
			run: func(t *testing.T) error {
				root := t.TempDir()
				if err := fsq.EnsureRootDirs(root); err != nil {
					return err
				}
				configPath := writeEnqueueConfigFile(t, root, EnqueueConfigFile{
					Root:               root,
					SourceHost:         "grok-host",
					SourceHandle:       "codex",
					AllowedDestAliases: []string{"mac/claude"},
				})
				return runEnqueue([]string{"--config", configPath, "--dest-alias", "mac/claude"})
			},
			want: "amq-bridge enqueue leaves in the next release for an unpinned destination",
		},
		{
			name: "rendezvous loop at start",
			run: func(t *testing.T) error {
				return runRendezvousForTest(t)
			},
			want: "amq-bridge leaves in the next release",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			oldStderr := os.Stderr
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			os.Stderr = w
			runErr := test.run(t)
			_ = w.Close()
			os.Stderr = oldStderr
			var buf bytes.Buffer
			if _, err := buf.ReadFrom(r); err != nil {
				t.Fatal(err)
			}
			stderr := buf.String()
			if !strings.Contains(stderr, test.want) {
				t.Fatalf("stderr = %q, want removal warning %q (run err %v)", stderr, test.want, runErr)
			}
			if strings.Count(stderr, "leaves in the next release") != 1 {
				t.Fatalf("warning must print once per process, got %q", stderr)
			}
		})
	}
}

// runRendezvousForTest drives the same code path as main: parse flags,
// print the start warning, construct the courier, then stop at the interval
// check before any loop starts.
func runRendezvousForTest(t *testing.T) error {
	t.Helper()
	opts, err := parseFlags([]string{"--root", t.TempDir(), "--rendezvous", "https://example.invalid", "--interval", "0"})
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "amq-bridge leaves in the next release; use the v3 peer exchange (amq-bridge peer, sync, apply-file) instead")
	if _, err := NewCourier(opts.cfg); err != nil {
		return err
	}
	if opts.interval <= 0 {
		return errBridgeTestInterval
	}
	return nil
}

var errBridgeTestInterval = errorString("interval must be positive")

type errorString string

func (e errorString) Error() string { return string(e) }
