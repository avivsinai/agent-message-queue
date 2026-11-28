package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

func TestBoardViewShowsOnlyTheRequestedSection(t *testing.T) {
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	card := board.Card{ID: "pr-42", Title: "Fix startup", UpdatedAt: now}
	m := board.Model{
		Schema: "amq/board/v3", Version: "test", Project: "demo", Sessions: []string{"work"},
		GeneratedAt: now, PublishedAt: now.Add(-time.Hour), PublishedAgeSeconds: 3600, Stale: true, Generation: 3,
		Forge: []board.Card{card}, Flow: []board.StageView{{Title: "Building", CardIDs: []string{card.ID}}},
		Sources:  []board.SourceView{{Name: "git", Status: board.StatusDegraded}},
		Stations: []board.Station{},
	}
	var all, section strings.Builder
	if err := board.WriteText(&all, m); err != nil {
		t.Fatal(err)
	}
	if err := writeSelection(&section, m, "flow", "", false); err != nil {
		t.Fatal(err)
	}
	header, _, ok := strings.Cut(all.String(), "  git degraded:")
	_, flow, found := strings.Cut(all.String(), "\n== Flow ==")
	flow, _, end := strings.Cut(flow, "\n== Floor ==")
	if !ok || !found || !end || section.String() != header+"\n== Flow =="+flow {
		t.Fatalf("one Flow section differs from full text:\n%s", section.String())
	}
	section.Reset()
	if err := writeSelection(&section, m, "flow", "", true); err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal([]byte(section.String()), &got); err != nil {
		t.Fatal(err)
	}
	full, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var model map[string]json.RawMessage
	if err := json.Unmarshal(full, &model); err != nil {
		t.Fatal(err)
	}
	for _, key := range strings.Fields("schema version generated_at published_at stale published_age_seconds project sessions generation flow") {
		value, err := json.Marshal(got[key])
		if err != nil || string(value) != string(model[key]) {
			t.Errorf("%s = %s, want %s", key, value, model[key])
		}
		delete(got, key)
	}
	var cards []cardSummary
	if err := json.Unmarshal(got["cards"], &cards); err != nil || len(cards) != 1 || cards[0].Title != card.Title || cards[0].ID != card.ID {
		t.Fatalf("named cards = %s", got["cards"])
	}
	if string(got["view"]) != `"flow"` || len(got) != 2 {
		t.Fatalf("unexpected view fields: %v", got)
	}
}

func TestBoardTaskResolvesPublishedIDs(t *testing.T) {
	m := board.Model{Columns: []board.ColumnView{{Cards: []board.Card{{ID: "current", Aliases: []string{"tracker:42"}}}}},
		Historical: []board.Card{{ID: "closed"}}, Redirects: map[string]string{"old": "current"}}
	for _, tc := range []struct{ query, want, redirected string }{
		{"tracker:42", "current", ""}, {"closed", "closed", ""}, {"old", "current", "old"}, {"missing", "", ""},
	} {
		t.Run(tc.query, func(t *testing.T) {
			var out strings.Builder
			err := writeSelection(&out, m, "", tc.query, true)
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
}
