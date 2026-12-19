//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/avivsinai/agent-message-queue/internal/usagetransport/command"
)

func TestCoopFolderTrustExecWiring(t *testing.T) {
	main, _ := makeLinkedWorktree(t, "")
	resolvedMain, err := filepath.EvalSymlinks(main)
	if err != nil {
		t.Fatal(err)
	}
	main = resolvedMain
	config := t.TempDir()
	provider := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(provider, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config, ".claude.json"), []byte(`{"projects":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "queue")
	testBinary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, testBinary, "coop", "exec", "--root", root, "--no-wake", "--me", "agent", provider)
	cmd.Dir = main
	cmd.Env = append(os.Environ(), cliHelperEnv+"=1", cliTestWalkCeilingEnv+"="+main, "AMQ_NO_UPDATE_CHECK=1",
		"CLAUDE_CONFIG_DIR="+config, "HOME="+t.TempDir(), "AM_ROOT=", "AM_BASE_ROOT=", "AM_SESSION=", "AM_ME=", "AM_ROOT_ID=", "AM_BASE_ROOT_ID=")
	master, err := pty.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	output := make(chan []byte, 1)
	go func() {
		data, _ := io.ReadAll(master)
		output <- data
	}()
	waitErr := cmd.Wait()
	_ = master.Close()
	text := <-output
	if ctx.Err() != nil || waitErr != nil {
		t.Fatalf("coop exec = %v, %v; output %s", ctx.Err(), waitErr, text)
	}
	data, err := os.ReadFile(filepath.Join(config, ".claude.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte(fmt.Sprintf("%q", main))) || !bytes.Contains(data, []byte("hasTrustDialogAccepted")) {
		t.Fatalf("real coop exec did not write Claude trust for %q: %s", main, data)
	}
}

func TestCoopFolderTrustClaudeAndPi(t *testing.T) {
	main, worktree := makeLinkedWorktree(t, "")
	subfolder := filepath.Join(main, "sub")
	if err := os.Mkdir(subfolder, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		start string
	}{{"main", main}, {"subfolder", subfolder}, {"linked worktree", worktree}} {
		t.Run(tc.name+" claude", func(t *testing.T) {
			config := t.TempDir()
			t.Setenv("CLAUDE_CONFIG_DIR", config)
			path := filepath.Join(config, ".claude.json")
			c := &coopExecRun{binaryPath: filepath.Join(t.TempDir(), "claude")}
			if tc.start == worktree {
				// Review finding: Claude's linked-worktree key is unproven, so the launch must keep its native prompt.
				applyCoopExecFolderTrustForTest(t, c, tc.start, true)
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("linked worktree wrote Claude trust: %v", err)
				}
				return
			}
			before := []byte(`{"numStartups":7,"projects":{"/other":{"hasTrustDialogAccepted":true}}}`)
			if err := os.WriteFile(path, before, 0o600); err != nil {
				t.Fatal(err)
			}
			applyCoopExecFolderTrustForTest(t, c, tc.start, true)
			var state struct {
				NumStartups int `json:"numStartups"`
				Projects    map[string]struct {
					Trusted bool `json:"hasTrustDialogAccepted"`
				} `json:"projects"`
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(data, &state); err != nil {
				t.Fatal(err)
			}
			if state.NumStartups != 7 || !state.Projects["/other"].Trusted || !state.Projects[main].Trusted {
				t.Fatalf("Claude trust state = %s; want main checkout %q and unrelated settings preserved", data, main)
			}
			if len(state.Projects) != 2 {
				t.Fatalf("Claude wrote an extra native key: %s", data)
			}
			if got := claudeStartupTrust(tc.start); got != startupTrustAccepted {
				t.Fatalf("Claude startup trust = %v; want the saved main-checkout key accepted", got)
			}
			first := data
			applyCoopExecFolderTrustForTest(t, c, tc.start, true)
			data, err = os.ReadFile(path)
			if err != nil || string(data) != string(first) {
				t.Fatalf("repeated Claude trust changed the file: %v", err)
			}
		})
		t.Run(tc.name+" pi", func(t *testing.T) {
			agentDir := t.TempDir()
			t.Setenv("PI_CODING_AGENT_DIR", agentDir)
			c := &coopExecRun{binaryPath: filepath.Join(t.TempDir(), "pi")}
			applyCoopExecFolderTrustForTest(t, c, tc.start, true)
			data, err := os.ReadFile(filepath.Join(agentDir, "trust.json"))
			if err != nil {
				t.Fatal(err)
			}
			var entries map[string]bool
			if err := json.Unmarshal(data, &entries); err != nil {
				t.Fatal(err)
			}
			if len(entries) != 1 || !entries[tc.start] {
				t.Fatalf("Pi trust = %s; want only start folder %q", data, tc.start)
			}
			applyCoopExecFolderTrustForTest(t, c, tc.start, true)
			repeated, err := os.ReadFile(filepath.Join(agentDir, "trust.json"))
			if err != nil || !bytes.Equal(repeated, data) {
				t.Fatalf("repeated Pi trust changed the file: %v", err)
			}
		})
	}
	t.Run("claude skips a missing config", func(t *testing.T) {
		config := t.TempDir()
		t.Setenv("CLAUDE_CONFIG_DIR", config)
		c := &coopExecRun{binaryPath: filepath.Join(t.TempDir(), "claude")}
		applyCoopExecFolderTrustForTest(t, c, main, true)
		if _, err := os.Stat(filepath.Join(config, ".claude.json")); !os.IsNotExist(err) {
			t.Fatalf("missing Claude config was created: %v", err)
		}
	})
	t.Run("claude skips null project maps", func(t *testing.T) {
		config := t.TempDir()
		t.Setenv("CLAUDE_CONFIG_DIR", config)
		path := filepath.Join(config, ".claude.json")
		before := []byte(`{"projects":null}`)
		if err := os.WriteFile(path, before, 0o600); err != nil {
			t.Fatal(err)
		}
		c := &coopExecRun{binaryPath: filepath.Join(t.TempDir(), "claude")}
		applyCoopExecFolderTrustForTest(t, c, worktree, true)
		data, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(data, before) {
			t.Fatalf("null Claude projects changed: %s, %v", data, err)
		}
	})
}

func TestCoopFolderTrustSkipsWithoutGrant(t *testing.T) {
	for _, tc := range []struct {
		name        string
		provider    string
		managed     bool
		interactive bool
		args        []string
	}{
		{name: "managed", provider: "claude", managed: true, interactive: true},
		{name: "unattended", provider: "pi", interactive: false},
		{name: "pi print", provider: "pi", interactive: true, args: []string{"--print"}},
		{name: "pi json", provider: "pi", interactive: true, args: []string{"--mode", "json"}},
		{name: "pi explicit no", provider: "pi", interactive: true, args: []string{"--no-approve"}},
		{name: "pi explicit yes", provider: "pi", interactive: true, args: []string{"--approve"}},
		{name: "pi explicit inline", provider: "pi", interactive: true, args: []string{"--approve=true"}},
		{name: "claude print", provider: "claude", interactive: true, args: []string{"--print"}},
		{name: "claude help", provider: "claude", interactive: true, args: []string{"--help"}},
		{name: "pi help", provider: "pi", interactive: true, args: []string{"help"}},
		{name: "agy help", provider: "agy", interactive: true, args: []string{"help"}},
		{name: "codex managed", provider: "codex", managed: true, interactive: true},
		{name: "codex unattended", provider: "codex", interactive: false},
		{name: "codex print", provider: "codex", interactive: true, args: []string{"exec"}},
		{name: "codex caller config", provider: "codex", interactive: true, args: []string{"-c", `projects."/tmp".trust_level="trusted"`}},
		{name: "agy hand start", provider: "agy", interactive: true},
		{name: "agy print", provider: "agy", interactive: true, args: []string{"--print"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			main, _ := makeLinkedWorktree(t, "")
			config := t.TempDir()
			t.Setenv("CLAUDE_CONFIG_DIR", config)
			t.Setenv("PI_CODING_AGENT_DIR", config)
			t.Setenv("CODEX_HOME", config)
			marker := filepath.Join(config, "provider-called")
			t.Setenv("AMQ_TEST_FOLDER_TRUST_CALLED", marker)
			binary := filepath.Join(t.TempDir(), tc.provider)
			if err := os.WriteFile(binary, []byte("#!/bin/sh\n: > \"$AMQ_TEST_FOLDER_TRUST_CALLED\"\necho 'codex-cli 0.175.0'\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			c := &coopExecRun{binaryPath: binary, managedLaunchNonce: map[bool]string{true: "managed"}[tc.managed], agentArgs: tc.args}
			applyCoopExecFolderTrustForTest(t, c, main, tc.interactive)
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("provider ran without a grant: %v", err)
			}
			for _, name := range []string{".claude.json", "trust.json", "config.toml"} {
				if _, err := os.Stat(filepath.Join(config, name)); !os.IsNotExist(err) {
					t.Fatalf("%s was written: %v", name, err)
				}
			}
		})
	}
}

func TestCoopFolderTrustSkipsHomeAndNonGit(t *testing.T) {
	for _, provider := range []string{"claude", "pi"} {
		t.Run(provider+" home", func(t *testing.T) {
			home := t.TempDir()
			if err := os.Mkdir(filepath.Join(home, ".git"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			config := t.TempDir()
			t.Setenv("CLAUDE_CONFIG_DIR", config)
			t.Setenv("PI_CODING_AGENT_DIR", config)
			c := &coopExecRun{binaryPath: filepath.Join(t.TempDir(), provider)}
			applyCoopExecFolderTrustForTest(t, c, home, true)
			if entries, _ := os.ReadDir(config); len(entries) != 0 {
				t.Fatalf("HOME start wrote trust: %v", entries)
			}
		})
		t.Run(provider+" outside git", func(t *testing.T) {
			config := t.TempDir()
			t.Setenv("CLAUDE_CONFIG_DIR", config)
			t.Setenv("PI_CODING_AGENT_DIR", config)
			c := &coopExecRun{binaryPath: filepath.Join(t.TempDir(), provider)}
			outside, err := os.MkdirTemp(testRealTempDir, "amq-coop-non-git-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(outside) })
			applyCoopExecFolderTrustForTest(t, c, outside, true)
			if entries, _ := os.ReadDir(config); len(entries) != 0 {
				t.Fatalf("non-Git start wrote trust: %v", entries)
			}
		})
	}
}

func TestCoopFolderTrustHomeGitRoot(t *testing.T) {
	for _, provider := range []string{"claude", "codex"} {
		t.Run(provider+" skips a repository that contains HOME", func(t *testing.T) {
			home, start := makeHomeGitStart(t)
			t.Setenv("HOME", home)
			config := t.TempDir()
			t.Setenv("CLAUDE_CONFIG_DIR", config)
			t.Setenv("CODEX_HOME", config)
			requests := filepath.Join(config, "requests.ndjson")
			binary := filepath.Join(t.TempDir(), provider)
			if provider == "codex" {
				binary = fakeCodexFolderTrustBinary(t, "0.175.0", home, requests)
			} else if err := os.WriteFile(filepath.Join(config, ".claude.json"), []byte(`{"projects":{}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			c := &coopExecRun{binaryPath: binary}
			applyCoopExecFolderTrustForTest(t, c, start, true)
			if provider == "claude" {
				data, err := os.ReadFile(filepath.Join(config, ".claude.json"))
				if err != nil || string(data) != `{"projects":{}}` {
					t.Fatalf("HOME repository changed Claude config: %s, %v", data, err)
				}
			}
			for _, name := range []string{"config.toml", "requests.ndjson"} {
				if _, err := os.Stat(filepath.Join(config, name)); !os.IsNotExist(err) {
					t.Fatalf("HOME repository wrote %s: %v", name, err)
				}
			}
		})
	}
	t.Run("pi trusts only the exact subfolder", func(t *testing.T) {
		home, start := makeHomeGitStart(t)
		t.Setenv("HOME", home)
		agentDir := t.TempDir()
		t.Setenv("PI_CODING_AGENT_DIR", agentDir)
		c := &coopExecRun{binaryPath: filepath.Join(t.TempDir(), "pi")}
		applyCoopExecFolderTrustForTest(t, c, start, true)
		data, err := os.ReadFile(filepath.Join(agentDir, "trust.json"))
		if err != nil {
			t.Fatal(err)
		}
		var entries map[string]bool
		if json.Unmarshal(data, &entries) != nil || len(entries) != 1 || !entries[start] || entries[home] {
			t.Fatalf("Pi HOME repository trust = %s; want only %q", data, start)
		}
	})
}

