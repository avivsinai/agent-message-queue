//go:build darwin

package cli

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/creack/pty"
	"golang.org/x/term"
)

// Review finding: Darwin moved a same-second Enter read past its submit and created a draft hold.
func TestWakeDraftSensorRealPTYDelayedEnterUsesGrace(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = master.Close(); _ = slave.Close() }()
	if _, err := term.MakeRaw(int(slave.Fd())); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 16)
	read := func(b string) time.Time {
		if _, err := master.Write([]byte(b)); err != nil {
			t.Fatal(err)
		}
		if _, err := slave.Read(buf); err != nil {
			t.Fatal(err)
		}
		return time.Now()
	}
	// Start just after a second boundary so the key and the Enter share a second.
	time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Second + 50*time.Millisecond)))
	keyRead := read("h")
	time.Sleep(300 * time.Millisecond)
	enterRead := read("\r")
	time.Sleep(50 * time.Millisecond)
	submittedAt := time.Now()
	time.Sleep(1500 * time.Millisecond) // the wake's two-second tick stats later
	stamp, ok, err := ttyLastReadTime(slave.Fd())
	if err != nil || !ok {
		t.Fatal(err, ok)
	}
	t.Logf("key read %s, Enter read %s, submit %s, reported read %s",
		keyRead.Format("05.000"), enterRead.Format("05.000"), submittedAt.Format("05.000"), stamp.Format("05.000"))

	h := newInjectedDraftSensor(t)
	h.submitAt = submittedAt
	h.lastRead = stamp
	h.now = submittedAt.Add(time.Second)
	h.cfg.inputGuard.recordInputArrival(1, h.now) // watcher ran after the hook
	h.now = time.Now()
	_ = h.cfg.inputDecision(false, properInputGuard("claude"))
	t.Logf("hold kind %q until +%s from submit", h.cfg.inputGuard.staleKind, h.cfg.inputGuard.staleAt.Sub(submittedAt))
	if h.cfg.inputGuard.staleKind == "draft" {
		t.Errorf("real read stamp %s is after the submit %s: the delayed Enter still gets a draft hold", stamp.Format("05.000"), submittedAt.Format("05.000"))
	}
}

// Review finding: a real draft typed after the submit grace must still hold for five minutes.
func TestWakeDraftSensorRealDraftAfterSubmitHolds(t *testing.T) {
	h := newInjectedDraftSensor(t)
	h.submitAt = h.now.Add(-10 * time.Second)
	h.lastRead = h.now.Add(-time.Second)
	h.cfg.inputGuard.recordInputArrival(1, h.now.Add(-time.Second))
	h.expectRelease(h.now.Add(-time.Second).Add(hookStaleReleaseTime))
}

// Review finding: a key after the submit with no usable read sample must keep plain behavior.
func TestWakeDraftSensorKeyAfterSubmitUnknownRead(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state ttyInputState
		err   error
	}{
		{name: "no read", state: ttyInputState{}},
		{name: "zero read", state: ttyInputState{hasLastRead: true}},
		{name: "sample error", err: errors.New("stat failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newInjectedDraftSensor(t)
			h.cfg.inputGuard.recordInputArrival(1, h.now)
			h.cfg.inputGuard.sample = func() (ttyInputState, error) { return tc.state, tc.err }
			got := h.cfg.inputDecision(false, properInputGuard("claude"))
			t.Logf("decision %q staleAt %v plainAttempt %v", got, h.cfg.inputGuard.staleAt, h.cfg.inputGuard.plainAttempt)
			if got != inputPlain {
				t.Fatalf("decision = %q", got)
			}
		})
	}
}

// Review finding: a key 100 ms after submit was still held as a draft during a short wake-thread stall.
func TestWakeDraftSensorKeyWithinSubmitGraceUsesReadRelease(t *testing.T) {
	h := newInjectedDraftSensor(t)
	base := h.now.Truncate(time.Second)
	h.submitAt = base.Add(200 * time.Millisecond)
	h.cfg.inputGuard.recordInputArrival(1, base.Add(300*time.Millisecond))
	h.lastRead = base.Add(500 * time.Millisecond)
	h.now = base.Add(900 * time.Millisecond)
	h.expectRelease(h.lastRead.Add(30 * time.Second))
}

// Review finding: a delayed watcher event with no post-submit terminal read held an empty editor as a draft.
func TestWakeDraftSensorLateWatcherWithReadAtSubmitUsesReadRelease(t *testing.T) {
	for _, test := range []struct {
		name      string
		readDelay time.Duration
	}{
		{name: "read at submit"},
		{name: "read rounded up within one second", readDelay: 500 * time.Millisecond},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newInjectedDraftSensor(t)
			h.submitAt = h.now.Add(500 * time.Millisecond)
			h.lastRead = h.submitAt.Add(test.readDelay)
			h.now = h.submitAt.Add(3 * time.Second)
			h.cfg.inputGuard.recordInputArrival(1, h.now)
			h.expectRelease(h.lastRead.Add(30 * time.Second))
		})
	}
}

