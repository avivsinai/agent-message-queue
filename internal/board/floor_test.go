package board

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/harness"
)

// Each seat gets the first state its evidence supports; an abandoned
// mailbox that receives mail folds into the dormant count.
func TestStationStates(t *testing.T) {
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	resets := now.Add(48 * time.Hour)
	limit := &usage.Limit{Kind: "reached", Name: "seven_day", ResetsAt: &resets, AsOf: now.Add(-2 * time.Hour)}
	seat := func(presenceAge time.Duration, unread int, oldest time.Duration) RosterAgent {
		return RosterAgent{RosterEntry: RosterEntry{
			Session: "s1", Handle: "worker", ValidHandle: true, Counted: true, PresenceStatus: "active",
			PresenceAgeSeconds: presenceAge.Seconds(), UnreadCount: unread, OldestUnreadAgeSeconds: oldest.Seconds(),
		}}
	}
	live := func(a RosterAgent) RosterAgent { a.PresenceSource = "notifier_live"; return a }

	working := live(seat(5*time.Minute, 0, 0))
	working.LimitReached = limit
	working.Usage = []Usage{{Window: usage.Window5h, AsOf: now.Add(-5 * time.Minute)}}
	limited := live(seat(3*time.Hour, 0, 0))
	limited.LimitReached = limit
	accountActive := live(seat(2*time.Hour, 0, 0))
	accountActive.LimitReached, accountActive.AccountActiveAt = limit, now.Add(-time.Hour)
	// AMQ read 20 min before the render: mail 40 min old then, usage 30
	// min before the read, so the seat worked after the mail arrived.
	lateRender := live(seat(0, 1, 40*time.Minute))
	lateRender.Usage = []Usage{{Window: usage.Window5h, AsOf: now.Add(-50 * time.Minute)}}
	uncounted := live(seat(0, 0, 0))
	uncounted.Counted, uncounted.CountError, uncounted.PresenceStatus = false, "permission denied", "unknown"
	sentBeforeMail := live(seat(time.Minute, 27, 8*time.Hour))
	sentBeforeMail.LastSentAt = now.Add(-9 * time.Hour)
	sentAfterMail := live(seat(time.Minute, 27, 8*time.Hour))
	sentAfterMail.LastSentAt = now.Add(-time.Hour)
	// The dialog facts come from doctor --ops dated at its read; the wait
	// grows with the render time, so a 4-minute-old prompt at the read is
	// past dialog_wait by the render.
	promptOpen := live(seat(time.Minute, 0, 0))
	promptOpen.Dialog = &RosterDialog{State: "open", OpenedAt: now.Add(-4 * time.Minute).Format(time.RFC3339), AgeSeconds: 240, Harness: harness.Claude, What: "Bash"}
	// Field, 2026-11-06: a session sat 8 hours on an unanswered prompt. The
	// marker is past the wake's quiet hold, so it is unconfirmed, not gone:
	// the seat reads may-still-wait instead of folding into Idle.
	promptStale := live(seat(3*time.Hour, 0, 0))
	promptStale.Dialog = &RosterDialog{State: "unconfirmed", OpenedAt: now.Add(-3 * time.Hour).Format(time.RFC3339), AgeSeconds: 3 * 3600, Harness: harness.Pi, What: "ui_prompt"}
	// A Cursor marker opens on every tool call, so it proves nothing: the
	// doctor reports not_assessed and the seat keeps its mail state.
	promptCursor := seat(9*time.Hour, 3, 5*time.Hour)
	promptCursor.Dialog = &RosterDialog{State: "not_assessed", Harness: harness.Cursor}

	for _, tc := range []struct {
		name  string
		seat  RosterAgent
		owns  bool
		state StationState
		// read is how long before the render AMQ was read.
		read time.Duration
	}{
		{"working after its limit was read", working, false, StationWorking, 0},
		{"idle; its account was active after the limit was read", accountActive, false, StationIdle, 0},
		// Observed in the 2026-11-01 live render: live33c/claude, a wake with
		// no agent work, read Working because the wake refreshes presence.
		{"idle with fresh wake presence", live(seat(time.Minute, 0, 0)), false, StationIdle, 0},
		// Review of the Floor build: unread ages date from the AMQ read, so
		// a later render must not turn this seat Stalled.
		{"idle when rendered after the read", lateRender, false, StationIdle, 20 * time.Minute},
		{"stalled", seat(9*time.Hour, 3, 5*time.Hour), false, StationStalled, 0},
		// Field, 2026-11-26: a pi seat with a live wake, 27 unread for 8 hours
		// and no usage record read Unknown, and check reported nothing.
		{"stalled from its own mail activity", sentBeforeMail, false, StationStalled, 0},
		{"idle when it sent after the mail arrived", sentAfterMail, false, StationIdle, 0},
		{"open prompt outranks the mail rules", promptOpen, false, StationDialog, 0},
		{"an old unconfirmed marker may still wait", promptStale, false, StationDialogMay, 0},
		{"measured work beats an unconfirmed marker", func() RosterAgent {
			a := promptStale
			a.Usage = []Usage{{Window: usage.Window5h, AsOf: now.Add(-5 * time.Minute)}}
			return a
		}(), false, StationWorking, 0},
		{"a cursor seat's dialog is never assessed", promptCursor, false, StationStalled, 0},
		{"limit", limited, false, StationLimit, 0},
		{"off", seat(72*time.Hour, 0, 0), true, StationOff, 0},
		{"unknown", uncounted, false, StationUnknown, 0},
		{"dormant", seat(40*24*time.Hour, 2, 3*time.Hour), false, stationDormant, 0},
	} {
		st := newStation(tc.seat, tc.owns, now.Add(-tc.read), cfg, now)
		if st.State != tc.state {
			t.Errorf("%s: state %q (%s), want %q", tc.name, st.State, st.StateWhy, tc.state)
		}
		if tc.state == StationStalled {
			problems, err := Check(Model{PublishedAt: now, Stations: []Station{st}}, cfg, now)
			if err != nil || len(problems) != 1 || problems[0].Kind != ProblemSeatStalled {
				t.Errorf("%s: check = %+v, %v; want one %s", tc.name, problems, err, ProblemSeatStalled)
			}
		}
	}
	// An unknown harness prints no label, not "other".
	if s := summarizeStation(Station{Harness: harness.Other}, nil, now); s.Harness != "" {
		t.Errorf("unknown harness label = %q, want none", s.Harness)
	}
	if st := newStation(working, false, now, cfg, now); st.LimitNote == "" || st.Limit == nil {
		t.Errorf("a seat active after its limit was read keeps the limit as a note: %+v", st)
	}
	// The state table must put the prompt wait before every state the mail
	// rules would give the same seat.
	if s := newStation(promptOpen, false, now, cfg, now); s.State != StationDialog || s.StateWhy == "" {
		t.Errorf("open prompt state = %q (%s), want waits_on_prompt with a why", s.State, s.StateWhy)
	}
	if s := newStation(promptStale, false, now, cfg, now); s.State != StationDialogMay || !strings.Contains(s.StateWhy, "not confirmed") {
		t.Errorf("stale marker state = %q (%s / %s), want may wait on a prompt, not confirmed", s.State, s.StateWhy, s.DialogMay)
	}
}

