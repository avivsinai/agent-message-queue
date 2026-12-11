package board

// Regression: floor sent seven seat_silent_on_work notices to agy for
// "32u3 PR1 store gate after peer @ 22f591e4" although its bead had closed
// a week earlier. closedRequestBead only honored context.task_ref, so a
// request linked by a full bead-id mention in its subject or thread name
// (the handoff form that predates task_ref) nudged forever.

import (
	"testing"
	"time"
)

func TestClosedRequestBeadFromMention(t *testing.T) {
	now := time.Date(2026, 12, 11, 3, 0, 0, 0, time.UTC)
	newSnapshot := func(beadsStatus SourceStatus, beadState string) Snapshot {
		s := requestSnapshot()
		s.Input.Results = append(s.Input.Results, NamedResult{Name: "beads", Result: Result{
			Status:  beadsStatus,
			BeadIDs: map[string]string{"demo-proj-32u3": beadState},
		}})
		return s
	}

	cases := []struct {
		name       string
		subject    string
		thread     string
		labels     []string
		beadsRead  SourceStatus
		beadState  string
		fromProj   string
		context    map[string]any
		wantClosed string
	}{
		{name: "thread name mention", subject: "PR1 store gate after peer @ 22f591e4", thread: "beads/demo-proj-32u3", beadsRead: StatusOK, beadState: "closed", wantClosed: "demo-proj-32u3"},
		{name: "subject full id mention", subject: "demo-proj-32u3 PR1 store gate", thread: "p2p/a__b", beadsRead: StatusOK, beadState: "closed", wantClosed: "demo-proj-32u3"},
		{name: "label mention", subject: "store gate", thread: "p2p/a__b", labels: []string{"demo-proj-32u3"}, beadsRead: StatusOK, beadState: "closed", wantClosed: "demo-proj-32u3"},
		{name: "open bead keeps nudging", subject: "demo-proj-32u3 PR1 store gate", thread: "p2p/a__b", beadsRead: StatusOK, beadState: "in_progress"},
		{name: "partial tracker coverage keeps nudging", subject: "demo-proj-32u3 PR1 store gate", thread: "p2p/a__b", beadsRead: StatusDegraded, beadState: "closed"},
		{name: "foreign project request keeps nudging", subject: "demo-proj-32u3 PR1 store gate", thread: "p2p/a__b", beadsRead: StatusOK, beadState: "closed", fromProj: "other"},
		{name: "unlinked request keeps nudging", subject: "store gate after peer", thread: "p2p/a__b", beadsRead: StatusOK, beadState: "closed"},
		{name: "invalid task_ref ignores closed mention", subject: "demo-proj-32u3 PR1 store gate", thread: "p2p/a__b", beadsRead: StatusOK, beadState: "closed", context: map[string]any{"task_ref": "bad ref"}},
		{name: "open task_ref ignores closed mention", subject: "demo-proj-32u3 PR1 store gate", thread: "p2p/a__b", beadsRead: StatusOK, beadState: "closed", context: map[string]any{"task_ref": "demo-proj-live"}},
		{name: "closed task_ref wins without mention", subject: "PR1 store gate", thread: "p2p/a__b", beadsRead: StatusOK, beadState: "closed", context: map[string]any{"task_ref": "demo-proj-32u3"}, wantClosed: "demo-proj-32u3"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ask := requestMessage("ask-1", "review_request", tc.thread, "lead", []string{"worker"}, "s1", now.Add(-240*time.Hour))
			ask.Subject = tc.subject
			ask.Labels = tc.labels
			ask.FromProject = tc.fromProj
			ask.Context = tc.context
			s := newSnapshot(tc.beadsRead, tc.beadState)
			s.Input.Results[2].Result.BeadIDs["demo-proj-live"] = "open"
			got := s.closedRequestBead(ask)
			if got != tc.wantClosed {
				t.Fatalf("closedRequestBead = %q, want %q", got, tc.wantClosed)
			}
		})
	}
}

// Regression: PR 2259 review head 3c299e8d found mention resolution chose
// the parent's closed state over the child's open state.
func TestClosedRequestBeadPrefersChildStatus(t *testing.T) {
	ask := requestMessage("ask-1", "review_request", "p2p/a__b", "lead", []string{"worker"}, "s1", time.Now().Add(-time.Hour))
	ask.Subject = "demo-proj-ypx9.1 child of demo-proj-ypx9"
	s := requestSnapshot()
	s.Input.Results = append(s.Input.Results, NamedResult{Name: "beads", Result: Result{Status: StatusOK, BeadIDs: map[string]string{
		"demo-proj-ypx9.1": "open",
		"demo-proj-ypx9":   "closed",
	}}})
	if got := s.closedRequestBead(ask); got != "" {
		t.Fatalf("closedRequestBead = %q, want empty while mentioned child is open", got)
	}
}

// Regression: PR 2259 review head 3c299e8d found one closed mention
// suppressed silence for a request that still had an open related bead.
func TestClosedRequestBeadRequiresEveryMentionClosed(t *testing.T) {
	ask := requestMessage("ask-1", "review_request", "p2p/a__b", "lead", []string{"worker"}, "s1", time.Now().Add(-time.Hour))
	ask.Subject = "demo-proj-ypx9.1 and demo-proj-ypx9"
	s := requestSnapshot()
	s.Input.Results = append(s.Input.Results, NamedResult{Name: "beads", Result: Result{Status: StatusOK, BeadIDs: map[string]string{
		"demo-proj-ypx9.1": "open",
		"demo-proj-ypx9":   "closed",
	}}})
	if got := s.closedRequestBead(ask); got != "" {
		t.Fatalf("closedRequestBead = %q, want empty while one mentioned bead is open", got)
	}
}

func TestSilentOnWorkSuppressedForMentionedClosedBead(t *testing.T) {
	now := time.Date(2026, 12, 11, 3, 0, 0, 0, time.UTC)
	ask := requestMessage("ask-1", "review_request", "beads/demo-proj-32u3", "lead", []string{"worker"}, "s1", now.Add(-240*time.Hour))
	ask.Subject = "PR1 store gate after peer @ 22f591e4"
	ask.Copies = []MessageCopy{{Root: "/base", Session: "s1", Agents: []string{"worker"}}}
	s := requestSnapshot(ask)
	s.PublishedAt = now
	s.Input.Results = append(s.Input.Results, NamedResult{Name: "beads", Result: Result{
		Status:  StatusOK,
		BeadIDs: map[string]string{"demo-proj-32u3": "closed"},
	}})
	m := s.Project(DefaultConfig(), now, "test")
	for _, w := range m.openWork {
		if w.Key == ask.Key {
			t.Fatalf("closed-bead request still in openWork: %+v", w)
		}
	}
	problems, err := Check(s.ProjectCheck(DefaultConfig(), now, Freshness{}), DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		if p.Kind == ProblemSeatSilentOnWork && p.Request == ask.Key {
			t.Fatalf("silence nudge emitted for closed-bead request: %+v", p)
		}
	}
}