// Review finding: a clock-stepped future read cannot order a delayed Enter after its submit.
func TestWakeDraftSensorFutureReadDelayedEnterUsesObservationRelease(t *testing.T) {
	h := newInjectedDraftSensor(t)
	firstSeen := h.now
	h.submitAt = firstSeen.Add(-10 * time.Second)
	h.lastRead = firstSeen.Add(time.Hour)
	h.cfg.inputGuard.recordInputArrival(1, firstSeen.Add(-5*time.Second))
	h.expectRelease(firstSeen.Add(30 * time.Second))
	if got := h.cfg.inputGuard.staleKind; got != "read" {
		t.Fatalf("hold kind = %q, want read", got)
	}
}

// Review finding: typing that continues past the submit grace must hold the new draft.
func TestWakeDraftSensorTypingAfterSubmitGraceHolds(t *testing.T) {
	h := newInjectedDraftSensor(t)
	base := h.now.Truncate(time.Second)
	h.cfg.inputGuard.recordInputArrival(1, base.Add(100*time.Millisecond)) // Enter
	h.submitAt = base.Add(200 * time.Millisecond)
	h.cfg.inputGuard.recordInputArrival(1, base.Add(400*time.Millisecond))
	lastKey := base.Add(2500 * time.Millisecond)
	h.cfg.inputGuard.recordInputArrival(1, lastKey)
	h.lastRead = lastKey
	h.now = base.Add(3 * time.Second)
	h.expectRelease(lastKey.Add(hookStaleReleaseTime))
}

func probeHeld3343(t *testing.T) (*wakeHoldHarness, time.Time, *time.Duration, *int, *error) {
	var lastReadOffset time.Duration
	h, t0 := heldByDraftKeysHarness(t, func(time.Duration) time.Duration { return lastReadOffset })
	calls := 0
	var fail error
	h.cfg.recordDoorbellStatus = func(bool, uint, string, string) error { calls++; return fail }
	h.send("pending", "normal")
	if _, rang := followDoorbell(h, t0, 155*time.Second); rang {
		t.Fatal("rang early")
	}
	if got := h.deadline(); !got.Equal(t0.Add(275 * time.Second)) {
		t.Fatalf("setup deadline %s", got.Sub(t0))
	}
	calls = 0
	return h, t0, &lastReadOffset, &calls, &fail
}

// Review finding: a submit without an active hold must not reschedule the cohort.
func TestWakeDraftSensorSubmitWithoutHoldNoChange(t *testing.T) {
	h, t0, off, calls, _ := probeHeld3343(t)
	h.cfg.inputGuard.staleAt = time.Time{}
	*off = 160 * time.Second
	h.cfg.inputGuard.submitTime = func() time.Time { return t0.Add(160 * time.Second) }
	h.now = t0.Add(162 * time.Second)
	h.cfg.observeArmedInput()
	if got := h.deadline(); !got.Equal(t0.Add(275*time.Second)) || *calls != 0 {
		t.Fatalf("deadline %s calls %d", got.Sub(t0), *calls)
	}
}

// Review finding: an older submit stamp must not move the active deadline.
func TestWakeDraftSensorOlderSubmitNoChange(t *testing.T) {
	h, t0, _, calls, _ := probeHeld3343(t)
	h.cfg.inputGuard.submitTime = func() time.Time { return t0.Add(-10 * time.Second) }
	h.now = t0.Add(162 * time.Second)
	h.cfg.observeArmedInput()
	if got := h.deadline(); !got.Equal(t0.Add(275*time.Second)) || *calls != 0 {
		t.Fatalf("deadline %s calls %d", got.Sub(t0), *calls)
	}
}

// Review finding: a later non-key read must keep its own release after a submit.
func TestWakeDraftSensorRetimeNotBeforeReadRelease(t *testing.T) {
	h, t0, off, _, _ := probeHeld3343(t)
	submitted := t0.Add(160 * time.Second)
	h.cfg.inputGuard.submitTime = func() time.Time { return submitted }
	h.cfg.inputGuard.sample = func() (ttyInputState, error) {
		return ttyInputState{hasLastRead: true, lastRead: t0.Add(175 * time.Second)}, nil
	}
	_ = off
	h.now = t0.Add(176 * time.Second)
	h.cfg.observeArmedInput()
	want := t0.Add(205 * time.Second)
	if got := h.deadline(); got.Before(want) {
		t.Fatalf("deadline %s before read release %s", got.Sub(t0), want.Sub(t0))
	}
	h.now = h.deadline()
	if h.now.Before(want) {
		h.scan(h.cfg)
		if h.rings() > 0 {
			t.Fatal("rang before the read release")
		}
	}
	t.Logf("deadline %s kind %q", h.deadline().Sub(t0), h.cfg.inputGuard.staleKind)
}

