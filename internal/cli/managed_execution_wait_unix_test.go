//go:build darwin || linux

package cli

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// Seen on a live Rex server after amq launch --plan: the replacement pane of a
// seat replace started before its ticket was written and refused to run.
func TestManagedExecutionGuardWaitsForTicketUnderItsLaunchLease(t *testing.T) {
	project, _ := launchCLIFixture(t, "demo")
	root := filepath.Join(project, defaultCoopRoot, "demo")
	if err := fsq.EnsureAgentDirs(root, "claude"); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pinned.Close() }()
	const nonce = "019c5a10-75d8-7eef-8db7-5ee77f70eabb"
	lease, err := launch.AcquireLease(pinned, nonce)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lease.Release() }()
	if err := lease.LockHandles("claude"); err != nil {
		t.Fatal(err)
	}
	provider := writeExecutableScriptForTest(t, "claude", "#!/bin/sh\n")
	ticket, err := launch.NewExecutionTicket(launch.ExecutionTicketRequest{
		Handle: "claude", LaunchNonce: nonce, Mode: launch.AdapterModeMint, Provider: "claude",
		Backend: launch.LauncherRex, Profile: launch.RexProfile().Identity(), ProjectRoot: project, SessionRoot: root, Cwd: project,
		ProviderExecutable: provider, AMQExecutable: writeExecutableScriptForTest(t, "amq", "#!/bin/sh\n"),
		TargetArgv: []string{provider}, State: launch.ExecutionPending,
	})
	if err != nil {
		t.Fatal(err)
	}
	written := make(chan error, 1)
	go func() {
		time.Sleep(100 * time.Millisecond)
		written <- launch.WriteExecutionTicket(pinned, lease, ticket)
	}()
	guard, err := acquireManagedExecutionGuard(root, "claude", nonce, nil)
	if writeErr := <-written; writeErr != nil {
		t.Fatal(writeErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	_ = guard.Close()
}
