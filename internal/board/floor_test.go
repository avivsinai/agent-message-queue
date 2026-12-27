package board

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/presence"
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
			PresenceAgeSeconds: presenceAge.Seconds(), UnreadCount: unread, OldestUnreadAgeSeconds: oldest.Seconds(), EligibleCount: unread, OldestEligibleUnreadAgeSeconds: oldest.Seconds(),
		}}
	}
	live := func(a RosterAgent) RosterAgent { a.PresenceSource = "notifier_live"; return a }

	working := live(seat(5*time.Minute, 0, 0))
	working.LimitReached = limit
	working.Usage = []Usage{{Window: usage.Window5h, AsOf: now.Add(-5 * time.Minute)}}
	limited := live(seat(3*time.Hour, 0, 0))
	limited.LimitReached = limit
	limited.Usage = []Usage{{Window: usage.Window5h, AsOf: now.Add(-2 * time.Hour)}}
	accountActive := live(seat(2*time.Hour, 0, 0))
	accountActive.LimitReached, accountActive.AccountActiveAt, accountActive.Usage = limit, now.Add(-time.Hour), []Usage{{Window: usage.Window5h, AsOf: now.Add(-30 * time.Minute)}}
	// AMQ read 20 min before the render: mail 40 min old then, usage 30
	// min before the read, so the seat worked after the mail arrived.
	lateRender := live(seat(0, 1, 40*time.Minute))
	lateRender.Usage = []Usage{{Window: usage.Window5h, AsOf: now.Add(-50 * time.Minute)}}
	uncounted := live(seat(0, 0, 0))
	uncounted.Counted, uncounted.CountError, uncounted.PresenceStatus = false, "permission denied", "unknown"
	// A dormant seat whose doctor object exists but proves no prompt:
	// stale unread mail, no wake, no work, no recent activity.
	dormantWithDialog := func(state string) RosterAgent {
		a := seat(48*time.Hour, 2, 48*time.Hour)
		a.Dialog = &RosterDialog{State: state, Harness: harness.Claude}
		return a
	}
	sentBeforeMail := live(seat(time.Minute, 27, 8*time.Hour))
	sentBeforeMail.LastSentAt = now.Add(-9 * time.Hour)
	sentAfterMail := live(seat(time.Minute, 27, 8*time.Hour))
	sentAfterMail.LastSentAt, sentAfterMail.Usage = now.Add(-time.Hour), []Usage{{Window: usage.Window5h, AsOf: now.Add(-2 * time.Hour)}}
	// The dialog facts come from doctor --ops dated at its read; the wait
	// grows with the render time, so a 4-minute-old prompt at the read is
	// past dialog_wait by the render.
	promptOpen := live(seat(time.Minute, 0, 0))
	promptOpen.Dialog = &RosterDialog{State: "open", OpenedAt: now.Add(-4 * time.Minute).Format(time.RFC3339), AgeSeconds: 240, Harness: harness.Claude, What: "Bash"}
	// Field, 2026-11-06: a session sat 8 hours on an unanswered prompt. The
	// marker is past the wake's quiet hold, so it is unconfirmed, not gone:
	// the seat reads may-still-wait instead of folding into Off.
	promptStale := live(seat(3*time.Hour, 0, 0))
	promptStale.Dialog = &RosterDialog{State: "unconfirmed", OpenedAt: now.Add(-3 * time.Hour).Format(time.RFC3339), AgeSeconds: 3 * 3600, Harness: harness.Pi, What: "ui_prompt"}
	// A Cursor marker opens on every tool call, so it proves nothing: the
	// doctor reports not_assessed and the seat keeps its mail state.
	promptCursor := seat(9*time.Hour, 3, 5*time.Hour)
	promptCursor.Dialog = &RosterDialog{State: "not_assessed", Harness: harness.Cursor}
	staleMailNoWake := seat(9*time.Hour, 3, 5*time.Hour)
	staleMailNoWake.LastReadAt = now.Add(-6*time.Hour - time.Second)
	// last activity recorded before the unread mail arrival
	staleMailNoWake.PresenceSource = "notifier_live"
	// A cursor seat with a live wake and recent mail activity is stalled,
	// not Off. Its unassessed prompt marker must not turn that into Dialog.
	promptCursor.LastReadAt = now.Add(-6*time.Hour - time.Second)
	promptCursor.PresenceSource = "notifier_live"
	// Presence 20 min old and a live wake: the newest usage is 2 h old,
	// outside the liveness window, so the seat is not Working (P1-1) - it
	// reads Quiet.
	staleUsageFreshWake := live(seat(20*time.Minute, 0, 0))
	staleUsageFreshWake.Usage = []Usage{{Window: usage.Window5h, AsOf: now.Add(-2 * time.Hour)}}
	// Its twin: presence 20 min old, NO wake, usage 5 h old - Off, though
	// e4eda356 read Working from the presence alone.
	deadProcess := seat(20*time.Minute, 0, 0)
	deadProcess.Usage = []Usage{{Window: usage.Window5h, AsOf: now.Add(-5 * time.Hour)}}
	// A measured seat with nothing inside the liveness window reads Quiet
	// with a live wake, and Off without one.
	quietMeasured := live(seat(time.Hour, 0, 0))
	quietMeasured.Usage = []Usage{{Window: usage.Window5h, AsOf: now.Add(-2 * time.Hour)}}
	quietNoWake := seat(time.Hour, 0, 0)
	quietNoWake.Usage = []Usage{{Window: usage.Window5h, AsOf: now.Add(-2 * time.Hour)}}
	for _, tc := range []struct {
		name  string
		seat  RosterAgent
		owns  bool
		state StationState
		// read is how long before the render AMQ was read.
		read time.Duration
	}{
		{"working after its limit was read", working, false, StationWorking, 0},
		// The account-active row's fixture now carries usage (spent 30 min
		// before now, after the limit was read), so the row keeps its
		// meaning instead of re-reading as Not measured: Quiet.
		{"quiet; its account was active after the limit was read", accountActive, false, StationQuiet, 0},
		// P1-1: presence (even a live wake's) never makes Working. The
		// seat above has usage 2 h old; with fresh presence and a live
		// wake it reads Quiet.
		{"quiet with fresh presence and usage past the liveness window", staleUsageFreshWake, false, StationQuiet, 0},
		// The twin, no wake and usage 5 h old: Off, where e4eda356 read
		// Working from presence alone.
		{"off with fresh presence and usage past the liveness window", deadProcess, true, StationOff, 0},
		// Observed in the 2026-11-01 live render: live33c/claude, a wake with
		// no agent work, read Working because the wake refreshes presence.
		// A seat with no usage source is not measured, however fresh its presence.
		{"not measured with fresh wake presence", live(seat(time.Minute, 0, 0)), false, StationNotMeasured, 0},
		// Review of the Floor build: unread ages date from the AMQ read, so
		// a later render must not turn this seat Stalled.
		{"quiet when rendered after the read", lateRender, false, StationQuiet, 20 * time.Minute},
		{"stalled", live(staleMailNoWake), false, StationStalled, 0},
		// Field, 2026-11-26: a pi seat with a live wake, 27 unread for 8 hours
		// and no usage record read Unknown, and check reported nothing.
		{"stalled from its own mail activity", sentBeforeMail, false, StationStalled, 0},
		{"open prompt outranks the mail rules", promptOpen, false, StationDialog, 0},
		{"an old unconfirmed marker may still wait", promptStale, false, StationDialogMay, 0},
		{"measured work beats an unconfirmed marker", func() RosterAgent {
			a := promptStale
			a.Usage = []Usage{{Window: usage.Window5h, AsOf: now.Add(-5 * time.Minute)}}
			return a
		}(), false, StationWorking, 0},
		{"a cursor seat's dialog is never assessed", live(promptCursor), false, StationStalled, 0},
		// Sent an hour ago, after the 8-hour mail arrived, so the seat is
		// not stalled; usage 2 h old keeps it Quiet with the wake live and
		// the unread still shows on the plate.
		{"quiet when it sent after the mail arrived; the unread still shows", sentAfterMail, false, StationQuiet, 0},
		{"limit", limited, false, StationLimit, 0},
		{"unknown", uncounted, false, StationUnknown, 0},
		{"quiet, measured, wake live", quietMeasured, false, StationQuiet, 0},
		{"off, measured, no wake", quietNoWake, true, StationOff, 0},
		{"dormant", seat(40*24*time.Hour, 2, 3*time.Hour), false, stationDormant, 0},
		{"no doorbell remains on the floor", func() RosterAgent {
			a := seat(40*24*time.Hour, 0, 3*time.Hour)
			a.Doorbell = &SeatDoorbell{State: "no_wake"}
			return a
		}(), false, StationOff, 0},
		// Doctor's real object is non-nil for every assessed seat, so only
		// a dialog whose state is open or unconfirmed keeps a seat on the
		// Floor: a dormant seat with stale mail and a none or not_assessed
		// dialog folds out as before.
		{"dormant with a none dialog", dormantWithDialog("none"), false, stationDormant, 0},
		{"dormant with a not_assessed dialog", dormantWithDialog("not_assessed"), false, stationDormant, 0},
	} {
		st := newStation(&Model{}, tc.seat, tc.owns, now.Add(-tc.read), cfg, now)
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
	if s := summarizeStation(Station{Harness: harness.Other}, nil, DefaultConfig(), now); s.Harness != "" {
		t.Errorf("unknown harness label = %q, want none", s.Harness)
	}
	if st := newStation(&Model{}, working, false, now, cfg, now); st.LimitNote == "" || st.Limit == nil {
		t.Errorf("a seat active after its limit was read keeps the limit as a note: %+v", st)
	}
	// The state table must put the prompt wait before every state the mail
	// rules would give the same seat.
	if s := newStation(&Model{}, promptOpen, false, now, cfg, now); s.State != StationDialog || s.StateWhy == "" {
		t.Errorf("open prompt state = %q (%s), want waits_on_dialog with a why", s.State, s.StateWhy)
	}
	if s := newStation(&Model{}, promptStale, false, now, cfg, now); s.State != StationDialogMay || !strings.Contains(s.StateWhy, "not confirmed") {
		t.Errorf("stale marker state = %q (%s / %s), want may wait on a prompt, not confirmed", s.State, s.StateWhy, s.DialogMay)
	}
}

