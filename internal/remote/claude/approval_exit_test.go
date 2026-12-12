package claude

import (
	"bytes"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

func TestGateDialogExitDeniesPendingReservation(t *testing.T) {
	for _, test := range []struct {
		name       string
		parentGone func() bool
		driver     func(chan struct{}, *permissionHook, *atomic.Int64)
	}{
		{name: "terminal cancel", driver: func(done chan struct{}, _ *permissionHook, _ *atomic.Int64) { close(done) }},
		{name: "parent ended", parentGone: func() bool { return true }, driver: func(chan struct{}, *permissionHook, *atomic.Int64) {}},
		{name: "timeout", driver: func(_ chan struct{}, _ *permissionHook, clock *atomic.Int64) {
			clock.Add(int64(time.Duration(permissionHookTimeout+1) * time.Second))
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			cwd := t.TempDir()
			home, dir, _, input := approvalFixture(t, cwd, "gh pr merge 42")
			clock := &atomic.Int64{}
			clock.Store(time.Now().UnixNano())
			var parentEnded atomic.Bool
			h := permissionHook{now: func() time.Time { return time.Unix(0, clock.Load()).UTC() }, poll: 5 * time.Millisecond, parentGone: test.parentGone}
			if test.parentGone != nil {
				h.parentGone = parentEnded.Load
			}
			done := make(chan struct{})
			var output bytes.Buffer
			finished := make(chan struct{})
			go func() {
				h.run(strings.NewReader(input), &output, done)
				close(finished)
			}()
			_ = openRequest(t, dir)
			parentEnded.Store(true)
			test.driver(done, &h, clock)
			select {
			case <-finished:
			case <-time.After(3 * time.Second):
				t.Fatal("hook did not end")
			}
			if output.Len() != 0 {
				t.Fatalf("terminal exit printed %q", output.String())
			}
			requests := pendingGateRequests(t, home)
			if len(requests) != 1 || requests[0].Status != actiongate.Denied || requests[0].EvidenceChannel != "" {
				t.Fatalf("dialog exit left approval unresolved: %+v", requests)
			}
			retry := strings.Replace(gatePayload(cwd, "gh pr merge 42"), "toolu_fixture", "toolu_retry", 1)
			var next bytes.Buffer
			if code := RunGateHook(home, strings.NewReader(retry), &next); code != 0 {
				t.Fatal(code)
			}
			_, decision, _ := gateResponse(t, next.String())
			if decision != "ask" {
				t.Fatalf("closed dialog blocked a fresh approval: %q", next.String())
			}
		})
	}
}

func TestGatePermissionReplaysVerifiedBoardApproval(t *testing.T) {
	home, dir, _, input := approvalFixture(t, t.TempDir(), "gh pr merge 42")
	wait := runHook(t, input)
	request := openRequest(t, dir)
	scope, err := openGateScope(home, "fixture-session")
	if err != nil {
		t.Fatal(err)
	}
	defer scope.Close()
	reservation, found, err := scope.Store().PendingDialog(actiongate.ToolIdentity{
		Actor: scope.actor, Session: "fixture-session", Harness: harnessClaude,
		ToolName: "Bash", Input: []byte(`{"command":"gh pr merge 42"}`),
	}, time.Now())
	if err != nil || !found {
		t.Fatalf("board reservation = %+v, %t, %v", reservation, found, err)
	}
	for deadline := time.Now().Add(3 * time.Second); reservation.DialogID != request.ID; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("dialog was not bound before board action: %+v", reservation)
		}
		reservation, found, err = scope.Store().PendingDialog(actiongate.ToolIdentity{
			Actor: scope.actor, Session: "fixture-session", Harness: harnessClaude,
			ToolName: "Bash", Input: []byte(`{"command":"gh pr merge 42"}`),
		}, time.Now())
		if err != nil || !found {
			t.Fatalf("board reservation = %+v, %t, %v", reservation, found, err)
		}
	}
	if err := dialog.WriteOwner(dir, dialog.Owner{PubKey: "fixture-board-key", Channel: "board", Target: "fixture-target"}); err != nil {
		t.Fatal(err)
	}
	if _, err := scope.Store().RecordBoardOwner(reservation.ID, reservation.ToolCallID, true, "board-receipt", reservation.ToolDigest, time.Now()); err != nil {
		t.Fatal(err)
	}
	decision := decisionOf(t, wait())
	if decision["behavior"] != "allow" || decision["updatedPermissions"] != nil {
		t.Fatalf("board decision = %v", decision)
	}
	view, err := scope.Store().View(reservation.ID, time.Now())
	if err != nil || view.Status != actiongate.Approved || view.EvidenceChannel != "board" || view.ActiveAttempt == "" {
		t.Fatalf("board request = %+v, %v", view, err)
	}
}
