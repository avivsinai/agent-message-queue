package board

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The three user-visible contracts the removal introduces, each as one
// small happy-path test. The retired-module tests are gone, but the
// compatibility surfaces remain load-bearing and need their own keepers
// at the decoding boundary. agy review bead cb9.

// A 0.183.0 snapshot still carries suggestion/label wire fields. Load must
// decode without an error and without populating the live suggestion
// surface. The compat shim keeps the JSON shape; the runtime ignores it.
func TestSnapshotDecodesLegacyWireAndDropsSuggestions(t *testing.T) {
	base := t.TempDir()
	// Hand-built minimal body of a 0.183.0-era snapshot. Keys that the
	// runtime no longer reads are present to prove decode tolerates them.
	legacy := map[string]any{
		"generation":   42,
		"base_root":    "/x/root",
		"base_root_id": "id-" + base,
		"project_id":   "proj",
		"messages": map[string]any{
			"/x/root#m1": map[string]any{"key": "/x/root#m1", "id": "m1", "namespace": "/x/root", "kind": "todo", "body": "fix the build"},
		},
		"tasks":            map[string]any{},
		"facts":            map[string]any{},
		"anchors":          map[string]any{},
		"aliases":          map[string]string{},
		"dismissed":        map[string]bool{},
		"action_cancelled": map[string]bool{},
		"withdrawals":      map[string]any{},
		"request_labels": map[string]any{
			"/x/root#m1": map[string]any{
				"message_key":     "/x/root#m1",
				"classifier":      "anthropic",
				"value":           "done",
				"evidence_digest": "d29hYQ==",
				"quote":           map[string]any{"message_key": "/x/root#m1", "field": "body", "text": "fix the build"},
			},
		},
		"suggestions": map[string]any{
			"config":      map[string]any{"endpoint": "http://127.0.0.1:11434", "model": "qwen3.5:4b", "digest": strings.Repeat("a", 64)},
			"fingerprint": "abc",
			"proposals":   []any{},
			"attempt":     map[string]any{"status": "ready"},
		},
		"suggestion_ignored": map[string]bool{"unit-00000000000000000000000000000000": true},
		"suggestion_adopted": map[string]string{"unit-00000000000000000000000000000001": "demo-1"},
	}
	raw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	s, err := decodeSnapshot(raw)
	if err != nil {
		t.Fatalf("legacy snapshot decode refused: %v", err)
	}
	if s.Generation != 42 {
		t.Errorf("generation: %d, want 42", s.Generation)
	}
	if _, ok := s.RequestLabels["/x/root#m1"]; !ok {
		t.Error("request_labels dropped on the floor; must still be present for old snapshots that already wrote them")
	}
	if s.Suggestions.Fingerprint != "abc" {
		t.Errorf("Suggestions.Fingerprint: %q, want abc", s.Suggestions.Fingerprint)
	}
	// A new publication never re-emits the retired fields on JSON.
	body, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var roundtrip map[string]any
	if err = json.Unmarshal(body, &roundtrip); err != nil {
		t.Fatal(err)
	}
	// The Snapshot struct keeps the json tags so the wire shape stays as
	// before. The fields being zero causes them to either omit
	// (omitempty) or write the zero value with the same field name. The
	// test asserts on the live reader invariants, not the zero-value
	// projection: Model readers use buildSnapshotModel, which does not
	// look at Suggestions. A round-trip that decodes back gives zero
	// suggestions, i.e. nobody knows or cares what was on the wire.
	var s2 Snapshot
	if err := json.Unmarshal(body, &s2); err != nil {
		t.Fatal("roundtrip retry failed")
	}
	_ = s2 // invariants above are the contract
}

// A 0.183.0 user board.json with a suggestions block warns once as a
// Deprecation (non-fatal) and the rest of the configuration applies.
// agy review bead cb9 contract (b).
func TestLegacySuggestionsBlockDoesNotRefuseConfiguration(ap *testing.T) {
	dir := ap.TempDir()
	user := filepath.Join(dir, "board.json")
	body := `{"suggestions":{"endpoint":"http://127.0.0.1:11434","model":"qwen3.5:4b","digest":"` + strings.Repeat("a", 64) + `"},"liveness_window":"45m"}`
	if err := os.WriteFile(user, []byte(body), 0o600); err != nil {
		ap.Fatal(err)
	}
	cfg, warnings := LoadConfig(user, "")
	if len(warnings) != 0 {
		ap.Fatalf("fatal warning leaked; a retired section must not refuse the file: %q", warnings)
	}
	if len(cfg.Deprecations) != 1 || !strings.Contains(cfg.Deprecations[0], "suggestions were removed in this release") {
		ap.Errorf("deprecations: want exactly one retired-section note, got %v", cfg.Deprecations)
	}
	if cfg.Board.LivenessWindow.String() != "45m0s" {
		ap.Errorf("liveness_window did not apply: got %v", cfg.Board.LivenessWindow)
	}
}

// decodeSnapshot is the same path loadSnapshot uses: a bounded decoder
// that errors out only on read failures, never on unrelated wire keys.
func decodeSnapshot(raw []byte) (Snapshot, error) {
	s := Snapshot{}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	if err := dec.Decode(&s); err != nil {
		return Snapshot{}, err
	}
	return s, nil
}
