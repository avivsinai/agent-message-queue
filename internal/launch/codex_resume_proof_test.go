package launch

import (
	"context"
	"errors"
	"testing"
	"time"
)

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
	fixture.request.CheckSeatRuntime = func(ExecutionTicket, SeatRuntimeState) (string, error) {
		t.Fatal("unsupported Codex ticket reached runtime proof")
		return "", nil
	}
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

// Review finding: The managed Codex recovery design requires Rex to finish proof before replacing the old pane.
func TestRexEmbeddedCodexProofRunsBeforeReplacement(t *testing.T) {
	fixture := newFirstGenerationCodexRexFixture(t)
	fixture.exit(t, "codex-worker")
	syncFirstGenerationCodexRexHolder(t, fixture)
	fixture.editTicket(t, "codex-worker", func(ticket *ExecutionTicket) {
		ticket.ConversationID = testConversationID
		_, executable := testExecutable(t, CodexProvider)
		plan, err := NewCodexAdapter(executable).PlanResume(ResumeRequest{PlanRequest: PlanRequest{
			Handle: ticket.Handle, AMQExecutable: ticket.AMQExecutable, SessionRoot: ticket.SessionRoot,
			ProjectRoot: ticket.ProjectRoot, Cwd: ticket.Cwd, LaunchNonce: ticket.LaunchNonce, ResumePolicy: ResumeEnabled},
			Conversation: ConversationIdentity{Provider: CodexProvider, ID: testConversationID}})
		if err != nil {
			t.Fatal(err)
		}
		ticket.TargetArgv, ticket.DynamicArgv = plan.Argv, plan.DynamicArgv
		ticket.State, ticket.Reason = ExecutionAcknowledged, "acknowledged"
	})
	called := false
	fixture.request.CheckSeatRuntime = func(ticket ExecutionTicket, state SeatRuntimeState) (string, error) {
		if state == SeatExited {
			called = true
			return "", errors.New("runtime conversation evidence unavailable for codex: proof refused")
		}
		return "wake/" + ticket.LaunchNonce, nil
	}
	got, err := Reconcile(fixture.request)
	if !called || len(fixture.replaced) != 0 {
		t.Fatalf("result=%+v called=%t replaced=%v error=%v", got, called, fixture.replaced, err)
	}
	if want := seatReplaceRecoveryRemedy(fixture.request.Session, "codex-worker"); got.Remedy != want {
		t.Fatalf("proof refusal remedy = %q, want %q", got.Remedy, want)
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
