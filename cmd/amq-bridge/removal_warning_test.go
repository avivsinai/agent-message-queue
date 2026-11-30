package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// The group-3 removal warnings follow the ruling (claude 2026-11-30, option
// A): the HTTPS rendezvous loop and ring leave, the v3 peer exchange stays.
// Each warning prints once, on stderr, and never changes the outcome.
// writeRingKeyFile writes a valid mode-0600 grokbot key file whose webhook
// is a loopback httptest server that accepts the post, so the ring run
// completes with progress accepted instead of dying on a missing file.
func writeRingKeyFile(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	keyFile := filepath.Join(t.TempDir(), "ring-key.json")
	creds := fmt.Sprintf(`{"url": %q, "key": "test-key"}`, server.URL)
	if err := os.WriteFile(keyFile, []byte(creds), 0o600); err != nil {
		t.Fatal(err)
	}
	return keyFile
}

func TestRemovalWarningsFollowTheRuling(t *testing.T) {
	for _, test := range []struct {
		name       string
		run        func(t *testing.T) error
		want       string
		wantRunErr string
	}{
		{
			// A real 0600 key file and a loopback webhook: the run must
			// succeed end to end with exactly one warning.
			name: "ring",
			run: func(t *testing.T) error {
				return runRing([]string{"grokbot", "--key-file", writeRingKeyFile(t), "some-agent", "1"})
			},
			want: "amq-bridge ring leaves in the next release",
		},
		{
			// Every invocation warns, including the no-adapter usage
			// error. The usage error is this row's expected outcome, so
			// the table's no-error check is skipped via wantRunErr.
			name:       "ring without adapter",
			run:        func(t *testing.T) error { return runRing([]string{}) },
			want:       "amq-bridge ring leaves in the next release",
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
			want: "amq-bridge enqueue leaves in the next release for an unpinned destination",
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
					return err
				}
				return nil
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
			if strings.Count(stderr, "leaves in the next release") != 1 {
				t.Fatalf("warning must print once per process, got %q", stderr)
			}
		})
	}
}
