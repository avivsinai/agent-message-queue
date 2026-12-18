package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func TestTeamDefaultsCommandRoundTrip(t *testing.T) {
	clearTeamOwnerEnvironment(t)
	t.Setenv("HOME", t.TempDir())
	var stdout bytes.Buffer
	if err := runTeamDefaults([]string{"--lead", "claude:claude-opus-5-5", "--coders", "2:pi:openai/gpt-5.5:high", "--launcher", "ghostty"}, &stdout); err != nil {
		t.Fatal(err)
	}
	path, err := teamDefaultsPath()
	if err != nil {
		t.Fatal(err)
	}
	defaults, found, err := readTeamDefaults(path)
	if err != nil || !found {
		t.Fatalf("read defaults: found=%t err=%v", found, err)
	}
	if defaults.Launcher != "ghostty" || len(defaults.Seats) != 3 || defaults.Seats[0].Harness != "claude" || defaults.Seats[1].Model != "openai/gpt-5.5:high" {
		t.Fatalf("defaults = %+v", defaults)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("defaults mode = %v, err=%v", info.Mode(), err)
	}
}

func TestTeamDefaultsResetWithoutDirectoryIsNoop(t *testing.T) {
	clearTeamOwnerEnvironment(t)
	t.Setenv("HOME", t.TempDir())
	var stdout bytes.Buffer
	if err := runTeamDefaults([]string{"--reset"}, &stdout); err != nil {
		t.Fatal(err)
	}
}

func TestTeamDefaultsWritePreservesUnknownKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "team-defaults.json")
	original := []byte(`{"future":{"keep":true},"seats":[{"type":"lead","harness":"claude","model":"claude-opus-5-5"},{"type":"coder","harness":"codex","model":"gpt-5.5"},{"type":"coder","harness":"pi","model":"openai/gpt-5.5:high"},{"type":"coder","harness":"agy","model":"gemini-3-pro"}],"launcher":"ghostty"}`)
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	defaults, found, err := readTeamDefaults(path)
	if err != nil || !found || len(defaults.Seats) != 4 {
		t.Fatalf("defaults = %+v, found=%t, err=%v", defaults, found, err)
	}
	defaults.Launcher = "tmux"
	if err := writeTeamDefaults(path, defaults); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(raw, &document); err != nil || string(document["future"]) != `{"keep":true}` {
		t.Fatalf("unknown key was not preserved: %s, %v", raw, err)
	}
	for i, harness := range []string{"claude", "codex", "pi", "agy"} {
		if defaults.Seats[i].Harness != harness {
			t.Fatalf("seat %d harness = %q, want %q", i, defaults.Seats[i].Harness, harness)
		}
	}
}

func TestTeamDefaultsRefusesUnsafeOrInvalidFiles(t *testing.T) {
	valid := []byte(`{"seats":[{"type":"lead","harness":"claude","model":"claude-opus-5-5"}],"launcher":"tmux"}`)
	t.Run("symlink", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "target")
		path := filepath.Join(dir, "team-defaults.json")
		if err := os.WriteFile(target, valid, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		if _, _, err := readTeamDefaults(path); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("symlink error = %v", err)
		}
	})
	t.Run("hard link", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "team-defaults.json")
		if err := os.WriteFile(path, valid, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(path, filepath.Join(dir, "second")); err != nil {
			t.Fatal(err)
		}
		if _, _, err := readTeamDefaults(path); err == nil || !strings.Contains(err.Error(), "one link") {
			t.Fatalf("hard-link error = %v", err)
		}
	})
	t.Run("unknown seat field", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "team-defaults.json")
		raw := []byte(`{"seats":[{"type":"lead","harness":"claude","model":"claude-opus-5-5","role":"lead"}],"launcher":"tmux"}`)
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := readTeamDefaults(path); err == nil {
			t.Fatal("unknown seat field was accepted")
		}
	})
}

func TestTeamDefaultCoderSyntax(t *testing.T) {
	if _, err := parseTeamDefaultCoders("0:claude:claude-sonnet-4-5"); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"", "2", "-1:claude:model", "7:claude:model", "2::model"} {
		if _, err := parseTeamDefaultCoders(value); err == nil {
			t.Fatalf("invalid coder defaults %q were accepted", value)
		}
	}
}

func TestTeamDefaultsValidateUsesSchemaTwoSeatRules(t *testing.T) {
	defaults := teamDefaults{Launcher: "tmux", Seats: []board.TeamCreateSeat{{Type: "reviewer", Harness: "claude", Model: "claude-opus-5-5"}}}
	if err := validateTeamDefaults(defaults); err == nil {
		t.Fatal("unsupported seat role was accepted")
	}
}
