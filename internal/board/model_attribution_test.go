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
		Usage: &UsageView{ModelObservations: []usage.ModelObservation{{
			Session: "alpha", Handle: "alpha-1", Harness: "native-harness",
			ConversationID: "native-1", At: created.Add(2 * time.Minute), Model: "model-a",
		}}},
	}, created
}

func TestModelAtConfirmsOnlyExactNativeBinding(t *testing.T) {
	state, created := modelAttributionFixture(t, nil, time.Time{})
	seat := usage.RosterKey{Session: "alpha", Handle: "alpha-1"}
	query := created.Add(time.Hour)
	got := state.ModelAt(seat, query)
	if got.Model != "model-a" || got.Status != ModelConfirmed || got.Reason != "" || got.Team != "alpha" || got.RepoLabel != "repo" {
		t.Fatalf("confirmed attribution = %#v", got)
	}
	state.Usage.ModelObservations = append(state.Usage.ModelObservations, usage.ModelObservation{
		Harness: "native-harness", ConversationID: "unbound", At: created.Add(3 * time.Minute), Model: "different-model",
	})
	if got = state.ModelAt(seat, query); got.Status != ModelConfirmed {
		t.Fatalf("another conversation changed the attribution: %#v", got)
	}
	state.Usage.ModelObservations[0].Model = "different-model"
	got = state.ModelAt(seat, query)
	if got.Model != "" || got.Status != ModelUnknown || got.Reason != "model_mismatch" {
		t.Fatalf("mismatch = %#v", got)
	}
}

func TestModelAtKeepsDeclarationWhenConfirmationIsUnavailable(t *testing.T) {
	state, created := modelAttributionFixture(t, nil, time.Time{})
	seat := usage.RosterKey{Session: "alpha", Handle: "alpha-1"}
	for name, observations := range map[string][]usage.ModelObservation{
		"no rows":     nil,
		"empty model": {{Harness: "native-harness", ConversationID: "native-1", At: created.Add(time.Minute)}},
		"before seat start": {{Harness: "native-harness", ConversationID: "native-1",
			At: created.Add(-time.Minute), Model: "different-model"}},
	} {
		t.Run(name, func(t *testing.T) {
			state.Usage.ModelObservations = observations
			got := state.ModelAt(seat, created.Add(time.Hour))
			if got.Model != "model-a" || got.Status != ModelDeclaredUnconfirmed {
				t.Fatalf("attribution = %#v", got)
			}
		})
	}
}

func TestModelAtUsesDeclaredModelAtEventTime(t *testing.T) {
	changed := time.Date(2026, 1, 2, 4, 0, 0, 0, time.UTC)
	history := []team.SeatModel{
		{Model: "model-a", Since: "2026-01-02T03:00:00Z"},
		{Model: "model-b", Since: changed.Format(time.RFC3339)},
	}
	state, created := modelAttributionFixture(t, history, time.Time{})
	seat := usage.RosterKey{Session: "alpha", Handle: "alpha-1"}
	before := state.ModelAt(seat, created.Add(30*time.Minute))
	if before.Model != "model-a" || before.Status != ModelConfirmed {
		t.Fatalf("before change = %#v", before)
	}
	state.Usage.ModelObservations = append(state.Usage.ModelObservations, usage.ModelObservation{
		Harness: "native-harness", ConversationID: "native-1", At: changed.Add(time.Minute), Model: "model-b",
	})
	after := state.ModelAt(seat, changed.Add(time.Hour))
	if after.Model != "model-b" || after.Status != ModelConfirmed {
		t.Fatalf("after change = %#v", after)
	}
}

func TestModelAtIncludesDeclaredLead(t *testing.T) {
	state, created := modelAttributionFixture(t, nil, time.Time{})
	state.Usage.ModelObservations = append(state.Usage.ModelObservations, usage.ModelObservation{
		Harness: "native-harness", ConversationID: "native-lead", At: created.Add(time.Minute), Model: "lead-model",
	})
	got := state.ModelAt(usage.RosterKey{Session: "alpha", Handle: "alpha-lead"}, created.Add(time.Hour))
	if got.Model != "lead-model" || got.Status != ModelConfirmed {
		t.Fatalf("lead attribution = %#v", got)
	}
}

func TestModelAtUsesHalfOpenRecordInterval(t *testing.T) {
	state, created := modelAttributionFixture(t, nil, time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC).Add(2*time.Hour))
	seat := usage.RosterKey{Session: "alpha", Handle: "alpha-1"}
	for _, at := range []time.Time{created.Add(-time.Second), created.Add(2 * time.Hour)} {
		got := state.ModelAt(seat, at)
		if got.Status != ModelUnknown || got.Model != "" || got.Reason != "model_history_missing" {
			t.Fatalf("at %s: %#v", at, got)
		}
	}
}
