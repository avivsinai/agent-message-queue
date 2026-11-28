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
	view := s.Retro(since, t0)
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
	const wantLine = "Owner wait: 11h over 3 items (blocking: 6h over 1) · waiting now: 1, oldest 30h"
	if !strings.Contains(out.String(), wantLine) {
		t.Fatalf("retro text =\n%s\nwant line %q", out.String(), wantLine)
	}
}
