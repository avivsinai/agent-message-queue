package board

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/usage/edge"
	"github.com/avivsinai/agent-message-queue/usage/taskcost"
)

type modelTaskCostFixture struct {
	t     *testing.T
	state Snapshot
	at    time.Time
	rows  map[usage.SessionRef][]edge.HistoryLine
}

func newModelTaskCostFixture(t *testing.T) *modelTaskCostFixture {
	t.Helper()
	state, at := modelHistoryFixture(t)
	return &modelTaskCostFixture{t: t, state: state, at: at, rows: map[usage.SessionRef][]edge.HistoryLine{}}
}

func (f *modelTaskCostFixture) event(id, session, from, kind string, minute int, context map[string]any, to ...string) {
	f.t.Helper()
	modelHistoryEvent(f.t, &f.state, f.at, id, session, from, kind, minute, context)
	key := f.state.BaseRoot + "#" + id
	message := f.state.Messages[key]
	message.To = append([]string(nil), to...)
	f.state.Messages[key] = message
}

func (f *modelTaskCostFixture) task(id, session, worker, lead string, start, delivered, reviewed int) {
	f.event(id+"-assign", session, lead, "status", start, map[string]any{"event": "assigned", "task": id}, worker)
	f.event(id+"-delivery", session, worker, "handoff", delivered, modelHistoryDelivery(id, strings.Repeat("a", 40), "S"), lead)
	f.event(id+"-review", session, lead, "review_response", reviewed, modelHistoryReview(id, "pass", 1, false), worker)
}

func (f *modelTaskCostFixture) conversation(session, handle, native string) {
	f.state.Input.Results[0].Result.AMQ.Conversations = append(f.state.Input.Results[0].Result.AMQ.Conversations,
		Conversation{Session: session, Handle: handle, Provider: "native-harness", ID: native, State: "ready"})
}

func (f *modelTaskCostFixture) row(native string, minute int, usd *float64) {
	ref := usage.SessionRef{Harness: "native-harness", ID: native}
	f.rows[ref] = append(f.rows[ref], edge.HistoryLine{Session: native, At: f.at.Add(time.Duration(minute) * time.Minute), Counts: edge.HistoryCounts{Cost: usd}})
}

