package launch

import (
	"encoding/json"
	"errors"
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