// A stopped managed seat must not look alive from its recent usage, start,
// or mail. Process-gone evidence arrives through the released doctor JSON
// boundary; older readers ignore it and keep the old state.
func TestStationProcessGone(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	base := RosterAgent{RosterEntry: RosterEntry{
		Session: "s1", Handle: "worker", ValidHandle: true, Counted: true,
		StartedAt: now.Add(-2 * time.Minute),
	}}
	withGoneEvidence := func(a RosterAgent) RosterAgent {
		t.Helper()
		var doorbell SeatDoorbell
		if err := json.Unmarshal([]byte(`{"state":"not_running","process_gone":true}`), &doorbell); err != nil {
			t.Fatal(err)
		}
		a.Doorbell = &doorbell
		return a
	}
	recentUsage := withGoneEvidence(base)
	recentUsage.Usage = []Usage{{Window: usage.Window5h, AsOf: now.Add(-5 * time.Minute)}}
	stalledMail := withGoneEvidence(base)
	stalledMail.UnreadCount, stalledMail.EligibleCount = 1, 1
	stalledMail.OldestUnreadAt = now.Add(-2 * time.Hour)
	stalledMail.OldestEligibleUnreadAt = stalledMail.OldestUnreadAt
	stalledMail.LastReadAt = now.Add(-3 * time.Hour)
	freshMail := withGoneEvidence(base)
	freshMail.UnreadCount, freshMail.EligibleCount = 1, 1
	freshMail.OldestUnreadAt = now.Add(-5 * time.Minute)
	freshMail.OldestEligibleUnreadAt = freshMail.OldestUnreadAt
	freshMail.LastReadAt = now.Add(-10 * time.Minute)
	live := recentUsage
	live.PresenceSource = "notifier_live"
	unverifiedCoop := base
	unverifiedCoop.Doorbell = &SeatDoorbell{State: "unknown", Reason: "process start time unavailable"}
	noRecentFacts := withGoneEvidence(base)
	noRecentFacts.StartedAt = time.Time{}
	unreadNoActivity := withGoneEvidence(base)
	unreadNoActivity.StartedAt = time.Time{}
	unreadNoActivity.UnreadCount, unreadNoActivity.EligibleCount = 1, 1
	unreadNoActivity.OldestUnreadAt = now.Add(-5 * time.Minute)
	unreadNoActivity.OldestEligibleUnreadAt = unreadNoActivity.OldestUnreadAt
	limited := withGoneEvidence(base)
	resets := now.Add(time.Hour)
	limited.LimitReached = &usage.Limit{Kind: "reached", Name: "five_hour", ResetsAt: &resets, AsOf: now.Add(-time.Hour)}
	modelFailed := withGoneEvidence(base)
	modelFailed.modelError = "provider rejected the model"
	unconfirmedPrompt := withGoneEvidence(base)
	unconfirmedPrompt.Dialog = &RosterDialog{State: "unconfirmed", OpenedAt: now.Add(-time.Hour).Format(time.RFC3339)}
	unreadableInbox := withGoneEvidence(base)
	unreadableInbox.Counted, unreadableInbox.CountError = false, "permission denied"
	for _, tc := range []struct {
		name  string
		seat  RosterAgent
		owns  bool
		state StationState
	}{
		{"exited seat with recent usage", recentUsage, true, StationOff},
		{"seat that exited at once after launch", withGoneEvidence(base), true, StationOff},
		{"exited seat with stalled mail", stalledMail, true, StationOff},
		{"exited seat with fresh mail", freshMail, true, StationOff},
		{"exited seat with no recent facts is not dormant", noRecentFacts, false, StationOff},
		// PR #2934 review: proven process end precedes stale states and missing activity.
		{"exited seat with unread mail and no activity", unreadNoActivity, false, StationOff},
		{"exited seat with an active limit", limited, true, StationOff},
		{"exited seat with a model error", modelFailed, true, StationOff},
		{"exited seat with an unconfirmed prompt", unconfirmedPrompt, true, StationOff},
		{"unreadable inbox stays unknown", unreadableInbox, false, StationUnknown},
		{"live wake keeps recent usage working", live, true, StationWorking},
		{"live but unverified coop seat stays unmeasured", unverifiedCoop, true, StationNotMeasured},
		{"no process evidence keeps recent start unmeasured", base, true, StationNotMeasured},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newStation(&Model{}, tc.seat, tc.owns, now, cfg, now)
			if st.State != tc.state {
				t.Fatalf("state = %q (%s), want %q", st.State, st.StateWhy, tc.state)
			}
			if tc.state == StationOff && st.StateWhy != "The seat's process has ended." {
				t.Fatalf("reason = %q", st.StateWhy)
			}
		})
	}
}

