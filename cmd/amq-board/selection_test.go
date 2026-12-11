package main

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/format"
)

func TestBoardDecisionsJSONWrapsAndPreservesEmptySubject(t *testing.T) {
	record := board.Message{
		ID: "untitled", Key: "/base#untitled", Kind: format.KindDecision,
		From: "lead", Created: "2026-11-01T12:00:00Z",
		Body: "Choice without a subject",
		Context: map[string]any{"decision": map[string]any{
			"decided": "Keep the behavior", "door": format.DoorTwoWay,
			"options": []any{map[string]any{"label": "Keep the behavior"}, map[string]any{"label": "Change it"}},
		}},
	}
	state := board.Snapshot{Messages: map[string]board.Message{record.Key: record}}.WithPublicLabelKey([]byte("0123456789abcdef0123456789abcdef"))
	var out strings.Builder
	if err := writeSelection(t.Context(), &out, state, board.Model{}, "decisions", "", true); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Decisions struct {
			Total   int `json:"total"`
			Records []struct {
				Subject string `json:"subject"`
				Text    string `json:"text"`
			} `json:"records"`
		} `json:"decisions"`
	}
	if err := json.Unmarshal([]byte(out.String()), &got); err != nil {
		t.Fatal(err)
	}
	if got.Decisions.Total != 1 || len(got.Decisions.Records) != 1 {
		t.Fatalf("decisions wrapper = %s", out.String())
	}
	row := got.Decisions.Records[0]
	if row.Subject != "" || row.Text != "Keep the behavior" {
		t.Fatalf("machine-facing subject or text changed: %+v", row)
	}
}

func TestBoardModelsJSONPreservesReportSchema(t *testing.T) {
	m := board.Model{Schema: board.Schema, Models: &board.ModelsReport{Schema: 1, Models: []board.ModelQuality{}}}
	var out strings.Builder
	if err := writeSelection(t.Context(), &out, board.Snapshot{}, m, "models", "", true); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Schema string `json:"schema"`
		Models struct {
			Schema int `json:"schema"`
		} `json:"models"`
	}
	if err := json.Unmarshal([]byte(out.String()), &got); err != nil {
		t.Fatal(err)
	}
	if got.Schema != board.Schema || got.Models.Schema != 1 {
		t.Fatalf("board schema %q or report schema %d was lost: %s", got.Schema, got.Models.Schema, out.String())
	}
}

