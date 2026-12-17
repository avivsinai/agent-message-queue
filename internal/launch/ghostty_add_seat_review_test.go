package launch

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func seatAddReviewRequest(t *testing.T) (*fakeGhostty, ReconcileRequest) {
	t.Helper()
	_, fake, request, binding := seedGhosttyMissingSeatRefusal(t)
	writeGhosttyMissingSeatBinding(t, request, binding)
	if err := fsq.EnsureAgentDirs(request.Root.Base(), "demo-2"); err != nil {
		t.Fatal(err)
	}
	request.Config.Agents = []ProjectAgentConfig{
		{Handle: "claude", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeEnabled},
		{Handle: "codex", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeEnabled},
		{Handle: "demo-2", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeEnabled},
	}
	request.OnLive = map[string]string{"claude": OnLiveKeep, "codex": OnLiveKeep, "demo-2": OnLiveKeep}
	request.CallerContext = map[string]string{"amq_operation": "seat-add"}
	return fake, request
}

func TestGhosttyPublicJoinRequiresSinglePositionalAdd(t *testing.T) {
	for _, extra := range []int{0, 1} {
		_, request := seatAddReviewRequest(t)
		request.CallerContext = nil
		if extra == 1 {
			if err := fsq.EnsureAgentDirs(request.Root.Base(), "demo-3"); err != nil {
				t.Fatal(err)
			}
			request.Config.Agents = append(request.Config.Agents, ProjectAgentConfig{Handle: "demo-3", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: ResumeEnabled})
			request.OnLive["demo-3"] = OnLiveKeep
		}
		result, err := Reconcile(request)
		if err != nil || result.Reason != PlacementUnsupportedReason {
			t.Fatalf("unscoped join with %d extra seats = %+v, %v", extra, result, err)
		}
	}
}

func TestGhosttyAddPublishedRequiresExactCreatedBinding(t *testing.T) {
	binding := BindingRecord{LaunchNonce: "11111111-1111-4111-8111-111111111111", Resources: ResourceIdentitySet{Resources: []ResourceIdentity{{Agent: "demo-2", OpaqueID: "terminal"}}}}
	journal := LaunchJournal{Phase: JournalCreated, LaunchNonce: binding.LaunchNonce, Binding: &binding, Plan: Plan{Agents: []AgentPlan{{Handle: "demo-2"}}}}
	if !ghosttyAddPublished(journal, binding) {
		t.Fatal("exact created binding was not accepted")
	}
	journal.Phase = JournalIntent
	if ghosttyAddPublished(journal, binding) {
		t.Fatal("pre-created journal was accepted as published")
	}
	journal.Phase = JournalCreated
	other := binding
	other.Revision = "22222222-2222-4222-8222-222222222222"
	if ghosttyAddPublished(journal, other) {
		t.Fatal("different binding was accepted as published")
	}
}

