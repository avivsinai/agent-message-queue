package team

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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

// Regression for the #2580 persistence review.
func TestOpenDeclaredRecordNormalizesLifecycleKeyCase(t *testing.T) {
	for _, test := range []struct {
		name      string
		stateKey  string
		closedKey string
	}{
		{name: "Closed_UTC", stateKey: "state", closedKey: "Closed_UTC"},
		{name: "uppercase", stateKey: "STATE", closedKey: "CLOSED_UTC"},
		{name: "mixed case", stateKey: "sTaTe", closedKey: "cLoSeD_uTc"},
		{name: "long s", stateKey: "ſtate", closedKey: "cloſed_utc"},
	} {
		t.Run(test.name, func(t *testing.T) {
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
			document[test.stateKey] = document["state"]
			document[test.closedKey] = document["closed_utc"]
			if test.stateKey != "state" {
				delete(document, "state")
			}
			if test.closedKey != "closed_utc" {
				delete(document, "closed_utc")
			}
			raw, err = json.Marshal(document)
			if err != nil {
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
			if _, err := decodeRecord(after); err != nil {
				t.Fatalf("published bytes are invalid: %v", err)
			}
			document = nil
			if err := json.Unmarshal(after, &document); err != nil {
				t.Fatal(err)
			}
			for key := range document {
				if strings.EqualFold(key, "closed_utc") || strings.EqualFold(key, "state") && key != "state" {
					t.Fatalf("lifecycle variant %q survived: %s", key, after)
				}
			}
			if string(document["state"]) != `"open"` {
				t.Fatalf("published state = %s", document["state"])
			}
		})
	}
}

// Regression for the #2580 persistence review.
func TestOpenDeclaredRecordRefusesRewriteThatChangesRecord(t *testing.T) {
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
	raw = bytes.Replace(raw, []byte(`"repo": `), []byte(`"repo": "/elsewhere",`+"\n  "+`"REPO": `), 1)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if loaded, err := ReadRecord(root, "alpha"); err != nil || loaded.Repo == "/elsewhere" {
		t.Fatalf("fixture = %+v, %v", loaded, err)
	}
	if _, err := OpenDeclaredRecord(root, "alpha"); err == nil {
		t.Fatal("reopen published a record with a different repo")
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, raw) {
		t.Fatalf("refused reopen changed the record: %v", err)
	}
}
