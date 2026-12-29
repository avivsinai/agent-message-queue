package launch

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const executionLockNonce = "55555555-5555-4555-8555-555555555555"

// absentLayoutBackend proves that the recorded layout is gone.
type absentLayoutBackend struct{ *reconcileBackend }

func (absentLayoutBackend) VerifyTerminalsAbsent(context.Context, BindingRecord) error { return nil }

// startLockedSeat runs the launch wrapper's steps for seat claude up to its
// exec and returns the lifetime lock that the program would inherit.
func startLockedSeat(t *testing.T, f executionFixture) *ExecutionLock {
	t.Helper()
	lease, err := AcquireLease(f.root, executionLockNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("claude"); err != nil {
		t.Fatal(err)
	}
	ticket := mustExecutionTicket(t, f, executionLockNonce)
	if err := WriteExecutionTicket(f.root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := WriteConversation(f.root, lease, ConversationRecord{
		Version: ConversationVersion, Handle: "claude", State: CapturePending, LaunchNonce: executionLockNonce,
	}); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	held, err := AcquireExecutionLock(f.root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })
	if _, err := PrepareExecution(f.root, "claude", executionLockNonce, ExecutionEnvelope{
		Cwd: f.cwd, AMQExecutable: f.amq, ProviderExecutable: f.provider,
		TargetArgv: ticket.TargetArgv, Environment: []string{"LANG=C"}, ExecutionLock: held,
	}); err != nil {
		t.Fatal(err)
	}
	return held
}

// recordSeatProcess makes the ticket of seat claude name an ended process of
// this boot, in this pid namespace or in another container's.
func recordSeatProcess(t *testing.T, f executionFixture, container bool) {
	t.Helper()
	holder, err := currentHolder()
	if err != nil {
		t.Fatal(err)
	}
	holder.PID, holder.ProcessStart, holder.PIDNamespace = 2147483647, "ended", pidNamespace()
	if container {
		holder.PIDNamespace = "another-container"
	}
	ticket, err := LoadExecutionTicket(f.root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	ticket.ExecutionProcess = &holder
	writeSeatTicket(t, f, ticket)
}

func writeSeatTicket(t *testing.T, f executionFixture, ticket ExecutionTicket) {
	t.Helper()
	raw, err := json.Marshal(ticket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.root.WriteFileAtomic(executionDirectory, "claude.json", raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// inspectLockedTeam inspects a team of handles whose layout was created on boot
// and is gone. An empty boot is the current one.
func inspectLockedTeam(t *testing.T, f executionFixture, boot string, handles ...string) RebootState {
	t.Helper()
	backend := absentLayoutBackend{&reconcileBackend{name: "test", inspect: InspectAbsent}}
	holder, err := currentHolder()
	if err != nil {
		t.Fatal(err)
	}
	if boot == "" {
		boot = holder.BootID
	}
	binding := validBinding()
	binding.Backend, binding.HostIdentity, binding.BootID = "test", "host:test", boot
	binding.LaunchNonce = executionLockNonce
	binding.Resources.Resources = []ResourceIdentity{{OpaqueID: "session:test"}}
	for _, handle := range handles {
		binding.Resources.Resources = append(binding.Resources.Resources, ResourceIdentity{OpaqueID: "pane:" + handle, Agent: handle})
	}
	lease, err := AcquireLease(f.root, executionLockNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteBinding(f.root, lease, binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	return InspectReboot(f.root, "host:test", map[string]Backend{"test": backend})
}

// A team that another container started comes back only after the kernel freed
// the lifetime lock of its seat.
func TestTeamOfAnotherContainerWaitsForItsLock(t *testing.T) {
	f := newExecutionFixture(t)
	held := startLockedSeat(t, f)
	recordSeatProcess(t, f, true)
	if state := inspectLockedTeam(t, f, "", "claude"); state.Reason != "seat_live_or_unverified" || !strings.Contains(state.Remedy, "Seat claude still runs in another container or host") {
		t.Fatalf("held lock = %+v, want the running seat named", state)
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	if state := inspectLockedTeam(t, f, "", "claude"); state.Status != "eligible" {
		t.Fatalf("free lock = %+v, want eligible", state)
	}
}

// Review of the first cut: a proven end of one seat let a bound seat without a
// ticket pass, so its team could start twice.
func TestTeamNeedsProofForEachBoundSeat(t *testing.T) {
	f := newExecutionFixture(t)
	held := startLockedSeat(t, f)
	recordSeatProcess(t, f, true)
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	state := inspectLockedTeam(t, f, previousRebootBootID, "claude", "second")
	if state.Reason != "seat_live_or_unverified" || !strings.Contains(state.Remedy, "Seat second ") {
		t.Fatalf("missing ticket = %+v, want a refusal that names second", state)
	}
}

// Review of the first cut: a recorded lock turned a layout closed on this
// computer into one from an earlier boot.
func TestLockChangesNothingInItsOwnBootAndNamespace(t *testing.T) {
	f := newExecutionFixture(t)
	held := startLockedSeat(t, f)
	recordSeatProcess(t, f, false)
	for _, name := range []string{"held by a surviving child", "free"} {
		if state := inspectLockedTeam(t, f, "", "claude"); state.Reason != "layout_absent_same_boot" {
			t.Errorf("lock %s = %+v, want layout_absent_same_boot", name, state)
		}
		_ = held.Close()
	}
}

// Review of the second cut: after a reboot of the same computer, a seat whose
// ticket recorded no process made its team refuse for ever.
func TestRebootOfThisMachineEndsASeatWithoutARecordedProcess(t *testing.T) {
	if containerNamespace(pidNamespace()) {
		t.Skip("needs the machine's own pid namespace")
	}
	f := newExecutionFixture(t)
	ticket := mustExecutionTicket(t, f, executionLockNonce)
	ticket.State, ticket.Reason = ExecutionAcknowledged, "provider_exec"
	writeSeatTicket(t, f, ticket)
	if state := inspectLockedTeam(t, f, previousRebootBootID, "claude"); state.Status != "eligible" {
		t.Fatalf("seat without a recorded process = %+v, want eligible", state)
	}
}

// Review of the design: Grok is not known to keep the inherited file open, so
// its free lock would prove nothing.
func TestGrokSeatRecordsNoLock(t *testing.T) {
	f := newExecutionFixture(t)
	ticket := mustExecutionTicket(t, f, executionLockNonce)
	ticket.Provider = GrokProvider
	writeSeatTicket(t, f, ticket)
	if held, err := AcquireExecutionLock(f.root, "claude"); held != nil || err != nil {
		_ = held.Close()
		t.Fatalf("Grok lock = %v, %v; want none", held, err)
	}
}

// Review of the first cut: a surviving child of the last program kept the
// exclusive lock and blocked the next start of its seat on the same computer.
func TestNextSeatStartsWhileAChildHoldsTheLock(t *testing.T) {
	f := newExecutionFixture(t)
	_ = startLockedSeat(t, f)
	next, err := AcquireExecutionLock(f.root, "claude")
	if err != nil {
		t.Fatalf("next start = %v, want a second holder", err)
	}
	_ = next.Close()
}

// Review of the first cut: a free lock file that is not the recorded one
// proves nothing. The original is moved aside, because Linux gives the inode
// of a removed file to the next one.
func TestReplacedLockFileProvesNothing(t *testing.T) {
	f := newExecutionFixture(t)
	_ = startLockedSeat(t, f)
	recordSeatProcess(t, f, true)
	path := filepath.Join(f.session, executionDirectory, "claude.lock")
	if err := os.Rename(path, filepath.Join(f.project, "original.lock")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if state := inspectLockedTeam(t, f, "", "claude"); state.Reason != "seat_live_or_unverified" || !strings.Contains(state.Remedy, "not the file that the launch recorded") {
		t.Fatalf("replaced lock = %+v, want a refusal", state)
	}
}

// Review of the first cut: a recreated layout skipped the check when its
// binding was gone, so a live seat of another container got a second team.
func TestLaunchWithoutBindingRefusesALiveSeatElsewhere(t *testing.T) {
	f := newExecutionFixture(t)
	held := startLockedSeat(t, f)
	recordSeatProcess(t, f, true)
	request := ReconcileRequest{Root: f.root, Launcher: "test", Backends: map[string]Backend{"test": &reconcileBackend{name: "test"}}}
	launch := func() (bool, ReconcileResult) {
		t.Helper()
		result := ReconcileResult{Agents: make([]AgentReconcileResult, 1)}
		planned := []plannedAgent{{plan: AgentPlan{Handle: "claude"}}}
		var reported bool
		_, _, _, create, err := chooseReconcileBackend(&request, nil, planned, BindingRecord{}, false, false, true, &result, &reported)
		if err != nil {
			t.Fatal(err)
		}
		return create, result
	}
	if create, result := launch(); create || result.Reason != "seat_live_or_unverified" {
		t.Fatalf("live seat = create %v, %+v; want a refusal", create, result)
	}
	_ = held.Close()
	if create, result := launch(); !create {
		t.Fatalf("ended seat = %+v, want a create", result)
	}
}

// Review of the first cut: the lock file that a closed session keeps made the
// two-host move and a team declaration refuse that session for ever.
func TestClosedSessionKeepsItsLockFile(t *testing.T) {
	f := newExecutionFixture(t)
	held := startLockedSeat(t, f)
	recordSeatProcess(t, f, false)
	_ = held.Close()
	if err := InspectClosedResidue(f.root); err != nil && strings.Contains(err.Error(), "unexpected launch residue") {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(f.session, executionDirectory, "claude.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(f.session, conversationDir, "claude.json")); err != nil {
		t.Fatal(err)
	}
	lease, err := AcquireDeclarationLease(f.root, executionLockNonce)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lease.Release() }()
	if err := CheckDeclarationRecovery(f.root, lease, "session"); err != nil {
		t.Fatal(err)
	}
}

// Review of the first cut: a seat recovery compares the ticket it sent with the
// acknowledged one, and refused each replacement that recorded its lock.
func TestAcknowledgedReplacementMayRecordItsLock(t *testing.T) {
	f := newExecutionFixture(t)
	sent := mustExecutionTicket(t, f, executionLockNonce)
	_ = startLockedSeat(t, f)
	acknowledged, err := LoadExecutionTicket(f.root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	accepted, ok := acceptExecAcknowledgement(sent, acknowledged, *acknowledged.ExecutionProcess)
	if !ok || accepted.ExecutionLock == "" || accepted.ExecutionLock != acknowledged.ExecutionLock {
		t.Fatalf("accepted = %v, lock %q, want %q", ok, accepted.ExecutionLock, acknowledged.ExecutionLock)
	}
}