// PR #2934 review: only activity newer than the first process-gone reading
// proves a hand restart. The observation time follows the exact seat across
// snapshots and resets after doctor clears process_gone.
func TestStationProcessGoneObservationRetention(t *testing.T) {
	firstAt := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	secondAt := firstAt.Add(time.Minute)
	thirdAt := secondAt.Add(time.Minute)
	for _, tc := range []struct {
		name          string
		activity      string
		secondSession string
		clear         bool
		wantState     StationState
		wantStamp     string
	}{
		{name: "first seen time carries across two readings", wantState: StationOff, wantStamp: "first"},
		{name: "newer usage proves a hand restart", activity: "usage", wantState: StationWorking, wantStamp: "first"},
		{name: "newer sent mail proves a hand restart", activity: "sent", wantState: StationNotMeasured, wantStamp: "first"},
		{name: "newer read mail proves a hand restart", activity: "read", wantState: StationNotMeasured, wantStamp: "first"},
		{name: "clearing process gone resets the next first seen time", clear: true, wantStamp: "third"},
		{name: "same handle in another session gets a new first seen time", secondSession: "s2", wantState: StationOff, wantStamp: "second"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, projectID := acquisitionTestStore(t)
			commit := func(at time.Time, session string, gone bool, activity string) Snapshot {
				t.Helper()
				entry := RosterEntry{Session: session, Handle: "worker", ValidHandle: true, Counted: true}
				entry.Doorbell = &SeatDoorbell{State: "ok"}
				if gone {
					entry.Doorbell = &SeatDoorbell{State: "not_running", ProcessGone: true}
				}
				switch activity {
				case "sent":
					entry.LastSentAt = at
				case "read":
					entry.LastReadAt = at
				}
				acq := Acquisition{ProjectID: projectID, Input: Input{Now: at, Results: []NamedResult{{Name: "amq", Result: Result{
					Status: StatusOK, ObservedAt: at,
					AMQ:    &AMQContext{Sessions: []SessionInfo{{Name: session, Path: store.BaseRoot}}},
					Roster: []RosterEntry{entry},
				}}}}}
				if activity == "usage" {
					acq.Usage = &UsageView{Accounts: []AccountUsage{{Key: "pi:test", Harness: "pi", Workers: []WorkerUsage{{
						Session: session, Handle: "worker", Usage: []Usage{{Window: usage.Window5h, AsOf: at}},
					}}}}}
				}
				state, err := store.CommitState(context.Background(), acq)
				if err != nil {
					t.Fatal(err)
				}
				return state
			}
			commit(firstAt, "s1", true, "")
			session := tc.secondSession
			if session == "" {
				session = "s1"
			}
			state := commit(secondAt, session, !tc.clear, tc.activity)
			observed := secondAt
			wantAt := firstAt
			switch tc.wantStamp {
			case "second":
				wantAt = secondAt
			case "third":
				state = commit(thirdAt, "s1", true, "")
				observed, wantAt = thirdAt, thirdAt
			}
			model := state.Project(DefaultConfig(), observed, "test")
			if tc.wantState != "" && (len(model.Stations) != 1 || model.Stations[0].State != tc.wantState) {
				t.Errorf("stations = %+v, want one %s station", model.Stations, tc.wantState)
			}
			data, err := json.Marshal(model)
			if err != nil {
				t.Fatal(err)
			}
			var published struct {
				Roster []struct {
					Quiet []struct {
						ProcessGoneAt string `json:"process_gone_at"`
					} `json:"quiet"`
				} `json:"roster"`
			}
			if err := json.Unmarshal(data, &published); err != nil {
				t.Fatal(err)
			}
			if len(published.Roster) != 1 || len(published.Roster[0].Quiet) != 1 {
				t.Fatalf("published roster = %s", data)
			}
			if want := wantAt.Format(time.RFC3339Nano); published.Roster[0].Quiet[0].ProcessGoneAt != want {
				t.Errorf("roster[0].quiet[0].process_gone_at = %q, want %q", published.Roster[0].Quiet[0].ProcessGoneAt, want)
			}
		})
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
		{"young note", now.Add(-5 * time.Minute).Format(time.RFC3339), "waiting (5 min ago)"},
		// Old: legacy record read "waiting (age unknown)" on the plate. A
		// record with no set time is never current: it reads Older notes.
		{"legacy record", "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			a := RosterAgent{RosterEntry: RosterEntry{Session: "s1", Handle: "alpha", ValidHandle: true, Counted: true, PresenceSource: "notifier_live", PresenceStatus: "active", Note: "waiting", NoteAt: row.at}}
			st := newStation(&Model{}, a, false, now.Add(-time.Hour), DefaultConfig(), now)
			if got := st.Says; got != row.want {
				t.Fatalf("note=%q want %q", got, row.want)
			}
			if row.name == "legacy record" && st.olderSays != "waiting (set at an unknown time)" {
				t.Fatalf("older says=%q, want the legacy note with its unknown time", st.olderSays)
			}
		})
	}
}

