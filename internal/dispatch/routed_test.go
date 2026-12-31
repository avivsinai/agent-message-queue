package dispatch

import (
	"strings"
	"testing"
	"time"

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
