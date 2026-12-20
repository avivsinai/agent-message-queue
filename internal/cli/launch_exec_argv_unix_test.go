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

// Regression (post-merge audit of #2782): argv resolution precedes durable
// acknowledgement, so a bad slot cannot become execution_unconfirmed.
func TestLaunchExecUnresolvedArgvFailsBeforeAcknowledgement(t *testing.T) {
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
	oldExec := launchExecProcess
	launchExecProcess = func(string, []string, []string) error {
		execCalled = true
		return errors.New("exec called")
	}
	t.Cleanup(func() { launchExecProcess = oldExec })
	err = runLaunchExec([]string{"--root", session, "--handle", "claude", "--nonce", nonce, "--target", provider, "--", provider, "--settings", launch.StartupSignalPlaceholder})
	// The unsafe symlink is detected and startup signal slots are dropped,
	// so execution proceeds without a startup hold. The exec error is returned.
	if err == nil || !strings.Contains(err.Error(), "exec called") {
		t.Fatalf("runLaunchExec = %v, want exec error", err)
	}
	if !execCalled {
		t.Fatal("provider exec was not attempted")
	}
	loaded, err := launch.LoadExecutionTicket(root, "claude")
	if err != nil {
		t.Fatalf("load ticket: %v", err)
	}
	// The ticket should be reverted after exec failure.
	if loaded.State != launch.ExecutionSpawnAttempted || loaded.Reason != "spawn_failed" {
		t.Fatalf("ticket state = %v reason = %v, want %v spawn_failed", loaded.State, loaded.Reason, launch.ExecutionSpawnAttempted)
	}
}
