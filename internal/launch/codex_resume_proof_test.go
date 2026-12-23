package launch

import (
	"context"
	"testing"
	"time"
)

func realCodexSpawnExecution(ticket ExecutionTicket) bool {
	holder := ticket.SeatExecHolder()
	return ticket.Provider == CodexProvider && ticket.State == ExecutionSpawnAttempted && ticket.LaunchNonce != "" &&
		ticket.ProviderProcess != nil && holder != nil && sameProcessHolder(*holder, *ticket.ProviderProcess)
}

// A fresh Codex ticket has no ConversationID, so its generation and Rex
// holder must identify the ready conversation record.
func TestTicketNamesConversationFirstGenerationCodexRex(t *testing.T) {
	holder := HolderIdentity{PID: 42, ProcessStart: "start", BootID: "boot"}
	ticket := ExecutionTicket{Provider: CodexProvider, Backend: LauncherRex, Mode: AdapterModeCapture,
		State: ExecutionSpawnAttempted, LaunchNonce: "nonce", ProviderProcess: &holder,
		RexSeat: &rexExecution{Holder: &holder}}
	record := ConversationRecord{LaunchNonce: "nonce", Identity: ConversationIdentity{Provider: CodexProvider}}
	if !ticketNamesConversation(ticket, record) {
		t.Fatal("fresh ticket does not match its Rex holder and launch nonce")
	}
	if !ticketConversationMatches(ticket, record) {
		t.Fatal("Rex adoption does not use the fresh ticket predicate")
	}
	other := holder
	other.PID++
	ticket.ProviderProcess = &other
	if ticketNamesConversation(ticket, record) {
		t.Fatal("fresh ticket matched a different provider process")
	}
}

func newFirstGenerationCodexRexFixture(t *testing.T) *rexRecoveryFixture {
	t.Helper()
	handles := []string{"first", "codex-worker"}
	backend, fake := newFakeRexBackend(t)
	backend.healthTimeout, backend.healthPoll = 10*time.Second, time.Millisecond
	request := rexReconcileRequest(t, backend)
	request.Root = tmuxTestRoot(t, handles...)
	request.Config.RecoverExitedSeats = true
	request.Adapters[ClaudeProvider] = ghosttyTestClaude{reconcileAdapter{name: ClaudeProvider, mode: AdapterModeMint, available: true}}
	request.AMQPath = writeGhosttySleepAMQ(t)
	request.Config.Agents = nil
	_, executable := testExecutable(t, CodexProvider)
	native := false
	request.Adapters[CodexProvider] = changingCodexPlanAdapter{CodexAdapter: NewCodexAdapter(executable), native: &native}
	request.Config.Agents = append(request.Config.Agents,
		ProjectAgentConfig{Handle: "first", Adapter: ClaudeProvider, Command: []string{ClaudeProvider}, ResumePolicy: ResumeEnabled},
		ProjectAgentConfig{Handle: "codex-worker", Adapter: CodexProvider, Command: []string{CodexProvider}, ResumePolicy: ResumeEnabled})
	if result, err := Reconcile(request); err != nil || result.AggregateCode != 0 || result.Outcome != OutcomeCreated {
		t.Fatalf("first launch = %+v, %v", result, err)
	}
	fixture := &rexRecoveryFixture{request: request, backend: backend, fake: fake}
	for _, handle := range handles {
		fixture.acknowledge(t, handle, fixture.pane(t, handle))
	}
	initial := map[string]bool{}
	for _, pane := range fake.launched().Panes {
		initial[pane.ID] = true
	}
	fake.onProcess = func(block string) {
		if initial[block] {
			return
		}
		initial[block] = true
		handle := ""
		for _, pane := range fake.launched().Panes {
			if pane.ID == block {
				handle = pane.Label
			}
		}
		fixture.replaced = append(fixture.replaced, handle)
		fixture.acknowledge(t, handle, block)
	}
	ticket, err := LoadExecutionTicket(request.Root, "codex-worker")
	if err != nil {
		t.Fatal(err)
	}
	codexHome := t.TempDir()
	writeCodexRollout(t, codexHome, testConversationID, ticket.Cwd)
	if _, err := RecordCodexNotify(request.Root, "codex-worker", ticket.AMQExecutable, codexHome, codexNotifyTestPayload(testConversationID, ticket.Cwd)); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func syncFirstGenerationCodexRexHolder(t *testing.T, fixture *rexRecoveryFixture) {
	t.Helper()
	fixture.editTicket(t, "codex-worker", func(ticket *ExecutionTicket) {
		if ticket.ProviderProcess != nil && ticket.RexSeat != nil && ticket.RexSeat.Holder != nil {
			ticket.ProviderProcess.ProcessStart = ticket.RexSeat.Holder.ProcessStart
		}
	})
}

// Review finding: only tmux records the previous generation the Codex
// replacement proof needs, so Rex must refuse embedded Codex recovery with a
// typed reason before replacing any pane.
func TestRexFirstGenerationCodexRecoveryRefusal(t *testing.T) {
	fixture := newFirstGenerationCodexRexFixture(t)
	fixture.exit(t, "codex-worker")
	syncFirstGenerationCodexRexHolder(t, fixture)
	got, err := Reconcile(fixture.request)
	if err != nil {
		t.Fatal(err)
	}
	wantReason := "seat codex-worker: runtime conversation evidence unavailable for codex; start fresh with amq launch seat replace --session collab --handle codex-worker"
	wantRemedy := "amq launch seat replace --session collab --handle codex-worker"
	if got.AggregateCode != 6 || got.Outcome != OutcomeActionRequired || got.Reason != wantReason || got.Remedy != wantRemedy || len(fixture.replaced) != 0 {
		t.Fatalf("result=%+v replaced=%v, want exact refusal %q and remedy %q", got, fixture.replaced, wantReason, wantRemedy)
	}
}

// Review finding: a restarted Rex layout cannot prove embedded Codex resume,
// so adoption must refuse with a typed reason rather than admit the seat.
func TestRexFirstGenerationCodexAdoptionRefusal(t *testing.T) {
	fixture := newFirstGenerationCodexRexFixture(t)
	fixture.restart(t, "", false)
	fixture.fake.restart("019c5a10-75d8-7eef-8db7-ffffffffffff", "")
	for _, agent := range fixture.request.Config.Agents {
		fixture.editTicket(t, agent.Handle, func(ticket *ExecutionTicket) {
			ticket.RexSeat.Holder.ProcessStart = "previous process start"
		})
	}
	syncFirstGenerationCodexRexHolder(t, fixture)
	binding := fixture.binding(t)
	lease, err := AcquireLease(fixture.request.Root, binding.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lease.Release() }()
	request := fixture.request
	request.Context = context.Background()
	adopted, evidence, err := adoptRestartedLayout(request, lease, fixture.backend, fixture.backend.Detect(), binding, LauncherRex)
	want := "a seat cannot come back after the restart: seat codex-worker: runtime conversation evidence unavailable for codex"
	if adopted != nil || err != nil || evidence != want {
		t.Fatalf("adopted=%+v evidence=%q error=%v, want exact evidence %q", adopted, evidence, err, want)
	}
}
