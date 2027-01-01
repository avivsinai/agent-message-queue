//go:build darwin || linux

package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/team"
)

func pinCoordinatorHub(t *testing.T, project string) (hub, base string) {
	t.Helper()
	return pinCoordinatorHubRecord(t, project, team.OriginLaunched, project)
}

func pinCoordinatorHubRecord(t *testing.T, project, origin, repo string) (hub, base string) {
	t.Helper()
	return pinCoordinatorHubTeamRecord(t, project, origin, repo, "coordinator")
}

func pinCoordinatorHubTeamRecord(t *testing.T, project, origin, repo, coordinator string) (hub, base string) {
	t.Helper()
	base = filepath.Join(project, defaultCoopRoot)
	if err := config.WriteConfig(filepath.Join(base, "meta", "config.json"), config.Config{Version: 1}, false); err != nil {
		t.Fatal(err)
	}
	record := team.Record{
		Schema: team.SchemaVersion, Name: "collab", Session: "collab", Repo: repo, State: "open", Origin: origin,
		Coordinator: coordinator, CreatedUTC: "2026-12-31T00:00:00Z",
		Lead: team.Seat{Handle: "collab-lead", Program: "claude", Model: "Vendor/Model:Preview", Worktree: repo}, Coders: []team.Seat{},
	}
	if origin == team.OriginLaunched {
		record.SubjectDigest = "sha256:" + strings.Repeat("c", 64)
	}
	if err := team.EnsureRecord(base, record); err != nil {
		t.Fatal(err)
	}
	hub = t.TempDir()
	writeCoordinatorHubConfig(t, hub, base, []launch.ProjectAgentConfig{{Handle: "coordinator", Role: "coordinator"}})
	office := filepath.Join(base, "office")
	if err := fsq.EnsureRootDirs(office); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(office, "coordinator"); err != nil {
		t.Fatal(err)
	}
	rootID, baseID := treeIdentityTokens(office, base)
	for key, value := range map[string]string{
		envRoot: office, envRootID: rootID, envBaseRoot: base, envBaseRootID: baseID,
		envSession: "office", envMe: "coordinator",
	} {
		t.Setenv(key, value)
	}
	t.Setenv(sessionguard.ClaudeSessionEnv, "coordinator-agent")
	t.Chdir(hub)
	return hub, base
}

func writeCoordinatorHubConfig(t *testing.T, hub, base string, agents []launch.ProjectAgentConfig) {
	t.Helper()
	data, err := json.Marshal(map[string]string{"root": base})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hub, ".amqrc"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(hub, ".amq", "roles"), 0o700); err != nil {
		t.Fatal(err)
	}
	role, err := coordinatorRoleFile([]string{"claude"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hub, ".amq", "roles", "coordinator.json"), role, 0o600); err != nil {
		t.Fatal(err)
	}
	for i := range agents {
		agents[i].Adapter = launch.ClaudeProvider
		agents[i].Command = []string{"claude"}
		agents[i].ResumePolicy = launch.ResumeEnabled
	}
	declaration, err := launch.MarshalProjectConfig(launch.ProjectConfig{
		Schema: launch.ProjectConfigSchema, DefaultSession: "office", Layout: launch.LayoutIntent{Type: launch.LayoutColumns}, Agents: agents,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hub, setupConfigPath), declaration, 0o600); err != nil {
		t.Fatal(err)
	}
}

func resumeResult(t *testing.T, args []string) (launch.ReconcileResult, error) {
	t.Helper()
	stdout, _, err := captureEnvOutput(t, func() error { return runLaunch(args) })
	var result launch.ReconcileResult
	if json.Unmarshal([]byte(stdout), &result) != nil {
		t.Fatalf("decode resume result: %q, %v", stdout, err)
	}
	return result, err
}

