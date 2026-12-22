package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func teamRootsFixture(t *testing.T) (home, repo string) {
	t.Helper()
	clearTeamOwnerEnvironment(t)
	home = t.TempDir()
	t.Setenv("HOME", home)
	repo = t.TempDir()
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	return home, repo
}

func validTeamRootsArgs(repo string) []string {
	return []string{"team", "roots", "add", repo,
		"--name", "demo", "--harness", "claude", "--launcher", "tmux",
		"--model", "sonnet=claude-sonnet-4-5", "--default-coder", "sonnet"}
}

func runTeamRootsCommand(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out bytes.Buffer
	stderr = captureTestStderr(t, func() { code = runWithIO(args, nil, &out) })
	return code, out.String(), stderr
}

// User report: running from HOME read the user file again as a project file and warned about team.roots.
func TestLoadConfigReadsUserFileOnceForSameProjectFile(t *testing.T) {
	home, repo := teamRootsFixture(t)
	if code, _, stderr := runTeamRootsCommand(t, validTeamRootsArgs(repo)...); code != 0 || stderr != "" {
		t.Fatalf("roots add exit=%d stderr=%q", code, stderr)
	}
	userPath := filepath.Join(home, ".amq", board.ConfigFile)
	symlinkPath := filepath.Join(home, "project-board.json")
	for _, test := range []struct {
		name        string
		projectPath string
	}{{name: "HOME project", projectPath: userPath}, {name: "symlinked project", projectPath: symlinkPath}} {
		t.Run(test.name, func(t *testing.T) {
			if test.name == "symlinked project" {
				if err := os.Symlink(userPath, symlinkPath); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
			}
			cfg, warnings := board.LoadConfig(userPath, test.projectPath)
			if len(warnings) != 0 {
				t.Fatalf("same file warnings = %v", warnings)
			}
			if len(cfg.Board.TeamRoots) != 1 || cfg.Board.TeamRoots[0].Name != "demo" {
				t.Fatalf("same file team roots = %+v", cfg.Board.TeamRoots)
			}
		})
	}
}

func TestTeamRootsAddCreatesLegacyRoot(t *testing.T) {
	home, repo := teamRootsFixture(t)
	code, stdout, stderr := runTeamRootsCommand(t, validTeamRootsArgs(repo)...)
	if code != 0 || stderr != "" {
		t.Fatalf("roots add exit=%d stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "Lead model: claude-opus-5-5") {
		t.Fatalf("roots add output = %q", stdout)
	}
	path := filepath.Join(home, ".amq", board.ConfigFile)
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("config mode = %v, %v", info.Mode(), err)
	}
	cfg, warnings := board.LoadConfig(path, "")
	if len(warnings) != 0 || len(cfg.Board.TeamRoots) != 1 {
		t.Fatalf("config warnings=%v roots=%+v", warnings, cfg.Board.TeamRoots)
	}
	root := cfg.Board.TeamRoots[0]
	if root.Name != "demo" || root.ProjectRoot != repo || root.Harness != "claude" ||
		root.Models["sonnet"] != "claude-sonnet-4-5" || len(root.DefaultCoders) != 1 ||
		strings.Join(root.LauncherPreference, ",") != "tmux,commands" {
		t.Fatalf("stored root = %+v", root)
	}
}

