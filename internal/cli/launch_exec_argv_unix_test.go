//go:build darwin || linux

package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// Regression: a leftover unsafe startup-signal slot is handled before the final
// argv resolution. With no Startup hold the slot is dropped and the launch
// proceeds to exec; with a Startup hold the unsafe slot fails argv resolution
// (exit 1) and exec never runs.
func TestLaunchExecUnsafeStartupSlot(t *testing.T) {
	cases := []struct {
		name string
		// startupHold seeds a wake-dialog startup marker (the Startup hold).
		startupHold bool
		// nonce must be unique per row so the lease and ticket do not collide.
		nonce string
		// check asserts the invocation outcome against the recorded exec stub.
		check func(t *testing.T, err error, execCalled bool, gotArgv []string, provider string)
	}{
		{
			name:        "no_startup_hold_drops_slot_and_execs",
			startupHold: false,
			nonce:       "abababab-abab-4bab-8bab-abababababab",
			check: func(t *testing.T, err error, execCalled bool, gotArgv []string, provider string) {
				t.Helper()
				if !execCalled || !strings.Contains(err.Error(), "stop before exec") || strings.Join(gotArgv, " ") != provider {
					t.Fatalf("dropped startup argv = %q, exec=%v err=%v", gotArgv, execCalled, err)
				}
			},
		},
		{
			name:        "startup_hold_argv_failure_exits_one",
			startupHold: true,
			nonce:       "cdcdcdcd-cdcd-4dcd-8dcd-cdcdcdcdcdcd",
			check: func(t *testing.T, err error, execCalled bool, gotArgv []string, provider string) {
				t.Helper()
				if execCalled {
					t.Fatal("exec must not run after argv resolution failure")
				}
				if err == nil || !strings.Contains(err.Error(), "startup_signal_file_unsafe") || GetExitCode(err) != 1 {
					t.Fatalf("argv failure = %v, exit=%d, want exit 1", err, GetExitCode(err))
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			project := secureTempDirForTest(t)
			t.Chdir(project)
			session := filepath.Join(project, "session")
			if err := fsq.EnsureRootDirs(session); err != nil {
				t.Fatal(err)
			}
			if err := fsq.EnsureAgentDirs(session, "claude"); err != nil {
				t.Fatal(err)
			}
			identity, err := fsq.SnapshotDeliveryRoot(session)
			if err != nil {
				t.Fatal(err)
			}
			root, err := fsq.OpenDeliveryRoot(session, identity)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			provider := filepath.Join(secureTempDirForTest(t), "claude")
			if err := os.WriteFile(provider, []byte("provider"), 0o700); err != nil {
				t.Fatal(err)
			}
			amq, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			nonce := tc.nonce
			ticket, err := launch.NewExecutionTicket(launch.ExecutionTicketRequest{
				Handle: "claude", LaunchNonce: nonce, Mode: launch.AdapterModeMint,
				Provider: launch.ClaudeProvider, ConversationID: nonce,
				ProjectRoot: project, SessionRoot: session, Cwd: project,
				ProviderExecutable: provider, AMQExecutable: amq,
				TargetArgv:  []string{provider, "--settings", launch.StartupSignalPlaceholder},
				DynamicArgv: []launch.DynamicArg{{Index: 2, Kind: launch.DynamicArgClaudeStartupSettings}},
			})
			if err != nil {
				t.Fatal(err)
			}
			lease, err := launch.AcquireLease(root, nonce)
			if err != nil {
				t.Fatal(err)
			}
			if err := lease.LockHandles("claude"); err != nil {
				t.Fatal(err)
			}
			if err := launch.WriteExecutionTicket(root, lease, ticket); err != nil {
				t.Fatal(err)
			}
			if err := launch.WriteConversation(root, lease, launch.ConversationRecord{
				Version: launch.ConversationVersion, Handle: "claude", State: launch.CapturePending, LaunchNonce: nonce,
			}); err != nil {
				t.Fatal(err)
			}
			if err := lease.Release(); err != nil {
				t.Fatal(err)
			}
			if tc.startupHold {
				holder, err := launch.HolderOf(os.Getpid())
				if err != nil {
					t.Fatal(err)
				}
				marker := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: launch.ClaudeProvider, Cwd: project, Kind: "trust", PromptID: "launch-token", Launch: &holder}
				rawMarker, err := json.Marshal(marker)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(fsq.AgentBase(session, "claude"), wakeDialogFileName), append(rawMarker, '\n'), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			signalPath, err := launch.StartupSignalPath(ticket, launch.DynamicArgClaudeStartupSettings)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(signalPath), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(project, "unsafe-target"), signalPath); err != nil {
				t.Fatal(err)
			}

			execCalled := false
			var gotArgv []string
			oldExec := launchExecProcess
			if tc.startupHold {
				launchExecProcess = func(string, []string, []string) error {
					execCalled = true
					return nil
				}
			} else {
				launchExecProcess = func(_ string, argv []string, _ []string) error {
					execCalled = true
					gotArgv = append([]string(nil), argv...)
					return errors.New("stop before exec")
				}
			}
			t.Cleanup(func() { launchExecProcess = oldExec })

			execArgs := []string{"--root", session, "--handle", "claude", "--nonce", nonce, "--target", provider, "--", provider, "--settings", launch.StartupSignalPlaceholder}
			if tc.startupHold {
				err = Run(append([]string{"__launch-exec"}, execArgs...), "test")
			} else {
				err = runLaunchExec(execArgs)
			}
			tc.check(t, err, execCalled, gotArgv, provider)

			loaded, err := launch.LoadExecutionTicket(root, "claude")
			if err != nil || loaded.State != launch.ExecutionSpawnAttempted || loaded.Reason != "spawn_failed" {
				t.Fatalf("ticket after exec/argv failure = %+v, %v", loaded, err)
			}
		})
	}
}
