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

// Regression (#2796 review): with no Startup hold, a leftover unsafe slot
// must be dropped before final argv resolution, never inspected or exec'd.
func TestLaunchExecWithoutStartupHoldDropsUnsafeLeftoverSlot(t *testing.T) {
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
	nonce := "abababab-abab-4bab-8bab-abababababab"
	targetArgv := []string{provider, "--settings", launch.StartupSignalPlaceholder}
	ticket, err := launch.NewExecutionTicket(launch.ExecutionTicketRequest{
		Handle: "claude", LaunchNonce: nonce, Mode: launch.AdapterModeMint,
		Provider: launch.ClaudeProvider, ConversationID: nonce,
		ProjectRoot: project, SessionRoot: session, Cwd: project,
		ProviderExecutable: provider, AMQExecutable: amq, TargetArgv: targetArgv,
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
	launchExecProcess = func(_ string, argv []string, _ []string) error {
		execCalled = true
		gotArgv = append([]string(nil), argv...)
		return errors.New("stop before exec")
	}
	t.Cleanup(func() { launchExecProcess = oldExec })
	err = runLaunchExec([]string{"--root", session, "--handle", "claude", "--nonce", nonce, "--target", provider, "--", provider, "--settings", launch.StartupSignalPlaceholder})
	if !execCalled || !strings.Contains(err.Error(), "stop before exec") || strings.Join(gotArgv, " ") != provider {
		t.Fatalf("dropped startup argv = %q, exec=%v err=%v", gotArgv, execCalled, err)
	}
	loaded, err := launch.LoadExecutionTicket(root, "claude")
	if err != nil || loaded.State != launch.ExecutionSpawnAttempted || loaded.Reason != "spawn_failed" {
		t.Fatalf("ticket after exec failure = %+v, %v", loaded, err)
	}
}

// Regression (#2796 review N2): a recorded argv failure reaches the CLI as
// exit 1; recording failures remain action-required inside FailExecutionArgv.
func TestLaunchExecRecordedArgvFailureExitsOne(t *testing.T) {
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
	nonce := "cdcdcdcd-cdcd-4dcd-8dcd-cdcdcdcdcdcd"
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
	oldExec := launchExecProcess
	launchExecProcess = func(string, []string, []string) error {
		t.Fatal("exec must not run after argv resolution failure")
		return nil
	}
	t.Cleanup(func() { launchExecProcess = oldExec })
	err = Run([]string{"__launch-exec", "--root", session, "--handle", "claude", "--nonce", nonce, "--target", provider, "--", provider, "--settings", launch.StartupSignalPlaceholder}, "test")
	if err == nil || !strings.Contains(err.Error(), "startup_signal_file_unsafe") || GetExitCode(err) != 1 {
		t.Fatalf("argv failure = %v, exit=%d, want exit 1", err, GetExitCode(err))
	}
	loaded, err := launch.LoadExecutionTicket(root, "claude")
	if err != nil || loaded.State != launch.ExecutionSpawnAttempted || loaded.Reason != "spawn_failed" {
		t.Fatalf("recorded argv failure = %+v, %v", loaded, err)
	}
}
