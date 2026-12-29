package board

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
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
	if err := os.MkdirAll(filepath.Join(baseRoot, "s1"), 0o700); err != nil {
		t.Fatal(err)
	}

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
							{Session: "s1", Handle: "worker-c", ValidHandle: true, Counted: true, Model: "gpt-5.4", StartedAt: now.Add(-4 * time.Hour)},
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
	if err := os.MkdirAll(filepath.Join(f.state.BaseRoot, "alpha"), 0o700); err != nil {
		t.Fatal(err)
	}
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

// taskActivityFixture is a published board with one mapped seat, s1/worker,
// whose present launch started 10 minutes before now. The base root declares the
// same handle, as a default setup does.
type taskActivityFixture struct {
	*modelTaskCostFixture
	now   time.Time
	acq   Acquisition
	store Store
}

func newTaskActivityFixture(t *testing.T, beads ...Item) *taskActivityFixture {
	t.Helper()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	baseRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(baseRoot, "s1"), 0o700); err != nil {
		t.Fatal(err)
	}
	f := &taskActivityFixture{now: now, modelTaskCostFixture: &modelTaskCostFixture{t: t, at: now, rows: map[usage.SessionRef][]edge.HistoryLine{}}}
	f.acq = Acquisition{Input: Input{Now: now, Known: map[string]string{}, Results: []NamedResult{
		{Name: "amq", Result: Result{Status: StatusOK, ObservedAt: now, AMQ: &AMQContext{
			BaseRoot: baseRoot, Sessions: []SessionInfo{{Name: "s1"}},
			Conversations: []Conversation{{Session: "s1", Handle: "worker", Provider: usage.Claude, ID: "native-worker-private", State: "ready"}},
		}, Roster: []RosterEntry{{Session: "s1", Handle: "worker", ValidHandle: true, Counted: true, Model: "gpt-5.4", StartedAt: now.Add(-10 * time.Minute)},
			{Handle: "worker", ValidHandle: true, Counted: true}}}},
		{Name: "amq-history", Result: Result{Status: StatusOK, ObservedAt: now}},
		{Name: "beads", Result: Result{Status: StatusOK, ObservedAt: now, Namespace: filepath.Join(baseRoot, ".beads")}},
	}}}
	for i := range beads {
		beads[i].Namespace = filepath.Join(baseRoot, ".beads")
		f.acq.Input.Known[beads[i].Ref.ID] = beads[i].Evidence[0].Value
	}
	f.acq.Input.Results[2].Result.Items = beads
	f.state, f.store = commitTestSnapshot(t, baseRoot, f.acq)
	f.state.HistoryBaseline = now.Add(-24 * time.Hour)
	f.state.Messages = map[string]Message{}
	return f
}

// taskActivityBead is a bead of s1/worker; start and changed are minutes
// relative to now.
func taskActivityBead(id string, state State, status string, start, changed int) Item {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	at := now.Add(time.Duration(changed) * time.Minute)
	bead := Item{
		Source: "beads", Ref: Ref{Kind: RefBead, ID: id}, Title: "Task " + id, State: state, Structural: true,
		Owner: Owner{Kind: OwnerAgent, Handle: "worker"}, Reason: Reason{Field: "status", Text: "bead " + status, Since: at}, UpdatedAt: at,
		Evidence: []Evidence{{Field: "status", Value: status, At: at}, {Field: "started_at", At: now.Add(time.Duration(start) * time.Minute)}},
	}
	if state == StateDone {
		bead.Evidence = append(bead.Evidence, Evidence{Field: "closed_at", At: at})
	}
	return bead
}

func (f *taskActivityFixture) usage(minute, tokens int) {
	ref := usage.SessionRef{Harness: usage.Claude, ID: "native-worker-private"}
	f.rows[ref] = append(f.rows[ref], edge.HistoryLine{Session: ref.ID, At: f.at.Add(time.Duration(minute) * time.Minute), Counts: edge.HistoryCounts{In: int64(tokens)}})
}

func (f *taskActivityFixture) cancel(beadID string) {
	f.t.Helper()
	for id, task := range f.state.Tasks {
		if task.Fact.Ref.Kind == RefBead && task.Fact.Ref.ID == beadID {
			task.Cancelled = true
			f.state.Tasks[id] = task
			return
		}
	}
	f.t.Fatalf("bead %q has no task", beadID)
}