// Observed 2026-11-01: the account claude:~/.claude reported its 7-day limit
// reached with worker session1/claude, and the published roster showed no
// limit on that worker, because the projection restored the usage view but
// not its per-worker facts.
func TestProjectAttachesAccountLimitToWorker(t *testing.T) {
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	resets := now.Add(48 * time.Hour)
	s := Snapshot{Tasks: map[string]Task{}, Facts: map[string]AliasFact{}, Messages: map[string]Message{}}
	s.Input.Results = []NamedResult{{Name: "amq", Result: Result{
		Status: StatusOK, ObservedAt: now,
		AMQ:    &AMQContext{Sessions: []SessionInfo{{Name: "session1", Path: "/q/session1"}}},
		Roster: []RosterEntry{{Session: "session1", Handle: "claude", ValidHandle: true, Counted: true, PresenceSource: "notifier_live"}},
	}}}
	s.Usage = &UsageView{Accounts: []AccountUsage{{
		Key: "claude:~/.claude", Harness: usage.Claude,
		Limits:  []usage.Limit{{Kind: "reached", Name: "seven_day", ResetsAt: &resets, AsOf: now.Add(-48 * time.Hour)}},
		Workers: []WorkerUsage{{Session: "session1", Handle: "claude", Usage: []Usage{{Window: usage.Window5h, Fresh: 10, AsOf: now}}}},
	}}}

	m := s.Project(DefaultConfig(), now, "test")
	if len(m.Roster) != 1 || len(m.Roster[0].Agents) != 1 {
		t.Fatalf("roster = %+v, want session1/claude", m.Roster)
	}
	a := m.Roster[0].Agents[0]
	if a.LimitReached == nil || a.LimitReached.Name != "seven_day" || len(a.Usage) != 1 {
		t.Errorf("session1/claude has limit %+v and usage %+v, want the account's seven_day limit and its spend", a.LimitReached, a.Usage)
	}
}

