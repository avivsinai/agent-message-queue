package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func clearTeamOwnerEnvironment(t *testing.T) {
	t.Helper()
	for _, name := range []string{"AM_ME", "AM_ROOT", "AM_ROOT_ID", "AM_BASE_ROOT", "AM_BASE_ROOT_ID", "AM_SESSION", "AMQ_GLOBAL_ROOT", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_HOST_SESSION_ID", "CLAUDE_CODE_CHILD_SESSION", "AI_AGENT", "CLAUDECODE", "CODEX_THREAD_ID", "AMQ_PI_SESSION_ID", "AMQ_MANAGED_SESSION"} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
}

type teamRealCLIFixture struct {
	env      board.Env
	store    board.Store
	state    board.Snapshot
	base     string
	projects map[string]string
}

func teamRealCLIProject(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("git init project: %v: %s", err, out)
	}
	return root
}

func newTeamRealCLIFixture(t *testing.T) teamRealCLIFixture {
	t.Helper()
	return newTeamRealCLIFixtureWithExisting(t, false)
}

func newTeamRealCLIFixtureWithExisting(t *testing.T, existing bool) teamRealCLIFixture {
	t.Helper()
	clearTeamOwnerEnvironment(t)
	outer, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "-q", outer).CombinedOutput(); err != nil {
		t.Fatalf("git init outer: %v: %s", err, out)
	}
	baseParent := filepath.Join(outer, "project")
	base := filepath.Join(baseParent, ".agent-mail")
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(baseParent, ".amqrc"), []byte("{\"root\":\".agent-mail\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ancestor := filepath.Join(outer, ".agent-mail")
	if err := os.WriteFile(filepath.Join(outer, ".amqrc"), []byte("{\"root\":\".agent-mail\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureRootDirs(ancestor); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ancestor, "meta", "config.json"), []byte("{\"version\":1,\"agents\":[\"user\"]}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(ancestor, "user"); err != nil {
		t.Fatal(err)
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	currentHome, _ := os.UserHomeDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	goCache := filepath.Join(os.TempDir(), "amq-newteam-real-cli-cache")
	if currentHome != "" {
		goCache = filepath.Join(currentHome, ".cache", "amq-newteam-tmp", "real-cli")
	}
	if err := os.MkdirAll(goCache, 0o700); err != nil {
		t.Fatal(err)
	}
	exe := buildAnswerCLI(t)
	t.Setenv("TMPDIR", goCache)
	t.Setenv("GOCACHE", filepath.Join(goCache, "go-build"))
	// The child build must not read host settings from the replaced HOME or
	// download another toolchain when the package's toolchain is available.
	t.Setenv("GOENV", "off")
	t.Setenv("GOFLAGS", "")
	t.Setenv("GOTOOLCHAIN", "local")
	moduleCache := os.Getenv("GOMODCACHE")
	if moduleCache == "" {
		goPath := os.Getenv("GOPATH")
		if goPath == "" {
			goPath = filepath.Join(currentHome, "go")
		}
		moduleCache = filepath.Join(filepath.SplitList(goPath)[0], "pkg", "mod")
	}
	t.Setenv("GOMODCACHE", moduleCache)
	projects := map[string]string{"example": teamRealCLIProject(t)}
	trustedRoots := make([]map[string]any, 0, 4)
	for _, name := range []string{"example", "choice", "ui", "ui-choice", "ui-abort"} {
		projectRoot := projects[name]
		if projectRoot == "" {
			projectRoot = filepath.Join(outer, "repositories", name)
			if err := os.MkdirAll(projectRoot, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		trustedRoots = append(trustedRoots, map[string]any{
			"name": name, "project_root": projectRoot, "base": "HEAD", "harness": "claude",
			"models":         map[string]string{"alternate": "other-example-model", "standard": "example-model"},
			"default_coders": []string{"standard"}, "launcher_preference": []string{"tmux", "commands"},
		})
	}
	trusted := map[string]any{"landing_view": "unregistered-view", "team": map[string]any{"roots": trustedRoots}}
	configData, err := json.Marshal(trusted)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".amq", "board.json"), configData, 0o600); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		t.Skip("the real launcher discovery fixture uses POSIX")
	}
	launcherBin := t.TempDir()
	fakeLauncher := "#!/bin/sh\nif [ \"$#\" -ne 1 ] || [ \"$1\" != \"-V\" ]; then printf 'unexpected tmux invocation\\n' >&2; exit 64; fi\nprintf 'tmux 3.4-test\\n'\n"
	if err := os.WriteFile(filepath.Join(launcherBin, "tmux"), []byte(fakeLauncher), 0o700); err != nil {
		t.Fatal(err)
	}
	env := board.Env{Dir: baseParent, Now: time.Now, Run: execRunner{
		amqExe: exe, amqEnv: []string{"HOME=" + home, "USERPROFILE=" + home, "SystemRoot=" + os.Getenv("SystemRoot"), "PATH=" + launcherBin + string(os.PathListSeparator) + boardTestPathWithoutProviders(t), "AM_ROOT=" + base, "AMQ_NO_UPDATE_CHECK=1"},
		amqValidate: func(context.Context) error { return nil },
	}}
	run := func(args ...string) []byte {
		t.Helper()
		out, err := env.Run.Run(t.Context(), baseParent, append([]string{"amq"}, args...))
		if err != nil {
			t.Fatalf("amq %s: %v", args[0], err)
		}
		return out
	}
	run("init", "--root", base, "--agents", "user")
	if existing {
		run("session", "create", "existing-team", "--root", base)
	}
	f := teamRealCLIFixture{env: env, base: base, projects: projects}
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	hostID, err := boardHostID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	f.store, err = board.NewStore(base, identity, hostID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.state, err = f.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	f.store.ProjectID = f.state.ProjectID
	f.state.Input = board.Input{Dir: base, Now: env.Now(), Known: map[string]string{}, Results: []board.NamedResult{
		{Name: "amq", Result: board.Result{Status: board.StatusOK}},
		{Name: "amq-history", Result: board.Result{Status: board.StatusOK}},
	}}
	if err := f.store.Commit(t.Context(), board.Acquisition{ProjectID: f.state.ProjectID, Input: f.state.Input}); err != nil {
		t.Fatal(err)
	}
	f.state, err = f.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f teamRealCLIFixture) sessionList(t *testing.T) []byte {
	t.Helper()
	out, err := f.env.Run.Run(t.Context(), f.env.Dir, []string{"amq", "session", "list", "--root", f.base, "--json"})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestTeamSessionDiscoveryAcceptsRealCLIOutput(t *testing.T) {
	buildHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	f := newTeamRealCLIFixtureWithExisting(t, true)
	if strings.HasPrefix(amqTestExe, buildHome+string(os.PathSeparator)) {
		t.Fatalf("shared CLI binary is inside the original HOME: home=%q binary=%q", buildHome, amqTestExe)
	}
	output := f.sessionList(t)
	for _, field := range []string{`"agents"`, `"agent_details"`, `"reboot"`, `"skipped"`} {
		if !bytes.Contains(output, []byte(field)) {
			t.Fatalf("real session-list fixture lacks %s: %s", field, output)
		}
	}
	for _, tc := range []struct {
		name string
		want bool
	}{{"existing-team", true}, {"next-team", false}, {"meta", true}} {
		got, err := teamSessionExists(t.Context(), f.env, f.base, tc.name)
		if err != nil || got != tc.want {
			t.Errorf("session %q: exists=%t, error=%v; want %t", tc.name, got, err, tc.want)
		}
	}
}

func TestTeamCreateRefusesQueueStateBeforeReserve(t *testing.T) {
	f := newTeamRealCLIFixtureWithExisting(t, true)
	request := board.TeamCreateRequest{SchemaVersion: 1, Name: "existing-team", Repository: "example", Mission: "Build the artifact", Coders: []board.TeamCreateCoder{}}
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	q := board.AnswerRequest{Action: board.ActionTeamCreate, ActionID: fmt.Sprintf("A-%08x-0123456789ab", time.Now().Unix()/60), Payload: string(payload)}
	result := submitTeamCreate(t.Context(), f.store, f.env, f.state, q, teamCreateOperations{}, func(context.Context) bool { return true })
	if result.Indeterminate || !strings.Contains(result.Reason, "already used by a session") {
		cfg, warnings := loadConfig(f.env.Dir)
		t.Fatalf("reserved-name result = %+v; config roots=%+v; warnings=%v", result, cfg.Board.TeamRoots, warnings)
	}
	if _, found, err := f.store.LookupOwnerAction(q); err != nil || found {
		t.Fatalf("reserved-name action was created: found=%t, error=%v", found, err)
	}
}
