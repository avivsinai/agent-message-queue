package board

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/team"
)

func modelAttributionFixture(t *testing.T, history []team.SeatModel, closed time.Time) (Snapshot, time.Time) {
	t.Helper()
	created := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	root := filepath.Join(t.TempDir(), ".agent-mail")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{Version: 1}, false); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(filepath.Dir(root), "repo")
	seat := team.Seat{Handle: "alpha-1", Program: "native-harness", Model: "model-a", Worktree: repo}
	record := team.Record{
		Schema: 1, Name: "alpha", Repo: repo, Session: "alpha", State: "open",
		SubjectDigest: "sha256:" + strings.Repeat("a", 64),
		Lead:          team.Seat{Handle: "alpha-lead", Program: "native-harness", Model: "lead-model", Worktree: repo},
		Coders:        []team.Seat{seat}, CreatedUTC: created.Format(time.RFC3339),
	}
	if err := team.EnsureRecord(root, record); err != nil {
		t.Fatal(err)
	}
	if history != nil || !closed.IsZero() {
		// Seed historical files with timestamps fixed by the fixture. The
		// production writer, not this fixture, owns new model-history entries.
		if history != nil {
			record.Coders[0].Models = history
			record.Coders[0].Model = history[len(history)-1].Model
		}
		if !closed.IsZero() {
			record.State = "closed"
			record.ClosedUTC = closed.Format(time.RFC3339)
		}
		data, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		// Seed a closed historical record; EnsureRecord accepts only new open teams.
		if err := os.WriteFile(filepath.Join(root, "extensions", "amq-team", "teams", "alpha.json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return Snapshot{
		BaseRoot: root,
		Input: Input{Results: []NamedResult{{Result: Result{
			Roster: []RosterEntry{
				{Session: "alpha", Handle: "alpha-1", StartedAt: created},
				{Session: "alpha", Handle: "alpha-lead", StartedAt: created},
			},
			AMQ: &AMQContext{Conversations: []Conversation{
				{Session: "alpha", Handle: "alpha-1", Provider: "native-harness", ID: "native-1", State: "ready"},
				{Session: "alpha", Handle: "alpha-lead", Provider: "native-harness", ID: "native-lead", State: "ready"},
			}},
		}}}},
		Usage: &UsageView{},
		ModelObservations: []usage.ModelObservation{{
			Session: "alpha", Handle: "alpha-1", Harness: "native-harness",
			ConversationID: "native-1", At: created.Add(2 * time.Minute), Model: "model-a",
		}},
	}, created
}

func TestDeclaredModelUsesDeclaredModelAtEventTime(t *testing.T) {
	changed := time.Date(2026, 1, 2, 4, 0, 0, 0, time.UTC)
	history := []team.SeatModel{
		{Model: "model-a", Since: "2026-01-02T03:00:00Z"},
		{Model: "model-b", Since: changed.Format(time.RFC3339)},
	}
	state, created := modelAttributionFixture(t, history, time.Time{})
	seat := usage.RosterKey{Session: "alpha", Handle: "alpha-1"}
	before, _ := state.declaredModelAt(state.newModelAttributionContext(), seat, created.Add(30*time.Minute))
	if before.Model != "model-a" || before.Status != ModelDeclaredUnconfirmed {
		t.Fatalf("before change = %#v", before)
	}
	after, _ := state.declaredModelAt(state.newModelAttributionContext(), seat, changed.Add(time.Hour))
	if after.Model != "model-b" || after.Status != ModelDeclaredUnconfirmed {
		t.Fatalf("after change = %#v", after)
	}
}

func TestDeclaredModelIncludesDeclaredLead(t *testing.T) {
	state, created := modelAttributionFixture(t, nil, time.Time{})
	got, _ := state.declaredModelAt(state.newModelAttributionContext(), usage.RosterKey{Session: "alpha", Handle: "alpha-lead"}, created.Add(time.Hour))
	if got.Model != "lead-model" || got.Status != ModelDeclaredUnconfirmed {
		t.Fatalf("lead attribution = %#v", got)
	}
}

func TestDeclaredModelUsesHalfOpenRecordInterval(t *testing.T) {
	state, created := modelAttributionFixture(t, nil, time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC).Add(2*time.Hour))
	seat := usage.RosterKey{Session: "alpha", Handle: "alpha-1"}
	for _, at := range []time.Time{created.Add(-time.Second), created.Add(2 * time.Hour)} {
		got, _ := state.declaredModelAt(state.newModelAttributionContext(), seat, at)
		if got.Status != ModelUnknown || got.Model != "" || got.Reason != "model_history_missing" {
			t.Fatalf("at %s: %#v", at, got)
		}
	}
}
