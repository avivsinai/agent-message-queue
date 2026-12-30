//go:build darwin

package cli

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func newWakeExitTest(t *testing.T) (*wakeHoldHarness, wakeControlExitRequest) {
	t.Helper()
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	h.cfg.harness = harness.Claude
	h.cfg.wakeOwner = &wakeOwner{PID: self.PID, ProcessStart: self.ProcessStart, BootID: self.BootID}
	h.cfg.terminalGeneration = "wake-gen"
	h.cfg.inspectTerminalGeneration = func() wakeLockInspection {
		return wakeLockInspection{Exists: true, Status: wakeLockValid, IdentityConfirmed: true,
			Lock: wakeLock{Generation: "wake-gen"}}
	}
	lastRead := h.now.Add(-time.Minute)
	h.cfg.inputGuard = &wakeInputGuard{
		lastOwnRead: lastRead,
		sample: func() (ttyInputState, error) {
			return ttyInputState{hasLastRead: true, lastRead: lastRead}, nil
		},
	}
	request := wakeControlExitRequest{
		Operation: wakeControlExitOperation, Generation: "wake-gen", Seat: self,
		Provider: launch.ClaudeProvider, ProviderExecutable: "/bin/claude", SessionID: "claude-session",
		NotAfter: h.now.Add(time.Minute),
	}
	oldProbe, oldHooks, oldExecutable := probeClaudeSeatIdle, checkClaudeExitHooks, validateClaudeExitExecutable
	t.Cleanup(func() {
		probeClaudeSeatIdle, checkClaudeExitHooks, validateClaudeExitExecutable = oldProbe, oldHooks, oldExecutable
	})
	probeClaudeSeatIdle = func(context.Context, wakeControlExitRequest) (string, error) { return "", nil }
	checkClaudeExitHooks = func(*wakeConfig, wakeControlExitRequest) (string, error) { return "", nil }
	validateClaudeExitExecutable = func(wakeControlExitRequest) error { return nil }
	return h, request
}

func TestParseClaudeSeatIdleCapturedShapes(t *testing.T) {
	pid := 42
	request := wakeControlExitRequest{Seat: launch.HolderIdentity{PID: pid}, SessionID: "wanted"}
	for _, tc := range []struct {
		name, body, reason string
	}{
		{name: "interactive idle with background", body: `[
			{"pid":null,"sessionId":"background","kind":"background","status":"idle"},
			{"pid":42,"sessionId":"wanted","kind":"interactive","status":"idle"}
		]`},
		{name: "interactive busy", body: `[{"pid":42,"sessionId":"wanted","kind":"interactive","status":"running"}]`, reason: "seat_busy_in_turn"},
		{name: "changed session", body: `[{"pid":42,"sessionId":"other","kind":"interactive","status":"idle"}]`, reason: "stop_preconditions_unproven"},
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
	response, err := requestWakeSeatExit(context.Background(), root, agent, request)
	if err != nil || response.Outcome != wakeExitReady {
		t.Fatalf("response=%+v err=%v", response, err)
	}
}

func TestDarwinWakeExitControlRejectsStaleGeneration(t *testing.T) {
	root, agent, owner, lock, _ := testDarwinWakeRestartControlLock(t)
	request := wakeControlExitRequest{
		Operation: wakeControlExitOperation, Generation: lock.Generation + "-stale",
		Seat:     launch.HolderIdentity{PID: owner.PID, ProcessStart: owner.ProcessStart, BootID: owner.BootID},
		Provider: launch.ClaudeProvider, ProviderExecutable: "/bin/claude", SessionID: "session",
		NotAfter: time.Now().Add(time.Second),
	}
	response, err := requestWakeSeatExit(context.Background(), root, agent, request)
	if err != nil || response.Reason != "stale_epoch" || !strings.Contains(response.Detail, agent) {
		t.Fatalf("response=%+v err=%v", response, err)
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
	response, err := requestWakeSeatExit(context.Background(), root, agent, request)
	if err != nil || response.Outcome != wakeExitReady {
		t.Fatalf("accepted loop reply raced a second deadline: response=%+v err=%v", response, err)
	}
}

func TestWakeSeatExitPreflightIsReadOnly(t *testing.T) {
	h, request := newWakeExitTest(t)
	response := serveWakeSeatExit(h.cfg, request)
	if response.Outcome != wakeExitReady || len(h.injected) != 0 {
		t.Fatalf("response=%+v writes=%q", response, h.injected)
	}
}

func TestWakeSeatExitWithoutOwnDoorbellRefuses(t *testing.T) {
	h, request := newWakeExitTest(t)
	h.cfg.inputGuard.lastOwnRead = time.Time{}
	response := serveWakeSeatExit(h.cfg, request)
	if response.Reason != "seat_dirty_editor" || len(h.injected) != 0 {
		t.Fatalf("response=%+v writes=%q", response, h.injected)
	}
}

func TestWakeSeatExitFocusReadRefusesWithExactRemedy(t *testing.T) {
	h, request := newWakeExitTest(t)
	lastRead := h.now.Add(-time.Minute)
	h.cfg.inputGuard.lastOwnRead = lastRead.Add(-time.Second)
	h.cfg.inputGuard.sample = func() (ttyInputState, error) {
		return ttyInputState{hasLastRead: true, lastRead: lastRead}, nil
	}
	response := serveWakeSeatExit(h.cfg, request)
	want := "AMQ cannot prove that the input box of codex is empty. Press Ctrl-C in it or exit it yourself."
	if response.Outcome != wakeExitRefused || response.Reason != "seat_dirty_editor" || response.Detail != want || len(h.injected) != 0 {
		t.Fatalf("response=%+v writes=%q, want exact draft refusal", response, h.injected)
	}
}

func TestWakeSeatExitRefusalsNameSeatAndWriteNothing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reason string
		setup  func(*wakeHoldHarness, *wakeControlExitRequest)
	}{
		{name: "busy", reason: "seat_busy_in_turn", setup: func(_ *wakeHoldHarness, _ *wakeControlExitRequest) {
			probeClaudeSeatIdle = func(context.Context, wakeControlExitRequest) (string, error) {
				return "seat_busy_in_turn", errors.New("claude reports that the seat is busy")
			}
		}},
		{name: "dialog", reason: "seat_waits_on_dialog", setup: func(_ *wakeHoldHarness, _ *wakeControlExitRequest) {
			checkClaudeExitHooks = func(*wakeConfig, wakeControlExitRequest) (string, error) {
				return "seat_waits_on_dialog", errors.New("a Claude question is open")
			}
		}},
		{name: "stale generation", reason: "stale_epoch", setup: func(_ *wakeHoldHarness, request *wakeControlExitRequest) {
			request.Generation = "old-generation"
		}},
		{name: "unusable read time", reason: "stop_preconditions_unproven", setup: func(h *wakeHoldHarness, _ *wakeControlExitRequest) {
			h.cfg.inputGuard.sample = func() (ttyInputState, error) { return ttyInputState{}, errors.New("no read time") }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, request := newWakeExitTest(t)
			tc.setup(h, &request)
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