func TestCoordinatorHubResumeReachesTeamTrust(t *testing.T) {
	for _, handle := range []string{"declared", "environment"} {
		t.Run(handle, func(t *testing.T) {
			project, _ := launchCLIFixture(t, "collab")
			markResumeTestConversationReady(t, project)
			pinCoordinatorHub(t, project)
			if handle == "environment" {
				setOptionalEnv(t, envMe, "", false)
				t.Setenv(envMe, "coordinator")
			}
			result, err := resumeResult(t, []string{"--session", "collab", "--resume-only", "--dry-run", "--json"})
			if GetExitCode(err) != ExitActionRequired || result.Reason != "untrusted_config_digest" {
				t.Fatalf("hub resume with %s handle = %v, %+v", handle, err, result)
			}
		})
	}
}

func TestCoordinatorHubCloseThenResumeMatchesRepoTrust(t *testing.T) {
	backend := &fakeCloseStopBackend{}
	root, _, _ := setupCloseStopSession(t, "collab", "claude", backend)
	project := filepath.Dir(filepath.Dir(root))
	markResumeTestConversationReady(t, project)
	_, base := pinCoordinatorHub(t, project)

	stdout, _, closeErr := captureEnvOutput(t, func() error {
		return runLaunch([]string{"close", "--session", "collab", "--stop", "--json"})
	})
	var closed launch.LayoutCloseResult
	if closeErr != nil || json.Unmarshal([]byte(stdout), &closed) != nil || closed.Outcome != "closed" || backend.closed != 1 {
		t.Fatalf("hub close = %v, %s, backend closes %d", closeErr, stdout, backend.closed)
	}
	record, err := team.ReadRecord(base, "collab")
	if err != nil || record.State != "open" {
		t.Fatalf("closed layout record = %+v, %v", record, err)
	}

	hubResult, hubErr := resumeResult(t, []string{"--session", "collab", "--resume-only", "--dry-run", "--json"})
	if GetExitCode(hubErr) != ExitActionRequired || hubResult.Reason != "untrusted_config_digest" {
		t.Fatalf("hub resume = %v, %+v", hubErr, hubResult)
	}
	for _, refusal := range []string{"session context mismatch", "mailbox for", "selected session differs"} {
		if strings.Contains(hubErr.Error(), refusal) {
			t.Fatalf("hub resume stopped at routing: %v", hubErr)
		}
	}

	for _, key := range []string{envRoot, envRootID, envBaseRoot, envBaseRootID, envSession, envMe} {
		setOptionalEnv(t, key, "", false)
	}
	t.Chdir(project)
	repoResult, repoErr := resumeResult(t, []string{"--session", "collab", "--resume-only", "--dry-run", "--json"})
	if GetExitCode(repoErr) != ExitActionRequired || repoResult.Reason != hubResult.Reason || repoResult.SemanticDigest != hubResult.SemanticDigest {
		t.Fatalf("repo resume = %v, %+v; hub = %v, %+v", repoErr, repoResult, hubErr, hubResult)
	}
}

func TestCoordinatorHubWorktreeAuditUsesTeamProject(t *testing.T) {
	backend := &fakeCloseStopBackend{}
	root, pinned, binding := setupCloseStopSession(t, "collab", "claude", backend)
	project := filepath.Dir(filepath.Dir(root))
	pinCoordinatorHub(t, project)
	writeCloseStopTicketAt(t, root, pinned, binding, "claude", launch.ClaudeProvider, deadSeatHolderForTest(t), project, project)
	stdout, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"close", "--session", "collab", "--remove-worktrees", "--dry-run", "--json"})
	})
	var result launch.LayoutCloseResult
	if err != nil || json.Unmarshal([]byte(stdout), &result) != nil || len(result.Worktrees) != 1 {
		t.Fatalf("hub worktree audit = %v, %s", err, stdout)
	}
	if result.Worktrees[0].Reason == "ticket_project_mismatch" {
		t.Fatalf("hub worktree audit used the hub project: %+v", result.Worktrees[0])
	}
}

