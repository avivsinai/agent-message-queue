package source

import (
	"context"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func TestAMQReadListsPromotedOwnerInstructions(t *testing.T) {
	now := time.Date(2026, time.January, 3, 12, 0, 0, 0, time.UTC)
	runner := captureRunner{
		"amq env --json":                        []byte(`{}`),
		"amq session list --json":               []byte(`{"sessions":[]}`),
		"amq who --json":                        []byte(`[]`),
		"amq thread open --all-sessions --json": []byte(`{"schema":"amq/thread-open/v1"}`),
		"amq instruction list --me user --json": []byte(`[
			{"record":{"message_id":"open-1","type":"instruction","words":"Review the release evidence.","created":"2026-01-02T11:00:00Z"},"lifecycle":{"type":"instruction","state":"open","current_id":"open-1","assignee":"worker-a"}},
			{"record":{"message_id":"done-1","type":"decision","words":"Use the safe option.","created":"2026-01-01T11:00:00Z"},"lifecycle":{"type":"decision","state":"done","current_id":"resolve-1","assignee":"worker-b"}},
			{"record":{"message_id":"capture-1","type":"terminal_capture","words":"Unclassified words","created":"2026-01-03T11:00:00Z"},"lifecycle":{"type":"terminal_capture","state":"unpromoted"}},
			{"record":{"message_id":"conflict-1","type":"instruction","words":"Conflicted words","created":"2026-01-01T11:00:00Z"},"error_code":"conflict"}
		]`),
	}
	result := (AMQ{}).Read(context.Background(), board.Env{Now: func() time.Time { return now }, Run: runner})
	if result.Status != board.StatusOK || result.ReadFailed {
		t.Fatalf("result = %#v", result)
	}
	if len(result.Instructions) != 3 {
		t.Fatalf("instructions = %#v", result.Instructions)
	}
	open, done, conflict := result.Instructions[0], result.Instructions[1], result.Instructions[2]
	if open.ID != "open-1" || open.State != "open" || open.Assignee != "worker-a" || open.Words != "Review the release evidence." {
		t.Fatalf("open = %#v", open)
	}
	if done.ID != "done-1" || done.State != "done" || done.Type != "decision" {
		t.Fatalf("done = %#v", done)
	}
	if conflict.ID != "conflict-1" || conflict.State != "error" || conflict.ErrorCode != "conflict" {
		t.Fatalf("conflict = %#v", conflict)
	}
}
