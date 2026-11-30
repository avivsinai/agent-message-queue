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
		name           string
		run            func(t *testing.T) error
		want           string
		wantRunErr     string
		wantDiagnostic string
	}{
		{
			// Top-level routing handles flag.ErrHelp as success.
			name: "ring help",
			run: func(t *testing.T) error {
				return runBridge([]string{"ring", "grokbot", "--help"})
			},
			want: "amq-bridge ring is deprecated and will be removed",
		},
		{
			// Every invocation warns, including the no-adapter usage
			// error. The usage error is this row's expected outcome, so
			// the table's no-error check is skipped via wantRunErr.
			name:       "ring without adapter",
			run:        func(t *testing.T) error { return runRing([]string{}) },
			want:       "amq-bridge ring is deprecated and will be removed",
			wantRunErr: "ring adapter is required",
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
			want: "amq-bridge enqueue is deprecated and will be removed for an unpinned destination",
		},
		{
			name: "rendezvous loop at start",
			run: func(t *testing.T) error {
				// The real top-level entry: parseFlags, warning,
				// NewCourier with a valid courier config (host-id
				// fixture, dest alias), then the interval check stops
				// before any loop starts. The interval check is the
				// deterministic stop: errExitUsage carries the exit code
				// main maps to os.Exit(2).
				err := runBridge([]string{
					"--root", hostIDRoot(t, "mac"),
					"--rendezvous", "https://example.invalid",
					"--dest-alias", "mac/claude",
					"--allow-dest", "mac/claude",
					"--interval", "0",
				})
				var exit exitError
				if !errors.As(err, &exit) || exit.code != 2 {
					return fmt.Errorf("rendezvous startup returned %v, want exit 2", err)
				}
				return nil
			},
			want:           "the amq-bridge HTTPS rendezvous loop is deprecated and will be removed",
			wantDiagnostic: "amq-bridge: interval must be positive",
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
			if test.wantDiagnostic != "" && !strings.Contains(stderr, test.wantDiagnostic) {
				t.Fatalf("stderr = %q, want %q", stderr, test.wantDiagnostic)
			}
			if test.wantRunErr == "" {
				if runErr != nil {
					t.Fatalf("run failed, the warning must not mask its outcome: %v", runErr)
				}
			} else if runErr == nil || !strings.Contains(runErr.Error(), test.wantRunErr) {
				t.Fatalf("run err = %v, want %q", runErr, test.wantRunErr)
			}
			if !strings.Contains(stderr, test.want) {
				t.Fatalf("stderr = %q, want removal warning %q", stderr, test.want)
			}
			if strings.Count(stderr, "is deprecated and will be removed") != 1 {
				t.Fatalf("warning must print once per process, got %q", stderr)
			}
		})
	}
}