// Review finding: a failed sample consumed the new submit and lost the active-hold retime.
func TestWakeDraftSensorSubmitSampleFailureRetriesRetime(t *testing.T) {
	h, t0, off, _, _ := probeHeld3343(t)
	previousSubmit := h.cfg.inputGuard.lastSubmit
	submitted := t0.Add(160 * time.Second)
	h.cfg.inputGuard.submitTime = func() time.Time { return submitted }
	*off = 160 * time.Second
	h.cfg.inputGuard.sample = func() (ttyInputState, error) {
		return ttyInputState{}, errors.New("stat failed")
	}
	h.now = t0.Add(162 * time.Second)
	h.cfg.observeArmedInput()
	if got := h.cfg.inputGuard.lastSubmit; !got.Equal(previousSubmit) {
		t.Fatalf("failed sample advanced submit to %s, want retry from %s", got, previousSubmit)
	}
	h.cfg.inputGuard.sample = func() (ttyInputState, error) {
		return ttyInputState{hasLastRead: true, lastRead: submitted}, nil
	}
	h.now = t0.Add(164 * time.Second)
	h.cfg.observeArmedInput()
	if got, want := h.deadline(), submitted.Add(30*time.Second); !got.Equal(want) {
		t.Fatalf("deadline after successful retry = %s, want %s", got, want)
	}
}

// Review finding: a future terminal read during submit retiming could stretch the hold past its first observation.
func TestWakeDraftSensorRetimeFutureReadUsesFirstObservation(t *testing.T) {
	h, t0, off, _, _ := probeHeld3343(t)
	submitted := t0.Add(160 * time.Second)
	h.cfg.inputGuard.submitTime = func() time.Time { return submitted }
	*off = 160 * time.Second
	h.cfg.inputGuard.sample = func() (ttyInputState, error) {
		return ttyInputState{hasLastRead: true, lastRead: t0.Add(400 * time.Second)}, nil
	}
	h.cfg.inputGuard.recordInputArrival(1, submitted.Add(3*time.Second))
	h.now = t0.Add(165 * time.Second)
	h.cfg.observeArmedInput()
	want := h.now.Add(30 * time.Second)
	if got := h.cfg.inputGuard.staleAt; !got.Equal(want) {
		t.Fatalf("future-read hold = %s, want first observation release %s", got.Sub(t0), want.Sub(t0))
	}
	if got := h.cfg.inputGuard.staleKind; got != "read" {
		t.Fatalf("future-read hold kind = %q, want read", got)
	}
	if got := h.deadline(); !got.Equal(want) {
		t.Fatalf("future-read deadline = %s, want %s", got.Sub(t0), want.Sub(t0))
	}
}

// Review finding: retiming changed only the field and left the real loop timer at its old deadline.
func TestWakeLoopRetimesDoorbellTimerAfterSubmit(t *testing.T) {
	h, t0, off, _, _ := probeHeld3343(t)
	h.cfg.settings.inputStaleFor = 5 * time.Second
	submitted := t0.Add(160 * time.Second)
	h.cfg.inputGuard.submitTime = func() time.Time { return submitted }
	*off = 160 * time.Second
	h.now = t0.Add(164 * time.Second)
	stop := make(chan struct{})
	ticks := make(chan time.Time)
	h.cfg.controlStop = stop
	loop := &wakeLoop{
		cfg:               *h.cfg,
		inboxNew:          fsq.AgentInboxNew(h.root, "codex"),
		watcher:           idleWakeEventWatcher{},
		preconditionCheck: func(*wakeConfig) error { return nil },
	}
	t.Cleanup(loop.stopTimers)
	done := make(chan error, 1)
	go func() { done <- loop.run(nil, ticks) }()
	ticks <- h.now
	close(stop)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("loop did not stop")
	}
	if loop.doorbellTimerC == nil {
		t.Fatal("settings tick left the real doorbell timer unscheduled")
	}
	select {
	case <-loop.doorbellTimerC:
	case <-time.After(7 * time.Second):
		t.Fatalf("real doorbell timer did not fire at the five-second minimum: deadline=%s stale=%s hold=%s",
			loop.cfg.doorbell.nextAttempt.Sub(t0), loop.cfg.settings.inputStaleFor, loop.cfg.inputGuard.staleAt.Sub(t0))
	}
}

// Review finding: a presence write failure during retiming must be logged and kept for retry.
func TestWakeDraftSensorPresenceErrorLogged(t *testing.T) {
	h, t0, off, calls, fail := probeHeld3343(t)
	*fail = errors.New("disk full")
	*off = 160 * time.Second
	h.cfg.inputGuard.submitTime = func() time.Time { return t0.Add(160 * time.Second) }
	h.now = t0.Add(162 * time.Second)
	out := captureWakeStderr(t, func() { h.cfg.observeArmedInput() })
	if *calls != 1 || h.cfg.pendingDoorbellStatus == nil || !strings.Contains(out, "disk full") {
		t.Fatalf("calls %d pending %v stderr %q", *calls, h.cfg.pendingDoorbellStatus, out)
	}
	t.Logf("stderr: %s", strings.TrimSpace(out))
}