func TestCoordinatorHubRefusesOtherActors(t *testing.T) {
	for _, actor := range []string{"coder", "second coordinator"} {
		t.Run(actor, func(t *testing.T) {
			project, _ := launchCLIFixture(t, "collab")
			markResumeTestConversationReady(t, project)
			hub, _ := pinCoordinatorHub(t, project)
			if actor == "coder" {
				t.Setenv(envMe, "coder")
			} else {
				writeCoordinatorHubConfig(t, hub, filepath.Join(project, defaultCoopRoot), []launch.ProjectAgentConfig{
					{Handle: "coordinator", Role: "coordinator"}, {Handle: "other", Role: "coordinator"},
				})
			}
			for _, operation := range [][]string{
				{"close", "--session", "collab", "--stop", "--dry-run", "--json"},
				{"--session", "collab", "--resume-only", "--dry-run", "--json"},
			} {
				_, _, err := captureEnvOutput(t, func() error { return runLaunch(operation) })
				if GetExitCode(err) != ExitContextMismatch || !strings.Contains(err.Error(), "coordinator team routing") {
					t.Errorf("%s by %s = %v, want coordinator refusal", operation, actor, err)
				}
			}
		})
	}
}

func TestCoordinatorHubRequiresMatchingRecordCoordinator(t *testing.T) {
	for _, tc := range []struct {
		name        string
		coordinator string
	}{{"missing coordinator", ""}, {"other coordinator", "other"}} {
		t.Run(tc.name, func(t *testing.T) {
			backend := &coordinatorHubBackend{}
			root, _, _ := setupCloseStopSession(t, "collab", "claude", backend)
			project := filepath.Dir(filepath.Dir(root))
			markResumeTestConversationReady(t, project)
			pinCoordinatorHubTeamRecord(t, project, team.OriginLaunched, project, tc.coordinator)
			for _, operation := range [][]string{
				{"close", "--session", "collab", "--stop", "--json"},
				{"--session", "collab", "--resume-only", "--dry-run", "--json"},
			} {
				_, _, err := captureEnvOutput(t, func() error { return runLaunch(operation) })
				if GetExitCode(err) != ExitContextMismatch || !strings.Contains(err.Error(), "team record coordinator") {
					t.Errorf("%v with record coordinator %q = %v, want ownership refusal", operation, tc.coordinator, err)
				}
			}
			if backend.closed != 0 || backend.launches != 0 {
				t.Fatalf("refused team executed: closes %d, launches %d", backend.closed, backend.launches)
			}
		})
	}
}

func TestLaunchResumeFromRepoWithHubPinWithoutCoordinatorHandle(t *testing.T) {
	for _, handle := range []string{"missing", "padded"} {
		t.Run(handle, func(t *testing.T) {
			project, _ := launchCLIFixture(t, "collab")
			markResumeTestConversationReady(t, project)
			pinCoordinatorHub(t, project)
			t.Chdir(project)
			if handle == "missing" {
				setOptionalEnv(t, envMe, "", false)
			} else {
				t.Setenv(envMe, " coordinator ")
			}
			result, err := resumeResult(t, []string{"--session", "collab", "--resume-only", "--dry-run", "--json"})
			if GetExitCode(err) != ExitActionRequired || result.Reason != "untrusted_config_digest" {
				t.Fatalf("repo resume with %s handle = %v, %+v", handle, err, result)
			}
		})
	}
}

func TestCoordinatorHubRefusesArchivedTeam(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	markResumeTestConversationReady(t, project)
	_, base := pinCoordinatorHub(t, project)
	if _, err := team.CloseRemovedRecord(base, "collab"); err != nil {
		t.Fatal(err)
	}
	for _, operation := range [][]string{
		{"close", "--session", "collab", "--stop", "--dry-run", "--json"},
		{"--session", "collab", "--resume-only", "--dry-run", "--json"},
	} {
		_, _, err := captureEnvOutput(t, func() error { return runLaunch(operation) })
		if GetExitCode(err) != ExitContextMismatch || !strings.Contains(err.Error(), "archived") {
			t.Errorf("%v on archived team = %v", operation, err)
		}
	}
}

