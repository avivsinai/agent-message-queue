package board

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// The three user-visible contracts the removal introduces, each as one
// small happy-path test. The retired-module tests are gone, but the
// compatibility surfaces remain load-bearing and need their own keepers
// at the decoding boundary. agy review bead cb9.

// A real 0.183.0 publication (Store.Suggest and PutRequestLabels produced it)
// goes through Store.Read's actual journal, identity and evidence validation.
// The remaining request is published, with no retired fields in the model.
func TestSnapshotDecodesLegacyWireAndDropsSuggestions(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(base, identity, "host-fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(store.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"snapshot.json"} {
		data, readErr := os.ReadFile(filepath.Join("testdata", "v0.183.0-"+name))
		if readErr != nil {
			t.Fatal(readErr)
		}
		data = bytes.ReplaceAll(data, []byte("{{FIXTURE_BASE}}"), fixtureJSONFragment(base))
		data = bytes.ReplaceAll(data, []byte("{{FIXTURE_BASE_ID}}"), fixtureJSONFragment(identity))
		if err = os.WriteFile(filepath.Join(store.Dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	evidences, err := os.ReadDir(filepath.Join("testdata", "v0.183.0-evidence"))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Join(store.Dir, "evidence"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, file := range evidences {
		data, readErr := os.ReadFile(filepath.Join("testdata", "v0.183.0-evidence", file.Name()))
		if readErr != nil {
			t.Fatal(readErr)
		}
		if err = os.WriteFile(filepath.Join(store.Dir, "evidence", file.Name()), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s, err := store.Read()
	if err != nil {
		t.Fatalf("legacy snapshot read refused: %v", err)
	}
	if len(s.RequestLabels) != 1 || s.Suggestions.Attempt.Status != "unavailable" {
		t.Fatalf("legacy wire data lost before compatibility projection: labels=%d, status=%q", len(s.RequestLabels), s.Suggestions.Attempt.Status)
	}
	model := s.Project(DefaultConfig(), time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC), "test")
	n := len(model.Requests.Recent) + len(model.Requests.Older) + len(model.Requests.Undated)
	if n != 1 {
		t.Fatalf("published request count = %d, want 1", n)
	}
	body, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), `"opinions"`) || strings.Contains(string(body), `"suggestions"`) {
		t.Fatalf("retired suggestion or opinion field reached the published model: %s", body)
	}
}

// fixtureJSONFragment returns the contents of a JSON string, without its
// surrounding quotes, so substitution is safe inside any fixture string.
func fixtureJSONFragment(value string) []byte {
	quoted := strconv.QuoteToASCII(value)
	return []byte(quoted[1 : len(quoted)-1])
}

// Codex served-snapshot review of 19d6def4: accepting missing required maps
// turned a corrupt v3 publication into an empty history; both stay refused.
func TestMissingRequiredSnapshotMapsRefused(t *testing.T) {
	for _, field := range []string{"source_facts", "withdrawal_adoptions"} {
		t.Run(field, func(t *testing.T) {
			base, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			id, err := fsq.StableTreeIdentity(base)
			if err != nil {
				t.Fatal(err)
			}
			store, err := NewStore(base, id, "host-test")
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Init(context.Background()); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(store.Dir, "snapshot.json")
			content, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var snapshot map[string]json.RawMessage
			if err := json.Unmarshal(content, &snapshot); err != nil {
				t.Fatal(err)
			}
			delete(snapshot, field)
			content, err = json.Marshal(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, content, 0o600); err != nil {
				t.Fatal(err)
			}
			if result, err := store.Read(); err == nil {
				t.Fatalf("Store.Read accepted generation %d missing required map %s", result.Generation, field)
			}
		})
	}
}

// A 0.183.0 user board.json with a suggestions block warns once as a
// Deprecation (non-fatal) and the rest of the configuration applies.
// agy review bead cb9 contract (b).
// Codex served-config review of 5e49fef9: an unparseable retired section
// was decoded as a fatal validation error and kept a valid live edit out.
func TestUnparseableSuggestionsValueDoesNotRefuseLiveEdit(t *testing.T) {
	user := filepath.Join(t.TempDir(), "board.json")
	write := func(raw string) {
		t.Helper()
		if err := os.WriteFile(user, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var logs []string
	live := &Live{
		Load: func() (FileConfig, []string) { return LoadConfig(user, "") },
		Logf: func(f string, args ...any) { logs = append(logs, fmt.Sprintf(f, args...)) },
	}
	write(`{"liveness_window":"45m"}`)
	if got := live.ReloadConfig().Board.LivenessWindow; got != 45*time.Minute {
		t.Fatalf("setup did not apply: %s", got)
	}
	write(`{"liveness_window":"60m","suggestions":{"model":false}}`)
	if got := live.ReloadConfig().Board.LivenessWindow; got != time.Hour {
		t.Errorf("live edit applied %s, want 1h", got)
	}
	if got := strings.Count(strings.Join(logs, "\n"), "suggestions were removed in this release"); got != 1 {
		t.Errorf("retirement warnings = %d, want 1; logs = %v", got, logs)
	}
}

func TestLegacySuggestionsBlockDoesNotRefuseConfiguration(t *testing.T) {
	dir := t.TempDir()
	user := filepath.Join(dir, "board.json")
	body := `{"suggestions":{"endpoint":"http://127.0.0.1:11434","model":"qwen3.5:4b","digest":"` + strings.Repeat("a", 64) + `"},"liveness_window":"45m"}`
	if err := os.WriteFile(user, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, warnings := LoadConfig(user, "")
	if len(warnings) != 0 {
		t.Fatalf("fatal warning leaked; a retired section must not refuse the file: %q", warnings)
	}
	if len(cfg.Deprecations) != 1 || !strings.Contains(cfg.Deprecations[0], "suggestions were removed in this release") {
		t.Errorf("deprecations: want exactly one retired-section note, got %v", cfg.Deprecations)
	}
	if cfg.Board.LivenessWindow.String() != "45m0s" {
		t.Errorf("liveness_window did not apply: got %v", cfg.Board.LivenessWindow)
	}
}
