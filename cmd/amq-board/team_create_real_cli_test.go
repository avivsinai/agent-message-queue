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
	internallaunch "github.com/avivsinai/agent-message-queue/internal/launch"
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

func newTeamRealCLIFixture(t *testing.T) teamRealCLIFixture {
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
	projects := make(map[string]string)
	trustedRoots := make([]map[string]any, 0, 4)
	for _, name := range []string{"example", "choice", "ui", "ui-choice", "ui-abort"} {
		projectRoot, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		projects[name] = projectRoot
		if out, err := exec.Command("git", "init", "-q", projectRoot).CombinedOutput(); err != nil {
			t.Fatalf("git init project: %v: %s", err, out)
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
		amqExe: exe, amqEnv: []string{"HOME=" + home, "USERPROFILE=" + home, "SystemRoot=" + os.Getenv("SystemRoot"), "PATH=" + launcherBin + string(os.PathListSeparator) + os.Getenv("PATH"), "AM_ROOT=" + base, "AMQ_NO_UPDATE_CHECK=1"},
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
	run("session", "create", "existing-team", "--root", base)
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
	f := newTeamRealCLIFixture(t)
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

func TestTeamSetupDoesNotNestExistingSession(t *testing.T) {
	f := newTeamRealCLIFixture(t)
	const session = "setup-check"
	child := filepath.Join(f.base, session)
	if out, err := f.env.Run.Run(t.Context(), f.env.Dir, []string{"amq", "session", "create", session, "--root", f.base}); err != nil {
		t.Fatalf("create session: %v: %s", err, out)
	}
	hubBefore, err := os.ReadFile(filepath.Join(f.base, "meta", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	fleet, err := internallaunch.MarshalProjectConfig(internallaunch.ProjectConfig{
		Schema: internallaunch.ProjectConfigSchema, DefaultSession: session,
		Agents: []internallaunch.ProjectAgentConfig{{Handle: "worker", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: internallaunch.ResumeFresh}},
		Layout: internallaunch.LayoutIntent{Type: internallaunch.LayoutMain},
	})
	if err != nil {
		t.Fatal(err)
	}
	fleetPath := filepath.Join(t.TempDir(), "fleet.json")
	if err := os.WriteFile(fleetPath, fleet, 0o600); err != nil {
		t.Fatal(err)
	}
	plan := teamCreatePlan{
		Request: board.TeamCreateRequest{Name: session}, SessionRoot: child, FleetPath: fleetPath,
		Repository: board.TeamRepository{ProjectRoot: f.projects["example"], LauncherPreference: []string{"commands"}},
	}
	args := teamSetupArgs(plan)
	raw, runErr := f.env.Run.Run(t.Context(), plan.Repository.ProjectRoot, append(append([]string(nil), args...), "--preview"))
	var preview teamSetupResult
	if err := decodeTeamCommand(raw, runErr, &preview); err != nil {
		t.Fatal(err)
	}
	foundProvision := false
	for _, change := range preview.Preview.Changes {
		if change.Action == "ensure queue and roster mailboxes" {
			foundProvision = true
			if change.Path != child {
				t.Fatalf("team provision path = %q, want %q", change.Path, child)
			}
		}
	}
	if !foundProvision {
		t.Fatalf("team setup has no provision change: %#v", preview.Preview.Changes)
	}
	raw, runErr = f.env.Run.Run(t.Context(), plan.Repository.ProjectRoot, append(append([]string(nil), args...), "--apply", preview.Preview.Digest))
	var applied teamSetupResult
	if err := decodeTeamCommand(raw, runErr, &applied); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(child, session)); !os.IsNotExist(err) {
		t.Fatalf("nested team session exists at %s", filepath.Join(child, session))
	}
	hubAfter, err := os.ReadFile(filepath.Join(f.base, "meta", "config.json"))
	if err != nil || !bytes.Equal(hubBefore, hubAfter) {
		t.Fatalf("hub roster changed: before %q after %q, err=%v", hubBefore, hubAfter, err)
	}
}

func TestTeamCreateRefusesQueueStateBeforeReserve(t *testing.T) {
	f := newTeamRealCLIFixture(t)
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
