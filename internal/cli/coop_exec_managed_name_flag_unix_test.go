//go:build darwin || linux

package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// A managed seat with a declared wrapper was refused when the wrapper's own
// args held "--" (the name-flag scan stopped at it) or "-n" (the scan took it
// for the provider's name flag). The refusal reads the provider's argv from
// the execution ticket, never the joined command line.
func TestManagedCoopExecNameCheckReadsProviderArgsNotWrapperArgs(t *testing.T) {
	for _, test := range []struct {
		name        string
		wrapperArgs []string
		wantRefusal bool
	}{
		{name: "wrapper args end with separator", wrapperArgs: []string{"--"}},
		{name: "wrapper args hold name-like flag", wrapperArgs: []string{"-n", "10"}},
		{name: "no name in provider args is still refused", wrapperArgs: []string{}, wantRefusal: true},
		{name: "wrapper name-like flag is not the name flag", wrapperArgs: []string{"-n", "10"}, wantRefusal: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			project := t.TempDir()
			session := filepath.Join(project, "session")
			if err := fsq.EnsureRootDirs(session); err != nil {
				t.Fatal(err)
			}
			provider := launch.ClaudeProvider
			if err := fsq.EnsureAgentDirs(session, provider); err != nil {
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
			amqExecutable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			nonce := "72727272-7272-4272-8272-727272727272"
			options := &launch.PrepareExecutionOptions{WakeMode: "disabled", AuditReason: "test", Named: true}
			lease, err := launch.AcquireLease(root, nonce)
			if err != nil {
				t.Fatal(err)
			}
			if err := lease.LockHandles(provider); err != nil {
				t.Fatal(err)
			}
			wrapper := filepath.Join(t.TempDir(), "wrap")
			if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexec \"$@\"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			// The launch plan declares the name, so the provider argv the
			// ticket stores carries --name after the wrapper prefix.
			providerArgs := []string{"/usr/bin/true"}
			if !test.wantRefusal {
				providerArgs = append(providerArgs, "--name", "session/claude")
			}
			targetArgv := append(append(append([]string{wrapper}, test.wrapperArgs...), providerArgs[:1]...), providerArgs[1:]...)
			ticket, err := launch.NewExecutionTicket(launch.ExecutionTicketRequest{
				Handle: provider, LaunchNonce: nonce, Mode: launch.AdapterModeMint,
				Provider:    provider,
				ProjectRoot: project, SessionRoot: session, Cwd: project,
				ProviderExecutable: "/usr/bin/true", AMQExecutable: amqExecutable,
				TargetArgv: targetArgv, Execution: options,
				Wrapper: &launch.Wrapper{Executable: wrapper, Args: test.wrapperArgs},
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := launch.WriteExecutionTicket(root, lease, ticket); err != nil {
				t.Fatal(err)
			}
			if err := launch.WriteConversation(root, lease, launch.ConversationRecord{
				Version: launch.ConversationVersion, Handle: provider, State: launch.CapturePending, LaunchNonce: nonce,
			}); err != nil {
				t.Fatal(err)
			}
			if err := lease.Release(); err != nil {
				t.Fatal(err)
			}

			oldCWD, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chdir(project); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chdir(oldCWD) })
			t.Setenv(launch.InternalLaunchNonceEnv, nonce)
			self := os.Getpid()
			owner := wakeOwner{PID: self, ProcessStart: "12345", BootID: "11111111-1111-1111-1111-111111111111", SessionID: 99}
			stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
				return wakeProcessInfo{PID: pid, Running: pid == self, StartToken: owner.ProcessStart, BootID: owner.BootID}
			})
			stubWakeProcessSID(t, func(int) (int, error) { return owner.SessionID, nil })
			sentinel := errors.New("exec sentinel")
			oldExec := coopExecProcess
			coopExecProcess = func(string, []string, []string) error { return sentinel }
			t.Cleanup(func() { coopExecProcess = oldExec })
			t.Setenv("TERM", "xterm-256color")
			// The emitted pane command: the wrapper executable, coop exec's
			// separator, then the wrapper args and the provider argv.
			err = runCoopExec(append(append([]string{
				"--root", session, "--me", provider, "--no-wake",
				"--managed-no-wake-reason", "test", "--named", wrapper, "--",
			}, test.wrapperArgs...), providerArgs...))
			if test.wantRefusal {
				if err == nil || GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "--named is not supported under a managed launch") {
					t.Fatalf("unnamed managed seat error = %v, want the --named refusal", err)
				}
				return
			}
			if !errors.Is(err, sentinel) {
				t.Fatalf("wrapped managed seat error = %v, want exec sentinel", err)
			}
		})
	}
}
