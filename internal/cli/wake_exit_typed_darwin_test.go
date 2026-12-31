//go:build darwin

package cli

import (
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestWakeSeatExitTypesOnceWithGuardOff(t *testing.T) {
	h, request := newWakeExitTest(t)
	request.Preflight = false
	if h.cfg.settings.inputGuard {
		t.Fatal("the waiting policy must use its default-off value")
	}
	response := serveWakeSeatExit(h.cfg, request)
	if response.Outcome != wakeExitTyped || !slices.Equal(h.injected, []string{"/exit", "\r"}) || h.cfg.activeSeatExit != nil {
		t.Fatalf("response=%+v writes=%q active=%v", response, h.injected, h.cfg.activeSeatExit)
	}
}

// Review finding: the loop rereads the record after the handler's check and before typing.
func TestWakeLoopRechecksClaudeRecordBeforeTyping(t *testing.T) {
	h, request := newWakeExitTest(t)
	root, agent, _, lock, _ := testDarwinWakeRestartControlLock(t)
	agentDir, err := openWakeAgentDir(root, agent)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = agentDir.Close() }()
	request.Generation = lock.Generation
	h.now = time.Now()
	request.NotAfter = h.now.Add(2 * time.Second)
	lastRead := h.now.Add(-time.Minute)
	h.cfg.inputGuard.factOwnRead = lastRead
	h.cfg.inputGuard.sample = func() (ttyInputState, error) {
		return ttyInputState{hasLastRead: true, lastRead: lastRead}, nil
	}
	h.cfg.terminalGeneration = lock.Generation
	h.cfg.inspectTerminalGeneration = func() wakeLockInspection {
		return wakeLockInspection{Exists: true, Status: wakeLockValid, IdentityConfirmed: true,
			Lock: wakeLock{Generation: lock.Generation}}
	}
	requests := make(chan wakeHealthRequest)
	cleanup, _, _, err := startWakeControlListenerInDirWithRestart(agentDir, root, agent, lock, nil, requests)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	go func() {
		queued := <-requests
		writeClaudeExitRecord(t, *queued.exit, "busy")
		queued.exitReply <- serveWakeSeatExit(h.cfg, *queued.exit)
	}()
	reason, err := requestWakeSeatExit(root, agent, request, false)
	if reason != "seat_busy_in_turn" || err == nil || len(h.injected) != 0 {
		t.Fatalf("reason=%q err=%v writes=%q", reason, err, h.injected)
	}
}

// Review finding: AMQ's own payload read can arrive after its write and must not block Enter.
func TestWakeSeatExitSamplesDrainedPayloadBeforeEnter(t *testing.T) {
	h, request := newWakeExitTest(t)
	request.Preflight = false
	lastRead := h.now.Add(-time.Minute)
	payloadWritten := false
	payloadSamples := 0
	h.cfg.inputGuard.sample = func() (ttyInputState, error) {
		if payloadWritten {
			payloadSamples++
		}
		return ttyInputState{hasLastRead: true, lastRead: lastRead}, nil
	}
	h.cfg.terminalWrite = func(text string, before func() error) error {
		if err := before(); err != nil {
			return err
		}
		h.injected = append(h.injected, text)
		if text == "/exit" {
			payloadWritten = true
			lastRead = h.now
		}
		return nil
	}
	response := serveWakeSeatExit(h.cfg, request)
	if response.Outcome != wakeExitTyped || !slices.Equal(h.injected, []string{"/exit", "\r"}) || payloadSamples < 2 {
		t.Fatalf("response=%+v writes=%q payloadSamples=%d", response, h.injected, payloadSamples)
	}
}

