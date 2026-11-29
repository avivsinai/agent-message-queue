package source

import (
	"context"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func TestHistoryReadsTheAnswerReceiptFromTheAskerMailbox(t *testing.T) {
	metadata := `{"schema":"amq/thread-list/v1","base_root":"/base","threads":[{"thread_id":"decision","message_ids":["ask","answer"],"roots":[{"root":"/base/source","session":"source","agents":["asker"],"message_ids":["ask","answer"]}]}],"coverage":{"complete":true}}`
	body := `[{"id":"ask","thread":"decision","from":"asker","to":["user"],"kind":"question","created":"2026-11-29T08:00:00Z"},{"id":"answer","thread":"decision","from":"user","to":["asker"],"kind":"answer","refs":["ask"],"created":"2026-11-29T09:00:00Z"}]`
	runner := captureRunner{
		"amq thread list --all-sessions --json": []byte(metadata),
		"amq thread --id decision --agents asker --message-ids ask,answer --include-body --json --root /base/source": []byte(body),
		"amq receipts list --root /base/source --me asker --msg-id answer --stage drained --json":                    []byte(`{"count":1,"receipts":[{"msg_id":"answer","sender":"user","consumer":"asker","stage":"drained","emitted_at":"2026-11-29T09:10:00Z"}]}`),
	}
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	env := board.Env{Dir: "/project", Now: func() time.Time { return now }, Run: runner}
	result, _, _, receipts := ReadHistory(context.Background(), env, "/base", nil, nil)
	if result.Status != board.StatusOK {
		t.Fatalf("history is degraded: %s", result.Detail)
	}
	got := receipts["/base#answer"]
	if got.Asker != "asker" || got.ReadAt.Format(time.RFC3339Nano) != "2026-11-29T09:10:00Z" {
		t.Fatalf("receipt = %+v, want asker and its drained time", got)
	}
}
