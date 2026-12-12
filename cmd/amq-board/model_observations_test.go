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
	limits := make(chan facts.Result, 1)
	limits <- facts.Result{}
	env := board.Env{Dir: t.TempDir(), Now: func() time.Time { return now }, Run: noGit{}}
	model := withUsage(context.Background(), board.Model{Conversations: conversations}, env, settings, limits,
		func(_ boardusage.Config, _ time.Time, _ []string, _ boardusage.Mapping) boardusage.Report {
			report := boardusage.Read(settings.Config, now, []string{"/work/demo"}, mapping)
			if len(report.Accounts) != 1 || report.Accounts[0].Read != 5 {
				t.Fatalf("physical read = %+v", report.Accounts)
			}
			// Localize the unresolved price to one conversation, as the reader
			// does before plan enrichment creates account groups.
			report.Accounts[0].Sessions[0].CoveragePartial = true
			report.Accounts[0].Unresolved = 1
			if got := len(report.ModelObservations(mapping)); got != 4 {
				t.Fatalf("physical observations = %d, want 4", got)
			}
			return report
		})
	if got := len(model.Usage.ModelObservations()); got != 4 {
		t.Fatalf("complete observations after plan enrichment = %d, want 4", got)
	}
}