// Review finding: a key during the last Claude probe must block the exit Enter.
func TestWakeSeatExitRefusesKeyDuringLastCheck(t *testing.T) {
	for _, guardOn := range []bool{false, true} {
		t.Run(fmt.Sprintf("guard_on=%v", guardOn), func(t *testing.T) {
			h, request := newWakeExitTest(t)
			request.Preflight = false
			h.cfg.settings.inputGuard = guardOn
			h.cfg.settings.deferWhileInput = guardOn
			h.cfg.settings.inputMaxHold = time.Minute
			h.cfg.inputGuard.installation = func() string { return properInputGuard("claude") }
			h.cfg.inputGuard.submitTime = func() time.Time { return time.Time{} }
			lastRead := h.now.Add(-time.Minute)
			h.cfg.inputGuard.sample = func() (ttyInputState, error) {
				return ttyInputState{hasLastRead: true, lastRead: lastRead}, nil
			}
			calls := 0
			preflightClaudeExit = func(wakeControlExitRequest) (string, error) {
				calls++
				if calls == 1 {
					h.now = h.now.Add(time.Millisecond)
					lastRead = h.now
				}
				return "", nil
			}
			h.cfg.terminalWrite = func(text string, before func() error) error {
				if err := before(); err != nil {
					return err
				}
				h.injected = append(h.injected, text)
				if text == "/exit" {
					lastRead = h.now
				}
				return nil
			}
			response := serveWakeSeatExit(h.cfg, request)
			if response.Outcome != wakeExitRefused || calls != 1 || len(h.injected) != 0 || h.cfg.inputRecoveryRequired {
				t.Fatalf("response=%+v calls=%d writes=%q", response, calls, h.injected)
			}
		})
	}
}

// Review finding: a tty read marked after the settle sample must fail closed.
func TestWakeSeatExitSettleReadTiming(t *testing.T) {
	for _, tc := range []struct {
		name, outcome string
		after         bool
	}{
		{name: "read before sample", outcome: wakeExitTyped},
		{name: "read after sample", outcome: wakeExitIndeterminate, after: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, request := newWakeExitTest(t)
			request.Preflight = false
			lastRead := h.now.Add(-time.Minute)
			payloadWritten := false
			payloadSamples := 0
			h.cfg.inputGuard.sample = func() (ttyInputState, error) {
				reported := lastRead
				if payloadWritten {
					payloadSamples++
					if tc.after && payloadSamples == 1 {
						lastRead = h.now
					}
				}
				return ttyInputState{hasLastRead: true, lastRead: reported}, nil
			}
			h.cfg.terminalWrite = func(text string, before func() error) error {
				if err := before(); err != nil {
					return err
				}
				h.injected = append(h.injected, text)
				if text == "/exit" {
					payloadWritten = true
					if !tc.after {
						lastRead = h.now
					}
				}
				return nil
			}
			response := serveWakeSeatExit(h.cfg, request)
			wantWrites := []string{"/exit"}
			if tc.outcome == wakeExitTyped {
				wantWrites = append(wantWrites, "\r")
			}
			if response.Outcome != tc.outcome || !slices.Equal(h.injected, wantWrites) {
				t.Fatalf("response=%+v writes=%q", response, h.injected)
			}
		})
	}
}

// Review finding: a dialog before Enter stops the write and requires recovery.
func TestWakeSeatExitDialogBeforeEnter(t *testing.T) {
	h, request := newWakeExitTest(t)
	request.Preflight = false
	dialogOpen := false
	h.cfg.dialogSource = func(time.Time) (wakeDialogState, error) {
		if dialogOpen {
			return wakeDialogOpen, nil
		}
		return wakeDialogClosed, nil
	}
	h.cfg.terminalWrite = func(text string, before func() error) error {
		if err := before(); err != nil {
			return err
		}
		h.injected = append(h.injected, text)
		if text == "/exit" {
			dialogOpen = true
		}
		return nil
	}
	response := serveWakeSeatExit(h.cfg, request)
	if response.Outcome != wakeExitIndeterminate || !h.cfg.inputRecoveryRequired || !slices.Equal(h.injected, []string{"/exit"}) {
		t.Fatalf("response=%+v recovery=%v writes=%q", response, h.cfg.inputRecoveryRequired, h.injected)
	}
}

// Review finding: queued unread bytes at the final check block Enter.
func TestWakeSeatExitQueuedBytesBeforeEnter(t *testing.T) {
	h, request := newWakeExitTest(t)
	request.Preflight = false
	lastRead := h.now.Add(-time.Minute)
	pending := 0
	h.cfg.inputGuard.sample = func() (ttyInputState, error) {
		return ttyInputState{hasLastRead: true, lastRead: lastRead, pendingBytes: pending}, nil
	}
	calls := 0
	preflightClaudeExit = func(wakeControlExitRequest) (string, error) {
		calls++
		if calls == 1 {
			pending = 1
		}
		return "", nil
	}
	h.cfg.terminalWrite = func(text string, before func() error) error {
		if err := before(); err != nil {
			return err
		}
		h.injected = append(h.injected, text)
		if text == "/exit" {
			lastRead = h.now
		}
		return nil
	}
	response := serveWakeSeatExit(h.cfg, request)
	if response.Outcome != wakeExitRefused || h.cfg.inputRecoveryRequired || len(h.injected) != 0 {
		t.Fatalf("response=%+v recovery=%v writes=%q", response, h.cfg.inputRecoveryRequired, h.injected)
	}
}