func TestCoopFolderTrustSkipsAfterSecondWriteRace(t *testing.T) {
	main, _ := makeLinkedWorktree(t, "")
	config := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	path := filepath.Join(config, ".claude.json")
	if err := os.WriteFile(path, []byte(`{"numStartups":7}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mutate := func(state map[string]json.RawMessage) (bool, error) {
		projects := map[string]json.RawMessage{}
		if raw := state["projects"]; len(raw) > 0 {
			if err := json.Unmarshal(raw, &projects); err != nil {
				return false, err
			}
		}
		if _, present := projects[main]; present {
			return false, nil
		}
		projects[main] = json.RawMessage(`{"hasTrustDialogAccepted":true}`)
		state["projects"], _ = json.Marshal(projects)
		return true, nil
	}
	attempts := 0
	changed, writeErr := writeFolderTrustJSON(path, mutate, func() {
		attempts++
		if err := os.WriteFile(path, []byte(fmt.Sprintf(`{"numStartups":%d}`, 8+attempts)), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	if !errors.Is(writeErr, errFolderTrustConflict) || changed {
		t.Fatalf("second write race = changed %t, %v; want a conflict skip", changed, writeErr)
	}
	if attempts != 2 {
		t.Fatalf("compare attempts = %d; want 2", attempts)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if json.Unmarshal(data, &decoded) != nil || decoded["numStartups"] != float64(10) {
		t.Fatalf("competing writer was not preserved: %s", data)
	}
	projects, _ := decoded["projects"].(map[string]any)
	if _, present := projects[main]; present {
		t.Fatalf("lost race still wrote trust for %q: %s", main, data)
	}
}

func TestCoopFolderTrustCodexNativeWrite(t *testing.T) {
	main, worktree := makeLinkedWorktree(t, "")
	assertCodexFolderTrustNativeWrite(t, worktree, main)
}

func TestCoopFolderTrustCodexNativeWriteMainAndSubfolder(t *testing.T) {
	main, _ := makeLinkedWorktree(t, "")
	subfolder := filepath.Join(main, "sub")
	if err := os.Mkdir(subfolder, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		start string
	}{{"main", main}, {"subfolder", subfolder}} {
		t.Run(tc.name, func(t *testing.T) { assertCodexFolderTrustNativeWrite(t, tc.start, main) })
	}
}

func assertCodexFolderTrustNativeWrite(t *testing.T, start, main string) {
	t.Helper()
	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)
	config := filepath.Join(codexHome, "config.toml")
	if err := os.WriteFile(config, []byte("model = \"keep\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	requests := filepath.Join(codexHome, "requests.ndjson")
	bin := fakeCodexFolderTrustBinary(t, "0.175.0", main, requests)
	c := &coopExecRun{binaryPath: bin}
	applyCoopExecFolderTrustForTest(t, c, start, true)
	data, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "model = \"keep\"") || !strings.Contains(string(data), "[projects.\""+main+"\"]") || !strings.Contains(string(data), `trust_level="trusted"`) {
		t.Fatalf("Codex config = %s; want native trust for %q and existing model", data, main)
	}
	wire, err := os.ReadFile(requests)
	if err != nil {
		t.Fatal(err)
	}
	var batch struct {
		Method string `json:"method"`
		Params struct {
			Edits []struct {
				KeyPath       string `json:"keyPath"`
				Value         string `json:"value"`
				MergeStrategy string `json:"mergeStrategy"`
			} `json:"edits"`
		} `json:"params"`
	}
	for _, line := range bytes.Split(wire, []byte("\n")) {
		var request struct{ Method string }
		if json.Unmarshal(line, &request) == nil && request.Method == "config/batchWrite" {
			if err := json.Unmarshal(line, &batch); err != nil {
				t.Fatal(err)
			}
		}
	}
	if batch.Method != "config/batchWrite" || len(batch.Params.Edits) != 1 {
		t.Fatalf("Codex app-server requests = %s", wire)
	}
	edit := batch.Params.Edits[0]
	if edit.KeyPath != `projects."`+main+`".trust_level` || edit.Value != "trusted" || edit.MergeStrategy != "replace" {
		t.Fatalf("Codex batch edit = %+v; want native trust for %q", edit, main)
	}
	applyCoopExecFolderTrustForTest(t, c, start, true)
	repeatedConfig, configErr := os.ReadFile(config)
	repeatedWire, wireErr := os.ReadFile(requests)
	if configErr != nil || wireErr != nil || !bytes.Equal(repeatedConfig, data) || !bytes.Equal(repeatedWire, wire) {
		t.Fatalf("repeated Codex trust wrote again: config %v, wire %v", configErr, wireErr)
	}
}

func TestCoopFolderTrustCodexSkipsDenialAndOldVersion(t *testing.T) {
	t.Run("saved denial", func(t *testing.T) {
		main, worktree := makeLinkedWorktree(t, "")
		codexHome := t.TempDir()
		t.Setenv("CODEX_HOME", codexHome)
		config := filepath.Join(codexHome, "config.toml")
		before := "[projects.\"" + main + "\"]\ntrust_level=\"untrusted\"\n"
		if err := os.WriteFile(config, []byte(before), 0o600); err != nil {
			t.Fatal(err)
		}
		requests := filepath.Join(codexHome, "requests.ndjson")
		c := &coopExecRun{binaryPath: fakeCodexFolderTrustBinary(t, "0.175.0", main, requests)}
		applyCoopExecFolderTrustForTest(t, c, worktree, true)
		data, err := os.ReadFile(config)
		if err != nil || string(data) != before {
			t.Fatalf("Codex denial changed: %s, %v", data, err)
		}
		if _, err := os.Stat(requests); !os.IsNotExist(err) {
			t.Fatalf("app-server ran for saved denial: %v", err)
		}
	})
	t.Run("denial during version check", func(t *testing.T) {
		main, worktree := makeLinkedWorktree(t, "")
		codexHome := t.TempDir()
		t.Setenv("CODEX_HOME", codexHome)
		config := filepath.Join(codexHome, "config.toml")
		if err := os.WriteFile(config, []byte("model = \"keep\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		requests := filepath.Join(codexHome, "requests.ndjson")
		c := &coopExecRun{binaryPath: fakeCodexFolderTrustBinary(t, "0.175.0", main, requests)}
		t.Setenv("AMQ_TEST_CODEX_DENIAL_ON_VERSION", "1")
		applyCoopExecFolderTrustForTest(t, c, worktree, true)
		data, err := os.ReadFile(config)
		if err != nil || !strings.Contains(string(data), `trust_level="untrusted"`) || strings.Contains(string(data), `trust_level="trusted"`) {
			t.Fatalf("Codex overwrote a denial that arrived during version check: %s, %v", data, err)
		}
		if _, err := os.Stat(requests); !os.IsNotExist(err) {
			t.Fatalf("app-server ran after the write-time denial check: %v", err)
		}
	})
	t.Run("missing read-back", func(t *testing.T) {
		_, worktree := makeLinkedWorktree(t, "")
		codexHome := t.TempDir()
		t.Setenv("CODEX_HOME", codexHome)
		config := filepath.Join(codexHome, "config.toml")
		before := []byte("model = \"keep\"\n")
		if err := os.WriteFile(config, before, 0o600); err != nil {
			t.Fatal(err)
		}
		requests := filepath.Join(codexHome, "requests.ndjson")
		c := &coopExecRun{binaryPath: fakeCodexFolderTrustBinary(t, "0.175.0", "", requests)}
		applyCoopExecFolderTrustForTest(t, c, worktree, true)
		data, err := os.ReadFile(config)
		if err != nil || !bytes.Equal(data, before) {
			t.Fatalf("Codex config changed without a retained decision: %s, %v", data, err)
		}
		if _, err := os.Stat(requests); err != nil {
			t.Fatalf("fake native write did not run: %v", err)
		}
	})
	t.Run("old version", func(t *testing.T) {
		main, worktree := makeLinkedWorktree(t, "")
		codexHome := t.TempDir()
		t.Setenv("CODEX_HOME", codexHome)
		requests := filepath.Join(codexHome, "requests.ndjson")
		c := &coopExecRun{binaryPath: fakeCodexFolderTrustBinary(t, "0.134.0", main, requests)}
		applyCoopExecFolderTrustForTest(t, c, worktree, true)
		if _, err := os.Stat(requests); !os.IsNotExist(err) {
			t.Fatalf("app-server ran for old Codex: %v", err)
		}
	})
}

func TestCoopFolderTrustCodexFailureReadBack(t *testing.T) {
	main, worktree := makeLinkedWorktree(t, "")
	t.Run("committed write after a failure", func(t *testing.T) {
		// Review finding: a failed wait can follow a committed native write.
		codexHome := t.TempDir()
		config := filepath.Join(codexHome, "config.toml")
		content := "[projects.\"" + main + "\"]\ntrust_level=\"trusted\"\n"
		if err := os.WriteFile(config, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		var runErr error
		stderr := captureWakeStderr(t, func() {
			runErr = finishCodexFolderTrust(worktree, main, codexHome, errors.New("timeout"))
		})
		if runErr != nil || strings.Contains(stderr, "skipped") || !strings.Contains(stderr, "folder trust: codex") {
			t.Fatalf("committed failure result = %v, stderr %q", runErr, stderr)
		}
	})
	t.Run("uncommitted failure", func(t *testing.T) {
		codexHome := t.TempDir()
		var runErr error
		stderr := captureWakeStderr(t, func() {
			runErr = finishCodexFolderTrust(worktree, main, codexHome, errors.New("timeout"))
		})
		if runErr != nil || !strings.Contains(stderr, "skipped") {
			t.Fatalf("uncommitted failure result = %v, stderr %q", runErr, stderr)
		}
	})
	t.Run("shutdown uncertainty stops launch", func(t *testing.T) {
		codexHome := t.TempDir()
		shutdown := codexFolderTrustCommandError(fmt.Errorf("run: %w", command.ErrDescendantsNotKilled))
		var classified *codexFolderTrustShutdownError
		if !errors.As(shutdown, &classified) {
			t.Fatalf("command sentinel was not classified as shutdown uncertainty: %v", shutdown)
		}
		var runErr error
		stderr := captureWakeStderr(t, func() {
			runErr = finishCodexFolderTrust(worktree, main, codexHome, shutdown)
		})
		if !errors.Is(runErr, shutdown) || strings.Contains(stderr, "skipped") {
			t.Fatalf("shutdown uncertainty result = %v, stderr %q", runErr, stderr)
		}
	})
}

func fakeCodexFolderTrustBinary(t *testing.T, version, trustRoot, requests string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "codex")
	write := ""
	if trustRoot != "" {
		write = `printf '[projects.\"` + trustRoot + `\"]\ntrust_level=\"trusted\"\n' >> "$CODEX_HOME/config.toml"`
	}
	script := `#!/bin/sh
if [ "$1" = "--version" ]; then
  if [ -n "$AMQ_TEST_CODEX_DENIAL_ON_VERSION" ]; then
    printf '[projects.\"` + trustRoot + `\"]\ntrust_level=\"untrusted\"\n' >> "$CODEX_HOME/config.toml"
  fi
  echo "codex-cli ` + version + `"
  exit 0
fi
while IFS= read -r line; do
  printf '%s\n' "$line" >> "` + requests + `"
  case "$line" in
    *'"id":2'*)
      ` + write + `
      printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{}}'
      printf '%s\n' '{"jsonrpc":"2.0","id":2,"result":{}}'
      ;;
  esac
done
/bin/sleep 30
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestCoopFolderTrustPreservesPiDenial(t *testing.T) {
	_, worktree := makeLinkedWorktree(t, "")
	agentDir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", agentDir)
	path := filepath.Join(agentDir, "trust.json")
	if err := os.WriteFile(path, []byte(`{"`+worktree+`":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &coopExecRun{binaryPath: filepath.Join(t.TempDir(), "pi")}
	applyCoopExecFolderTrustForTest(t, c, worktree, true)
	data, err := os.ReadFile(path)
	if err != nil || string(data) != `{"`+worktree+`":false}` {
		t.Fatalf("Pi denial changed: %s, %v", data, err)
	}
}

func TestCoopFolderTrustPiDenialAtWriteTime(t *testing.T) {
	// Review finding: a denial can arrive after the first saved-decision read.
	start := filepath.Join(t.TempDir(), "repo")
	path := filepath.Join(t.TempDir(), "trust.json")
	before := []byte(`{"` + start + `":false}`)
	if err := os.WriteFile(path, before, 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err := writeFolderTrustJSON(path, piFolderTrustMutation(start), nil)
	if err == nil || changed {
		t.Fatalf("write-time Pi denial = changed %t, %v; want a refused write", changed, err)
	}
	data, readErr := os.ReadFile(path)
	if readErr != nil || !bytes.Equal(data, before) {
		t.Fatalf("Pi denial changed during write: %s, %v", data, readErr)
	}
}

func TestCoopFolderTrustPiParentDenialAtWriteTime(t *testing.T) {
	// Review finding: a nearest ancestor denial can arrive after the first saved-decision read.
	parent := t.TempDir()
	start := filepath.Join(parent, "child")
	path := filepath.Join(t.TempDir(), "trust.json")
	before := []byte(`{"` + parent + `":false}`)
	if err := os.WriteFile(path, before, 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err := writeFolderTrustJSON(path, piFolderTrustMutation(start), nil)
	if err == nil || changed || !strings.Contains(err.Error(), "saved denial") {
		t.Fatalf("write-time Pi parent denial = changed %t, %v; want a saved-denial refusal", changed, err)
	}
	data, readErr := os.ReadFile(path)
	if readErr != nil || !bytes.Equal(data, before) {
		t.Fatalf("Pi parent denial changed during write: %s, %v", data, readErr)
	}
}

func TestCoopFolderTrustPreservesConcurrentWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".claude.json")
	before := []byte(`{"numStartups":7,"projects":{}}`)
	if err := os.WriteFile(path, before, 0o600); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(t.TempDir(), "repo")
	mutate := func(state map[string]json.RawMessage) (bool, error) {
		var projects map[string]json.RawMessage
		if err := json.Unmarshal(state["projects"], &projects); err != nil {
			return false, err
		}
		if _, ok := projects[key]; ok {
			return false, nil
		}
		projects[key] = json.RawMessage(`{"hasTrustDialogAccepted":true}`)
		state["projects"], _ = json.Marshal(projects)
		return true, nil
	}
	races := 0
	changed, err := writeFolderTrustJSON(path, mutate, func() {
		races++
		if races == 1 {
			if err := os.WriteFile(path, []byte(`{"numStartups":9,"projects":{}}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	})
	if err != nil || !changed {
		t.Fatalf("trust write after one race = %t, %v", changed, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var state struct {
		NumStartups int                        `json:"numStartups"`
		Projects    map[string]json.RawMessage `json:"projects"`
	}
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	if state.NumStartups != 9 || state.Projects[key] == nil {
		t.Fatalf("concurrent writer change or trust key was lost: %s", data)
	}
}

func makeHomeGitStart(t *testing.T) (string, string) {
	t.Helper()
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	start := filepath.Join(home, "sub")
	if err := os.Mkdir(start, 0o700); err != nil {
		t.Fatal(err)
	}
	return home, start
}

func applyCoopExecFolderTrustForTest(t *testing.T, c *coopExecRun, wd string, interactive bool) {
	t.Helper()
	if err := applyCoopExecFolderTrust(c, wd, interactive); err != nil {
		t.Fatalf("folder trust launch: %v", err)
	}
}

func TestCoopFolderTrustSkipsClaudeSymlink(t *testing.T) {
	main, _ := makeLinkedWorktree(t, "")
	config := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	target := filepath.Join(t.TempDir(), "claude-state.json")
	before := []byte(`{"projects":{}}`)
	if err := os.WriteFile(target, before, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(config, ".claude.json")); err != nil {
		t.Fatal(err)
	}
	c := &coopExecRun{binaryPath: filepath.Join(t.TempDir(), "claude")}
	applyCoopExecFolderTrustForTest(t, c, main, true)
	data, err := os.ReadFile(target)
	if err != nil || string(data) != string(before) {
		t.Fatalf("symlink target changed: %s, %v", data, err)
	}
}
