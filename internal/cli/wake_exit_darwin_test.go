//go:build darwin

package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	remoteClaude "github.com/avivsinai/agent-message-queue/internal/remote/claude"
)

func installWakeExitTestHooks(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	version := dialogguard.ClaudeVersion{2, 1, 358}
	if err := remoteClaude.InstallCommandHooks(home, dialogguard.ClaudeHooks(bin, dialogguard.ClaudeEventsFor(version, true))); err != nil {
		t.Fatal(err)
	}
	if check := dialogguard.CheckClaudeAt(remoteClaude.SettingsPath(home), version, true); check.State != dialogguard.OK {
		t.Fatalf("install test dialog hooks: %+v at %s", check, remoteClaude.SettingsPath(home))
	}
}

func newWakeExitTest(t *testing.T) (*wakeHoldHarness, wakeControlExitRequest) {
	t.Helper()
	return newWakeExitTestWithHooks(t, true)
}

func newWakeExitTestWithHooks(t *testing.T, installHooks bool) (*wakeHoldHarness, wakeControlExitRequest) {
	t.Helper()
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	h.cfg.harness = harness.Claude
	h.cfg.wakeOwner = &wakeOwner{PID: self.PID, ProcessStart: self.ProcessStart, BootID: self.BootID}
	h.cfg.terminalGeneration = "wake-gen"
	h.cfg.dialogSource = func(time.Time) (wakeDialogState, error) { return wakeDialogClosed, nil }
	if installHooks {
		installWakeExitTestHooks(t)
	}
	h.cfg.inspectTerminalGeneration = func() wakeLockInspection {
		return wakeLockInspection{Exists: true, Status: wakeLockValid, IdentityConfirmed: true,
			Lock: wakeLock{Generation: "wake-gen"}}
	}
	lastRead := h.now.Add(-time.Minute)
	h.cfg.inputGuard = &wakeInputGuard{
		factOwnRead: lastRead,
		sample: func() (ttyInputState, error) {
			return ttyInputState{hasLastRead: true, lastRead: lastRead}, nil
		},
	}
	request := wakeControlExitRequest{
		Operation: wakeControlExitOperation, Generation: "wake-gen", Seat: self,
		Provider: launch.ClaudeProvider, ProviderExecutable: "/bin/claude", SessionID: "claude-session",
		NotAfter: h.now.Add(time.Minute),
	}
	oldProbe, oldExecutable, oldVersion := probeClaudeSeatIdle, validateClaudeExitExecutable, probeClaudeExitVersion
	t.Cleanup(func() {
		probeClaudeSeatIdle, validateClaudeExitExecutable, probeClaudeExitVersion = oldProbe, oldExecutable, oldVersion
	})
	probeClaudeSeatIdle = func(context.Context, wakeControlExitRequest) (string, error) { return "", nil }
	validateClaudeExitExecutable = func(wakeControlExitRequest) error { return nil }
	probeClaudeExitVersion = func(context.Context, string) (dialogguard.ClaudeVersion, bool, error) {
		return dialogguard.ClaudeVersion{2, 1, 358}, true, nil
	}
	return h, request
}

func TestParseClaudeSeatIdleCapturedShapes(t *testing.T) {
	pid := 42
	request := wakeControlExitRequest{Seat: launch.HolderIdentity{PID: pid}, SessionID: "wanted"}
	for _, tc := range []struct {
		name, body, reason string
	}{
		{name: "interactive idle with background", body: `[
			{"id":"made-up-background-task","state":"completed"},
			{"pid":42,"sessionId":"wanted","kind":"interactive","status":"idle"}
		]`},
		{name: "interactive busy", body: `[{"pid":42,"sessionId":"wanted","kind":"interactive","status":"busy"}]`, reason: "seat_busy_in_turn"},
		{name: "changed session", body: `[{"pid":42,"sessionId":"other","kind":"interactive","status":"idle"}]`, reason: "stop_preconditions_unproven"},
		{name: "same session under another pid", body: `[{"pid":43,"sessionId":"wanted","kind":"interactive","status":"idle"}]`, reason: "stop_preconditions_unproven"},
		{name: "background with same numeric pid", body: `[{"pid":42,"sessionId":"wanted","kind":"background","status":"idle"}]`, reason: "stop_preconditions_unproven"},
		{name: "duplicate exact seat", body: `[
			{"pid":42,"sessionId":"wanted","kind":"interactive","status":"idle"},
			{"pid":42,"sessionId":"wanted","kind":"interactive","status":"idle"}
		]`, reason: "stop_preconditions_unproven"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reason, err := parseClaudeSeatIdle([]byte(tc.body), request)
			if reason != tc.reason || (tc.reason == "") != (err == nil) {
				t.Fatalf("reason=%q err=%v, want %q", reason, err, tc.reason)
			}
		})
	}
}