// Review finding: an ordinary doorbell failure must heal after consumer progress.
func TestDoorbellRecoveryRealWriterHeals(t *testing.T) {
	h, request := newWakeExitTest(t)
	request.Preflight = false
	failPayload := true
	h.cfg.terminalWrite = func(text string, before func() error) error {
		if err := before(); err != nil {
			return err
		}
		h.injected = append(h.injected, text)
		if failPayload && text == coopWakeDoorbell {
			return errors.New("doorbell write failed after text")
		}
		return nil
	}
	h.send("first", format.PriorityNormal)
	_ = notifyNewMessages(h.cfg)
	if !h.cfg.inputRecoveryRequired || !h.cfg.ownTextPending || h.cfg.ownSubmitPending {
		t.Fatalf("real doorbell failure flags: recovery=%v ownText=%v ownSubmit=%v",
			h.cfg.inputRecoveryRequired, h.cfg.ownTextPending, h.cfg.ownSubmitPending)
	}
	beforeClose := len(h.injected)
	response := serveWakeSeatExit(h.cfg, request)
	want := "AMQ cannot prove that the input box of codex is empty. Exit it yourself, or press Ctrl-C in it and retry after its next AMQ doorbell."
	if response.Reason != "seat_dirty_editor" || response.Detail != want || len(h.injected) != beforeClose {
		t.Fatalf("ordinary recovery text=%+v writes=%q", response, h.injected[beforeClose:])
	}
	failPayload = false
	h.drain()
	h.send("second", format.PriorityNormal)
	if err := notifyNewMessages(h.cfg); err != nil {
		t.Fatal(err)
	}
	if h.cfg.inputRecoveryRequired || strings.Count(strings.Join(h.injected, "|"), coopWakeDoorbell) != 2 {
		t.Fatalf("doorbell did not heal: recovery=%v writes=%q", h.cfg.inputRecoveryRequired, h.injected)
	}
}

// Review finding: a doorbell Enter clears an owner command's one-submit flag.
func TestOwnerCommandThenDoorbellRecoveryRealWriterHeals(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	failPayload := false
	h.cfg.terminalWrite = func(text string, before func() error) error {
		if err := before(); err != nil {
			return err
		}
		h.injected = append(h.injected, text)
		if failPayload && text == coopWakeDoorbell {
			return errors.New("doorbell write failed after text")
		}
		return nil
	}
	if accepted, err := injectTerminalNotification(h.cfg, wakeInjectModeRaw, "/model opus", true, true); accepted || err != nil {
		t.Fatalf("owner command: accepted=%v err=%v", accepted, err)
	}
	if !h.cfg.ownSubmitPending {
		t.Fatal("refused owner command did not retain one-submit text")
	}
	h.send("doorbell-1", format.PriorityNormal)
	if err := notifyNewMessages(h.cfg); err != nil {
		t.Fatal(err)
	}
	if h.cfg.ownTextPending || h.cfg.ownSubmitPending {
		t.Fatal("successful doorbell Enter did not clear both flags")
	}
	h.drain()
	failPayload = true
	h.send("doorbell-2", format.PriorityNormal)
	_ = notifyNewMessages(h.cfg)
	if !h.cfg.inputRecoveryRequired || h.cfg.ownSubmitPending {
		t.Fatalf("ordinary doorbell retained one-submit recovery: %+v", h.cfg)
	}
	failPayload = false
	h.drain()
	h.send("doorbell-3", format.PriorityNormal)
	if err := notifyNewMessages(h.cfg); err != nil {
		t.Fatal(err)
	}
	if h.cfg.inputRecoveryRequired || strings.Count(strings.Join(h.injected, "|"), coopWakeDoorbell) != 3 {
		t.Fatalf("doorbell did not heal after owner command: recovery=%v writes=%q", h.cfg.inputRecoveryRequired, h.injected)
	}
}

