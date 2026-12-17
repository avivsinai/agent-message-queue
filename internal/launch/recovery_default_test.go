//go:build darwin || linux

package launch

import (
	"slices"
	"strings"
	"testing"
)

// A mixed legacy layout recovers proven seats and stops on the first refused seat.
func TestRecoveryDefaultMixedLegacyLayoutRecoversOnlyProvenSeats(t *testing.T) {
	f := newGhosttyRecoveryFixture(t, "first", "second")
	f.useIdleShell(t, "9999 1 9999 9999 -/bin/zsh\n")
	f.markSeatProcessExited(t, "first")
	f.markSeatProcessExited(t, "second")
	ticket, err := LoadExecutionTicket(f.request.Root, "second")
	if err != nil {
		t.Fatal(err)
	}
	ticket.GhosttySeat.Holder = nil
	lease, err := AcquireLease(f.request.Root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("second"); err != nil {
		t.Fatal(err)
	}
	if err := WriteExecutionTicket(f.request.Root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	f.closeSeatTerminal(t, "second")

	result, err := Reconcile(f.request)
	if err != nil || result.Outcome != OutcomeActionRequired || result.AggregateCode != 6 {
		t.Fatalf("mixed legacy recovery = %+v, %v", result, err)
	}
	if !slices.Equal(f.dispatched, []string{"first"}) || result.Agents[0].Code != 0 || result.Agents[0].RecoveredPane == "" ||
		result.Agents[1].Code != 6 || result.Agents[1].ConversationDisposition != DispositionActionRequired {
		t.Fatalf("mixed legacy rows = %+v, dispatched=%v", result.Agents, f.dispatched)
	}
}

// Enabling recovery must not respawn an unproven Codex conversation.
func TestRecoveryDefaultCodexRefusesBeforeRespawn(t *testing.T) {
	f := newRetainedFleet(t, []string{"second"}, "")
	const handle = "second"
	_, executable := testExecutable(t, CodexProvider)
	f.req.Config.Agents[1].Adapter = CodexProvider
	f.req.Config.Agents[1].Command = []string{executable}
	f.req.Adapters[CodexProvider] = reconcileAdapter{name: CodexProvider, mode: AdapterModeCapture, available: true}
	f.agents[1].adapter = reconcileAdapter{name: CodexProvider, mode: AdapterModeCapture, available: true}
	f.agents[1].plan.AdapterMode = AdapterModeCapture
	f.agents[1].providerVersion = codexCaptureMinimumVersion
	f.agents[1].record.Identity.Provider = CodexProvider
	if err := f.lease.Release(); err != nil {
		t.Fatal(err)
	}
	lease := f.lock(testLaunchNonce, []string{handle})
	if err := WriteConversation(f.req.Root, lease, f.agents[1].record); err != nil {
		t.Fatal(err)
	}
	ticket, err := LoadExecutionTicket(f.req.Root, handle)
	if err != nil {
		t.Fatal(err)
	}
	ticket.Provider = CodexProvider
	ticket.ProviderVersion = codexCaptureMinimumVersion
	ticket.Mode = AdapterModeCapture
	override, err := codexNotifyOverride(PlanRequest{AMQExecutable: ticket.AMQExecutable, SessionRoot: ticket.SessionRoot, Handle: handle, LaunchNonce: ticket.LaunchNonce})
	if err != nil {
		t.Fatal(err)
	}
	ticket.TargetArgv = []string{executable, "-c", override}
	ticket.DynamicArgv = nil
	f.agents[1].plan.Argv = slices.Clone(ticket.TargetArgv)
	f.agents[1].plan.DynamicArgv = nil
	if err := writeExecutionTicket(f.req.Root, lease, ticket, false); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	f.lease = f.lock(testConversationID, []string{"first", "second", "observer"})

	_, _, _, _, err = chooseReconcileBackend(f.req, f.lease, f.agents, f.binding, true, false, true, &f.result, new(bool))
	if err != nil {
		t.Fatal(err)
	}
	if f.result.Outcome != OutcomeActionRequired || len(f.dispatches) != 0 {
		t.Fatalf("unproven Codex recovery = %+v, respawns=%v; want refusal before respawn", f.result, f.dispatches)
	}
	if !strings.Contains(f.result.Reason, "runtime conversation evidence unavailable for codex") {
		t.Fatalf("Codex refusal reason = %q", f.result.Reason)
	}
}