// Pre-merge review: a seat on two limited accounts read Idle, because the
// limit of one account was rebutted by the spend of the other.
func TestAccountLimitIsRebuttedOnlyByItsOwnAccount(t *testing.T) {
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	resets := now.Add(48 * time.Hour)
	s := Snapshot{Tasks: map[string]Task{}, Facts: map[string]AliasFact{}, Messages: map[string]Message{}}
	s.Input.Results = []NamedResult{{Name: "amq", Result: Result{
		Status: StatusOK, ObservedAt: now,
		AMQ:    &AMQContext{Sessions: []SessionInfo{{Name: "session1", Path: "/q/session1"}}},
		Roster: []RosterEntry{{Session: "session1", Handle: "claude", ValidHandle: true, Counted: true, PresenceSource: "notifier_live"}},
	}}}
	seat := []WorkerUsage{{Session: "session1", Handle: "claude", Usage: []Usage{{Window: usage.Window5h, Fresh: 10, AsOf: now.Add(-4 * time.Hour)}}}}
	s.Usage = &UsageView{Accounts: []AccountUsage{{
		Key: "claude:~/.claude", Harness: usage.Claude,
		Limits:  []usage.Limit{{Kind: "reached", Name: "five_hour", ResetsAt: &resets, AsOf: now.Add(-5 * time.Hour)}},
		Other:   []Usage{{Window: usage.Window5h, Fresh: 10, AsOf: now.Add(-time.Hour)}},
		Workers: seat,
	}, {
		Key: "codex:~/.codex", Harness: usage.Codex,
		Limits:  []usage.Limit{{Kind: "reached", Name: "seven_day", ResetsAt: &resets, AsOf: now.Add(-3 * time.Hour)}},
		Workers: seat,
	}}}

	a := s.Project(DefaultConfig(), now, "test").Roster[0].Agents[0]
	if a.LimitReached == nil || a.LimitReached.Name != "seven_day" || a.AccountActiveAt.After(a.LimitReached.AsOf) {
		t.Errorf("limit %+v, account active at %v; want the codex seven_day limit with no activity after it", a.LimitReached, a.AccountActiveAt)
	}
}

// Field, 2026-11-25: the board showed a 40-hour-old snapshot as current; a fresh wake does not make the note fresh.
func TestStationNoteUsesItsOwnTimestamp(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	for _, row := range []struct{ name, at, want string }{
		{"old note", now.Add(-2 * time.Hour).Format(time.RFC3339), ""},
		{"young note", now.Add(-5 * time.Minute).Format(time.RFC3339), "waiting (5m ago)"},
		{"legacy record", "", "waiting (age unknown)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			a := RosterAgent{RosterEntry: RosterEntry{Session: "s1", Handle: "alpha", ValidHandle: true, Counted: true, PresenceSource: "notifier_live", PresenceStatus: "active", Note: "waiting", NoteAt: row.at}}
			if got := newStation(a, false, now.Add(-time.Hour), DefaultConfig(), now).Says; got != row.want {
				t.Fatalf("note=%q want %q", got, row.want)
			}
		})
	}
}

