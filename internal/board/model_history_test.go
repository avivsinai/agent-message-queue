package board

import (
	"encoding/json"
	"testing"
)

func TestModelTaskJSONPreservesUnknownEvidence(t *testing.T) {
	data, err := json.Marshal(ModelTask{})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	fields := []string{
		"task", "model", "team", "seat", "lead", "size", "repo", "sha",
		"delivered_at", "first_verdict", "rounds", "final_verdict",
		"escaped", "audited",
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
		"first_verdict", "final_verdict", "escaped",
	} {
		if string(got[field]) != "null" {
			t.Errorf("unknown %s = %s, want null", field, got[field])
		}
	}
	if string(got["rounds"]) != "0" {
		t.Errorf("zero-value rounds = %s, want 0", got["rounds"])
	}
	if string(got["audited"]) != "false" {
		t.Errorf("zero-value audited = %s, want false", got["audited"])
	}
}

func TestModelFindingJSONHasRequiredMeasurementFields(t *testing.T) {
	data, err := json.Marshal(ModelFinding{})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"task", "model", "miss", "reviewed_at"} {
		if _, ok := got[field]; !ok {
			t.Errorf("missing finding field %q", field)
		}
	}
	if len(got) != 4 {
		t.Fatalf("finding fields = %d, want 4", len(got))
	}
	if string(got["reviewed_at"]) != "null" {
		t.Fatalf("unknown reviewed_at = %s, want null", got["reviewed_at"])
	}
}