func TestGhosttyAddSettlesAfterBindingWritten(t *testing.T) {
	_, request := seatAddReviewRequest(t)
	binding, err := LoadBinding(request.Root)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := AcquireLease(request.Root, binding.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lease.Release() }()
	request.HeldLease = lease
	request.ExecutionOptions = map[string]PrepareExecutionOptions{
		"claude": {RequireWake: true, WakeMode: "enabled"},
		"codex":  {RequireWake: true, WakeMode: "enabled"},
		"demo-2": {RequireWake: true, WakeMode: "enabled"},
	}
	request.CrashHook = func(stage string) error {
		if stage == "binding_written" {
			return errors.New("stop after publish")
		}
		return nil
	}
	if _, err := Reconcile(request); err == nil {
		t.Fatal("missing injected post-publish crash")
	}
	request.CrashHook = nil
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	lease, err = AcquireLease(request.Root, binding.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	request.HeldLease = lease
	result, err := Reconcile(request)
	if err != nil || result.AggregateCode != 0 {
		t.Fatalf("post-publish retry = %+v, %v", result, err)
	}
	if _, err := LoadJournal(request.Root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("post-publish journal remains: %v", err)
	}
}

func TestGhosttyStaleSingleAgentJournalDoesNotMatchOlderRevision(t *testing.T) {
	backend, _ := newFakeGhosttyBackend(t)
	request := reconcileFixture(t, backend)
	request.HostIdentity = backend.Detect().HostIdentity
	request.AMQPath = writeGhosttySleepAMQ(t)
	if result, err := Reconcile(request); err != nil || result.AggregateCode != 0 {
		t.Fatalf("first launch = %+v, %v", result, err)
	}
	binding, err := LoadBinding(request.Root)
	if err != nil {
		t.Fatal(err)
	}
	binding.Revision = "019c5a10-75d8-7eef-8db7-5ee77f70b0b0"
	writeGhosttyMissingSeatBinding(t, request, binding)
	if _, err := backend.Close(CloseRequest{Binding: binding, Root: request.Root}); err != nil {
		t.Fatal(err)
	}
	request.CrashHook = func(stage string) error {
		if stage == "journal_created" {
			return errors.New("stop after journal")
		}
		return nil
	}
	_, _ = Reconcile(request)
	request.CrashHook = nil
	result, err := Reconcile(request)
	if err != nil || result.Reason != "launch_journal_binding_conflict" {
		t.Fatalf("stale journal retry = %+v, %v", result, err)
	}
}

func TestGhosttyAddDoesNotPublishCallerOperation(t *testing.T) {
	_, request := seatAddReviewRequest(t)
	binding, err := LoadBinding(request.Root)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := AcquireLease(request.Root, binding.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lease.Release() }()
	request.HeldLease = lease
	result, err := Reconcile(request)
	if err != nil || result.AggregateCode != 0 {
		t.Fatalf("add = %+v, %v", result, err)
	}
	after, err := LoadBinding(request.Root)
	if err != nil {
		t.Fatal(err)
	}
	if after.CallerContext["amq_operation"] == "seat-add" {
		t.Fatalf("add scope escaped into binding: %+v", after.CallerContext)
	}
}

func TestGhosttyRecoveryAuthoritySurvivesAdd(t *testing.T) {
	f := newGhosttyRecoveryFixture(t, "lead", "neighbor")
	recoveryRun := f.backend.run
	f.backend.run = f.fake.run
	if err := fsq.EnsureAgentDirs(f.request.Root.Base(), "demo-2"); err != nil {
		t.Fatal(err)
	}
	f.request.Config.Agents = append(f.request.Config.Agents, ProjectAgentConfig{Handle: "demo-2", Adapter: ClaudeProvider, Command: []string{ClaudeProvider}, ResumePolicy: ResumeEnabled})
	f.request.OnLive = map[string]string{"lead": OnLiveKeep, "neighbor": OnLiveKeep, "demo-2": OnLiveKeep}
	f.request.CallerContext = map[string]string{"amq_operation": "seat-add"}
	result, err := Reconcile(f.request)
	if err != nil || result.AggregateCode != 0 {
		t.Fatalf("add = %+v, %v", result, err)
	}
	f.backend.run = recoveryRun
	ticket, err := LoadExecutionTicket(f.request.Root, "demo-2")
	if err != nil {
		t.Fatal(err)
	}
	ticket.State = ExecutionAcknowledged
	ticket.Reason = "child_spawn_acknowledged"
	if err := writeSeatAddReviewTicket(t, f.request, ticket); err != nil {
		t.Fatal(err)
	}
	f.closeSeatTerminal(t, "lead")
	f.markSeatProcessExited(t, "lead")
	f.request.CallerContext = nil
	f.request.SeatAdd = false
	f.request.OnLive = nil
	f.request.CheckSeatRuntime = func(_ ExecutionTicket, state SeatRuntimeState) (string, error) {
		if state == SeatExited {
			return "", nil
		}
		return "confirmed-runtime-report", nil
	}
	binding := f.binding(t)
	if _, err := f.backend.seatAuthority(f.request, binding); err != nil {
		t.Fatalf("seat authority after add: %v", err)
	}
}

func TestGhosttyCreatedAddJournalKeepsExecutionOptionBarrier(t *testing.T) {
	_, request := seatAddReviewRequest(t)
	base, err := LoadBinding(request.Root)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := AcquireLease(request.Root, base.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	request.HeldLease = lease
	request.ExecutionOptions = map[string]PrepareExecutionOptions{
		"claude": {RequireWake: true, WakeMode: "enabled"},
		"codex":  {RequireWake: true, WakeMode: "enabled"},
		"demo-2": {RequireWake: true, WakeMode: "enabled"},
	}
	request.CrashHook = func(stage string) error {
		if stage == "journal_created" {
			return errors.New("stop after created journal")
		}
		return nil
	}
	_, _ = Reconcile(request)
	_ = lease.Release()
	journal, err := LoadJournal(request.Root)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := LoadBinding(request.Root)
	if err != nil {
		t.Fatal(err)
	}
	ordinary := request
	ordinary.CallerContext, ordinary.ExecutionOptions, ordinary.HeldLease = nil, nil, nil
	if err := journal.ValidateRequest(ordinary); err == nil || !strings.Contains(err.Error(), "execution options changed") {
		t.Fatalf("released-reader option barrier = %v", err)
	}
	if !journalMatchesBinding(journal, binding) {
		t.Fatal("created add no longer matches its baseline binding")
	}
}

func TestGhosttyFreshAddDefiniteErrorKeepsSiblingTickets(t *testing.T) {
	f := newGhosttyRecoveryFixture(t, "lead", "neighbor")
	armed := false
	f.backend.run = func(ctx context.Context, args ...string) (string, error) {
		if armed && len(args) > 0 && args[0] == "app-generation" {
			return "restarted-generation", nil
		}
		return f.fake.run(ctx, args...)
	}
	if err := fsq.EnsureAgentDirs(f.request.Root.Base(), "demo-2"); err != nil {
		t.Fatal(err)
	}
	f.request.Config.Agents = append(f.request.Config.Agents, ProjectAgentConfig{Handle: "demo-2", Adapter: ClaudeProvider, Command: []string{ClaudeProvider}, ResumePolicy: ResumeEnabled})
	f.request.OnLive = map[string]string{"lead": OnLiveKeep, "neighbor": OnLiveKeep, "demo-2": OnLiveKeep}
	f.request.CallerContext = map[string]string{"amq_operation": "seat-add"}
	f.request.CrashHook = func(stage string) error {
		if stage == "journal_written" {
			armed = true
		}
		return nil
	}
	binding := f.binding(t)
	lease, err := AcquireLease(f.request.Root, binding.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	f.request.HeldLease = lease
	result, err := Reconcile(f.request)
	_ = lease.Release()
	if err != nil || result.AggregateCode == 0 {
		t.Fatalf("definite add = %+v, %v", result, err)
	}
	for _, handle := range []string{"lead", "neighbor"} {
		if _, err := LoadExecutionTicket(f.request.Root, handle); err != nil {
			t.Fatalf("sibling %s ticket was removed: %v", handle, err)
		}
	}
	if _, err := LoadExecutionTicket(f.request.Root, "demo-2"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("new seat ticket remains: %v", err)
	}
}

func TestGhosttyAddRefusesDeadSibling(t *testing.T) {
	f := newGhosttyRecoveryFixture(t, "lead", "neighbor")
	f.markSeatProcessExited(t, "lead")
	before := f.binding(t)
	if err := fsq.EnsureAgentDirs(f.request.Root.Base(), "demo-2"); err != nil {
		t.Fatal(err)
	}
	f.request.Config.Agents = append(f.request.Config.Agents, ProjectAgentConfig{Handle: "demo-2", Adapter: ClaudeProvider, Command: []string{ClaudeProvider}, ResumePolicy: ResumeEnabled})
	f.request.OnLive = map[string]string{"lead": OnLiveKeep, "neighbor": OnLiveKeep, "demo-2": OnLiveKeep}
	f.request.CallerContext = map[string]string{"amq_operation": "seat-add"}
	result, err := Reconcile(f.request)
	if err != nil || result.Reason != "recover lead first" {
		t.Fatalf("dead sibling add = %+v, %v", result, err)
	}
	after, err := LoadBinding(f.request.Root)
	if err != nil || len(after.Resources.Resources) != len(before.Resources.Resources) {
		t.Fatalf("dead sibling changed binding: %+v, %v", after, err)
	}
}

func TestGhosttyAddRetryAcceptsSiblingExecutionOptionCarriers(t *testing.T) {
	_, request := seatAddReviewRequest(t)
	request.ExecutionOptions = map[string]PrepareExecutionOptions{
		"claude": {RequireWake: true, WakeMode: "enabled"},
		"codex":  {RequireWake: true, WakeMode: "enabled"},
		"demo-2": {RequireWake: true, WakeMode: "enabled"},
	}
	request.CrashHook = func(stage string) error {
		if stage == "add_candidate_written" {
			return errors.New("stop after candidate")
		}
		return nil
	}
	first, err := Reconcile(request)
	if err != nil || first.AggregateCode != 6 {
		t.Fatalf("first = %+v, %v", first, err)
	}
	ticket, err := LoadExecutionTicket(request.Root, "demo-2")
	if err != nil {
		t.Fatal(err)
	}
	ticket.State = ExecutionAcknowledged
	ticket.Reason = "child_spawn_acknowledged"
	if err := writeSeatAddReviewTicket(t, request, ticket); err != nil {
		t.Fatal(err)
	}
	request.CrashHook = nil
	journal, err := LoadJournal(request.Root)
	if err != nil || journal.CandidateBinding == nil {
		t.Fatalf("candidate marker = %+v, %v", journal.CandidateBinding, err)
	}
	result, err := Reconcile(request)
	if err != nil || result.AggregateCode != 0 {
		t.Fatalf("retry with execution options = %+v, %v", result, err)
	}
}

func TestGhosttyAddRetryAdoptsAcknowledgedTicket(t *testing.T) {
	for _, stage := range []string{"backend_created", "journal_created"} {
		t.Run(stage, func(t *testing.T) {
			_, request := seatAddReviewRequest(t)
			request.CrashHook = func(current string) error {
				if current == stage {
					return errors.New("stop after live seat")
				}
				return nil
			}
			first, err := Reconcile(request)
			if stage == "journal_created" {
				t.Logf("first journal_created: %+v, %v", first, err)
			}
			if err == nil && first.AggregateCode == 0 {
				t.Fatalf("first did not stop at %s: %+v", stage, first)
			}
			ticket, err := LoadExecutionTicket(request.Root, "demo-2")
			if err != nil {
				t.Fatal(err)
			}
			ticket.State = ExecutionAcknowledged
			ticket.Reason = "child_spawn_acknowledged"
			if err := writeSeatAddReviewTicket(t, request, ticket); err != nil {
				t.Fatal(err)
			}
			request.CrashHook = nil
			journal, err := LoadJournal(request.Root)
			if err != nil {
				t.Fatal(err)
			}
			if stage == "backend_created" && journal.CandidateBinding == nil || stage == "journal_created" && journal.Binding == nil {
				t.Fatalf("missing %s marker: %+v", stage, journal)
			}
			result, err := Reconcile(request)
			if err != nil || result.AggregateCode != 0 {
				t.Fatalf("acknowledged retry = %+v, %v", result, err)
			}
			after, err := LoadExecutionTicket(request.Root, "demo-2")
			if err != nil || after.State != ExecutionAcknowledged {
				t.Fatalf("retry reset ticket: %+v, %v", after, err)
			}
		})
	}
}

func writeSeatAddReviewTicket(t *testing.T, request ReconcileRequest, ticket ExecutionTicket) error {
	t.Helper()
	data, err := json.Marshal(ticket)
	if err != nil {
		return err
	}
	_, err = request.Root.WriteFileAtomic("meta/launch/executions", ticket.Handle+".json", data, 0o600)
	return err
}

func TestGhosttyAddDispatchUsesHeldLeaseNonce(t *testing.T) {
	_, request := seatAddReviewRequest(t)
	done := make(chan error, 1)
	var child *Lease
	request.CrashHook = func(stage string) error {
		if stage != "add_candidate_written" {
			return nil
		}
		ticket, err := LoadExecutionTicket(request.Root, "demo-2")
		if err != nil {
			return err
		}
		go func() {
			var err error
			child, err = acquireExecutionLease(request.Root, ticket.LaunchNonce)
			done <- err
		}()
		return errors.New("stop after lease check")
	}
	_, _ = Reconcile(request)
	if err := <-done; err != nil {
		t.Fatalf("child could not take the dispatched lease: %v", err)
	}
	if child != nil {
		_ = child.Release()
	}
}
