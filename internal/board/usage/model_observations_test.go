package usage

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestModelObservationsRetainMappedTransitions(t *testing.T) {
	start := time.Date(2026, 1, 2, 3, 4, 5, 600, time.UTC)
	report := Report{Accounts: []Account{{Sessions: []Session{
		{Harness: "native-harness", ID: "conversation-one", events: []event{
			{at: start, model: "model-a"},
			{at: start.Add(time.Second), model: "model-a"},
			{at: start.Add(2 * time.Second), model: "model-b"},
			{at: start.Add(3 * time.Second), model: ""},
		}},
		{Harness: "native-harness", ID: "other-conversation", events: []event{{at: start, model: "different-model"}}},
	}}}}
	mapping := Mapping{SessionRef{Harness: "native-harness", ID: "conversation-one"}: {Session: "team", Handle: "worker-one"}}
	rows := report.ModelObservations(mapping)
	if len(rows) != 3 {
		t.Fatalf("observations = %d, want 3", len(rows))
	}
	wantModels := []string{"model-a", "model-b", ""}
	wantTimes := []time.Time{start, start.Add(2 * time.Second), start.Add(3 * time.Second)}
	for i, row := range rows {
		if row.Session != "team" || row.Handle != "worker-one" || row.ConversationID != "conversation-one" || row.Harness != "native-harness" {
			t.Fatalf("observation %d is not the exact mapped conversation: %#v", i, row)
		}
		if !row.At.Equal(wantTimes[i]) || row.Model != wantModels[i] {
			t.Errorf("observation %d = %s %q, want %s %q", i, row.At, row.Model, wantTimes[i], wantModels[i])
		}
	}
	encoded, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"conversation_id":"conversation-one"`) {
		t.Fatalf("conversation binding was not retained: %s", encoded)
	}
}

func TestModelObservationsSkipSubagentsAndSortBeforeDeduplication(t *testing.T) {
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	report := Report{Accounts: []Account{{Sessions: []Session{{
		Harness: "claude", ID: "parent", events: []event{
			{at: start.Add(time.Second), model: "claude-haiku-4-5", nonNative: true},
			{at: start.Add(time.Second), model: "claude-opus-4-5"},
			{at: start, model: "claude-opus-4-5"},
		},
	}}}}}
	mapping := Mapping{SessionRef{Harness: "claude", ID: "parent"}: {Session: "team", Handle: "worker"}}
	rows := report.ModelObservations(mapping)
	if len(rows) != 1 || rows[0].Model != "claude-opus-4-5" || !rows[0].At.Equal(start) {
		t.Fatalf("subagent observations affected the native model: %#v", rows)
	}
}

func TestModelObservationsDoNotSelectFromPartialSession(t *testing.T) {
	report := Report{Accounts: []Account{{Files: 2, Read: 1, Sessions: []Session{{
		Harness: "native-harness", ID: "conversation-one", CoveragePartial: true,
		events: []event{{at: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), model: "model-a"}},
	}}}}}
	mapping := Mapping{SessionRef{Harness: "native-harness", ID: "conversation-one"}: {Session: "team", Handle: "worker-one"}}
	if rows := report.ModelObservations(mapping); rows != nil {
		t.Fatalf("partial native history produced observations: %#v", rows)
	}
}
