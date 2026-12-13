package board

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/gate"
)

func TestToolApprovalReadKeepsOwnerIntentAndEveryState(t *testing.T) {
	now := time.Date(2026, time.January, 2, 15, 0, 0, 0, time.UTC)
	pending := ToolApproval{
		ID:          "g-11111111111111111111111111111111",
		Actor:       "worker",
		Session:     "work",
		Harness:     "example-harness",
		Action:      "pr_merge",
		Target:      "example.invalid/repository#11",
		Status:      "pending",
		RequestedAt: now.Add(-time.Hour),
		toolCallID:  "exact-tool-call",
	}
	returned := []ToolApproval{pending}
	for i, status := range []string{"spent", "expired", "denied", "approved"} {
		returned = append(returned, ToolApproval{
			ID:          fmt.Sprintf("g-%032x", i+2),
			Status:      status,
			RequestedAt: now.Add(-time.Duration(i+2) * time.Hour),
		})
	}
	reader := func(at time.Time) ([]ToolApproval, error) {
		if !at.Equal(now) {
			t.Fatalf("reader time = %s, want %s", at, now)
		}
		return returned, nil
	}
	set := readToolApprovals(reader, now)
	if set.State != "ready" || len(set.Records) != 5 {
		t.Fatalf("read state = %q with %d records", set.State, len(set.Records))
	}
	if set.Records[0].ID != pending.ID {
		t.Fatalf("first record = %q, want pending %q", set.Records[0].ID, pending.ID)
	}
	for i, status := range []string{"spent", "expired", "denied", "approved"} {
		if got := set.Records[i+1].Status; got != status {
			t.Errorf("history[%d] = %q, want %q", i, got, status)
		}
	}
	encoded, err := json.Marshal(set)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), pending.toolCallID) {
		t.Fatal("private tool binding leaked into the board model")
	}

	model := Model{Inbox: Inbox{Items: []OwnerItem{{ID: "question/example", Kind: "question", Since: now.Add(-2 * time.Hour)}}}}
	attachToolApprovals(&model, set)
	if len(model.Inbox.Items) != 2 || model.Inbox.Items[0].toolApprovalID != pending.ID {
		t.Fatalf("inbox = %#v, want existing question and one pending approval", model.Inbox.Items)
	}
	if model.Inbox.Items[0].ToolApproval.ToolCallID != pending.toolCallID {
		t.Fatal("the inbox lost the exact tool binding from state")
	}
	attachToolApprovals(&model, set)
	if len(model.Inbox.Items) != 2 {
		t.Fatal("a fresh companion read duplicated the approval")
	}
}

func TestBranchClaimPathsStayOutOfBoardTitle(t *testing.T) {
	path := "/private/worktrees/other"
	facts := gate.Facts{
		OwnerChannel: "terminal", ToolName: "Bash",
		ToolInput: json.RawMessage(`{"command":"git push origin HEAD:refs/heads/claimed"}`),
		Repository: gate.Repository{
			TagsComplete:            true,
			BranchWorktreesComplete: true,
			BranchWorktrees:         map[string][]string{"claimed": {path}},
		},
	}
	result, err := gate.Decide(gate.Policy{Enabled: true}, facts)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Reason, path) {
		t.Fatalf("owner reason omits claiming path: %q", result.Reason)
	}
	records := toolApprovalsFromState([]actiongate.Request{{Action: result.Action, Target: result.Target}})
	title := toolApprovalTitle(records[0])
	if strings.Contains(title, path) || !strings.Contains(title, "claimed") {
		t.Fatalf("board title = %q; want branch without raw path", title)
	}
}
