package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	facts "github.com/avivsinai/agent-message-queue/usage"
)

// Plan enrichment splits one physical home into account groups. Native model
// evidence must retain the physical scan's independent complete sessions.
func TestWithUsageKeepsObservationsThroughPlanEnrichment(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 9, 9, 30, 0, 0, time.UTC)
	home := t.TempDir()
	dir := filepath.Join(home, "projects", "-work-demo")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	mapping := boardusage.Mapping{}
	var conversations []board.Conversation
	for i, id := range []string{"complete-one", "complete-two", "partial", "complete-three", "complete-four"} {
		model := "model-alt"
		if i == 0 {
			model = "model-fast"
		}
		line := fmt.Sprintf(`{"type":"assistant","timestamp":%q,"sessionId":%q,"cwd":"/work/demo","version":"2.1.300","message":{"id":"event","model":%q,"usage":{"input_tokens":100,"cache_creation_input_tokens":0,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":0},"cache_read_input_tokens":0,"output_tokens":1}}}`, now.Add(-time.Duration(i+1)*time.Minute).Format(time.RFC3339), id, model)
		if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		handle := fmt.Sprintf("builder-%d", i)
		mapping[boardusage.SessionRef{Harness: boardusage.Claude, ID: id}] = boardusage.RosterKey{Session: "alpha", Handle: handle}
		conversations = append(conversations, board.Conversation{Session: "alpha", Handle: handle, Provider: boardusage.Claude, ID: id, State: "ready"})
	}
	settings := boardusage.Settings{Enabled: true, Config: boardusage.Config{
		Homes: map[string][]string{boardusage.Claude: {home}}, BudgetWall: time.Second,
		Prices: boardusage.Prices{Models: []boardusage.Price{
			{Match: "model-fast", Rates: boardusage.Rates{Input: 1, Output: 1}},
			{Match: "model-alt", Rates: boardusage.Rates{Input: 1, Output: 1}},
		}},
	}}
	report := boardusage.Read(settings.Config, now, []string{"/work/demo"}, mapping)
	if len(report.Accounts) != 1 || report.Accounts[0].Read != 5 {
		t.Fatalf("physical read = %+v", report.Accounts)
	}
	// Localize the unresolved price to one conversation, as the reader does
	// before plan enrichment creates account groups.
	report.Accounts[0].Sessions[0].CoveragePartial = true
	report.Accounts[0].Unresolved = 1
	if got := len(report.ModelObservations(mapping)); got != 4 {
		t.Fatalf("physical observations = %d, want 4", got)
	}
	view := transcriptRequest{Now: now, Conversations: conversations, Limits: &facts.Result{}}.view(report)
	if got := len(view.ModelObservations()); got != 4 {
		t.Fatalf("complete observations after plan enrichment = %d, want 4", got)
	}
}

// Regression for #3239: a one-time sync must carry the model uses from the
// same report as its spend. The store merges them with any watch's held uses.
func TestWithUsageOneTimeReadAttachesModelUses(t *testing.T) {
	now := time.Date(2026, 12, 31, 7, 0, 0, 0, time.UTC)
	home, userHome := t.TempDir(), t.TempDir()
	t.Setenv("HOME", userHome)
	dir := filepath.Join(home, "sessions", "2026", "12", "31")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	meta := `{"type":"session_meta","payload":{"id":"thread","cwd":"/work/demo","cli_version":"0.163.0","source":"cli"}}`
	response := fmt.Sprintf(`{"timestamp":%q,"type":"token_usage_record","payload":{"thread_id":"thread","session_id":"thread","turn_id":"turn","response_id":"response","model":"model-x","usage":{"input_tokens":1,"cached_input_tokens":0,"output_tokens":1,"total_tokens":2}}}`, now.Add(-time.Minute).Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(dir, "rollout-2026-12-31T07-00-00-thread.jsonl"), []byte(meta+"\n"+response+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	conversation := board.Conversation{Session: "alpha", Handle: "worker", Provider: boardusage.Codex, ID: "thread", State: "ready"}
	env := board.Env{Dir: "/work/demo", Now: func() time.Time { return now }, Run: noGit{}}
	settings := boardusage.Settings{Enabled: true, Config: boardusage.Config{
		Homes: map[string][]string{boardusage.Codex: {home}}, BudgetWall: time.Second,
	}}
	model := withUsage(context.Background(), board.Model{Conversations: []board.Conversation{conversation}}, env, settings, nil, nil)
	uses := model.Usage.ModelUses()["alpha/worker"]
	if len(uses) != 1 || uses[0].ConversationID != "thread" || uses[0].Model != "model-x" || uses[0].Uses != 1 {
		t.Fatalf("one-time model uses = %+v, want thread/model-x", uses)
	}
}
