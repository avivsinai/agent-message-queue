package board

import (
	"testing"
	"time"
)

// Field, 2026-11-30: a seat whose only unread mail is passive was reported
// Stalled on release 0.185.0. Passive mail rings no doorbell by design, so
// the seat being idle is correct: eligible mail is what may start a turn
// and what may mark a seat stalled. The board reads EligibleCount and the
// oldest eligible age, not the union.
func TestStallRuleIgnoresPassiveOnlyMail(t *testing.T) {
	cfg := DefaultConfig()
	now := time.Date(2026, 11, 30, 13, 0, 0, 0, time.UTC)
	observed := now.Add(-time.Minute)
	m := Model{Config: cfg}
	a := RosterAgent{RosterEntry: RosterEntry{
		Session: "s1", Handle: "idle", ValidHandle: true, Counted: true,
		// Three passive messages, oldest an hour ago. No eligible mail.
		UnreadCount:                    3,
		OldestUnreadAgeSeconds:         (time.Hour).Seconds(),
		EligibleCount:                  0,
		PassiveCount:                   3,
		OldestEligibleUnreadAgeSeconds: 0,
		// Owned work keeps the seat on the Floor; no recent activity
		// means the pre-fix stall rule fires on the union age.
		PresenceStatus: "unknown",
		LastSentAt:     now.Add(-4 * time.Hour),
		LastReadAt:     now.Add(-4 * time.Hour),
	}}
	// The seat owns a current card, so dormant / quiet folds do not apply.
	st := newStation(&m, a, true, observed, cfg, now)
	if st.State == StationStalled {
		t.Fatalf("passive-only unread must not be Stalled: state=%s why=%q", st.State, st.StateWhy)
	}
	summary := summarizeStation(st, nil, cfg, now)
	if summary.Inbox != "3 passive" {
		t.Errorf("summarizeStation.Inbox = %q, want the passive split text \"3 passive\" (no age: nobody acts on the age of passive mail)", summary.Inbox)
	}
}

// The stall trigger and the stall text read eligible mail only. One old
// eligible message, no activity inside the liveness window, case matches
// Stalled and the line carries the eligible age — never the union age.
func TestStallRuleFiresOnOldEligibleMail(t *testing.T) {
	cfg := DefaultConfig()
	now := time.Date(2026, 11, 30, 13, 0, 0, 0, time.UTC)
	observed := now.Add(-time.Minute)
	m := Model{Config: cfg}
	a := RosterAgent{RosterEntry: RosterEntry{
		Session: "s1", Handle: "owed", ValidHandle: true, Counted: true,
		UnreadCount:                    4,
		OldestUnreadAgeSeconds:         (2 * time.Hour).Seconds(),
		EligibleCount:                  1,
		PassiveCount:                   3,
		OldestEligibleUnreadAgeSeconds: (2 * time.Hour).Seconds(),
		PresenceStatus:                 "unknown",
		LastSentAt:                     now.Add(-4 * time.Hour),
		LastReadAt:                     now.Add(-4 * time.Hour),
	}}
	st := newStation(&m, a, false, observed, cfg, now)
	if st.Eligible != 1 || st.Passive != 3 {
		t.Errorf("station split = %d eligible %d passive, want 1 and 3", st.Eligible, st.Passive)
	}
	a.PresenceSource = "notifier_live"
	st = newStation(&m, a, false, observed, cfg, now)
	if st.State != StationStalled {
		t.Fatalf("eligible unread past the bound with no activity must stall a seat with a live wake: state=%s", st.State)
	}
}

