package launch

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExecutionLockRecordAndRemoteLiveness(t *testing.T) {
	f := newExecutionFixture(t)
	nonce := "55555555-5555-4555-8555-555555555555"
	lease, err := AcquireLease(f.root, nonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("claude"); err != nil {
		t.Fatal(err)
	}
	ticket := mustExecutionTicket(t, f, nonce)
	if err := WriteExecutionTicket(f.root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := WriteConversation(f.root, lease, ConversationRecord{
		Version: ConversationVersion, Handle: "claude", State: CapturePending, LaunchNonce: nonce,
	}); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	envelope := ExecutionEnvelope{
		Cwd: f.cwd, AMQExecutable: f.amq, ProviderExecutable: f.provider,
		TargetArgv: ticket.TargetArgv, Environment: []string{"LANG=C"},
	}
	capability, err := AcquireExecutionLock(f.root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = capability.Close() }()
	envelope.ExecutionLock = capability
	prepared, err := PrepareExecution(f.root, "claude", nonce, envelope)
	if err != nil {
		t.Fatal(err)
	}
	current, err := currentHolder()
	if err != nil {
		t.Fatal(err)
	}
	local := prepared
	local.ExecutionProcess = &HolderIdentity{PID: 2147483647, ProcessStart: "dead-start", BootID: current.BootID, PIDNamespace: current.PIDNamespace}
	if state, reason := InspectSeatExecutionGone(f.root, local); state != LeaseStale {
		t.Fatalf("held lock changed local process result to %q (%s), want %q", state, reason, LeaseStale)
	}
	stored, err := LoadExecutionTicket(f.root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	if stored.ExecutionLock == nil || stored.ExecutionLock.Path != "claude.lock" {
		t.Fatalf("stored execution lock = %+v, want claude.lock", stored.ExecutionLock)
	}
	remote := prepared
	remote.ExecutionProcess.PIDNamespace = "foreign-container"
	if state, reason := InspectSeatExecutionGone(f.root, remote); state != LeaseValid {
		t.Fatalf("held remote lock state = %q (%s), want %q", state, reason, LeaseValid)
	}
	if duplicate, err := AcquireExecutionLock(f.root, "claude"); err == nil {
		_ = duplicate.Close()
		t.Fatal("second acquisition succeeded while the execution lock was held")
	}
	if err := capability.Close(); err != nil {
		t.Fatal(err)
	}
	if state, reason := InspectSeatExecutionGone(f.root, remote); state != LeaseStale {
		t.Fatalf("released remote lock state = %q (%s), want %q", state, reason, LeaseStale)
	}
}

// Regression: cxgm.3 review fixed point 2; a replacement lock inode was
// accepted as the ticket's lock and a live seat could be declared gone.
func TestExecutionLockReplacementIsUnverified(t *testing.T) {
	f, capability, ticket := writeLockOnlyTicket(t, ClaudeProvider)
	if err := capability.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.root.Base(), executionDirectory, ticket.ExecutionLock.Path)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	replacement, err := f.root.OpenLockFile(executionDirectory, ticket.ExecutionLock.Path, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := replacement.Close(); err != nil {
		t.Fatal(err)
	}
	ticket.ExecutionProcess = &HolderIdentity{PID: 1, PIDNamespace: "foreign-container", BootID: previousRebootBootID, ProcessStart: "foreign start"}
	state, reason := InspectSeatExecutionGone(f.root, ticket)
	if state != LeaseUnverified {
		t.Fatalf("replacement lock state = %q (%s), want %q", state, reason, LeaseUnverified)
	}
}

// Regression: cxgm.3 review fixed point 3; unmeasured Grok inherited a lock
// that its process lifetime could not substantiate.
func TestExecutionLockSkipsUnmeasuredGrok(t *testing.T) {
	_, capability, ticket := writeLockOnlyTicket(t, GrokProvider)
	if capability != nil {
		_ = capability.Close()
	}
	if ticket.ExecutionLock != nil {
		t.Fatalf("Grok execution lock = %+v, want none", ticket.ExecutionLock)
	}
}

func writeLockOnlyTicket(t *testing.T, provider string) (executionFixture, *ExecutionLock, ExecutionTicket) {
	t.Helper()
	f := newExecutionFixture(t)
	nonce := "55555555-5555-4555-8555-555555555555"
	ticket := mustExecutionTicket(t, f, nonce)
	ticket.Provider = provider
	lease, err := AcquireLease(f.root, nonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("claude"); err != nil {
		t.Fatal(err)
	}
	if err := WriteExecutionTicket(f.root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	capability, err := AcquireExecutionLock(f.root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bindExecutionLock(f.root, lease, ticket, capability); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	stored, err := LoadExecutionTicket(f.root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	return f, capability, stored
}

// agent-message-queue-cxgm.3: reboot resume treated a seat in another PID
// namespace as gone and allowed a second container to start the same team.
func TestInspectRebootRefusesLegacyForeignNamespaceSeat(t *testing.T) {
	previous := previousRebootBootID
	f := newGhosttyRecoveryFixture(t, "first")
	setGhosttyRebootHolder(t, f, &previous, "previous process start")
	ticket, err := LoadExecutionTicket(f.request.Root, "first")
	if err != nil {
		t.Fatal(err)
	}
	ticket.GhosttySeat.Holder.PIDNamespace = "foreign-container"
	lease, err := AcquireLease(f.request.Root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("first"); err != nil {
		t.Fatal(err)
	}
	if err := WriteExecutionTicket(f.request.Root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	f.closeSeatTerminal(t, "first")

	state := InspectReboot(f.request.Root, f.request.HostIdentity, f.request.Backends)
	if state.Status != "action_required" || state.Reason != "seat_live_or_unverified" {
		t.Fatalf("InspectReboot() = %+v, want foreign legacy seat refusal", state)
	}
}