// Review finding: a dialog after the serve check but before the payload refuses without writes.
func TestWakeSeatExitDialogBeforePayloadRefuses(t *testing.T) {
	h, request := newWakeExitTest(t)
	request.Preflight = false
	h.cfg.beforeTerminalWrite = func() error {
		h.cfg.dialogSource = func(time.Time) (wakeDialogState, error) { return wakeDialogOpen, nil }
		return nil
	}
	response := serveWakeSeatExit(h.cfg, request)
	if response.Outcome != wakeExitRefused || h.cfg.inputRecoveryRequired || len(h.injected) != 0 {
		t.Fatalf("response=%+v recovery=%v writes=%q", response, h.cfg.inputRecoveryRequired, h.injected)
	}
}

// Review finding: validation inside the per-write check refuses new unsubmitted text.
func TestWakeSeatExitPerWriteValidationRefuses(t *testing.T) {
	h, request := newWakeExitTest(t)
	request.Preflight = false
	h.cfg.beforeTerminalWrite = func() error {
		h.cfg.ownTextPending = true
		return nil
	}
	response := serveWakeSeatExit(h.cfg, request)
	if response.Outcome != wakeExitRefused || response.Reason != "seat_dirty_editor" || len(h.injected) != 0 || h.cfg.inputRecoveryRequired {
		t.Fatalf("response=%+v recovery=%v writes=%q", response, h.cfg.inputRecoveryRequired, h.injected)
	}
}

// Review finding: a draft read before a doorbell and ignored Enters still block close.
func TestWakeSeatExitRefusesUndrainedRetryWithPendingInput(t *testing.T) {
	h, request := newWakeExitTest(t)
	request.Preflight = false
	h.injected = append(h.injected, "doorbell", "\r", "\r")
	h.cfg.doorbell.phase = wakeDoorbellRetrying
	response := serveWakeSeatExit(h.cfg, request)
	if response.Outcome != wakeExitRefused || response.Reason != "seat_dirty_editor" || !slices.Equal(h.injected, []string{"doorbell", "\r", "\r"}) {
		t.Fatalf("response=%+v writes=%q", response, h.injected)
	}
}

// Review finding: a clean read must not erase AMQ's own unsubmitted command.
func TestWakeSeatExitRefusesOwnUnsubmittedText(t *testing.T) {
	h, request := newWakeExitTest(t)
	request.Preflight = false
	accepted, err := injectTerminalNotification(h.cfg, wakeInjectModeRaw, "/model opus", true, true)
	if accepted || err != nil || !h.cfg.ownTextPending {
		t.Fatalf("owner command: accepted=%v err=%v ownTextPending=%v writes=%q", accepted, err, h.cfg.ownTextPending, h.injected)
	}
	// Isolate the own-text flag from the read-time fact. Without that flag,
	// this clean read would allow /exit to append to the refused command.
	lastRead := h.now.Add(-time.Minute)
	h.cfg.inputGuard.factOwnRead = lastRead
	h.cfg.inputGuard.factNeedsSample = false
	h.cfg.inputDelivery.reset()
	before := len(h.injected)
	response := serveWakeSeatExit(h.cfg, request)
	want := "AMQ cannot prove that the input box of codex is empty. Exit it yourself, or press Ctrl-C in it and retry after its next AMQ doorbell."
	if response.Reason != "seat_dirty_editor" || response.Detail != want || len(h.injected) != before {
		t.Fatalf("response=%+v new writes=%q", response, h.injected[before:])
	}
}

// Review finding: a key before Enter and an empty inbox must not clear exit recovery.
func TestWakeSeatExitRechecksIdleBeforePayload(t *testing.T) {
	h, request := newWakeExitTest(t)
	request.Preflight = false
	calls := 0
	preflightClaudeExit = func(wakeControlExitRequest) (string, error) {
		calls++
		return "seat_busy_in_turn", errors.New("claude became busy before the payload")
	}
	response := serveWakeSeatExit(h.cfg, request)
	if response.Outcome != wakeExitRefused || calls != 1 || len(h.injected) != 0 || h.cfg.inputRecoveryRequired {
		t.Fatalf("response=%+v calls=%d writes=%q recovery=%v", response, calls, h.injected, h.cfg.inputRecoveryRequired)
	}
}

