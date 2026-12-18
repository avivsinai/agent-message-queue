package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func seatAddDeclarationFixture(t *testing.T) (string, []byte, launch.ProjectConfig) {
	t.Helper()
	project := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	roles := filepath.Join(project, ".amq", "roles")
	if err := os.MkdirAll(roles, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(roles, "reviewer.json"), []byte(`{"schema":1,"command":["claude","--model","role-model"],"env":{"FROM_ROLE":"yes"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(project, ".amq", "launch.json")
	data := []byte("{\"schema\":1,\"default_session\":\"collab\",\"agents\":[{\"handle\":\"existing\",\"adapter\":\"claude\",\"command\":[\"claude\"],\"resume_policy\":\"resume\"}]}\n")
	current, err := launch.ParseProjectConfig(path, data)
	if err != nil {
		t.Fatal(err)
	}
	return path, data, current
}

func TestBuildSeatAddDeclarationUsesReleasedEntryShapes(t *testing.T) {
	for _, adapter := range []string{"claude", "codex", "cursor", "agy", "pi", "grok", "acp"} {
		t.Run("direct_"+adapter, func(t *testing.T) {
			path, original, current := seatAddDeclarationFixture(t)
			data, updated, already, err := buildSeatAddDeclaration(path, original, current, launchSeatAddOptions{handle: "worker", adapter: adapter})
			if err != nil || already {
				t.Fatalf("build = already %t, %v", already, err)
			}
			var document struct {
				Agents []map[string]any `json:"agents"`
			}
			if err := json.Unmarshal(data, &document); err != nil {
				t.Fatal(err)
			}
			entry := document.Agents[len(document.Agents)-1]
			wantKeys := []string{"adapter", "command", "handle", "resume_policy"}
			keys := make([]string, 0, len(entry))
			for key := range entry {
				keys = append(keys, key)
			}
			slices.Sort(keys)
			if !reflect.DeepEqual(keys, wantKeys) {
				t.Fatalf("entry keys = %v, want %v; entry=%v", keys, wantKeys, entry)
			}
			seat := updated.Agents[len(updated.Agents)-1]
			wantPolicy := launch.ResumeEnabled
			if adapter == launch.ACPProvider {
				wantPolicy = launch.ResumeFresh
			}
			if seat.Adapter != adapter || seat.ResumePolicy != wantPolicy || !reflect.DeepEqual(seat.Command, []string{adapter}) {
				t.Fatalf("seat = %+v", seat)
			}
		})
	}

	t.Run("direct_model", func(t *testing.T) {
		path, original, current := seatAddDeclarationFixture(t)
		data, _, _, err := buildSeatAddDeclaration(path, original, current, launchSeatAddOptions{handle: "worker", adapter: "claude", model: "model-x", fresh: true})
		if err != nil {
			t.Fatal(err)
		}
		var document struct {
			Agents []struct {
				Command []string `json:"command"`
				Resume  string   `json:"resume_policy"`
			} `json:"agents"`
		}
		if err := json.Unmarshal(data, &document); err != nil {
			t.Fatal(err)
		}
		seat := document.Agents[len(document.Agents)-1]
		if !reflect.DeepEqual(seat.Command, []string{"claude", "--model", "model-x"}) || seat.Resume != string(launch.ResumeFresh) {
			t.Fatalf("seat = %+v", seat)
		}
	})

	t.Run("role", func(t *testing.T) {
		path, original, current := seatAddDeclarationFixture(t)
		data, updated, _, err := buildSeatAddDeclaration(path, original, current, launchSeatAddOptions{handle: "worker", role: "reviewer", fresh: true})
		if err != nil {
			t.Fatal(err)
		}
		var document struct {
			Agents []map[string]any `json:"agents"`
		}
		if err := json.Unmarshal(data, &document); err != nil {
			t.Fatal(err)
		}
		entry := document.Agents[len(document.Agents)-1]
		if !reflect.DeepEqual(entry, map[string]any{"handle": "worker", "role": "reviewer"}) {
			t.Fatalf("role entry = %#v", entry)
		}
		seat := updated.Agents[len(updated.Agents)-1]
		if seat.Role != "reviewer" || seat.Env["FROM_ROLE"] != "yes" || !reflect.DeepEqual(seat.Command, []string{"claude", "--model", "role-model"}) {
			t.Fatalf("resolved role = %+v", seat)
		}
	})
}

func TestSeatAddMinimumReader(t *testing.T) {
	for _, tc := range []struct {
		options launchSeatAddOptions
		want    string
	}{
		{options: launchSeatAddOptions{role: "reviewer"}, want: "v0.209.0"},
		{options: launchSeatAddOptions{adapter: "grok"}, want: "v0.66.0"},
		{options: launchSeatAddOptions{adapter: "acp"}, want: "v0.105.0"},
		{options: launchSeatAddOptions{adapter: "pi"}, want: "v0.108.0"},
		{options: launchSeatAddOptions{adapter: "claude"}},
	} {
		if got := seatAddMinimumReader(tc.options); got != tc.want {
			t.Fatalf("minimum reader for %+v = %q, want %q", tc.options, got, tc.want)
		}
	}
}

func TestBuildSeatAddDeclarationIdenticalRetryAndConflict(t *testing.T) {
	path, original, current := seatAddDeclarationFixture(t)
	options := launchSeatAddOptions{handle: "worker", adapter: "claude", model: "model-x"}
	data, updated, already, err := buildSeatAddDeclaration(path, original, current, options)
	if err != nil || already {
		t.Fatalf("first build = %t, %v", already, err)
	}
	_, _, already, err = buildSeatAddDeclaration(path, data, updated, options)
	if err != nil || !already {
		t.Fatalf("identical retry = %t, %v", already, err)
	}
	conflict := options
	conflict.adapter = "codex"
	if _, _, _, err := buildSeatAddDeclaration(path, data, updated, conflict); err == nil {
		t.Fatal("conflicting retry accepted a different adapter")
	}
}