func TestBoardViewShowsOnlyTheRequestedSection(t *testing.T) {
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	card := board.Card{ID: "pr-42", Title: "Fix startup", UpdatedAt: now}
	m := board.Model{
		Schema: "amq/board/v3", Version: "test", Project: "demo", Sessions: []string{"work"},
		GeneratedAt: now, PublishedAt: now.Add(-time.Hour), PublishedAgeSeconds: 3600, Stale: true, Generation: 3,
		Historical: []board.Card{{ID: "closed", Title: "Completed task"}},
		Forge:      []board.Card{card}, Flow: []board.StageView{{Title: "Building", CardIDs: []string{card.ID}}},
		Sources:  []board.SourceView{{Name: "git", Status: board.StatusDegraded}},
		Stations: []board.Station{},
		Inbox:    board.Inbox{Items: []board.OwnerItem{{ID: "question", Title: "Choose retry", Kind: "question", Summary: "Select one policy", Since: now}}},
	}
	m.Projects = &board.ProjectSet{SchemaVersion: 1, State: "ready", ErrorCodes: []string{}, Teams: []board.ProjectTeam{}, Projects: []board.Project{{ProjectRecord: board.ProjectRecord{
		SchemaVersion: 1, Key: "alpha", Title: "Public documentation", Status: "paused", Recorded: true, UpdatedAt: now.Format(time.RFC3339),
		Areas: []board.ProjectArea{}, Pieces: []board.ProjectPiece{}, Tasks: []board.ProjectTask{},
	}}}}
	m.Projects.StateLabels = map[string]string{
		"being_built": "being built", "done": "done", "failed": "failed",
		"not_started": "not started", "waiting_on_you": "waiting on you", "with_reviewers": "PR open",
	}
	m.Columns = []board.ColumnView{{Title: "Work", Cards: []board.Card{card}}}
	m.Dormant = []board.DormantMailboxes{{Session: "work", Count: 1}}
	m.Next = []board.NextAction{{CardID: card.ID, Reason: "Review"}}
	m.Usage = &board.UsageView{PricesAsOf: "2026-11-01"}
	m.Requests.Recent = []board.Request{{Message: board.Message{ID: "request", Body: "body excluded from summary", Kind: "todo", To: []string{"worker"}}}}
	serialized, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var model map[string]json.RawMessage
	if err := json.Unmarshal(serialized, &model); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ view, start, end, fields string }{
		{"inbox", "\n== Inbox ==", "\n== Next ==", "inbox"},
		{"home", "\n== Home ==", "\n== Flow ==", "home"},
		{"flow", "\n== Flow ==", "\n== Floor ==", "flow cards"},
		{"floor", "\n== Floor ==", "\n== Work (", "stations dormant_mailboxes"},
		{"cost", "usage: fleet ", "\n== Inbox ==", "usage"},
		{"requests", "\n== Requests (", "\n== Roster ==", "requests"},
		{"projects", "Paused. No pieces yet", "\n== History ==", "projects"},
		{"roadmap", "Nothing on the roadmap yet: no pieces are recorded.", "\n== Flow ==", "projects"},
		{"history", "\n== History ==", "\n== Flow ==", "historical"},
		{"sources", "sources: ", "usage: fleet ", "sources"},
		{"next", "\n== Next ==", "\n== Flow ==", "next cards"},
	} {
		t.Run(tc.view, func(t *testing.T) {
			var out strings.Builder
			if err := writeSelection(t.Context(), &out, board.Snapshot{}, m, tc.view, "", false); err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(out.String(), "STALE") || !strings.Contains(out.String(), tc.start) || strings.Contains(out.String(), tc.end) {
				t.Fatalf("wrong section for %s: %s", tc.view, out.String())
			}
			out.Reset()
			if err := writeSelection(t.Context(), &out, board.Snapshot{}, m, tc.view, "", true); err != nil {
				t.Fatal(err)
			}
			var got map[string]json.RawMessage
			if err := json.Unmarshal([]byte(out.String()), &got); err != nil {
				t.Fatal(err)
			}
			var view string
			if err := json.Unmarshal(got["view"], &view); err != nil || view != tc.view {
				t.Fatalf("view = %q", view)
			}
			delete(got, "view")
			for _, key := range strings.Fields("schema version generated_at published_at stale published_age_seconds project sessions generation " + tc.fields) {
				val, ok := got[key]
				if !ok {
					t.Fatalf("missing %s", key)
				}
				delete(got, key)
				switch key {
				case "home":
					var selected struct {
						Needs []struct{ Title string }
						Flow  []struct{ Title string }
					}
					if err := json.Unmarshal(val, &selected); err != nil || len(selected.Needs) != 1 || selected.Needs[0].Title != "Choose retry" || len(selected.Flow) != 1 {
						t.Errorf("home = %s", val)
					}
				case "cards":
					var named []struct{ ID, Title string }
					if err := json.Unmarshal(val, &named); err != nil || len(named) != 1 || named[0].ID != card.ID || named[0].Title != card.Title {
						t.Errorf("named cards = %s", val)
					}
				case "requests":
					var summary struct{ Recent int }
					if err := json.Unmarshal(val, &summary); err != nil || summary.Recent != 1 || strings.Contains(string(val), "body excluded from summary") {
						t.Errorf("requests = %s", val)
					}
				case "projects":
					var selected, full any
					if err := json.Unmarshal(val, &selected); err != nil {
						t.Fatal(err)
					}
					if err := json.Unmarshal(model[key], &full); err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(selected, full) {
						t.Errorf("selected projects differ: selected=%s full=%s", val, model[key])
					}
				default:
					normalized, err := json.Marshal(val)
					if err != nil || string(normalized) != string(model[key]) {
						t.Errorf("selected %s differs from full JSON: selected=%s full=%s", key, val, model[key])
					}
				}
			}
			if len(got) != 0 {
				t.Errorf("unrequested fields: %v", got)
			}
		})
	}
}

