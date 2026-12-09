package board

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// The owner-wait line measures waiting time on the human's own obligations:
// a closed question waits until its close, an open one waits to now, and an
// opener older than the period waits from since. Regression seat: bead
// agent-message-queue-x36b.6, part A; the numbers and the text line are red
// on main, which prints no owner wait at all.
func TestRetroOwnerWaitCountsTheHumanObligations(t *testing.T) {
	t0 := requestNow
	const notBlocking = `{"decision":{"options":[{"label":"A"},{"label":"B"}],"blocking":false}}`
	const blocking = `{"decision":{"options":[{"label":"A"},{"label":"B"}],"blocking":true}}`
	withDecision := func(m Message, raw string) Message {
		m.Context = map[string]any{}
		if err := json.Unmarshal([]byte(raw), &m.Context); err != nil {
			t.Fatal(err)
		}
		return m
	}
	ask2h := requestMessage("q2h", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", t0.Add(-7*time.Hour))
	ask2h = withDecision(ask2h, notBlocking)
	done2h := requestMessage("done2h", "status", ask2h.Thread, reservedHuman, []string{"lead"}, "s1", t0.Add(-5*time.Hour), "q2h")
	done2h.Labels = []string{"done"}
	ask5h := requestMessage("q5h", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s2", t0.Add(-7*time.Hour))
	done5h := requestMessage("done5h", "status", ask5h.Thread, reservedHuman, []string{"lead"}, "s2", t0.Add(-2*time.Hour), "q5h")
	done5h.Labels = []string{"done"}
	ask30h := requestMessage("q30h", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", t0.Add(-30*time.Hour))
	ask30h = withDecision(ask30h, blocking)
	noise := requestMessage("agent-ask", "todo", "p2p/lead__agent", "lead", []string{"worker"}, "s1", t0.Add(-time.Hour))
	s := requestSnapshot(ask2h, done2h, ask5h, done5h, ask30h, noise)
	since := t0.Add(-6 * time.Hour)
	view := s.Retro(since, t0, DefaultConfig())
	w := view.OwnerWait
	if w == nil {
		t.Fatal("OwnerWait = nil, want a measurement")
	}
	if w.Items != 3 || w.Seconds != (1+4+6)*3600.0 {
		t.Fatalf("Items=%d Seconds=%v, want 3 items and 39600s (2h closed but 1h in-period after the clip, 5h closed but 4h in-period, 6h of the open 30h)", w.Items, w.Seconds)
	}
	if w.BlockingItems != 1 || w.BlockingSeconds != 6*3600.0 {
		t.Fatalf("blocking = %d over %vs, want 1 over 21600s (the still-open blocking question)", w.BlockingItems, w.BlockingSeconds)
	}
	if w.WaitingNow != 1 || w.OldestNowSeconds != 30*3600.0 {
		t.Fatalf("waiting now = %d oldest %vs, want 1 and 108000s (the open opener's unclipped age)", w.WaitingNow, w.OldestNowSeconds)
	}
	if w.LowerBound {
		t.Fatal("LowerBound = true, want exact with a complete history")
	}
	out := &strings.Builder{}
	if err := s.WriteRetroText(out, view, "6h"); err != nil {
		t.Fatal(err)
	}
	const wantLine = "Owner wait: 11 h over 3 items (blocking: 6 h over 1) · waiting now: 1, oldest 30 h"
	if !strings.Contains(out.String(), wantLine) {
		t.Fatalf("retro text =\n%s\nwant line %q", out.String(), wantLine)
	}

	// Expiry is the user's setting, not the default: off, the 30 h item still
	// counts to now; an age shorter than the item ends it at the expiry.
	off := DefaultConfig()
	off.ObligationMaxAge = "0"
	w = s.Retro(since, t0, off).OwnerWait
	if w.Items != 3 || w.Seconds != (1+4+6)*3600.0 || w.WaitingNow != 1 {
		t.Fatalf("expiry off: Items=%d Seconds=%v waiting=%d, want the same 3 items, 39600s, 1 waiting", w.Items, w.Seconds, w.WaitingNow)
	}
	short := DefaultConfig()
	short.ObligationMaxAge = "12h"
	w = s.Retro(since, t0, short).OwnerWait
	if w.Items != 2 || w.Seconds != (1+4)*3600.0 {
		t.Fatalf("expiry 12h: Items=%d Seconds=%v, want 2 items and 18000s (the 30h item expired 18h ago, entirely before the period)", w.Items, w.Seconds)
	}
	if w.WaitingNow != 0 || w.OldestNowSeconds != 0 {
		t.Fatalf("expiry 12h: waiting now = %d oldest %v, want none (the open item expired)", w.WaitingNow, w.OldestNowSeconds)
	}
}

// The owner-wait line says which of the three coverage cases holds, and
// prints on both paths of WriteRetroText.
func TestRetroOwnerWaitTextCoversTheThreeHistoryCases(t *testing.T) {
	t0 := requestNow
	absent := requestSnapshot()
	absent.Input.Results = absent.Input.Results[:1]
	partial := requestSnapshot()
	partial.Input.Results[1].Result.Coverage = Coverage{Truncated: 1}
	for _, tc := range []struct {
		name string
		snap Snapshot
		want string
	}{
		{"absent history", absent, "Owner wait: unknown (no request history in this snapshot)."},
		{"partial history, zero items", partial, "Owner wait: unknown (the request history is partial)."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := tc.snap.Retro(t0.Add(-time.Hour), t0, DefaultConfig())
			if tc.name != "absent history" && view.OwnerWait == nil {
				t.Fatal("OwnerWait = nil, want an empty measurement")
			}
			out := &strings.Builder{}
			if err := tc.snap.WriteRetroText(out, view, "1h"); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Fatalf("retro text =\n%s\nwant line %q", out.String(), tc.want)
			}
		})
	}
}

// A still-open owner item opened before the period is owner wait with no
// request of the period: both lines print.
func TestRetroOwnerWaitLinePrintsWhenNoRequestOpenedInThePeriod(t *testing.T) {
	t0 := requestNow
	ask := requestMessage("q", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", t0.Add(-48*time.Hour))
	s := requestSnapshot(ask)
	view := s.Retro(t0.Add(-time.Hour), t0, DefaultConfig())
	if view.Requests != 0 {
		t.Fatalf("Requests = %d, want none of the period", view.Requests)
	}
	if view.OwnerWait == nil || view.OwnerWait.Items != 1 || view.OwnerWait.WaitingNow != 1 || view.OwnerWait.Seconds != 3600 {
		t.Fatalf("OwnerWait = %+v, want the pre-period item waiting 1h", view.OwnerWait)
	}
	out := &strings.Builder{}
	if err := s.WriteRetroText(out, view, "1h"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"No requests in this period.", "Owner wait: 1 h over 1 item · waiting now: 1, oldest 2 d"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("retro text =\n%s\nwant it to hold %q", out.String(), want)
		}
	}
}

// A closed obligation contributes its in-period interval but never counts
// as waiting now. The defensive branch for a closed obligation whose
// closing time is unreadable cannot be reached through requestNamespaces:
// the reduction skips any entry whose created stamp it cannot read before
// it can close anything, and act sets Closed and ClosedBy together — so no
// fixture hands ownerWait a closed obligation with a zero close time, and
// the guard stays as fail-safe without a test row.
func TestRetroOwnerWaitClosedObligationIsNeverWaitingNow(t *testing.T) {
	t0 := requestNow
	ask := requestMessage("q", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", t0.Add(-5*time.Hour))
	done := requestMessage("done", "status", ask.Thread, reservedHuman, []string{"lead"}, "s1", t0.Add(-30*time.Minute), "q")
	done.Labels = []string{"done"}
	s := requestSnapshot(ask, done)
	w := s.ownerWait(t0.Add(-time.Hour), t0, t0, DefaultConfig())
	if w == nil {
		t.Fatal("OwnerWait = nil, want a measurement")
	}
	if w.Items != 1 || w.Seconds != 30*60.0 {
		t.Fatalf("Items=%d Seconds=%v, want 1 item and 1800s (opener 5h ago, closed 30m ago, clipped to the period)", w.Items, w.Seconds)
	}
	if w.WaitingNow != 0 {
		t.Fatalf("WaitingNow = %d, want none: the obligation is closed", w.WaitingNow)
	}
	if w.LowerBound {
		t.Fatal("LowerBound = true, want exact with a complete history")
	}
}

// A not-valid block is not counted as blocking: the count goes through the
// one board reader, which refuses a message whose context repeats a key.
// Red when ownerWait read format.ParseDecision directly, which counted it.
func TestRetroOwnerWaitDoesNotCountANotValidBlockAsBlocking(t *testing.T) {
	t0 := requestNow
	ask := requestMessage("qdup", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", t0.Add(-7*time.Hour))
	ask.ContextError = "context.decision.blocking"
	ask = func() Message {
		m := ask
		m.Context = map[string]any{}
		if err := json.Unmarshal([]byte(`{"decision":{"options":[{"label":"A"},{"label":"B"}],"blocking":true}}`), &m.Context); err != nil {
			t.Fatal(err)
		}
		return m
	}()
	s := requestSnapshot(ask)
	view := s.Retro(t0.Add(-6*time.Hour), t0, DefaultConfig())
	w := view.OwnerWait
	if w == nil {
		t.Fatal("OwnerWait = nil, want a measurement")
	}
	if w.BlockingItems != 0 {
		t.Fatalf("BlockingItems = %d, want 0: a not-valid block is not counted as blocking", w.BlockingItems)
	}
}