// Review finding: every amq-board call repeated the retired-page migration warning.
func TestTeamRootsAddMigratesRetiredPagesOnce(t *testing.T) {
	home, repo := teamRootsFixture(t)
	dir := filepath.Join(home, ".amq")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, board.ConfigFile)
	body := `{"pages":["home","decisions","inbox"],"landing_view":"home","future": { "text" : "<a&b>" }}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := runTeamRootsCommand(t, validTeamRootsArgs(repo)...)
	if code != 0 || stderr != "" {
		t.Fatalf("roots add exit=%d stderr=%q", code, stderr)
	}
	notice := "Updated retired page IDs in " + path + "."
	if strings.Count(stdout, notice) != 1 {
		t.Fatalf("roots add output = %q, want one %q", stdout, notice)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	if string(document["future"]) != `{ "text" : "<a&b>" }` {
		t.Fatalf("unknown field changed: %s", document["future"])
	}
	var pages []string
	if err := json.Unmarshal(document["pages"], &pages); err != nil {
		t.Fatal(err)
	}
	if strings.Join(pages, ",") != "inbox" || string(document["landing_view"]) != `"inbox"` {
		t.Fatalf("migrated page config = %s", data)
	}
	cfg, warnings := board.LoadConfig(path, "")
	if len(warnings) != 0 || len(cfg.Board.TeamRoots) != 1 {
		t.Fatalf("current reader: warnings=%v roots=%+v", warnings, cfg.Board.TeamRoots)
	}

	second := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", second).CombinedOutput(); err != nil {
		t.Fatalf("second git init: %v: %s", err, out)
	}
	args := replaceTeamRootFlag(validTeamRootsArgs(second), "--name", "other")
	code, stdout, stderr = runTeamRootsCommand(t, args...)
	if code != 0 || strings.Contains(stdout+stderr, "retired page IDs") {
		t.Fatalf("current config migration repeated: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	t.Run("unlisted migrated landing keeps its refusal", func(t *testing.T) {
		home, repo := teamRootsFixture(t)
		dir := filepath.Join(home, ".amq")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, board.ConfigFile)
		body := `{"pages":["orders"],"landing_view":"home"}`
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if code, _, stderr := runTeamRootsCommand(t, validTeamRootsArgs(repo)...); code != 0 || stderr != "" {
			t.Fatalf("roots add exit=%d stderr=%q", code, stderr)
		}
		_, warnings := board.LoadConfig(path, "")
		if len(warnings) != 1 || !strings.Contains(warnings[0], `"landing_view"`) {
			t.Fatalf("warnings = %v, want only the landing_view refusal", warnings)
		}
	})
}

func TestTeamRootsAddKeepsOtherRootBytes(t *testing.T) {
	home, repo := teamRootsFixture(t)
	dir := filepath.Join(home, ".amq")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, board.ConfigFile)
	other := `{ "name" : "old", "project_root" : "/missing", "harness" : "claude", "models" : {}, "launcher_preference" : ["tmux"] }`
	body := `{"providers":[{"name":"keep","exec":"/bin/keep"}],"team":{"roots":[` + other + `],"future":{"keep":true}}}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := runTeamRootsCommand(t, validTeamRootsArgs(repo)...)
	if code != 0 {
		t.Fatalf("roots add exit=%d stderr=%q", code, stderr)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	var team map[string]json.RawMessage
	if err := json.Unmarshal(document["team"], &team); err != nil {
		t.Fatal(err)
	}
	var roots []json.RawMessage
	if err := json.Unmarshal(team["roots"], &roots); err != nil {
		t.Fatal(err)
	}
	if len(roots) != 2 || string(roots[0]) != other {
		t.Fatalf("other root bytes changed: %s", roots[0])
	}
	var providers []map[string]any
	if err := json.Unmarshal(document["providers"], &providers); err != nil {
		t.Fatal(err)
	}
	if len(providers) != 1 || providers[0]["exec"] != "/bin/keep" || !bytes.Contains(team["future"], []byte(`"keep":true`)) {
		t.Fatalf("other keys changed: %s", data)
	}
}

func TestTeamRootsAddRefusesAgentBeforeConfigRead(t *testing.T) {
	home, repo := teamRootsFixture(t)
	t.Setenv("AM_ME", "coder")
	code, _, _ := runTeamRootsCommand(t, validTeamRootsArgs(repo)...)
	if code != 5 {
		t.Fatalf("agent roots add exit=%d, want 5", code)
	}
	if _, err := os.Stat(filepath.Join(home, ".amq", board.ConfigFile)); !os.IsNotExist(err) {
		t.Fatalf("agent call created config: %v", err)
	}
}

func TestTeamRootsAddRefusesInvalidInputWithoutWrites(t *testing.T) {
	for _, test := range []struct {
		name string
		edit func([]string) []string
	}{
		{name: "harness required", edit: func(args []string) []string { return removeTeamRootFlag(args, "--harness") }},
		{name: "agy not in legacy slice", edit: func(args []string) []string { return replaceTeamRootFlag(args, "--harness", "agy") }},
		{name: "models required", edit: func(args []string) []string { return removeTeamRootFlag(args, "--model") }},
		{name: "unknown default model", edit: func(args []string) []string { return replaceTeamRootFlag(args, "--default-coder", "other") }},
		{name: "managed launcher required", edit: func(args []string) []string { return replaceTeamRootFlag(args, "--launcher", "commands") }},
	} {
		t.Run(test.name, func(t *testing.T) {
			home, repo := teamRootsFixture(t)
			code, _, _ := runTeamRootsCommand(t, test.edit(validTeamRootsArgs(repo))...)
			if code == 0 {
				t.Fatal("invalid roots add succeeded")
			}
			if _, err := os.Stat(filepath.Join(home, ".amq", board.ConfigFile)); !os.IsNotExist(err) {
				t.Fatalf("refusal created config: %v", err)
			}
		})
	}
}

