package team

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestOpenDeclaredRecordPreservesUnknownSchemaFields(t *testing.T) {
	root := initializedRoot(t)
	initializeDeclaredSession(t, root, "alpha")
	declared, err := NewRecord(declaredTestRecord(root))
	if err != nil {
		t.Fatal(err)
	}
	if err := EnsureRecord(root, declared); err != nil {
		t.Fatal(err)
	}
	if _, err := CloseDeclaredRecord(root, "alpha"); err != nil {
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
	if raw, err = json.Marshal(document); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	opened, err := OpenDeclaredRecord(root, "alpha")
	if err != nil || opened.State != "open" || opened.ClosedUTC != "" {
		t.Fatalf("open = %+v, %v", opened, err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	document = nil
	if err := json.Unmarshal(after, &document); err != nil {
		t.Fatal(err)
	}
	var future bytes.Buffer
	if err := json.Compact(&future, document["future_field"]); err != nil || future.String() != `{"keep":[1,2,3]}` || string(document["state"]) != `"open"` || document["closed_utc"] != nil {
		t.Fatalf("open record = %s", after)
	}
	if _, err := OpenDeclaredRecord(root, "alpha"); err != nil {
		t.Fatal(err)
	}
	if replay, err := os.ReadFile(path); err != nil || !bytes.Equal(after, replay) {
		t.Fatalf("open replay rewrote the record: %v", err)
	}
}
