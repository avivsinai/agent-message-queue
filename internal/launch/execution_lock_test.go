package launch

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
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
	if _, err := f.root.WriteFileAtomic(executionDirectory, ticket.Handle+".json", raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// inspectLockedTeam inspects a team of handles whose layout was created on boot
// and is gone. An empty boot is the current one.
func inspectLockedTeam(t *testing.T, f executionFixture, boot string, handles ...string) RebootState {
	t.Helper()
	return inspectLockedTeamWithOptions(t, f, boot, RebootInspectOptions{}, handles...)
}

func inspectLockedTeamWithOptions(t *testing.T, f executionFixture, boot string, options RebootInspectOptions, handles ...string) RebootState {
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
	return InspectRebootWithOptions(f.root, "host:test", map[string]Backend{"test": backend}, options)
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
	ticket, err := LoadExecutionTicket(f.root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	holder, err := currentHolder()
	if err != nil {
		t.Fatal(err)
	}
	holder = LocalHolder(holder.PID, holder.ProcessStart, holder.BootID)
	ticket.ExecutionProcess = &holder
	writeSeatTicket(t, f, ticket)
	if state := inspectLockedTeam(t, f, "", "claude"); state.Reason != "layout_absent_same_boot" {
		t.Errorf("live seat = %+v, want layout_absent_same_boot", state)
	}
	options := RebootInspectOptions{AllowSameBoot: true}
	backends := map[string]Backend{"test": absentLayoutBackend{&reconcileBackend{name: "test", inspect: InspectAbsent}}}
	if state := InspectRebootWithOptions(f.root, "host:test", backends, options); state.Reason != "seat_live_or_unverified" {
		t.Errorf("opt-in live seat = %+v, want seat_live_or_unverified", state)
	}
	// Review finding: a surviving child may hold the lock after the recorded process ended.
	recordSeatProcess(t, f, false)
	if state := InspectRebootWithOptions(f.root, "host:test", backends, options); state.Status != "eligible" {
		t.Errorf("held lock with ended recorded process = %+v, want eligible", state)
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	recordSeatProcess(t, f, false)
	if state := inspectLockedTeam(t, f, "", "claude"); state.Reason != "layout_absent_same_boot" {
		t.Errorf("ended seat = %+v, want layout_absent_same_boot", state)
	}
	if state := InspectRebootWithOptions(f.root, "host:test", backends, options); state.Status != "eligible" || state.Reason != "same_boot_layout_absent" {
		t.Errorf("opt-in ended seat = %+v, want same-boot recovery", state)
	}
}

// Review of #3117: two containers with one host identity share a volume. While
// the first seat was pending, the second launch dropped its held lock and
// started a second team.
func TestPendingStartWithAHeldLockRefusesASecondTeam(t *testing.T) {
	f := newExecutionFixture(t)
	held := startLockedSeat(t, f)
	ticket, err := LoadExecutionTicket(f.root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	ticket.State, ticket.Reason = ExecutionPending, ""
	ticket.ProviderProcess, ticket.ExecutionProcess = nil, nil
	writeSeatTicket(t, f, ticket)
	planned := []plannedAgent{{plan: AgentPlan{Handle: "claude"}}}
	for _, needProof := range []bool{false, true} {
		result := ReconcileResult{Agents: make([]AgentReconcileResult, 1)}
		if !refuseSecondTeam(f.root, nil, planned, false, needProof, &result) || !strings.Contains(result.Detail, "Seat claude is still starting here or in another container") {
			t.Fatalf("held pending start, needProof %v = %+v; want a refusal", needProof, result)
		}
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	for _, needProof := range []bool{false, true} {
		result := ReconcileResult{Agents: make([]AgentReconcileResult, 1)}
		if refuseSecondTeam(f.root, nil, planned, false, needProof, &result) {
			t.Fatalf("ended pending start, needProof %v = %+v; want no refusal", needProof, result)
		}
	}
}

// Review of #3117: a start that never ran kept its lock record, so a child of
// an earlier run that held the shared lock made each later launch refuse.
func TestStartThatNeverRanDoesNotHoldItsSeatLock(t *testing.T) {
	// Each start takes its own holder, fails, and returns that holder.
	for _, row := range []struct {
		name, handle string
		start        func(*testing.T, executionFixture) *ExecutionLock
	}{
		{"capture exec failure", "claude", failCaptureExec},
		{"refused daemon resume", "codex", refuseDaemonResume},
		{"acknowledged mint argv failure", "claude", failAcknowledgedMint},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newExecutionFixture(t)
			wrapper := row.start(t, f)
			if err := wrapper.Close(); err != nil {
				t.Fatal(err)
			}
			result := ReconcileResult{Agents: make([]AgentReconcileResult, 1)}
			if refuseSecondTeam(f.root, nil, []plannedAgent{{plan: AgentPlan{Handle: row.handle}}}, false, true, &result) {
				t.Errorf("failed start = %+v; want no refusal", result)
			}
			binding := validBinding()
			binding.Resources.Resources = []ResourceIdentity{{OpaqueID: "pane:" + row.handle, Agent: row.handle}}
			if seat := inspectTeamEnd(f.root, &binding, true, row.handle).unproven; seat != nil {
				t.Errorf("foreign team = %+v; want the seat proven ended", *seat)
			}
		})
	}
}

func failCaptureExec(t *testing.T, f executionFixture) *ExecutionLock {
	t.Helper()
	lease, err := AcquireLease(f.root, executionLockNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("claude"); err != nil {
		t.Fatal(err)
	}
	ticket, err := NewExecutionTicket(ExecutionTicketRequest{
		Handle: "claude", LaunchNonce: executionLockNonce, Mode: AdapterModeCapture, Provider: CodexProvider,
		ProjectRoot: f.project, SessionRoot: f.session, Cwd: f.cwd,
		ProviderExecutable: f.provider, AMQExecutable: f.amq,
		TargetArgv: []string{f.provider}, TargetEnv: map[string]string{"LANG": "C"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteExecutionTicket(f.root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	_ = openSeatLock(t, f, "claude") // a child of an earlier run keeps the shared lock
	wrapper := openSeatLock(t, f, "claude")
	if _, err := PrepareExecution(f.root, "claude", executionLockNonce, ExecutionEnvelope{
		Cwd: f.cwd, AMQExecutable: f.amq, ProviderExecutable: f.provider,
		TargetArgv: ticket.TargetArgv, Environment: []string{"LANG=C"}, ExecutionLock: wrapper,
	}); err != nil {
		t.Fatal(err)
	}
	if err := RevertExecution(f.root, "claude", executionLockNonce); err != nil {
		t.Fatal(err)
	}
	return wrapper
}

// A Codex daemon resume stays pending while its thread is verified.
func refuseDaemonResume(t *testing.T, f executionFixture) *ExecutionLock {
	t.Helper()
	ticket, envelope := seedPendingCodexDaemonExecution(t, f, executionLockNonce)
	ticket.TargetArgv[ticket.DynamicArgv[0].Index] = testConversationID
	ticket.ConversationID = testConversationID
	envelope.TargetArgv = ticket.TargetArgv
	if !CodexDaemonResume(ticket) {
		t.Fatalf("ticket = %+v; want a daemon resume", ticket)
	}
	lease, err := AcquireLease(f.root, executionLockNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("codex"); err != nil {
		t.Fatal(err)
	}
	if err := WriteExecutionTicket(f.root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	_ = openSeatLock(t, f, "codex") // a child of an earlier run keeps the shared lock
	envelope.ExecutionLock = openSeatLock(t, f, "codex")
	envelope.AcquireIdentity = func(ExecutionTicket) (CaptureEvidence, error) {
		return CaptureEvidence{}, ErrIdentityNotRequested
	}
	envelope.RecordIdentity = func(ExecutionTicket) error { return nil }
	if _, err := PrepareExecution(f.root, "codex", executionLockNonce, envelope); !errors.Is(err, ErrIdentityNotRequested) {
		t.Fatalf("prepare = %v, want a refused verification", err)
	}
	return envelope.ExecutionLock
}

func failAcknowledgedMint(t *testing.T, f executionFixture) *ExecutionLock {
	t.Helper()
	wrapper := startLockedSeat(t, f)
	_ = openSeatLock(t, f, "claude") // a child of an earlier run keeps the shared lock
	if err := FailExecutionArgv(f.root, "claude", executionLockNonce, errors.New("argv")); err != nil {
		t.Fatal(err)
	}
	return wrapper
}

// openSeatLock opens one more shared holder of the seat's lifetime lock.
func openSeatLock(t *testing.T, f executionFixture, handle string) *ExecutionLock {
	t.Helper()
	held, err := AcquireExecutionLock(f.root, handle)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })
	return held
}

func writeSameBootTicketState(t *testing.T, f executionFixture, handle, state string, holder HolderIdentity) {
	t.Helper()
	// Review finding: execution holders need the Linux namespace that lease holders omit.
	holder = LocalHolder(holder.PID, holder.ProcessStart, holder.BootID)
	if state == "missing" {
		return
	}
	if state == "unreadable" {
		if _, err := f.root.WriteFileAtomic(executionDirectory, handle+".json", []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	ticket := mustExecutionTicket(t, f, executionLockNonce)
	ticket.Handle, ticket.State, ticket.Reason = handle, ExecutionAcknowledged, "provider_exec"
	ticket.ProviderProcess = nil
	if state == "ended" {
		holder.PID, holder.ProcessStart = 2147483647, "ended"
	}
	ticket.ExecutionProcess = &holder
	if ticket.TmuxPane != nil {
		ticket.TmuxPane.Exec = holder
	}
	writeSeatTicket(t, f, ticket)
}

// Review finding: same-boot recovery treated unverified and missing seats as ended.
func TestSameBootRequiresProofForEveryBoundSeat(t *testing.T) {
	holder, err := currentHolder()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, first, second string
		eligible            bool
	}{
		{name: "ended and unverified", first: "ended", second: "unverified"},
		{name: "ended and unreadable", first: "ended", second: "unreadable"},
		{name: "ended and missing", first: "ended", second: "missing"},
		{name: "unreadable and missing", first: "unreadable", second: "missing"},
		{name: "missing and missing", first: "missing", second: "missing"},
		{name: "ended and ended", first: "ended", second: "ended", eligible: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newExecutionFixture(t)
			secondHolder := holder
			if tc.second == "unverified" {
				// Review finding: the old row kept a readable start token and was live, not unverified.
				command := exec.Command("sleep", "30")
				if err := command.Start(); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					_ = command.Process.Kill()
					_, _ = command.Process.Wait()
				})
				secondHolder, err = HolderOf(command.Process.Pid)
				if err != nil {
					t.Fatal(err)
				}
				previous := inspectProcess
				inspectProcess = func(pid int) processInfo {
					info := previous(pid)
					if pid == secondHolder.PID {
						info.StartToken = ""
						info.InspectError = errors.New("start time unavailable")
					}
					return info
				}
				t.Cleanup(func() { inspectProcess = previous })
			}
			writeSameBootTicketState(t, f, "claude", tc.first, holder)
			writeSameBootTicketState(t, f, "second", tc.second, secondHolder)
			state := inspectLockedTeamWithOptions(t, f, "", RebootInspectOptions{AllowSameBoot: true}, "claude", "second")
			if tc.eligible {
				if state.Status != "eligible" || !strings.Contains(state.Remedy, "amq launch resume --all --same-boot") {
					t.Fatalf("ended team = %+v", state)
				}
				return
			}
			if state.Status != "action_required" || state.Reason != "seat_live_or_unverified" {
				t.Fatalf("unproven team = %+v", state)
			}
			if strings.Contains(state.Remedy, "no execution ticket") {
				if !strings.Contains(state.Remedy, "--resume-only") {
					t.Fatalf("missing-ticket route = %+v", state)
				}
			} else if !strings.Contains(state.Remedy, "on this computer") {
				t.Fatalf("unproven-seat remedy = %+v", state)
			}
			if tc.second == "unverified" && (!strings.Contains(state.Remedy, "Seat second may still run on this computer") || !strings.Contains(state.Remedy, "start time unavailable")) {
				t.Fatalf("unverified seat remedy = %q", state.Remedy)
			}
		})
	}
}

// Review finding: a local live seat must not change previous-boot error precedence.
func TestPreviousBootRefusalPrecedenceStaysUnchanged(t *testing.T) {
	f := newExecutionFixture(t)
	if _, err := f.root.WriteFileAtomic(executionDirectory, "claude.json", []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	holder, err := currentHolder()
	if err != nil {
		t.Fatal(err)
	}
	ticket := mustExecutionTicket(t, f, executionLockNonce)
	holder = LocalHolder(holder.PID, holder.ProcessStart, holder.BootID)
	ticket.Handle, ticket.State, ticket.Reason, ticket.ExecutionProcess = "second", ExecutionAcknowledged, "provider_exec", &holder
	writeSeatTicket(t, f, ticket)
	plain := inspectLockedTeam(t, f, previousRebootBootID, "claude", "second")
	opted := inspectLockedTeamWithOptions(t, f, previousRebootBootID, RebootInspectOptions{AllowSameBoot: true}, "claude", "second")
	if plain != opted || plain.Reason != "seat_live_or_unverified" || !strings.Contains(plain.Remedy, "Seat claude ") || !strings.Contains(plain.Remedy, "another container or host") {
		t.Fatalf("flag-off precedence = %+v, with option = %+v", plain, opted)
	}
}

// Review finding: close can commit its record before a crash removes the binding.
func TestSameBootSkipsGenerationCommittedClosed(t *testing.T) {
	f := newExecutionFixture(t)
	holder, err := currentHolder()
	if err != nil {
		t.Fatal(err)
	}
	writeSameBootTicketState(t, f, "claude", "ended", holder)
	options := RebootInspectOptions{AllowSameBoot: true}
	if state := inspectLockedTeamWithOptions(t, f, "", options, "claude"); state.Status != "eligible" {
		t.Fatalf("before close record = %+v", state)
	}
	binding, err := LoadBinding(f.root)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := closeStateDir(f.root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	if _, err := writeLastClose(dir, binding.EffectiveGeneration(), binding); err != nil {
		t.Fatal(err)
	}
	for _, boot := range []string{"", previousRebootBootID} {
		if state := inspectLockedTeamWithOptions(t, f, boot, options, "claude"); state.Status != "skipped" || state.Reason != "closed_generation" {
			t.Fatalf("committed close on boot %q = %+v", boot, state)
		}
	}
	if state := inspectLockedTeam(t, f, previousRebootBootID, "claude"); state.Status != "skipped" || state.Reason != "closed_generation" {
		t.Fatalf("plain reboot resume reopened a closed generation = %+v", state)
	}
	if _, err := writeLastClose(dir, "older-generation", binding); err != nil {
		t.Fatal(err)
	}
	if state := inspectLockedTeamWithOptions(t, f, "", options, "claude"); state.Status != "eligible" {
		t.Fatalf("older close record blocked a newer binding = %+v", state)
	}
	if state := inspectLockedTeam(t, f, previousRebootBootID, "claude"); state.Status != "eligible" {
		t.Fatalf("older close record blocked plain reboot resume = %+v", state)
	}
	if _, err := dir.WriteFileAtomic(".", lastCloseFilename, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if state := inspectLockedTeamWithOptions(t, f, "", options, "claude"); state.Reason != "close_record_unreadable" {
		t.Fatalf("corrupt close record = %+v", state)
	}
}

// Review finding: the real close writer and crash-resume reader must share meta/launch.
func TestSameBootSkipsBindingRestoredAfterRealClose(t *testing.T) {
	backend, fake := newFakeRexBackend(t)
	create := rexCreateRequest(t)
	created, err := backend.Create(create)
	if err != nil {
		t.Fatal(err)
	}
	holder, err := currentHolder()
	if err != nil {
		t.Fatal(err)
	}
	created.Binding.BootID = holder.BootID
	lease := mustAcquireLease(t, create.Root)
	if err := WriteBinding(create.Root, lease, created.Binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	tab := fake.launched()
	for i := range tab.Panes {
		fake.exitShell(&tab.Panes[i])
	}
	backends := map[string]Backend{LauncherRex: backend}
	closed := CloseLayout(LayoutCloseRequest{Root: create.Root, Session: create.Session, Generation: created.Binding.EffectiveGeneration(), Backends: backends,
		CheckRuntime: func(*fsq.DeliveryRoot, []LayoutCloseTarget) (string, string, error) { return "", "", nil }})
	if closed.Outcome != "closed" || closed.Binding != "removed" {
		t.Fatalf("real close = %+v", closed)
	}
	lease = mustAcquireLease(t, create.Root)
	if err := WriteBinding(create.Root, lease, created.Binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	state := InspectRebootWithOptions(create.Root, created.Binding.HostIdentity, backends, RebootInspectOptions{AllowSameBoot: true})
	if state.Status != "skipped" || state.Reason != "closed_generation" {
		t.Fatalf("restored binding after real close = %+v", state)
	}
}

// Review finding: a running team is present, not an absent-layout placement error.
func TestSameBootRunningRexSkipsPresentLayout(t *testing.T) {
	backend, fake := newFakeRexBackend(t)
	create := rexCreateRequest(t)
	created, err := backend.Create(create)
	if err != nil {
		t.Fatal(err)
	}
	holder, err := currentHolder()
	if err != nil {
		t.Fatal(err)
	}
	created.Binding.BootID = holder.BootID
	lease := mustAcquireLease(t, create.Root)
	if err := WriteBinding(create.Root, lease, created.Binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	state := InspectRebootWithOptions(create.Root, created.Binding.HostIdentity, map[string]Backend{LauncherRex: backend}, RebootInspectOptions{AllowSameBoot: true})
	if state.Status != "skipped" || state.Reason != "layout_present" {
		t.Fatalf("running Rex = %+v", state)
	}
	tab := fake.launched()
	for i := range tab.Panes {
		fake.exitShell(&tab.Panes[i])
	}
	if _, err := backend.Close(CloseRequest{Root: create.Root, Binding: created.Binding}); err != nil {
		t.Fatal(err)
	}
	state = InspectRebootWithOptions(create.Root, created.Binding.HostIdentity, map[string]Backend{LauncherRex: backend}, RebootInspectOptions{AllowSameBoot: true})
	if state.Reason != "rex_restored_panes_require_inspection" {
		t.Fatalf("absent Rex = %+v", state)
	}
	if state := InspectReboot(create.Root, created.Binding.HostIdentity, map[string]Backend{LauncherRex: backend}); state.Reason != "rex_restored_panes_require_inspection" {
		t.Fatalf("absent Rex without opt-in = %+v", state)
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

// Review of #3117: a free lock proves nothing for a provider whose inherited
// file lifetime was not measured. Only Claude, Codex, Pi and agy have that proof.
func TestProviderWithoutMeasuredLockInheritanceRecordsNoLock(t *testing.T) {
	for _, provider := range []string{GrokProvider, CursorProvider} {
		t.Run(provider, func(t *testing.T) {
			f := newExecutionFixture(t)
			ticket := mustExecutionTicket(t, f, executionLockNonce)
			ticket.Provider = provider
			writeSeatTicket(t, f, ticket)
			if held, err := AcquireExecutionLock(f.root, "claude"); held != nil || err != nil {
				_ = held.Close()
				t.Fatalf("%s lock = %v, %v; want none", provider, held, err)
			}
		})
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
// Review of the merged candidate: the same path also admitted a foreign seat
// whose ticket had no lock, in both apply and preview.
func TestLaunchWithoutBindingRefusesALiveSeatElsewhere(t *testing.T) {
	f := newExecutionFixture(t)
	held := startLockedSeat(t, f)
	recordSeatProcess(t, f, true)
	request := ReconcileRequest{Root: f.root, Launcher: "test", Backends: map[string]Backend{"test": &reconcileBackend{name: "test"}}}
	planned := []plannedAgent{{plan: AgentPlan{Handle: "claude"}}}
	launch := func(t *testing.T) (bool, ReconcileResult) {
		t.Helper()
		result := ReconcileResult{Agents: make([]AgentReconcileResult, 1)}
		var reported bool
		_, _, _, create, err := chooseReconcileBackend(&request, nil, planned, BindingRecord{}, false, false, true, &result, &reported)
		if err != nil {
			t.Fatal(err)
		}
		return create, result
	}
	if create, result := launch(t); create || result.Reason != "seat_live_or_unverified" {
		t.Fatalf("live seat = create %v, %+v; want a refusal", create, result)
	}
	_ = held.Close()
	if create, result := launch(t); !create {
		t.Fatalf("ended seat = %+v, want a create", result)
	}

	ticket, err := LoadExecutionTicket(f.root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	ticket.ExecutionLock = ""
	writeSeatTicket(t, f, ticket)
	t.Run("unproven apply", func(t *testing.T) {
		if create, result := launch(t); create || result.Reason != "seat_live_or_unverified" {
			t.Fatalf("unproven seat = create %v, %+v; want a refusal", create, result)
		}
	})
	t.Run("unproven preview", func(t *testing.T) {
		preview := ReconcileResult{Agents: make([]AgentReconcileResult, 1)}
		if err := reconcileDryRunAdmission(request, LaunchJournal{}, false, executionLockNonce, planned, &preview); err != nil {
			t.Fatal(err)
		}
		if preview.Outcome != OutcomeActionRequired || preview.Reason != "seat_live_or_unverified" {
			t.Fatalf("unproven preview = %+v; want a refusal", preview)
		}
	})
}

// Review ruling: an owner who confirms leave supplies the fact that an old
// foreign host is gone. Automatic creation still refuses an unproven seat.
func TestForeignRebindHandlesAnUnprovenSeat(t *testing.T) {
	f := newExecutionFixture(t)
	held := startLockedSeat(t, f)
	recordSeatProcess(t, f, true)
	_ = held.Close()
	ticket, err := LoadExecutionTicket(f.root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	lockPath := ticket.ExecutionLock
	ticket.ExecutionLock = ""
	writeSeatTicket(t, f, ticket)
	binding := validBinding()
	binding.Backend, binding.HostIdentity = "test", "host:other"
	binding.InstanceIdentity, binding.Profile = "instance:test", "test/test/v1"
	binding.LaunchNonce = executionLockNonce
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
	confirmed := false
	confirmationEvidence := ""
	confirm := func(_ BindingRecord, _ bool, evidence string) (RebindDisposition, bool, error) {
		confirmed, confirmationEvidence = true, evidence
		return RebindLeave, true, nil
	}
	request := ReconcileRequest{
		Root: f.root, Session: "session", Launcher: "test", HostIdentity: "host:test", Rebind: true,
		Backends: map[string]Backend{"test": &reconcileBackend{name: "test"}}, ConfirmRebind: confirm,
	}
	planned := []plannedAgent{{plan: AgentPlan{Handle: "claude"}}}
	rebind := func(t *testing.T, foreignJournal bool) (bool, ReconcileResult) {
		t.Helper()
		result := ReconcileResult{Agents: make([]AgentReconcileResult, 1)}
		_, _, _, create, err := chooseReconcileBackend(&request, nil, planned, binding, true, foreignJournal, true, &result, new(bool))
		if err != nil {
			t.Fatal(err)
		}
		return create, result
	}
	if create, result := rebind(t, false); !create || !confirmed || !strings.Contains(confirmationEvidence, "Seat claude") || !strings.Contains(confirmationEvidence, "no execution lock") {
		t.Errorf("confirmed leave = create %v, confirmed %v, evidence %q, result %+v", create, confirmed, confirmationEvidence, result)
	}

	confirmed = false
	if create, result := rebind(t, true); create || confirmed || result.Reason != "seat_live_or_unverified" {
		t.Errorf("automatic foreign create = create %v, confirmed %v, %+v; want a refusal", create, confirmed, result)
	}

	request.Rebind, request.ConfirmRebind = false, nil
	if create, result := rebind(t, false); create || result.Reason != "foreign_binding" || !strings.Contains(result.Evidence, "Seat claude") {
		t.Errorf("unconfirmed foreign create = create %v, %+v; want evidence and a refusal", create, result)
	}
	preview := ReconcileResult{Agents: make([]AgentReconcileResult, 1)}
	if err := reconcileDryRunAdmission(request, LaunchJournal{}, false, executionLockNonce, planned, &preview); err != nil {
		t.Fatal(err)
	}
	if preview.Reason != "foreign_binding" || !strings.Contains(preview.Evidence, "Seat claude") {
		t.Errorf("foreign preview = %+v; want the same refusal and evidence", preview)
	}

	// Read-only rebind review: a held lock is positive kernel evidence even
	// when the execution ticket did not retain a process record.
	t.Run("held_lock_without_a_process", func(t *testing.T) {
		ticket.ExecutionLock = lockPath
		ticket.ProviderProcess, ticket.ExecutionProcess = nil, nil
		if len(ticket.seatProcesses()) != 0 {
			t.Fatal("held-lock regression still records a seat process")
		}
		writeSeatTicket(t, f, ticket)
		held, err = AcquireExecutionLock(f.root, "claude")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = held.Close() }()
		request.Rebind, request.ConfirmRebind = true, confirm
		confirmed = false
		if create, result := rebind(t, false); create || confirmed || result.Reason != "seat_live_or_unverified" {
			t.Fatalf("held foreign lock = create %v, confirmed %v, %+v; want refusal before confirmation", create, confirmed, result)
		}
		preview = ReconcileResult{Agents: make([]AgentReconcileResult, 1)}
		if err := reconcileDryRunAdmission(request, LaunchJournal{}, false, executionLockNonce, planned, &preview); err != nil {
			t.Fatal(err)
		}
		if preview.Reason != "seat_live_or_unverified" || confirmed {
			t.Fatalf("held-lock preview = %+v, confirmed %v; want refusal before confirmation", preview, confirmed)
		}

		// The wrapper holds its lock before provider exec. Pending state and
		// no process record must not discard that positive kernel evidence.
		ticket.State, ticket.Reason = ExecutionPending, ""
		writeSeatTicket(t, f, ticket)
		confirmed = false
		if create, result := rebind(t, false); create || confirmed || result.Reason != "seat_live_or_unverified" {
			t.Fatalf("pending held foreign lock = create %v, confirmed %v, %+v; want refusal before confirmation", create, confirmed, result)
		}
	})

	// Review of #3117: the owner picked another launcher and left a present
	// layout whose team still ran, which started a second team. The first
	// container shared its terminal server and host identity with the second,
	// or the team ran in this pid namespace.
	for _, row := range []struct {
		name      string
		container bool
	}{
		{"leave_old_layout_with_a_held_seat_of_another_container", true},
		{"leave_old_layout_with_a_local_live_seat", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			live := newExecutionFixture(t)
			held := startLockedSeat(t, live)
			if row.container {
				recordSeatProcess(t, live, true)
			} else {
				ticket, err := LoadExecutionTicket(live.root, "claude")
				if err != nil {
					t.Fatal(err)
				}
				holder, err := HolderOf(os.Getpid())
				if err != nil {
					t.Fatal(err)
				}
				ticket.ExecutionLock = ""
				ticket.ProviderProcess, ticket.ExecutionProcess = nil, &holder
				ticket.State, ticket.Reason = ExecutionAcknowledged, "acknowledged"
				writeSeatTicket(t, live, ticket)
				if err := held.Close(); err != nil {
					t.Fatal(err)
				}
			}
			old := binding
			old.HostIdentity, old.Profile = "host:test", (&reconcileBackend{name: "test"}).Detect().Profile.Identity()
			moved := ReconcileRequest{
				Root: live.root, Session: "session", Launcher: "new", Rebind: true, ConfirmRebind: confirm,
				Backends: map[string]Backend{"test": &reconcileBackend{name: "test", inspect: InspectPresent}, "new": &reconcileBackend{name: "new"}},
			}
			confirmed = false
			result := ReconcileResult{Agents: make([]AgentReconcileResult, 1)}
			_, _, _, create, err := chooseReconcileBackend(&moved, nil, planned, old, true, false, true, &result, new(bool))
			if err != nil {
				t.Fatal(err)
			}
			if create || !confirmed || result.Reason != "seat_live_or_unverified" {
				t.Fatalf("leave a live layout = create %v, confirmed %v, %+v; want a refusal", create, confirmed, result)
			}
			actions := prepareRebindActions(live.root, &old, planned, prepareBindingObservation{}, DetectResult{
				HostIdentity: "host:test", InstanceIdentity: old.InstanceIdentity,
			}, "new", old.Profile, "host:test")
			if len(actions) != 1 || slices.Contains(actions[0].AllowedDecisions, "leave_old") {
				t.Fatalf("Prepare for a live layout = %+v; want no leave_old", actions)
			}
		})
	}

	// Review of #3117: a live process in this pid namespace is not lock
	// evidence and must not jump ahead of terminal rebind confirmation.
	t.Run("local_process_is_not_lock_evidence", func(t *testing.T) {
		local := newExecutionFixture(t)
		held := startLockedSeat(t, local)
		ticket, err := LoadExecutionTicket(local.root, "claude")
		if err != nil {
			t.Fatal(err)
		}
		holder, err := currentHolder()
		if err != nil {
			t.Fatal(err)
		}
		ticket.ExecutionLock = ""
		ticket.ProviderProcess, ticket.ExecutionProcess = nil, &holder
		ticket.State, ticket.Reason = ExecutionAcknowledged, "acknowledged"
		writeSeatTicket(t, local, ticket)
		if err := held.Close(); err != nil {
			t.Fatal(err)
		}
		request.Root = local.root
		confirmed = false
		if create, result := rebind(t, false); !create || !confirmed {
			t.Fatalf("local process with foreign binding = create %v, confirmed %v, %+v; want terminal confirmation", create, confirmed, result)
		}
	})
}

// Review of #3117: a foreign binding is enough to make a bound seat without a
// ticket unproven, even on a host without containers. A same-machine reboot is
// still proof that such a seat ended.
func TestForeignBindingWithoutTicketNeedsTerminalOnHost(t *testing.T) {
	if containerNamespace(pidNamespace()) {
		t.Skip("needs the machine's own pid namespace")
	}
	f := newExecutionFixture(t)
	binding := validBinding()
	binding.Backend, binding.HostIdentity = "test", "host:other"
	binding.InstanceIdentity, binding.Profile = "instance:test", "test/test/v1"
	binding.LaunchNonce = executionLockNonce
	binding.Resources.Resources = []ResourceIdentity{{OpaqueID: "pane:claude", Agent: "claude"}}
	confirmed := false
	confirmationEvidence := ""
	request := ReconcileRequest{
		Root: f.root, Session: "session", Launcher: "test", HostIdentity: "host:test", Rebind: true,
		Backends: map[string]Backend{"test": &reconcileBackend{name: "test"}},
		ConfirmRebind: func(_ BindingRecord, _ bool, evidence string) (RebindDisposition, bool, error) {
			confirmed, confirmationEvidence = true, evidence
			return RebindLeave, true, nil
		},
	}
	planned := []plannedAgent{{plan: AgentPlan{Handle: "claude"}}}
	rebind := func(foreignJournal bool) (bool, ReconcileResult) {
		t.Helper()
		result := ReconcileResult{Agents: make([]AgentReconcileResult, 1)}
		_, _, _, create, err := chooseReconcileBackend(&request, nil, planned, binding, true, foreignJournal, true, &result, new(bool))
		if err != nil {
			t.Fatal(err)
		}
		return create, result
	}
	if create, result := rebind(true); create || confirmed || result.Reason != "seat_live_or_unverified" {
		t.Fatalf("automatic foreign create = create %v, confirmed %v, %+v; want a refusal", create, confirmed, result)
	}
	if create, result := rebind(false); !create || !confirmed || !strings.Contains(confirmationEvidence, "Seat claude") || !strings.Contains(confirmationEvidence, "no execution ticket") {
		t.Fatalf("terminal rebind = create %v, confirmed %v, evidence %q, result %+v", create, confirmed, confirmationEvidence, result)
	}
	if state := inspectLockedTeam(t, f, previousRebootBootID, "claude"); state.Status != "eligible" {
		t.Fatalf("same-machine reboot = %+v, want eligible", state)
	}
}

// Review of #3117: the API's leave_old decision is not terminal confirmation.
// The callback built by Apply must refuse an unproven seat and preserve the
// terminal remedy; a proven ended seat keeps the existing leave_old behavior.
func TestApplyRebindCallbackRefusesAnUnprovenSeat(t *testing.T) {
	if containerNamespace(pidNamespace()) {
		t.Skip("needs the machine's own pid namespace")
	}
	f := newExecutionFixture(t)
	participant := PrepareParticipant{
		Handle: "claude", Runnable: true, Provider: ClaudeProvider, Executable: ClaudeProvider,
		Cwd: f.cwd, ResumePolicy: ResumeEnabled,
	}
	prepared := PrepareRequest{
		Target: PrepareTarget{ProjectRoot: f.project, Session: "session"}, Launcher: "test",
		Participants: []PrepareParticipant{participant},
	}
	dependencies := ApplyDependencies{PrepareDependencies: PrepareDependencies{
		Backends: map[string]Backend{"test": &reconcileBackend{name: "test"}}, HostIdentity: "host:test",
		AdapterFor: func(provider, _ string) HarnessAdapter {
			return reconcileAdapter{name: provider, mode: AdapterModeMint, available: true}
		},
	}}
	snapshot := PrepareResult{Participants: []PreparedParticipant{{Handle: "claude", Runnable: true, Provider: ClaudeProvider}}}
	request, err := buildApplyReconcileRequest(
		context.Background(), prepared, []PrepareParticipant{participant}, dependencies, f.root, nil,
		map[RequiredActionKind]string{ActionRebindConfirmation: "leave_old"}, snapshot, &prepareTargetState{},
	)
	if err != nil {
		t.Fatal(err)
	}
	binding := validBinding()
	binding.Backend, binding.HostIdentity = "test", "host:other"
	binding.InstanceIdentity, binding.Profile = "instance:test", "test/test/v1"
	binding.LaunchNonce = executionLockNonce
	binding.Resources.Resources = []ResourceIdentity{{OpaqueID: "pane:claude", Agent: "claude"}}
	planned := []plannedAgent{{plan: AgentPlan{Handle: "claude"}}}
	apply := func() (bool, ReconcileResult) {
		t.Helper()
		result := ReconcileResult{Agents: make([]AgentReconcileResult, 1)}
		_, _, _, create, err := chooseReconcileBackend(&request, nil, planned, binding, true, false, true, &result, new(bool))
		if err != nil {
			t.Fatal(err)
		}
		return create, result
	}
	t.Run("unproven", func(t *testing.T) {
		if create, result := apply(); create || result.Reason != "seat_live_or_unverified" ||
			!strings.Contains(result.Evidence, "Seat claude") || !strings.Contains(result.Evidence, "no execution ticket") ||
			!strings.Contains(result.Remedy, "needs a terminal") {
			t.Fatalf("API leave_old = create %v, %+v; want terminal-only refusal", create, result)
		}
	})
	t.Run("proven ended", func(t *testing.T) {
		held := startLockedSeat(t, f)
		recordSeatProcess(t, f, true)
		if err := held.Close(); err != nil {
			t.Fatal(err)
		}
		if create, result := apply(); !create {
			t.Fatalf("proven API leave_old = %+v, want create", result)
		}
		actions := prepareRebindActions(f.root, &binding, planned, prepareBindingObservation{}, DetectResult{
			HostIdentity: "host:test", InstanceIdentity: "instance:test",
		}, "test", "test/test/v1", "host:test")
		if len(actions) != 1 || len(actions[0].AllowedDecisions) != 2 ||
			actions[0].AllowedDecisions[0] != "leave_old" || actions[0].AllowedDecisions[1] != "abort" {
			t.Fatalf("proven Prepare rebind actions = %#v, want leave_old and abort", actions)
		}
	})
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