// x36b.13: the published bead and forge identities could not be reopened with --task.
func TestBoardTaskResolvesPublishedIDs(t *testing.T) {
	bead, _ := board.Bead("agent-message-queue-m0ef")
	forge, _ := board.GitHubRepoRef("avivsinai/agent-message-queue", 1664)
	m := board.Model{Columns: []board.ColumnView{{Cards: []board.Card{{ID: "current", Aliases: []string{"tracker:42"}, Refs: []board.Ref{bead}}}}}, Forge: []board.Card{{ID: forge.String(), Refs: []board.Ref{forge}}},
		Historical: []board.Card{{ID: "closed"}}, Redirects: map[string]string{"old": "current"}}
	for _, tc := range []struct{ query, want, redirected string }{
		{"agent-message-queue-m0ef", "current", ""}, {forge.String(), forge.String(), ""}, {forge.ID, forge.String(), ""}, {"1664", forge.String(), ""}, {"#1664", forge.String(), ""}, {"tracker:42", "current", ""}, {"closed", "closed", ""}, {"old", "current", "old"}, {"missing", "", ""},
	} {
		t.Run(tc.query, func(t *testing.T) {
			var out strings.Builder
			err := writeSelection(t.Context(), &out, board.Snapshot{}, m, "", tc.query, true)
			if tc.want == "" {
				if exitcode.GetExitCode(err) != exitcode.ExitNotFound || out.Len() != 0 {
					t.Fatalf("missing task: output %q, err %v", out.String(), err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var result struct {
				Task           board.Card
				RedirectedFrom string `json:"redirected_from"`
			}
			if err := json.Unmarshal([]byte(out.String()), &result); err != nil || result.Task.ID != tc.want || result.RedirectedFrom != tc.redirected {
				t.Fatalf("task result = %s", out.String())
			}
		})
	}
	t.Run("public bead alias", func(t *testing.T) {
		root := t.TempDir()
		rawAlias := "beads:" + filepath.Join(root, ".beads") + ":next-123"
		m.Dir = root
		m.Columns[0].Cards[0].Aliases = []string{rawAlias}
		var out strings.Builder
		if err := writeSelection(t.Context(), &out, board.Snapshot{}, m, "", "beads:.beads:next-123", true); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), root) || !strings.Contains(out.String(), `"id": "current"`) {
			t.Fatalf("public alias result = %s", out.String())
		}
	})
	t.Run("ambiguous public bead alias", func(t *testing.T) {
		otherRoot := t.TempDir()
		m.Historical = append(m.Historical, board.Card{ID: "other-bead", Aliases: []string{"beads:" + filepath.Join(otherRoot, ".beads") + ":next-123"}})
		var out strings.Builder
		err := writeSelection(t.Context(), &out, board.Snapshot{}, m, "", "beads:.beads:next-123", true)
		if exitcode.GetExitCode(err) != exitcode.ExitUsage || out.Len() != 0 {
			t.Fatalf("ambiguous public alias returned %q, %v", out.String(), err)
		}
	})
	t.Run("ambiguous forge number", func(t *testing.T) {
		other, _ := board.GitHubRepoRef("example/another", 1664)
		m.Historical = append(m.Historical, board.Card{ID: "historical-pr", Refs: []board.Ref{other}})
		var out strings.Builder
		err := writeSelection(t.Context(), &out, board.Snapshot{}, m, "", "#1664", true)
		if exitcode.GetExitCode(err) != exitcode.ExitUsage || !strings.Contains(err.Error(), forge.String()) || !strings.Contains(err.Error(), "historical-pr") || out.Len() != 0 {
			t.Fatalf("ambiguous match returned %q, %v", out.String(), err)
		}
	})
	t.Run("stale redirect", func(t *testing.T) {
		m.Stale = true
		var out strings.Builder
		if err := writeSelection(t.Context(), &out, board.Snapshot{}, m, "", "old", false); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(out.String(), board.StalenessText(m)+"\nRedirected ") {
			t.Fatalf("stale task = %q", out.String())
		}
	})

}
