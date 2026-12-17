package launch

import (
	"context"
	"testing"
	"time"
)

// A fresh Codex ticket has no ConversationID, so its generation and backend
// holder must identify the ready conversation record.
func TestTicketNamesConversationFirstGenerationCodexBackends(t *testing.T) {
	holder := HolderIdentity{PID: 42, ProcessStart: "start", BootID: "boot"}
	tests := []struct {
		name    string
		backend string
		bind    func(*ExecutionTicket)
	}{
		{name: "ghostty", backend: LauncherGhostty, bind: func(ticket *ExecutionTicket) {
			ticket.GhosttySeat = &ghosttyExecution{Holder: &holder}
		}},
		{name: "rex", backend: LauncherRex, bind: func(ticket *ExecutionTicket) {
			ticket.RexSeat = &rexExecution{Holder: &holder}
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ticket := ExecutionTicket{Provider: CodexProvider, Backend: test.backend, Mode: AdapterModeCapture,
				State: ExecutionSpawnAttempted, LaunchNonce: "nonce", ProviderProcess: &holder}
			test.bind(&ticket)
			record := ConversationRecord{LaunchNonce: "nonce", Identity: ConversationIdentity{Provider: CodexProvider}}
			if !ticketNamesConversation(ticket, record) {
				t.Fatal("fresh ticket does not match its backend holder and launch nonce")
			}
			if test.backend == LauncherRex && !ticketConversationMatches(ticket, record) {
				t.Fatal("Rex adoption does not use the fresh ticket predicate")
			}
			other := holder
			other.PID++
			ticket.ProviderProcess = &other
			if ticketNamesConversation(ticket, record) {
				t.Fatal("fresh ticket matched a different provider process")
			}
		})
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

// A closed first-generation Codex seat must name the fresh-seat remedy.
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

// Rex restart adoption reports the same proof gap without a stale conversation clause.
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
