package team

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTransitionPreservesUnknownSchemaFields(t *testing.T) {
	root := initializedRoot(t)
	record := testRecord(root, "alpha")
	if err := EnsureRecord(root, record); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, layerDir, "teams", "alpha.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	document["future_field"] = json.RawMessage(`{"keep":[1,2,3]}`)
	raw, err = json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Transition(root, "alpha", "closed", record.SubjectDigest, time.Now()); err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	document = nil
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	var future struct {
		Keep []int `json:"keep"`
	}
	if err := json.Unmarshal(document["future_field"], &future); err != nil {
		t.Fatal(err)
	}
	if len(future.Keep) != 3 || future.Keep[0] != 1 || future.Keep[1] != 2 || future.Keep[2] != 3 {
		t.Fatalf("unknown field was lost: %s", raw)
	}
}
