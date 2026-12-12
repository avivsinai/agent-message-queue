package board

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/format"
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

func TestUnreadableToolApprovalsRemovePendingControlsWithoutBecomingEmpty(t *testing.T) {
	now := time.Date(2026, time.January, 2, 15, 0, 0, 0, time.UTC)
	model := Model{Inbox: Inbox{Items: []OwnerItem{{ID: "question/example", Kind: "question"}, {ID: "tool-approval/g-old", Kind: "tool_approval", toolApprovalID: "g-old"}}}}
	set := readToolApprovals(func(time.Time) ([]ToolApproval, error) {
		return nil, errors.New("unavailable source: /private/path")
	}, now)
	if set.State != "unavailable" || set.Records == nil || len(set.Records) != 0 {
		t.Fatalf("failure became a valid empty list: %#v", set)
	}
	attachToolApprovals(&model, set)
	if !model.Inbox.ToolApprovalsUnavailable || len(model.Inbox.Items) != 1 || model.Inbox.Items[0].Kind != "question" {
		t.Fatalf("failure kept pending approval or hid ordinary work: %#v", model.Inbox)
	}
	encoded, err := json.Marshal(set)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "/private/path") {
		t.Fatal("read error leaked a path")
	}
}

func TestToolApprovalProjectionHidesPrivateAndControlText(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	const session = "native-private-session"
	record := actiongate.Request{
		Actor:          "worker-\u0085-\u202e-<img>",
		Harness:        "pi-\u0085-\u202e-<img>-" + session,
		HarnessSession: session,
		Action:         filepath.Join(home, "action-\x1b-\u0085-\u202e-<img>-"+session),
		Target:         "rm, " + filepath.Join(home, "target-\u202e-<img>-"+session),
	}
	got := toolApprovalsFromState([]actiongate.Request{record})
	if len(got) != 1 {
		t.Fatalf("projection returned %d records", len(got))
	}
	if !strings.HasPrefix(got[0].Target, "rm, target-") {
		t.Errorf("comma-list target was not labeled by part: %q", got[0].Target)
	}
	for name, value := range map[string]string{"actor": got[0].Actor, "harness": got[0].Harness, "action": got[0].Action, "target": got[0].Target} {
		if strings.Contains(value, home) || strings.Contains(value, session) || filepath.IsAbs(value) {
			t.Errorf("%s retained private text: %q", name, value)
		}
		for _, r := range value {
			if isControl(r) || format.IsBidiControl(r) {
				t.Errorf("%s retained control %U: %q", name, r, value)
			}
		}
	}
}