// A may wait and a working fact: the table order rules. The unconfirmed
// marker never outranks measured work inside the window, and the may words
// keep their facts wherever they land.
func TestStationMayWaitLosesToWorking(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	a := RosterAgent{RosterEntry: RosterEntry{
		Session: "s1", Handle: "worker", ValidHandle: true, Counted: true, PresenceStatus: "active",
		Dialog: &RosterDialog{State: "unconfirmed", OpenedAt: now.Add(-3 * time.Hour).Format(time.RFC3339), AgeSeconds: 3 * 3600, Harness: harness.Pi, What: "ui_prompt"},
	}}
	// Working: a usage record inside the window beats the may.
	a.Usage = []Usage{{Window: usage.Window5h, AsOf: now.Add(-5 * time.Minute)}}
	if st := newStation(a, false, now, cfg, now); st.State != StationWorking || st.DialogMay == "" {
		t.Fatalf("state = %q (%s), want working with the may note kept (%q)", st.State, st.StateWhy, st.DialogMay)
	}
	// With no work evidence the may wait reads as its own state, after
	// every confirmed rule: drop the live wake too, so no other fact
	// beats the may.
	a.Usage = nil
	a.PresenceStatus = ""
	a.PresenceSource = "notifier_live"
	st := newStation(a, false, now, cfg, now)
	if st.State != StationDialogMay {
		t.Fatalf("state = %q (%s), want may wait on a prompt", st.State, st.StateWhy)
	}
	if st.DialogMay != "" || !strings.Contains(st.StateWhy, "may still show a prompt") || !strings.Contains(st.StateWhy, "not confirmed") {
		t.Fatalf("why = %q, want the may words in the state why", st.StateWhy)
	}
	// The may state is ordered after Working in the Floor's rule order.
	if slices.Index(StationStates, StationDialogMay) < slices.Index(StationStates, StationWorking) {
		t.Error("may_wait_on_prompt must read after working in the state table")
	}
}

// The may wait wins only over the states that read nothing: Idle, Off and
// Unknown lose to it; a Limit reached, a Stalled or a Working seat never
// reads as a prompt may, and a confirmed prompt was never a may at all.
func TestStationMayWaitWinsOverIdleOffUnknown(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	base := RosterAgent{RosterEntry: RosterEntry{
		Session: "s1", Handle: "dim", ValidHandle: true, Counted: true,
		Dialog: &RosterDialog{State: "unconfirmed", OpenedAt: now.Add(-3 * time.Hour).Format(time.RFC3339), AgeSeconds: 3 * 3600, Harness: harness.Pi, What: "ui_prompt"},
	}}
	// Off: no wake, no activity fact.
	off := base
	off.PresenceStatus = ""
	off.PresenceSource = "notifier_live"
	if st := newStation(off, false, now, cfg, now); st.State != StationDialogMay {
		t.Errorf("off seat = %q (%s), want the may wait", st.State, st.StateWhy)
	}
	// Unknown: the inbox is not counted.
	unknown := base
	unknown.Counted = false
	unknown.PresenceStatus = ""
	unknown.PresenceSource = "notifier_live"
	if st := newStation(unknown, false, now, cfg, now); st.State != StationDialogMay {
		t.Errorf("unknown seat = %q (%s), want the may wait", st.State, st.StateWhy)
	}
	// Idle: a live wake, no unread.
	idle := base
	idle.PresenceStatus = "active"
	idle.PresenceSource = "notifier_live"
	if st := newStation(idle, false, now, cfg, now); st.State != StationDialogMay {
		t.Errorf("idle seat = %q (%s), want the may wait", st.State, st.StateWhy)
	}
	// Limit reached never loses to the may.
	limited := base
	limited.PresenceStatus = ""
	limited.PresenceSource = "notifier_live"
	resets := now.Add(2 * time.Hour)
	limited.LimitReached = &usage.Limit{Kind: "reached", Name: "five_hour", ResetsAt: &resets, AsOf: now.Add(-time.Minute), Source: "transcript-rejection"}
	if st := newStation(limited, false, now, cfg, now); st.State != StationLimit {
		t.Errorf("limited seat = %q (%s), want limit reached over the may", st.State, st.StateWhy)
	}
	// Working never loses: the measured-work case is the earlier test's.
	working := base
	working.Usage = []Usage{{Window: usage.Window5h, AsOf: now.Add(-5 * time.Minute)}}
	if st := newStation(working, false, now, cfg, now); st.State != StationWorking {
		t.Errorf("working seat = %q (%s), want working over the may", st.State, st.StateWhy)
	}
	// A confirmed prompt was never a may.
	confirmed := base
	confirmed.Dialog = &RosterDialog{State: "open", OpenedAt: now.Add(-time.Hour).Format(time.RFC3339), AgeSeconds: 3600, Harness: harness.Claude, What: "Bash"}
	if st := newStation(confirmed, false, now, cfg, now); st.State != StationDialog || st.DialogMay != "" {
		t.Errorf("confirmed seat = %q (%s), want the confirmed prompt state", st.State, st.StateWhy)
	}
}
