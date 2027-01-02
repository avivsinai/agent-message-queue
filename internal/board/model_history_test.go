package board

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestModelTaskJSONPreservesUnknownEvidence(t *testing.T) {
	data, err := json.Marshal(ModelTask{ModelStatus: ModelDeclaredUnconfirmed, Cost: ModelCost{Status: "unavailable"}})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	fields := []string{
		"task", "model", "model_status", "model_reason", "team", "seat", "lead", "repo_label", "size", "repo", "sha",
		"delivered_at", "first_verdict", "rounds", "final_verdict", "settled_at",
		"escaped", "false_done", "cost", "audited", "brief_changed_rounds",
	}
	if len(got) != len(fields) {
		t.Fatalf("task fields = %d, want %d", len(got), len(fields))
	}
	for _, field := range fields {
		if _, ok := got[field]; !ok {
			t.Errorf("missing task field %q", field)
		}
	}
	for _, field := range []string{
		"lead", "size", "repo", "sha", "delivered_at",
		"first_verdict", "final_verdict", "settled_at", "escaped",
	} {
		if string(got[field]) != "null" {
			t.Errorf("unknown %s = %s, want null", field, got[field])
		}
	}
	if string(got["rounds"]) != "0" {
		t.Errorf("zero-value rounds = %s, want 0", got["rounds"])
	}
	if string(got["brief_changed_rounds"]) != "0" {
		t.Errorf("zero-value brief-change rounds = %s, want 0", got["brief_changed_rounds"])
	}
	for _, field := range []string{"false_done", "audited"} {
		if string(got[field]) != "false" {
			t.Errorf("zero-value %s = %s, want false", field, got[field])
		}
	}
	if string(got["cost"]) != `{"status":"unavailable","usd":null}` {
		t.Errorf("unavailable cost = %s", got["cost"])
	}
}

func TestModelFindingJSONHasRequiredMeasurementFields(t *testing.T) {
	data, err := json.Marshal(ModelFinding{ModelStatus: ModelDeclaredUnconfirmed, LeadModel: "lead-model", LeadModelStatus: ModelDeclaredUnconfirmed})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"task", "model", "model_status", "model_reason", "miss", "msg_id", "round", "sev", "in_brief", "lead", "reviewed_at", "lead_model", "lead_model_status"} {
		if _, ok := got[field]; !ok {
			t.Errorf("missing finding field %q", field)
		}
	}
	if len(got) != 13 {
		t.Fatalf("finding fields = %d, want 13", len(got))
	}
	for _, field := range []string{"in_brief", "reviewed_at"} {
		if string(got[field]) != "null" {
			t.Errorf("unknown %s = %s, want null", field, got[field])
		}
	}
}

func TestUnsetModelAttributionJSON(t *testing.T) {
	task, err := json.Marshal(ModelTask{})
	if err != nil {
		t.Fatal(err)
	}
	finding, err := json.Marshal(ModelFinding{})
	if err != nil {
		t.Fatal(err)
	}
	for _, data := range [][]byte{task, finding} {
		if bytes.Contains(data, []byte(`"model_status":`)) {
			t.Errorf("unset model status was serialized: %s", data)
		}
	}
	row, err := json.Marshal(ModelQuality{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(row, []byte(`"confirmed_n":null`)) || !bytes.Contains(row, []byte(`"declared_unconfirmed_n":null`)) {
		t.Fatalf("unset attribution counts were not null: %s", row)
	}
}

func TestNormalizeModelIDDoesNotInventAliases(t *testing.T) {
	if got := NormalizeModelID(" Example-Model "); got != "example-model" {
		t.Fatalf("normalized model = %q", got)
	}
	if NormalizeModelID("model-long-id") == NormalizeModelID("model") {
		t.Fatal("normalization invented an alias")
	}
}

func TestNormalizeModelIDRemovesKnownWrappers(t *testing.T) {
	tests := []struct{ input, want string }{
		{"claude-opus-5-5[1m]", "claude-opus-5-5"},
		{" Anthropic/Claude-Opus-5-5[1M] ", "claude-opus-5-5"},
		{"openai/gpt-5.2", "gpt-5.2"},
		{"custom/claude-opus-5-5", "custom/claude-opus-5-5"},
	}
	for _, test := range tests {
		if got := NormalizeModelID(test.input); got != test.want {
			t.Errorf("NormalizeModelID(%q) = %q, want %q", test.input, got, test.want)
		}
	}
	if !SameModel("anthropic/opus[1m]", "Claude-Opus-5-5[1M]") {
		t.Fatal("known wrappers prevent a valid alias match")
	}
	if SameModel("anthropic/claude-opus-5-5", "anthropic/claude-opus-5-6") {
		t.Fatal("normalization collapsed two different full IDs")
	}
}

func TestModelTaskRepoPathAndBoardRepoLabel(t *testing.T) {
	path := "/private/task/repository"
	label := "labelled-repository"
	task := ModelTask{Repo: &path, RepoLabel: label}
	encoded, err := json.Marshal(task)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(encoded, []byte(path)) {
		t.Fatal("task JSON omits the repo path")
	}
	report := ModelsReport{
		Schema:    1,
		Generated: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
		Models: []ModelQuality{{Model: "example-model", Tagged: []ModelMiss{{
			Miss: "X1", Count: 1, Examples: []ModelExample{{Repo: &task.RepoLabel}},
		}}}},
	}
	var text strings.Builder
	if err := WriteModelsText(&text, Model{Models: &report}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text.String(), path) || !strings.Contains(text.String(), label) {
		t.Fatalf("model text must contain only the repo label: %s", text.String())
	}
}