// report attaches only the usage that the history filter asks for, as the
// command does.
func (f *taskActivityFixture) report() TaskActivityReport {
	f.t.Helper()
	f.state.PublishedAt = f.now
	fresh, opts := Freshness{Generation: f.state.Generation, At: f.now}, TaskActivityOptions{Since: 24 * time.Hour}
	filter, err := TaskActivityHistoryFilter(f.state, DefaultConfig(), fresh, f.now, opts)
	if err != nil {
		f.t.Fatal(err)
	}
	rows := map[usage.SessionRef][]edge.HistoryLine{}
	for ref, windows := range filter.Windows {
		for _, line := range f.rows[ref] {
			for _, window := range windows {
				if !line.At.Before(window.Since) && (window.Until.IsZero() || line.At.Before(window.Until)) {
					rows[ref] = append(rows[ref], line)
					break
				}
			}
		}
	}
	report, err := f.state.WithModelCostHistory(rows, false).ProjectTaskActivity(DefaultConfig(), fresh, f.now, opts)
	if err != nil {
		f.t.Fatal(err)
	}
	return report
}

// Each case is a fault of the first task export that its two reviews
// reproduced (agent-message-queue-pocb).
func TestProjectTaskActivityReportsTrueFigures(t *testing.T) {
	for _, test := range []struct {
		name   string
		state  State
		status string
	}{{name: "active", state: StateActive, status: "in_progress"}, {name: "done", state: StateDone, status: "closed"}} {
		t.Run("a "+test.name+" bead that is no longer reported did not finish", func(t *testing.T) {
			f := newTaskActivityFixture(t, taskActivityBead("demo-gone", test.state, test.status, -60, -30))
			f.acq.Input.Now = f.now.Add(time.Second)
			for i := range f.acq.Input.Results {
				f.acq.Input.Results[i].Result.ObservedAt = f.acq.Input.Now
			}
			f.acq.Input.Known = map[string]string{}
			f.acq.Input.Results[2].Result.Items = nil
			f.acq.ProjectID = f.state.ProjectID
			var err error
			if f.state, err = f.store.CommitState(t.Context(), f.acq); err != nil {
				t.Fatal(err)
			}
			f.now = f.acq.Input.Now
			historical := f.state.ProjectFresh(DefaultConfig(), f.now, "", Freshness{Generation: f.state.Generation, At: f.now}).Historical
			if len(historical) != 1 || historical[0].HistoryStatus != "not reported" {
				t.Fatalf("fixture cards = %+v", historical)
			}
			if report := f.report(); len(report.Active) != 0 || len(report.History) != 0 {
				t.Fatalf("report = %+v", report)
			}
		})
	}
	t.Run("a source-missing card still contests another card's usage", func(t *testing.T) {
		done := taskActivityBead("demo-done", StateDone, "closed", -50, -45)
		gone := taskActivityBead("demo-gone", StateActive, "in_progress", -60, -60)
		f := newTaskActivityFixture(t, done, gone)
		f.usage(-48, 6500)
		f.acq.Input.Now = f.now.Add(time.Second)
		for i := range f.acq.Input.Results {
			f.acq.Input.Results[i].Result.ObservedAt = f.acq.Input.Now
		}
		f.acq.Input.Known = map[string]string{"demo-done": "closed"}
		f.acq.Input.Results[2].Result.Items = f.acq.Input.Results[2].Result.Items[:1]
		f.acq.ProjectID = f.state.ProjectID
		var err error
		if f.state, err = f.store.CommitState(t.Context(), f.acq); err != nil {
			t.Fatal(err)
		}
		f.now = f.acq.Input.Now
		report := f.report()
		if len(report.Active) != 0 || len(report.History) != 1 || report.History[0].BeadID != "demo-done" {
			t.Fatalf("report = %+v", report)
		}
		row := report.History[0]
		if row.Exclusive || row.Tokens != nil || row.USD != nil || row.Reason != taskcost.ReasonNotExclusive {
			t.Fatalf("source-missing overlap = %+v", row)
		}
	})
	t.Run("an open bead with a passed delivery is one task", func(t *testing.T) {
		f := newTaskActivityFixture(t, taskActivityBead("demo-open", StateActive, "in_progress", -60, -60))
		f.task("demo-open", "s1", "worker", "lead", -60, -40, -38)
		f.usage(-50, 6500)
		report := f.report()
		if len(report.Active) != 1 || len(report.History) != 0 || report.Active[0].Tokens == nil || report.Active[0].Tokens.Total != 6500 {
			t.Fatalf("active = %+v, history = %+v", report.Active, report.History)
		}
	})
	t.Run("a card consumes only the model task at its root and session", func(t *testing.T) {
		t.Run("different session", func(t *testing.T) {
			f := newTaskActivityFixture(t, taskActivityBead("demo-scope", StateActive, "in_progress", -60, -30))
			f.task("demo-scope", "s2", "worker", "lead", -60, -40, -38)
			report := f.report()
			if len(report.Active) != 1 || len(report.History) != 1 || report.History[0].Owners[0].Session != "s2" {
				t.Fatalf("active = %+v, history = %+v", report.Active, report.History)
			}
		})
		t.Run("different root", func(t *testing.T) {
			for _, test := range []struct {
				name   string
				state  State
				status string
			}{
				{name: "working", state: StateActive, status: "in_progress"},
				{name: "blocked", state: StateBlocked, status: "blocked"},
				{name: "finished", state: StateDone, status: "closed"},
			} {
				t.Run(test.name, func(t *testing.T) {
					f := newTaskActivityFixture(t, taskActivityBead("demo-scope", test.state, test.status, -60, -30))
					f.task("demo-scope", "s1", "worker", "lead", -60, -40, -38)
					f.usage(-50, 6500)
					otherRoot := filepath.Join(f.state.BaseRoot, "other-root")
					if err := os.MkdirAll(otherRoot, 0o700); err != nil {
						t.Fatal(err)
					}
					messages := f.state.Messages
					f.state.Messages = map[string]Message{}
					for _, message := range messages {
						message.Key = otherRoot + "#" + message.ID
						message.Root = otherRoot
						message.Copies = []MessageCopy{{Root: otherRoot, Session: message.Session}}
						f.state.Messages[message.Key] = message
					}
					report := f.report()
					wantActive, wantHistory := 1, 1
					if test.state == StateDone {
						wantActive, wantHistory = 0, 2
					}
					if len(report.Active) != wantActive || len(report.History) != wantHistory {
						t.Fatalf("active = %+v, history = %+v", report.Active, report.History)
					}
					for _, row := range report.Active {
						if row.Tokens != nil || row.USD != nil {
							t.Fatalf("other root charged active card = %+v", row)
						}
					}
					standalone := 0
					for _, row := range report.History {
						if row.BeadID != "" {
							if row.Tokens != nil || row.USD != nil {
								t.Fatalf("other root charged finished card = %+v", row)
							}
							continue
						}
						standalone++
						if row.Tokens == nil || row.Tokens.Total != 6500 {
							t.Fatalf("other root task lost its work = %+v", row)
						}
					}
					if standalone != 1 {
						t.Fatalf("standalone tasks = %d, history = %+v", standalone, report.History)
					}
				})
			}
		})
		t.Run("symlinked current root", func(t *testing.T) {
			f := newTaskActivityFixture(t, taskActivityBead("demo-scope", StateActive, "in_progress", -60, -30))
			f.task("demo-scope", "s1", "worker", "lead", -60, -40, -38)
			f.usage(-50, 6500)
			alias := filepath.Join(filepath.Dir(f.state.BaseRoot), "queue-alias")
			if err := os.Symlink(f.state.BaseRoot, alias); err != nil {
				t.Fatal(err)
			}
			amq := f.state.Input.Results[0].Result.AMQ
			amq.BaseRoot = alias
			amq.Sessions = []SessionInfo{{Name: "s1", Path: filepath.Join(alias, "s1")}}
			report := f.report()
			if len(report.Active) != 1 || len(report.History) != 0 || report.Active[0].Tokens == nil || report.Active[0].Tokens.Total != 6500 {
				t.Fatalf("symlink lost the card's work: active = %+v, history = %+v", report.Active, report.History)
			}
		})
	})
	t.Run("tracker occupancy suppresses AMQ-backed usage", func(t *testing.T) {
		for _, cardLinked := range []bool{true, false} {
			t.Run(fmt.Sprintf("card linked %t", cardLinked), func(t *testing.T) {
				beads := []Item{taskActivityBead("demo-blocked", StateBlocked, "blocked", -56, -45)}
				if cardLinked {
					beads = append([]Item{taskActivityBead("demo-amq", StateDone, "closed", -60, -30)}, beads...)
				}
				f := newTaskActivityFixture(t, beads...)
				f.task("demo-amq", "s1", "worker", "lead", -60, -50, -30)
				f.usage(-55, 6500)
				report := f.report()
				if len(report.Active) != 1 || len(report.History) != 1 {
					t.Fatalf("report = %+v", report)
				}
				row := report.History[0]
				if row.Exclusive || row.Tokens != nil || row.USD != nil || row.Reason != taskcost.ReasonNotExclusive {
					t.Fatalf("AMQ-backed overlap = %+v", row)
				}
			})
		}
	})
	t.Run("a blocked bead shared its seat until it was blocked", func(t *testing.T) {
		f := newTaskActivityFixture(t,
			taskActivityBead("demo-blocked", StateBlocked, "blocked", -60, -30),
			taskActivityBead("demo-shared", StateDone, "closed", -45, -20),
			taskActivityBead("demo-alone", StateDone, "closed", -15, -5))
		f.usage(-40, 6500)
		f.usage(-10, 100)
		got := map[string]HistoryTaskActivity{}
		for _, row := range f.report().History {
			got[row.BeadID] = row
		}
		if row := got["demo-shared"]; row.Exclusive || row.Tokens != nil || row.Reason != taskcost.ReasonNotExclusive {
			t.Fatalf("shared span = %+v", row)
		}
		if row := got["demo-alone"]; !row.Exclusive || row.Tokens == nil || row.Tokens.Total != 100 {
			t.Fatalf("span after the block = %+v", row)
		}
	})
	t.Run("one task ID in two sessions is two tasks", func(t *testing.T) {
		f := newModelTaskCostFixture(t)
		f.task("same-id", "alpha", "alpha-1", "alpha-lead", 5, 15, 18)
		f.task("same-id", "beta", "beta-1", "beta-lead", 25, 35, 38)
		now := f.at.Add(time.Hour)
		f.state.PublishedAt, f.state.Input.Now = now, now
		report, err := f.state.WithModelCostHistory(f.rows, false).ProjectTaskActivity(DefaultConfig(), Freshness{}, now, TaskActivityOptions{Since: 24 * time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		var sessions []string
		for _, row := range report.History {
			sessions = append(sessions, row.Owners[0].Session)
		}
		if strings.Join(sessions, ",") != "beta,alpha" {
			t.Fatalf("history = %+v", report.History)
		}
	})
	t.Run("a finished task keeps only the model of its own time", func(t *testing.T) {
		f := newTaskActivityFixture(t,
			taskActivityBead("demo-before", StateDone, "closed", -80, -70),
			taskActivityBead("demo-after", StateDone, "closed", -8, -5))
		report := f.report()
		if len(report.History) != 2 || report.History[0].Model != "gpt-5.4" || report.History[1].Model != "" {
			t.Fatalf("history = %+v", report.History)
		}
	})
	t.Run("a card ID opens the card on the board", func(t *testing.T) {
		f := newTaskActivityFixture(t,
			taskActivityBead("demo-live", StateActive, "in_progress", -30, -30),
			taskActivityBead("demo-done", StateDone, "closed", -80, -70))
		model := f.state.ProjectFresh(DefaultConfig(), f.now, "", Freshness{Generation: f.state.Generation, At: f.now})
		cards := map[string]string{}
		for _, column := range model.Columns {
			for _, card := range column.Cards {
				cards[card.ID] = card.Refs[0].ID
			}
		}
		for _, card := range model.Historical {
			cards[card.ID] = card.Refs[0].ID
		}
		report := f.report()
		if len(report.Active) != 1 || len(report.History) != 1 || cards[report.Active[0].CardID] != "demo-live" || cards[report.History[0].CardID] != "demo-done" {
			t.Fatalf("board cards = %v, report = %+v", cards, report)
		}
	})
	t.Run("planned and untimed cancelled cards are omitted", func(t *testing.T) {
		for _, test := range []struct {
			name      string
			state     State
			status    string
			cancelled bool
		}{{name: "planned", state: StatePlanned, status: "open"}, {name: "cancelled", state: StateActive, status: "in_progress", cancelled: true}} {
			t.Run(test.name, func(t *testing.T) {
				f := newTaskActivityFixture(t, taskActivityBead("demo-omitted", test.state, test.status, -60, -30))
				if test.cancelled {
					f.cancel("demo-omitted")
				}
				if report := f.report(); len(report.Active) != 0 || len(report.History) != 0 {
					t.Fatalf("report = %+v", report)
				}
			})
		}
	})
	t.Run("open cards without a pass or takeover stay active", func(t *testing.T) {
		for _, verdict := range []string{"", "fix"} {
			t.Run("verdict "+verdict, func(t *testing.T) {
				f := newTaskActivityFixture(t, taskActivityBead("demo-open", StateActive, "in_progress", -60, -60))
				f.event("open-assign", "s1", "lead", "status", -60, map[string]any{"event": "assigned", "task": "demo-open"}, "worker")
				f.event("open-delivery", "s1", "worker", "handoff", -40, modelHistoryDelivery("demo-open", strings.Repeat("a", 40), "S"), "lead")
				if verdict != "" {
					f.event("open-review", "s1", "lead", "review_response", -38, modelHistoryReview("demo-open", verdict, 1, false), "worker")
				}
				if report := f.report(); len(report.Active) != 1 || len(report.History) != 0 {
					t.Fatalf("report = %+v", report)
				}
			})
		}
	})
	t.Run("a cancelled card with an unreviewed delivery keeps its usage", func(t *testing.T) {
		f := newTaskActivityFixture(t, taskActivityBead("demo-cancelled", StateDone, "closed", -60, -30))
		f.cancel("demo-cancelled")
		f.event("cancelled-assign", "s1", "lead", "status", -60, map[string]any{"event": "assigned", "task": "demo-cancelled"}, "worker")
		f.event("cancelled-delivery", "s1", "worker", "handoff", -40, modelHistoryDelivery("demo-cancelled", strings.Repeat("a", 40), "S"), "lead")
		f.usage(-50, 6500)
		report := f.report()
		if len(report.History) != 1 {
			t.Fatalf("history = %+v", report.History)
		}
		row := report.History[0]
		if row.Outcome != "cancelled" || !row.CompletedAt.Equal(f.now.Add(-30*time.Minute)) || row.ActiveSeconds == nil || *row.ActiveSeconds != 1200 ||
			row.Tokens == nil || row.Tokens.Total != 6500 || row.CostStatus != taskcost.StatusUnavailable || row.Reason != taskcost.ReasonUnpricedRows {
			t.Fatalf("cancelled bead = %+v", row)
		}
	})
	t.Run("a closed bead with an unreviewed delivery keeps its usage", func(t *testing.T) {
		f := newTaskActivityFixture(t, taskActivityBead("demo-closed", StateDone, "closed", -60, -30))
		f.event("closed-assign", "s1", "lead", "status", -60, map[string]any{"event": "assigned", "task": "demo-closed"}, "worker")
		f.event("closed-delivery", "s1", "worker", "handoff", -40, modelHistoryDelivery("demo-closed", strings.Repeat("a", 40), "S"), "lead")
		f.usage(-50, 6500)
		report := f.report()
		if len(report.History) != 1 {
			t.Fatalf("history = %+v", report.History)
		}
		row := report.History[0]
		if row.Outcome != "closed" || !row.CompletedAt.Equal(f.now.Add(-30*time.Minute)) || row.ActiveSeconds == nil || *row.ActiveSeconds != 1200 ||
			row.Tokens == nil || row.Tokens.Total != 6500 || row.CostStatus != taskcost.StatusUnavailable || row.Reason != taskcost.ReasonUnpricedRows {
			t.Fatalf("closed bead = %+v", row)
		}
	})
}