func removeTeamRootFlag(args []string, name string) []string {
	out := []string{}
	for i := 0; i < len(args); i++ {
		if args[i] == name {
			i++
			continue
		}
		out = append(out, args[i])
	}
	return out
}

func replaceTeamRootFlag(args []string, name, value string) []string {
	out := append([]string(nil), args...)
	for i := range out {
		if out[i] == name {
			out[i+1] = value
		}
	}
	return out
}

func TestTeamRootsAddRefusesWrongTypesDuplicateKeysAndDuplicates(t *testing.T) {
	for _, test := range []struct {
		name string
		body string
	}{
		{name: "invalid JSON", body: `{"team":`},
		{name: "existing empty file", body: ""},
		{name: "existing whitespace-only file", body: " \n"},
		{name: "duplicate JSON key", body: `{"team":{"roots":[],"roots":[]}}`},
		{name: "wrong team type", body: `{"team":[]}`},
		{name: "wrong roots type", body: `{"team":{"roots":{}}}`},
		{name: "case-variant roots key", body: `{"team":{"Roots":[]}}`},
		{name: "case-variant team key", body: `{"Team":{"roots":[]}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			home, repo := teamRootsFixture(t)
			dir := filepath.Join(home, ".amq")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, board.ConfigFile)
			if err := os.WriteFile(path, []byte(test.body), 0o600); err != nil {
				t.Fatal(err)
			}
			code, _, _ := runTeamRootsCommand(t, validTeamRootsArgs(repo)...)
			if code == 0 {
				t.Fatal("invalid config was replaced")
			}
			data, err := os.ReadFile(path)
			if err != nil || string(data) != test.body {
				t.Fatalf("config changed: %q, %v", data, err)
			}
		})
	}

	t.Run("duplicate name", func(t *testing.T) {
		home, repo := teamRootsFixture(t)
		args := validTeamRootsArgs(repo)
		if code, _, stderr := runTeamRootsCommand(t, args...); code != 0 {
			t.Fatalf("first add: %d %s", code, stderr)
		}
		second := t.TempDir()
		if out, err := exec.Command("git", "init", "-q", second).CombinedOutput(); err != nil {
			t.Fatalf("second git init: %v: %s", err, out)
		}
		if code, _, _ := runTeamRootsCommand(t, validTeamRootsArgs(second)...); code == 0 {
			t.Fatal("duplicate name on another root accepted")
		}
		data, err := os.ReadFile(filepath.Join(home, ".amq", board.ConfigFile))
		if err != nil || bytes.Count(data, []byte(`"name":"demo"`)) != 1 {
			t.Fatalf("duplicate-name write changed config: %s, %v", data, err)
		}
	})

	t.Run("duplicate root", func(t *testing.T) {
		home, repo := teamRootsFixture(t)
		if code, _, stderr := runTeamRootsCommand(t, validTeamRootsArgs(repo)...); code != 0 {
			t.Fatalf("first add: %d %s", code, stderr)
		}
		args := replaceTeamRootFlag(validTeamRootsArgs(repo), "--name", "other")
		if code, _, _ := runTeamRootsCommand(t, args...); code == 0 {
			t.Fatal("duplicate root under another name accepted")
		}
		data, err := os.ReadFile(filepath.Join(home, ".amq", board.ConfigFile))
		if err != nil || bytes.Count(data, []byte(`"project_root"`)) != 1 {
			t.Fatalf("duplicate-root write changed config: %s, %v", data, err)
		}
	})
}

func TestTeamRootsAddRefusesBlankAndPaddedPathsWithoutWrites(t *testing.T) {
	home, repo := teamRootsFixture(t)
	dir := filepath.Join(home, ".amq")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, board.ConfigFile)
	original := []byte(`{"team":{"roots":[]}}`)
	for _, candidate := range []string{"", " ", repo + " ", " " + repo} {
		if err := os.WriteFile(path, original, 0o600); err != nil {
			t.Fatal(err)
		}
		args := validTeamRootsArgs(repo)
		args[3] = candidate
		code, _, stderr := runTeamRootsCommand(t, args...)
		if code == 0 {
			t.Errorf("path %q was accepted", candidate)
		}
		if !strings.Contains(stderr, "blank or padded") {
			t.Errorf("path %q refusal has the wrong reason: %q", candidate, stderr)
		}
		data, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(data, original) {
			t.Fatalf("path %q changed config: %q, %v", candidate, data, err)
		}
	}
}

func TestTeamRootsAddAcceptsExplicitCurrentDirectory(t *testing.T) {
	_, repo := teamRootsFixture(t)
	previous, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(repo); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(previous) })
	if code, _, stderr := runTeamRootsCommand(t, validTeamRootsArgs(".")...); code != 0 {
		t.Fatalf("explicit current directory refused: %d %s", code, stderr)
	}
}

func TestTeamRootsAddRefusesCaseVariantDuplicateRoot(t *testing.T) {
	home, repo := teamRootsFixture(t)
	dir := filepath.Join(home, ".amq")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, board.ConfigFile)
	body := `{"team":{"roots":[{"name":"old","Project_Root":` + strconv.Quote(repo) + `,"harness":"claude","models":{"opus":"claude-opus-5-5"},"launcher_preference":["tmux","commands"]}]}}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	args := replaceTeamRootFlag(validTeamRootsArgs(repo), "--name", "new")
	code, _, _ := runTeamRootsCommand(t, args...)
	if code == 0 {
		t.Fatal("case-variant duplicate root accepted")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != body {
		t.Fatalf("duplicate refusal changed config: %s, %v", data, err)
	}
}

func TestTeamRootsAddRefusesSymlinkAndSubdirectory(t *testing.T) {
	home, repo := teamRootsFixture(t)
	dir := filepath.Join(home, ".amq")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(home, "target.json")
	if err := os.WriteFile(target, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, board.ConfigFile)
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := runTeamRootsCommand(t, validTeamRootsArgs(repo)...)
	if code == 0 || !strings.Contains(stderr, "edit its target file by hand") {
		t.Fatalf("symlink refusal exit=%d stderr=%q", code, stderr)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	subdir := filepath.Join(repo, "sub")
	if err := os.Mkdir(subdir, 0o700); err != nil {
		t.Fatal(err)
	}
	code, _, _ = runTeamRootsCommand(t, validTeamRootsArgs(subdir)...)
	if code == 0 {
		t.Fatal("subdirectory accepted as a repository root")
	}
}

func TestWriteTeamRootsConfigCASRefusesEditorChange(t *testing.T) {
	path := filepath.Join(t.TempDir(), board.ConfigFile)
	original := []byte(`{"team":{"roots":[]}}`)
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	editor := []byte(`{"team":{"roots":[]},"editor":true}`)
	err := writeTeamRootsConfig(path, original, []byte(`{"team":{"roots":[1]}}`), 0o600, func(string) error {
		return os.WriteFile(path, editor, 0o600)
	})
	if err == nil || !strings.Contains(err.Error(), "changed while preparing") {
		t.Fatalf("CAS error = %v", err)
	}
	data, readErr := os.ReadFile(path)
	if readErr != nil || !bytes.Equal(data, editor) {
		t.Fatalf("CAS overwrote editor: %s, %v", data, readErr)
	}
}

func TestTeamRootsAddRequiresRealDirectory(t *testing.T) {
	_, repo := teamRootsFixture(t)
	missing := filepath.Join(repo, "missing")
	code, _, stderr := runTeamRootsCommand(t, validTeamRootsArgs(missing)...)
	if code == 0 {
		t.Fatal("missing project root accepted")
	}
	if strings.Contains(stderr, "--project-root") || !strings.Contains(stderr, "repository path") {
		t.Fatalf("path error names another command's flag: %q", stderr)
	}
}

func TestTeamRootsAddHelpPrintsUsageOnce(t *testing.T) {
	clearTeamOwnerEnvironment(t)
	code, _, stderr := runTeamRootsCommand(t, "team", "roots", "add", "--help")
	if code != 0 || strings.Count(stderr, "Usage: amq-board team roots add") != 1 {
		t.Fatalf("help exit=%d stderr=%q", code, stderr)
	}
}

func TestTeamRootsAddPrintsCodexLeadModel(t *testing.T) {
	_, repo := teamRootsFixture(t)
	args := replaceTeamRootFlag(validTeamRootsArgs(repo), "--harness", "codex")
	args = append(args, "--model", "zeta=model-z", "--model", "alpha=model-a")
	code, stdout, stderr := runTeamRootsCommand(t, args...)
	if code != 0 || stderr != "" {
		t.Fatalf("codex roots add exit=%d stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "Lead model: model-a") {
		t.Fatalf("codex lead output = %q", stdout)
	}
}

func TestTeamRootsAddRefusesControlCharacterInRepoPath(t *testing.T) {
	_, repo := teamRootsFixture(t)
	args := validTeamRootsArgs(repo)
	args[3] += "\n"
	code, _, stderr := runTeamRootsCommand(t, args...)
	if code == 0 || !strings.Contains(stderr, "control character") {
		t.Fatalf("control-character path exit=%d stderr=%q", code, stderr)
	}
}