func TestCoordinatorHubRefusesDeclaredOrigin(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	markResumeTestConversationReady(t, project)
	pinCoordinatorHubRecord(t, project, team.OriginDeclared, project)
	for _, operation := range [][]string{
		{"close", "--session", "collab", "--stop", "--dry-run", "--json"},
		{"--session", "collab", "--resume-only", "--dry-run", "--json"},
	} {
		_, _, err := captureEnvOutput(t, func() error { return runLaunch(operation) })
		if GetExitCode(err) != ExitContextMismatch || !strings.Contains(err.Error(), "not a launched team") {
			t.Errorf("%v on declared-origin team = %v", operation, err)
		}
	}
}

func TestCoordinatorHubRecordRepoFailureStopsBeforeExecution(t *testing.T) {
	backend := &fakeCloseStopBackend{}
	root, _, _ := setupCloseStopSession(t, "collab", "claude", backend)
	project := filepath.Dir(filepath.Dir(root))
	outside := filepath.Join(t.TempDir(), "missing", "repo")
	pinCoordinatorHubRecord(t, project, team.OriginLaunched, outside)
	_, _, closeErr := captureEnvOutput(t, func() error {
		return runLaunch([]string{"close", "--session", "collab", "--remove-worktrees", "--dry-run", "--json"})
	})
	if closeErr == nil || backend.previewed != 0 || backend.closed != 0 {
		t.Fatalf("close with unavailable team repo = %v, previews %d, closes %d", closeErr, backend.previewed, backend.closed)
	}
	_, _, resumeErr := captureEnvOutput(t, func() error {
		return runLaunch([]string{"--session", "collab", "--resume-only", "--dry-run", "--json"})
	})
	if resumeErr == nil || !strings.Contains(resumeErr.Error(), "committed launch config not found in team project") {
		t.Fatalf("resume with unavailable team repo = %v", resumeErr)
	}
}

type coordinatorHubBackend struct {
	fakeCloseStopBackend
	launches int
}

func (b *coordinatorHubBackend) Create(request launch.CreateRequest) (launch.CreateResult, error) {
	b.launches++
	return b.fakeCloseStopBackend.Create(request)
}

func TestCoordinatorHubForeignRepoResumeStopsAtTrust(t *testing.T) {
	backend := &coordinatorHubBackend{}
	root, _, _ := setupCloseStopSession(t, "collab", "claude", backend)
	project := filepath.Dir(filepath.Dir(root))
	markResumeTestConversationReady(t, project)
	foreign := t.TempDir()
	if err := os.Mkdir(filepath.Join(foreign, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{setupConfigPath, setupLocalConfigPath} {
		data, err := os.ReadFile(filepath.Join(project, path))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(foreign, path), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pinCoordinatorHubRecord(t, project, team.OriginLaunched, foreign)
	result, err := resumeResult(t, []string{"--session", "collab", "--resume-only", "--dry-run", "--json"})
	if GetExitCode(err) != ExitActionRequired || result.Reason != "untrusted_config_digest" {
		t.Fatalf("foreign repo resume = %v, %+v", err, result)
	}
	if backend.previewed != 0 || backend.launches != 0 || backend.closed != 0 {
		t.Fatalf("foreign repo resume executed: previews %d, launches %d, closes %d", backend.previewed, backend.launches, backend.closed)
	}
}

func TestCoordinatorHubDoesNotAuthorizeFreshLaunch(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	pinCoordinatorHub(t, project)
	_, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"--session", "collab", "--dry-run", "--json"})
	})
	if err == nil || !strings.Contains(err.Error(), `mailbox for "coordinator" is missing`) {
		t.Fatalf("fresh launch = %v, want the unchanged mailbox refusal", err)
	}
}
