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
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

func TestTmuxRealBinaryFreshServerRestartResumeLoop(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the real amq binary")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	// The test's server is the one under its own socket directory. A caller
	// that runs inside tmux names its own server in TMUX, and both the tmux
	// client and the launcher prefer that name, so the test would launch
	// into the caller's server and then kill it. Observed 2026-11-28: a run
	// from a tmux pane ended that pane's server.
	testenv.LeaveCallerTmux(t)
	binDir := t.TempDir()
	// Keep the fake installed image outside the test's temporary-build root.
	t.Setenv("TMPDIR", t.TempDir())
	amqBinary := filepath.Join(binDir, "amq")
	if err := os.Link(sharedTestAMQ(t), amqBinary); err != nil {
		t.Fatal(err)
	}

	project := t.TempDir()
	canonicalProject, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	providerLog := filepath.Join(t.TempDir(), "provider.log")
	provider := filepath.Join(binDir, "claude")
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
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.WriteFile(filepath.Join(project, ".amqrc"), []byte(`{"root":".agent-mail"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(project, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	projectConfig := launch.ProjectConfig{
		Schema: launch.ProjectConfigSchema, DefaultSession: "collab", Layout: launch.LayoutIntent{Type: launch.LayoutColumns},
		Agents: []launch.ProjectAgentConfig{{
			Handle: "claude", Adapter: launch.ClaudeProvider, Command: []string{launch.ClaudeProvider}, Env: map[string]string{"AMQ_SEAT_STATUS": "1"}, ResumePolicy: launch.ResumeEnabled,
		}},
	}
	projectData, err := launch.MarshalProjectConfig(projectConfig)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, setupConfigPath), projectData, 0o600); err != nil {
		t.Fatal(err)
	}
	localData, err := launch.MarshalLocalConfig(launch.LocalConfig{
		Schema: launch.LocalConfigSchema, LauncherPreference: []string{launch.LauncherTMux, launch.LauncherCommands},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, setupLocalConfigPath), localData, 0o600); err != nil {
		t.Fatal(err)
	}
	baseRoot := filepath.Join(project, defaultCoopRoot)
	sessionRoot := filepath.Join(baseRoot, "collab")
	for _, rootPath := range []string{baseRoot, sessionRoot} {
		if err := fsq.EnsureRootDirs(rootPath); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(rootPath, "meta", "config.json"), []byte(`{"version":1,"agents":["claude"]}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := fsq.EnsureAgentDirs(sessionRoot, "claude"); err != nil {
		t.Fatal(err)
	}

	identity, err := fsq.SnapshotDeliveryRoot(sessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(sessionRoot, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	xdgState := t.TempDir()
	store, err := launch.OpenTrustStore(filepath.Join(xdgState, "amq"), project)
	if err != nil {
		t.Fatal(err)
	}
	adapter := launch.NewClaudeAdapter(launch.ClaudeProvider)
	freshPlan, err := adapter.PlanFresh(launch.PlanRequest{
		Handle: "claude", Session: "collab", ProjectRoot: canonicalProject, Cwd: canonicalProject, AMQExecutable: amqBinary,
		LaunchNonce: "019c5a10-75d8-7eef-8db7-5ee77f70e8a1", Named: true, ResumePolicy: launch.ResumeEnabled,
		EnvOverlay: map[string]string{"AMQ_SEAT_STATUS": "1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	freshPlan.Execution = &launch.PrepareExecutionOptions{Named: true}
	trustPlan(t, store, launch.Plan{Version: launch.PlanVersion, Agents: []launch.AgentPlan{freshPlan}}, root)

	socketDir, err := os.MkdirTemp("/tmp", "amq-tmux-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	env := append(os.Environ(),
		"HOME="+t.TempDir(), "XDG_STATE_HOME="+xdgState, "TMUX_TMPDIR="+socketDir,
		"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"AMQ_NO_UPDATE_CHECK=1",
	)
	serverRunning := false
	t.Cleanup(func() { stopHermeticTmuxServer(t, socketDir, sessionRoot, []string{"claude"}, serverRunning) })
	firstOutput, firstErrOutput, firstErr := runRealAMQStreams(t, amqBinary, project, env, "launch", "--launcher", "tmux", "--json")
	if firstErr != nil {
		ticket, ticketErr := launch.LoadExecutionTicket(root, "claude")
		t.Fatalf("fresh launch failed: %v stdout=%s stderr=%s ticket=%#v ticketErr=%v", firstErr, firstOutput, firstErrOutput, ticket, ticketErr)
	}
	serverRunning = true
	var first launch.ReconcileResult
	if err := json.Unmarshal(firstOutput, &first); err != nil || first.AggregateCode != 0 || first.Outcome != launch.OutcomeCreated {
		t.Fatalf("fresh launch = %s, decode=%v", firstOutput, err)
	}
	waitForProviderLog(t, providerLog, socketDir, "--session-id ")
	// coop exec starts the provider only after the wake reported ready or the
	// launch gave up (superviseWakeHelper -> waitForWakeReadyWithOwner, then
	// execAgent), so the provider argv above is itself evidence the wake phase
	// finished. A lock that is still missing here means the wake never started
	// or already exited: wait for the lock as a real event and, when it does
	// not appear, fail at this point with the pane capture and the wake log so
	// the failure names cause A (wake ended) or cause B (wake never started,
	// warn-only in coop exec) instead of deferring to teardown
	// (agent-message-queue-oufy, run 49873020676).
	waitForHermeticWakeLock(t, socketDir, sessionRoot, "claude")
	firstTicket, err := launch.LoadExecutionTicket(root, "claude")
	if err != nil || firstTicket.State != launch.ExecutionAcknowledged {
		t.Fatalf("fresh execution ticket = %#v, %v", firstTicket, err)
	}
	recordData, err := os.ReadFile(filepath.Join(sessionRoot, "meta", "launch", "conversations", "claude.json"))
	if err != nil {
		t.Fatal(err)
	}
	var record launch.ConversationRecord
	if err := json.Unmarshal(recordData, &record); err != nil || record.State != launch.CaptureReady || record.Identity.ID == "" {
		t.Fatalf("fresh conversation = %s, decode=%v", recordData, err)
	}

	serverRunning = false
	stopHermeticTmuxServer(t, socketDir, sessionRoot, []string{"claude"}, true)
	resumePlan, err := adapter.PlanResume(launch.ResumeRequest{
		PlanRequest: launch.PlanRequest{
			Handle: "claude", ProjectRoot: canonicalProject, Cwd: canonicalProject, AMQExecutable: amqBinary,
			LaunchNonce: "019c5a10-75d8-7eef-8db7-5ee77f70e8a2", ResumePolicy: launch.ResumeEnabled,
			EnvOverlay: map[string]string{"AMQ_SEAT_STATUS": "1"},
		},
		Conversation: record.Identity,
	})
	if err != nil {
		t.Fatal(err)
	}
	trustPlan(t, store, launch.Plan{Version: launch.PlanVersion, Agents: []launch.AgentPlan{resumePlan}}, root)
	secondOutput := runRealAMQ(t, amqBinary, project, env, "launch", "--session", "collab", "--resume-only", "--launcher", "tmux", "--json")
	serverRunning = true
	var second launch.ReconcileResult
	if err := json.Unmarshal(secondOutput, &second); err != nil || second.AggregateCode != 0 || second.Outcome != launch.OutcomeCreated ||
		len(second.Agents) != 1 || second.Agents[0].ConversationDisposition != launch.DispositionResumed {
		t.Fatalf("resume launch = %s, decode=%v", secondOutput, err)
	}
	waitForProviderLog(t, providerLog, socketDir, "--resume "+record.Identity.ID)
	waitForHermeticWakeLock(t, socketDir, sessionRoot, "claude")
	secondTicket, err := launch.LoadExecutionTicket(root, "claude")
	if err != nil || secondTicket.State != launch.ExecutionAcknowledged {
		t.Fatalf("resume execution ticket = %#v, %v", secondTicket, err)
	}
	logData, err := os.ReadFile(providerLog)
	if err != nil || !strings.Contains(string(logData), "--session-id "+record.Identity.ID) || !strings.Contains(string(logData), "--resume "+record.Identity.ID) || !strings.Contains(string(logData), "--settings ") {
		t.Fatalf("provider log = %q, err=%v", logData, err)
	}
}

func TestTmuxRealBinaryLaunchReportsProviderExecFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the real amq binary")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	testenv.LeaveCallerTmux(t)
	binDir := t.TempDir()
	amqBinary := filepath.Join(binDir, "amq")
	if err := os.Link(sharedTestAMQ(t), amqBinary); err != nil {
		t.Fatal(err)
	}

	project := t.TempDir()
	canonicalProject, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	provider := filepath.Join(binDir, "claude")
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Skip("C compiler is not installed for the deterministic exec-failure fixture")
	}
	providerSource := filepath.Join(binDir, "claude.c")
	if err := os.WriteFile(providerSource, []byte(`#include <stdio.h>
#include <string.h>
#include <sys/stat.h>
#include <unistd.h>
static const unsigned char invalid_elf[64] = {
  0x7f, 'E', 'L', 'F', 2, 1, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0,
  2, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0,
  0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0,
  0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 64, 0, 0, 0, 0, 0
};
int main(int argc, char **argv) {
  if (argc > 1 && strcmp(argv[1], "--version") == 0) {
    puts("1.0.0 (Claude Code)");
    return 0;
  }
  if (argc > 1 && strcmp(argv[1], "--help") == 0) {
    char replacement[4096];
    int size = snprintf(replacement, sizeof(replacement), "%s.next", argv[0]);
    if (size < 0 || (size_t)size >= sizeof(replacement)) return 2;
    FILE *file = fopen(replacement, "wb");
    if (file == NULL) return 3;
    if (fwrite(invalid_elf, 1, sizeof(invalid_elf), file) != sizeof(invalid_elf)) return 4;
    if (fclose(file) != 0 || chmod(replacement, 0700) != 0 || rename(replacement, argv[0]) != 0) return 5;
    puts("--session-id <uuid> --resume [value]");
    return 0;
  }
  return 99;
}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(cc, providerSource, "-o", provider).CombinedOutput(); err != nil {
		t.Fatalf("build provider exec-failure fixture: %v: %s", err, output)
	}
	// k58q: the native --help probe replaces its admitted executable with
	// invalid ELF after the parent snapshots its identity. Final execve fails
	// deterministically; no provider body or shell fallback can run instead.
	testPath := binDir + string(os.PathListSeparator) + os.Getenv("PATH")
	t.Setenv("PATH", testPath)
	if err := os.WriteFile(filepath.Join(project, ".amqrc"), []byte(`{"root":".agent-mail"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(project, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	projectData, err := launch.MarshalProjectConfig(launch.ProjectConfig{
		Schema: launch.ProjectConfigSchema, DefaultSession: "collab", Layout: launch.LayoutIntent{Type: launch.LayoutColumns},
		Agents: []launch.ProjectAgentConfig{{
			Handle: "claude", Adapter: launch.ClaudeProvider, Command: []string{launch.ClaudeProvider}, ResumePolicy: launch.ResumeEnabled,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, setupConfigPath), projectData, 0o600); err != nil {
		t.Fatal(err)
	}
	baseRoot := filepath.Join(project, defaultCoopRoot)
	sessionRoot := filepath.Join(baseRoot, "collab")
	for _, rootPath := range []string{baseRoot, sessionRoot} {
		if err := fsq.EnsureRootDirs(rootPath); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(rootPath, "meta", "config.json"), []byte(`{"version":1,"agents":["claude"]}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := fsq.EnsureAgentDirs(sessionRoot, "claude"); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(sessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(sessionRoot, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	xdgState := t.TempDir()
	store, err := launch.OpenTrustStore(filepath.Join(xdgState, "amq"), project)
	if err != nil {
		t.Fatal(err)
	}
	freshPlan, err := launch.NewClaudeAdapter(launch.ClaudeProvider).PlanFresh(launch.PlanRequest{
		Handle: "claude", Session: "collab", ProjectRoot: canonicalProject, Cwd: canonicalProject,
		LaunchNonce: "019c5a10-75d8-7eef-8db7-5ee77f70e8a1", Named: true, ResumePolicy: launch.ResumeEnabled,
	})
	if err != nil {
		t.Fatal(err)
	}
	freshPlan.Execution = &launch.PrepareExecutionOptions{Named: true}
	trustPlan(t, store, launch.Plan{Version: launch.PlanVersion, Agents: []launch.AgentPlan{freshPlan}}, root)

	socketDir, err := os.MkdirTemp("/tmp", "amq-tmux-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	env := append(os.Environ(),
		"HOME="+t.TempDir(), "XDG_STATE_HOME="+xdgState, "TMUX_TMPDIR="+socketDir,
		"PATH="+testPath, "AMQ_NO_UPDATE_CHECK=1",
	)
	t.Cleanup(func() { stopHermeticTmuxServer(t, socketDir, sessionRoot, []string{"claude"}, false) })
	// CI run of 2026-12-21 17:11Z: a wall clock bound failed on a loaded host.
	// The text proves that the pane child reported the failure, and that the
	// launch did not wait for ExecutionOutcomeDeadline.
	stdout, stderr, launchErr := runRealAMQStreams(t, amqBinary, project, env, "launch", "--launcher", "tmux", "--json")
	var result launch.ReconcileResult
	if err := json.Unmarshal(stdout, &result); err != nil {
		t.Fatalf("launch JSON = %s: %v (stderr %s, launch error %v)", stdout, err, stderr, launchErr)
	}
	var exitErr *exec.ExitError
	if !errors.As(launchErr, &exitErr) || exitErr.ExitCode() == 0 ||
		result.AggregateCode != 6 || result.Outcome != launch.OutcomeCreated || len(result.Agents) != 1 ||
		result.Agents[0].Code != 6 || result.Agents[0].Reason != "execution_unconfirmed" ||
		!strings.Contains(result.Agents[0].DebugDetail, "reported that the provider could not execute") {
		t.Fatalf("provider exec failure launch = %s, error = %v, stderr = %s", stdout, launchErr, stderr)
	}
}

func trustPlan(t *testing.T, store *launch.TrustStore, plan launch.Plan, root *fsq.DeliveryRoot) {
	t.Helper()
	digest, err := launch.ExecutionTrustDigestWithAuthority(plan, "collab", root, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Replace(launch.TrustRecord{SemanticDigest: digest}); err != nil {
		t.Fatal(err)
	}
}

func runRealAMQ(t *testing.T, binary, project string, env []string, args ...string) []byte {
	t.Helper()
	stdout, stderr, err := runRealAMQStreams(t, binary, project, env, args...)
	if err != nil {
		t.Fatalf("real amq %v: %v\nstdout=%s\nstderr=%s", args, err, stdout, stderr)
	}
	return stdout
}

func runRealAMQStreams(t *testing.T, binary, project string, env []string, args ...string) ([]byte, []byte, error) {
	t.Helper()
	const realAMQHangGuard = 60 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), realAMQHangGuard)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir, cmd.Env = project, env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("real amq %v exceeded the %s hang guard: %v\nstdout=%s\nstderr=%s", args, realAMQHangGuard, err, stdout.Bytes(), stderr.Bytes())
	}
	return stdout.Bytes(), stderr.Bytes(), err
}

// waitForProviderLog waits until the fake provider records its arguments.
// The provider appends its argv only after tmux starts the pane, so the
// wait is bounded by the hermetic server's life, not by a fixed duration:
// under load the server start has taken longer than the earlier fixed 5 s
// deadline and the test failed though the launch was still coming up
// (agent-message-queue-qgb5). When the server dies the wait ends early, so
// a real defect still fails fast.
func waitForProviderLog(t *testing.T, path, socketDir, needle string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil && strings.Contains(string(data), needle) {
			return
		}
		if _, found, _, err := hermeticTmuxProcesses(socketDir, "", ""); err == nil && !found {
			data, _ = os.ReadFile(path)
			t.Fatalf("hermetic tmux server gone and provider did not record %q: %q", needle, data)
		}
		time.Sleep(25 * time.Millisecond)
	}
	data, _ := os.ReadFile(path)
	t.Fatalf("provider did not record %q: %q", needle, data)
}

type hermeticTmuxProcess struct {
	pid  int
	role string
}

// hermeticWakeLockWaitTimeout bounds the wait for the wake lock after the
// provider argv appeared. coop exec gives the wake 25s to report ready
// (wakeReadyTimeout); a lock not present shortly after that means the wake
// never started or already exited.
const hermeticWakeLockWaitTimeout = 30 * time.Second

// waitForHermeticWakeLock polls the wake lock as a real event: the pane runs
// only after the wake phase finished, so the lock is either already there or
// the launch went on without a wake. On absence it fails with the pane text
// and the wake log, which carry the coop exec wake warning or the wake exit
// reason.
func waitForHermeticWakeLock(t *testing.T, socketDir, sessionRoot, handle string) {
	t.Helper()
	deadline := time.Now().Add(hermeticWakeLockWaitTimeout)
	for {
		if hermeticWakeAlive(sessionRoot, handle) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("hermetic tmux pane has no live wake for %s after launch\n%s", handle, hermeticWakeDiagnostics(socketDir, sessionRoot, handle))
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// hermeticWakeAlive reports a wake that is actually running: a lock file
// alone is true also for a stale lock left by a wake that exited, which is
// exactly cause A. The facts match the live-wake checks: the lock decodes as
// valid, its identity is confirmed, and its process is running.
func hermeticWakeAlive(sessionRoot, handle string) bool {
	wake := inspectWakeLock(sessionRoot, handle)
	return wake.Exists && wake.Status == wakeLockValid && wake.IdentityConfirmed && wake.Process.Running
}

func TestStopHermeticTmuxServerAllowsServerExitBeforeKill(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	testenv.LeaveCallerTmux(t)
	socketDir, err := os.MkdirTemp("/tmp", "amq-tmux-teardown-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	t.Setenv("TMUX_TMPDIR", socketDir)
	if output, err := exec.Command("tmux", "new-session", "-d", "sleep 60").CombinedOutput(); err != nil {
		t.Fatalf("start hermetic tmux server: %v\n%s", err, output)
	}
	t.Cleanup(func() { _ = exec.Command("tmux", "kill-server").Run() })

	before := beforeHermeticTmuxKillServer
	defer func() { beforeHermeticTmuxKillServer = before }()
	beforeHermeticTmuxKillServer = func() {
		beforeHermeticTmuxKillServer = before
		if output, err := exec.Command("tmux", "kill-server").CombinedOutput(); err != nil {
			t.Fatalf("stop hermetic tmux server during teardown: %v\n%s", err, output)
		}
	}
	stopHermeticTmuxServer(t, socketDir, filepath.Join(socketDir, "missing-root"), []string{"unused"}, false)
}

var beforeHermeticTmuxKillServer = func() {}

func stopHermeticTmuxServer(t *testing.T, socketDir, sessionRoot string, handles []string, requireServer bool) {
	t.Helper()
	if len(handles) == 0 {
		t.Fatal("hermetic tmux teardown has no seat handles")
	}
	processes, serverFound, firstWakeFound, err := hermeticTmuxProcesses(socketDir, sessionRoot, handles[0])
	if err != nil {
		t.Fatal(err)
	}
	missingWake := ""
	if !firstWakeFound {
		missingWake = handles[0]
	}
	for _, handle := range handles[1:] {
		wake := inspectWakeLock(sessionRoot, handle)
		if !wake.Exists {
			if missingWake == "" {
				missingWake = handle
			}
			continue
		}
		if wake.PID <= 0 {
			t.Fatalf("hermetic wake lock for %s has invalid pid %d", handle, wake.PID)
		}
		processes = append(processes, hermeticTmuxProcess{pid: wake.PID, role: "wake " + handle})
	}
	if requireServer && !serverFound {
		t.Fatal("hermetic tmux server disappeared before teardown")
	}
	if requireServer && missingWake != "" {
		// coop exec starts the provider only after the wake reported ready or
		// the launch gave up (superviseWakeHelper -> waitForWakeReadyWithOwner,
		// then execAgent), so a missing lock here means the wake ended, not a
		// late lock. One look is enough: dump the wake log and the pane text so
		// the failure names why the wake ended instead of hiding it behind a wait.
		t.Fatalf("hermetic tmux pane had no wake lock for %s\n%s", missingWake, hermeticWakeDiagnostics(socketDir, sessionRoot, missingWake))
	}
	if serverFound {
		beforeHermeticTmuxKillServer()
		cmd := exec.Command("tmux", "kill-server")
		cmd.Env = append(os.Environ(), "TMUX_TMPDIR="+socketDir)
		// The last pane can exit and stop tmux before kill-server, so a missing server on recheck is expected.
		if output, err := cmd.CombinedOutput(); err != nil {
			check := exec.Command("tmux", "list-panes", "-a", "-F", "#{pane_pid}")
			check.Env = cmd.Env
			if checkErr := check.Run(); checkErr == nil {
				t.Fatalf("kill hermetic tmux server: %v\n%s", err, output)
			}
		}
	}
	if err := waitForHermeticTmuxProcesses(processes, wakeProcessExitTimeout); err != nil {
		t.Fatal(err)
	}
}

func hermeticTmuxProcesses(socketDir, sessionRoot, handle string) ([]hermeticTmuxProcess, bool, bool, error) {
	cmd := exec.Command("tmux", "list-panes", "-a", "-F", "#{pane_pid}")
	cmd.Env = append(os.Environ(), "TMUX_TMPDIR="+socketDir)
	output, err := cmd.CombinedOutput()
	serverFound := err == nil
	processes := make([]hermeticTmuxProcess, 0, 2)
	if serverFound {
		for _, field := range strings.Fields(string(output)) {
			pid, parseErr := strconv.Atoi(field)
			if parseErr != nil || pid <= 0 {
				return nil, true, false, fmt.Errorf("parse hermetic tmux pane pid %q", field)
			}
			processes = append(processes, hermeticTmuxProcess{pid: pid, role: "pane"})
		}
		if len(processes) == 0 {
			return nil, true, false, fmt.Errorf("hermetic tmux server reported no panes")
		}
	}
	wake := inspectWakeLock(sessionRoot, handle)
	if wake.Exists {
		if wake.PID <= 0 {
			return nil, serverFound, true, fmt.Errorf("hermetic wake lock has invalid pid %d", wake.PID)
		}
		processes = append(processes, hermeticTmuxProcess{pid: wake.PID, role: "wake"})
	}
	return processes, serverFound, wake.Exists, nil
}

// hermeticWakeDiagnostics returns the wake log that openCoopWakeOutput writes
// for the agent and the hermetic pane's visible text, so a missing-wake-lock
// failure shows why the wake ended. The fake provider sleeps, so the pane
// outlives the wake and its last lines name the exit.
func hermeticWakeDiagnostics(socketDir, sessionRoot, handle string) string {
	var b strings.Builder
	wakeLog := filepath.Join(fsq.AgentBase(sessionRoot, handle), ".wake.log")
	data, err := os.ReadFile(wakeLog)
	if err != nil {
		fmt.Fprintf(&b, "wake log %s: %v\n", wakeLog, err)
	} else {
		fmt.Fprintf(&b, "wake log %s:\n%s\n", wakeLog, data)
	}
	cmd := exec.Command("tmux", "capture-pane", "-p")
	cmd.Env = append(os.Environ(), "TMUX_TMPDIR="+socketDir)
	pane, paneErr := cmd.CombinedOutput()
	fmt.Fprintf(&b, "tmux capture-pane (err=%v):\n%s", paneErr, pane)
	return b.String()
}

func waitForHermeticTmuxProcesses(processes []hermeticTmuxProcess, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		live := processes[:0]
		for _, process := range processes {
			if processAlive(process.pid) {
				live = append(live, process)
			}
		}
		processes = live
		if len(processes) == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			parts := make([]string, 0, len(processes))
			for _, process := range processes {
				parts = append(parts, fmt.Sprintf("%s pid %d", process.role, process.pid))
			}
			return fmt.Errorf("hermetic tmux teardown left processes alive after %s: %s", timeout, strings.Join(parts, ", "))
		}
		time.Sleep(10 * time.Millisecond)
	}
}
