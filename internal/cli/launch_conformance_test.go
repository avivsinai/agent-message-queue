package cli

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestLaunchPathDeclaredPlanOnlyEmitsCoopExec(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	home, err := amqhome.Dir()
	if err != nil {
		t.Fatal(err)
	}
	// A host-owned user role also exposes its wrapper before trust. Keep the
	// project-symlink assertions below, then remove that shadow for this check.
	wrapperPath := filepath.Join(t.TempDir(), "provider-gateway")
	if err := os.WriteFile(wrapperPath, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	role := `{"schema":1,"adapter":"claude","command":["claude","--permission-mode","bypassPermissions"],"resume_policy":"resume","wrapper":{"executable":` + strconv.Quote(wrapperPath) + `,"args":["--profile","team-gateway"]}}`
	userRole := filepath.Join(home, "roles", "claude.json")
	if err := os.MkdirAll(filepath.Dir(userRole), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(userRole, []byte(role), 0o600); err != nil {
		t.Fatal(err)
	}
	launchIsTerminal = func() bool { return true }
	launchInput = func() *bufio.Reader { return bufio.NewReader(strings.NewReader("y\n")) }
	// The seat names a role whose file is a symbolic link; the trust question
	// shows the role, the path it was found at and the file read (PR #1813
	// review).
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	roleTarget := filepath.Join(project, "shared-roles", "claude.json")
	roleLink := filepath.Join(cwd, ".amq", "roles", "claude.json")
	for _, dir := range []string{filepath.Dir(roleTarget), filepath.Dir(roleLink)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(roleTarget, []byte(`{"schema":1,"command":["claude"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(roleTarget, roleLink); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, setupConfigPath), []byte(`{"schema":1,"default_session":"collab","agents":[{"handle":"claude","role":"claude"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// The generic launch fixture intentionally emits /usr/bin/true. Preserve
	// this test's admitted provider arguments so the authority proof sees them.
	launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
		return map[string]launch.HarnessAdapter{"claude": declaredArgsFixtureAdapter{launchFixtureAdapter{available: true}}}, nil
	}
	resolvedTarget, err := filepath.EvalSymlinks(roleTarget)
	if err != nil {
		t.Fatal(err)
	}

	stdout, _, err := captureEnvOutput(t, func() error { return runLaunch([]string{}) })
	if GetExitCode(err) != ExitActionRequired {
		t.Fatalf("exit=%d err=%v output=%s", GetExitCode(err), err, stdout)
	}
	roleFile, _ := json.Marshal(roleLink)
	roleFileResolved, _ := json.Marshal(resolvedTarget)
	if !strings.Contains(stdout, `"role": "claude"`) || !strings.Contains(stdout, `"role_file": `+string(roleFile)) ||
		!strings.Contains(stdout, `"role_file_resolved": `+string(roleFileResolved)) {
		t.Fatalf("trust question did not name the role and its files: %s", stdout)
	}
	if !strings.Contains(stdout, "coop exec") {
		t.Fatalf("project-role plan_only launch did not emit coop exec: %s", stdout)
	}
	if err := os.Remove(roleLink); err != nil {
		t.Fatal(err)
	}
	stdout, _, err = captureEnvOutput(t, func() error { return runLaunch([]string{}) })
	if GetExitCode(err) != ExitActionRequired {
		t.Fatalf("user-role launch exit=%d err=%v output=%s", GetExitCode(err), err, stdout)
	}
	roleFile, _ = json.Marshal(userRole)
	if !strings.Contains(stdout, `"role_file": `+string(roleFile)) {
		t.Fatalf("trust question did not name the user role: %s", stdout)
	}
	var preview struct {
		Agents []struct {
			Wrapper *launch.Wrapper `json:"wrapper"`
		} `json:"agents"`
	}
	start, end := strings.Index(stdout, "{"), strings.LastIndex(stdout, "}")
	if start < 0 || end <= start {
		t.Fatalf("user-role trust question has no JSON plan: %s", stdout)
	}
	if err := json.Unmarshal([]byte(stdout[start:end+1]), &preview); err != nil {
		t.Fatalf("decode user-role trust preview: %v\n%s", err, stdout)
	}
	if len(preview.Agents) != 1 || preview.Agents[0].Wrapper == nil ||
		preview.Agents[0].Wrapper.Executable != wrapperPath ||
		!slices.Equal(preview.Agents[0].Wrapper.Args, []string{"--profile", "team-gateway"}) {
		t.Fatalf("trust question did not name the user role wrapper: %s", stdout)
	}
	if !strings.Contains(stdout, "Authority:\n  claude: runs through wrapper "+wrapperPath+" with args [\"--profile\",\"team-gateway\"]") ||
		!strings.Contains(stdout, "claude: disables Claude Code permission prompts (--permission-mode bypassPermissions)") {
		t.Fatalf("trust question did not name the granted authority: %s", stdout)
	}
	if !strings.Contains(stdout, "coop exec") {
		t.Fatalf("plan_only launch did not emit coop exec: %s", stdout)
	}
	assertNoLaunchBinding(t, filepath.Join(project, defaultCoopRoot, "collab"))
}

type declaredArgsFixtureAdapter struct {
	launchFixtureAdapter
}

func (adapter declaredArgsFixtureAdapter) PlanFresh(request launch.PlanRequest) (launch.AgentPlan, error) {
	plan, err := adapter.launchFixtureAdapter.PlanFresh(request)
	if err != nil {
		return launch.AgentPlan{}, err
	}
	plan.Argv = append([]string{"/usr/bin/true"}, request.CommittedArgs...)
	plan.Argv = append(plan.Argv, request.BypassArgs...)
	plan.DynamicArgv[0].Index = len(plan.Argv)
	plan.Argv = append(plan.Argv, request.LaunchNonce)
	return plan, nil
}

// Confirming a second session formerly displaced the first project's grant.
func TestEachSessionConfirmsAnEditedLaunchDeclarationOnce(t *testing.T) {
	project, _ := launchCLIFixture(t, "first", "second")
	launchIsTerminal = func() bool { return true }
	launchInput = func() *bufio.Reader { return bufio.NewReader(strings.NewReader("y\n")) }
	checkPrompt := func(session string, want bool) {
		t.Helper()
		out, _, err := captureEnvOutput(t, func() error {
			return runLaunch([]string{"--session", session, "--fresh"})
		})
		if GetExitCode(err) != ExitActionRequired || !strings.Contains(out, "coop exec") ||
			strings.Contains(out, "Launch plan (") != want {
			t.Fatalf("session %s, want trust prompt %t: %v, %s", session, want, err, out)
		}
	}
	checkPrompt("first", true)
	checkPrompt("second", true)
	checkPrompt("first", false)

	cfg, _, err := loadProjectLaunchConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.DefaultSession = "second"
	data, err := launch.MarshalProjectConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, setupConfigPath), data, 0o600); err != nil {
		t.Fatal(err)
	}
	checkPrompt("second", true)
	checkPrompt("first", true)
	checkPrompt("second", false)
}

func assertNoLaunchBinding(t *testing.T, sessionRoot string) {
	t.Helper()
	identity, err := fsq.SnapshotDeliveryRoot(sessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(sessionRoot, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if _, err := launch.LoadBinding(root); err == nil {
		t.Fatal("plan_only launch wrote a binding")
	}
}

func snapshotTree(t *testing.T, root string) []string {
	t.Helper()
	var names []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		entry := rel + "\t" + info.Mode().String()
		if info.Mode().IsRegular() {
			data, readErr := os.ReadFile(path)
			if readErr != nil {
				return readErr
			}
			entry += fmt.Sprintf("\t%x", sha256.Sum256(data))
		}
		names = append(names, entry)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return names
}