func TestDarwinWakeExitControlForwardsExactRequest(t *testing.T) {
	root, agent, owner, lock, _ := testDarwinWakeRestartControlLock(t)
	agentDir, err := openWakeAgentDir(root, agent)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = agentDir.Close() }()
	requests := make(chan wakeHealthRequest)
	cleanup, _, _, err := startWakeControlListenerInDirWithRestart(agentDir, root, agent, lock, nil, requests)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	go func() {
		request := <-requests
		request.exitReply <- wakeControlExitResponse{Generation: request.exit.Generation, Outcome: wakeExitReady}
	}()
	request := wakeControlExitRequest{
		Operation: wakeControlExitOperation, Generation: lock.Generation,
		Seat:     launch.HolderIdentity{PID: owner.PID, ProcessStart: owner.ProcessStart, BootID: owner.BootID},
		Provider: launch.ClaudeProvider, ProviderExecutable: "/bin/claude", SessionID: "session",
		NotAfter: time.Now().Add(2 * time.Second),
	}
	reason, err := requestWakeSeatExit(root, agent, request)
	if err != nil || reason != "" {
		t.Fatalf("reason=%q err=%v", reason, err)
	}
}

func TestDarwinWakeExitControlLetsLoopRejectStaleGeneration(t *testing.T) {
	root, agent, owner, lock, _ := testDarwinWakeRestartControlLock(t)
	agentDir, err := openWakeAgentDir(root, agent)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = agentDir.Close() }()
	request := wakeControlExitRequest{
		Operation: wakeControlExitOperation, Generation: lock.Generation + "-stale",
		Seat:     launch.HolderIdentity{PID: owner.PID, ProcessStart: owner.ProcessStart, BootID: owner.BootID},
		Provider: launch.ClaudeProvider, ProviderExecutable: "/bin/claude", SessionID: "session",
		NotAfter: time.Now().Add(time.Second),
	}
	lock.ControlSocket = wakeControlSocketPath(root, agent, request.Generation)
	writeWakeLockForTest(t, root, agent, lock)
	requests := make(chan wakeHealthRequest)
	cleanup, _, _, err := startWakeControlListenerInDirWithRestart(agentDir, root, agent, lock, nil, requests)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	go func() {
		request := <-requests
		request.exitReply <- wakeControlExitResponse{Generation: request.exit.Generation, Outcome: wakeExitRefused,
			Reason: "stale_epoch", Detail: "seat codex: generation changed"}
	}()
	reason, err := requestWakeSeatExit(root, agent, request)
	if err == nil || reason != "stale_epoch" || !strings.Contains(err.Error(), agent) {
		t.Fatalf("reason=%q err=%v", reason, err)
	}
}

// Review finding: a reply for another generation is invalid, even on the same socket.
func TestDarwinWakeExitClientRejectsReplyGeneration(t *testing.T) {
	root, agent, owner, lock, _ := testDarwinWakeRestartControlLock(t)
	agentDir, err := openWakeAgentDir(root, agent)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = agentDir.Close() }()
	requests := make(chan wakeHealthRequest)
	cleanup, _, _, err := startWakeControlListenerInDirWithRestart(agentDir, root, agent, lock, nil, requests)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	go func() {
		request := <-requests
		request.exitReply <- wakeControlExitResponse{Generation: request.exit.Generation + "-other", Outcome: wakeExitReady}
	}()
	request := wakeControlExitRequest{
		Operation: wakeControlExitOperation, Generation: lock.Generation,
		Seat:     launch.HolderIdentity{PID: owner.PID, ProcessStart: owner.ProcessStart, BootID: owner.BootID},
		Provider: launch.ClaudeProvider, ProviderExecutable: "/bin/claude", SessionID: "session",
		NotAfter: time.Now().Add(time.Second),
	}
	reason, err := requestWakeSeatExit(root, agent, request)
	if err == nil || reason != "stop_indeterminate" || !strings.Contains(err.Error(), "invalid exit response") {
		t.Fatalf("reason=%q err=%v", reason, err)
	}
}

