//go:build !windows

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/presence"
	"github.com/avivsinai/agent-message-queue/internal/seatstatus"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

func TestCompatibilityFloorAndEndToEndMatrix(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the real amq binary")
	}
	binDir := t.TempDir()
	// The real binary stands in for an installed image. Keep it outside the
	// temp-build root used for the rest of the test so inline hooks activate.
	t.Setenv("TMPDIR", t.TempDir())
	amqBinary := resolveRealAMQBinary(t)
	if filepath.Dir(amqBinary) != binDir {
		if err := os.Symlink(amqBinary, filepath.Join(binDir, "amq")); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("compatibility floor", func(t *testing.T) {
		t.Parallel()
		if launchapi.Compatibility().ContractSemver != "0.61.1" {
			t.Fatalf("contract floor = %q", launchapi.Compatibility().ContractSemver)
		}
		if _, err := launchapi.Negotiate(launchapi.RequirementV1{
			ContractSemver: ">=0.61.0 <0.62.0", IntentVersion: 1, ResultVersion: 1,
			Features: []string{"prepare_apply_v1", "plan_only_commands_v1"},
		}); err != nil {
			t.Fatalf("negotiate supported floor: %v", err)
		}
		if _, err := launchapi.Negotiate(launchapi.RequirementV1{
			ContractSemver: "<0.61.0", IntentVersion: 1, ResultVersion: 1,
		}); err == nil {
			t.Fatal("negotiation accepted a range below the compatibility floor")
		}
	})

	// Review finding: Apply saved facts from a different declaration shape and
	// made the first coordinator resume report flags for an unchanged team.
	t.Run("Apply approval leaves coordinator resume areas empty", func(t *testing.T) {
		t.Parallel()
		fixture := newPublicLaunchE2EFixture(t, binDir, launch.LauncherCommands)
		intent := fixture.intent(launchapi.ResumePolicyResume, true)
		intentPath := writeLaunchIntentE2E(t, intent)
		env := fixture.env()
		stdout, stderr, exit := runRealAMQWithExit(t, amqBinary, fixture.project, env,
			"launch", "--plan", intentPath, "--prepare", "--json", "--launcher", "commands")
		if exit != ExitActionRequired {
			t.Fatalf("Prepare exit=%d stderr=%s stdout=%s", exit, stderr, stdout)
		}
		var prepared launchapi.PrepareResultV1
		decodeRealLaunchJSON(t, stdout, &prepared)
		applyPath := writeApplyRequestE2E(t, fixture.request(intent, launch.LauncherCommands), prepared)
		stdout, stderr, exit = runRealAMQWithExit(t, amqBinary, fixture.project, env,
			"launch", "--apply", applyPath, "--json")
		if exit != ExitActionRequired {
			t.Fatalf("first Apply exit=%d stderr=%s stdout=%s", exit, stderr, stdout)
		}
		var applied launchapi.ApplyResultV1
		decodeRealLaunchJSON(t, stdout, &applied)
		if applied.Outcome != "action_required" || len(applied.Commands) != 1 {
			t.Fatalf("first Apply = %#v", applied)
		}

		store, err := launch.OpenSessionTrustStore(filepath.Join(fixture.home, ".amq", "state"), fixture.project, "", fixture.sessionRoot)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(store.Path()); err != nil {
			t.Fatalf("first Apply saved no trust at %s: %v", store.Path(), err)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(store.Path()), "facts.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("first Apply saved declaration facts: %v", err)
		}
		markResumeTestConversationReady(t, fixture.project)
		providerBin := t.TempDir()
		if err := os.Symlink(fixture.provider, filepath.Join(providerBin, "claude")); err != nil {
			t.Fatal(err)
		}
		for i, value := range env {
			if strings.HasPrefix(value, "PATH=") {
				env[i] = "PATH=" + providerBin + string(os.PathListSeparator) + strings.TrimPrefix(value, "PATH=")
			}
		}
		stdout, stderr, exit = runRealAMQWithExit(t, amqBinary, fixture.project, append(env, "CLAUDE_CODE_SESSION_ID=coordinator-agent"),
			"launch", "--session", "collab", "--resume-only", "--json")
		var result launch.ReconcileResult
		decodeRealLaunchJSON(t, stdout, &result)
		if exit != ExitActionRequired || result.Reason != "untrusted_config_digest" || len(result.TrustAreas) != 0 || result.Detail != "" {
			t.Fatalf("coordinator resume after Apply = exit %d, %s, stderr=%s", exit, stdout, stderr)
		}
	})

	t.Run("commands serialized prepare apply and durable resume", func(t *testing.T) {
		t.Parallel()
		fixture := newPublicLaunchE2EFixture(t, binDir, launch.LauncherCommands)
		intent := fixture.intent(launchapi.ResumePolicyResume, true)
		intentPath := writeLaunchIntentE2E(t, intent)
		env := fixture.env()

		stdout, stderr, exit := runRealAMQWithExit(t, amqBinary, fixture.project, env,
			"launch", "--plan", intentPath, "--prepare", "--json", "--launcher", "commands")
		if exit != ExitActionRequired {
			t.Fatalf("Prepare exit=%d stderr=%s stdout=%s", exit, stderr, stdout)
		}
		var prepared launchapi.PrepareResultV1
		decodeRealLaunchJSON(t, stdout, &prepared)
		if prepared.Outcome != launchapi.PrepareOutcomeActionRequired ||
			!containsActionKind(prepared.RequiredActions, launchapi.RequiredActionTrustConfirmation) {
			t.Fatalf("initial Prepare = %#v", prepared)
		}
		if !slices.Equal(prepared.Preview.Roster.Desired, []string{"claude", "operator"}) ||
			len(prepared.Preview.Participants) != 2 || prepared.Preview.Participants[1].Handle != "operator" ||
			prepared.Preview.Participants[1].Runnable {
			t.Fatalf("multi-seat preview = %#v", prepared.Preview)
		}

		request := fixture.request(intent, launch.LauncherCommands)
		applyPath := writeApplyRequestE2E(t, request, prepared)
		stdout, stderr, exit = runRealAMQWithExit(t, amqBinary, fixture.project, env,
			"launch", "--apply", applyPath, "--json")
		if exit != ExitActionRequired {
			t.Fatalf("Apply exit=%d stderr=%s stdout=%s", exit, stderr, stdout)
		}
		var applied launchapi.ApplyResultV1
		decodeRealLaunchJSON(t, stdout, &applied)
		if applied.Outcome != "action_required" || len(applied.Commands) != 1 ||
			!slices.Equal(applied.Roster.Desired, []string{"claude", "operator"}) {
			t.Fatalf("commands Apply = %#v", applied)
		}
		assertManagedCommandOptions(t, applied.Commands[0].Argv, fixture.injector)

		stdout, stderr, exit = runRealAMQWithExit(t, amqBinary, fixture.project, env,
			"launch", "--plan", intentPath, "--prepare", "--json", "--launcher", "commands")
		if exit != ExitActionRequired {
			t.Fatalf("resume Prepare exit=%d stderr=%s stdout=%s", exit, stderr, stdout)
		}
		var resumePrepared launchapi.PrepareResultV1
		decodeRealLaunchJSON(t, stdout, &resumePrepared)
		if containsActionKind(resumePrepared.RequiredActions, launchapi.RequiredActionTrustConfirmation) ||
			!containsActionKind(resumePrepared.RequiredActions, launchapi.RequiredActionStaleConversation) ||
			!slices.Equal(resumePrepared.Preview.Roster.Present, []string{"claude", "operator"}) ||
			len(resumePrepared.Observations) != 2 {
			t.Fatalf("durable resume actions = %#v", resumePrepared.RequiredActions)
		}
		resumeApplyPath := writeApplyRequestE2E(t, request, resumePrepared)
		stdout, stderr, exit = runRealAMQWithExit(t, amqBinary, fixture.project, env,
			"launch", "--apply", resumeApplyPath, "--json")
		if exit != ExitActionRequired {
			t.Fatalf("fresh-process resume Apply exit=%d stderr=%s stdout=%s", exit, stderr, stdout)
		}
		var resumed launchapi.ApplyResultV1
		decodeRealLaunchJSON(t, stdout, &resumed)
		if len(resumed.Commands) != 1 || resumed.Outcome != "action_required" {
			t.Fatalf("resume Apply = %#v", resumed)
		}

		if err := fsq.EnsureAgentDirs(fixture.sessionRoot, "reviewer"); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, exit = runRealAMQWithExit(t, amqBinary, fixture.project, env,
			"launch", "--plan", intentPath, "--prepare", "--json", "--launcher", "commands")
		if exit != ExitActionRequired {
			t.Fatalf("roster-drift Prepare exit=%d stderr=%s stdout=%s", exit, stderr, stdout)
		}
		var drifted launchapi.PrepareResultV1
		decodeRealLaunchJSON(t, stdout, &drifted)
		if !slices.Contains(drifted.Preview.Roster.Extra, "reviewer") {
			t.Fatalf("roster drift = %#v", drifted.Preview.Roster)
		}
	})

	t.Run("sibling git worktree exact root real message", func(t *testing.T) {
		t.Parallel()
		testSiblingWorktreeExactRoot(t, amqBinary, binDir)
	})

	t.Run("tmux serialized prepare apply and readback", func(t *testing.T) {
		if _, err := exec.LookPath("tmux"); err != nil {
			t.Skip("tmux is not installed")
		}
		testenv.LeaveCallerTmux(t)
		fixture := newPublicLaunchE2EFixture(t, binDir, launch.LauncherTMux)
		intent := fixture.intent(launchapi.ResumePolicyFresh, false)
		intent.Participants[0].Execution = &launchapi.ExecutionOptionsV1{Wake: launchapi.WakeOptionsV1{
			Mode: launchapi.WakeDisabled, AuditReason: "hermetic tmux matrix row",
		}}
		intentPath := writeLaunchIntentE2E(t, intent)
		socketDir, err := os.MkdirTemp("/tmp", "amq-public-tmux-e2e-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
		env := append(fixture.env(), "TMUX_TMPDIR="+socketDir)
		t.Cleanup(func() { stopHermeticTmuxServer(t, socketDir, fixture.sessionRoot, []string{"claude"}, false) })

		stdout, stderr, exit := runRealAMQWithExit(t, amqBinary, fixture.project, env,
			"launch", "--plan", intentPath, "--prepare", "--json", "--launcher", "tmux")
		if exit != ExitActionRequired {
			t.Fatalf("tmux Prepare exit=%d stderr=%s stdout=%s", exit, stderr, stdout)
		}
		var prepared launchapi.PrepareResultV1
		decodeRealLaunchJSON(t, stdout, &prepared)
		applyPath := writeApplyRequestE2E(t, fixture.request(intent, launch.LauncherTMux), prepared)
		stdout, stderr, exit = runRealAMQWithExit(t, amqBinary, fixture.project, env,
			"launch", "--apply", applyPath, "--json")
		if exit != 0 {
			t.Fatalf("tmux Apply exit=%d stderr=%s stdout=%s", exit, stderr, stdout)
		}
		var applied launchapi.ApplyResultV1
		decodeRealLaunchJSON(t, stdout, &applied)
		if applied.Outcome != "applied" || len(applied.Commands) != 0 {
			t.Fatalf("tmux Apply = %#v", applied)
		}
		// CI run 40430733603: the child replaces its ticket before exec.
		waitForProviderLog(t, fixture.providerLog, socketDir, "--session-id ")
		rootIdentity, err := fsq.SnapshotDeliveryRoot(fixture.sessionRoot)
		if err != nil {
			t.Fatal(err)
		}
		root, err := fsq.OpenDeliveryRoot(fixture.sessionRoot, rootIdentity)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = root.Close() }()
		ticket, err := launch.LoadExecutionTicket(root, "claude")
		if err != nil || ticket.Execution == nil || ticket.Execution.WakeMode != string(launchapi.WakeDisabled) ||
			ticket.Execution.AuditReason != "hermetic tmux matrix row" {
			t.Fatalf("tmux execution options = %#v, err=%v", ticket.Execution, err)
		}

		stdout, stderr, exit = runRealAMQWithExit(t, amqBinary, fixture.project, env,
			"launch", "--plan", intentPath, "--prepare", "--json", "--launcher", "tmux")
		if exit != 0 {
			t.Fatalf("tmux readback Prepare exit=%d stderr=%s stdout=%s", exit, stderr, stdout)
		}
		var readback launchapi.PrepareResultV1
		decodeRealLaunchJSON(t, stdout, &readback)
		if readback.Outcome != launchapi.PrepareOutcomeReady || len(readback.Observations) != 2 {
			t.Fatalf("tmux readback = %#v", readback)
		}

		// The preview of a plan with one more seat says what happens to each.
		reviewer := intent.Participants[0]
		reviewer.Handle = "reviewer"
		intent.Participants = append(intent.Participants, reviewer)
		stdout, stderr, exit = runRealAMQWithExit(t, amqBinary, fixture.project, env,
			"launch", "--plan", writeLaunchIntentE2E(t, intent), "--on-live", "keep", "--prepare", "--json", "--launcher", "tmux")
		if exit != ExitActionRequired {
			t.Fatalf("on-live Prepare exit=%d stderr=%s stdout=%s", exit, stderr, stdout)
		}
		var preview launchapi.PrepareResultV1
		decodeRealLaunchJSON(t, stdout, &preview)
		seats := map[string]string{}
		for _, observation := range preview.Observations {
			seats[observation.Handle] = observation.Disposition
		}
		if seats["claude"] != launch.SeatKept || seats["reviewer"] != launch.SeatCreated {
			t.Fatalf("on-live preview = %v", seats)
		}
	})
}

