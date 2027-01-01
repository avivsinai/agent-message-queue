//go:build darwin

package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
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
		Provider: launch.ClaudeProvider, SessionID: "claude-session",
		NotAfter: h.now.Add(time.Minute),
	}
	writeClaudeExitRecord(t, request, "idle")
	oldPreflight := preflightClaudeExit
	t.Cleanup(func() { preflightClaudeExit = oldPreflight })
	return h, request
}

func writeClaudeExitRecord(t *testing.T, request wakeControlExitRequest, status string) string {
	t.Helper()
	home, err := harness.UserClaudeConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	start, err := launch.ProcessStartUnix(request.Seat)
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"kind":"interactive","status":%q,"procStart":%q,"version":"2.1.358"}`,
		request.Seat.PID, request.SessionID, status, time.Unix(start, 0).UTC().Format(claudeProcStartLayout))
	path := filepath.Join(home, "sessions", fmt.Sprintf("%d.json", request.Seat.PID))
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestClaudeSessionRecordPreflight(t *testing.T) {
	for _, tc := range []struct {
		name, status, reason string
		missing              bool
	}{
		{name: "idle", status: "idle"},
		{name: "busy", status: "busy", reason: "seat_busy_in_turn"},
		{name: "shell", status: "shell", reason: "seat_busy_in_turn"},
		{name: "waiting", status: "waiting", reason: "seat_waits_on_dialog"},
		{name: "missing status", reason: "stop_preconditions_unproven"},
		{name: "missing record", reason: "stop_preconditions_unproven", missing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, request := newWakeExitTest(t)
			path := writeClaudeExitRecord(t, request, tc.status)
			if tc.missing {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			reason, err := preflightClaudeExit(request)
			if reason != tc.reason || (tc.reason == "") != (err == nil) {
				t.Fatalf("reason=%q err=%v", reason, err)
			}
		})
	}
}

func TestClaudeSessionRecordConversationChanged(t *testing.T) {
	_, request := newWakeExitTest(t)
	request.SessionID = "different"
	writeClaudeExitRecord(t, request, "idle") // the file records the changed conversation
	request.SessionID = "claude-session"
	reason, err := preflightClaudeExit(request)
	if reason != "stale_epoch" || err == nil || !strings.Contains(err.Error(), "conversation changed") {
		t.Fatalf("reason=%q err=%v", reason, err)
	}
}

func stubWakeExitRecordPreflight(t *testing.T) {
	t.Helper()
	old := preflightClaudeExit
	t.Cleanup(func() { preflightClaudeExit = old })
	preflightClaudeExit = func(wakeControlExitRequest) (string, error) { return "", nil }
}

// Review finding: the real socket handler must read a busy session record without a stub.
func TestDarwinWakeExitHandlerReadsBusySessionRecord(t *testing.T) {
	_, request := newWakeExitTest(t)
	writeClaudeExitRecord(t, request, "busy")
	root, agent, _, lock, _ := testDarwinWakeRestartControlLock(t)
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
	request.Generation = lock.Generation
	request.NotAfter = time.Now().Add(time.Second)
	reason, err := requestWakeSeatExit(root, agent, request, true)
	if reason != "seat_busy_in_turn" || err == nil {
		t.Fatalf("reason=%q err=%v", reason, err)
	}
	select {
	case <-requests:
		t.Fatal("busy record reached the wake loop")
	default:
	}
}

func TestWakeExitServerDeadlineCap(t *testing.T) {
	now := time.Now()
	if got := capWakeExitDeadline(now.Add(time.Hour), now); !got.Equal(now.Add(wakeExitServerMaxWindow)) {
		t.Fatalf("long deadline=%s", got)
	}
	if got := capWakeExitDeadline(time.Time{}, now); !got.Equal(now.Add(wakeExitServerMaxWindow)) {
		t.Fatalf("zero deadline=%s", got)
	}
	short := now.Add(time.Second)
	if got := capWakeExitDeadline(short, now); !got.Equal(short) {
		t.Fatalf("short deadline=%s", got)
	}
}

func TestClaudeSessionRecordIdentity(t *testing.T) {
	_, request := newWakeExitTest(t)
	start, err := launch.ProcessStartUnix(request.Seat)
	if err != nil {
		t.Fatal(err)
	}
	reg := claudeNativeRegistry{PID: request.Seat.PID, SessionID: request.SessionID, Kind: "interactive", Status: "idle",
		ProcStart: time.Unix(start, 0).UTC().Format(claudeProcStartLayout)}
	if reason, err := validateClaudeSessionRecord(reg, request); reason != "" || err != nil {
		t.Fatalf("valid record: reason=%q err=%v", reason, err)
	}
	reg.Kind = "background"
	if reason, _ := validateClaudeSessionRecord(reg, request); reason != "stop_preconditions_unproven" {
		t.Fatalf("background reason=%q", reason)
	}
	reg.Kind = "interactive"
	reg.ProcStart = time.Unix(start-1, 0).UTC().Format(claudeProcStartLayout)
	if reason, _ := validateClaudeSessionRecord(reg, request); reason != "stale_epoch" {
		t.Fatalf("reused pid reason=%q", reason)
	}
}

func TestClaudeSessionStatusRemedies(t *testing.T) {
	for _, tc := range []struct{ status, want string }{
		{status: "shell", want: "a background command still runs in this seat; wait for it or stop it, then try again"},
		{status: "waiting", want: "claude is waiting for an answer or permission in this seat; answer it, then try again"},
	} {
		_, request := newWakeExitTest(t)
		writeClaudeExitRecord(t, request, tc.status)
		_, err := preflightClaudeExit(request)
		if err == nil || err.Error() != tc.want {
			t.Fatalf("status=%q err=%v", tc.status, err)
		}
	}
}

// Review finding: a ready loop reply must be revalidated before it reaches the client.
func TestDarwinWakeExitReadyReplyRechecksRecord(t *testing.T) {
	for _, tc := range []struct{ name, status, session, reason string }{
		{name: "busy", status: "busy", reason: "seat_busy_in_turn"},
		{name: "conversation", status: "idle", session: "other", reason: "stale_epoch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, request := newWakeExitTest(t)
			root, agent, _, lock, _ := testDarwinWakeRestartControlLock(t)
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
			request.Generation = lock.Generation
			request.NotAfter = time.Now().Add(2 * time.Second)
			go func() {
				queued := <-requests
				changed := request
				if tc.session != "" {
					changed.SessionID = tc.session
				}
				writeClaudeExitRecord(t, changed, tc.status)
				queued.exitReply <- wakeControlExitResponse{Generation: queued.exit.Generation, Outcome: wakeExitReady}
			}()
			reason, err := requestWakeSeatExit(root, agent, request, true)
			if reason != tc.reason || err == nil {
				t.Fatalf("reason=%q err=%v", reason, err)
			}
		})
	}
}

// Review finding: EOF after NotAfter is a timeout, not an older wake.
func TestDarwinWakeExitLateReplyIsTimeout(t *testing.T) {
	stubWakeExitRecordPreflight(t)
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
		queued := <-requests
		time.Sleep(700 * time.Millisecond)
		queued.exitReply <- wakeControlExitResponse{Generation: queued.exit.Generation, Outcome: wakeExitReady}
	}()
	request := wakeControlExitRequest{Operation: wakeControlExitOperation, Generation: lock.Generation,
		Seat:     launch.HolderIdentity{PID: owner.PID, ProcessStart: owner.ProcessStart, BootID: owner.BootID},
		Provider: launch.ClaudeProvider, SessionID: "session", NotAfter: time.Now().Add(100 * time.Millisecond)}
	reason, err := requestWakeSeatExit(root, agent, request, true)
	if reason != "stop_timed_out" || err == nil || strings.Contains(err.Error(), "older") {
		t.Fatalf("reason=%q err=%v", reason, err)
	}
}

// Review finding: a shared deadline can expire before a later seat is dialed.
func TestDarwinWakeExitExpiredDeadlineRefusesBeforeDial(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureAgentDirs(root, "claude"); err != nil {
		t.Fatal(err)
	}
	request := wakeControlExitRequest{Generation: "generation", NotAfter: time.Now().Add(-time.Millisecond)}
	reason, err := requestWakeSeatExit(root, "claude", request, true)
	if reason != "stop_timed_out" || err == nil || !strings.Contains(err.Error(), "deadline expired before the wake request") {
		t.Fatalf("reason=%q err=%v", reason, err)
	}
}

// Review finding: a slow handler can close the socket after NotAfter without a reply.
func TestDarwinWakeExitSlowHandlerEOFIsTimeout(t *testing.T) {
	oldPreflight := preflightClaudeExit
	t.Cleanup(func() { preflightClaudeExit = oldPreflight })
	preflightClaudeExit = func(wakeControlExitRequest) (string, error) {
		time.Sleep(800 * time.Millisecond)
		return "", nil
	}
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
	request := wakeControlExitRequest{Operation: wakeControlExitOperation, Generation: lock.Generation,
		Seat:     launch.HolderIdentity{PID: owner.PID, ProcessStart: owner.ProcessStart, BootID: owner.BootID},
		Provider: launch.ClaudeProvider, SessionID: "session", NotAfter: time.Now().Add(100 * time.Millisecond)}
	reason, err := requestWakeSeatExit(root, agent, request, true)
	if reason != "stop_timed_out" || err == nil || strings.Contains(err.Error(), "older") {
		t.Fatalf("reason=%q err=%v", reason, err)
	}
}

// Review finding: an already queued reply wins a race with loop stop.
func TestDarwinWakeExitReplyWinsLoopStopRace(t *testing.T) {
	previousProcs := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(previousProcs)
	stubWakeExitRecordPreflight(t)
	root, agent, owner, lock, _ := testDarwinWakeRestartControlLock(t)
	agentDir, err := openWakeAgentDir(root, agent)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = agentDir.Close() }()
	lost := 0
	for i := range 400 {
		// A real healthRequests channel is unbuffered. Use a new listener and
		// stop channel per run so every request reaches the reply/stop race.
		requests := make(chan wakeHealthRequest)
		cleanup, _, markStopped, err := startWakeControlListenerInDirWithRestart(agentDir, root, agent, lock, nil, requests)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			// Let the handler park on the unbuffered queue before the loop
			// accepts it. The reply and stop then race at the handler's reply wait.
			time.Sleep(5 * time.Millisecond)
			queued := <-requests
			queued.exitReply <- wakeControlExitResponse{Generation: queued.exit.Generation, Outcome: wakeExitReady}
			markStopped()
		}()
		request := wakeControlExitRequest{Operation: wakeControlExitOperation, Generation: lock.Generation,
			Seat:     launch.HolderIdentity{PID: owner.PID, ProcessStart: owner.ProcessStart, BootID: owner.BootID},
			Provider: launch.ClaudeProvider, SessionID: "session", NotAfter: time.Now().Add(time.Second)}
		reason, err := requestWakeSeatExit(root, agent, request, true)
		cleanup()
		if reason != "" || err != nil {
			lost++
		}
		if i == 399 && lost != 0 {
			t.Fatalf("lost %d of 400 queued replies", lost)
		}
	}
}

// Review finding: the handler must cap a client's long deadline before queueing.
func TestDarwinWakeExitHandlerCapsQueuedDeadline(t *testing.T) {
	stubWakeExitRecordPreflight(t)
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
	done := make(chan struct{})
	go func() {
		request := wakeControlExitRequest{Operation: wakeControlExitOperation, Generation: lock.Generation,
			Seat:     launch.HolderIdentity{PID: owner.PID, ProcessStart: owner.ProcessStart, BootID: owner.BootID},
			Provider: launch.ClaudeProvider, SessionID: "session", NotAfter: time.Now().Add(time.Hour)}
		_, _ = requestWakeSeatExit(root, agent, request, true)
		close(done)
	}()
	queued := <-requests
	if queued.exit.NotAfter.After(time.Now().Add(wakeExitServerMaxWindow + time.Second)) {
		t.Fatalf("queued deadline=%s", queued.exit.NotAfter)
	}
	queued.exitReply <- wakeControlExitResponse{Generation: queued.exit.Generation, Outcome: wakeExitRefused, Reason: "stale_epoch", Detail: "done"}
	<-done
}

func TestDarwinWakeExitControlForwardsExactRequest(t *testing.T) {
	stubWakeExitRecordPreflight(t)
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
		Provider: launch.ClaudeProvider, SessionID: "session",
		NotAfter: time.Now().Add(2 * time.Second),
	}
	reason, err := requestWakeSeatExit(root, agent, request, true)
	if err != nil || reason != "" {
		t.Fatalf("reason=%q err=%v", reason, err)
	}
}

// Review finding: a read-only ready reply is invalid for a typed exit request.
func TestDarwinWakeExitTypedRequestRejectsReadyReply(t *testing.T) {
	stubWakeExitRecordPreflight(t)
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
	request := wakeControlExitRequest{Operation: wakeControlExitOperation, Generation: lock.Generation,
		Seat:     launch.HolderIdentity{PID: owner.PID, ProcessStart: owner.ProcessStart, BootID: owner.BootID},
		Provider: launch.ClaudeProvider, SessionID: "session", NotAfter: time.Now().Add(time.Second)}
	reason, err := requestWakeSeatExit(root, agent, request, false)
	if err == nil || reason != "stop_indeterminate" || err.Error() != "the wake returned an invalid exit outcome" {
		t.Fatalf("reason=%q err=%v", reason, err)
	}
}

func TestDarwinWakeExitControlLetsLoopRejectStaleGeneration(t *testing.T) {
	stubWakeExitRecordPreflight(t)
	root, agent, owner, lock, _ := testDarwinWakeRestartControlLock(t)
	agentDir, err := openWakeAgentDir(root, agent)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = agentDir.Close() }()
	request := wakeControlExitRequest{
		Operation: wakeControlExitOperation, Generation: lock.Generation + "-stale",
		Seat:     launch.HolderIdentity{PID: owner.PID, ProcessStart: owner.ProcessStart, BootID: owner.BootID},
		Provider: launch.ClaudeProvider, SessionID: "session",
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
	reason, err := requestWakeSeatExit(root, agent, request, true)
	if err == nil || reason != "stale_epoch" || !strings.Contains(err.Error(), agent) {
		t.Fatalf("reason=%q err=%v", reason, err)
	}
}

// Review finding: a reply for another generation is invalid, even on the same socket.
func TestDarwinWakeExitClientRejectsReplyGeneration(t *testing.T) {
	stubWakeExitRecordPreflight(t)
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
		Provider: launch.ClaudeProvider, SessionID: "session",
		NotAfter: time.Now().Add(time.Second),
	}
	reason, err := requestWakeSeatExit(root, agent, request, true)
	if err == nil || reason != "stop_indeterminate" || !strings.Contains(err.Error(), "invalid exit response") {
		t.Fatalf("reason=%q err=%v", reason, err)
	}
}

// Review finding: the server must honor a reply deadline beyond two seconds.
func TestDarwinWakeExitReplyAfterTwoSeconds(t *testing.T) {
	stubWakeExitRecordPreflight(t)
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
		time.Sleep(2200 * time.Millisecond)
		request.exitReply <- wakeControlExitResponse{Generation: request.exit.Generation, Outcome: wakeExitReady}
	}()
	request := wakeControlExitRequest{Operation: wakeControlExitOperation, Generation: lock.Generation,
		Seat:     launch.HolderIdentity{PID: owner.PID, ProcessStart: owner.ProcessStart, BootID: owner.BootID},
		Provider: launch.ClaudeProvider, SessionID: "session", NotAfter: time.Now().Add(4 * time.Second)}
	reason, err := requestWakeSeatExit(root, agent, request, true)
	if err != nil || reason != "" {
		t.Fatalf("reason=%q err=%v", reason, err)
	}
}

// Review finding: loop stop must release a queued exit request immediately.
func TestDarwinWakeExitQueuedRequestReleasesOnLoopStop(t *testing.T) {
	stubWakeExitRecordPreflight(t)
	root, agent, owner, lock, _ := testDarwinWakeRestartControlLock(t)
	agentDir, err := openWakeAgentDir(root, agent)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = agentDir.Close() }()
	requests := make(chan wakeHealthRequest)
	cleanup, _, markStopped, err := startWakeControlListenerInDirWithRestart(agentDir, root, agent, lock, nil, requests)
	if err != nil {
		t.Fatal(err)
	}
	completed := false
	defer func() {
		if completed {
			cleanup()
		}
	}()
	go func() {
		<-requests
		markStopped()
	}()
	request := wakeControlExitRequest{Operation: wakeControlExitOperation, Generation: lock.Generation,
		Seat:     launch.HolderIdentity{PID: owner.PID, ProcessStart: owner.ProcessStart, BootID: owner.BootID},
		Provider: launch.ClaudeProvider, SessionID: "session", NotAfter: time.Now().Add(10 * time.Second)}
	done := make(chan string, 1)
	go func() { reason, _ := requestWakeSeatExit(root, agent, request, true); done <- reason }()
	select {
	case reason := <-done:
		completed = true
		if reason != "stale_epoch" {
			t.Fatalf("reason=%q", reason)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("queued exit request outlived loop stop")
	}
}

// Review finding: loop stop must release a request that the loop never accepted.
func TestDarwinWakeExitUnacceptedRequestReleasesOnLoopStop(t *testing.T) {
	stubWakeExitRecordPreflight(t)
	root, agent, owner, lock, _ := testDarwinWakeRestartControlLock(t)
	agentDir, err := openWakeAgentDir(root, agent)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = agentDir.Close() }()
	requests := make(chan wakeHealthRequest) // nothing accepts the queued request
	cleanup, _, markStopped, err := startWakeControlListenerInDirWithRestart(agentDir, root, agent, lock, nil, requests)
	if err != nil {
		t.Fatal(err)
	}
	completed := false
	defer func() {
		if completed {
			cleanup()
		}
	}()
	go func() {
		time.Sleep(100 * time.Millisecond)
		markStopped()
	}()
	request := wakeControlExitRequest{Operation: wakeControlExitOperation, Generation: lock.Generation,
		Seat:     launch.HolderIdentity{PID: owner.PID, ProcessStart: owner.ProcessStart, BootID: owner.BootID},
		Provider: launch.ClaudeProvider, SessionID: "session", NotAfter: time.Now().Add(10 * time.Second)}
	done := make(chan string, 1)
	go func() { reason, _ := requestWakeSeatExit(root, agent, request, true); done <- reason }()
	select {
	case reason := <-done:
		completed = true
		if reason != "stale_epoch" {
			t.Fatalf("reason=%q", reason)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("unaccepted exit request outlived loop stop")
	}
}

// A read-only preflight can still identify an old wake: it never types exit.
func TestDarwinWakeExitOlderWakeRemedy(t *testing.T) {
	stubWakeExitRecordPreflight(t)
	root, agent, owner, lock, _ := testDarwinWakeRestartControlLock(t)
	agentDir, err := openWakeAgentDir(root, agent)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = agentDir.Close() }()
	name, err := darwinControlSocketName(agentDir, wakeControlSocketPath(root, agent, lock.Generation))
	if err != nil {
		t.Fatal(err)
	}
	listener, err := listenDarwinUnixAt(agentDir, name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	go func() {
		conn, acceptErr := listener.AcceptUnix()
		if acceptErr != nil {
			return
		}
		buffer := make([]byte, 4096)
		_, _ = conn.Read(buffer)
		_ = conn.Close() // an older wake closes without an exit response
	}()
	request := wakeControlExitRequest{Operation: wakeControlExitOperation, Generation: lock.Generation,
		Seat:     launch.HolderIdentity{PID: owner.PID, ProcessStart: owner.ProcessStart, BootID: owner.BootID},
		Provider: launch.ClaudeProvider, SessionID: "session", NotAfter: time.Now().Add(time.Second)}
	reason, err := requestWakeSeatExit(root, agent, request, true)
	if reason != "stale_epoch" || err == nil || !strings.Contains(err.Error(), "older") ||
		!strings.Contains(err.Error(), "in seat "+agent) || !strings.Contains(err.Error(), wakeRestartRemedy(root, agent).String()) || !strings.Contains(err.Error(), root) {
		t.Fatalf("reason=%q err=%v", reason, err)
	}
}

// PR #3292 maintainer finding: a typed request can write exit before its wake dies.
func TestDarwinWakeExitTypedRequestWithoutReplyIsIndeterminate(t *testing.T) {
	stubWakeExitRecordPreflight(t)
	root, agent, owner, lock, _ := testDarwinWakeRestartControlLock(t)
	agentDir, err := openWakeAgentDir(root, agent)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = agentDir.Close() }()
	name, err := darwinControlSocketName(agentDir, wakeControlSocketPath(root, agent, lock.Generation))
	if err != nil {
		t.Fatal(err)
	}
	listener, err := listenDarwinUnixAt(agentDir, name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	go func() {
		conn, acceptErr := listener.AcceptUnix()
		if acceptErr != nil {
			return
		}
		buffer := make([]byte, 4096)
		_, _ = conn.Read(buffer)
		_ = conn.Close() // the wake may have typed exit before it died
	}()
	request := wakeControlExitRequest{Operation: wakeControlExitOperation, Generation: lock.Generation,
		Seat:     launch.HolderIdentity{PID: owner.PID, ProcessStart: owner.ProcessStart, BootID: owner.BootID},
		Provider: launch.ClaudeProvider, SessionID: "session", NotAfter: time.Now().Add(time.Second)}
	reason, err := requestWakeSeatExit(root, agent, request, false)
	want := "seat " + agent + ": the exit command may have been typed; exit or restart the seat yourself"
	if reason != "stop_indeterminate" || err == nil || err.Error() != want {
		t.Fatalf("reason=%q err=%v, want %q", reason, err, want)
	}
}

func TestDarwinWakeExitControlWaitsForAcceptedLoopReply(t *testing.T) {
	stubWakeExitRecordPreflight(t)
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
		Provider: launch.ClaudeProvider, SessionID: "session",
		NotAfter: time.Now().Add(time.Second),
	}
	reason, err := requestWakeSeatExit(root, agent, request, true)
	if err != nil || reason != "" {
		t.Fatalf("accepted loop reply raced a second deadline: reason=%q err=%v", reason, err)
	}
}

// Review finding: an accepted request must end at NotAfter without a loop reply.
func TestDarwinWakeExitHandlerTimesOutUnansweredRequest(t *testing.T) {
	stubWakeExitRecordPreflight(t)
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
	go func() { <-requests }() // the loop accepts the request and never answers
	request := wakeControlExitRequest{Operation: wakeControlExitOperation, Generation: lock.Generation,
		Seat:     launch.HolderIdentity{PID: owner.PID, ProcessStart: owner.ProcessStart, BootID: owner.BootID},
		Provider: launch.ClaudeProvider, SessionID: "session", NotAfter: time.Now().Add(time.Second)}
	type result struct {
		reason string
		err    error
	}
	done := make(chan result, 1)
	started := time.Now()
	go func() {
		reason, err := requestWakeSeatExit(root, agent, request, true)
		done <- result{reason: reason, err: err}
	}()
	var got result
	select {
	case got = <-done:
	case <-time.After(3 * time.Second):
		cleanup()
		<-done
		t.Fatal("handler did not answer at the request deadline")
	}
	cleanup()
	elapsed := time.Since(started)
	if got.reason != "stop_timed_out" || got.err == nil || !strings.Contains(got.err.Error(), "the wake did not answer before the request deadline") || elapsed < 900*time.Millisecond || elapsed > 2500*time.Millisecond {
		t.Fatalf("reason=%q err=%v elapsed=%s", got.reason, got.err, elapsed)
	}
}

// Review finding: a lost loop reply must not leave close waiting forever.
func TestDarwinWakeExitClientBackstop(t *testing.T) {
	stubWakeExitRecordPreflight(t)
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
		Provider: launch.ClaudeProvider, SessionID: "session",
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
		reason, err := requestWakeSeatExit(root, agent, request, true)
		done <- reply{reason: reason, err: err}
	}()
	var got reply
	select {
	case got = <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("exit client exceeded its own backstop time limit")
	}
	elapsed := time.Since(started)
	if got.err == nil || got.reason != "stop_timed_out" || !strings.Contains(got.err.Error(), "the wake did not answer before the request deadline") || elapsed < 40*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("reason=%q err=%v elapsed=%s", got.reason, got.err, elapsed)
	}
}

func TestClaudeExitSignalPathRefusesDisabledHook(t *testing.T) {
	_, request := newWakeExitTest(t)
	home, err := harness.UserClaudeConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "settings.json")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var settings map[string]any
	if err := json.Unmarshal(body, &settings); err != nil {
		t.Fatal(err)
	}
	settings["disableAllHooks"] = true
	body, err = json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	request.StopSignal = true
	reason, err := preflightClaudeExit(request)
	if reason != "stop_preconditions_unproven" || err == nil || !strings.Contains(err.Error(), "disableAllHooks") {
		t.Fatalf("reason=%q err=%v", reason, err)
	}
}

func TestWakeSeatExitBootIDComparison(t *testing.T) {
	h, request := newWakeExitTest(t)
	h.cfg.wakeOwner.BootID = strings.ToLower(h.cfg.wakeOwner.BootID)
	request.Preflight = true
	response := serveWakeSeatExit(h.cfg, request)
	if response.Outcome != wakeExitReady {
		t.Fatalf("response=%+v", response)
	}
}

func TestWakeSeatExitPreflightIsReadOnly(t *testing.T) {
	h, request := newWakeExitTest(t)
	request.Preflight = true
	response := serveWakeSeatExit(h.cfg, request)
	if response.Outcome != wakeExitReady || len(h.injected) != 0 {
		t.Fatalf("response=%+v writes=%q", response, h.injected)
	}
}

func TestWakeSeatExitWithoutOwnDoorbellRefuses(t *testing.T) {
	h, request := newWakeExitTest(t)
	h.cfg.inputGuard.factOwnRead = time.Time{}
	request.Preflight = true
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
	request.Preflight = true
	response := serveWakeSeatExit(h.cfg, request)
	want := "AMQ cannot prove that the input box of codex is empty. Exit it yourself, or press Ctrl-C in it and retry after its next AMQ doorbell."
	if response.Outcome != wakeExitRefused || response.Reason != "seat_dirty_editor" || response.Detail != want || len(h.injected) != 0 {
		t.Fatalf("response=%+v writes=%q, want exact draft refusal", response, h.injected)
	}
}

// Review finding: paste has no Ctrl-C retry that proves an empty editor.
func TestWakeSeatExitPasteRefusalText(t *testing.T) {
	h, request := newWakeExitTest(t)
	h.cfg.injectMode = wakeInjectModePaste
	request.Preflight = false
	response := serveWakeSeatExit(h.cfg, request)
	want := "AMQ cannot prove that the input box of codex is empty. Exit it yourself."
	if response.Reason != "seat_dirty_editor" || response.Detail != want || len(h.injected) != 0 {
		t.Fatalf("response=%+v writes=%q", response, h.injected)
	}
}

// Review finding: the wake loop must route exit requests to the read-only preflight.
func TestWakeLoopRoutesExitPreflight(t *testing.T) {
	h, request := newWakeExitTest(t)
	oldPreflight := preflightClaudeExit
	preflightClaudeExit = func(wakeControlExitRequest) (string, error) {
		t.Error("file preflight ran inside the wake loop")
		return "stop_preconditions_unproven", errors.New("file read in loop")
	}
	t.Cleanup(func() { preflightClaudeExit = oldPreflight })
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
	request.Preflight = true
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
		{name: "dialog open", reason: "seat_waits_on_dialog", setup: func(_ *testing.T, h *wakeHoldHarness, _ *wakeControlExitRequest) {
			h.cfg.dialogSource = func(time.Time) (wakeDialogState, error) { return wakeDialogOpen, nil }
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
		{name: "pending doorbell", reason: "seat_dirty_editor", setup: func(_ *testing.T, h *wakeHoldHarness, _ *wakeControlExitRequest) {
			h.cfg.doorbell.phase = wakeDoorbellRetrying
		}},
		{name: "pending terminal input", reason: "seat_dirty_editor", setup: func(_ *testing.T, h *wakeHoldHarness, _ *wakeControlExitRequest) {
			h.cfg.inputDelivery.phase = wakeInputPayloadPending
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
			request.Preflight = true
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
