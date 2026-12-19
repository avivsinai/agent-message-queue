//go:build !windows

package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/presence"
	"github.com/avivsinai/agent-message-queue/internal/roster"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

func seatAddIsolatedEnv(base []string) []string {
	out := make([]string, 0, len(base))
	for _, entry := range base {
		name, _, _ := strings.Cut(entry, "=")
		if name == "TERM_PROGRAM" || name == "TMUX" || name == "TMUX_PANE" ||
			strings.HasPrefix(name, "GHOSTTY_") || strings.HasPrefix(name, "CMUX_") || strings.HasPrefix(name, "REX_") {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func guardSeatAddHostExecutables(t *testing.T, binDir string) {
	t.Helper()
	for _, name := range []string{"osascript", "cmux", "rex"} {
		path, err := exec.LookPath(name)
		if err != nil || path != filepath.Join(binDir, name) {
			t.Fatalf("%s resolves to %q, want the test fake in %s", name, path, binDir)
		}
		if output, err := exec.Command(path, "--version").CombinedOutput(); err == nil {
			t.Fatalf("host %s fake unexpectedly succeeded: %s", name, output)
		}
	}
}

func trustSeatAddDryRun(t *testing.T, binary, project, sessionRoot, xdgState string, env []string, args ...string) {
	t.Helper()
	dryArgs := append(append([]string(nil), args...), "--dry-run", "--json")
	output, stderr, runErr := runRealAMQStreams(t, binary, project, env, dryArgs...)
	var preview struct {
		Digest string `json:"declaration_digest"`
	}
	if err := json.Unmarshal(output, &preview); err != nil || preview.Digest == "" {
		t.Fatalf("seat add dry-run = %s, stderr=%s, error=%v, decode=%v", output, stderr, runErr, err)
	}
	store, err := launch.OpenSessionTrustStore(filepath.Join(xdgState, "amq"), project, "", sessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Replace(launch.TrustRecord{SemanticDigest: preview.Digest}); err != nil {
		t.Fatal(err)
	}
}

func waitForSeatAddHookEvidence(t *testing.T, sessionRoot, handle, providerLog string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		status, statusErr := presence.Read(sessionRoot, handle)
		if statusErr == nil && status.HookActivity != nil && status.HookActivity.State == "running" {
			wake := inspectWakeLock(sessionRoot, handle)
			if wake.Exists && wake.Status == wakeLockValid && wake.IdentityConfirmed && wake.Process.Running {
				return
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	wake := inspectWakeLock(sessionRoot, handle)
	status, statusErr := presence.Read(sessionRoot, handle)
	logData, _ := os.ReadFile(providerLog)
	t.Fatalf("wake = %+v; seat status = %+v, %v; provider log:\n%s", wake, status, statusErr, logData)
}

func TestLaunchSeatAddRealTmuxDirectAndRoleHooks(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the real amq binary")
	}
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	testenv.LeaveCallerTmux(t)
	repo, err := cliTestRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	amqBinary := filepath.Join(binDir, "amq")
	buildTestAMQ(t, repo, amqBinary)
	project := t.TempDir()
	providerLog := filepath.Join(t.TempDir(), "provider.log")
	provider := fmt.Sprintf(`#!/bin/sh
set -eu
if [ "${1-}" = --version ]; then echo '1.0.0 (Claude Code)'; exit 0; fi
if [ "${1-}" = --help ]; then echo '--session-id <uuid> --resume [value]'; exit 0; fi
session_id=""
while [ "$#" -gt 0 ]; do
  if [ "$1" = --session-id ]; then session_id="$2"; shift 2; continue; fi
  shift
done
printf '%%s %%s\n' "$AM_ME" "$session_id" >> %s
printf '{"session_id":"%%s","hook_event_name":"SessionStart","source":"startup"}' "$session_id" | %s --no-update-check coop hook session-start >> %s 2>&1
printf '{"session_id":"%%s","hook_event_name":"UserPromptSubmit","prompt":"work"}' "$session_id" | /bin/sh -c '%s --no-update-check coop hook seat-status --host-pid "$PPID" >> %s 2>&1'
exec /bin/sleep 60
`, shellQuoteArg(providerLog), shellQuoteArg(amqBinary), shellQuoteArg(providerLog), shellQuoteArg(amqBinary), shellQuoteArg(providerLog))
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte(provider), 0o700); err != nil {
		t.Fatal(err)
	}
	// A wrong launcher selection must fail instead of touching a host terminal.
	for _, name := range []string{"osascript", "cmux", "rex"} {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte("#!/bin/sh\necho 'host terminal access is forbidden in this test' >&2\nexit 97\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	guardSeatAddHostExecutables(t, binDir)
	if err := os.WriteFile(filepath.Join(project, ".amqrc"), []byte(`{"root":".agent-mail"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(project, ".amq", "roles"), 0o700); err != nil {
		t.Fatal(err)
	}
	role := `{"schema":1,"command":["claude","--model","role-model"]}`
	if err := os.WriteFile(filepath.Join(project, ".amq", "roles", "reviewer.json"), []byte(role), 0o600); err != nil {
		t.Fatal(err)
	}
	config := launch.ProjectConfig{Schema: launch.ProjectConfigSchema, DefaultSession: "collab", Layout: launch.LayoutIntent{Type: launch.LayoutColumns}, Agents: []launch.ProjectAgentConfig{{Handle: "claude", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: launch.ResumeEnabled}}}
	data, err := launch.MarshalProjectConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, setupConfigPath), data, 0o600); err != nil {
		t.Fatal(err)
	}
	local, err := launch.MarshalLocalConfig(launch.LocalConfig{Schema: launch.LocalConfigSchema, LauncherPreference: []string{launch.LauncherTMux, launch.LauncherCommands}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, setupLocalConfigPath), local, 0o600); err != nil {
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
	socketDir, err := os.MkdirTemp("/tmp", "amq-seat-add-tmux-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	xdgState := t.TempDir()
	env := append(seatAddIsolatedEnv(os.Environ()), "HOME="+t.TempDir(), "XDG_STATE_HOME="+xdgState, "TMUX_TMPDIR="+socketDir, "PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"), "AMQ_NO_UPDATE_CHECK=1")
	serverRunning := false
	t.Cleanup(func() { stopHermeticTmuxServer(t, socketDir, sessionRoot, "claude", serverRunning) })
	preview, previewErr, previewRunErr := runRealAMQStreams(t, amqBinary, project, env, "launch", "--launcher", "tmux", "--dry-run", "--json")
	var initial struct {
		Digest string `json:"semantic_digest"`
	}
	if err := json.Unmarshal(preview, &initial); err != nil || initial.Digest == "" {
		t.Fatalf("initial dry-run = %s, stderr=%s, error=%v, decode=%v", preview, previewErr, previewRunErr, err)
	}
	store, err := launch.OpenSessionTrustStore(filepath.Join(xdgState, "amq"), project, "", sessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Replace(launch.TrustRecord{SemanticDigest: initial.Digest}); err != nil {
		t.Fatal(err)
	}
	first := runRealAMQ(t, amqBinary, project, env, "launch", "--launcher", "tmux", "--json")
	serverRunning = true
	var launched launch.ReconcileResult
	if err := json.Unmarshal(first, &launched); err != nil || launched.AggregateCode != 0 {
		t.Fatalf("initial launch = %s, decode=%v", first, err)
	}
	waitForProviderLog(t, providerLog, socketDir, "claude ")
	waitForHermeticWakeLock(t, socketDir, sessionRoot, "claude")
	identity, err := fsq.SnapshotDeliveryRoot(sessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(sessionRoot, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	conversation, err := launch.LoadConversation(root, "claude")
	if err != nil || conversation.State != launch.CaptureReady || conversation.Identity.ID == "" {
		ticket, ticketErr := launch.LoadExecutionTicket(root, "claude")
		t.Fatalf("initial conversation = %+v, %v; ticket=%+v, %v", conversation, err, ticket, ticketErr)
	}

	for _, tc := range []struct {
		handle, kind, evidence string
	}{
		{handle: "worker", kind: "--adapter", evidence: "worker "},
		{handle: "reviewer", kind: "--role", evidence: "reviewer "},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			args := []string{"launch", "seat", "add", "--session", "collab", "--handle", tc.handle, tc.kind}
			if tc.kind == "--adapter" {
				args = append(args, "claude")
			} else {
				args = append(args, "reviewer")
			}
			trustSeatAddDryRun(t, amqBinary, project, sessionRoot, xdgState, env, args...)
			output := runRealAMQ(t, amqBinary, project, env, append(args, "--json")...)
			var result launchSeatAddResult
			if err := json.Unmarshal(output, &result); err != nil || result.ExitCode != 0 || !result.DeclarationWritten {
				t.Fatalf("seat add = %s, decode=%v", output, err)
			}
			waitForProviderLog(t, providerLog, socketDir, tc.evidence)
			waitForHermeticWakeLock(t, socketDir, sessionRoot, tc.handle)
			waitForSeatAddHookEvidence(t, sessionRoot, tc.handle, providerLog)
			if tc.kind == "--adapter" {
				retryOutput := runRealAMQ(t, amqBinary, project, env, append(args, "--json")...)
				var retry launchSeatAddResult
				if err := json.Unmarshal(retryOutput, &retry); err != nil || retry.ExitCode != 0 || retry.Outcome != string(launch.OutcomeNoAction) || retry.DeclarationWritten {
					t.Fatalf("identical retry = %s, decode=%v", retryOutput, err)
				}
				declaration, err := os.ReadFile(filepath.Join(project, setupConfigPath))
				if err != nil || strings.Count(string(declaration), `"handle":"worker"`) != 1 {
					t.Fatalf("retry declaration = %s, %v", declaration, err)
				}
			}
		})
	}
	testSeatAddRealTmuxJournalRetry(t, amqBinary, project, sessionRoot, xdgState, env, root, providerLog, socketDir)
}

func testSeatAddRealTmuxJournalRetry(t *testing.T, amqBinary, project, sessionRoot, xdgState string, env []string, root *fsq.DeliveryRoot, providerLog, socketDir string) {
	t.Helper()
	args := []string{"launch", "seat", "add", "--session", "collab", "--handle", "crashworker", "--adapter", "claude"}
	trustSeatAddDryRun(t, amqBinary, project, sessionRoot, xdgState, env, args...)
	t.Chdir(project)
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			t.Setenv(key, value)
		}
	}
	for _, key := range []string{envRoot, envBaseRoot, envRootID, envBaseRootID, envSession, envGlobalRoot, envMe} {
		previous, present := os.LookupEnv(key)
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if present {
				_ = os.Setenv(key, previous)
			}
		})
	}
	previousBackends, previousAdapters := launchBackends, launchAdapters
	previousPath, previousTerminal := launchAMQPath, launchIsTerminal
	previousHostIdentity := launchHostIdentity
	t.Cleanup(func() {
		launchBackends, launchAdapters = previousBackends, previousAdapters
		launchAMQPath, launchIsTerminal = previousPath, previousTerminal
		launchHostIdentity = previousHostIdentity
		seatAddReconcileCrashHook = nil
	})
	launchBackends = func() map[string]launch.Backend {
		return map[string]launch.Backend{launch.LauncherTMux: launch.NewTmuxBackend("tmux")}
	}
	launchAdapters = defaultLaunchAdapters
	launchAMQPath = func() string { return amqBinary }
	launchIsTerminal = func() bool { return false }
	launchHostIdentity = launch.RequestHostIdentity
	seatAddReconcileCrashHook = func(stage string) error {
		if stage == "journal_written" {
			return errors.New("injected crash after journal write")
		}
		return nil
	}
	options := launchSeatAddOptions{session: "collab", handle: "crashworker", adapter: "claude", json: true}
	first, firstErr := executeLaunchSeatAdd(options)
	if firstErr == nil || !first.DeclarationWritten || first.RetryCommand == "" {
		t.Fatalf("journal crash result = %+v, error=%v", first, firstErr)
	}
	journal, err := launch.LoadJournal(root)
	if err != nil {
		t.Fatalf("join journal missing after crash: %v", err)
	}
	seatAddReconcileCrashHook = nil
	second, secondErr := executeLaunchSeatAdd(options)
	if secondErr != nil || second.ExitCode != 0 || second.DeclarationWritten || second.Reason == "launch_lease_unavailable" {
		host, _ := launchHostname()
		t.Fatalf("journal retry result = %+v, error=%v, journal host=%q request host=%q", second, secondErr, journal.HostIdentity, launchHostIdentity(host))
	}
	if _, err := launch.LoadJournal(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("join journal remains after recovery: %v", err)
	}
	registration := roster.ClassifyAt(roster.For(sessionRoot, filepath.Dir(sessionRoot)), sessionRoot, "crashworker")
	if registration.Status != roster.Declared {
		t.Fatalf("crashworker registration = %+v", registration)
	}
	waitForProviderLog(t, providerLog, socketDir, "crashworker ")
	waitForHermeticWakeLock(t, socketDir, sessionRoot, "crashworker")
	waitForSeatAddHookEvidence(t, sessionRoot, "crashworker", providerLog)
}