type publicLaunchE2EFixture struct {
	project     string
	sessionRoot string
	home        string
	state       string
	binDir      string
	provider    string
	providerLog string
	injector    string
}

func newPublicLaunchE2EFixture(t *testing.T, binDir, launcher string) publicLaunchE2EFixture {
	t.Helper()
	project := t.TempDir()
	canonicalProject, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	providerLog := filepath.Join(t.TempDir(), "provider.log")
	provider := filepath.Join(t.TempDir(), "claude")
	providerScript := fmt.Sprintf(`#!/bin/sh
case "$1" in
  --version) echo "1.0.0 (Claude Code)"; exit 0 ;;
  --help) echo "--session-id <uuid> --resume [value]"; exit 0 ;;
esac
printf '%%s\n' "$*" >> %s
exec /bin/sleep 60
`, shellQuoteArg(providerLog))
	if err := os.WriteFile(provider, []byte(providerScript), 0o700); err != nil {
		t.Fatal(err)
	}
	injector := filepath.Join(t.TempDir(), "injector")
	if err := os.WriteFile(injector, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	writePublicLaunchProjectConfig(t, canonicalProject, launcher)
	sessionRoot := filepath.Join(canonicalProject, defaultCoopRoot, "collab")
	for _, root := range []string{filepath.Dir(sessionRoot), sessionRoot} {
		if err := fsq.EnsureRootDirs(root); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte(`{"version":1,"agents":["claude"]}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := fsq.EnsureAgentDirs(sessionRoot, "claude"); err != nil {
		t.Fatal(err)
	}
	return publicLaunchE2EFixture{
		project: canonicalProject, sessionRoot: sessionRoot, home: t.TempDir(), state: t.TempDir(),
		binDir: binDir, provider: provider, providerLog: providerLog, injector: injector,
	}
}

func (f publicLaunchE2EFixture) intent(policy launchapi.ResumePolicy, symphony bool) launchapi.LaunchIntentV1 {
	execution := &launchapi.ExecutionOptionsV1{
		RequireWake: true, NoGitignore: true,
		Wake: launchapi.WakeOptionsV1{
			Mode:     launchapi.WakeEnabled,
			Injector: &launchapi.InjectorOptionsV1{Mode: launchapi.InjectorRaw, Via: f.injector, Args: []string{"exec", "terminal-a"}},
		},
	}
	if symphony {
		execution.Integrations.Symphony = &launchapi.SymphonyOptionsV1{
			Events: []launchapi.SymphonyEvent{
				launchapi.SymphonyAfterCreate, launchapi.SymphonyBeforeRun,
				launchapi.SymphonyAfterRun, launchapi.SymphonyBeforeRemove,
			},
			WorkspaceKey: "workspace-7",
		}
	}
	return launchapi.LaunchIntentV1{
		IntentVersion: launchapi.IntentVersionV1,
		Participants: []launchapi.ParticipantV1{
			{
				Handle: "claude", Runnable: true, Executable: f.provider,
				Cwd:          &launchapi.WorkingDirectoryV1{Kind: launchapi.WorkingDirectoryAbsolute, Path: f.project},
				ResumePolicy: policy, Execution: execution,
			},
			{Handle: "operator", Runnable: false},
		},
	}
}

func (f publicLaunchE2EFixture) request(intent launchapi.LaunchIntentV1, launcher string) launchapi.PrepareRequestV1 {
	return launchapi.PrepareRequestV1{
		RequestVersion: launchapi.RequestVersionV1,
		Target:         launchapi.TargetV1{ProjectRoot: f.project, SessionRoot: f.sessionRoot, Session: "collab"},
		Launcher:       launcher, Intent: intent,
	}
}

func (f publicLaunchE2EFixture) env() []string {
	return append(cleanLaunchE2EEnv(),
		"HOME="+f.home, "XDG_STATE_HOME="+f.state,
		"PATH="+f.binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
	)
}

func writePublicLaunchProjectConfig(t *testing.T, project, launcher string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(project, ".amqrc"), []byte(`{"root":".agent-mail"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(project, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	projectData, err := launch.MarshalProjectConfig(launch.ProjectConfig{
		Schema: launch.ProjectConfigSchema, DefaultSession: "collab", Layout: launch.LayoutIntent{Type: launch.LayoutColumns},
		Agents: []launch.ProjectAgentConfig{{Handle: "claude", Adapter: launch.ClaudeProvider, Command: []string{launch.ClaudeProvider}, ResumePolicy: launch.ResumeEnabled}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, setupConfigPath), projectData, 0o600); err != nil {
		t.Fatal(err)
	}
	preference := []string{launcher}
	if launcher != launch.LauncherCommands {
		preference = append(preference, launch.LauncherCommands)
	}
	localData, err := launch.MarshalLocalConfig(launch.LocalConfig{
		Schema: launch.LocalConfigSchema, LauncherPreference: preference,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, setupLocalConfigPath), localData, 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeLaunchIntentE2E(t *testing.T, intent launchapi.LaunchIntentV1) string {
	t.Helper()
	data, err := launchapi.MarshalLaunchIntentV1(intent)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "intent.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeApplyRequestE2E(t *testing.T, request launchapi.PrepareRequestV1, prepared launchapi.PrepareResultV1) string {
	t.Helper()
	decisions := make([]launchapi.DecisionV1, 0, len(prepared.RequiredActions))
	for _, action := range prepared.RequiredActions {
		choice := action.AllowedDecisions[0]
		switch action.Kind {
		case launchapi.RequiredActionTrustConfirmation:
			choice = launchapi.DecisionTrustExactSubject
		case launchapi.RequiredActionStaleConversation:
			choice = launchapi.DecisionFreshOnce
		case launchapi.RequiredActionRebindConfirmation:
			choice = launchapi.DecisionCloseOld
		case launchapi.RequiredActionUnsupportedCapability:
			choice = launchapi.DecisionAcceptDegraded
		}
		if !slices.Contains(action.AllowedDecisions, choice) {
			t.Fatalf("action %s does not allow %s: %#v", action.ActionID, choice, action.AllowedDecisions)
		}
		decisions = append(decisions, launchapi.DecisionV1{ActionID: action.ActionID, Choice: choice})
	}
	data, err := json.Marshal(launchapi.ApplyRequestV1{
		RequestVersion: launchapi.RequestVersionV1, Prepare: request,
		SubjectSchema: prepared.SubjectSchema, SubjectDigest: prepared.SubjectDigest, Decisions: decisions,
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "apply.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func runRealAMQWithExit(t *testing.T, binary, project string, env []string, args ...string) ([]byte, []byte, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir, cmd.Env = project, env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("real amq %v timed out: %v\n%s", args, ctx.Err(), stderr.Bytes())
	}
	if err == nil {
		return stdout.Bytes(), stderr.Bytes(), 0
	}
	var exitError *exec.ExitError
	if !errors.As(err, &exitError) {
		t.Fatalf("real amq %v failed to execute: %v\n%s", args, err, stderr.Bytes())
	}
	return stdout.Bytes(), stderr.Bytes(), exitError.ExitCode()
}

func cleanLaunchE2EEnv() []string {
	blocked := []string{
		"AM_ROOT", "AM_BASE_ROOT", "AM_ROOT_ID", "AM_BASE_ROOT_ID", "AM_SESSION", "AMQ_GLOBAL_ROOT", "AM_ME",
		"HOME", "XDG_STATE_HOME", "PATH", "TMUX_TMPDIR",
	}
	env := make([]string, 0, len(os.Environ()))
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if !slices.Contains(blocked, key) {
			env = append(env, entry)
		}
	}
	return env
}

func decodeRealLaunchJSON(t *testing.T, data []byte, result any) {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(result); err != nil {
		t.Fatalf("decode real launch output: %v\n%s", err, data)
	}
}

func containsActionKind(actions []launchapi.RequiredActionV1, kind launchapi.RequiredActionKindV1) bool {
	return slices.ContainsFunc(actions, func(action launchapi.RequiredActionV1) bool { return action.Kind == kind })
}

func assertManagedCommandOptions(t *testing.T, argv []string, injector string) {
	t.Helper()
	joined := strings.Join(argv, "\x00")
	for _, want := range []string{
		"--require-wake", "--no-gitignore", "--wake-inject-mode\x00raw",
		"--wake-inject-via\x00" + injector, "--wake-inject-arg\x00exec", "--wake-inject-arg\x00terminal-a",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("managed command omitted %q: %#v", want, argv)
		}
	}
}

func testSiblingWorktreeExactRoot(t *testing.T, amqBinary, binDir string) {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.Mkdir(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	runGit := func(dir string, args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
	}
	runGit(repo, "init", "-b", "main")
	runGit(repo, "config", "user.email", "test@example.invalid")
	runGit(repo, "config", "user.name", "AMQ Test")
	writePublicLaunchProjectConfig(t, repo, launch.LauncherCommands)
	runGit(repo, "add", ".amq", ".amqrc")
	runGit(repo, "commit", "-m", "fixture")
	sibling := filepath.Join(filepath.Dir(repo), "sibling")
	runGit(repo, "worktree", "add", "-b", "sibling", sibling)

	canonicalRepo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	canonicalSibling, err := filepath.EvalSymlinks(sibling)
	if err != nil {
		t.Fatal(err)
	}
	sessionRoot := filepath.Join(canonicalRepo, defaultCoopRoot, "collab")
	for _, root := range []string{filepath.Dir(sessionRoot), sessionRoot} {
		if err := fsq.EnsureRootDirs(root); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte(`{"version":1,"agents":["claude","codex"]}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, handle := range []string{"claude", "codex"} {
		if err := fsq.EnsureAgentDirs(sessionRoot, handle); err != nil {
			t.Fatal(err)
		}
	}

	providerDir := t.TempDir()
	claudeProvider := filepath.Join(providerDir, "claude")
	codexProvider := filepath.Join(providerDir, "codex")
	wrapperPath := filepath.Join(providerDir, "seat-wrapper")
	wrapperRecord := filepath.Join(providerDir, "wrapper-argv")
	hookHelper := filepath.Join(providerDir, "hook-command")
	hookHelperSource := filepath.Join(providerDir, "hook_command.go")
	if err := os.WriteFile(hookHelperSource, []byte(`package main
import ("encoding/json"; "fmt"; "os")
func main() {
	if len(os.Args) != 2 { os.Exit(64) }
	var doc struct { Hooks map[string][]struct { Hooks []struct { Command string } } }
	if json.Unmarshal([]byte(os.Args[1]), &doc) != nil { os.Exit(64) }
	groups := doc.Hooks["UserPromptSubmit"]
	if len(groups) != 1 || len(groups[0].Hooks) != 1 { os.Exit(64) }
	fmt.Print(groups[0].Hooks[0].Command)
}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := testenv.BuildGoProgram(t.Context(), testenv.GoBuildOptions{
		Output: hookHelper, Packages: []string{hookHelperSource},
	}); err != nil {
		t.Fatalf("build inline-hook helper: %v", err)
	}
	proofScript := func(capabilities string) string {
		return `#!/bin/sh
set -eu
if [ -n "${AM_ME:-}" ]; then
  case "$AM_ME" in
    claude)
      settings=
      while [ "$#" -gt 0 ]; do
        if [ "$1" = "--settings" ]; then settings=$2; shift 2; else shift; fi
      done
      [ -n "$settings" ]
      hook=$(` + shellQuoteArg(hookHelper) + ` "$settings")
      printf '%s' '{"hook_event_name":"UserPromptSubmit","session_id":"inline-managed-proof"}' | /bin/sh -c "$hook"
      exec amq --no-update-check send --root "$AM_ROOT" --me claude --to codex --body "exact-root-message" ;;
    codex) exec amq --no-update-check drain --root "$AM_ROOT" --me codex --include-body ;;
    *) exit 64 ;;
  esac
fi
` + capabilities
	}
	if err := os.WriteFile(claudeProvider, []byte(proofScript(`case "${1:-}" in
  --version) echo "1.0.0 (Claude Code)" ;;
  --help) echo "--session-id <uuid> --resume [value]" ;;
  *) exit 64 ;;
esac
`)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codexProvider, []byte(proofScript(`case "${1:-}" in
  --version) echo "codex-cli 0.147.0" ;;
  --help) echo "commands: resume" ;;
  resume) [ "${2:-}" = "--help" ] && echo "Usage: codex resume [OPTIONS] [SESSION_ID]" ;;
  app-server) [ "${2:-}" = "--help" ] && echo "generate-json-schema" ;;
  *) exit 64 ;;
esac
`)), 0o700); err != nil {
		t.Fatal(err)
	}
	wrapperScript := `#!/bin/sh
set -eu
printf '%s\n' "$@" > ` + shellQuoteArg(wrapperRecord) + `
[ "${1:-}" = "--profile" ]
[ "${2:-}" = "lead" ]
shift 2
exec "$@"
`
	if err := os.WriteFile(wrapperPath, []byte(wrapperScript), 0o700); err != nil {
		t.Fatal(err)
	}

	disabledWake := func() *launchapi.ExecutionOptionsV1 {
		return &launchapi.ExecutionOptionsV1{Wake: launchapi.WakeOptionsV1{
			Mode: launchapi.WakeDisabled, AuditReason: "hermetic exact-root proof",
		}}
	}
	intent := launchapi.LaunchIntentV1{IntentVersion: launchapi.IntentVersionV1, Participants: []launchapi.ParticipantV1{
		{
			Handle: "claude", Runnable: true, Executable: claudeProvider,
			Args:         []string{"--allowedTools", "Read"},
			EnvOverlay:   map[string]string{"AMQ_SEAT_STATUS": "1"},
			Wrapper:      &launchapi.WrapperV1{Executable: wrapperPath, Args: []string{"--profile", "lead"}},
			Cwd:          &launchapi.WorkingDirectoryV1{Kind: launchapi.WorkingDirectoryAbsolute, Path: canonicalRepo},
			ResumePolicy: launchapi.ResumePolicyFresh, Execution: disabledWake(),
		},
		{
			Handle: "codex", Runnable: true, Executable: codexProvider,
			Cwd:          &launchapi.WorkingDirectoryV1{Kind: launchapi.WorkingDirectoryAbsolute, Path: canonicalSibling},
			ResumePolicy: launchapi.ResumePolicyFresh, Execution: disabledWake(),
		},
	}}
	intentPath := writeLaunchIntentE2E(t, intent)
	env := append(cleanLaunchE2EEnv(), "HOME="+t.TempDir(), "XDG_STATE_HOME="+t.TempDir(),
		"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	stdout, stderr, exit := runRealAMQWithExit(t, amqBinary, canonicalRepo, env,
		"launch", "--plan", intentPath, "--prepare", "--json", "--launcher", "commands")
	if exit != ExitActionRequired {
		t.Fatalf("exact-root Prepare exit=%d stderr=%s stdout=%s", exit, stderr, stdout)
	}
	var prepared launchapi.PrepareResultV1
	decodeRealLaunchJSON(t, stdout, &prepared)
	request := launchapi.PrepareRequestV1{
		RequestVersion: launchapi.RequestVersionV1,
		Target:         launchapi.TargetV1{ProjectRoot: canonicalRepo, SessionRoot: sessionRoot, Session: "collab"},
		Launcher:       launch.LauncherCommands, Intent: intent,
	}
	applyPath := writeApplyRequestE2E(t, request, prepared)
	stdout, stderr, exit = runRealAMQWithExit(t, amqBinary, canonicalRepo, env,
		"launch", "--apply", applyPath, "--json")
	if exit != ExitActionRequired {
		t.Fatalf("exact-root Apply exit=%d stderr=%s stdout=%s", exit, stderr, stdout)
	}
	var applied launchapi.ApplyResultV1
	decodeRealLaunchJSON(t, stdout, &applied)
	if len(applied.Commands) != 2 {
		t.Fatalf("exact-root Apply = %#v", applied)
	}
	commands := make(map[string]launchapi.CommandV1, len(applied.Commands))
	for _, command := range applied.Commands {
		handle := commandArgValue(command.Argv, "--me")
		if commandArgValue(command.Argv, "--root") != sessionRoot || slices.Contains(command.Argv, "--session") {
			t.Fatalf("%s command does not use one exact root: %#v", handle, command.Argv)
		}
		commands[handle] = command
	}
	for _, handle := range []string{"claude", "codex"} {
		command, ok := commands[handle]
		if !ok {
			t.Fatalf("missing emitted command for %s: %#v", handle, applied.Commands)
		}
		cmd := exec.Command(command.Argv[0], command.Argv[1:]...)
		cmd.Dir = command.Cwd
		// Pre-merge review: a headless runner's TERM=dumb stops the fake
		// interactive provider at the terminal guard before the routing proof.
		cmd.Env = append(cleanLaunchE2EEnv(), "HOME="+t.TempDir(), "XDG_STATE_HOME="+t.TempDir(),
			"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"), "AMQ_NO_UPDATE_CHECK=1", "TERM=xterm-256color")
		for key, value := range command.EnvOverlay {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("run %s emitted command: %v\n%s", handle, err, output)
		}
		if handle == "codex" && !strings.Contains(string(output), "Buzz approvals: terminal only: no Codex app-server daemon is running (start one with codex app-server daemon start)") {
			t.Fatalf("embedded Codex launch did not explain its approval capability:\n%s", output)
		}
		if handle == "codex" && !strings.Contains(string(output), "exact-root-message") {
			t.Fatalf("sibling command did not drain the real message:\n%s", output)
		}
	}
	recorded, err := os.ReadFile(wrapperRecord)
	if err != nil {
		t.Fatal(err)
	}
	claudeNonce := commands["claude"].EnvOverlay[launch.InternalLaunchNonceEnv]
	if claudeNonce == "" {
		t.Fatal("emitted Claude command omitted managed launch nonce")
	}
	sessionID := commandArgValue(commands["claude"].Argv, "--session-id")
	if sessionID == "" || sessionID == claudeNonce {
		t.Fatalf("emitted Claude session ID %q, launch nonce %q", sessionID, claudeNonce)
	}
	gotWrapperArgv := strings.Split(strings.TrimSuffix(string(recorded), "\n"), "\n")
	settings := commandArgValue(gotWrapperArgv, "--settings")
	if err := seatstatus.ValidateClaudeSettingsJSON(settings); err != nil {
		t.Fatalf("real wrapper settings are not AMQ hooks: %v", err)
	}
	wantWrapperArgv := []string{"--profile", "lead", claudeProvider, "--allowedTools", "Read", "--settings", settings, "--session-id", sessionID}
	if !slices.Equal(gotWrapperArgv, wantWrapperArgv) {
		t.Fatalf("real wrapper argv = %#v, want %#v", gotWrapperArgv, wantWrapperArgv)
	}
	if _, err := os.Stat(filepath.Join(canonicalSibling, defaultCoopRoot)); !os.IsNotExist(err) {
		t.Fatalf("sibling-local queue exists under %s: %v", canonicalSibling, err)
	}
	// A managed no-wake seat's exact inline hook must have enough process
	// authority to write running activity.
	record, err := presence.Read(sessionRoot, "claude")
	if err != nil || record.HookActivity == nil || record.HookActivity.State != "running" {
		t.Fatalf("managed no-wake inline hook activity = %+v, err=%v", record.HookActivity, err)
	}
}

func commandArgValue(argv []string, name string) string {
	for index := 0; index+1 < len(argv); index++ {
		if argv[index] == name {
			return argv[index+1]
		}
	}
	return ""
}
