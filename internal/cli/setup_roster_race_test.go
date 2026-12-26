package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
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
		first   string // the --root of a first setup; empty: the project is set up
		atProbe bool
		change  func(t *testing.T, root string)
		refusal []string
		absent  string
		want    []string
	}{
		{name: "a registered agent stays", want: []string{"claude", "codex", "remote"}, change: func(t *testing.T, root string) {
			if _, err := config.EnsureAgent(root, "remote"); err != nil {
				t.Error(err)
			}
		}},
		{name: "an agent registered before the first question stays", atProbe: true, want: []string{"claude", "codex", "remote"}, change: func(t *testing.T, root string) {
			if _, err := config.EnsureAgent(root, "remote"); err != nil {
				t.Error(err)
			}
		}},
		// Review finding on #2949 (agent-message-queue-wehx): the advice named
		// --external and only the new agent. That flag replaces the declared list,
		// so a user who followed the advice lost the agents declared before.
		{name: "changed send_peers is refused before any write", refusal: []string{"send_peers", "run the same command again with --preview in place of -y or --apply <digest>, or interactively", "in the complete --external list (with --fleet: in the external list of the fleet file)"}, change: func(t *testing.T, root string) {
			if _, err := config.EnsureAgent(root, "remote"); err != nil {
				t.Error(err)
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
		}},
		// Review findings (agent-message-queue-wehx): the refusal did not say that
		// the next setup fails until the user corrects the file, and then it still
		// advised --preview, which fails too.
		{name: "invalid JSON must be corrected first", refusal: []string{"not valid JSON; nothing was written; correct the file first"}, absent: "--preview", change: func(t *testing.T, root string) {
			if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte("{"), 0o600); err != nil {
				t.Error(err)
			}
		}},
		{name: "an invalid agent must be corrected first", refusal: []string{"invalid agent: ", "nothing was written; correct the file first"}, absent: "--preview", change: func(t *testing.T, root string) {
			if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte(`{"version":1,"agents":["claude","BAD X"]}`), 0o600); err != nil {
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
		// Seen in a live run (agent-message-queue-z4hv): a second setup declared
		// carol while the question was open, and the first one then wrote its older
		// declaration over it and reported success.
		{name: "a declaration that another setup changed is refused", refusal: []string{".amq/launch.json changed while setup ran: ", "run the same command again with --preview"}, change: func(t *testing.T, _ string) {
			if err := runSetup([]string{"-y", "--external", "carol"}); err != nil {
				t.Error(err)
			}
		}},
		// Review finding (agent-message-queue-z4hv): the refusal advised --preview,
		// which fails without the file unless these flags are given.
		{name: "a removed declaration names the flags that the preview then needs", refusal: []string{".amq/launch.json changed while setup ran: the file was removed", "--preview also needs --agents, --default-session, and --launcher-preference"}, change: func(t *testing.T, _ string) {
			if err := os.Remove(setupConfigPath); err != nil {
				t.Error(err)
			}
		}},
		{name: "an equal rewrite of the declaration is not refused", want: []string{"claude", "codex"}, change: func(t *testing.T, _ string) {
			var compact bytes.Buffer
			data, err := os.ReadFile(setupConfigPath)
			if err == nil {
				err = json.Compact(&compact, data)
			}
			if err == nil {
				err = os.WriteFile(setupConfigPath, compact.Bytes(), 0o600)
			}
			if err != nil {
				t.Error(err)
			}
		}},
		// Seen in live runs (agent-message-queue-wdrn): two first setups named
		// different roots, and the one that ended last replaced .amqrc without a
		// message, so the agents of the other one looked at an unused queue.
		{name: "a first setup that chose another root is refused", first: "qa", refusal: []string{".amqrc changed while setup ran: it now selects root \"qb\"", "nothing was written; run the command again without --root or with --root \"qb\", and with --preview"}, change: func(t *testing.T, _ string) {
			if err := runSetup([]string{"-y", "--root", "qb", "--agents", "claude,codex", "--default-session", "work", "--launcher-preference", "commands"}); err != nil {
				t.Error(err)
			}
		}},
		// Found in the review of the same change: the refusal named another root
		// when only another field was new.
		{name: "another field in .amqrc is refused without advice about the root", refusal: []string{".amqrc changed while setup ran: it selects the same root \".agent-mail\" as this setup; nothing was written"}, absent: "without --root", change: func(t *testing.T, _ string) {
			if err := os.WriteFile(".amqrc", []byte(`{"root":".agent-mail","project":"x"}`), 0o644); err != nil {
				t.Error(err)
			}
		}},
		{name: "an .amqrc that lost its root must be corrected first", refusal: []string{".amqrc changed while setup ran: ", ".amqrc names no queue root; ", "add `\"root\": \".agent-mail\",` (with the comma) directly after the first `{` of the file; nothing was written; correct the file first"}, absent: "--preview", change: func(t *testing.T, _ string) {
			if err := os.WriteFile(".amqrc", []byte(`{"project":"x"}`), 0o644); err != nil {
				t.Error(err)
			}
		}},
		{name: "a first setup that chose the same root is not refused", first: "qa", want: []string{"claude", "codex"}, change: func(t *testing.T, _ string) {
			if err := runSetup([]string{"-y", "--root", "qa", "--agents", "claude,codex", "--default-session", "work", "--launcher-preference", "commands"}); err != nil {
				t.Error(err)
			}
		}},
		{name: "the same declaration by another setup is not refused", want: []string{"claude", "codex"}, change: func(t *testing.T, _ string) {
			if err := runSetup([]string{"-y", "--agents", "claude,codex"}); err != nil {
				t.Error(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project := setupProjectFixture(t, "claude", "codex")
			root := filepath.Join(project, defaultCoopRoot)
			var args []string
			if tc.first != "" {
				root = filepath.Join(project, tc.first)
				args = []string{"--root", tc.first}
			} else if _, err := captureEnvStdout(t, func() error {
				return runSetup([]string{"-y", "--agents", "claude", "--default-session", "work", "--launcher-preference", "commands"})
			}); err != nil {
				t.Fatal(err)
			}
			var before [32]byte
			if tc.atProbe {
				adapters := setupHarnessAdapters()
				adapters[0] = setupProbeAdapter{setupFixtureAdapter{name: "claude"}, func() { tc.change(t, root) }}
				setupHarnessAdapters = func() []launch.HarnessAdapter { return adapters }
			}
			err := runSetupAnswering(t, args, "claude,codex\nwork\ncommands\n", func() {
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
				if tc.absent != "" && strings.Contains(err.Error(), tc.absent) {
					t.Fatalf("setup error = %v, want it without %s", err, tc.absent)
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
			if !slices.Equal(cfg.Agents, tc.want) {
				t.Fatalf("agents = %v, want %v", cfg.Agents, tc.want)
			}
		})
	}
}

// Found in the review of agent-message-queue-wdrn: in a sandbox that permits
// writes only in the project, setup failed because it could not make its lock. A
// file in the place of the lock folder stops that write for each user and system.
func TestSetupContinuesWithoutALockItCannotMake(t *testing.T) {
	project := setupProjectFixture(t, "claude", "codex")
	home := filepath.Join(os.Getenv("HOME"), ".amq")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "setup-locks"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := captureEnvOutput(t, func() error {
		return runSetup([]string{"-y", "--json", "--agents", "claude,codex", "--default-session", defaultSessionName, "--launcher-preference", "commands"})
	})
	if err != nil {
		t.Fatal(err)
	}
	assertCompleteSetup(t, project, "claude", "codex")
	var result setupResult
	if err := json.Unmarshal([]byte(stdout), &result); err != nil || result.Status != "configured" {
		t.Fatalf("stdout = %s, %v, want the setup result", stdout, err)
	}
	if strings.Count(stderr, "\n") != 1 || !strings.Contains(stderr, "continues without it; do not run another setup") {
		t.Fatalf("stderr = %q, want one line that says setup has no lock", stderr)
	}
}

// Found in the review of agent-message-queue-wdrn: in a project that is the home
// folder, git status listed the lock file of setup.
func TestSetupLockStaysOutOfGitStatusInAHomeProject(t *testing.T) {
	project := setupProjectFixture(t, "claude")
	t.Setenv("HOME", project)
	if _, err := captureEnvStdout(t, func() error {
		return runSetup([]string{"-y", "--no-gitignore", "--agents", "claude", "--default-session", "work", "--launcher-preference", "commands"})
	}); err != nil {
		t.Fatal(err)
	}
	if locks, err := filepath.Glob(filepath.Join(project, ".amq", "setup-locks", "*.lock")); err != nil || len(locks) != 1 {
		t.Fatalf("lock files = %v, %v, want one", locks, err)
	}
	if output, err := exec.Command("git", "init", "--quiet", project).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, output)
	}
	status, err := exec.Command("git", "-C", project, "status", "--porcelain", "--untracked-files=all").CombinedOutput()
	if err != nil {
		t.Fatalf("git status: %v\n%s", err, status)
	}
	if !strings.Contains(string(status), ".amq/launch.json") || strings.Contains(string(status), "setup-locks") {
		t.Fatalf("git status = %s, want the declaration and no setup lock", status)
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

// runSetupAnswering runs interactive setup with args and input, calls atPrompt while
// the last question is open, and then confirms.
func runSetupAnswering(t *testing.T, args []string, input string, atPrompt func()) error {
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
