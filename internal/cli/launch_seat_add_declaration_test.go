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
	for _, adapter := range []string{"claude", "codex", "cursor-agent", "agy", "pi", "grok", "acp", "opencode"} {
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
			wantCommand := []string{adapter}
			if adapter == launch.ACPProvider || adapter == launch.OpenCodeProvider {
				wantPolicy = launch.ResumeFresh
			}
			if adapter == launch.OpenCodeProvider {
				wantCommand = launch.DefaultOpenCodeCommand()
			}
			if seat.Adapter != adapter || seat.ResumePolicy != wantPolicy || !reflect.DeepEqual(seat.Command, wantCommand) {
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

// minimum readers must reflect released launch wiring for each adapter name.
func TestSeatAddMinimumReader(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".amq", "harnesses.json"), []byte(`{"aliases":{"mypi":"pi"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		options launchSeatAddOptions
		want    string
	}{
		{options: launchSeatAddOptions{role: "reviewer"}, want: "v0.209.0"},
		{options: launchSeatAddOptions{adapter: "grok"}, want: "v0.66.0"},
		{options: launchSeatAddOptions{adapter: "acp"}, want: "v0.105.0"},
		{options: launchSeatAddOptions{adapter: "opencode"}, want: "v0.313.0"},
		{options: launchSeatAddOptions{adapter: "pi"}, want: "v0.108.0"},
		{options: launchSeatAddOptions{adapter: "agy"}, want: "v0.188.0"},
		{options: launchSeatAddOptions{adapter: "cursor-agent"}, want: "v0.63.0"},
		{options: launchSeatAddOptions{adapter: "agent"}, want: "v0.66.0"},
		{options: launchSeatAddOptions{adapter: "/usr/local/bin/cursor-agent"}, want: "v0.66.0"},
		{options: launchSeatAddOptions{adapter: "/usr/local/bin/claude"}, want: "v0.66.0"},
		{options: launchSeatAddOptions{adapter: "PI"}, want: "v0.108.0"},
		{options: launchSeatAddOptions{adapter: "/usr/local/bin/pi"}, want: "v0.108.0"},
		{options: launchSeatAddOptions{adapter: "mypi"}, want: "v0.175.0"},
		{options: launchSeatAddOptions{adapter: "claude"}},
	} {
		if got := seatAddMinimumReader(tc.options); got != tc.want {
			t.Fatalf("minimum reader for %+v = %q, want %q", tc.options, got, tc.want)
		}
	}
}

// appending a seat must preserve unrelated JSON bytes and escaping.
func TestBuildSeatAddDeclarationPreservesExistingBytes(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".amq", "launch.json")
	original := []byte("{\"schema\":1,\"agents\":[{\"handle\":\"existing\",\"adapter\":\"claude\",\"command\":[\"claude\"],\"env\":{\"X\":\"x<y>&z\"},\"resume_policy\":\"resume\"}],\"default_session\":\"collab\"}\n")
	current, err := launch.ParseProjectConfig(path, original)
	if err != nil {
		t.Fatal(err)
	}
	data, _, _, err := buildSeatAddDeclaration(path, original, current, launchSeatAddOptions{handle: "worker", adapter: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	want := "{\"schema\":1,\"agents\":[{\"handle\":\"existing\",\"adapter\":\"claude\",\"command\":[\"claude\"],\"env\":{\"X\":\"x<y>&z\"},\"resume_policy\":\"resume\"},{\"adapter\":\"claude\",\"command\":[\"claude\"],\"handle\":\"worker\",\"resume_policy\":\"resume\"}],\"default_session\":\"collab\"}\n"
	if string(data) != want {
		t.Fatalf("declaration bytes changed outside the append:\n got %s\nwant %s", data, want)
	}
}

// the byte-span writer must also handle an empty agents array.
func TestBuildSeatAddDeclarationAppendsToEmptyArray(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".amq", "launch.json")
	original := []byte("{\"schema\":1,\"agents\":[ ],\"default_session\":\"collab\"}\n")
	data, err := launch.AppendProjectAgentDeclaration(original, "", json.RawMessage(`{"adapter":"claude","command":["claude"],"handle":"worker","resume_policy":"resume"}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := launch.ParseProjectConfig(path, data); err != nil {
		t.Fatal(err)
	}
	want := "{\"schema\":1,\"agents\":[ {\"adapter\":\"claude\",\"command\":[\"claude\"],\"handle\":\"worker\",\"resume_policy\":\"resume\"}],\"default_session\":\"collab\"}\n"
	if string(data) != want {
		t.Fatalf("empty-array append = %s, want %s", data, want)
	}
}

// flag-like model values must not enter a committed provider command.
func TestBuildSeatAddDeclarationRefusesFlagLikeModels(t *testing.T) {
	for _, tc := range []struct{ adapter, model string }{
		{adapter: "claude", model: "--dangerously-skip-permissions"},
		{adapter: "codex", model: "--yolo"},
		{adapter: "cursor-agent", model: "--dangerously-skip-permissions"},
		{adapter: "agy", model: "--dangerously-skip-permissions"},
		{adapter: "pi", model: "-a"},
		{adapter: "grok", model: "--dangerously-skip-permissions"},
	} {
		t.Run(tc.adapter, func(t *testing.T) {
			path, original, current := seatAddDeclarationFixture(t)
			if _, _, _, err := buildSeatAddDeclaration(path, original, current, launchSeatAddOptions{handle: "worker", adapter: tc.adapter, model: tc.model}); err == nil {
				t.Fatalf("model %q was accepted for %s", tc.model, tc.adapter)
			}
		})
	}
}

// Pi approval belongs to the request, not the committed declaration.
func TestBuildSeatAddDeclarationPiApprovalStaysOutOfFile(t *testing.T) {
	path, original, current := seatAddDeclarationFixture(t)
	data, _, _, err := buildSeatAddDeclaration(path, original, current, launchSeatAddOptions{handle: "worker", adapter: "pi"})
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Agents []struct {
			Command []string `json:"command"`
		} `json:"agents"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	command := document.Agents[len(document.Agents)-1].Command
	if slices.Contains(command, "--approve") || slices.Contains(command, "-a") {
		t.Fatalf("operator approval entered declaration: %v", command)
	}
}

// ACP has no shared model grammar for seat add.
func TestBuildSeatAddDeclarationRejectsACPModel(t *testing.T) {
	path, original, current := seatAddDeclarationFixture(t)
	if _, _, _, err := buildSeatAddDeclaration(path, original, current, launchSeatAddOptions{handle: "worker", adapter: "acp", model: "hosted-model"}); err == nil {
		t.Fatal("ACP accepted --model")
	}
}

// consultant expansion must not hide a conflicting handle through index shifts.
func TestBuildSeatAddDeclarationConsultantConflictUsesHandle(t *testing.T) {
	path, original, _ := seatAddDeclarationFixture(t)
	var document map[string]any
	if err := json.Unmarshal(original, &document); err != nil {
		t.Fatal(err)
	}
	document["agents"] = append([]any{map[string]any{"handle": "collab-lead", "adapter": "claude", "command": []string{"claude"}, "resume_policy": "resume"}}, document["agents"].([]any)...)
	document["consultants"] = []any{map[string]any{"n": 1, "program": "claude", "model": "model-x"}}
	original, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	current, err := launch.ParseProjectConfig(path, original)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, already, err := buildSeatAddDeclaration(path, original, current, launchSeatAddOptions{handle: "existing", adapter: "codex"}); err == nil || already {
		t.Fatalf("consultant hid conflicting definition: already=%t error=%v", already, err)
	}
}

// retry accepts only the identical declaration for an existing handle.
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
