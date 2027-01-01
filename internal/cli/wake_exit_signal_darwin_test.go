//go:build darwin

package cli

import (
	"errors"
	"testing"
	"time"
)

func TestClaudeExitWithoutDialogHookSignalsExactIdleSeat(t *testing.T) {
	h, request := newWakeExitTestWithHooks(t, false)
	if !claudeExitPrefersStopSignal(request) {
		t.Fatal("missing dialog hook did not select the stop-signal path")
	}
	request.StopSignal = true
	signaledPID := 0
	oldTerminate := terminateClaudeSeat
	t.Cleanup(func() { terminateClaudeSeat = oldTerminate })
	terminateClaudeSeat = func(pid int) error {
		signaledPID = pid
		return nil
	}

	request.Preflight = true
	response := serveWakeSeatExit(h.cfg, request)
	if response.Outcome != wakeExitReady {
		t.Fatalf("preflight response=%+v", response)
	}
	request.Preflight = false
	response = serveWakeSeatExit(h.cfg, request)
	if response.Outcome != wakeExitSignaled || signaledPID != request.Seat.PID {
		t.Fatalf("response=%+v signaledPID=%d", response, signaledPID)
	}
	if len(h.injected) != 0 {
		t.Fatalf("injected writes=%q, want none", h.injected)
	}
}

func TestClaudeExitWithoutDialogHookRefusesChangedInput(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*wakeHoldHarness, *wakeControlExitRequest)
		reason string
	}{
		{name: "busy", change: func(h *wakeHoldHarness, request *wakeControlExitRequest) {
			writeClaudeExitRecord(t, *request, "busy")
		}, reason: "seat_busy_in_turn"},
		{name: "newer terminal read", change: func(h *wakeHoldHarness, _ *wakeControlExitRequest) {
			lastRead := h.cfg.inputGuard.factOwnRead.Add(time.Second)
			h.cfg.inputGuard.sample = func() (ttyInputState, error) {
				return ttyInputState{hasLastRead: true, lastRead: lastRead}, nil
			}
		}, reason: "seat_dirty_editor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, request := newWakeExitTestWithHooks(t, false)
			request.StopSignal = true
			tc.change(h, &request)
			called := false
			oldTerminate := terminateClaudeSeat
			t.Cleanup(func() { terminateClaudeSeat = oldTerminate })
			terminateClaudeSeat = func(int) error { called = true; return errors.New("unexpected signal") }
			response := serveWakeSeatExit(h.cfg, request)
			if response.Outcome != wakeExitRefused || response.Reason != tc.reason || called {
				t.Fatalf("response=%+v called=%v", response, called)
			}
			if len(h.injected) != 0 {
				t.Fatalf("injected writes=%q, want none", h.injected)
			}
		})
	}
}
