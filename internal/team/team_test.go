package team

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

func TestCreateAndListTeamUsesRealLaunch(t *testing.T) {
	ctx := context.Background()
	root, repo, deps := launchFixture(t, "main", true)
	result, err := Create(ctx, deps, Spec{Root: root, Repo: repo, Name: "alpha", Coders: []CoderSpec{{Program: "pi", Model: "provider/model:high"}, {Program: "pi", Model: "other/model"}}})
	if err != nil {
		t.Fatal(err)
	}
	if result.Record.State != "open" || result.Record.Session != "alpha" || len(result.Commands) != 3 {
		t.Fatalf("result = %#v", result)
	}
	for i, coder := range result.Record.Coders {
		if info, err := os.Stat(filepath.Join(coder.Worktree, ".git")); err != nil || !info.Mode().IsRegular() {
			t.Fatalf("worktree %s: %v", coder.Worktree, err)
		}
		if !containsArg(result.Commands[i+1].Argv, coder.Model) {
			t.Fatalf("command %d has no model: %q", i+1, result.Commands[i+1].Argv)
		}
	}
	if result.Record.Lead.Worktree != result.Record.Repo {
		t.Fatalf("first lead = %s", result.Record.Lead.Worktree)
	}
	if _, err := os.Stat(filepath.Join(root, "alpha", "meta", "config.json")); err != nil {
		t.Fatalf("launch did not create session: %v", err)
	}
	exclude, err := os.ReadFile(filepath.Join(result.Record.Repo, ".git", "info", "exclude"))
	if err != nil || strings.Count(string(exclude), "/.worktrees/") != 1 {
		t.Fatalf("exclude = %q, %v", exclude, err)
	}

	second, err := Create(ctx, deps, Spec{Root: root, Repo: repo, Name: "beta"})
	if err != nil {
		t.Fatal(err)
	}
	if second.Record.Lead.Worktree != filepath.Join(second.Record.Repo, ".worktrees", "beta-lead") {
		t.Fatalf("second lead = %s", second.Record.Lead.Worktree)
	}
	data, err := json.Marshal(second.Record)
	if err != nil || !strings.Contains(string(data), `"coders":[]`) {
		t.Fatalf("empty coders JSON = %s, %v", data, err)
	}
	listing, err := ReadAll(root)
	if err != nil || len(listing.Teams) != 2 || listing.Teams[0].Name != "alpha" || listing.Teams[1].Name != "beta" || len(listing.Skipped) != 0 {
		t.Fatalf("listing = %#v, %v", listing, err)
	}
}

