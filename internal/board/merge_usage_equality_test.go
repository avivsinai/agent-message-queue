package board

import (
	"reflect"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// Regression (agent-message-queue-hgqq) per lead read 09:48:13: when no
// account is kept from prev, the merge must return next unchanged. When
// at least one prev account is kept, Fleet and FleetModels must equal the
// figures WithUsage would build from the same account set, or the merge
// silently publishes a different fleet shape. Tests are field-by-field.
func TestFleetMatchesWithUsageConstruction(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	rep := usage.Report{
		Now: now,
		Accounts: []usage.Account{
			{
				Key: "claude:home-a", Harness: usage.Claude,
				Sessions: []usage.Session{
					{Harness: usage.Claude, ID: "sess-1"},
				},
			},
			{
				Key: "claude:home-b", Harness: usage.Claude,
				Sessions: []usage.Session{
					{Harness: usage.Claude, ID: "sess-other"},
					{Harness: usage.Claude, ID: "sess-unknown", Unknown: "unsupported-version:999"},
				},
			},
		},
	}
	mapping := usage.Mapping{
		usage.SessionRef{Harness: usage.Claude, ID: "sess-1"}: {Session: "owner-sess", Handle: "amit2"},
	}
	view := WithUsage(Model{}, rep, mapping)
	u := view.Usage
	if u == nil || len(u.Accounts) != 2 {
		t.Fatal("expected two accounts")
	}
	rebuilt := fleetFromSelected(u.Accounts, u.Fleet)
	if !reflect.DeepEqual(rebuilt, u.Fleet) {
		t.Errorf("fleetFromSelected != WithUsage.Fleet:\n got %+v\nwant %+v", rebuilt, u.Fleet)
	}
	rebuiltModels := fleetModelsFromSelected(u.Accounts)
	if !reflect.DeepEqual(rebuiltModels, u.FleetModels) {
		t.Errorf("fleetModelsFromSelected != WithUsage.FleetModels:\n got %+v\nwant %+v", rebuiltModels, u.FleetModels)
	}
}

// Regression (agent-message-queue-hgqq): merge with no kept-prev accounts
// returns next byte-equal (fast path). With one kept account the body is
// recomputed but matches the shape WithUsage would build.
func TestMergeUsageFastPathReturnsNextUnchanged(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	next := &UsageView{
		Fleet: []Usage{{Window: "5h", Label: "last 5 h", Fresh: 1}},
		Accounts: []AccountUsage{
			{Key: "claude:home-a", Partial: true, Other: []Usage{{Fresh: 1}}},
		},
	}
	got := mergePublishedUsage(&UsageView{}, next, now.Add(-time.Minute), now)
	if !reflect.DeepEqual(got, next) {
		t.Errorf("fast-path merge altered next: got %+v, want %+v", got, next)
	}
	// nil-next path.
	if mergePublishedUsage(&UsageView{}, nil, now, now) != nil {
		t.Error("nil next must store nil (usage off)")
	}
}

// Regression (agent-message-queue-hgqq / lead 09:48:13 #1): two views that
// differ ONLY in the AsOf of an unchanged app-server limit reading have
// the same facts digest. ProjectedRunout must be derived from the reading's
// own clock (AsOf) so the digest does not move with the projection clock.
func TestProjectedRunoutDoesNotMoveTheFactsDigest(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	mk := func(asOf time.Time) *UsageView {
		p := 50.0
		fixedResets := time.Date(2026, 12, 6, 13, 0, 0, 0, time.UTC)
		return &UsageView{
			Accounts: []AccountUsage{{
				Key: "claude:home-a", Harness: usage.Claude,
				Limits: []usage.Limit{{
					Kind: "window", Name: "5h", Source: appServer,
					UsedPercent: &p, WindowMinutes: int64((5 * time.Hour) / time.Minute),
					ResetsAt: ptrTime(fixedResets), AsOf: asOf,
				}},
			}},
		}
	}
	mkOne := func(asOf time.Time) Acquisition {
		return Acquisition{
			ProjectID: "amq",
			Input:     Input{Now: now, Config: DefaultConfig()},
			Usage:     mk(asOf),
			Messages:  nil,
			Evidence:  nil,
		}
	}
	d1 := mkOne(now.Add(-time.Hour)).factsMarker()
	d2 := mkOne(now.Add(-30 * time.Minute)).factsMarker()
	if d1 != d2 {
		t.Fatalf("unchanged app-server reading changed the digest across AsOf moves: %s vs %s", d1, d2)
	}
}

func ptrTime(t time.Time) *time.Time { return &t }
