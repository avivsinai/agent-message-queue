package cli

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/config"
)

// Review finding on #2938 (agent-message-queue-2mpd): setup wrote the roster
// that it read before its question, so an agent that registered while the
// question was open was gone after the answer.
func TestSetupMergesTheRosterChangedWhileItAsks(t *testing.T) {
	for _, tc := range []struct {
		name    string
		change  func(t *testing.T, root string)
		refusal string
	}{
		{name: "a registered agent stays", change: func(t *testing.T, root string) {
			if _, err := config.EnsureAgent(root, "remote"); err != nil {
				t.Error(err)
			}
		}},
		{name: "changed send_peers is refused before any write", refusal: "send_peers", change: func(t *testing.T, root string) {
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
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project := setupProjectFixture(t, "claude", "codex")
			if _, err := captureEnvStdout(t, func() error {
				return runSetup([]string{"-y", "--agents", "claude", "--default-session", "work", "--launcher-preference", "commands"})
			}); err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(project, defaultCoopRoot)
			var before [32]byte
			err := runSetupAnswering(t, "claude,codex\nwork\ncommands\n", func() {
				tc.change(t, root)
				before = setupTreeDigest(t, project)
			})
			if tc.refusal != "" {
				if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), tc.refusal) {
					t.Fatalf("setup error = %v, want a refusal that names %s", err, tc.refusal)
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
			if want := []string{"claude", "codex", "remote"}; !slices.Equal(cfg.Agents, want) {
				t.Fatalf("agents = %v, want %v", cfg.Agents, want)
			}
		})
	}
}

// runSetupAnswering runs interactive setup with input, calls atPrompt while
// the last question is open, and then confirms.
func runSetupAnswering(t *testing.T, input string, atPrompt func()) error {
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
	runErr := runSetup(nil)
	os.Stdin, os.Stdout = oldStdin, oldStdout
	_ = stdout.Close()
	<-watched
	_ = screen.Close()
	_ = stdin.Close()
	return runErr
}