func TestDarwinWakeExitControlWaitsForAcceptedLoopReply(t *testing.T) {
	root, agent, owner, lock, _ := testDarwinWakeRestartControlLock(t)
	agentDir, err := openWakeAgentDir(root, agent)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = agentDir.Close() }()
	requests := make(chan wakeHealthRequest)
	cleanup, _, _, err := startWakeControlListenerInDirWithRestart(agentDir, root, agent, lock, nil, requests)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	go func() {
		request := <-requests
		time.Sleep(100 * time.Millisecond)
		request.exitReply <- wakeControlExitResponse{Generation: request.exit.Generation, Outcome: wakeExitReady}
	}()
	request := wakeControlExitRequest{
		Operation: wakeControlExitOperation, Generation: lock.Generation,
		Seat:     launch.HolderIdentity{PID: owner.PID, ProcessStart: owner.ProcessStart, BootID: owner.BootID},
		Provider: launch.ClaudeProvider, ProviderExecutable: "/bin/claude", SessionID: "session",
		NotAfter: time.Now().Add(40 * time.Millisecond),
	}
	reason, err := requestWakeSeatExit(root, agent, request)
	if err != nil || reason != "" {
		t.Fatalf("accepted loop reply raced a second deadline: reason=%q err=%v", reason, err)
	}
}

// Review finding: a lost loop reply must not leave close waiting forever.
func TestDarwinWakeExitClientBackstop(t *testing.T) {
	root, agent, owner, lock, _ := testDarwinWakeRestartControlLock(t)
	agentDir, err := openWakeAgentDir(root, agent)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = agentDir.Close() }()
	requests := make(chan wakeHealthRequest)
	cleanup, _, _, err := startWakeControlListenerInDirWithRestart(agentDir, root, agent, lock, nil, requests)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	release := make(chan struct{})
	defer close(release)
	go func() {
		request := <-requests
		<-release
		request.exitReply <- wakeControlExitResponse{Generation: request.exit.Generation, Outcome: wakeExitReady}
	}()
	request := wakeControlExitRequest{
		Operation: wakeControlExitOperation, Generation: lock.Generation,
		Seat:     launch.HolderIdentity{PID: owner.PID, ProcessStart: owner.ProcessStart, BootID: owner.BootID},
		Provider: launch.ClaudeProvider, ProviderExecutable: "/bin/claude", SessionID: "session",
		NotAfter: time.Now().Add(40 * time.Millisecond),
	}
	oldBackstop := wakeExitReplyBackstop
	wakeExitReplyBackstop = 50 * time.Millisecond
	t.Cleanup(func() { wakeExitReplyBackstop = oldBackstop })
	type reply struct {
		reason string
		err    error
	}
	done := make(chan reply, 1)
	started := time.Now()
	go func() {
		reason, err := requestWakeSeatExit(root, agent, request)
		done <- reply{reason: reason, err: err}
	}()
	var got reply
	select {
	case got = <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("exit client exceeded its own backstop time limit")
	}
	elapsed := time.Since(started)
	if got.err == nil || got.reason != "stop_indeterminate" || elapsed < 40*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("reason=%q err=%v elapsed=%s", got.reason, got.err, elapsed)
	}
}

// Review finding: a Claude child holding the output pipe must not outlive the probe deadline.
func TestClaudeSeatIdleProbeBoundsChildOutput(t *testing.T) {
	script := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 30 &\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	started := time.Now()
	reason, err := probeClaudeSeatIdle(ctx, wakeControlExitRequest{ProviderExecutable: script})
	if err == nil || reason != "stop_preconditions_unproven" || time.Since(started) > 3*time.Second {
		t.Fatalf("reason=%q err=%v elapsed=%s", reason, err, time.Since(started))
	}
}

func TestWakeSeatExitPreflightIsReadOnly(t *testing.T) {
	h, request := newWakeExitTest(t)
	response := serveWakeSeatExit(h.cfg, request)
	if response.Outcome != wakeExitReady || len(h.injected) != 0 {
		t.Fatalf("response=%+v writes=%q", response, h.injected)
	}
}

