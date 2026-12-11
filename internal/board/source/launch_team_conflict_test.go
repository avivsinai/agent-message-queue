package source

import (
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/team"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestConflictingLaunchCannotConfirmEarlierObservation(t *testing.T) {
	at := time.Date(2026, 12, 8, 20, 0, 0, 0, time.UTC)
	root := filepath.Join(t.TempDir(), ".agent-mail")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{Version: 1}, false); err != nil {
		t.Fatal(err)
	}
	capture := AMQCapture{
		SessionList: []byte(`{"sessions":[{"name":"one","path":"/q/one","kind":"canonical","agents":["one-lead"]}]}`),
		Who:         []byte(`[{"name":"one","agents":[{"handle":"one-lead","identity":{"harness":"pi","observed_at":"2026-12-08T19:30:00Z","launch":{"model":"model-new"}}}]}]`),
		Doctor:      map[string][]byte{"one": []byte(`{"ops":{"agents":[{"handle":"one-lead","identity":{"harness":"pi","observed_at":"2026-12-08T19:00:00Z","launch":{"model":"model-old"}}}]}}`)},
		ThreadOpen:  []byte(`{"schema":"amq/thread-open/v1","items":[]}`), ObservedAt: at,
	}
	res := BuildAMQ(capture)
	if res.ReadFailed || len(res.Roster) != 1 {
		t.Fatalf("bad fixture %+v", res)
	}
	seat := usage.RosterKey{Session: "one", Handle: "one-lead"}
	state := board.Snapshot{BaseRoot: root, Input: board.Input{Results: []board.NamedResult{{Result: res}}}}

	repo := filepath.Dir(root)
	rec := team.Record{Schema: 1, Name: "one", Repo: repo, Session: "one", State: "open", SubjectDigest: "sha256:" + strings.Repeat("a", 64), Lead: team.Seat{Handle: "one-lead", Program: "pi", Model: "model-old", Worktree: repo}, CreatedUTC: at.Add(-3 * time.Hour).Format(time.RFC3339)}
	if err := team.EnsureRecord(root, rec); err != nil {
		t.Fatal(err)
	}
	res.AMQ.Conversations = []board.Conversation{{Session: "one", Handle: "one-lead", Provider: usage.Pi, ID: "test-1", State: "ready"}}
	state.Input.Results[0].Result = res
	state.Usage = &board.UsageView{}
	state.ModelObservations = []usage.ModelObservation{{Session: "one", Handle: "one-lead", Harness: usage.Pi, ConversationID: "test-1", At: at.Add(-2 * time.Hour), Model: "model-old"}}
	if got := state.ModelAt(seat, at); got.Status != board.ModelDeclaredUnconfirmed || got.Model != "model-old" {
		t.Fatalf("conflicting starts must retain declaration but suppress confirmation: %+v", got)
	}
}