// Review finding: Claude must still be idle in the same conversation before Enter.
func TestWakeSeatExitRechecksBeforeEnterAndRecovers(t *testing.T) {
	for _, tc := range []struct {
		name, status, session, reason, detail string
	}{
		{name: "busy", status: "busy", reason: "seat_busy_in_turn", detail: "seat is busy"},
		{name: "waiting", status: "waiting", reason: "seat_waits_on_dialog", detail: "waiting for an answer"},
		{name: "conversation", status: "idle", session: "other", reason: "stale_epoch", detail: "conversation changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, request := newWakeExitTest(t)
			request.Preflight = false
			calls := 0
			oldPreflight := preflightClaudeExit
			preflightClaudeExit = func(req wakeControlExitRequest) (string, error) {
				calls++
				if calls == 3 {
					changed := req
					if tc.session != "" {
						changed.SessionID = tc.session
					}
					writeClaudeExitRecord(t, changed, tc.status)
				}
				return oldPreflight(req)
			}
			response := serveWakeSeatExit(h.cfg, request)
			if response.Outcome != wakeExitIndeterminate || calls != 3 || !slices.Equal(h.injected, []string{"/exit"}) ||
				!strings.Contains(response.Detail, tc.detail) || !strings.Contains(response.Detail, "the exit command may be incomplete") {
				t.Fatalf("response=%+v calls=%d writes=%q", response, calls, h.injected)
			}
			if !h.cfg.inputRecoveryRequired || !h.cfg.ownTextPending || !h.cfg.ownSubmitPending {
				t.Fatal("incomplete exit did not retain recovery evidence")
			}
			preflightClaudeExit = oldPreflight
			h.scan(h.cfg)
			if !h.cfg.inputRecoveryRequired || !h.cfg.ownTextPending || !h.cfg.ownSubmitPending {
				t.Fatal("empty inbox cleared exit recovery")
			}
			h.send("after-failed-exit", format.PriorityNormal)
			h.scan(h.cfg)
			if !slices.Equal(h.injected, []string{"/exit"}) {
				t.Fatalf("a later doorbell wrote onto the incomplete exit: %q", h.injected)
			}
			// Ctrl-C and drained mail cannot discharge AMQ's own pending Enter.
			second := serveWakeSeatExit(h.cfg, request)
			want := "seat codex: an earlier terminal command may be incomplete; exit or restart the seat yourself"
			if second.Reason != "seat_dirty_editor" || second.Detail != want || !slices.Equal(h.injected, []string{"/exit"}) {
				t.Fatalf("second close=%+v writes=%q", second, h.injected)
			}
		})
	}
}

func TestWakeSeatExitPartialWriteIsIndeterminate(t *testing.T) {
	h, request := newWakeExitTest(t)
	request.Preflight = false
	h.cfg.terminalWrite = func(text string, before func() error) error {
		if err := before(); err != nil {
			return err
		}
		h.injected = append(h.injected, "/ex")
		return errors.New("terminal write stopped")
	}
	response := serveWakeSeatExit(h.cfg, request)
	if response.Outcome != wakeExitIndeterminate || response.Reason != "stop_indeterminate" || !h.cfg.inputRecoveryRequired {
		t.Fatalf("response=%+v recovery=%v", response, h.cfg.inputRecoveryRequired)
	}
}

// Review finding: a refused payload write is a refusal, not an indeterminate write.
func TestWakeSeatExitRefusalBeforePayloadNeedsNoRecovery(t *testing.T) {
	h, request := newWakeExitTest(t)
	request.Preflight = false
	calls := 0
	preflightClaudeExit = func(wakeControlExitRequest) (string, error) {
		calls++
		if calls == 2 {
			return "seat_busy_in_turn", errors.New("claude became busy inside the first write check")
		}
		return "", nil
	}
	response := serveWakeSeatExit(h.cfg, request)
	if response.Outcome != wakeExitRefused || response.Reason != "seat_busy_in_turn" || h.cfg.inputRecoveryRequired ||
		h.cfg.inputDelivery.pending() || len(h.injected) != 0 {
		t.Fatalf("response=%+v recovery=%v delivery=%+v writes=%q", response, h.cfg.inputRecoveryRequired, h.cfg.inputDelivery, h.injected)
	}
}

