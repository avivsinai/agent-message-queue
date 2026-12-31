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
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
)

const previousRebootBootID = "00000000-0000-0000-0000-000000000000"

func setGhosttyRebootHolder(t *testing.T, f *ghosttyRecoveryFixture, holderBoot *string, processStart string) {
	t.Helper()
	setGhosttyRebootHolderForSeat(t, f, "first", holderBoot, processStart)
}

func setGhosttyRebootHolderForSeat(t *testing.T, f *ghosttyRecoveryFixture, handle string, holderBoot *string, processStart string) {
	t.Helper()
	binding := f.binding(t)
	binding.BootID = previousRebootBootID
	writeGhosttyMissingSeatBinding(t, f.request, binding)
	ticket, err := LoadExecutionTicket(f.request.Root, handle)
	if err != nil {
		t.Fatal(err)
	}
	if holderBoot == nil {
		ticket.GhosttySeat.Holder = nil
	} else {
		ticket.GhosttySeat.Holder.BootID = *holderBoot
		ticket.GhosttySeat.Holder.ProcessStart = processStart
	}
	// A seat's wrapper is the process that its seat holder names.
	ticket.ExecutionProcess = ticket.GhosttySeat.Holder
	lease, err := AcquireLease(f.request.Root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lease.Release() }()
	if err := lease.LockHandles(handle); err != nil {
		t.Fatal(err)
	}
	if holderBoot != nil && *holderBoot == "" {
		ticket.GhosttySeat.Holder.PID = 1 << 30
		raw, err := json.Marshal(ticket)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.request.Root.WriteFileAtomic(executionDirectory, handle+".json", raw, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := WriteExecutionTicket(f.request.Root, lease, ticket); err != nil {
		t.Fatal(err)
	}
}

func setGhosttyRebootBindingBoot(t *testing.T, f *ghosttyRecoveryFixture, boot string) {
	t.Helper()
	binding := f.binding(t)
	binding.BootID = boot
	writeGhosttyMissingSeatBinding(t, f.request, binding)
}

func TestInspectRebootOffersOnlyPreviousBootSeatRecovery(t *testing.T) {
	previous := previousRebootBootID
	f := newGhosttyRecoveryFixture(t, "first")
	setGhosttyRebootHolder(t, f, &previous, "previous process start")
	state := InspectReboot(f.request.Root, f.request.HostIdentity, f.request.Backends)
	if state.Status != "eligible" || state.Reason != "present_layout_seat_recovery" {
		t.Fatalf("InspectReboot() = %+v; want previous-boot seat recovery", state)
	}
	if state.Remedy != "Run amq launch resume --all to restore eligible sessions after a reboot." {
		t.Fatalf("InspectReboot() remedy = %q", state.Remedy)
	}
}

func TestPreviousBootRecoveryReconcilesOnce(t *testing.T) {
	previous := previousRebootBootID
	f := newGhosttyRecoveryFixture(t, "first")
	setGhosttyRebootHolder(t, f, &previous, "previous process start")
	f.useIdleShell(t, "9999 1 9999 9999 -/bin/zsh\n")
	if state := InspectReboot(f.request.Root, f.request.HostIdentity, f.request.Backends); state.Reason != RebootReasonPresentLayoutSeatRecovery {
		t.Fatalf("initial InspectReboot() = %+v", state)
	}
	f.request.ResumeOnly = true
	result, err := Reconcile(f.request)
	if err != nil || result.Outcome != OutcomeRecovered || result.AggregateCode != 0 {
		t.Fatalf("Reconcile() = %+v, %v", result, err)
	}
	if state := InspectReboot(f.request.Root, f.request.HostIdentity, f.request.Backends); state.Status != "skipped" || state.Reason != "layout_present" {
		t.Fatalf("second InspectReboot() = %+v; want no repeated recovery", state)
	}
}

func TestRecoveryGenerationReconcilesEligibleLayout(t *testing.T) {
	for _, strictSubset := range []bool{false, true} {
		name := "single seat"
		handles := []string{"first"}
		if strictSubset {
			name = "strict subset"
			handles = append(handles, "second")
		}
		t.Run(name, func(t *testing.T) {
			previous := previousRebootBootID
			f := newGhosttyRecoveryFixture(t, handles...)
			for _, handle := range handles {
				setGhosttyRebootHolderForSeat(t, f, handle, &previous, "previous process start")
			}
			if strictSubset {
				f.closeSeatTerminal(t, "second")
			}
			f.useIdleShell(t, "9999 1 9999 9999 -/bin/zsh\n")
			f.request.ResumeOnly = true
			f.request.RecoveryGeneration = f.binding(t).LaunchNonce
			result, err := Reconcile(f.request)
			if err != nil || result.Outcome != OutcomeRecovered || result.AggregateCode != 0 || !slices.Equal(f.dispatched, handles) {
				t.Fatalf("delegated recovery = %+v, %v; dispatched=%v", result, err, f.dispatched)
			}
		})
	}
}

func TestRecoveryGenerationRecordsBootAfterPartialRetry(t *testing.T) {
	previous := previousRebootBootID
	f := newGhosttyRecoveryFixture(t, "first", "second")
	for _, handle := range []string{"first", "second"} {
		setGhosttyRebootHolderForSeat(t, f, handle, &previous, "previous process start")
	}
	f.useIdleShell(t, "9999 1 9999 9999 -/bin/zsh\n")
	current, err := currentHolder()
	if err != nil {
		t.Fatal(err)
	}
	original := f.request.CheckSeatRuntime
	failSecond := true
	f.request.CheckSeatRuntime = func(ticket ExecutionTicket, state SeatRuntimeState) (string, error) {
		if failSecond && ticket.Handle == "second" && state == SeatExited {
			return "", errors.New("second seat is not ready for recovery")
		}
		return original(ticket, state)
	}
	f.request.ResumeOnly = true
	f.request.RecoveryGeneration = f.binding(t).LaunchNonce
	result, err := Reconcile(f.request)
	if err != nil || result.Outcome != OutcomeActionRequired || !slices.Equal(f.dispatched, []string{"first"}) {
		t.Fatalf("partial delegated recovery = %+v, %v; dispatched=%v", result, err, f.dispatched)
	}
	if got := f.binding(t).BootID; got != previous {
		t.Fatalf("partial recovery advanced binding boot to %q, want %q", got, previous)
	}
	if healed, err := HealRecoveredBoot(f.request.Root, f.request.HostIdentity, ""); err != nil || healed {
		t.Fatalf("heal with previous-boot stale seat = %v, %v; want no transition", healed, err)
	}

	failSecond = false
	result, err = Reconcile(f.request)
	if err != nil || result.Outcome != OutcomeRecovered || !slices.Equal(f.dispatched, []string{"first", "second"}) {
		t.Fatalf("retried delegated recovery = %+v, %v; dispatched=%v", result, err, f.dispatched)
	}
	binding := f.binding(t)
	if binding.BootID != current.BootID {
		t.Errorf("completed recovery binding boot = %q, want recovery boot %q", binding.BootID, current.BootID)
	}

	// A holder that later exits on recovery boot B must remain eligible on the
	// next boot. Before the transition, the binding still names boot A and skips it.
	ticket, err := LoadExecutionTicket(f.request.Root, "second")
	if err != nil {
		t.Fatal(err)
	}
	ticket.GhosttySeat.Holder.BootID = current.BootID
	ticket.GhosttySeat.Holder.ProcessStart = "exited on recovery boot"
	lease, err := AcquireLease(f.request.Root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err = lease.LockHandles("second"); err != nil {
		t.Fatal(err)
	}
	if err = WriteExecutionTicket(f.request.Root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err = lease.Release(); err != nil {
		t.Fatal(err)
	}
	if offer, reason, _ := previousBootGhosttySeatRecovery(f.request.Root, binding); !offer || reason != "" {
		t.Errorf("recovery-boot holder eligibility = %v, %q; want eligible on the next boot", offer, reason)
	}

	// Closing the recovered layout on boot B is not a previous-boot absence and
	// must not authorize an ordinary create.
	f.closeSeatTerminal(t, "first")
	f.closeSeatTerminal(t, "second")
	if state := InspectReboot(f.request.Root, f.request.HostIdentity, f.request.Backends); state.Status != "action_required" || state.Reason != "layout_absent_same_boot" {
		t.Errorf("same-boot close inspection = %+v, want layout_absent_same_boot", state)
		return
	}
	f.request.RecoveryGeneration = ""
	f.request.RebootGeneration = binding.LaunchNonce
	f.dispatched = nil
	windows := f.fake.windowCount()
	result, err = Reconcile(f.request)
	if err != nil || result.Outcome != OutcomeActionRequired {
		t.Errorf("same-boot close reconcile = %+v, %v; want refusal", result, err)
	}
	if f.fake.windowCount() != windows || len(f.dispatched) != 0 {
		t.Errorf("same-boot close recreated a layout: windows=%d dispatched=%v", f.fake.windowCount(), f.dispatched)
	}
}

func newPartialRecoveryOnCurrentBoot(t *testing.T) *ghosttyRecoveryFixture {
	t.Helper()
	previous := previousRebootBootID
	f := newGhosttyRecoveryFixture(t, "first", "second")
	for _, handle := range []string{"first", "second"} {
		setGhosttyRebootHolderForSeat(t, f, handle, &previous, "previous process start")
	}
	f.useIdleShell(t, "9999 1 9999 9999 -/bin/zsh\n")
	original := f.request.CheckSeatRuntime
	f.request.CheckSeatRuntime = func(ticket ExecutionTicket, state SeatRuntimeState) (string, error) {
		if ticket.Handle == "second" && state == SeatExited {
			return "", errors.New("leave second seat on boot A")
		}
		return original(ticket, state)
	}
	f.request.ResumeOnly = true
	f.request.RecoveryGeneration = f.binding(t).LaunchNonce
	if result, err := Reconcile(f.request); err != nil || result.Outcome != OutcomeActionRequired || !slices.Equal(f.dispatched, []string{"first"}) {
		t.Fatalf("partial recovery = %+v, %v; dispatched=%v", result, err, f.dispatched)
	}
	return f
}

func TestPartialRecoveryDoesNotRecreateCurrentBootClose(t *testing.T) {
	f := newPartialRecoveryOnCurrentBoot(t)
	ticket, err := LoadExecutionTicket(f.request.Root, "first")
	if err != nil {
		t.Fatal(err)
	}
	ticket.GhosttySeat.Holder.ProcessStart = "first seat closed on recovery boot"
	ticket.ExecutionProcess = ticket.GhosttySeat.Holder
	raw, err := json.Marshal(ticket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.request.Root.WriteFileAtomic(executionDirectory, "first.json", raw, 0o600); err != nil {
		t.Fatal(err)
	}
	f.closeSeatTerminal(t, "first")
	f.closeSeatTerminal(t, "second")
	if healed, err := HealRecoveredBoot(f.request.Root, f.request.HostIdentity, ""); err != nil || healed {
		t.Fatalf("mixed-holder heal = %v, %v; want no transition", healed, err)
	}
	state := InspectReboot(f.request.Root, f.request.HostIdentity, f.request.Backends)
	if state.Status != "action_required" || state.Reason != "current_boot_seat_closed" {
		t.Fatalf("partial current-boot close = %+v; want current_boot_seat_closed", state)
		return
	}
	state = InspectRebootWithOptions(f.request.Root, f.request.HostIdentity, f.request.Backends, RebootInspectOptions{AllowSameBoot: true})
	if state.Status != "eligible" {
		t.Fatalf("explicit current-boot reopen = %+v; want eligible", state)
		return
	}
	f.request.RecoveryGeneration = ""
	f.request.RebootGeneration = f.binding(t).LaunchNonce
	f.dispatched = nil
	windows := f.fake.windowCount()
	result, err := Reconcile(f.request)
	if err != nil || result.Outcome != OutcomeActionRequired || f.fake.windowCount() != windows || len(f.dispatched) != 0 {
		t.Fatalf("partial current-boot close recreated layout = %+v, %v; windows=%d dispatched=%v", result, err, f.fake.windowCount(), f.dispatched)
	}
}

// Review finding: the main crash scenario needs an action the owner can take.
func TestSameBootGhosttyClosedNamesReopen(t *testing.T) {
	f := newGhosttyRecoveryFixture(t, "first")
	run := f.backend.run
	f.backend.run = func(ctx context.Context, args ...string) (string, error) {
		if args[0] == "app-generation" {
			return "", errors.New("Ghostty is closed")
		}
		return run(ctx, args...)
	}
	state := InspectRebootWithOptions(f.request.Root, f.request.HostIdentity, f.request.Backends, RebootInspectOptions{AllowSameBoot: true})
	if state.Reason != "backend_unavailable" || state.Remedy != "Open Ghostty, then run the same command again." {
		t.Fatalf("closed Ghostty = %+v", state)
	}
}

// Review finding: a hand-restarted coop exec seat was invisible to ticket-only recovery.
func TestSameBootReconcileRefusesRegisteredExec(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f := newPartialRecoveryOnCurrentBoot(t)
	holder, err := currentHolder()
	if err != nil {
		t.Fatal(err)
	}
	binding := f.binding(t)
	binding.BootID = holder.BootID
	writeGhosttyMissingSeatBinding(t, f.request, binding)
	for _, handle := range []string{"first", "second"} {
		ticket, err := LoadExecutionTicket(f.request.Root, handle)
		if err != nil {
			t.Fatal(err)
		}
		ticket.GhosttySeat.Holder.PID = 2147483647
		ticket.GhosttySeat.Holder.BootID = holder.BootID
		ticket.GhosttySeat.Holder.ProcessStart = "ended"
		ticket.ProviderProcess = nil
		ticket.ExecutionProcess = ticket.GhosttySeat.Holder
		raw, err := json.Marshal(ticket)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.request.Root.WriteFileAtomic(executionDirectory, handle+".json", raw, 0o600); err != nil {
			t.Fatal(err)
		}
		f.closeSeatTerminal(t, handle)
	}
	command := exec.Command("sleep", "30")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = command.Process.Kill()
		_, _ = command.Process.Wait()
	})
	registeredHolder, err := HolderOf(command.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	start, err := ProcessStartUnix(registeredHolder)
	if err != nil {
		t.Fatal(err)
	}
	rootID, err := fsq.StableTreeIdentity(f.request.Root.Base())
	if err != nil {
		t.Fatal(err)
	}
	f.request.RecoveryGeneration = ""
	f.request.RebootGeneration = binding.EffectiveGeneration()
	f.request.AllowSameBootResume = true
	before, err := PreviewReboot(f.request)
	if err != nil || before.Outcome != OutcomeWouldCreate {
		t.Fatalf("preview before registry publication = %+v, %v", before, err)
	}
	if err := harnessidentity.ExecPublish(harnessidentity.ExecRecord{
		Harness: ClaudeProvider, Holder: registeredHolder, StartUnix: start,
		Root: f.request.Root.Base(), BaseRoot: f.request.Root.Base(), Session: "collab", Me: "second", RootID: rootID, BaseRootID: rootID,
	}); err != nil {
		t.Fatal(err)
	}
	run := f.backend.run
	f.backend.run = func(ctx context.Context, args ...string) (string, error) {
		if args[0] == "send-key-enter" {
			f.dispatched = append(f.dispatched, "new-layout")
			return "", nil
		}
		return run(ctx, args...)
	}
	for _, preview := range []bool{true, false} {
		name := "apply"
		if preview {
			name = "preview"
		}
		t.Run(name, func(t *testing.T) {
			f.dispatched = nil
			windows := f.fake.windowCount()
			var result ReconcileResult
			if preview {
				result, err = PreviewReboot(f.request)
			} else {
				result, err = Reconcile(f.request)
			}
			if err != nil || result.Outcome != OutcomeActionRequired || result.Reason != "seat_live_or_unverified" {
				t.Fatalf("preview=%t registered exec = %+v, %v", preview, result, err)
			}
			if !preview && !strings.Contains(result.Remedy, "exit the harness") {
				t.Fatalf("lease refusal lost its remedy = %+v", result)
			}
			if f.fake.windowCount() != windows || len(f.dispatched) != 0 {
				t.Fatalf("preview=%t created layout: windows=%d dispatched=%v", preview, f.fake.windowCount(), f.dispatched)
			}
		})
	}
	registeredHolder.PIDNamespace = "another-container"
	if err := harnessidentity.ExecPublish(harnessidentity.ExecRecord{
		Harness: ClaudeProvider, Holder: registeredHolder, StartUnix: start,
		Root: f.request.Root.Base(), BaseRoot: f.request.Root.Base(), Session: "collab", Me: "second", RootID: rootID, BaseRootID: rootID,
	}); err != nil {
		t.Fatal(err)
	}
	foreign, err := PreviewReboot(f.request)
	if err != nil || foreign.Reason != "seat_live_or_unverified" || !strings.Contains(foreign.Remedy, "another container or PID namespace") {
		t.Fatalf("foreign registry holder = %+v, %v", foreign, err)
	}
}

// Review finding: coop exec cannot see uncovered providers or wrapped seats.
func TestSameBootReconcileRefusesProviderOutsideExecRegistry(t *testing.T) {
	if !ExecRegistryCoversProvider(CodexProvider) {
		t.Fatal("Codex lost exec registry coverage")
	}
	for _, tc := range []struct {
		name, provider, detail string
		wrapped                bool
	}{
		{name: "uncovered provider", provider: PiProvider, detail: "(pi) was restarted by hand through amq coop exec"},
		{name: "wrapped provider", provider: ClaudeProvider, detail: "(claude) behind a wrapper was restarted by hand through amq coop exec", wrapped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			f := newPartialRecoveryOnCurrentBoot(t)
			holder, err := currentHolder()
			if err != nil {
				t.Fatal(err)
			}
			binding := f.binding(t)
			binding.BootID = holder.BootID
			writeGhosttyMissingSeatBinding(t, f.request, binding)
			for _, handle := range []string{"first", "second"} {
				ticket, err := LoadExecutionTicket(f.request.Root, handle)
				if err != nil {
					t.Fatal(err)
				}
				ticket.GhosttySeat.Holder.PID = 2147483647
				ticket.GhosttySeat.Holder.BootID = holder.BootID
				ticket.GhosttySeat.Holder.ProcessStart = "ended"
				ticket.ProviderProcess = nil
				ticket.ExecutionProcess = ticket.GhosttySeat.Holder
				if handle == "second" {
					ticket.Provider = tc.provider
					if tc.wrapped {
						ticket.Wrapper = &Wrapper{Executable: "/usr/bin/env"}
						ticket.WrapperExecutableIdentity = "test-wrapper"
						ticket.TargetArgv = append([]string{"/usr/bin/env"}, ticket.TargetArgv...)
						for i := range ticket.DynamicArgv {
							ticket.DynamicArgv[i].Index++
						}
					}
				}
				lease, err := AcquireLease(f.request.Root, ticket.LaunchNonce)
				if err != nil {
					t.Fatal(err)
				}
				if err := lease.LockHandles(handle); err != nil {
					t.Fatal(err)
				}
				if err := WriteExecutionTicket(f.request.Root, lease, ticket); err != nil {
					t.Fatal(err)
				}
				if err := lease.Release(); err != nil {
					t.Fatal(err)
				}
				f.closeSeatTerminal(t, handle)
			}
			run := f.backend.run
			f.backend.run = func(ctx context.Context, args ...string) (string, error) {
				if args[0] == "send-key-enter" {
					f.dispatched = append(f.dispatched, "new-layout")
					return "", nil
				}
				return run(ctx, args...)
			}
			f.request.RecoveryGeneration = ""
			f.request.RebootGeneration = binding.EffectiveGeneration()
			f.request.AllowSameBootResume = true
			session := filepath.Base(f.request.Root.Base())
			plain := InspectReboot(f.request.Root, f.request.HostIdentity, f.request.Backends)
			if plain.Reason != "seat_live_or_unverified" || !strings.Contains(plain.Remedy, tc.detail) {
				t.Fatalf("no-flag provider refusal = %+v", plain)
			}
			for _, preview := range []bool{true, false} {
				name := "apply"
				if preview {
					name = "preview"
				}
				t.Run(name, func(t *testing.T) {
					f.dispatched = nil
					windows := f.fake.windowCount()
					var result ReconcileResult
					if preview {
						result, err = PreviewReboot(f.request)
					} else {
						result, err = Reconcile(f.request)
					}
					if err != nil || result.Outcome != OutcomeActionRequired || result.Reason != "seat_live_or_unverified" {
						t.Fatalf("preview=%t provider = %+v, %v", preview, result, err)
					}
					if !strings.Contains(result.Remedy, tc.detail) || !strings.Contains(result.Remedy, "amq launch --session "+session+" --launcher ghostty --resume-only from its project") {
						t.Fatalf("provider remedy = %+v", result)
					}
					if f.fake.windowCount() != windows || len(f.dispatched) != 0 {
						t.Fatalf("preview=%t created layout: windows=%d dispatched=%v", preview, f.fake.windowCount(), f.dispatched)
					}
				})
			}
		})
	}
}

// Review finding: an unverified second seat must not authorize a replacement layout.
func TestSameBootReconcileRefusesUnverifiedSecondSeat(t *testing.T) {
	f := newPartialRecoveryOnCurrentBoot(t)
	holder, err := currentHolder()
	if err != nil {
		t.Fatal(err)
	}
	binding := f.binding(t)
	binding.BootID = holder.BootID
	writeGhosttyMissingSeatBinding(t, f.request, binding)
	first, err := LoadExecutionTicket(f.request.Root, "first")
	if err != nil {
		t.Fatal(err)
	}
	first.GhosttySeat.Holder.BootID = holder.BootID
	first.GhosttySeat.Holder.ProcessStart = "first seat ended"
	first.ProviderProcess = nil
	first.ExecutionProcess = first.GhosttySeat.Holder
	raw, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.request.Root.WriteFileAtomic(executionDirectory, "first.json", raw, 0o600); err != nil {
		t.Fatal(err)
	}
	command := exec.Command("sleep", "30")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = command.Process.Kill()
		_, _ = command.Process.Wait()
	})
	secondHolder, err := HolderOf(command.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	second, err := LoadExecutionTicket(f.request.Root, "second")
	if err != nil {
		t.Fatal(err)
	}
	second.GhosttySeat.Holder = &secondHolder
	second.ProviderProcess = nil
	second.ExecutionProcess = &secondHolder
	raw, err = json.Marshal(second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.request.Root.WriteFileAtomic(executionDirectory, "second.json", raw, 0o600); err != nil {
		t.Fatal(err)
	}
	original := inspectProcess
	inspectProcess = func(pid int) processInfo {
		info := original(pid)
		if pid == secondHolder.PID {
			info.StartToken = ""
			info.InspectError = errors.New("start token unavailable")
		}
		return info
	}
	t.Cleanup(func() { inspectProcess = original })
	f.closeSeatTerminal(t, "first")
	f.closeSeatTerminal(t, "second")
	run := f.backend.run
	f.backend.run = func(ctx context.Context, args ...string) (string, error) {
		if args[0] == "send-key-enter" {
			f.dispatched = append(f.dispatched, "new-layout")
			return "", nil
		}
		return run(ctx, args...)
	}
	f.request.RecoveryGeneration = ""
	f.request.RebootGeneration = binding.LaunchNonce
	f.request.AllowSameBootResume = true
	f.dispatched = nil
	windows := f.fake.windowCount()
	result, err := Reconcile(f.request)
	if err != nil || result.Outcome != OutcomeActionRequired || result.Reason != "seat_live_or_unverified" {
		t.Fatalf("unverified second seat = %+v, %v", result, err)
	}
	if f.fake.windowCount() != windows || len(f.dispatched) != 0 {
		t.Fatalf("second layout created: windows=%d dispatched=%v", f.fake.windowCount(), f.dispatched)
	}
}

// Review finding: admitting one hand-closed seat must not hide later evidence failures.
func TestSameBootGhosttyChecksLaterSeatEvidence(t *testing.T) {
	f := newPartialRecoveryOnCurrentBoot(t)
	first, err := LoadExecutionTicket(f.request.Root, "first")
	if err != nil {
		t.Fatal(err)
	}
	first.GhosttySeat.Holder.ProcessStart = "first seat ended"
	first.ExecutionProcess = first.GhosttySeat.Holder
	raw, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.request.Root.WriteFileAtomic(executionDirectory, "first.json", raw, 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := LoadExecutionTicket(f.request.Root, "second")
	if err != nil {
		t.Fatal(err)
	}
	second.GhosttySeat.Holder.BootID = "1700000000.000000"
	raw, err = json.Marshal(second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.request.Root.WriteFileAtomic(executionDirectory, "second.json", raw, 0o600); err != nil {
		t.Fatal(err)
	}
	f.closeSeatTerminal(t, "first")
	f.closeSeatTerminal(t, "second")
	if state := InspectReboot(f.request.Root, f.request.HostIdentity, f.request.Backends); state.Reason != "current_boot_seat_closed" {
		t.Fatalf("flag off = %+v", state)
	}
	if state := InspectRebootWithOptions(f.request.Root, f.request.HostIdentity, f.request.Backends, RebootInspectOptions{AllowSameBoot: true}); state.Reason != "boot_identity_uncertain" {
		t.Fatalf("later seat evidence = %+v, want boot_identity_uncertain", state)
	}
}

func TestAbsentLayoutCurrentBootEvidence(t *testing.T) {
	for _, tc := range []struct {
		name       string
		holder     string
		wantStatus string
		wantReason string
	}{
		{name: "live current holder", holder: "live", wantStatus: "action_required", wantReason: "current_boot_seat_closed"},
		{name: "unverified current holder", holder: "unverified", wantStatus: "action_required", wantReason: "current_boot_seat_closed"},
		{name: "fallback boot identity is uncertain", holder: "fallback", wantStatus: "action_required", wantReason: "boot_identity_uncertain"},
		{name: "second reboot reopens", holder: "older", wantStatus: "eligible", wantReason: "previous_boot_layout_absent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPartialRecoveryOnCurrentBoot(t)
			ticket, err := LoadExecutionTicket(f.request.Root, "first")
			if err != nil {
				t.Fatal(err)
			}
			switch tc.holder {
			case "fallback":
				ticket.GhosttySeat.Holder.BootID = "1700000000.000000"
				ticket.GhosttySeat.Holder.ProcessStart = "recorded with kern.boottime"
			case "unverified":
				original := inspectProcess
				inspectProcess = func(pid int) processInfo {
					info := original(pid)
					if pid == os.Getpid() {
						info.InspectError = errors.New("start token unavailable")
					}
					return info
				}
				t.Cleanup(func() { inspectProcess = original })
			case "older":
				ticket.GhosttySeat.Holder.BootID = "11111111-1111-1111-1111-111111111111"
				ticket.GhosttySeat.Holder.ProcessStart = "stale on the intermediate boot"
				ticket.ExecutionProcess = ticket.GhosttySeat.Holder
			}
			raw, err := json.Marshal(ticket)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.request.Root.WriteFileAtomic(executionDirectory, "first.json", raw, 0o600); err != nil {
				t.Fatal(err)
			}
			f.closeSeatTerminal(t, "first")
			f.closeSeatTerminal(t, "second")
			state := InspectReboot(f.request.Root, f.request.HostIdentity, f.request.Backends)
			if state.Status != tc.wantStatus || state.Reason != tc.wantReason {
				t.Fatalf("absent-layout evidence = %+v, want %s/%s", state, tc.wantStatus, tc.wantReason)
			}
		})
	}
}

func TestAbsentLayoutHolderEvidenceRules(t *testing.T) {
	for _, tc := range []struct {
		name          string
		mutate        func(*ExecutionTicket)
		corrupt       bool
		bindingAnchor bool
		wantStatus    string
		wantReason    string
		wantRemedy    string
	}{
		{name: "legacy holder absence reopens", mutate: func(ticket *ExecutionTicket) {
			ticket.State = ExecutionPending
			ticket.GhosttySeat.Holder = nil
		}, wantStatus: "eligible", wantReason: "previous_boot_layout_absent"},
		{name: "pending replacement refuses", mutate: func(ticket *ExecutionTicket) {
			ticket.State = ExecutionPending
			ticket.GhosttySeat.Holder = nil
			ticket.GhosttySeat.Terminal = "019C5A10-75D8-7EEF-8DB7-000000000002"
			ticket.LaunchNonce = "019c5a10-75d8-7eef-8db7-000000000099"
		}, wantStatus: "action_required", wantReason: "current_boot_seat_closed", bindingAnchor: true},
		// Review: https://github.com/avivsinai/agent-message-queue/pull/2642#issuecomment-7835253271
		// requires a pending joined seat to name its own relaunch remedy.
		{name: "pending joined seat names relaunch", mutate: func(ticket *ExecutionTicket) {
			ticket.State = ExecutionPending
			ticket.GhosttySeat.Holder = nil
			ticket.LaunchNonce = "019c5a10-75d8-7eef-8db7-000000000099"
		}, wantStatus: "action_required", wantReason: "joined_seat_never_started", wantRemedy: "was joined but never started", bindingAnchor: true},
		{name: "spawn-attempted joined seat keeps closed reason", mutate: func(ticket *ExecutionTicket) {
			ticket.State = ExecutionSpawnAttempted
			ticket.GhosttySeat.Holder = nil
			ticket.LaunchNonce = "019c5a10-75d8-7eef-8db7-000000000099"
		}, wantStatus: "action_required", wantReason: "current_boot_seat_closed", bindingAnchor: true},
		{name: "pending unanchored ticket keeps closed reason", mutate: func(ticket *ExecutionTicket) {
			ticket.State = ExecutionPending
			ticket.GhosttySeat.Holder = nil
			ticket.GhosttySeat.Layout = "019c5a10-75d8-7eef-8db7-000000000001"
			ticket.LaunchNonce = "019c5a10-75d8-7eef-8db7-000000000099"
		}, wantStatus: "action_required", wantReason: "current_boot_seat_closed"},
		{name: "unreadable ticket refuses", corrupt: true, wantStatus: "action_required", wantReason: "seat_evidence_unreadable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			previous := previousRebootBootID
			f := newGhosttyRecoveryFixture(t, "first")
			setGhosttyRebootHolder(t, f, &previous, "previous process start")
			ticket, err := LoadExecutionTicket(f.request.Root, "first")
			if err != nil {
				t.Fatal(err)
			}
			if tc.corrupt {
				if _, err = f.request.Root.WriteFileAtomic(executionDirectory, "first.json", []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				tc.mutate(&ticket)
				if tc.bindingAnchor {
					ticket.GhosttySeat.Layout = f.binding(t).LaunchNonce
				}
				lease, err := AcquireLease(f.request.Root, ticket.LaunchNonce)
				if err != nil {
					t.Fatal(err)
				}
				if err = lease.LockHandles("first"); err != nil {
					t.Fatal(err)
				}
				if err = WriteExecutionTicket(f.request.Root, lease, ticket); err != nil {
					t.Fatal(err)
				}
				if err = lease.Release(); err != nil {
					t.Fatal(err)
				}
			}
			f.closeSeatTerminal(t, "first")
			state := InspectReboot(f.request.Root, f.request.HostIdentity, f.request.Backends)
			if state.Status != tc.wantStatus || state.Reason != tc.wantReason {
				t.Fatalf("holder evidence rule = %+v, want %s/%s", state, tc.wantStatus, tc.wantReason)
			}
			if tc.wantRemedy != "" && !strings.Contains(state.Remedy, tc.wantRemedy) {
				t.Fatalf("holder evidence remedy = %q, want %q", state.Remedy, tc.wantRemedy)
			}
		})
	}
}

func TestHealRecoveredBootRefusesUnverifiedCurrentHolder(t *testing.T) {
	previous := previousRebootBootID
	f := newGhosttyRecoveryFixture(t, "first")
	setGhosttyRebootHolder(t, f, &previous, "previous process start")
	holder, err := HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	ticket, err := LoadExecutionTicket(f.request.Root, "first")
	if err != nil {
		t.Fatal(err)
	}
	ticket.GhosttySeat.Holder = &holder
	lease, err := AcquireLease(f.request.Root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err = lease.LockHandles("first"); err != nil {
		t.Fatal(err)
	}
	if err = WriteExecutionTicket(f.request.Root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err = lease.Release(); err != nil {
		t.Fatal(err)
	}
	original := inspectProcess
	calls := 0
	inspectProcess = func(pid int) processInfo {
		info := original(pid)
		if pid == os.Getpid() {
			calls++
			if calls > 1 {
				info.StartToken = ""
			}
		}
		return info
	}
	t.Cleanup(func() { inspectProcess = original })
	healed, err := HealRecoveredBoot(f.request.Root, f.request.HostIdentity, "")
	if err != nil || healed {
		t.Fatalf("heal with unverified current holder = %v, %v; want no transition", healed, err)
	}
}

func TestHealRecoveredBootAfterFinalSeatFailure(t *testing.T) {
	previous := previousRebootBootID
	f := newGhosttyRecoveryFixture(t, "first")
	setGhosttyRebootHolder(t, f, &previous, "previous process start")
	f.useIdleShell(t, "9999 1 9999 9999 -/bin/zsh\n")
	current, err := currentHolder()
	if err != nil {
		t.Fatal(err)
	}
	f.request.ResumeOnly = true
	f.request.RecoveryGeneration = f.binding(t).LaunchNonce
	f.atSubmit = func(j LaunchJournal) {
		f.acknowledge(t, j.GhosttySeat.Handle)
		record, err := LoadConversation(f.request.Root, "first")
		if err != nil {
			t.Fatal(err)
		}
		record.Identity.ID, err = generateNonce()
		if err != nil {
			t.Fatal(err)
		}
		record.ExecutionEvidence.ConversationID = record.Identity.ID
		lease, err := AcquireLease(f.request.Root, record.LaunchNonce)
		if err != nil {
			t.Fatal(err)
		}
		if err = lease.LockHandles("first"); err != nil {
			t.Fatal(err)
		}
		if err = WriteConversation(f.request.Root, lease, record); err != nil {
			t.Fatal(err)
		}
		if err = lease.Release(); err != nil {
			t.Fatal(err)
		}
	}
	result, err := Reconcile(f.request)
	if result.Outcome != OutcomeActionRequired || len(f.dispatched) != 1 {
		t.Fatalf("final-seat publication failure = %+v, %v", result, err)
	}
	if healed, healErr := HealRecoveredBoot(f.request.Root, f.request.HostIdentity, ""); healErr != nil || healed {
		t.Fatalf("heal with journal present = %v, %v; want no transition", healed, healErr)
	}
	journal, raw, present, err := loadOptionalJournalWithBytes(f.request.Root)
	if err != nil || !present {
		t.Fatalf("failed publication journal = present %v, %v", present, err)
	}
	lease, err := AcquireLease(f.request.Root, journal.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err = ClearJournalRaw(f.request.Root, lease, raw); err != nil {
		t.Fatal(err)
	}
	if err = lease.Release(); err != nil {
		t.Fatal(err)
	}
	if got := f.binding(t).BootID; got != previous {
		t.Fatalf("failed publication advanced boot to %q", got)
	}
	if healed, healErr := HealRecoveredBoot(f.request.Root, "foreign-host", ""); healErr != nil || healed {
		t.Fatalf("heal for foreign host = %v, %v; want no transition", healed, healErr)
	}
	// The owner closes the window on recovery boot B. The holder is stale on B,
	// not live, and must still prove which boot the recovered seat reached.
	ticket, err := LoadExecutionTicket(f.request.Root, "first")
	if err != nil {
		t.Fatal(err)
	}
	ticket.GhosttySeat.Holder.ProcessStart = "exited on recovery boot"
	rawTicket, err := json.Marshal(ticket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.request.Root.WriteFileAtomic(executionDirectory, "first.json", rawTicket, 0o600); err != nil {
		t.Fatal(err)
	}
	f.closeSeatTerminal(t, "first")
	healed, err := HealRecoveredBoot(f.request.Root, f.request.HostIdentity, "")
	if err != nil || !healed {
		t.Fatalf("heal after cleanup = %v, %v; want transition", healed, err)
	}
	if got := f.binding(t).BootID; got != current.BootID {
		t.Fatalf("healed binding boot = %q, want %q", got, current.BootID)
	}
	if state := InspectReboot(f.request.Root, f.request.HostIdentity, f.request.Backends); state.Status != "action_required" || state.Reason != "layout_absent_same_boot" {
		t.Fatalf("same-boot close after heal = %+v, want layout_absent_same_boot", state)
	}
	f.request.RecoveryGeneration = ""
	f.request.RebootGeneration = f.binding(t).LaunchNonce
	f.dispatched = nil
	windows := f.fake.windowCount()
	result, err = Reconcile(f.request)
	if err != nil || result.Outcome != OutcomeActionRequired || f.fake.windowCount() != windows || len(f.dispatched) != 0 {
		t.Fatalf("same-boot close recreated layout = %+v, %v; windows=%d dispatched=%v", result, err, f.fake.windowCount(), f.dispatched)
	}
}

func TestHealRecoveredBootAllowsOneCurrentBootExit(t *testing.T) {
	previous := previousRebootBootID
	f := newGhosttyRecoveryFixture(t, "first", "second")
	for _, handle := range []string{"first", "second"} {
		setGhosttyRebootHolderForSeat(t, f, handle, &previous, "previous process start")
	}
	f.useIdleShell(t, "9999 1 9999 9999 -/bin/zsh\n")
	f.request.ResumeOnly = true
	f.request.RecoveryGeneration = f.binding(t).LaunchNonce
	if result, err := Reconcile(f.request); err != nil || result.Outcome != OutcomeRecovered {
		t.Fatalf("complete recovery = %+v, %v", result, err)
	}
	current, err := currentHolder()
	if err != nil {
		t.Fatal(err)
	}
	binding := f.binding(t)
	binding.BootID = previous
	writeGhosttyMissingSeatBinding(t, f.request, binding)
	ticket, err := LoadExecutionTicket(f.request.Root, "first")
	if err != nil {
		t.Fatal(err)
	}
	ticket.GhosttySeat.Holder.ProcessStart = "one seat exited on recovery boot"
	lease, err := AcquireLease(f.request.Root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err = lease.LockHandles("first"); err != nil {
		t.Fatal(err)
	}
	if err = WriteExecutionTicket(f.request.Root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err = lease.Release(); err != nil {
		t.Fatal(err)
	}
	if got := ghosttyRecoveredBoot(f.request, binding, "second"); got != current.BootID {
		t.Fatalf("transition with earlier current-boot exit = %q, want %q", got, current.BootID)
	}
	healed, err := HealRecoveredBoot(f.request.Root, f.request.HostIdentity, "")
	if err != nil || !healed {
		t.Fatalf("heal with one current-boot exit = %v, %v; want transition", healed, err)
	}
	if got := f.binding(t).BootID; got != current.BootID {
		t.Fatalf("healed binding boot = %q, want %q", got, current.BootID)
	}
}

func TestRecoveryBootTransitionDoesNotBlockNextSeat(t *testing.T) {
	previous := previousRebootBootID
	f := newGhosttyRecoveryFixture(t, "first", "second")
	for _, handle := range []string{"first", "second"} {
		setGhosttyRebootHolderForSeat(t, f, handle, &previous, "previous process start")
	}
	f.closeSeatTerminal(t, "second")
	f.useIdleShell(t, "9999 1 9999 9999 -/bin/zsh\n")
	f.request.ResumeOnly = true
	f.request.RecoveryGeneration = f.binding(t).LaunchNonce
	originalRun := f.backend.run
	f.backend.run = func(ctx context.Context, args ...string) (string, error) {
		if len(args) > 0 && args[0] == "split" {
			ticket, err := LoadExecutionTicket(f.request.Root, "first")
			if err != nil {
				t.Fatal(err)
			}
			ticket.GhosttySeat.Holder.ProcessStart = "exited again on the recovery boot"
			raw, err := json.Marshal(ticket)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.request.Root.WriteFileAtomic(executionDirectory, "first.json", raw, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return originalRun(ctx, args...)
	}
	result, err := Reconcile(f.request)
	current, currentErr := currentHolder()
	if err != nil || currentErr != nil || result.Outcome != OutcomeRecovered || !slices.Equal(f.dispatched, []string{"first", "second"}) {
		t.Fatalf("recovery after earlier seat exit = %+v, %v; dispatched=%v", result, err, f.dispatched)
	}
	if got := f.binding(t).BootID; got != current.BootID {
		t.Fatalf("binding boot after current-boot exit = %q, want %q", got, current.BootID)
	}
	if _, present, err := loadOptionalJournal(f.request.Root); err != nil || present {
		t.Fatalf("recovery left a journal: present %v, %v", present, err)
	}
}

func TestGhosttySeatIntentBootTransitionValidation(t *testing.T) {
	previous := previousRebootBootID
	f := newGhosttyRecoveryFixture(t, "first", "second")
	for _, handle := range []string{"first", "second"} {
		setGhosttyRebootHolderForSeat(t, f, handle, &previous, "previous process start")
	}
	f.useIdleShell(t, "9999 1 9999 9999 -/bin/zsh\n")
	f.request.ResumeOnly = true
	f.request.RecoveryGeneration = f.binding(t).LaunchNonce
	var saved LaunchJournal
	f.atSubmit = func(j LaunchJournal) {
		if j.GhosttySeat.Handle == "second" {
			saved = j
		}
		f.acknowledge(t, j.GhosttySeat.Handle)
	}
	if result, err := Reconcile(f.request); err != nil || result.Outcome != OutcomeRecovered {
		t.Fatalf("prepare boot-only journal = %+v, %v", result, err)
	}
	if err := saved.GhosttySeat.validate(saved); err != nil {
		t.Fatalf("BootID-only candidate rejected: %v", err)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*BindingRecord)
	}{
		{name: "non-current boot", mutate: func(candidate *BindingRecord) {
			candidate.BootID = "00000000-0000-0000-0000-000000000001"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			forged := saved
			candidate := *saved.CandidateBinding
			candidate.Resources.Resources = slices.Clone(candidate.Resources.Resources)
			tc.mutate(&candidate)
			forged.CandidateBinding = &candidate
			if err := forged.GhosttySeat.validate(forged); err == nil {
				t.Fatal("forged BootID candidate accepted")
			}
		})
	}
}

func TestRecoveryGenerationRefusesAbsentLayoutWithoutCreate(t *testing.T) {
	previous := previousRebootBootID
	f := newGhosttyRecoveryFixture(t, "first")
	setGhosttyRebootHolder(t, f, &previous, "previous process start")
	f.closeSeatTerminal(t, "first")
	f.request.ResumeOnly = true
	f.request.RecoveryGeneration = f.binding(t).LaunchNonce
	windows := f.fake.windowCount()
	result, err := Reconcile(f.request)
	if err != nil || result.Outcome != OutcomeActionRequired || result.Reason != "previous_boot_layout_absent" {
		t.Fatalf("absent delegated recovery = %+v, %v", result, err)
	}
	if f.fake.windowCount() != windows || len(f.dispatched) != 0 {
		t.Fatalf("absent recovery created or restarted a seat: windows=%d dispatched=%v", f.fake.windowCount(), f.dispatched)
	}
}

func TestRecoveryGenerationRefusesJournalWithoutCreate(t *testing.T) {
	previous := previousRebootBootID
	f := newGhosttyRecoveryFixture(t, "first")
	setGhosttyRebootHolder(t, f, &previous, "previous process start")
	f.useIdleShell(t, "9999 1 9999 9999 -/bin/zsh\n")
	var saved LaunchJournal
	f.atSubmit = func(j LaunchJournal) { saved = j; f.acknowledge(t, j.GhosttySeat.Handle) }
	if result, err := Reconcile(f.request); err != nil || result.Outcome != OutcomeRecovered {
		t.Fatalf("prepare journal = %+v, %v", result, err)
	}
	lease, err := AcquireLease(f.request.Root, saved.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err = WriteJournal(f.request.Root, lease, saved); err != nil {
		t.Fatal(err)
	}
	if err = lease.Release(); err != nil {
		t.Fatal(err)
	}
	f.request.ResumeOnly = true
	f.request.RecoveryGeneration = f.binding(t).LaunchNonce
	f.dispatched = nil
	windows := f.fake.windowCount()
	result, err := Reconcile(f.request)
	if err != nil || result.Outcome != OutcomeActionRequired || result.Reason != "launch_journal_present" {
		t.Fatalf("journaled delegated recovery = %+v, %v", result, err)
	}
	if f.fake.windowCount() != windows || len(f.dispatched) != 0 {
		t.Fatalf("journaled recovery created or restarted a seat: windows=%d dispatched=%v", f.fake.windowCount(), f.dispatched)
	}
}

func TestRecoveryGenerationRejectsCurrentBootExitAtSeatLease(t *testing.T) {
	previous := previousRebootBootID
	f := newGhosttyRecoveryFixture(t, "first")
	setGhosttyRebootHolder(t, f, &previous, "previous process start")
	f.useIdleShell(t, "9999 1 9999 9999 -/bin/zsh\n")
	current, err := currentHolder()
	if err != nil {
		t.Fatal(err)
	}
	f.request.ResumeOnly = true
	f.request.RecoveryGeneration = f.binding(t).LaunchNonce
	preflights := 0
	f.request.Preflight = func() error {
		preflights++
		if preflights != 2 {
			return nil
		}
		// The outer recovery preview has passed. A current-boot exit appears
		// while the per-seat lease is being acquired.
		ticket, err := LoadExecutionTicket(f.request.Root, "first")
		if err != nil {
			return err
		}
		ticket.GhosttySeat.Holder.BootID = current.BootID
		ticket.GhosttySeat.Holder.ProcessStart = "current-boot process start"
		raw, err := json.Marshal(ticket)
		if err != nil {
			return err
		}
		_, err = f.request.Root.WriteFileAtomic(executionDirectory, "first.json", raw, 0o600)
		return err
	}
	result, err := Reconcile(f.request)
	if err != nil || result.Outcome != OutcomeActionRequired || result.Reason != "layout_present" {
		t.Fatalf("raced recovery = %+v, %v; want current-boot refusal", result, err)
	}
	if len(f.dispatched) != 0 {
		t.Fatalf("current-boot exit dispatched a restart: %v", f.dispatched)
	}
}

func TestRecoveryGenerationRejectsChangedBinding(t *testing.T) {
	previous := previousRebootBootID
	f := newGhosttyRecoveryFixture(t, "first")
	setGhosttyRebootHolder(t, f, &previous, "previous process start")
	f.useIdleShell(t, "9999 1 9999 9999 -/bin/zsh\n")
	f.request.ResumeOnly = true
	f.request.RecoveryGeneration = "superseded-generation"
	result, err := Reconcile(f.request)
	if err != nil || result.Outcome != OutcomeActionRequired || result.Reason != "binding_changed" {
		t.Fatalf("stale delegated recovery = %+v, %v; want binding_changed", result, err)
	}
	if len(f.dispatched) != 0 {
		t.Fatalf("stale binding dispatched a restart: %v", f.dispatched)
	}
}

func TestInspectRebootSkipsHolderFromCurrentBoot(t *testing.T) {
	current, err := currentHolder()
	if err != nil {
		t.Fatal(err)
	}
	f := newGhosttyRecoveryFixture(t, "first")
	setGhosttyRebootHolder(t, f, &current.BootID, "previous process start")
	state := InspectReboot(f.request.Root, f.request.HostIdentity, f.request.Backends)
	if state.Status != "skipped" || state.Reason != "layout_present" {
		t.Fatalf("InspectReboot() = %+v; want current-boot holder left alone", state)
	}
}

func TestInspectRebootRefusesLegacyRecoveryEvidence(t *testing.T) {
	for _, tc := range []struct {
		name       string
		holderBoot *string
	}{
		{name: "empty boot id", holderBoot: new(string)},
		{name: "missing holder", holderBoot: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGhosttyRecoveryFixture(t, "first")
			setGhosttyRebootHolder(t, f, tc.holderBoot, "previous process start")
			state := InspectReboot(f.request.Root, f.request.HostIdentity, f.request.Backends)
			if state.Status != "action_required" || state.Reason != "seat_recovery_unavailable" || !strings.Contains(state.Remedy, "recover_exited_seats") {
				t.Fatalf("InspectReboot() = %+v; want recovery-evidence refusal and relaunch remedy", state)
			}
		})
	}
}

func TestInspectRebootSameBootDoesNotOfferRecovery(t *testing.T) {
	current, err := currentHolder()
	if err != nil {
		t.Fatal(err)
	}
	f := newGhosttyRecoveryFixture(t, "first")
	setGhosttyRebootHolder(t, f, &current.BootID, "previous process start")
	setGhosttyRebootBindingBoot(t, f, current.BootID)
	state := InspectReboot(f.request.Root, f.request.HostIdentity, f.request.Backends)
	if state.Status != "skipped" || state.Reason != "layout_present" {
		t.Fatalf("InspectReboot() = %+v; want same-boot layout left alone", state)
	}
}

func TestInspectRebootOffersStrictSubsetRecovery(t *testing.T) {
	previous := previousRebootBootID
	f := newGhosttyRecoveryFixture(t, "first", "second")
	setGhosttyRebootHolderForSeat(t, f, "first", &previous, "previous process start")
	setGhosttyRebootHolderForSeat(t, f, "second", &previous, "previous process start")
	f.closeSeatTerminal(t, "second")
	state := InspectReboot(f.request.Root, f.request.HostIdentity, f.request.Backends)
	if state.Status != "eligible" || state.Reason != RebootReasonPresentLayoutSeatRecovery {
		t.Fatalf("InspectReboot() = %+v; want strict-subset recovery", state)
	}
}

func TestInspectRebootRefusesUnverifiedHolder(t *testing.T) {
	previous := previousRebootBootID
	f := newGhosttyRecoveryFixture(t, "first")
	setGhosttyRebootHolder(t, f, &previous, "previous process start")
	ticket, err := LoadExecutionTicket(f.request.Root, "first")
	if err != nil {
		t.Fatal(err)
	}
	lease, err := AcquireLease(f.request.Root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lease.Release() }()
	if err := lease.LockHandles("first"); err != nil {
		t.Fatal(err)
	}
	ticket.GhosttySeat.Holder.PIDNamespace = "another namespace"
	if err := WriteExecutionTicket(f.request.Root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	state := InspectReboot(f.request.Root, f.request.HostIdentity, f.request.Backends)
	if state.Status != "action_required" || state.Reason != RebootReasonSeatRecoveryUnavailable {
		t.Fatalf("InspectReboot() = %+v; want unverified-holder refusal", state)
	}
}

func TestInspectRebootRefusesMixedBootStaleSeats(t *testing.T) {
	current, err := currentHolder()
	if err != nil {
		t.Fatal(err)
	}
	previous := previousRebootBootID
	f := newGhosttyRecoveryFixture(t, "first", "second")
	setGhosttyRebootHolderForSeat(t, f, "first", &previous, "previous process start")
	setGhosttyRebootHolderForSeat(t, f, "second", &current.BootID, "previous process start")
	state := InspectReboot(f.request.Root, f.request.HostIdentity, f.request.Backends)
	if state.Status != "action_required" || state.Reason != RebootReasonMixedBootStaleSeats || !strings.Contains(state.Remedy, "second") || !strings.Contains(state.Remedy, "amq launch --session") {
		t.Fatalf("InspectReboot() = %+v; want mixed-boot refusal with named remedy", state)
	}
}

// A second container must not resume a team whose seat was recorded in another
// pid namespace without proof that it ended: its process check there answers
// for unrelated processes.
func TestInspectRebootRefusesUnprovenSeatOfAnotherContainer(t *testing.T) {
	previous := previousRebootBootID
	f := newGhosttyRecoveryFixture(t, "first")
	setGhosttyRebootHolder(t, f, &previous, "previous process start")
	ticket, err := LoadExecutionTicket(f.request.Root, "first")
	if err != nil {
		t.Fatal(err)
	}
	ticket.GhosttySeat.Holder.PIDNamespace = "another-container"
	raw, err := json.Marshal(ticket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.request.Root.WriteFileAtomic(executionDirectory, "first.json", raw, 0o600); err != nil {
		t.Fatal(err)
	}
	f.closeSeatTerminal(t, "first")
	state := InspectReboot(f.request.Root, f.request.HostIdentity, f.request.Backends)
	if state.Status != "action_required" || state.Reason != "seat_live_or_unverified" {
		t.Fatalf("InspectReboot() = %+v, want seat_live_or_unverified", state)
	}
}
