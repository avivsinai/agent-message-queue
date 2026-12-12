package claude

import (
	"bytes"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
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