// P1-A, round three: the published station keeps the seat's own status and
// says keys exactly as e4eda356 emitted them, whatever their age; the
// Older-notes text is a page decision and never enters --json.
func TestStationJSONKeepsStatusAndSays(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	a := RosterAgent{RosterEntry: RosterEntry{
		Session: "s1", Handle: "worker", ValidHandle: true, Counted: true,
		PresenceSource: "notifier_live", PresenceStatus: "reviewing the diff", PresenceAgeSeconds: 90,
		Note: "waiting on review", NoteAt: now.Add(-2 * time.Hour).Format(time.RFC3339),
	}}
	st := newStation(&Model{}, a, false, now.Add(-time.Minute), DefaultConfig(), now)
	data, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if _, ok := got["status_age_seconds"]; !ok {
		t.Errorf("station json of a seat with a presence record has no status_age_seconds key: %s", data)
	}
	for _, key := range []string{"older_status", "older_says", "older_says_age"} {
		if _, ok := got[key]; ok {
			t.Errorf("station json carries page key %q: %s", key, data)
		}
	}
	if !strings.Contains(st.olderSays, "waiting on review") {
		t.Errorf("page older notes lost the note: %q", st.olderSays)
	}
}

// P1-B, round three: the not-measured reason reads the seat's own records,
// never its roster harness name. (d) comes from the snapshot's usage state;
// (a) compares the ready record's provider and native id with the ids the
// read listed; (b) is a covered harness with no ready record; (c) is a
// harness with no reader.
func TestWhyNotMeasuredReadsEvidenceNotNames(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	seat := func() RosterAgent {
		return RosterAgent{RosterEntry: RosterEntry{
			Session: "s1", Handle: "worker", ValidHandle: true, Counted: true,
			PresenceSource: "notifier_live", PresenceStatus: "active",
		}}
	}
	piReady := seat()
	piReady.HasReadyRecord, piReady.ReadyProvider, piReady.ReadySessionID = true, usage.Pi, "pi-abc"
	// The usage view: one pi account whose read listed pi-abc among its
	// files, with no rows from it.
	listed := &UsageView{Accounts: []AccountUsage{{Key: "pi:~/.pi", Harness: usage.Pi, Listed: true, ListedIDs: []string{"pi-abc"}}}}
	// A partial claude account beside a complete pi account leaves the pi
	// seat its own reason (a); a failed codex account fails only codex
	// seats; a snapshot with no listing proves no reason sentence.
	// An empty listing is a fact: the read ran and found no file, so a
	// ready record of that provider reads reason (a) with the folder hint.
	empty := &UsageView{Accounts: []AccountUsage{{Key: "pi:~/.pi", Harness: usage.Pi, Listed: true, ListedIDs: []string{}}}}
	partial := &UsageView{Accounts: []AccountUsage{
		{Key: "pi:~/.pi", Harness: usage.Pi, Listed: true, ListedIDs: []string{"pi-abc"}},
		{Key: "claude:~/.claude", Harness: usage.Claude, Listed: true, ListedIDs: []string{}, Unlisted: true},
	}}
	piUnlisted := &UsageView{Accounts: []AccountUsage{
		{Key: "pi:~/.pi", Harness: usage.Pi, Listed: true, ListedIDs: []string{"pi-abc"}, Unlisted: true},
	}}
	// x36b.14: a provider can read several homes; the Floor checks every
	// account of that provider rather than stopping at the first.
	piTwoHomesListed := &UsageView{Accounts: []AccountUsage{
		{Key: "pi:~/.pi", Harness: usage.Pi, Listed: true, ListedIDs: []string{}},
		{Key: "pi:~/.other-pi", Harness: usage.Pi, Listed: true, ListedIDs: []string{"pi-abc"}},
	}}
	piTwoHomesSecondPartial := &UsageView{Accounts: []AccountUsage{
		{Key: "pi:~/.pi", Harness: usage.Pi, Listed: true, ListedIDs: []string{}},
		{Key: "pi:~/.other-pi", Harness: usage.Pi, Listed: true, ListedIDs: []string{}, Unlisted: true},
	}}
	noListing := &UsageView{Accounts: []AccountUsage{{Key: "pi:~/.pi", Harness: usage.Pi}}}
	// The watch publishes a read for some minutes, so a seat can be newer.
	readAt := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	readEarlier := &UsageView{Fleet: []Usage{{WindowTo: readAt}}, Accounts: listed.Accounts}
	for _, tc := range []struct {
		name  string
		seat  RosterAgent
		state string
		u     *UsageView
		want  string
	}{
		{"off", seat(), UsageOff, listed, "Usage reading is off."},
		{"failed read", seat(), "", &UsageView{}, "The usage read failed in this snapshot."},
		{"no usage at all", seat(), "", nil, "The usage read failed in this snapshot."},
		{"the watch's first read runs", seat(), "", UnreadUsage(false), "The first usage read is not finished yet."},
		{
			"a: empty roster harness, ready record names pi, id listed with no rows", piReady, "", listed,
			"Its session has no usage rows yet.",
		},
		{
			"a: the listing ran and listed nothing", piReady, "", empty,
			"The session this seat recorded is not among the sessions the board read. If its harness keeps sessions in another folder, add that folder under usage.homes.pi in the user board file.",
		},
		{
			"a: the seat's session is not among the sessions the board read", func() RosterAgent {
				a := piReady
				a.ReadySessionID = "pi-gone"
				return a
			}(), "", listed,
			"The session this seat recorded is not among the sessions the board read. If its harness keeps sessions in another folder, add that folder under usage.homes.pi in the user board file.",
		},
		{
			"a: the seat started after the read", func() RosterAgent {
				a := piReady
				a.ReadySessionID, a.StartedAt = "pi-new", readAt.Add(time.Minute)
				return a
			}(), "", readEarlier,
			"It started after the last usage read.",
		},
		{
			"a hedged: the provider's listing was partial", func() RosterAgent {
				a := piReady
				a.ReadySessionID = "pi-gone"
				return a
			}(), "", piUnlisted,
			"The pi usage read was partial; this session may be among the files it did not read.",
		},
		{
			"b: covered harness, no ready record", func() RosterAgent {
				a := seat()
				a.Harness = usage.Pi
				return a
			}(), "", listed,
			"No session of this seat was found in the folders the board reads. Add the folder under usage.homes.pi in the user board file.",
		},
		{
			"c: a harness with no reader", func() RosterAgent {
				a := seat()
				a.Harness = "gemini"
				return a
			}(), "", listed,
			"The board has no usage reader for this harness.",
		},
		{
			"a failed codex account fails only codex seats", func() RosterAgent {
				a := seat()
				a.Harness = usage.Codex
				return a
			}(), "", partial,
			"The codex usage read failed in this snapshot.",
		},
		{
			"a: id listed in second home of the provider", piReady, "", piTwoHomesListed,
			"Its session has no usage rows yet.",
		},
		{
			"a hedged: second home of the provider was partial", func() RosterAgent {
				a := piReady
				a.ReadySessionID = "pi-gone"
				return a
			}(), "", piTwoHomesSecondPartial,
			"The pi usage read was partial; this session may be among the files it did not read.",
		},
		{
			"a snapshot with no listing proves no reason", piReady, "", noListing,
			"",
		},
	} {
		st := newStation(&Model{UsageState: tc.state, Usage: tc.u}, tc.seat, false, now, cfg, now)
		if st.State != StationNotMeasured {
			t.Errorf("%s: state %q (%s), want not_measured", tc.name, st.State, st.StateWhy)
			continue
		}
		if !strings.HasPrefix(st.StateWhy, tc.want) {
			t.Errorf("%s: why %q, want prefix %q", tc.name, st.StateWhy, tc.want)
		}
	}
}

