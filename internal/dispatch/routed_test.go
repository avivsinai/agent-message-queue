package dispatch

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestFinishRoutedOwnerUsesSettledThrough(t *testing.T) {
	opener := thread.Entry{ID: "remote-work", Kind: format.KindTodo, From: "lead", To: []string{"host-b/builder"}, RawTime: time.Now()}
	var sent Message
	o := operation{
		Request: Request{Actor: thread.HumanHandle, Disposition: "done", Reason: "Accepted by the owner"},
		Result:  &Result{},
		Services: Services{Send: func(_ string, msg Message) (string, error) {
			sent = msg
			return "owner-settlement", nil
		}},
	}
	if err := o.finishRouted(&routedAssignment{opener: &opener}, nil); err != nil {
		t.Fatal(err)
	}
	if sent.Label != thread.SettledThrough || sent.Context[thread.SettledForContextKey] != "lead" || sent.Context["settlement_reason"] != "Accepted by the owner" || sent.Kind != format.KindDecision || sent.To != "host-b/builder" {
		t.Fatalf("owner settlement = %+v", sent)
	}
	if o.Result.Settlement != "owner-settlement" || !o.Result.BusClosed || !o.Result.Routed {
		t.Fatalf("owner finish result = %+v", o.Result)
	}
}

func TestFinishRoutedRefusesAssignee(t *testing.T) {
	opener := thread.Entry{ID: "remote-work", Kind: format.KindTodo, From: "lead", To: []string{"host-b/builder"}, RawTime: time.Now()}
	o := operation{Request: Request{Actor: "host-b/builder", Disposition: "done", Reason: "self"}, Result: &Result{}}
	o.Send = func(_ string, _ Message) (string, error) {
		t.Fatal("assignee self-finish sent a message")
		return "", nil
	}
	err := o.finishRouted(&routedAssignment{opener: &opener}, nil)
	if err == nil || !strings.Contains(err.Error(), "assignees cannot finish their own item") {
		t.Fatalf("assignee finish error = %v", err)
	}
}

func TestFinishRefusesOtherOpenAssignmentAcrossRoutedHistory(t *testing.T) {
	now := time.Now()
	local := func(id string, at time.Time) *thread.Obligation {
		return &thread.Obligation{
			Opener: &thread.Entry{ID: id, RawTime: at}, State: thread.StatePending,
			Owner: thread.Participant{Handle: "builder"}, Requester: thread.Participant{Handle: "lead"},
		}
	}
	remote := func(id string, at time.Time) *routedAssignment {
		return &routedAssignment{opener: &thread.Entry{ID: id, From: "lead", To: []string{"host-b/builder"}, RawTime: at}}
	}
	tests := []struct {
		name string
		h    history
	}{
		{name: "local before routed", h: history{requests: []*thread.Obligation{local("local-old", now.Add(-time.Second))}, routed: []*routedAssignment{remote("remote-current", now)}}},
		{name: "routed before routed", h: history{routed: []*routedAssignment{remote("remote-old", now.Add(-time.Second)), remote("remote-current", now)}}},
		{name: "routed before local", h: history{requests: []*thread.Obligation{local("local-current", now)}, routed: []*routedAssignment{remote("remote-old", now.Add(-time.Second))}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			o := operation{Request: Request{Actor: "lead", Disposition: "done"}, Result: &Result{Thread: "work/item"}, h: test.h, Services: Services{Send: func(_ string, _ Message) (string, error) {
				return "", errors.New("unexpected send")
			}}}
			err := o.finish(nil)
			if exitcode.GetExitCode(err) != exitcode.ExitActionRequired || !strings.Contains(err.Error(), "multiple open assignments") {
				t.Fatalf("mixed-history finish error = %v", err)
			}
		})
	}
}

func TestMoveRefusesOpenRoutedAssignment(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name    string
		delta   time.Duration
		code    int
		message string
	}{
		{name: "older routed beside local", delta: -time.Second, code: exitcode.ExitActionRequired, message: "multiple open assignments"},
		{name: "current routed", delta: time.Second, code: exitcode.ExitUsage, message: "move is not supported for a remote host assignment"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			local := &thread.Obligation{
				Opener: &thread.Entry{ID: "local-current", RawTime: now}, State: thread.StatePending,
				Owner: thread.Participant{Handle: "builder"}, Requester: thread.Participant{Handle: "lead"},
			}
			remote := &routedAssignment{opener: &thread.Entry{ID: "remote-assignment", From: "lead", To: []string{"host-b/builder"}, RawTime: now.Add(test.delta)}}
			o := operation{Request: Request{Actor: "lead", To: "reviewer"}, Result: &Result{Thread: "work/item"}, h: history{requests: []*thread.Obligation{local}, routed: []*routedAssignment{remote}}, Services: Services{Send: func(_ string, _ Message) (string, error) {
				return "", errors.New("unexpected send")
			}}}
			err := o.move()
			if exitcode.GetExitCode(err) != test.code || !strings.Contains(err.Error(), test.message) {
				t.Fatalf("move error = %v, want code %d containing %q", err, test.code, test.message)
			}
		})
	}
}
