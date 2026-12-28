package cli

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// setupCoordinatorFixture is a project with one claude harness whose
// committed configuration check is Claude's own.
func setupCoordinatorFixture(t *testing.T) string {
	t.Helper()
	project := setupProjectFixture(t, "claude")
	setupHarnessAdapters = func() []launch.HarnessAdapter {
		return []launch.HarnessAdapter{setupValidatingFixtureAdapter{
			setupFixtureAdapter: setupFixtureAdapter{name: "claude"},
			validator:           launch.NewClaudeAdapter("claude"),
		}}
	}
	return project
}

func TestSetupCoordinatorWritesTheRoleAndTheSeat(t *testing.T) {
	project := setupCoordinatorFixture(t)
	args := []string{"-y", "--coordinator", "claude", "--model", "claude-opus-4-1", "--launcher-preference", "commands"}
	for _, want := range []string{"Setup committed", "Setup already matches"} {
		output, err := captureEnvStdout(t, func() error { return runSetup(args) })
		if err != nil {
			t.Fatalf("setup: %v\n%s", err, output)
		}
		if !strings.Contains(output, want) || !strings.HasSuffix(output, "\n  amq launch --session office\n") {
			t.Fatalf("setup output does not say %q and end with the launch command:\n%s", want, output)
		}
	}
	role, err := os.ReadFile(filepath.Join(project, ".amq", "roles", "coordinator.json"))
	if err != nil || string(role) != `{"schema":1,"command":["claude","--model","claude-opus-4-1"]}`+"\n" {
		t.Fatalf("role file = %q, %v", role, err)
	}
	declaration := filepath.Join(project, setupConfigPath)
	written, err := os.ReadFile(declaration)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := launch.ParseProjectConfig(declaration, written)
	if err != nil {
		t.Fatal(err)
	}
	var seats struct{ Agents []map[string]json.RawMessage }
	if err := json.Unmarshal(written, &seats); err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultSession != "office" || len(cfg.Agents) != 1 || cfg.Agents[0].Handle != "coordinator" || cfg.Agents[0].Role != "coordinator" ||
		!slices.Equal(cfg.Agents[0].Command, []string{"claude", "--model", "claude-opus-4-1"}) ||
		!slices.Equal(slices.Sorted(maps.Keys(seats.Agents[0])), []string{"handle", "role"}) {
		t.Fatalf("declaration = %s\nparsed %+v", written, cfg)
	}
	if err := validateSetupMailbox(filepath.Join(project, defaultCoopRoot, "office"), "coordinator"); err != nil {
		t.Fatalf("coordinator mailbox: %v", err)
	}
}

func TestSetupCoordinatorRefusals(t *testing.T) {
	for _, test := range []struct {
		name string
		args []string
		// role, when set, is a coordinator role file in the project, or with
		// user set, in the user's roles. folder puts a folder at the project's
		// role file path. The refusal names that path.
		role         string
		user, folder bool
		want         []string
	}{
		{name: "a control character in --coordinator", args: []string{"--coordinator", "claude\r"}, want: []string{"--coordinator must not hold control characters"}},
		{name: "a control character in --model", args: []string{"--model", "claude\nopus"}, want: []string{"--model must not hold control characters"}},
		{name: "with --agents", args: []string{"--agents", "claude"}, want: []string{"--coordinator, --agents and --fleet are mutually exclusive"}},
		{name: "with --fleet", args: []string{"--fleet", "fleet.json"}, want: []string{"--coordinator, --agents and --fleet are mutually exclusive"}},
		{
			name: "a project role file with another harness",
			role: `{"schema":1,"command":["codex","--model","claude-opus-4-1"]}`,
			want: []string{`runs ["codex" "--model" "claude-opus-4-1"]`, "does not change a role file"},
		},
		{
			name: "a user role file with another model",
			role: `{"schema":1,"command":["claude","--model","claude-sonnet-4-5"]}`, user: true,
			want: []string{`runs ["claude" "--model" "claude-sonnet-4-5"]`, "does not change a role file"},
		},
		// The role list skips a folder, so setup planned to write the role file
		// and found the folder only after it had made the queue folder.
		{name: "a folder at the project's role file path", folder: true, want: []string{"is not a role file that setup can read; setup does not replace it"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			project := setupCoordinatorFixture(t)
			dir := project
			if test.user {
				home, err := amqhome.Dir()
				if err != nil {
					t.Fatal(err)
				}
				dir = filepath.Dir(home)
			}
			path := filepath.Join(dir, ".amq", "roles", "coordinator.json")
			switch {
			case test.folder:
				if err := os.MkdirAll(path, 0o700); err != nil {
					t.Fatal(err)
				}
				test.want = append(test.want, path)
			case test.role != "":
				writeSetupFile(t, path, test.role)
				test.want = append(test.want, path)
			}
			before := setupTreeDigest(t, project)
			args := append([]string{"-y", "--coordinator", "claude", "--model", "claude-opus-4-1", "--launcher-preference", "commands"}, test.args...)
			_, err := captureEnvStdout(t, func() error { return runSetup(args) })
			if err == nil {
				t.Fatal("setup succeeded, want a refusal")
			}
			for _, want := range test.want {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error %q does not contain %q", err, want)
				}
			}
			if before != setupTreeDigest(t, project) {
				t.Fatal("the refused setup changed the project")
			}
		})
	}
}

// A role file made between the preview and the answer was found only at its
// write, after a first setup had made the queue folder.
func TestSetupCoordinatorRefusesARoleFileMadeAfterThePreview(t *testing.T) {
	project := setupCoordinatorFixture(t)
	var before [32]byte
	err := runSetupAnswering(t, []string{"--coordinator", "claude", "--model", "claude-opus-4-1", "--launcher-preference", "commands"}, "", func() {
		writeSetupFile(t, filepath.Join(project, ".amq", "roles", "coordinator.json"), `{"schema":1,"command":["claude"]}`)
		before = setupTreeDigest(t, project)
	})
	if GetExitCode(err) != ExitActionRequired || err == nil || !strings.Contains(err.Error(), ".amq/roles/coordinator.json changed while setup ran: the file was created; nothing was written") {
		t.Fatalf("setup error = %v, want a refusal of the new role file", err)
	}
	if before != setupTreeDigest(t, project) {
		t.Fatal("the refused setup changed the project")
	}
}
