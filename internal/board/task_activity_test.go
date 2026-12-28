package board

import (
	"encoding/json"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/usage/edge"
	"github.com/avivsinai/agent-message-queue/usage/taskcost"
)

func commitTestSnapshot(t *testing.T, baseRoot string, acq Acquisition) (Snapshot, Store) {
	t.Helper()
	identity, err := fsq.StableTreeIdentity(baseRoot)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(baseRoot, identity, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	initial, err := store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	acq.ProjectID = initial.ProjectID
	state, err := store.CommitState(t.Context(), acq)
	if err != nil {
		t.Fatal(err)
	}
	return state, store
}

func TestProjectTaskActivityActiveAndHistoryWithTokensAndExclusivity(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	baseRoot := t.TempDir()

	liveStart := now.Add(-20 * time.Minute)
	doneStart := now.Add(-2 * time.Hour)
	doneEnd := now.Add(-90 * time.Minute)
	pricedStart := now.Add(-60 * time.Minute)
	pricedEnd := now.Add(-40 * time.Minute)

	beadsNS := filepath.Join(baseRoot, ".beads")
	acq := Acquisition{
		ModelObservations: []usage.ModelObservation{
			{Session: "s1", Handle: "worker-a", Harness: usage.Claude, ConversationID: "11111111-2222-4333-8444-555555555555", Model: "claude-sonnet-4-6", At: now.Add(-time.Minute)},
			{Session: "s1", Handle: "worker-b", Harness: usage.Claude, ConversationID: "21111111-2222-4333-8444-555555555555", Model: "/etc/private/../bad", At: now.Add(-time.Minute)},
			{Session: "s1", Handle: "worker-c", Harness: usage.Claude, ConversationID: "31111111-2222-4333-8444-555555555555", Model: "gpt-5.4", At: pricedStart.Add(5 * time.Minute)},
		},
		Input: Input{
			Now: now,
			Known: map[string]string{
				"demo-live":   "in_progress",
				"demo-ov1":    "in_progress",
				"demo-ov2":    "in_progress",
				"demo-done":   "closed",
				"demo-priced": "closed",
			},
			Results: []NamedResult{
				{
					Name: "amq",
					Result: Result{
						Status:     StatusOK,
						ObservedAt: now,
						AMQ: &AMQContext{
							BaseRoot: baseRoot,
							Sessions: []SessionInfo{{Name: "s1"}},
							Conversations: []Conversation{
								{Session: "s1", Handle: "worker-a", Provider: usage.Claude, ID: "11111111-2222-4333-8444-555555555555", State: "ready"},
								{Session: "s1", Handle: "worker-b", Provider: usage.Claude, ID: "21111111-2222-4333-8444-555555555555", State: "ready"},
								{Session: "s1", Handle: "worker-c", Provider: usage.Claude, ID: "31111111-2222-4333-8444-555555555555", State: "ready"},
							},
						},
						Roster: []RosterEntry{
							{Session: "s1", Handle: "worker-a", ValidHandle: true, Counted: true, StartedAt: now.Add(-4 * time.Hour)},
							{Session: "s1", Handle: "worker-b", ValidHandle: true, Counted: true, StartedAt: now.Add(-4 * time.Hour)},
							{Session: "s1", Handle: "worker-c", ValidHandle: true, Counted: true, StartedAt: now.Add(-4 * time.Hour)},
						},
					},
				},
				{Name: "amq-history", Result: Result{Status: StatusOK, ObservedAt: now}},
				{
					Name: "beads",
					Result: Result{
						Status:     StatusOK,
						ObservedAt: now,
						Namespace:  beadsNS,
						Items: []Item{
							{
								Source: "beads", Namespace: beadsNS, Ref: Ref{Kind: RefBead, ID: "demo-live"},
								Title: "Live exclusive task", State: StateActive, Structural: true,
								Owner:     Owner{Kind: OwnerAgent, Handle: "worker-a"},
								Reason:    Reason{Field: "status", Text: "bead in progress", Since: liveStart},
								UpdatedAt: liveStart,
								Evidence:  []Evidence{{Field: "started_at", At: liveStart}},
							},
							{
								Source: "beads", Namespace: beadsNS, Ref: Ref{Kind: RefBead, ID: "demo-ov1"},
								Title: "Overlapping task one", State: StateActive, Structural: true,
								Owner:     Owner{Kind: OwnerAgent, Handle: "worker-b"},
								Reason:    Reason{Field: "status", Text: "bead in progress", Since: liveStart},
								UpdatedAt: liveStart,
								Evidence:  []Evidence{{Field: "started_at", At: liveStart}},
							},
							{
								Source: "beads", Namespace: beadsNS, Ref: Ref{Kind: RefBead, ID: "demo-ov2"},
								Title: "Overlapping task two", State: StateActive, Structural: true,
								Owner:     Owner{Kind: OwnerAgent, Handle: "worker-b"},
								Reason:    Reason{Field: "status", Text: "bead in progress", Since: liveStart.Add(5 * time.Minute)},
								UpdatedAt: liveStart.Add(5 * time.Minute),
								Evidence:  []Evidence{{Field: "started_at", At: liveStart.Add(5 * time.Minute)}},
							},
							{
								Source: "beads", Namespace: beadsNS, Ref: Ref{Kind: RefBead, ID: "demo-done"},
								Title: "Unpriced completed task", State: StateDone, Structural: true,
								Owner:     Owner{Kind: OwnerAgent, Handle: "worker-a"},
								Reason:    Reason{Field: "status", Text: "bead closed", Since: doneEnd},
								UpdatedAt: doneEnd,
								Evidence: []Evidence{
									{Field: "started_at", At: doneStart},
									{Field: "closed_at", At: doneEnd},
								},
							},
							{
								Source: "beads", Namespace: beadsNS, Ref: Ref{Kind: RefBead, ID: "demo-priced"},
								Title: "Priced completed task", State: StateDone, Structural: true,
								Owner:     Owner{Kind: OwnerAgent, Handle: "worker-c"},
								Reason:    Reason{Field: "status", Text: "bead closed", Since: pricedEnd},
								UpdatedAt: pricedEnd,
								Evidence: []Evidence{
									{Field: "started_at", At: pricedStart},
									{Field: "closed_at", At: pricedEnd},
								},
							},
						},
					},
				},
			},
		},
	}
	s, _ := commitTestSnapshot(t, baseRoot, acq)
	s.PublishedAt = now.Add(-5 * time.Second)
	s.HistoryBaseline = now.Add(-24 * time.Hour)
	fresh := Freshness{Generation: s.Generation, At: now}

	pLive := 0.35
	pDone := 1.25
	rows := map[usage.SessionRef][]edge.HistoryLine{
		{Harness: usage.Claude, ID: "11111111-2222-4333-8444-555555555555"}: {
			// During demo-done (unpriced, exact tokens)
			{Session: "11111111-2222-4333-8444-555555555555", At: doneStart.Add(5 * time.Minute), Counts: edge.HistoryCounts{In: 2000, Out: 400, CacheRead: 10000, CacheWrite: 500, CacheWrite1h: 100}},
			// During demo-live (in-flight priced + tokens)
			{Session: "11111111-2222-4333-8444-555555555555", At: liveStart.Add(5 * time.Minute), Counts: edge.HistoryCounts{In: 3000, Out: 600, CacheRead: 12000, CacheWrite: 400, Cost: &pLive, CostKind: "list-price"}},
		},
		{Harness: usage.Claude, ID: "21111111-2222-4333-8444-555555555555"}: {
			{Session: "21111111-2222-4333-8444-555555555555", At: liveStart.Add(6 * time.Minute), Counts: edge.HistoryCounts{In: 9000, Out: 900, Cost: &pDone}},
		},
		{Harness: usage.Claude, ID: "31111111-2222-4333-8444-555555555555"}: {
			{Session: "31111111-2222-4333-8444-555555555555", At: pricedStart.Add(5 * time.Minute), Counts: edge.HistoryCounts{In: 4000, Out: 800, CacheRead: 20000, CacheWrite: 200, Cost: &pDone, CostKind: "provider-billed"}},
		},
	}
	s = s.WithModelCostHistory(rows, false)

	// Verify TaskActivityHistoryFilter covers the active + historical windows.
	filter, err := TaskActivityHistoryFilter(s, DefaultConfig(), fresh, now, TaskActivityOptions{Since: 24 * time.Hour, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(filter.Windows) != 3 {
		t.Fatalf("filter windows = %d, want 3 mapped sessions", len(filter.Windows))
	}

	report, err := s.ProjectTaskActivity(DefaultConfig(), fresh, now, TaskActivityOptions{Since: 24 * time.Hour, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if report.Schema != TasksSchema || report.Stale || !report.Coverage.BeadsPresent || !report.Coverage.UsageComplete {
		t.Fatalf("report header = %+v", report)
	}
	if len(report.Active) != 3 {
		t.Fatalf("active len = %d, want 3: %+v", len(report.Active), report.Active)
	}

	activeByBead := map[string]ActiveTaskActivity{}
	for _, a := range report.Active {
		activeByBead[a.BeadID] = a
	}
	live := activeByBead["demo-live"]
	if !live.Exclusive || !live.InFlight || live.Model != "claude-sonnet-4-6" {
		t.Fatalf("demo-live = %+v", live)
	}
	if live.ElapsedSeconds == nil || math.Abs(*live.ElapsedSeconds-1200) > 1e-6 {
		t.Fatalf("demo-live elapsed = %v, want 1200", live.ElapsedSeconds)
	}
	if live.TokenStatus != taskcost.TokenStatusPartial || live.CostStatus != taskcost.StatusPartial || live.Reason != taskcost.ReasonInFlight {
		t.Fatalf("demo-live statuses = %+v, want partial/in_flight lower bound", live)
	}
	if live.Tokens == nil || live.Tokens.Total != 16000 || live.USD == nil || math.Abs(*live.USD-0.35) > 1e-9 {
		t.Fatalf("demo-live metrics = %+v", live)
	}

	for _, id := range []string{"demo-ov1", "demo-ov2"} {
		ov := activeByBead[id]
		if ov.Exclusive || ov.Tokens != nil || ov.USD != nil || ov.Reason != taskcost.ReasonNotExclusive {
			t.Fatalf("overlapping active %s leaked metrics: %+v", id, ov)
		}
		if ov.Model != "" {
			t.Fatalf("refused model name leaked on %s: %q", id, ov.Model)
		}
	}

	if len(report.History) != 2 {
		t.Fatalf("history len = %d, want 2: %+v", len(report.History), report.History)
	}
	// Newest-first: demo-priced (11:20) before demo-done (10:30).
	if report.History[0].BeadID != "demo-priced" || report.History[1].BeadID != "demo-done" {
		t.Fatalf("history order = [%s, %s], want newest-first [demo-priced, demo-done]", report.History[0].BeadID, report.History[1].BeadID)
	}
	priced := report.History[0]
	if !priced.Exclusive || priced.TokenStatus != taskcost.TokenStatusOK || priced.CostStatus != taskcost.StatusOK ||
		priced.Tokens == nil || priced.Tokens.Total != 25000 || priced.USD == nil || *priced.USD != 1.25 ||
		priced.WallSeconds == nil || *priced.WallSeconds != 1200 || priced.Model != "gpt-5.4" {
		t.Fatalf("demo-priced = %+v", priced)
	}
	unpriced := report.History[1]
	if !unpriced.Exclusive || unpriced.TokenStatus != taskcost.TokenStatusOK || unpriced.CostStatus != taskcost.StatusUnavailable ||
		unpriced.Reason != taskcost.ReasonUnpricedRows || unpriced.USD != nil ||
		unpriced.Tokens == nil || unpriced.Tokens.Total != 12900 || unpriced.Tokens.CacheWrite1h != 100 ||
		unpriced.WallSeconds == nil || *unpriced.WallSeconds != 1800 {
		t.Fatalf("demo-done (unpriced with exact tokens) = %+v", unpriced)
	}

	// Privacy invariant: serialized JSON must contain no native session UUIDs or refused model path.
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, secret := range []string{"11111111-2222", "21111111-2222", "31111111-2222", "/etc/private", baseRoot} {
		if strings.Contains(text, secret) {
			t.Fatalf("TaskActivityReport JSON leaked %q: %s", secret, text)
		}
	}
}

func TestProjectTaskActivityNonBeadsStaleAndLimit(t *testing.T) {
	f := newModelTaskCostFixture(t)
	f.task("non-bead-1", "alpha", "alpha-1", "alpha-lead", 5, 15, 18)
	f.task("non-bead-2", "alpha", "alpha-1", "alpha-lead", 25, 35, 38)
	f.conversation("alpha", "alpha-1", "native-worker-private")
	f.conversation("alpha", "alpha-lead", "native-lead-private")
	p := 0.80
	ref := usage.SessionRef{Harness: usage.Claude, ID: "native-worker-private"}
	f.rows[ref] = []edge.HistoryLine{
		{Session: ref.ID, At: f.at.Add(8 * time.Minute), Counts: edge.HistoryCounts{In: 1000, Out: 500, Cost: &p, CostKind: "list-price"}},
		{Session: ref.ID, At: f.at.Add(28 * time.Minute), Counts: edge.HistoryCounts{In: 2000, Out: 600, Cost: &p, CostKind: "list-price"}},
	}
	// Make snapshot stale (published 2h before now).
	now := f.at.Add(3 * time.Hour)
	f.state.PublishedAt = f.at.Add(45 * time.Minute)
	f.state.Input.Now = f.at.Add(45 * time.Minute)
	state := f.state.WithModelCostHistory(f.rows, false)

	// Limit to 1: verifies newest-first + history_truncated + missing beads source works generically.
	report, err := state.ProjectTaskActivity(DefaultConfig(), Freshness{}, now, TaskActivityOptions{Since: 24 * time.Hour, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if !report.Stale || report.Coverage.BeadsPresent {
		t.Fatalf("stale/beads flags = stale:%v beads:%v", report.Stale, report.Coverage.BeadsPresent)
	}
	if report.Coverage.HistoryTotal != 2 || !report.Coverage.HistoryTruncated || len(report.History) != 1 {
		t.Fatalf("truncation = total:%d truncated:%v len:%d", report.Coverage.HistoryTotal, report.Coverage.HistoryTruncated, len(report.History))
	}
	got := report.History[0]
	if got.CardID != "non-bead-2" || got.BeadID != "" || got.Outcome != "pass" || !got.Exclusive {
		t.Fatalf("newest non-bead task = %+v", got)
	}
	if got.ActiveSeconds == nil || *got.ActiveSeconds != 600 || got.Tokens == nil || got.Tokens.Total != 2600 || got.USD == nil || *got.USD != 0.80 {
		t.Fatalf("non-bead-2 metrics = %+v", got)
	}

	// Verify in-flight open work does NOT enter settled CostPerAccepted.
	f.event("open-task-assign", "alpha", "alpha-lead", "status", 40, map[string]any{"event": "assigned", "task": "live-only"}, "alpha-1")
	f.rows[ref] = append(f.rows[ref], edge.HistoryLine{
		Session: ref.ID, At: f.at.Add(42 * time.Minute), Counts: edge.HistoryCounts{In: 50000, Out: 10000, Cost: modelTaskCostPrice(99.0)},
	})
	history, _ := f.history(t, false)
	if len(history.Report.Models) != 1 || history.Report.Models[0].CostPerAccepted.USD == nil || math.Abs(*history.Report.Models[0].CostPerAccepted.USD-0.80) > 1e-9 {
		t.Fatalf("in-flight open span polluted CostPerAccepted: %+v", history.Report.Models)
	}
}