// A seat whose row was reconstructed from a 0.185.0 snapshot (no eligible/
// passive fields persisted) must behave exactly like the live doctor read
// of the same mailbox: splitUnread fills eligible=unread and the eligible
// age=union age, so the stall state survives the snapshot round-trip.
func TestLegacySnapshotEntryWithoutSplitStillStalls(t *testing.T) {
	cfg := DefaultConfig()
	now := time.Date(2026, 11, 30, 13, 0, 0, 0, time.UTC)
	observed := now.Add(-time.Minute)
	m := Model{Config: cfg}
	a := RosterAgent{RosterEntry: RosterEntry{
		Session: "s1", Handle: "owed", ValidHandle: true, Counted: true,
		UnreadCount:            4,
		OldestUnreadAgeSeconds: (2 * time.Hour).Seconds(),
		PresenceStatus:         "unknown",
		LastSentAt:             now.Add(-4 * time.Hour),
		LastReadAt:             now.Add(-4 * time.Hour),
	}}
	st := newStation(&m, a, false, observed, cfg, now)
	if st.Eligible != 4 || st.Passive != 0 {
		t.Errorf("splitUnread filled %d eligible %d passive, want 4 / 0", st.Eligible, st.Passive)
	}
	// Older snapshots carry no notifier source. Restoring the mailbox's
	// live wake restores stall detection without discarding the restored
	// unread counts or their ages.
	a.PresenceSource = "notifier_live"
	st = newStation(&m, a, false, observed, cfg, now)
	if st.State != StationStalled {
		t.Fatalf("legacy entry with a live wake must still Stall: state=%s", st.State)
	}
}

// Field, 2026-11-30: pi-builder6's process stopped before its one unread
// arrived, so the Floor reported Stalled for a dead seat. Its siblings
// stopped at the same time but had older unread than their last presence,
// so they read Off. No live wake and no recent fact makes Off win over
// stale mail; a live wake preserves Stalled for the parked-seat incident.
func TestEndedSeatWithUnreadAfterActivityIsOff(t *testing.T) {
	cfg := DefaultConfig()
	now := time.Date(2026, 11, 30, 15, 27, 0, 0, time.UTC)
	observed := now.Add(-time.Minute)
	m := Model{Config: cfg}
	a := RosterAgent{RosterEntry: RosterEntry{
		Session: "session1", Handle: "pi-builder6", ValidHandle: true, Counted: true,
		UnreadCount: 1, OldestUnreadAgeSeconds: (30 * time.Hour).Seconds(),
		EligibleCount: 1, OldestEligibleUnreadAgeSeconds: (30 * time.Hour).Seconds(),
		PresenceStatus: "active", PresenceAgeSeconds: (30*time.Hour + 62*time.Second).Seconds(),
		LastSentAt: now.Add(-31 * time.Hour), LastReadAt: now.Add(-31 * time.Hour),
		StartedAt: now.Add(-2 * 24 * time.Hour),
	}}
	st := newStation(&m, a, false, observed, cfg, now)
	if st.State != StationOff {
		t.Fatalf("an ended seat with unread that arrived after its last activity is Off, got %s: %s", st.State, st.StateWhy)
	}
	problems, err := Check(Model{Config: cfg, PublishedAt: now, Stations: []Station{st}}, cfg, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		if p.Kind == ProblemSeatStalled {
			t.Errorf("an Off seat must not raise seat_stalled: %+v", p)
		}
	}

	a.PresenceSource = "notifier_live"
	if parked := newStation(&m, a, false, observed, cfg, now); parked.State != StationStalled {
		t.Errorf("a live wake with old unread and no process answer stays Stalled, got %s", parked.State)
	}
}

func TestUnreadLineRendersTheThreeShapes(t *testing.T) {
	cases := []struct {
		name     string
		eligible int
		oldest   time.Duration
		passive  int
		want     string
	}{
		{"eligible only", 2, 5 * time.Minute, 0, "2 unread messages, oldest 5 min"},
		{"eligible and passive", 2, 5 * time.Minute, 3, "2 unread messages, oldest 5 min (3 passive)"},
		{"passive only", 0, 0, 3, "3 passive"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := unreadLine(c.eligible, c.oldest, c.passive); got != c.want {
				t.Errorf("unreadLine = %q, want %q", got, c.want)
			}
		})
	}
}