// Review finding: the version probe must use the exit request deadline.
func TestWakeSeatExitVersionProbeUsesRequestDeadline(t *testing.T) {
	h, request := newWakeExitTest(t)
	var deadline time.Time
	executable := ""
	probeClaudeExitVersion = func(ctx context.Context, path string) (dialogguard.ClaudeVersion, bool, error) {
		deadline, _ = ctx.Deadline()
		executable = path
		return dialogguard.ClaudeVersion{2, 1, 358}, true, nil
	}
	response := serveWakeSeatExit(h.cfg, request)
	if response.Outcome != wakeExitReady || !deadline.Equal(request.NotAfter) || executable != request.ProviderExecutable {
		t.Fatalf("response=%+v deadline=%s executable=%q", response, deadline, executable)
	}
}

// Review finding: the unstubbed CLI probe must use the seat path, not PATH.
func TestWakeSeatExitDefaultVersionProbeUsesExactPath(t *testing.T) {
	seat := writeExecutableScriptForTest(t, "seat-claude", "#!/bin/sh\necho '2.1.50 (Claude Code)'\n")
	pathDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(pathDir, "claude"), []byte("#!/bin/sh\necho '1.0.0 (Claude Code)'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", pathDir)
	version, known, err := probeClaudeExitVersion(context.Background(), seat)
	if err != nil || !known || version != (dialogguard.ClaudeVersion{2, 1, 50}) {
		t.Fatalf("version=%v known=%v err=%v", version, known, err)
	}
}

// Review finding: a failed version probe refuses instead of passing hook checks.
func TestWakeSeatExitVersionProbeErrorRefuses(t *testing.T) {
	h, request := newWakeExitTest(t)
	probeClaudeExitVersion = func(context.Context, string) (dialogguard.ClaudeVersion, bool, error) {
		return dialogguard.ClaudeVersion{}, false, errors.New("version probe failed")
	}
	response := serveWakeSeatExit(h.cfg, request)
	if response.Outcome != wakeExitRefused || response.Reason != "stop_preconditions_unproven" ||
		!strings.Contains(response.Detail, "claude's version is unavailable") || len(h.injected) != 0 {
		t.Fatalf("response=%+v writes=%q", response, h.injected)
	}
}

func TestWakeSeatExitWithoutOwnDoorbellRefuses(t *testing.T) {
	h, request := newWakeExitTest(t)
	h.cfg.inputGuard.factOwnRead = time.Time{}
	response := serveWakeSeatExit(h.cfg, request)
	if response.Reason != "seat_dirty_editor" || len(h.injected) != 0 {
		t.Fatalf("response=%+v writes=%q", response, h.injected)
	}
}

func TestWakeSeatExitFocusReadRefusesWithExactRemedy(t *testing.T) {
	h, request := newWakeExitTest(t)
	lastRead := h.now.Add(-time.Minute)
	h.cfg.inputGuard.factOwnRead = lastRead.Add(-time.Second)
	h.cfg.inputGuard.sample = func() (ttyInputState, error) {
		return ttyInputState{hasLastRead: true, lastRead: lastRead}, nil
	}
	response := serveWakeSeatExit(h.cfg, request)
	want := "AMQ cannot prove that the input box of codex is empty. Press Ctrl-C in it or exit it yourself."
	if response.Outcome != wakeExitRefused || response.Reason != "seat_dirty_editor" || response.Detail != want || len(h.injected) != 0 {
		t.Fatalf("response=%+v writes=%q, want exact draft refusal", response, h.injected)
	}
}

// Review finding: the wake loop must route exit requests to the read-only preflight.
func TestWakeLoopRoutesExitPreflight(t *testing.T) {
	h, request := newWakeExitTest(t)
	stop := make(chan struct{})
	h.cfg.controlStop = stop
	requests := make(chan wakeHealthRequest)
	h.cfg.healthRequests = requests
	loop := &wakeLoop{cfg: *h.cfg, inboxNew: fsq.AgentInboxNew(h.root, "codex"), watcher: idleWakeEventWatcher{},
		preconditionCheck: func(*wakeConfig) error { return nil }}
	t.Cleanup(loop.stopTimers)
	done := make(chan error, 1)
	go func() { done <- loop.run(nil, nil) }()
	reply := make(chan wakeControlExitResponse, 1)
	requests <- wakeHealthRequest{exit: &request, exitReply: reply}
	var response wakeControlExitResponse
	select {
	case response = <-reply:
	case <-time.After(2 * time.Second):
		t.Fatal("wake loop did not answer the exit request")
	}
	close(stop)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("wake loop did not stop")
	}
	if response.Outcome != wakeExitReady || len(h.injected) != 0 {
		t.Fatalf("response=%+v writes=%q", response, h.injected)
	}
}

