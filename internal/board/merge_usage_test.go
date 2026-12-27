package board

import (
	"reflect"
	"testing"
	"time"
)

// Whole-view selection per lead 10:03:57: a published view's spend is
// one value; the store never mixes rows across two reads. Less-complete
// next keeps prev's spend beside next's limits for LimitsStaleAfter
// from prev's last confirmation. SeatTurns stays prev's: it was measured
// on the same read as the spend.
func TestMergePublishedUsageWholeView(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	confirmed := now.Add(-5 * time.Minute)
	prev := &UsageView{
		Fleet:        []Usage{{Window: "5h", Label: "last 5 h", Fresh: 100}},
		FleetModels:  []ModelUsage{{Model: "claude-opus-5-5"}},
		SeatTurns:    []SeatTurns{{Handle: "builder2", DoorbellUnpriced: 1}},
		TurnCoverage: []string{"claude: 1 seat unmeasured"},
		PricesAsOf:   "2026-12",
		Accounts: []AccountUsage{
			{Key: "claude:home-a", Harness: "claude", Other: []Usage{{Fresh: 50}}, Partial: false},
			{Key: "claude:home-b", Harness: "claude", Other: []Usage{{Fresh: 50}}, Partial: false},
		},
	}
	next := &UsageView{
		Fleet:        []Usage{{Window: "5h", Label: "last 5 h", Fresh: 1}},
		SeatTurns:    []SeatTurns{{Handle: "builder2", OwnerUnpriced: 9}},
		TurnCoverage: []string{"pi: 1 seat unmeasured"},
		PricesAsOf:   "1999-01",
		Accounts: []AccountUsage{
			{Key: "claude:home-a", Harness: "claude", Other: []Usage{{Fresh: 1}}, Partial: true},
			{Key: "claude:home-b", Harness: "claude", Other: []Usage{{Fresh: 1}}, Partial: false},
		},
	}

	t.Run("less complete next keeps whole prev spend, takes next limits and identity fields", func(t *testing.T) {
		got := mergePublishedUsage(prev, next, confirmed, now)
		if got.HeldSince != confirmed {
			t.Errorf("HeldSince = %v, want confirmedAt %v", got.HeldSince, confirmed)
		}
		if !reflect.DeepEqual(got.Fleet, prev.Fleet) {
			t.Errorf("Fleet = %+v, want prev %+v", got.Fleet, prev.Fleet)
		}
		if !reflect.DeepEqual(got.SeatTurns, prev.SeatTurns) {
			t.Errorf("SeatTurns = %+v, want prev %+v", got.SeatTurns, prev.SeatTurns)
		}
		if !reflect.DeepEqual(got.TurnCoverage, prev.TurnCoverage) {
			t.Errorf("TurnCoverage = %+v, want prev %+v", got.TurnCoverage, prev.TurnCoverage)
		}
		if got.PricesAsOf != prev.PricesAsOf {
			t.Errorf("PricesAsOf = %q, want prev %q", got.PricesAsOf, prev.PricesAsOf)
		}
		if !reflect.DeepEqual(got.FleetModels, prev.FleetModels) {
			t.Errorf("FleetModels = %+v, want prev %+v", got.FleetModels, prev.FleetModels)
		}
		for _, a := range got.Accounts {
			if a.Partial {
				t.Errorf("account %s Partial = true, want false (prev complete)", a.Key)
			}
		}
	})

	t.Run("regression: a held figure ages out on wall clock, per lead 10:03:57 #4", func(t *testing.T) {
		// prev has HeldSince 16 minutes before now; LimitsStaleAfter = 15m.
		heldPrev := *prev
		heldPrev.HeldSince = now.Add(-16 * time.Minute)
		got := mergePublishedUsage(&heldPrev, next, now, now)
		if got != next {
			t.Errorf("held too long must return next, got a different view")
		}
	})

	t.Run("next has a fresh account key → take next", func(t *testing.T) {
		extendedNext := *next
		extendedNext.Accounts = append(extendedNext.Accounts, AccountUsage{Key: "codex:home-c", Harness: "codex"})
		got := mergePublishedUsage(prev, &extendedNext, confirmed, now)
		if got != &extendedNext {
			t.Errorf("newer account in next is better → next stands")
		}
	})

	t.Run("next has a shared key improving (prev partial) → take next", func(t *testing.T) {
		fix := *prev
		fix.Accounts = append([]AccountUsage(nil), prev.Accounts...)
		fix.Accounts[1].Partial = true
		got := mergePublishedUsage(&fix, next, confirmed, now)
		if got != next {
			t.Errorf("next improved a shared key: must return next")
		}
	})

	t.Run("fast path next unchanged", func(t *testing.T) {
		// No regression: next equal-or-better per key. The whole view
		// returns the same pointer.
		matchingNext := &UsageView{
			Fleet: prev.Fleet, FleetModels: prev.FleetModels,
			SeatTurns: prev.SeatTurns, TurnCoverage: prev.TurnCoverage,
			PricesAsOf: prev.PricesAsOf,
			Accounts: []AccountUsage{
				{Key: "claude:home-a", Harness: "claude", Other: []Usage{{Fresh: 100}}, Partial: false},
				{Key: "claude:home-b", Harness: "claude", Other: []Usage{{Fresh: 100}}, Partial: false},
			},
		}
		got := mergePublishedUsage(prev, matchingNext, confirmed, now)
		if got != matchingNext {
			t.Errorf("fast path must return next itself, got a copy")
		}
	})

	// Seen in review: a watch pass with the read of its last child replaced
	// the newer figures that a one-shot sync had published beside it.
	t.Run("newer published figures stay beside an older read", func(t *testing.T) {
		read := func(at time.Time) *UsageView { return &UsageView{Fleet: []Usage{{WindowTo: at}}} }
		newer := read(now.Add(-time.Minute))
		for name, older := range map[string]*UsageView{"older read": read(now.Add(-3 * time.Minute)), "no read yet": UnreadUsage(false)} {
			if got := mergePublishedUsage(newer, older, confirmed, now); !got.ReadAt().Equal(newer.ReadAt()) || !got.HeldSince.IsZero() {
				t.Errorf("%s: published read = %v held %v, want %v", name, got.ReadAt(), got.HeldSince, newer.ReadAt())
			}
		}
	})

	// Review of #2992: a one-shot sync with a small budget published a newer
	// partial read, and the watch kept it over its own complete figures. This
	// holds for reads that name the same accounts.
	t.Run("newer but less complete published figures end with the next read", func(t *testing.T) {
		read := func(at time.Time, partial bool) *UsageView {
			return &UsageView{Fleet: []Usage{{WindowTo: at}}, Accounts: []AccountUsage{{Key: "claude:home-a", Partial: partial}}}
		}
		complete := read(now.Add(-3*time.Minute), false)
		if got := mergePublishedUsage(read(now.Add(-time.Minute), true), complete, confirmed, now); got != complete {
			t.Errorf("published = %+v, want the complete read", got)
		}
	})

	t.Run("nil next clears usage", func(t *testing.T) {
		if got := mergePublishedUsage(prev, nil, confirmed, now); got != nil {
			t.Error("nil next must store nil (usage off)")
		}
	})

	t.Run("nil prev takes next", func(t *testing.T) {
		if got := mergePublishedUsage(nil, next, confirmed, now); got != next {
			t.Error("nil prev must return next itself")
		}
	})
}
