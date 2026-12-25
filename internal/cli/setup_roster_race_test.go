package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// Review finding on #2938 (agent-message-queue-2mpd): setup wrote the roster
// that it read before its question, so an agent that registered while the
// question was open was gone after the answer. Review finding on the first fix:
// setup read the roster after the harness probes and the first questions, so an
// agent that registered during those was still gone.
func TestSetupMergesTheRosterChangedWhileItAsks(t *testing.T) {
	for _, tc := range []struct {
		name    string
		atProbe bool
		change  func(t *testing.T, root string)
		fleet   bool
		input   string
		args    []string
		refusal []string
	}{
		{name: "a registered agent stays", change: func(t *testing.T, root string) {
			if _, err := config.EnsureAgent(root, "remote"); err != nil {
				t.Error(err)
			}
		}},
		{name: "an agent registered before the first question stays", atProbe: true, change: func(t *testing.T, root string) {
			if _, err := config.EnsureAgent(root, "remote"); err != nil {
				t.Error(err)
			}
		}},
		{name: "changed send_peers is refused before any write", refusal: []string{"send_peers", "--external alice,remote"}, change: func(t *testing.T, root string) { changeSendPeers(t, root) }},
		// Review finding on #2949 (agent-message-queue-wehx): the advice named
		// only --external and the new agent, and that flag replaces the declared
		// list, so a user who followed it lost alice. --fleet refuses the flag.
		{name: "the advice for a fleet file gives its complete list", fleet: true, refusal: []string{"send_peers", `"external": ["alice", "remote"] in fleet file fleet.json`}, change: func(t *testing.T, root string) { changeSendPeers(t, root) }},
		// Review finding (agent-message-queue-wehx): the advice put a consultant
		// into --external, which refuses it, and called a consultant undeclared
		// that a parallel setup had declared.
		{name: "the advice leaves out consultants", refusal: []string{"is not declared (remote, work-consultant-3); to keep remote, use for example --external alice,remote"}, change: func(t *testing.T, root string) {
			declareInParallel(t, `[{"handle":"claude","command":["claude"]}],"external":["alice"],"consultants":[{"n":1,"program":"codex","model":"gpt-5"}]`)
			changeSendPeers(t, root, "work-consultant-1", "remote", "work-consultant-3")
		}},
		// Review findings (agent-message-queue-wehx): the advice took the external
		// list and the session from the start of the run. A user who followed it
		// removed an agent that a parallel setup had declared, or got an error.
		{name: "the advice keeps an agent that a parallel setup made external", refusal: []string{"--external alice,claude,remote"}, change: func(t *testing.T, root string) {
			declareInParallel(t, `[{"handle":"codex","command":["codex"]}],"external":["alice","claude"]`)
			changeSendPeers(t, root)
		}},
		{name: "the advice leaves out an agent that a parallel setup made a seat", refusal: []string{"--external remote"}, change: func(t *testing.T, root string) {
			declareInParallel(t, `[{"handle":"claude","command":["claude"]},{"handle":"alice","command":["claude"]}]`)
			changeSendPeers(t, root)
		}},
		{name: "the advice uses the session of this run", input: "claude,codex\ncommands\n", args: []string{"--default-session", "other"}, refusal: []string{"is not declared (remote, other-consultant-4); to keep remote, use for example --external alice,remote"}, change: func(t *testing.T, root string) {
			declareInParallel(t, `[{"handle":"claude","command":["claude"]}],"external":["alice"],"consultants":[{"n":1,"program":"codex","model":"gpt-5"}]`)
			changeSendPeers(t, root, "other-consultant-1", "remote", "other-consultant-4")
		}},
		{name: "the advice uses the lists of this run", input: "work\ncommands\n", args: []string{"--agents", "claude", "--external", "carol"}, refusal: []string{"is not declared (remote); to keep remote, use for example --external carol,bob,remote"}, change: func(t *testing.T, root string) {
			declareInParallel(t, `[{"handle":"claude","command":["claude"]},{"handle":"remote","command":["claude"]}],"external":["alice","bob"]`)
			changeSendPeers(t, root)
		}},
		// Review finding (agent-message-queue-wehx): the advice did not say that
		// setup refuses the file until the user corrects it.
		{name: "an invalid agent must be corrected first", refusal: []string{"invalid agent, which you must correct in the file first", "--external alice,remote"}, change: func(t *testing.T, root string) {
			if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte(`{"version":1,"agents":["claude","alice","BAD X","remote"]}`), 0o600); err != nil {
				t.Error(err)
			}
		}},
		// Review finding on #2949 (agent-message-queue-wehx): setup printed a raw
		// error with exit code 1.
		{name: "a removed queue folder is refused", refusal: []string{"config.json changed while setup ran: the file was removed"}, change: func(t *testing.T, root string) {
			if err := os.RemoveAll(root); err != nil {
				t.Error(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project := setupProjectFixture(t, "claude", "codex")
			if _, err := captureEnvStdout(t, func() error {
				return runSetup([]string{"-y", "--agents", "claude", "--external", "alice", "--default-session", "work", "--launcher-preference", "commands"})
			}); err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(project, defaultCoopRoot)
			var before [32]byte
			if tc.atProbe {
				adapters := setupHarnessAdapters()
				adapters[0] = setupProbeAdapter{setupFixtureAdapter{name: "claude"}, func() { tc.change(t, root) }}
				setupHarnessAdapters = func() []launch.HarnessAdapter { return adapters }
			}
			input, args := "claude,codex\nwork\ncommands\n", tc.args
			if tc.input != "" {
				input = tc.input
			}
			if tc.fleet {
				declaration, err := os.ReadFile(filepath.Join(project, setupConfigPath))
				if err != nil {
					t.Fatal(err)
				}
				writeSetupFile(t, filepath.Join(project, "fleet.json"), string(declaration))
				input, args = "commands\n", []string{"--fleet", "fleet.json"}
			}
			err := runSetupAnswering(t, input, args, func() {
				if !tc.atProbe {
					tc.change(t, root)
				}
				before = setupTreeDigest(t, project)
			})
			if tc.refusal != nil {
				if GetExitCode(err) != ExitActionRequired {
					t.Fatalf("setup error = %v, want a refusal", err)
				}
				for _, word := range tc.refusal {
					if !strings.Contains(err.Error(), word) {
						t.Fatalf("setup error = %v, want it to name %s", err, word)
					}
				}
				if setupTreeDigest(t, project) != before {
					t.Fatal("refused setup changed the project")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := config.LoadConfig(filepath.Join(root, "meta", "config.json"))
			if err != nil {
				t.Fatal(err)
			}
			if want := []string{"claude", "codex", "alice", "remote"}; !slices.Equal(cfg.Agents, want) {
				t.Fatalf("agents = %v, want %v", cfg.Agents, want)
			}
		})
	}
}

// declareInParallel writes the declaration of another setup; agents starts with
// the list of seats.
func declareInParallel(t *testing.T, agents string) {
	if err := os.WriteFile(setupConfigPath, []byte(`{"schema":1,"default_session":"work","agents":`+agents+`}`), 0o600); err != nil {
		t.Error(err)
	}
}

// changeSendPeers registers handles, or remote without any, and changes a field
// that setup owns.
func changeSendPeers(t *testing.T, root string, handles ...string) {
	if len(handles) == 0 {
		handles = []string{"remote"}
	}
	for _, handle := range handles {
		if _, err := config.EnsureAgent(root, handle); err != nil {
			t.Error(err)
		}
	}
	path := filepath.Join(root, "meta", "config.json")
	var fields map[string]any
	data, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(data, &fields)
	}
	if err == nil {
		fields["send_peers"] = map[string][]string{"codex": {"claude"}}
		data, err = json.Marshal(fields)
	}
	if err == nil {
		err = os.WriteFile(path, data, 0o600)
	}
	if err != nil {
		t.Error(err)
	}
}

// setupProbeAdapter calls probed when setup asks the harness for its version.
type setupProbeAdapter struct {
	setupFixtureAdapter
	probed func()
}

func (a setupProbeAdapter) Capabilities(ctx context.Context) launch.AdapterCapabilities {
	a.probed()
	return a.setupFixtureAdapter.Capabilities(ctx)
}

// runSetupAnswering runs interactive setup with args and input, calls atPrompt
// while the last question is open, and then confirms.
func runSetupAnswering(t *testing.T, input string, args []string, atPrompt func()) error {
	t.Helper()
	stdin, answers, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	screen, stdout, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStdin, oldStdout := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = stdin, stdout
	setupIsTerminal = func() bool { return true }
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		defer func() { _ = answers.Close() }()
		_, _ = answers.WriteString(input)
		reader, seen := bufio.NewReader(screen), ""
		for {
			char, err := reader.ReadByte()
			if err != nil {
				return
			}
			if seen += string(char); strings.HasSuffix(seen, "Create this setup? [Y/n]: ") {
				atPrompt()
				_, _ = answers.WriteString("y\n")
			}
		}
	}()
	runErr := runSetup(args)
	os.Stdin, os.Stdout = oldStdin, oldStdout
	_ = stdout.Close()
	<-watched
	_ = screen.Close()
	_ = stdin.Close()
	return runErr
}
