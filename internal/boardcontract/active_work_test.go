package boardcontract

import (
	"slices"
	"testing"
)

func TestClassifyActiveWork(t *testing.T) {
	cases := []struct {
		name       string
		item       ActiveWorkItem
		wantClass  ActiveWorkClass
		wantReason ActiveWorkReason
	}{
		{
			name:      "active in_progress agent task",
			item:      ActiveWorkItem{ID: "demo-1", Status: "in_progress", Assignee: "builder"},
			wantClass: ActiveWorkActive,
		},
		{
			name:      "waiting in_review agent PR",
			item:      ActiveWorkItem{ID: "demo-2", Status: "in_progress", Stage: "in_review", Assignee: "builder", HasOpenPR: true},
			wantClass: ActiveWorkWaiting,
		},
		{
			name:      "waiting PR stays waiting when builder seat is paused",
			item:      ActiveWorkItem{ID: "demo-3", Status: "in_progress", Stage: "in_review", Assignee: "builder", HasOpenPR: true, SeatPaused: true},
			wantClass: ActiveWorkWaiting,
		},
		{
			name:      "waiting PR stays waiting when tracker closed prematurely",
			item:      ActiveWorkItem{ID: "demo-4", Status: "closed", Stage: "in_review", Assignee: "builder", HasOpenPR: true},
			wantClass: ActiveWorkWaiting,
		},
		{
			name:       "in_progress epic is uncounted epic",
			item:       ActiveWorkItem{ID: "demo-e1", Status: "in_progress", IssueType: "epic", Assignee: "builder"},
			wantClass:  ActiveWorkUncounted,
			wantReason: ReasonEpic,
		},
		{
			name:       "epic beats owner and blocked",
			item:       ActiveWorkItem{ID: "demo-e2", Status: "in_progress", IssueType: "epic", Assignee: "user", Blocked: true, Stale: true},
			wantClass:  ActiveWorkUncounted,
			wantReason: ReasonEpic,
		},
		{
			name:       "merged PR with still-open bead is merged_open even if paused and stale",
			item:       ActiveWorkItem{ID: "demo-m1", Status: "in_progress", Stage: "shipped", Assignee: "builder", MergedOpenBead: true, SeatPaused: true, Stale: true},
			wantClass:  ActiveWorkUncounted,
			wantReason: ReasonMergedOpen,
		},
		{
			name:      "merged PR with follow-up open PR counts as waiting",
			item:      ActiveWorkItem{ID: "demo-m2", Status: "in_progress", Stage: "in_review", Assignee: "builder", MergedOpenBead: true, HasOpenPR: true},
			wantClass: ActiveWorkWaiting,
		},
		{
			name:       "user assignee is uncounted owner",
			item:       ActiveWorkItem{ID: "demo-u1", Status: "in_progress", Assignee: "user"},
			wantClass:  ActiveWorkUncounted,
			wantReason: ReasonOwner,
		},
		{
			name:       "human label overrides agent assignee as uncounted owner",
			item:       ActiveWorkItem{ID: "demo-u2", Status: "in_progress", Assignee: "builder", Labels: []string{"fleet", "human"}},
			wantClass:  ActiveWorkUncounted,
			wantReason: ReasonOwner,
		},
		{
			name:       "HumanOwner flag is uncounted owner",
			item:       ActiveWorkItem{ID: "demo-u3", Stage: "in_review", HumanOwner: true, HasOpenPR: true},
			wantClass:  ActiveWorkUncounted,
			wantReason: ReasonOwner,
		},
		{
			name:       "in_progress with open blocker is uncounted blocked",
			item:       ActiveWorkItem{ID: "demo-b1", Status: "in_progress", Assignee: "builder", Blocked: true},
			wantClass:  ActiveWorkUncounted,
			wantReason: ReasonBlocked,
		},
		{
			name:       "explicit blocked status is uncounted blocked",
			item:       ActiveWorkItem{ID: "demo-b2", Status: "blocked", Stage: "blocked", Assignee: "builder"},
			wantClass:  ActiveWorkUncounted,
			wantReason: ReasonBlocked,
		},
		{
			name:       "paused seat beats stale so dark seats are paused not zombies",
			item:       ActiveWorkItem{ID: "demo-p1", Status: "in_progress", Assignee: "gpu-seat", SeatPaused: true, Stale: true},
			wantClass:  ActiveWorkUncounted,
			wantReason: ReasonPaused,
		},
		{
			name:       "live seat stale card is uncounted stale",
			item:       ActiveWorkItem{ID: "demo-s1", Status: "in_progress", Assignee: "builder", Stale: true},
			wantClass:  ActiveWorkUncounted,
			wantReason: ReasonStale,
		},
		{
			name:       "stale in_review PR is uncounted stale",
			item:       ActiveWorkItem{ID: "demo-s2", Stage: "in_review", Assignee: "builder", HasOpenPR: true, Stale: true},
			wantClass:  ActiveWorkUncounted,
			wantReason: ReasonStale,
		},
		{
			name:      "unstarted open bead is outside active work",
			item:      ActiveWorkItem{ID: "demo-o1", Status: "open", Stage: "ready", Assignee: "builder"},
			wantClass: ActiveWorkNone,
		},
		{
			name:      "unstarted open bead with blocker is outside active work",
			item:      ActiveWorkItem{ID: "demo-o2", Status: "open", Stage: "blocked", Blocked: true},
			wantClass: ActiveWorkNone,
		},
		{
			name:      "open epic is outside active work",
			item:      ActiveWorkItem{ID: "demo-o3", Status: "open", IssueType: "epic"},
			wantClass: ActiveWorkNone,
		},
		{
			name:      "closed shipped bead is outside active work",
			item:      ActiveWorkItem{ID: "demo-c1", Status: "closed", Stage: "shipped", Assignee: "builder"},
			wantClass: ActiveWorkNone,
		},
		{
			name:      "deferred bead is outside active work",
			item:      ActiveWorkItem{ID: "demo-d1", Status: "deferred", Assignee: "builder"},
			wantClass: ActiveWorkNone,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyActiveWork(tc.item)
			if got.Class != tc.wantClass || got.Reason != tc.wantReason || got.ID != tc.item.ID {
				t.Fatalf("ClassifyActiveWork(%+v) = %+v, want class=%q reason=%q", tc.item, got, tc.wantClass, tc.wantReason)
			}
			wantCounted := tc.wantClass == ActiveWorkActive || tc.wantClass == ActiveWorkWaiting
			if got.Counted() != wantCounted {
				t.Fatalf("Counted() = %v, want %v", got.Counted(), wantCounted)
			}
		})
	}
}

