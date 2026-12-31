package cli

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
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
	previous := setupBoardInit
	t.Cleanup(func() { setupBoardInit = previous })
	setupBoardInit = func() (string, error) { return "", nil }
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
	if err != nil || !strings.HasPrefix(string(role), `{"schema":1,"command":["claude","--model","claude-opus-4-1"],"initial_input":{"kind":"argument",`) {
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

// A new coordinator gets the line that names its rules at its start and at
// each resume. agy takes neither input, so its role file has no line and setup
// still succeeds.
func TestSetupCoordinatorNamesItsRulesAtStartAndResume(t *testing.T) {
	const line = `You are the coordinator of this AMQ hub. Load the amq-lead skill and follow its section "Coordinator team lifecycle".`
	for _, test := range []struct {
		harness   string
		validator launch.CommittedConfigValidator
		want      string
	}{
		{harness: "claude", validator: launch.NewClaudeAdapter("claude"), want: line},
		{harness: "agy", validator: launch.NewAgyAdapter("agy")},
	} {
		t.Run(test.harness, func(t *testing.T) {
			project := setupCoordinatorFixture(t)
			setupHarnessAdapters = func() []launch.HarnessAdapter {
				return []launch.HarnessAdapter{setupValidatingFixtureAdapter{setupFixtureAdapter: setupFixtureAdapter{name: test.harness}, validator: test.validator}}
			}
			if output, err := captureEnvStdout(t, func() error {
				return runSetup([]string{"-y", "--coordinator", test.harness, "--launcher-preference", "commands"})
			}); err != nil {
				t.Fatalf("setup: %v\n%s", err, output)
			}
			declaration := filepath.Join(project, setupConfigPath)
			data, err := os.ReadFile(declaration)
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := launch.ParseProjectConfig(declaration, data)
			if err != nil {
				t.Fatal(err)
			}
			for name, input := range map[string]*launch.InitialInputRequest{"initial_input": cfg.Agents[0].InitialInput, "resume_input": cfg.Agents[0].ResumeInput} {
				if (input != nil) != (test.want != "") || input != nil && input.Value != test.want {
					t.Errorf("%s = %+v, want %q", name, input, test.want)
				}
			}
		})
	}
}

// Issue #3200: after the owner's setup of a new hub, the coordinator's first
// team request failed because no step had made a board. The owner's setup now
// makes it. An agent session and an older queue get the owner's command.
func TestSetupCoordinatorMakesTheBoardOfANewHub(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the board does not run on Windows")
	}
	const command = "\n  amq-board sync --init\n"
	for _, test := range []struct {
		name            string
		agent, oldQueue bool
		want            string
	}{
		{name: "owner", want: "\nBoard: made.\nadd a passkey\nStart the coordinator"},
		{name: "agent session", agent: true, want: "\nBoard: none; only the owner makes the first one. "},
		{name: "older queue", oldQueue: true, want: "\nBoard: none. If this queue had a board, restore "},
	} {
		t.Run(test.name, func(t *testing.T) {
			project := setupCoordinatorFixture(t)
			setOptionalEnv(t, envMe, "", false)
			for _, name := range sessionguard.AgentSessionMarkers() {
				t.Setenv(name, "")
			}
			if test.agent {
				t.Setenv(sessionguard.ManagedSessionEnv, "1")
			}
			if test.oldQueue {
				if err := os.Mkdir(filepath.Join(project, defaultCoopRoot), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			inits := 0
			setupBoardInit = func() (string, error) { inits++; return "add a passkey\n", nil }
			output, err := captureEnvStdout(t, func() error {
				return runSetup([]string{"-y", "--coordinator", "claude", "--launcher-preference", "commands"})
			})
			made := !test.agent && !test.oldQueue
			if err != nil || (inits == 1) != made || !strings.Contains(output, test.want) || strings.Contains(output, command) == made {
				t.Fatalf("setup = %v, board creations %d, output:\n%s", err, inits, output)
			}
		})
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

func TestSetupCoordinatorRefusesARoleChangedAtTheQuestion(t *testing.T) {
	const opus = `{"schema":1,"command":["claude","--model","claude-opus-4-1"]}`
	for _, tc := range []struct {
		name string
		// before is the coordinator role file in the project, or with user set
		// in the user's roles, when setup starts. atQuestion is the project role
		// file written while setup asks its question.
		before, atQuestion string
		user               bool
		want               string
	}{
		// A role file made between the preview and the answer was found only at
		// its write, after a first setup had made the queue folder.
		{name: "a role file made at the question", atQuestion: `{"schema":1,"command":["claude"]}`,
			want: ".amq/roles/coordinator.json changed while setup ran: the file was created; nothing was written"},
		// Review finding: PR 3053 review found that setup committed after the
		// model of a matching project role changed at the question, because only
		// the preview checked an existing role.
		{name: "the model of the project role changed", before: opus, atQuestion: `{"schema":1,"command":["claude","--model","claude-sonnet-4-5"]}`,
			want: "role coordinator changed while setup ran: it no longer resolves to the role file and the command that the preview showed; nothing was written"},
		// Review finding: PR 3053 review found that a project role made at the
		// question, which wins over the user role that the preview showed, was
		// not checked either.
		{name: "a project role made over the user role", before: opus, user: true, atQuestion: `{"schema":1,"command":["claude","--model","claude-sonnet-4-5"]}`,
			want: "role coordinator changed while setup ran: it no longer resolves to the role file and the command that the preview showed; nothing was written"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project := setupCoordinatorFixture(t)
			if tc.before != "" {
				dir := project
				if tc.user {
					home, err := amqhome.Dir()
					if err != nil {
						t.Fatal(err)
					}
					dir = filepath.Dir(home)
				}
				writeSetupFile(t, filepath.Join(dir, ".amq", "roles", "coordinator.json"), tc.before)
			}
			var before [32]byte
			err := runSetupAnswering(t, []string{"--coordinator", "claude", "--model", "claude-opus-4-1", "--launcher-preference", "commands"}, "", func() {
				writeSetupFile(t, filepath.Join(project, ".amq", "roles", "coordinator.json"), tc.atQuestion)
				before = setupTreeDigest(t, project)
			})
			if GetExitCode(err) != ExitActionRequired || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("setup error = %v, want %q", err, tc.want)
			}
			if before != setupTreeDigest(t, project) {
				t.Fatal("the refused setup changed the project")
			}
		})
	}
}
