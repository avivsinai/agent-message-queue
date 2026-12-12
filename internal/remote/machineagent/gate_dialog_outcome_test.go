package machineagent

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

func TestGateMirrorPublishesOnlyFinalStoreOutcome(t *testing.T) {
	f := standalone(t)
	b := liveSession(t, "alpha")
	if err := binding.WriteNamed(b); err != nil {
		t.Fatal(err)
	}
	activeChannel(t, f.s, b, machineChanA)
	f.groupState(t, machineChanA)
	dir, err := dialog.DirFor("alpha")
	if err != nil {
		t.Fatal(err)
	}
	options := []dialog.Option{{N: 1, Label: "Allow once", Value: "allow"}, {N: 2, Label: "Deny", Value: "deny", Deny: true}}
	req := dialog.Request{ID: dialog.NewID(), Harness: "claude", Tool: "Bash", Text: "$ gh pr merge 42", Options: options, OpenedAt: time.Now()}
	if err := dialog.Open(dir, req); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	f.s.dialogTick(now)
	msgs := f.agentMessages(machineChanA)
	if len(msgs) != 1 {
		t.Fatalf("posts = %+v", msgs)
	}
	if _, err := dialog.WriteAnswer(dir, dialog.Answer{ID: req.ID, Option: 1, By: dialog.ByBuzz}); err != nil {
		t.Fatal(err)
	}
	if _, err := dialog.RecordOwnerDecision(dir, dialog.Resolved{ID: req.ID, Outcome: dialog.OutcomeAllowed,
		Label: "Allow once", By: dialog.ByBuzz, At: now.Add(-time.Millisecond)}); err != nil {
		t.Fatal(err)
	}
	f.s.dialogTick(now)
	if edits := f.agentEdits(machineChanA, msgs[0].ID); len(edits) != 0 {
		t.Fatalf("private owner proof reached the mirror: %+v", edits)
	}
	if _, err := dialog.Resolve(dir, dialog.Resolved{ID: req.ID, Outcome: dialog.OutcomeExpired,
		Label: "one-way approval expired; retry the tool", By: dialog.ByTimeout, At: now.Add(time.Millisecond)}); err != nil {
		t.Fatal(err)
	}
	f.s.dialogTick(now.Add(2 * time.Millisecond))
	edits := f.agentEdits(machineChanA, msgs[0].ID)
	if len(edits) != 1 || !strings.Contains(edits[0].Content, "Expired") || strings.Contains(edits[0].Content, "Allow once (Buzz)") {
		t.Fatalf("mirror edits = %+v", edits)
	}
}