func (f *modelTaskCostFixture) history(t *testing.T, partial bool) (ModelHistory, Snapshot) {
	t.Helper()
	state := f.state.WithModelCostHistory(f.rows, partial)
	history, err := state.ModelHistory(f.at, f.at.Add(90*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	return history, state
}

func modelTaskCostPrice(usd float64) *float64 { return &usd }

func requireModelTaskCostUSD(t *testing.T, cost ModelCost, want float64) {
	t.Helper()
	if cost.USD == nil || math.Abs(*cost.USD-want) > 1e-9 {
		t.Fatalf("cost = %#v, want USD %g", cost, want)
	}
}

func settledModelCostFixture(t *testing.T, session, worker, lead string) *modelTaskCostFixture {
	t.Helper()
	f := newModelTaskCostFixture(t)
	f.task("t-cost", session, worker, lead, 5, 10, 12)
	f.conversation(session, worker, "native-worker-private")
	f.conversation(session, lead, "native-lead-private")
	return f
}

func TestModelTaskCostUsesFullReworkSpanAndPreservesPrivacy(t *testing.T) {
	f := newModelTaskCostFixture(t)
	f.event("rework-assign", "alpha", "alpha-lead", "status", 10, map[string]any{"event": "assigned", "task": "t-rework"}, "alpha-1")
	f.event("rework-first", "alpha", "alpha-1", "handoff", 20, modelHistoryDelivery("t-rework", strings.Repeat("a", 40), "S"), "alpha-lead")
	f.event("rework-review", "alpha", "alpha-lead", "review_response", 25, modelHistoryReview("t-rework", "fix", 1, false), "alpha-1")
	f.event("rework-resume", "alpha", "alpha-1", "status", 30, map[string]any{"event": "assigned", "task": "t-rework"}, "alpha-lead")
	final := modelHistoryDelivery("t-rework", strings.Repeat("b", 40), "M")
	final["fix-of"] = "t-rework"
	f.event("rework-final", "alpha", "alpha-1", "handoff", 40, final, "alpha-lead")
	f.event("rework-pass", "alpha", "alpha-lead", "review_response", 45, modelHistoryReview("t-rework", "pass", 2, false), "alpha-1")
	f.conversation("alpha", "alpha-1", "native-worker-private")
	f.conversation("alpha", "alpha-lead", "native-lead-private")
	f.row("native-worker-private", 10, modelTaskCostPrice(1))
	f.row("native-worker-private", 20, modelTaskCostPrice(2))
	f.row("native-worker-private", 39, modelTaskCostPrice(3))
	f.row("native-worker-private", 40, modelTaskCostPrice(100))
	f.row("native-lead-private", 15, modelTaskCostPrice(0.5))
	f.row("native-lead-private", 44, modelTaskCostPrice(100))
	history, state := f.history(t, false)
	if len(history.Tasks) != 1 {
		t.Fatalf("tasks = %d, want one", len(history.Tasks))
	}
	cost := history.Tasks[0].Cost
	requireModelTaskCostUSD(t, cost, 6.5)
	if cost.Status != taskcost.StatusOK || cost.AcceptedRows != 4 || cost.PricedRows != 4 {
		t.Fatalf("rework cost coverage = %#v", cost)
	}
	if len(history.Report.Models) != 1 {
		t.Fatalf("aggregate rows = %d, want one", len(history.Report.Models))
	}
	aggregate := history.Report.Models[0].CostPerAccepted
	requireModelTaskCostUSD(t, aggregate, 6.5)
	if aggregate.Status != taskcost.StatusOK || aggregate.AcceptedTasks != 1 || aggregate.CoveredTasks != 1 || aggregate.AcceptedRows != 4 || aggregate.PricedRows != 4 {
		t.Fatalf("aggregate cost = %#v", aggregate)
	}

	var text strings.Builder
	if err := WriteModelsText(&text, Model{Models: &history.Report}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "$6.50") || !strings.Contains(text.String(), "1 of 1 accepted tasks with cost") {
		t.Fatalf("cost text = %s", text.String())
	}
	before, err := json.Marshal(f.state)
	if err != nil {
		t.Fatal(err)
	}
	snapshotJSON, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(snapshotJSON) {
		t.Fatal("attaching exact cost rows changed snapshot JSON")
	}
	historyJSON, err := json.Marshal(history)
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"history": string(historyJSON), "text": text.String()} {
		if strings.Contains(data, "native-worker-private") || strings.Contains(data, "native-lead-private") {
			t.Fatalf("native conversation leaked into %s: %s", name, data)
		}
	}
}

func TestModelTaskCostUsesOnlySettledTasks(t *testing.T) {
	f := settledModelCostFixture(t, "alpha", "alpha-1", "alpha-lead")
	f.event("pending-assign", "alpha", "alpha-lead", "status", 20, map[string]any{"event": "assigned", "task": "t-pending"}, "alpha-1")
	f.event("pending-delivery", "alpha", "alpha-1", "handoff", 25, modelHistoryDelivery("t-pending", strings.Repeat("b", 40), "S"), "alpha-lead")
	f.event("fix-assign", "alpha", "alpha-lead", "status", 30, map[string]any{"event": "assigned", "task": "t-fix"}, "alpha-1")
	f.event("fix-delivery", "alpha", "alpha-1", "handoff", 35, modelHistoryDelivery("t-fix", strings.Repeat("c", 40), "S"), "alpha-lead")
	f.event("fix-review", "alpha", "alpha-lead", "review_response", 36, modelHistoryReview("t-fix", "fix", 1, false), "alpha-1")
	f.row("native-worker-private", 6, modelTaskCostPrice(2))
	f.row("native-lead-private", 6, modelTaskCostPrice(1))
	f.row("native-worker-private", 21, modelTaskCostPrice(100))
	f.row("native-worker-private", 31, modelTaskCostPrice(100))
	history, _ := f.history(t, false)
	tasks := modelHistoryTasksByID(history.Tasks)
	requireModelTaskCostUSD(t, tasks["t-cost"].Cost, 3)
	for _, id := range []string{"t-pending", "t-fix"} {
		if tasks[id].Cost.USD != nil || tasks[id].Cost.Status != taskcost.StatusUnavailable || tasks[id].Cost.AcceptedRows != 0 {
			t.Fatalf("unsettled task %s gained cost: %#v", id, tasks[id].Cost)
		}
	}
	if len(history.Report.Models) != 1 {
		t.Fatalf("aggregate rows = %d, want one", len(history.Report.Models))
	}
	row := history.Report.Models[0]
	requireModelTaskCostUSD(t, row.CostPerAccepted, 3)
	if row.Tasks.Delivered != 3 || row.Tasks.AwaitingReview != 2 || row.CostPerAccepted.AcceptedTasks != 1 {
		t.Fatalf("settled denominator = %#v, cost = %#v", row.Tasks, row.CostPerAccepted)
	}
}

func TestModelTaskCostReportsPartialCoverage(t *testing.T) {
	t.Run("unpriced responses", func(t *testing.T) {
		f := settledModelCostFixture(t, "alpha", "alpha-1", "alpha-lead")
		f.row("native-worker-private", 6, modelTaskCostPrice(2))
		f.row("native-worker-private", 7, nil)
		f.row("native-lead-private", 6, modelTaskCostPrice(1))
		history, _ := f.history(t, false)
		cost := history.Tasks[0].Cost
		requireModelTaskCostUSD(t, cost, 3)
		if cost.Status != taskcost.StatusPartial || cost.Reason != taskcost.ReasonUnpricedRows || cost.AcceptedRows != 3 || cost.PricedRows != 2 {
			t.Fatalf("unpriced task cost = %#v", cost)
		}
	})
	t.Run("missing task keeps accepted denominator", func(t *testing.T) {
		f := settledModelCostFixture(t, "alpha", "alpha-1", "alpha-lead")
		f.task("t-second", "alpha", "alpha-1", "alpha-lead", 20, 25, 27)
		f.row("native-worker-private", 6, modelTaskCostPrice(2))
		f.row("native-lead-private", 6, modelTaskCostPrice(1))
		history, _ := f.history(t, false)
		cost := history.Report.Models[0].CostPerAccepted
		requireModelTaskCostUSD(t, cost, 1.5)
		if cost.Status != taskcost.StatusPartial || cost.AcceptedTasks != 2 || cost.CoveredTasks != 1 {
			t.Fatalf("partial aggregate = %#v", cost)
		}
	})
	t.Run("partial native history", func(t *testing.T) {
		f := settledModelCostFixture(t, "alpha", "alpha-1", "alpha-lead")
		f.row("native-worker-private", 6, modelTaskCostPrice(2))
		f.row("native-lead-private", 6, modelTaskCostPrice(1))
		history, _ := f.history(t, true)
		cost := history.Tasks[0].Cost
		requireModelTaskCostUSD(t, cost, 3)
		if cost.Status != taskcost.StatusPartial || cost.Reason != modelCostReasonHistoryPartial {
			t.Fatalf("partial-history cost = %#v", cost)
		}
	})
}

func TestModelTaskCostRefusesWorkerOverlap(t *testing.T) {
	f := settledModelCostFixture(t, "alpha", "alpha-1", "alpha-lead")
	f.event("overlap-assign", "alpha", "alpha-lead", "status", 7, map[string]any{"event": "assigned", "task": "t-overlap"}, "alpha-1")
	f.event("overlap-delivery", "alpha", "alpha-1", "handoff", 9, modelHistoryDelivery("t-overlap", strings.Repeat("b", 40), "S"), "alpha-lead")
	f.row("native-worker-private", 6, modelTaskCostPrice(2))
	f.row("native-lead-private", 6, modelTaskCostPrice(1))
	history, _ := f.history(t, false)
	cost := modelHistoryTasksByID(history.Tasks)["t-cost"].Cost
	if cost.USD != nil || cost.Status != taskcost.StatusUnavailable || cost.Reason != taskcost.ReasonNotExclusive {
		t.Fatalf("overlapping worker cost = %#v", cost)
	}
}

func TestModelTaskCostKeepsWorkerOnlyWhenLeadOverlaps(t *testing.T) {
	f := settledModelCostFixture(t, "alpha", "alpha-1", "alpha-lead")
	f.event("lead-overlap-assign", "alpha", "alpha-lead", "status", 7, map[string]any{"event": "assigned", "task": "t-lead-overlap"}, "beta-1")
	f.event("lead-overlap-delivery", "alpha", "beta-1", "handoff", 9, modelHistoryDelivery("t-lead-overlap", strings.Repeat("b", 40), "S"), "alpha-lead")
	f.row("native-worker-private", 6, modelTaskCostPrice(2))
	f.row("native-lead-private", 6, modelTaskCostPrice(1))
	history, _ := f.history(t, false)
	cost := modelHistoryTasksByID(history.Tasks)["t-cost"].Cost
	requireModelTaskCostUSD(t, cost, 2)
	if cost.Status != taskcost.StatusPartial || cost.Reason != taskcost.ReasonWorkerOnly || cost.AcceptedRows != 1 || cost.PricedRows != 1 {
		t.Fatalf("nonexclusive lead cost = %#v", cost)
	}
}

func TestModelTaskCostRejectsAmbiguousSessions(t *testing.T) {
	f := settledModelCostFixture(t, "alpha", "alpha-1", "alpha-lead")
	f.event("other-session-copy", "other", "alpha-1", "status", 6, map[string]any{"event": "assigned", "task": "t-cost"})
	f.row("native-worker-private", 6, modelTaskCostPrice(2))
	history, _ := f.history(t, false)
	cost := history.Tasks[0].Cost
	if cost.USD != nil || cost.Status != taskcost.StatusUnavailable || cost.Reason != taskcost.ReasonNotExclusive {
		t.Fatalf("ambiguous session cost = %#v", cost)
	}
}

func TestModelTaskCostSupportsBaseSession(t *testing.T) {
	f := settledModelCostFixture(t, "", "base-worker", "base-lead")
	f.row("native-worker-private", 6, modelTaskCostPrice(2))
	f.row("native-lead-private", 6, modelTaskCostPrice(1))
	history, _ := f.history(t, false)
	cost := history.Tasks[0].Cost
	requireModelTaskCostUSD(t, cost, 3)
	if cost.Status != taskcost.StatusOK {
		t.Fatalf("base-session cost = %#v", cost)
	}
}

func TestModelTaskCostDoesNotDoubleCountSelfLead(t *testing.T) {
	f := settledModelCostFixture(t, "alpha", "alpha-lead", "alpha-lead")
	f.row("native-lead-private", 6, modelTaskCostPrice(2))
	history, _ := f.history(t, false)
	cost := history.Tasks[0].Cost
	requireModelTaskCostUSD(t, cost, 2)
	if cost.Status != taskcost.StatusOK || cost.AcceptedRows != 1 || cost.PricedRows != 1 {
		t.Fatalf("self-led cost = %#v", cost)
	}
}