// Review finding: every safety rule needs a row that fails when that rule is removed.
func TestWakeSeatExitRefusalsNameSeatAndWriteNothing(t *testing.T) {
	installWakeExitTestHooks(t)
	for _, tc := range []struct {
		name   string
		reason string
		setup  func(*testing.T, *wakeHoldHarness, *wakeControlExitRequest)
	}{
		{name: "busy", reason: "seat_busy_in_turn", setup: func(_ *testing.T, _ *wakeHoldHarness, _ *wakeControlExitRequest) {
			probeClaudeSeatIdle = func(context.Context, wakeControlExitRequest) (string, error) {
				return "seat_busy_in_turn", errors.New("claude reports that the seat is busy")
			}
		}},
		{name: "dialog open", reason: "seat_waits_on_dialog", setup: func(_ *testing.T, h *wakeHoldHarness, _ *wakeControlExitRequest) {
			h.cfg.dialogSource = func(time.Time) (wakeDialogState, error) { return wakeDialogOpen, nil }
		}},
		{name: "hooks not installed", reason: "stop_preconditions_unproven", setup: func(t *testing.T, _ *wakeHoldHarness, _ *wakeControlExitRequest) {
			t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
		}},
		{name: "pid reused", reason: "stale_epoch", setup: func(_ *testing.T, h *wakeHoldHarness, request *wakeControlExitRequest) {
			request.Seat.ProcessStart = "reused-process-start"
			h.cfg.wakeOwner.ProcessStart = request.Seat.ProcessStart
		}},
		{name: "loop owner changed", reason: "stale_epoch", setup: func(_ *testing.T, h *wakeHoldHarness, _ *wakeControlExitRequest) {
			h.cfg.wakeOwner.PID++
		}},
		{name: "owner process start changed", reason: "stale_epoch", setup: func(_ *testing.T, h *wakeHoldHarness, _ *wakeControlExitRequest) {
			h.cfg.wakeOwner.ProcessStart = "different-start"
		}},
		{name: "owner boot changed", reason: "stale_epoch", setup: func(_ *testing.T, h *wakeHoldHarness, _ *wakeControlExitRequest) {
			h.cfg.wakeOwner.BootID = "different-boot"
		}},
		{name: "terminal lock missing", reason: "stale_epoch", setup: func(_ *testing.T, h *wakeHoldHarness, _ *wakeControlExitRequest) {
			h.cfg.inspectTerminalGeneration = func() wakeLockInspection { return wakeLockInspection{} }
		}},
		{name: "terminal identity unconfirmed", reason: "stale_epoch", setup: func(_ *testing.T, h *wakeHoldHarness, _ *wakeControlExitRequest) {
			h.cfg.inspectTerminalGeneration = func() wakeLockInspection {
				return wakeLockInspection{Exists: true, Status: wakeLockValid, Lock: wakeLock{Generation: "wake-gen"}}
			}
		}},
		{name: "terminal status invalid", reason: "stale_epoch", setup: func(_ *testing.T, h *wakeHoldHarness, _ *wakeControlExitRequest) {
			h.cfg.inspectTerminalGeneration = func() wakeLockInspection {
				return wakeLockInspection{Exists: true, Status: wakeLockStale, IdentityConfirmed: true, Lock: wakeLock{Generation: "wake-gen"}}
			}
		}},
		{name: "lock generation changed", reason: "stale_epoch", setup: func(_ *testing.T, h *wakeHoldHarness, _ *wakeControlExitRequest) {
			h.cfg.inspectTerminalGeneration = func() wakeLockInspection {
				return wakeLockInspection{Exists: true, Status: wakeLockValid, IdentityConfirmed: true, Lock: wakeLock{Generation: "other"}}
			}
		}},
		{name: "wake generation changed", reason: "stale_epoch", setup: func(_ *testing.T, h *wakeHoldHarness, _ *wakeControlExitRequest) {
			h.cfg.terminalGeneration = "other"
		}},
		{name: "generation cannot be inspected", reason: "stop_preconditions_unproven", setup: func(_ *testing.T, h *wakeHoldHarness, _ *wakeControlExitRequest) {
			h.cfg.inspectTerminalGeneration = nil
		}},
		{name: "empty session", reason: "stop_preconditions_unproven", setup: func(_ *testing.T, _ *wakeHoldHarness, request *wakeControlExitRequest) {
			request.SessionID = ""
		}},
		{name: "unsupported provider", reason: "stop_preconditions_unproven", setup: func(_ *testing.T, _ *wakeHoldHarness, request *wakeControlExitRequest) {
			request.Provider = launch.PiProvider
		}},
		{name: "wake harness changed", reason: "stop_preconditions_unproven", setup: func(_ *testing.T, h *wakeHoldHarness, _ *wakeControlExitRequest) {
			h.cfg.harness = harness.Codex
		}},
		{name: "relative executable", reason: "stop_preconditions_unproven", setup: func(_ *testing.T, _ *wakeHoldHarness, request *wakeControlExitRequest) {
			request.ProviderExecutable = "claude"
		}},
		{name: "executable identity changed", reason: "stop_preconditions_unproven", setup: func(_ *testing.T, _ *wakeHoldHarness, _ *wakeControlExitRequest) {
			validateClaudeExitExecutable = func(wakeControlExitRequest) error { return errors.New("changed") }
		}},
		{name: "attended", reason: "stop_preconditions_unproven", setup: func(_ *testing.T, h *wakeHoldHarness, _ *wakeControlExitRequest) {
			h.cfg.settings.attended = true
		}},
		{name: "inject via", reason: "stop_preconditions_unproven", setup: func(_ *testing.T, h *wakeHoldHarness, _ *wakeControlExitRequest) {
			h.cfg.injectVia = "tmux"
		}},
		{name: "inject via hook", reason: "stop_preconditions_unproven", setup: func(_ *testing.T, h *wakeHoldHarness, _ *wakeControlExitRequest) {
			h.cfg.injectViaHook = func(string) (string, error) { return "", nil }
		}},
		{name: "unsupported inject mode", reason: "stop_preconditions_unproven", setup: func(_ *testing.T, h *wakeHoldHarness, _ *wakeControlExitRequest) {
			h.cfg.injectMode = wakeInjectModeNone
		}},
		{name: "deadline", reason: "stop_timed_out", setup: func(_ *testing.T, h *wakeHoldHarness, request *wakeControlExitRequest) {
			request.NotAfter = h.now
		}},
		{name: "pending terminal input", reason: "seat_dirty_editor", setup: func(_ *testing.T, h *wakeHoldHarness, _ *wakeControlExitRequest) {
			h.cfg.inputDelivery.phase = wakeInputPayloadPending
		}},
		{name: "pending doorbell", reason: "seat_dirty_editor", setup: func(_ *testing.T, h *wakeHoldHarness, _ *wakeControlExitRequest) {
			h.cfg.doorbell.phase = wakeDoorbellRetrying
		}},
		{name: "typing owner command", reason: "seat_dirty_editor", setup: func(_ *testing.T, h *wakeHoldHarness, _ *wakeControlExitRequest) {
			h.cfg.commands = &wakeCommands{}
			h.cfg.commands.typing.ID = "owner-command"
		}},
		{name: "input recovery", reason: "seat_dirty_editor", setup: func(_ *testing.T, h *wakeHoldHarness, _ *wakeControlExitRequest) {
			h.cfg.inputRecoveryRequired = true
		}},
		{name: "unusable read time", reason: "stop_preconditions_unproven", setup: func(_ *testing.T, h *wakeHoldHarness, _ *wakeControlExitRequest) {
			h.cfg.inputGuard.sample = func() (ttyInputState, error) { return ttyInputState{}, errors.New("no read time") }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, request := newWakeExitTestWithHooks(t, false)
			tc.setup(t, h, &request)
			response := serveWakeSeatExit(h.cfg, request)
			if response.Outcome != wakeExitRefused || response.Reason != tc.reason || len(h.injected) != 0 {
				t.Fatalf("response=%+v writes=%q", response, h.injected)
			}
			if response.Detail == "" || !strings.Contains(response.Detail, "codex") {
				t.Fatalf("refusal does not name the seat: %+v", response)
			}
		})
	}
}