func TestCreateRefusesInvalidNameAndRootsBeforeMutation(t *testing.T) {
	root, repo, deps := launchFixture(t, "main", true)
	for _, tc := range []struct{ name, root, want string }{
		{strings.Repeat("a", 41), root, "exceeds"},
		{"agents", root, "already exists"},
		{"alpha", filepath.Join(root, "existing"), "session root"},
	} {
		rootPath := tc.root
		if strings.HasSuffix(tc.want, "session root") {
			if err := os.Mkdir(rootPath, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		_, err := Create(context.Background(), deps, Spec{Root: rootPath, Repo: repo, Name: tc.name})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Create(%s) error = %v, want %s", tc.name, err, tc.want)
		}
		if _, statErr := os.Stat(filepath.Join(root, "extensions", "amq-team", "teams", tc.name+".json")); !os.IsNotExist(statErr) {
			t.Errorf("Create(%s) wrote a record", tc.name)
		}
	}
	unknown := initializedRootNamed(t, "mail", "main")
	_, err := Create(context.Background(), deps, Spec{Root: unknown, Repo: repo, Name: "alpha"})
	if err == nil || !strings.Contains(err.Error(), "unknown AMQ base root") {
		t.Fatalf("unknown root error = %v", err)
	}
}

func TestCreateRollsBackOnlyArtifactsFromThisCall(t *testing.T) {
	t.Run("preexisting worktree", func(t *testing.T) {
		root, repo, deps := launchFixture(t, "main", true)
		path := filepath.Join(repo, ".worktrees", "alpha-1")
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		_, err := Create(context.Background(), deps, Spec{Root: root, Repo: repo, Name: "alpha", Coders: []CoderSpec{{Program: "pi", Model: "provider/model"}}})
		if err == nil {
			t.Fatal("expected pre-existing worktree refusal")
		}
		if info, statErr := os.Stat(path); statErr != nil || !info.IsDir() {
			t.Fatalf("foreign worktree removed: %v", statErr)
		}
		assertNoRecordOrSession(t, root, "alpha")
	})
	t.Run("preexisting session directory", func(t *testing.T) {
		root, repo, deps := launchFixture(t, "main", true)
		if err := os.Mkdir(filepath.Join(root, "alpha"), 0o700); err != nil {
			t.Fatal(err)
		}
		_, err := Create(context.Background(), deps, Spec{Root: root, Repo: repo, Name: "alpha", Coders: []CoderSpec{{Program: "pi", Model: "provider/model"}}})
		if err == nil || !strings.Contains(err.Error(), "already exists") {
			t.Fatalf("error = %v", err)
		}
		if info, statErr := os.Stat(filepath.Join(root, "alpha")); statErr != nil || !info.IsDir() {
			t.Fatalf("foreign session removed: %v", statErr)
		}
		if _, statErr := os.Stat(filepath.Join(repo, ".worktrees", "alpha-1")); !os.IsNotExist(statErr) {
			t.Fatal("worktree created")
		}
	})
	t.Run("launch refusal and retry", func(t *testing.T) {
		root, repo, deps := launchFixture(t, "main", false)
		_, err := Create(context.Background(), deps, Spec{Root: root, Repo: repo, Name: "alpha", Coders: []CoderSpec{{Program: "pi", Model: "provider/model"}}})
		if err == nil || !strings.Contains(err.Error(), "launch_action_required") {
			t.Fatalf("launch error = %v", err)
		}
		assertTeamAbsent(t, root, repo, "alpha")
		fixed := filepath.Join(filepath.Dir(root), "fixed")
		if err := os.Mkdir(fixed, 0o700); err != nil {
			t.Fatal(err)
		}
		writeProvider(t, fixed, "claude", true)
		writeProvider(t, fixed, "pi", true)
		t.Setenv("PATH", fixed+":"+os.Getenv("PATH"))
		result, retryErr := Create(context.Background(), deps, Spec{Root: root, Repo: repo, Name: "alpha", Coders: []CoderSpec{{Program: "pi", Model: "provider/model"}}})
		if retryErr != nil {
			t.Fatalf("retry after rollback: %v", retryErr)
		}
		if len(result.Commands) != 2 {
			t.Fatalf("retry commands = %d", len(result.Commands))
		}
	})
}

func TestListSkipsOtherBadRecordsAndNewChecksOnlyNameClash(t *testing.T) {
	root, repo, deps := launchFixture(t, "main", true)
	if _, err := Create(context.Background(), deps, Spec{Root: root, Repo: repo, Name: "alpha"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "extensions", "amq-team", "teams", "alpha.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	record["future_field"] = true
	data, _ = json.Marshal(record)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "bad.json"), []byte(`{"schema":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	listing, err := ReadAll(root)
	if err != nil || len(listing.Teams) != 1 || len(listing.Skipped) != 1 || listing.Skipped[0].Name != "bad.json" {
		t.Fatalf("listing = %#v, %v", listing, err)
	}
	if _, err := Create(context.Background(), deps, Spec{Root: root, Repo: repo, Name: "beta"}); err != nil {
		t.Fatalf("other bad record blocked new: %v", err)
	}
	_, err = Create(context.Background(), deps, Spec{Root: root, Repo: repo, Name: "bad"})
	if err == nil || !strings.Contains(err.Error(), "bad.json is unreadable") {
		t.Fatalf("name clash error = %v", err)
	}
}

func TestCreateFallsBackToCurrentBranch(t *testing.T) {
	root, repo, deps := launchFixture(t, "trunk", true)
	result, err := Create(context.Background(), deps, Spec{Root: root, Repo: repo, Name: "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Record.State != "open" {
		t.Fatalf("record = %#v", result.Record)
	}
}

func TestLaunchApplyErrorIncludesFailureDetails(t *testing.T) {
	err := launchApplyError(launchapi.ApplyResultV1{Outcome: "action_required", ReasonCode: "no_commands", FailureDetail: "probe failed",
		Observations: []launchapi.ParticipantObservationV1{{Handle: "alpha-1", ReasonCode: "identity_flags_unsupported"}}})
	for _, want := range []string{"no_commands", "probe failed", "alpha-1:identity_flags_unsupported"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want %s", err, want)
		}
	}
}

func launchFixture(t *testing.T, branch string, identityFlags bool) (string, string, Dependencies) {
	t.Helper()
	root := initializedRootNamed(t, ".agent-mail", branch)
	repo := filepath.Join(filepath.Dir(root), "repo")
	providerDir := filepath.Dir(root)
	writeProvider(t, providerDir, "claude", identityFlags)
	writeProvider(t, providerDir, "pi", identityFlags)
	t.Setenv("PATH", providerDir+":"+os.Getenv("PATH"))
	t.Setenv("HOME", filepath.Join(providerDir, "home"))
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(providerDir, "state"))
	if err := os.Mkdir(os.Getenv("HOME"), 0o700); err != nil {
		t.Fatal(err)
	}
	return root, repo, Dependencies{Git: runGit, AMQPath: testExecutablePath(t)}
}

func initializedRoot(t *testing.T) string { return initializedRootNamed(t, ".agent-mail", "main") }

func initializedRootNamed(t *testing.T, base, branch string) string {
	t.Helper()
	parent := t.TempDir()
	root := filepath.Join(parent, base)
	repo := filepath.Join(parent, "repo")
	for _, args := range [][]string{{"init", "-q", "-b", branch, repo}, {"-C", repo, "config", "user.name", "Test"}, {"-C", repo, "config", "user.email", "test@example.com"}} {
		if output, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, output)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "file.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"-C", repo, "add", "file.txt"}, {"-C", repo, "commit", "-qm", "base"}} {
		if output, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, output)
		}
	}
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteConfig(filepath.Join(root, "meta", "config.json"), config.Config{Version: 1}, false); err != nil {
		t.Fatal(err)
	}
	return root
}

func writeProvider(t *testing.T, dir, name string, identityFlags bool) {
	t.Helper()
	version, help := "2.1.233", "--session-id <uuid> --resume [value] --model <pattern>"
	if name == "pi" {
		version = "1.8.0"
	}
	if !identityFlags {
		help = "--help"
	}
	script := "#!/bin/sh\ncase \"$1\" in\n--version) echo '" + version + "' ;;\n--help) echo '" + help + "' ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
}

func testExecutablePath(t *testing.T) string {
	t.Helper()
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func containsArg(argv []string, value string) bool {
	for _, arg := range argv {
		if arg == value {
			return true
		}
	}
	return false
}

func assertNoRecordOrSession(t *testing.T, root, name string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(root, "extensions", "amq-team", "teams", name+".json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("record remains: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, name)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("session remains: %v", err)
	}
}

func assertTeamAbsent(t *testing.T, root, repo, name string) {
	t.Helper()
	assertNoRecordOrSession(t, root, name)
	if _, err := os.Stat(filepath.Join(repo, ".worktrees", name+"-1")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("worktree remains: %v", err)
	}
}
