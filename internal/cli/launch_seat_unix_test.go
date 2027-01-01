//go:build darwin || linux

package cli

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// exitedClaudeSeatFixture gives session demo one bound tmux seat whose program
// has exited, so a replacement reaches its trust check without a live terminal.
func exitedClaudeSeatFixture(t *testing.T) string {
	t.Helper()
	project, _ := launchCLIFixture(t, "demo")
	bin := t.TempDir()
	claudeBin := filepath.Join(bin, "claude")
	if err := os.WriteFile(claudeBin, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	deadHolder := deadSeatHolderForTest(t)
	nonce := "019c5a10-75d8-7eef-8db7-5ee77f70eabb"
	sock := filepath.Join(t.TempDir(), "tmux.sock")
	t.Setenv("TMUX", sock+",1,0")

	fakeTmux := filepath.Join(bin, "tmux")
	line := fmt.Sprintf("$1|@1|%%1|claude|%s|%s|%d|%d|1|12345|on|1000|1", nonce, nonce, self.PID, deadHolder.PID)
	if err := os.WriteFile(fakeTmux, []byte("#!/bin/sh\nprintf '%s\\n' '"+line+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	prevBackends := launchBackends
	prevAdapters := launchAdapters
	prevTerm := launchIsTerminal
	prevInput := launchInput
	t.Cleanup(func() {
		launchBackends = prevBackends
		launchAdapters = prevAdapters
		launchIsTerminal = prevTerm
		launchInput = prevInput
	})
	launchBackends = func() map[string]launch.Backend {
		return map[string]launch.Backend{launch.LauncherTMux: launch.NewTmuxBackend(fakeTmux)}
	}
	launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
		return map[string]launch.HarnessAdapter{"claude": rebootClaudeAdapter{launch.NewClaudeAdapter("claude")}}, nil
	}
	launchIsTerminal = func() bool { return true }
	launchInput = func() *bufio.Reader { return bufio.NewReader(strings.NewReader("y\n")) }

	sessionRoot := filepath.Join(project, defaultCoopRoot, "demo")
	id, err := fsq.SnapshotDeliveryRoot(sessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := fsq.OpenDeliveryRoot(sessionRoot, id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pinned.Close() }()

	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	lease, err := launch.AcquireLease(pinned, nonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("claude"); err != nil {
		t.Fatal(err)
	}
	binding := launch.BindingRecord{
		Version:          launch.BindingVersion,
		Backend:          launch.LauncherTMux,
		LaunchNonce:      nonce,
		Profile:          launch.TmuxProfile().Identity(),
		BootID:           self.BootID,
		HostIdentity:     host,
		InstanceIdentity: "tmux-socket:" + sock,
		Resources: launch.ResourceIdentitySet{
			Version: launch.ResourceSetVersion,
			Resources: []launch.ResourceIdentity{
				{OpaqueID: "tmux:v1:session:$1:demo"},
				{OpaqueID: fmt.Sprintf("tmux:v1:epoch:%d", self.PID)},
				{OpaqueID: "tmux:v1:start:1000"},
				{OpaqueID: "tmux:v1:pane:%1", Agent: "claude"},
			},
		},
	}
	if err := launch.WriteBinding(pinned, lease, binding); err != nil {
		t.Fatal(err)
	}
	ticket, err := launch.NewExecutionTicket(launch.ExecutionTicketRequest{
		Handle:             "claude",
		LaunchNonce:        nonce,
		Mode:               launch.AdapterModeMint,
		Provider:           launch.ClaudeProvider,
		ConversationID:     "019c5a10-75d8-7eef-8db7-5ee77f70eabc",
		Backend:            launch.LauncherTMux,
		Profile:            binding.Profile,
		ProjectRoot:        project,
		SessionRoot:        pinned.Base(),
		Cwd:                project,
		ProviderExecutable: claudeBin,
		AMQExecutable:      launchAMQPath(),
		TargetArgv:         []string{claudeBin, "--session-id", "019c5a10-75d8-7eef-8db7-5ee77f70eabc"},
	})
	if err != nil {
		t.Fatal(err)
	}
	ticket.RecoverExitedSeat = true
	ticket.State = launch.ExecutionAcknowledged
	ticket.Reason = "acknowledged"
	ticket.TmuxPane = &launch.TmuxSeatProcess{
		Session:     "$1",
		Window:      "@1",
		Pane:        "%1",
		LayoutNonce: nonce,
		Server:      self,
		PaneProcess: deadHolder,
		Exec:        deadHolder,
	}
	if err := launch.WriteExecutionTicket(pinned, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	return project
}

// Regression (codex-lead review of 1ea75e8f): `amq launch seat replace --json` on a
// terminal must not emit an interactive trust prompt to stdout; it must fail closed
// with a single valid JSON document reporting untrusted_config_digest.
func TestLaunchSeatReplaceJSONDoesNotPromptOnTerminal(t *testing.T) {
	exitedClaudeSeatFixture(t)

	jsonOut, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"seat", "replace", "--session", "demo", "--handle", "claude", "--json"})
	})
	if GetExitCode(err) != ExitActionRequired {
		t.Fatalf("exit=%d err=%v out=%q, want ExitActionRequired", GetExitCode(err), err, jsonOut)
	}
	if strings.Contains(jsonOut, "Trust this declaration") {
		t.Fatalf("--json wrote interactive trust prompt to stdout: %q", jsonOut)
	}
	var payload launch.SeatReplaceResult
	if decErr := json.Unmarshal([]byte(jsonOut), &payload); decErr != nil {
		t.Fatalf("stdout is not a single valid JSON object (%v): %q", decErr, jsonOut)
	}
	if payload.Reason != "untrusted_config_digest" || payload.ExitCode != ExitActionRequired || !payload.ActionRequired {
		t.Fatalf("unexpected JSON payload = %+v", payload)
	}
}

// The JSON confirmation is bound to one declaration: the owner reads trust_plan,
// and a declaration that changed after that read refuses again.
func TestLaunchSeatReplaceTrustDigestConfirmsOnlyTheReadDeclaration(t *testing.T) {
	setOptionalEnv(t, envMe, "", false) // The owner terminal has no seat pin.
	project := exitedClaudeSeatFixture(t)
	declare := func(prompt string) {
		t.Helper()
		named, input := true, func(text string) *launch.InitialInputRequest {
			sum := sha256.Sum256([]byte(text))
			return &launch.InitialInputRequest{Kind: launch.InitialInputArgument, Value: text, SHA256: "sha256:" + hex.EncodeToString(sum[:])}
		}
		data, err := launch.MarshalProjectConfig(launch.ProjectConfig{Schema: launch.ProjectConfigSchema, DefaultSession: "demo", Named: &named,
			Layout: launch.LayoutIntent{Type: launch.LayoutColumns},
			Agents: []launch.ProjectAgentConfig{{Handle: "claude", Adapter: "claude", Command: []string{"claude"}, Named: &named, ResumePolicy: launch.ResumeEnabled,
				InitialInput: input(prompt), ResumeInput: input("Read the inbox, then continue.")}}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(project, setupConfigPath), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	replace := func(extra ...string) launch.SeatReplaceResult {
		t.Helper()
		out, _, _ := captureEnvOutput(t, func() error {
			return runLaunch(append([]string{"seat", "replace", "--session", "demo", "--handle", "claude", "--json"}, extra...))
		})
		var result launch.SeatReplaceResult
		if err := json.Unmarshal([]byte(out), &result); err != nil {
			t.Fatalf("replacement output: %v: %q", err, out)
		}
		return result
	}

	declare("Build the <first> task.")
	first := replace()
	for _, want := range []string{"claude: initial_input (argument)\n    | Build the <first> task.\n",
		"claude: resume_input (argument)\n    | Read the inbox, then continue.\n", "Launch plan (" + first.TrustDigest + "):\n"} {
		if first.Reason != "untrusted_config_digest" || !strings.Contains(first.TrustPlan, want) {
			t.Fatalf("refusal %s lacks %q in trust_plan:\n%s", first.Reason, want, first.TrustPlan)
		}
	}

	declare("Build the second task.")
	stale := replace("--trust-digest", first.TrustDigest)
	if stale.Reason != "untrusted_config_digest" || stale.TrustDigest == first.TrustDigest || !strings.Contains(stale.TrustPlan, "Build the second task.") {
		t.Fatalf("digest of an earlier declaration = %+v", stale)
	}

	t.Run("agent session", func(t *testing.T) {
		t.Setenv("CLAUDE_CODE_SESSION_ID", "agent-session")
		if refused := replace("--trust-digest", stale.TrustDigest); refused.Reason != "context_mismatch" {
			t.Fatalf("agent session confirmed trust: %+v", refused)
		}
	})

	// The fixture terminal cannot start a seat, so a confirmed replacement
	// passes the trust check and stops at the terminal.
	if confirmed := replace("--trust-digest", stale.TrustDigest); confirmed.Reason == "untrusted_config_digest" || confirmed.SeatGeneration == "" {
		t.Fatalf("confirmed digest = %+v", confirmed)
	}
}

// Only the owner answers the seat replacement trust question: an agent
// session gets exit 5 before the question and saves no trust, and the owner
// terminal saves trust.
func TestLaunchSeatReplaceTrustPromptNeedsTheOwner(t *testing.T) {
	replace := func(t *testing.T) (string, error) {
		t.Helper()
		stdout, _, err := captureEnvOutput(t, func() error {
			return runLaunch([]string{"seat", "replace", "--session", "demo", "--handle", "claude"})
		})
		return stdout, err
	}

	t.Run("agent session", func(t *testing.T) {
		exitedClaudeSeatFixture(t)
		stateDir, err := launchStateDir()
		if err != nil {
			t.Fatal(err)
		}
		before := snapshotTreeDigest(t, stateDir)
		t.Setenv("CLAUDE_CODE_SESSION_ID", "agent-session")
		stdout, err := replace(t)
		// Review finding on #3079: the refusal says that saving launch trust is what it refused.
		// Seat replace reports the reason code before the message.
		if GetExitCode(err) != ExitContextMismatch || !strings.HasPrefix(err.Error(), "context_mismatch: saving launch trust: owner-proof writes require an unpinned owner terminal outside an agent session") {
			t.Fatalf("agent answer = exit %d, %v\n%s", GetExitCode(err), err, stdout)
		}
		if strings.Contains(stdout, "Trust this declaration") {
			t.Fatalf("the trust question was asked:\n%s", stdout)
		}
		if snapshotTreeDigest(t, stateDir) != before {
			t.Fatal("refused answer saved trust")
		}
	})

	// The fixture terminal cannot start a seat, so a confirmed replacement
	// passes the trust check and stops at the terminal.
	t.Run("owner terminal", func(t *testing.T) {
		setOptionalEnv(t, envMe, "", false) // The owner terminal has no seat pin.
		exitedClaudeSeatFixture(t)
		stateDir, err := launchStateDir()
		if err != nil {
			t.Fatal(err)
		}
		before := snapshotTreeDigest(t, stateDir)
		stdout, err := replace(t)
		if GetExitCode(err) == ExitContextMismatch || !strings.Contains(stdout, "Trust this declaration") || strings.Contains(stdout, "untrusted_config_digest") {
			t.Fatalf("owner answer = exit %d, %v\n%s", GetExitCode(err), err, stdout)
		}
		if snapshotTreeDigest(t, stateDir) == before {
			t.Fatalf("owner answer saved no trust:\n%s", stdout)
		}
	})
}

// Regression (codex-lead review of 988cbbcb, finding 1): default tmux tickets
// (RecoverExitedSeat=false, TmuxPane=nil) must work through the normal CLI
// checkManagedSeatRuntime callback using persisted exec identity and wake evidence
// while preserving independent ownership checks.
func TestCheckManagedSeatRuntimeDefaultTmuxTicket(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))

	root := secureTempDirForTest(t)
	if err := fsq.EnsureAgentDirs(root, "coder"); err != nil {
		t.Fatal(err)
	}
	rootID, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	convID := "019c5a10-75d8-7eef-8db7-5ee77f70eabc"
	ticket := launch.ExecutionTicket{
		Handle:          "coder",
		Backend:         launch.LauncherTMux,
		Provider:        launch.ClaudeProvider,
		SessionRoot:     root,
		SessionIdentity: rootID,
		ConversationID:  convID,
	}

	// SeatExited passes when wake is absent and no live exec identity exists.
	if _, err := checkManagedSeatRuntime(ticket, launch.SeatExited, ticket.SessionRoot); err != nil {
		t.Fatalf("default tmux SeatExited without wake/exec = %v, want nil", err)
	}
	// SeatReplacement fails closed without a verified live exec identity.
	if _, err := checkManagedSeatRuntime(ticket, launch.SeatReplacement, ticket.SessionRoot); err == nil {
		t.Fatal("default tmux SeatReplacement succeeded without exec identity")
	}

	// Publish a live exec identity record, matching wake lock, and matching Claude session file.
	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	startUnix, err := launch.ProcessStartUnix(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := harnessidentity.ExecPublish(harnessidentity.ExecRecord{
		Harness: launch.ClaudeProvider, Holder: self, StartUnix: startUnix,
		Root: root, BaseRoot: filepath.Dir(root), Session: "demo",
		Me: "coder", RootID: rootID, BaseRootID: rootID,
	}); err != nil {
		t.Fatal(err)
	}
	// Live exec identity blocks SeatExited even before wake starts.
	if _, err := checkManagedSeatRuntime(ticket, launch.SeatExited, ticket.SessionRoot); err == nil {
		t.Fatal("default tmux SeatExited succeeded while exec identity is live")
	}

	lock := validWakeResumeLockForTest()
	lock.Agent = "coder"
	lock.Root = canonicalWakeRoot(root)
	lock.PID, lock.ProcessStart, lock.BootID = self.PID, self.ProcessStart, self.BootID
	lock.ResumeOwner.PID, lock.ResumeOwner.ProcessStart, lock.ResumeOwner.BootID = self.PID, self.ProcessStart, self.BootID
	lock.ControlSocket = wakeControlSocketPath(lock.Root, lock.Agent, lock.Generation)
	writeWakeLockForTest(t, root, lock.Agent, lock)
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		return wakeProcessInfo{PID: pid, Running: true, StartToken: lock.ProcessStart, BootID: lock.BootID, Executable: lock.ImagePath, Args: []string{"amq", "wake", "--root", root, "--me", lock.Agent}}
	})
	sessionsDir := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(sessionsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	claudeState := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"procStart":%q,"cwd":%q}`, self.PID, convID, time.Unix(startUnix, 0).UTC().Format("Mon Jan _2 15:04:05 2006"), root)
	if err := os.WriteFile(filepath.Join(sessionsDir, fmt.Sprintf("%d.json", self.PID)), []byte(claudeState), 0o600); err != nil {
		t.Fatal(err)
	}

	if wake, err := checkManagedSeatRuntime(ticket, launch.SeatReplacement, ticket.SessionRoot); err != nil || wake == "" {
		t.Fatalf("default tmux SeatReplacement with matching exec/wake/session = %q, %v", wake, err)
	}

	// Fresh Path B replacements have no ConversationID to resume; matching exec + wake suffices.
	freshTicket := ticket
	freshTicket.Mode = launch.AdapterModeCapture
	freshTicket.ConversationID = ""
	if wake, err := checkManagedSeatRuntime(freshTicket, launch.SeatReplacement, freshTicket.SessionRoot); err != nil || wake == "" {
		t.Fatalf("default tmux fresh SeatReplacement with matching exec/wake = %q, %v", wake, err)
	}

	// Mismatched wake owner must be refused even on default tmux tickets.
	lock.ResumeOwner.PID++
	writeWakeLockForTest(t, root, lock.Agent, lock)
	if _, err := checkManagedSeatRuntime(ticket, launch.SeatReplacement, ticket.SessionRoot); err == nil {
		t.Fatal("default tmux SeatReplacement accepted wake owned by a different exec")
	}
	if _, err := checkManagedSeatRuntime(freshTicket, launch.SeatReplacement, freshTicket.SessionRoot); err == nil {
		t.Fatal("default tmux fresh SeatReplacement accepted wake owned by a different exec")
	}
}

// Issue #2481: recovery replaced a Pi pane before discovering that the
// bridge needed to confirm the saved conversation had never reported.
func TestExitedPiSeatRequiresBridgeBeforeRecovery(t *testing.T) {
	const id = "3b3d8b96-c4e1-4179-8039-66951ada578c"
	ticket := launch.ExecutionTicket{
		SessionRoot: secureTempDirForTest(t), Handle: "worker", Provider: launch.PiProvider,
		Backend: launch.LauncherRex, ConversationID: id, State: launch.ExecutionAcknowledged,
	}
	if err := json.Unmarshal([]byte(`{"rex_seat":{"holder":{"pid":42}}}`), &ticket); err != nil {
		t.Fatal(err)
	}
	previous := cliVersion
	cliVersion = "v0.270.0"
	t.Cleanup(func() { cliVersion = previous })
	requireRefusal := func() {
		t.Helper()
		_, err := checkManagedSeatRuntime(ticket, launch.SeatExited, ticket.SessionRoot)
		if err == nil || !strings.Contains(err.Error(), "AMQ Pi bridge") ||
			!strings.Contains(err.Error(), "pi install git:github.com/avivsinai/agent-message-queue@v0.270.0") {
			t.Fatalf("exited Pi seat without a bridge report: %v", err)
		}
	}
	requireRefusal()
	dir := filepath.Join(ticket.SessionRoot, "agents", ticket.Handle, "extensions", "pi-bridge")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	requireRefusal()
	report := fmt.Sprintf(`{"protocol":"amq:pi-bridge:v1","pid":42,"live":false,"session_id":%q}`, id)
	if err := os.WriteFile(filepath.Join(dir, "bridge.liveness"), []byte(report), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := checkManagedSeatRuntime(ticket, launch.SeatExited, ticket.SessionRoot); err != nil {
		t.Fatalf("exited Pi seat with a shutdown report: %v", err)
	}
}

// Regression (codex-lead review of c55493c7, finding 4): fresh seat operations
// and exited-seat vacancy checks must not reject non-ResumeProven providers
// such as Codex on Rex before inspecting holder and wake evidence.
func TestCheckFreshSeatRuntimeRexCodex(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := secureTempDirForTest(t)
	if err := fsq.EnsureAgentDirs(root, "coder"); err != nil {
		t.Fatal(err)
	}
	exitedTicket := launch.ExecutionTicket{
		Handle:      "coder",
		Backend:     launch.LauncherRex,
		Provider:    launch.CodexProvider,
		SessionRoot: root,
		State:       launch.ExecutionAcknowledged,
	}
	if _, err := checkManagedSeatRuntime(exitedTicket, launch.SeatExited, exitedTicket.SessionRoot); err != nil {
		t.Fatalf("checkManagedSeatRuntime exited Codex on Rex with no wake: %v", err)
	}
	if _, err := checkFreshSeatRuntime(exitedTicket, launch.SeatExited, exitedTicket.SessionRoot); err != nil {
		t.Fatalf("checkFreshSeatRuntime exited Codex on Rex with no wake: %v", err)
	}
	// Saved-conversation resume (checkManagedSeatRuntime SeatReplacement) still refuses Codex.
	if _, err := checkManagedSeatRuntime(exitedTicket, launch.SeatReplacement, exitedTicket.SessionRoot); err == nil {
		t.Fatal("checkManagedSeatRuntime SeatReplacement unexpectedly allowed non-ResumeProven Codex on Rex")
	}
	// Fresh seat replacement with wake disabled and live holder passes checkFreshSeatRuntime
	// without requiring ResumeProven, while still refusing missing holders.
	if _, err := checkFreshSeatRuntime(exitedTicket, launch.SeatReplacement, exitedTicket.SessionRoot); err == nil {
		t.Fatal("checkFreshSeatRuntime SeatReplacement unexpectedly allowed missing exec holder")
	}
	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	liveCodex := exitedTicket
	liveCodex.Backend = launch.LauncherTMux
	liveCodex.RecoverExitedSeat = true
	liveCodex.TmuxPane = &launch.TmuxSeatProcess{Exec: self}
	liveCodex.Execution = &launch.PrepareExecutionOptions{WakeMode: "disabled"}
	if wake, err := checkFreshSeatRuntime(liveCodex, launch.SeatReplacement, liveCodex.SessionRoot); err != nil || wake != "disabled" {
		t.Fatalf("checkFreshSeatRuntime live Codex wake-disabled = %q, %v", wake, err)
	}
	if _, err := checkManagedSeatRuntime(liveCodex, launch.SeatReplacement, liveCodex.SessionRoot); err == nil {
		t.Fatal("checkManagedSeatRuntime SeatReplacement unexpectedly allowed non-ResumeProven Codex")
	}

	// Regression (PR 3310 Linux CI): a matching live record must fail closed.
	// Keep it in a separate private store so the parent test still has none.
	t.Run("matching live exec record refuses", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		rootID, err := fsq.StableTreeIdentity(root)
		if err != nil {
			t.Fatal(err)
		}
		startUnix, err := launch.ProcessStartUnix(self)
		if err != nil {
			t.Fatal(err)
		}
		if err := harnessidentity.ExecPublish(harnessidentity.ExecRecord{
			Harness: launch.CodexProvider, Holder: self, StartUnix: startUnix,
			Root: root, BaseRoot: filepath.Dir(root), Session: "demo",
			Me: "coder", RootID: rootID, BaseRootID: rootID,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := checkManagedSeatRuntime(exitedTicket, launch.SeatExited, root); err == nil || !strings.Contains(err.Error(), "seat process for coder is not proven exited") {
			t.Fatalf("checkManagedSeatRuntime with a matching live exec record = %v, want exit refusal", err)
		}
	})
	if _, err := checkManagedSeatRuntime(exitedTicket, launch.SeatExited, root); err != nil {
		t.Fatalf("checkManagedSeatRuntime without exec records after isolated regression row: %v", err)
	}
}