func TestWriteTerminalChunkTiocstiEnterClearsOwnPending(t *testing.T) {
	h, _ := newWakeExitTest(t)
	h.cfg.terminalWrite = nil
	h.cfg.root, h.cfg.me = "", ""
	h.cfg.ownTextPending = true
	h.cfg.ownSubmitPending = true
	oldInject := tiocstiInject
	t.Cleanup(func() { tiocstiInject = oldInject })
	tiocstiInject = func(string) error { return nil }
	wrote, err := writeTerminalChunk(h.cfg, "\r", wakeTerminalWriteDoorbell)
	if err != nil || !wrote || h.cfg.ownTextPending || h.cfg.ownSubmitPending {
		t.Fatalf("wrote=%v err=%v ownText=%v ownSubmit=%v", wrote, err, h.cfg.ownTextPending, h.cfg.ownSubmitPending)
	}
}

func TestWakeSeatExitDoorbellWaitsForTheSameLoop(t *testing.T) {
	h, request := newWakeExitTest(t)
	request.Preflight = false
	h.send("racing-doorbell", format.PriorityNormal)
	stop := make(chan struct{})
	h.cfg.controlStop = stop
	requests := make(chan wakeHealthRequest)
	h.cfg.healthRequests = requests
	timer := make(chan time.Time, 1)
	loop := &wakeLoop{cfg: *h.cfg, inboxNew: fsq.AgentInboxNew(h.root, "codex"), watcher: idleWakeEventWatcher{}, doorbellTimerC: timer,
		preconditionCheck: func(*wakeConfig) error { return nil }}
	t.Cleanup(loop.stopTimers)
	started := make(chan struct{})
	var once sync.Once
	preflightClaudeExit = func(wakeControlExitRequest) (string, error) {
		once.Do(func() { close(started) })
		return "", nil
	}
	done := make(chan error, 1)
	go func() { done <- loop.run(nil, nil) }()
	reply := make(chan wakeControlExitResponse, 1)
	requests <- wakeHealthRequest{exit: &request, exitReply: reply}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("exit validation did not start")
	}
	timer <- h.now
	var response wakeControlExitResponse
	select {
	case response = <-reply:
	case <-time.After(2 * time.Second):
		t.Fatal("exit request did not finish")
	}
	loop.cfg.terminalGeneration = ""
	close(stop)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("wake loop did not stop")
	}
	if response.Outcome != wakeExitTyped || len(h.injected) < 2 || !slices.Equal(h.injected[:2], []string{"/exit", "\r"}) {
		t.Fatalf("response=%+v writes=%q", response, h.injected)
	}
}

func TestWakeSeatExitNeverSignalsSeatProcess(t *testing.T) {
	for _, tc := range []struct {
		name    string
		dirty   bool
		outcome string
	}{
		{name: "refusal", dirty: true, outcome: wakeExitRefused},
		{name: "typed", outcome: wakeExitTyped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, request := newWakeExitTest(t)
			request.Preflight = false
			command := exec.Command("sleep", "30")
			if err := command.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = command.Process.Kill()
				_ = command.Wait()
			})
			holder, err := launch.HolderOf(command.Process.Pid)
			if err != nil {
				t.Fatal(err)
			}
			request.Seat = holder
			h.cfg.wakeOwner = &wakeOwner{PID: holder.PID, ProcessStart: holder.ProcessStart, BootID: holder.BootID}
			writeClaudeExitRecord(t, request, "idle")
			if tc.dirty {
				h.cfg.ownTextPending = true
			}
			response := serveWakeSeatExit(h.cfg, request)
			if response.Outcome != tc.outcome {
				t.Fatalf("response=%+v, want %s", response, tc.outcome)
			}
			var status syscall.WaitStatus
			if reaped, err := syscall.Wait4(command.Process.Pid, &status, syscall.WNOHANG, nil); reaped == command.Process.Pid {
				t.Fatalf("seat exited after %s: %v (wait err=%v)", tc.name, status, err)
			}
			if err := command.Process.Signal(syscall.Signal(0)); err != nil {
				t.Fatalf("seat is not alive after %s: %v", tc.name, err)
			}
		})
	}
}
