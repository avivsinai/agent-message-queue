package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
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
				// Same stdin fixture as TestRunEnqueueUnitReadsStdin: the
				// run must reach the spool write, not stop at an empty
				// stdin.
				message := testMessage(t, "warn-enqueue", "thread-warn", "codex", "stdin")
				oldStdin := os.Stdin
				rMsg, wMsg, err := os.Pipe()
				if err != nil {
					return err
				}
				os.Stdin = rMsg
				t.Cleanup(func() { os.Stdin = oldStdin })
				go func() {
					_, _ = wMsg.Write(message)
					_ = wMsg.Close()
				}()

				// Capture the spool path runEnqueue prints on stdout.
				oldStdout := os.Stdout
				pr, pw, err := os.Pipe()
				if err != nil {
					return err
				}
				os.Stdout = pw
				runErr := runEnqueue([]string{"--config", configPath, "--dest-alias", "mac/claude"})
				_ = pw.Close()
				os.Stdout = oldStdout
				out, readErr := io.ReadAll(pr)
				if readErr != nil {
					return readErr
				}
				if runErr != nil {
					return runErr
				}
				spoolPath := strings.TrimSpace(string(out))
				got, readErr := os.ReadFile(spoolPath)
				if readErr != nil {
					return readErr
				}
				if string(got) != string(message) {
					return fmt.Errorf("spool = %q, want %q", got, message)
				}
				return nil
			},
			want: "amq-bridge enqueue leaves in the next release for an unpinned destination",
		},
		{
			name: "rendezvous loop at start",
			run: func(t *testing.T) error {
				// The real top-level entry: parseFlags, warning,
				// NewCourier, then the interval check stops before any
				// loop starts. errExitUsage carries the exit code main
				// would map to os.Exit(2).
				err := runBridge([]string{"--root", t.TempDir(), "--rendezvous", "https://example.invalid", "--interval", "0"})
				var exit exitError
				if errors.As(err, &exit) && exit.code == 2 {
					return nil
				}
				return err
			},
			want: "the amq-bridge HTTPS rendezvous loop leaves in the next release",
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