func TestCountActiveWorkDeduplicatesAndOrdersCanonically(t *testing.T) {
	items := []ActiveWorkItem{
		{ID: "demo-s1", Status: "in_progress", Assignee: "builder", Stale: true},
		{ID: "demo-a2", Status: "in_progress", Assignee: "builder"},
		{ID: "demo-a1", Status: "in_progress", Assignee: "builder"},
		{ID: "demo-a1", Status: "in_progress", Assignee: "builder"}, // duplicate ID ignored
		{ID: "demo-w1", Status: "in_progress", Stage: "in_review", Assignee: "builder", HasOpenPR: true},
		{ID: "demo-e1", Status: "in_progress", IssueType: "epic", Assignee: "builder"},
		{ID: "demo-b1", Status: "in_progress", Assignee: "builder", Blocked: true},
		{ID: "demo-u1", Status: "in_progress", Assignee: "user"},
		{ID: "demo-m1", Status: "in_progress", Stage: "shipped", Assignee: "builder", MergedOpenBead: true},
		{ID: "demo-p1", Status: "in_progress", Assignee: "dark-seat", SeatPaused: true},
		{ID: "demo-open", Status: "open", Stage: "ready"},
		{ID: "demo-done", Status: "closed", Stage: "shipped"},
	}

	got := CountActiveWork(items)
	if got.Active != 2 || got.Waiting != 1 || got.TotalCounted != 3 || got.NotCountedTotal != 6 {
		t.Fatalf("counts = %+v, want active=2 waiting=1 total_counted=3 not_counted_total=6", got)
	}
	if !slices.Equal(got.ActiveIDs, []string{"demo-a1", "demo-a2"}) {
		t.Fatalf("ActiveIDs = %v, want [demo-a1 demo-a2]", got.ActiveIDs)
	}
	if !slices.Equal(got.WaitingIDs, []string{"demo-w1"}) {
		t.Fatalf("WaitingIDs = %v, want [demo-w1]", got.WaitingIDs)
	}
	wantReasons := ActiveWorkReasons
	if len(got.NotCounted) != len(wantReasons) {
		t.Fatalf("NotCounted = %+v, want %d reason groups", got.NotCounted, len(wantReasons))
	}
	for i, reason := range wantReasons {
		if got.NotCounted[i].Reason != reason || got.NotCounted[i].Count != 1 {
			t.Errorf("NotCounted[%d] = %+v, want reason=%q count=1", i, got.NotCounted[i], reason)
		}
		if got.UncountedCount(reason) != 1 {
			t.Errorf("UncountedCount(%q) = %d, want 1", reason, got.UncountedCount(reason))
		}
	}
}