// P2-F and P2-G, round three: the seat's fixed start time is a fact, though
// not work. A seat started 2 min ago with usage 5 h old and no wake reads
// Quiet; the same seat started 40 min ago reads Off; and "Started" comes
// from the identity record's observed time, never from the presence age a
// wake refreshes.
func TestStartIsAFactWithAFixedTime(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	base := func(started time.Time, measured bool) RosterAgent {
		a := RosterAgent{RosterEntry: RosterEntry{
			Session: "s1", Handle: "worker", ValidHandle: true, Counted: true,
			PresenceStatus: "active", PresenceAgeSeconds: 30, StartedAt: started,
		}}
		if measured {
			a.Usage = []Usage{{Window: usage.Window5h, AsOf: now.Add(-5 * time.Hour)}}
		}
		return a
	}
	// The ruling's own row: measured, no wake, usage 5 h old, started
	// 2 min ago - Quiet, and the reason carries the started fact.
	young := newStation(&Model{}, base(now.Add(-2*time.Minute), true), false, now, cfg, now)
	if young.State != StationQuiet || !strings.Contains(young.StateWhy, "Started 2 min ago") {
		t.Errorf("started 2 min ago: %q (%s), want quiet with a started fact", young.State, young.StateWhy)
	}
	// The same seat with its start 40 min ago reads Off, naming the start.
	old := newStation(&Model{}, base(now.Add(-40*time.Minute), true), false, now, cfg, now)
	if old.State != StationOff || !strings.Contains(old.StateWhy, "started 40 min ago") {
		t.Errorf("started 40 min ago: %q (%s), want off naming the started fact", old.State, old.StateWhy)
	}
	// The start is fixed: the same seat with a presence age that claims a
	// fresh heartbeat still reads from StartedAt, not from presence.
	refreshed := base(now.Add(-40*time.Minute), true)
	refreshed.PresenceAgeSeconds = 0
	st := newStation(&Model{}, refreshed, false, now, cfg, now)
	if st.State != StationOff {
		t.Errorf("refreshed presence: %q (%s), want off; a wake heartbeat must not revive the start", st.State, st.StateWhy)
	}
	// An unmeasured seat inside the window names the start; past it, no
	// mail activity means the reason says so instead.
	okView := &Model{Usage: &UsageView{Accounts: []AccountUsage{{Key: "pi:~/.pi", Harness: usage.Pi, ListedIDs: []string{}}}}}
	youngUnmeasured := newStation(okView, base(now.Add(-2*time.Minute), false), false, now, cfg, now)
	if youngUnmeasured.State != StationNotMeasured || !strings.Contains(youngUnmeasured.StateWhy, "Started 2 min ago, no work seen yet.") {
		t.Errorf("young unmeasured: %q (%s)", youngUnmeasured.State, youngUnmeasured.StateWhy)
	}
	oldUnmeasured := newStation(okView, base(now.Add(-2*time.Hour), false), false, now, cfg, now)
	if oldUnmeasured.State != StationOff || !strings.Contains(oldUnmeasured.StateWhy, "started 2 h ago") {
		t.Errorf("old unmeasured: %q (%s), want off naming the 2 h old start", oldUnmeasured.State, oldUnmeasured.StateWhy)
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
	if st := newStation(&Model{}, a, false, now, cfg, now); st.State != StationWorking || st.DialogMay == "" {
		t.Fatalf("state = %q (%s), want working with the may note kept (%q)", st.State, st.StateWhy, st.DialogMay)
	}
	// With no work evidence the may wait reads as its own state, after
	// every confirmed rule: drop the live wake too, so no other fact
	// beats the may.
	a.Usage = nil
	a.PresenceStatus = ""
	a.PresenceSource = "notifier_live"
	st := newStation(&Model{}, a, false, now, cfg, now)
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

func TestHookActivityExpiresAndNeverCountsAsWorking(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	a := RosterAgent{RosterEntry: RosterEntry{
		Session: "s1", Handle: "worker", ValidHandle: true, Counted: true, PresenceStatus: "finished",
		HookActivity: &presence.HookActivity{State: "running", ObservedAt: now.Add(-time.Minute).Format(time.RFC3339Nano), BackgroundActive: true, SessionID: "session-1"},
	}}
	st := newStation(&Model{}, a, false, now, cfg, now)
	if st.State == StationWorking || st.Status != "finished" || st.HookActivity == nil {
		t.Fatalf("station = %+v", st)
	}
	summary := summarizeStation(st, nil, cfg, now)
	if !strings.HasPrefix(summary.HookLine, "running,") || !strings.Contains(summary.HookLine, "background active") || summary.Status != "" || !strings.Contains(summary.Older, "finished") {
		t.Fatalf("fresh activity display = %+v", summary)
	}
	a.HookActivity.ObservedAt = now.Add(-cfg.LivenessWindow - time.Minute).Format(time.RFC3339Nano)
	st = newStation(&Model{}, a, false, now, cfg, now)
	summary = summarizeStation(st, nil, cfg, now)
	if summary.HookLine != "" || summary.Status != "" || !strings.Contains(summary.Older, "hook running last observed") {
		t.Fatalf("stale activity display = %+v", summary)
	}
	a.Usage = []Usage{{Window: usage.Window5h, AsOf: now.Add(-time.Minute)}}
	if st := newStation(&Model{}, a, false, now, cfg, now); st.State != StationWorking {
		t.Fatalf("fresh usage with stale activity = %q, want Working", st.State)
	}
}

// A clock far in the future must not make a hook observation look current
// for days on the board.
func TestHookActivityRejectsFutureObservation(t *testing.T) {
	now := time.Now()
	activity := &presence.HookActivity{State: "running", ObservedAt: now.Add(72 * time.Hour).Format(time.RFC3339Nano)}
	current, older := hookActivitySummary(activity, now, 30*time.Minute)
	if current != "" || older != "" {
		t.Fatalf("future activity displayed as current=%q older=%q", current, older)
	}
}

// Empty, malformed and control-bearing states are not known hook signals;
// printing them can corrupt the text board and create a meaningless line.
func TestHookActivityRejectsUnknownState(t *testing.T) {
	now := time.Now()
	for _, state := range []string{"", "unknown", "running\x1b[2J"} {
		activity := &presence.HookActivity{State: state, ObservedAt: now.Format(time.RFC3339Nano)}
		current, older := hookActivitySummary(activity, now, 30*time.Minute)
		if current != "" || older != "" {
			t.Fatalf("invalid state %q displayed as current=%q older=%q", state, current, older)
		}
	}
}

// A fresh harness signal previously replaced Status, vanished behind a note,
// and was described as the agent's own words on both board faces.
func TestHookActivityRendersBesideSeparateManualNote(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	station := Station{Session: "s1", Handle: "worker", Says: "manual note", Counted: true,
		HookActivity: &presence.HookActivity{State: "running", ObservedAt: now.Add(-time.Minute).Format(time.RFC3339Nano)}}
	model := Model{Config: DefaultConfig(), GeneratedAt: now, Stations: []Station{station}}
	var text strings.Builder
	writeFloor(&text, model, now, false)
	if !strings.Contains(text.String(), "says “manual note” · hook: running,") || strings.Contains(text.String(), "status “hook running") {
		t.Fatalf("text board mixed hook activity with manual status: %s", text.String())
	}
}

func TestDoorbellDeliveryRendersOnFloorAndPreservesStatePrecedence(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	base := RosterAgent{RosterEntry: RosterEntry{
		Session: "s1", Handle: "pi", ValidHandle: true, Counted: true, PresenceSource: "notifier_live",
		DoorbellDelivery: &DoorbellDelivery{
			State: "queued", AttemptID: "doorbell-abc-1", Generation: "gen-1",
			ObservedAt: now.Add(-2 * time.Minute).Format(time.RFC3339Nano), AgeSource: "enqueued",
		},
	}}

	st := newStation(&Model{}, base, false, now, cfg, now)
	if st.DoorbellDelivery == nil || st.DoorbellDelivery.State != "queued" || st.DoorbellDelivery.AgeSource != "enqueued" {
		t.Fatalf("projected station doorbell = %+v", st.DoorbellDelivery)
	}
	model := Model{BaseRoot: "/q", Config: cfg, GeneratedAt: now, Stations: []Station{st}}
	var textBuf strings.Builder
	writeFloor(&textBuf, model, now, false)
	if !strings.Contains(textBuf.String(), "doorbell: queued behind current turn (enqueued 2 min ago) · inspect: ") ||
		!strings.Contains(textBuf.String(), "amq env --session s1 --me pi") || !strings.Contains(textBuf.String(), "amq wake check --me pi --json --locate-seat") {
		t.Fatalf("floor text = %s", textBuf.String())
	}

	// Claimed (weaker evidence) and running turn render their distinct labels and age sources.
	claimed := doorbellDeliverySummary(&DoorbellDelivery{State: "claimed", ObservedAt: now.Add(-3 * time.Minute).Format(time.RFC3339Nano), AgeSource: "oldest_unread"}, now)
	if claimed != "claimed, start unobserved (oldest unread 3 min ago)" {
		t.Fatalf("claimed summary = %q", claimed)
	}
	running := doorbellDeliverySummary(&DoorbellDelivery{State: "turn_running", ObservedAt: now.Add(-45 * time.Second).Format(time.RFC3339Nano), AgeSource: "started"}, now)
	if running != "doorbell turn running (started <1 min ago)" {
		t.Fatalf("running summary = %q", running)
	}
	held := base
	held.DoorbellDelivery = &DoorbellDelivery{
		State: "held", ObservedAt: now.Add(-150 * time.Minute).Format(time.RFC3339Nano),
		AgeSource: "oldest_unread", Summary: "another pi program owns this handle; close one of the two programs",
	}
	heldStation := newStation(&Model{}, held, false, now, cfg, now)
	if heldStation.DoorbellDelivery == nil || heldStation.DoorbellDelivery.Summary == "" {
		t.Fatalf("held delivery = %+v", heldStation.DoorbellDelivery)
	}
	heldSummary := doorbellDeliverySummary(held.DoorbellDelivery, now)
	if !strings.Contains(heldSummary, "another pi program owns this handle") || !strings.Contains(heldSummary, "oldest unread 2 h ago") {
		t.Fatalf("held summary = %q", heldSummary)
	}
	held.modelError = "provider timeout"
	if got := newStation(&Model{}, held, false, now, cfg, now); got.State != StationModelError {
		t.Fatalf("held delivery suppressed model error: %q", got.State)
	}

	// Dialog, model-error, and limit states retain their precedence alongside doorbell evidence.
	withDialog := base
	withDialog.Dialog = &RosterDialog{State: "open", OpenedAt: now.Add(-time.Minute).Format(time.RFC3339), What: "ui_prompt"}
	if got := newStation(&Model{}, withDialog, false, now, cfg, now); got.State != StationDialog || got.DoorbellDelivery == nil {
		t.Fatalf("dialog precedence broken: state=%q doorbell=%+v", got.State, got.DoorbellDelivery)
	}
	withModelErr := base
	withModelErr.modelError = "provider timeout"
	if got := newStation(&Model{}, withModelErr, false, now, cfg, now); got.State != StationModelError || got.DoorbellDelivery == nil {
		t.Fatalf("model_error precedence broken: state=%q doorbell=%+v", got.State, got.DoorbellDelivery)
	}
	withLimit := base
	reset := now.Add(time.Hour)
	withLimit.LimitReached = &usage.Limit{AsOf: now.Add(-time.Minute), ResetsAt: &reset}
	if got := newStation(&Model{}, withLimit, false, now, cfg, now); got.State != StationLimit || got.DoorbellDelivery == nil {
		t.Fatalf("limit precedence broken: state=%q doorbell=%+v", got.State, got.DoorbellDelivery)
	}
}

// The may wait wins only over the states that read nothing: Off, Not
// measured, Quiet and Unknown lose to it; a Limit reached, a Stalled or a
// Working seat never reads as a prompt may, and a confirmed prompt was
// never a may at all.
func TestStationMayWaitWinsOverStatesThatReadNothing(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	cfg := DefaultConfig()
	base := RosterAgent{RosterEntry: RosterEntry{
		Session: "s1", Handle: "dim", ValidHandle: true, Counted: true,
		Dialog: &RosterDialog{State: "unconfirmed", OpenedAt: now.Add(-3 * time.Hour).Format(time.RFC3339), AgeSeconds: 3 * 3600, Harness: harness.Pi, What: "ui_prompt"},
	}}
	// Off or Not measured: a live wake, no usage fact.
	wake := base
	wake.PresenceStatus = ""
	wake.PresenceSource = "notifier_live"
	if st := newStation(&Model{}, wake, false, now, cfg, now); st.State != StationDialogMay {
		t.Errorf("wake seat with no work source = %q (%s), want the may wait", st.State, st.StateWhy)
	}
	// Unknown: the inbox is not counted.
	unknown := base
	unknown.Counted = false
	unknown.PresenceStatus = ""
	unknown.PresenceSource = "notifier_live"
	if st := newStation(&Model{}, unknown, false, now, cfg, now); st.State != StationDialogMay {
		t.Errorf("unknown seat = %q (%s), want the may wait", st.State, st.StateWhy)
	}
	// Quiet, measured: usage just past the liveness window.
	quiet := base
	quiet.PresenceStatus = "active"
	quiet.PresenceSource = "notifier_live"
	quiet.Usage = []Usage{{Window: usage.Window5h, AsOf: now.Add(-2 * time.Hour)}}
	if st := newStation(&Model{}, quiet, false, now, cfg, now); st.State != StationDialogMay {
		t.Errorf("quiet seat = %q (%s), want the may wait", st.State, st.StateWhy)
	}
	// Off, measured: no wake, usage past the window.
	offSeat := base
	offSeat.PresenceStatus = ""
	offSeat.Usage = []Usage{{Window: usage.Window5h, AsOf: now.Add(-5 * time.Hour)}}
	if st := newStation(&Model{}, offSeat, false, now, cfg, now); st.State != StationDialogMay {
		t.Errorf("off seat = %q (%s), want the may wait", st.State, st.StateWhy)
	}
	// Limit reached never loses to the may.
	limited := base
	limited.PresenceStatus = ""
	limited.PresenceSource = "notifier_live"
	resets := now.Add(2 * time.Hour)
	limited.LimitReached = &usage.Limit{Kind: "reached", Name: "five_hour", ResetsAt: &resets, AsOf: now.Add(-time.Minute), Source: "transcript-rejection"}
	if st := newStation(&Model{}, limited, false, now, cfg, now); st.State != StationLimit {
		t.Errorf("limited seat = %q (%s), want limit reached over the may", st.State, st.StateWhy)
	}
	// Working never loses: the measured-work case is the earlier test's.
	working := base
	working.Usage = []Usage{{Window: usage.Window5h, AsOf: now.Add(-5 * time.Minute)}}
	if st := newStation(&Model{}, working, false, now, cfg, now); st.State != StationWorking {
		t.Errorf("working seat = %q (%s), want working over the may", st.State, st.StateWhy)
	}
	// A confirmed prompt was never a may.
	confirmed := base
	confirmed.Dialog = &RosterDialog{State: "open", OpenedAt: now.Add(-time.Hour).Format(time.RFC3339), AgeSeconds: 3600, Harness: harness.Claude, What: "Bash"}
	if st := newStation(&Model{}, confirmed, false, now, cfg, now); st.State != StationDialog || st.DialogMay != "" {
		t.Errorf("confirmed seat = %q (%s), want the confirmed prompt state", st.State, st.StateWhy)
	}
	// The same seat with no dialog on record folds out as dormant, as it
	// always did: the dialog is what makes it a station.
	none := wake
	none.Dialog = nil
	if st := newStation(&Model{}, none, false, now, cfg, now); st.State != StationNotMeasured {
		t.Errorf("seat with no dialog = %q (%s), want the not-measured state as before", st.State, st.StateWhy)
	}
	// And the may station is not dormant either: its dialog keeps it on
	// the Floor, and check reports one prompt wait for it.
	if st := newStation(&Model{}, wake, false, now, cfg, now); st.State == stationDormant {
		t.Error("a seat with an unconfirmed marker must never fold out as dormant")
	}
	problems, err := Check(Model{PublishedAt: now, Stations: []Station{newStation(&Model{}, wake, false, now, cfg, now)}}, cfg, now)
	if err != nil || len(problems) != 1 || problems[0].Kind != ProblemSeatWaitsOnDialog {
		t.Errorf("problems = %+v, %v; want one %s for the may station", problems, err, ProblemSeatWaitsOnDialog)
	}
}
