package board

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Bead agent-message-queue-8m79. On main one bad key in the file silenced
// every other: the typed decoder returned an error, readRawConfig returned
// false, the whole file was skipped and liveness_window was lost. The fix
// decodes per key so the bad one alone is warned about.
func TestLoadConfigOneBadKeyIsRefusedAlone(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		key  string
	}{
		{"bad providers value", `{"liveness_window":"5m","providers":["bad"]}`, "providers"},
		{"bad nested forge member", `{"liveness_window":"5m","forges":{"github":{"ttl":123}}}`, "forges"},
		{"bad sources object", `{"liveness_window":"5m","sources":{"beads":"yes","github":false}}`, "sources"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "board.json")
			if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, warnings := LoadConfig(path, "")
			if len(warnings) != 1 || !strings.Contains(warnings[0], `"`+tc.key+`"`) {
				t.Fatalf("warnings = %v, want only the refused %s key", warnings, tc.key)
			}
			if cfg.Board.LivenessWindow != 5*time.Minute {
				t.Fatalf("valid liveness_window not kept: %v", cfg.Board.LivenessWindow)
			}
			if !cfg.SourceBeads || !cfg.SourceGitHub {
				t.Fatalf("refused sources changed source config: %+v", cfg)
			}
		})
	}
}

// A file that is not JSON as a whole keeps the same behaviour as the typed
// reader always had: defaults, one warning, nothing panics.
func TestLoadConfigInvalidJSONUsesDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "board.json")
	if err := os.WriteFile(path, []byte(`not json`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, _ := LoadConfig(path, "")
	if cfg.Board.LivenessWindow == 5*time.Minute {
		t.Fatal("invalid JSON should keep the default LivenessWindow")
	}
}

// Unknown keys stay silent, exactly as the typed decoder always ignored
// them; only the named keys whose value fails to decode produce warning
// lines.
func TestLoadConfigUnknownKeysStaySilent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "board.json")
	if err := os.WriteFile(path, []byte(`{"mystery":42,"liveness_window":"3m"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, warnings := LoadConfig(path, "")
	if cfg.Board.LivenessWindow != 3*time.Minute {
		t.Fatalf("liveness_window = %v, want 3m", cfg.Board.LivenessWindow)
	}
	for _, w := range warnings {
		if strings.Contains(w, "mystery") {
			t.Fatalf("warning names an unknown key: %q", w)
		}
	}
}

// Half of every documented key still parses: providers carries the board's
// source pipeline ordered by name; one bad entry is a warning, not a wholesale
// refusal.
func TestLoadConfigValidProviderShape(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "board.json")
	content, _ := json.Marshal(map[string]any{
		"providers": []map[string]any{{"name": "demo", "exec": "/bin/true", "args": []string{"--one"}}},
	})
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, _ := LoadConfig(path, "")
	if len(cfg.Providers) != 1 || cfg.Providers[0].Name != "demo" {
		t.Fatalf("Providers = %v, want one named demo", cfg.Providers)
	}
}
