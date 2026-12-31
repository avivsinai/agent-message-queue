package board

import (
	"encoding/json"
	"math"
	"path/filepath"
	"reflect"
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
	root := f.state.BaseRoot
	if session != "" {
		root = filepath.Join(root, session)
	}
	key := f.state.BaseRoot + "#" + id
	previous, duplicate := f.state.Messages[key]
	if duplicate && previous.Root != "" && previous.Root != root {
		delete(f.state.Messages, key)
	} else if duplicate {
		f.t.Fatalf("duplicate fixture key %q in root %q", key, root)
	}
	modelHistoryEvent(f.t, &f.state, f.at, id, session, from, kind, minute, context)
	message := f.state.Messages[key]
	message.Root = root
	message.Copies = []MessageCopy{{Root: root, Session: session}}
	message.To = append([]string(nil), to...)
	if duplicate {
		delete(f.state.Messages, key)
		f.state.Messages[previous.Root+"#"+id] = previous
		f.state.Messages[root+"#"+id] = message
	} else {
		f.state.Messages[key] = message
	}
}

func (f *modelTaskCostFixture) task(id, session, worker, lead string, start, delivered, reviewed int) {
	f.event(id+"-assign", session, lead, "status", start, map[string]any{"event": "assigned", "task": id}, worker)
	f.event(id+"-delivery", session, worker, "handoff", delivered, modelHistoryDelivery(id, strings.Repeat("a", 40), "S"), lead)
	f.event(id+"-review", session, lead, "review_response", reviewed, modelHistoryReview(id, "pass", 1, false), worker)
}

func (f *modelTaskCostFixture) conversation(session, handle, native string) {
	f.state.Input.Results[0].Result.AMQ.Conversations = append(f.state.Input.Results[0].Result.AMQ.Conversations,
		Conversation{Session: session, Handle: handle, Provider: usage.Claude, ID: native, State: "ready"})
}

func (f *modelTaskCostFixture) row(native string, minute int, usd *float64) {
	ref := usage.SessionRef{Harness: usage.Claude, ID: native}
	f.rows[ref] = append(f.rows[ref], edge.HistoryLine{Session: native, At: f.at.Add(time.Duration(minute) * time.Minute), Counts: edge.HistoryCounts{Cost: usd}})
}

func (f *modelTaskCostFixture) history(t *testing.T, partial bool) (ModelHistory, Snapshot) {
	t.Helper()
	rows := make(map[usage.SessionRef][]edge.HistoryLine, len(f.rows))
	for ref, lines := range f.rows {
		if ref.Harness == "native-harness" {
			ref.Harness = usage.Claude
		}
		rows[ref] = lines
	}
	state := f.state.WithModelCostHistory(rows, partial)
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

func TestModelTaskCostLabelsMixedEstimatesAndBilled(t *testing.T) {
	f := settledModelCostFixture(t, "alpha", "alpha-1", "alpha-lead")
	two, one := 2.0, 1.0
	f.rows[usage.SessionRef{Harness: "native-harness", ID: "native-worker-private"}] = append(f.rows[usage.SessionRef{Harness: "native-harness", ID: "native-worker-private"}],
		edge.HistoryLine{Session: "native-worker-private", At: f.at.Add(6 * time.Minute), Counts: edge.HistoryCounts{Cost: &two, CostKind: "provider-billed"}})
	f.rows[usage.SessionRef{Harness: "native-harness", ID: "native-lead-private"}] = append(f.rows[usage.SessionRef{Harness: "native-harness", ID: "native-lead-private"}],
		edge.HistoryLine{Session: "native-lead-private", At: f.at.Add(7 * time.Minute), Counts: edge.HistoryCounts{Cost: &one, CostKind: "catalog estimate"}})
	history, _ := f.history(t, false)
	cost := history.Tasks[0].Cost
	requireModelTaskCostUSD(t, cost, 3)
	if cost.Status != taskcost.StatusOK || cost.CostKind != taskcost.CostKindMixed {
		t.Fatalf("mixed cost = %#v", cost)
	}
	if got := history.Report.Models[0].CostPerAccepted.CostKind; got != taskcost.CostKindMixed {
		t.Fatalf("aggregate cost kind = %q", got)
	}
	var text strings.Builder
	if err := WriteModelsText(&text, Model{Models: &history.Report}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), taskcost.CostKindMixed) {
		t.Fatalf("mixed cost text = %s", text.String())
	}
}

func TestModelTaskCostDistinguishesIdleAndUnmappedLead(t *testing.T) {
	withoutLead := func(f *modelTaskCostFixture, provider string) {
		conversations := f.state.Input.Results[0].Result.AMQ.Conversations
		f.state.Input.Results[0].Result.AMQ.Conversations = nil
		for _, conversation := range conversations {
			if conversation.Session != "alpha" || conversation.Handle != "alpha-lead" {
				f.state.Input.Results[0].Result.AMQ.Conversations = append(f.state.Input.Results[0].Result.AMQ.Conversations, conversation)
			}
		}
		if provider != "" {
			f.state.Input.Results[0].Result.AMQ.Conversations = append(f.state.Input.Results[0].Result.AMQ.Conversations,
				Conversation{Session: "alpha", Handle: "alpha-lead", Provider: provider, ID: "lead-native-private", State: "ready"})
		}
	}
	t.Run("mapped lead is idle", func(t *testing.T) {
		f := settledModelCostFixture(t, "alpha", "alpha-1", "alpha-lead")
		f.row("native-worker-private", 6, modelTaskCostPrice(2))
		history, _ := f.history(t, false)
		cost := history.Tasks[0].Cost
		requireModelTaskCostUSD(t, cost, 2)
		if cost.Status != taskcost.StatusOK || cost.Reason != "" {
			t.Fatalf("idle lead cost = %#v", cost)
		}
	})
	t.Run("unmapped lead history is unavailable", func(t *testing.T) {
		f := newModelTaskCostFixture(t)
		f.task("t-cost", "alpha", "alpha-1", "alpha-lead", 5, 10, 12)
		f.conversation("alpha", "alpha-1", "native-worker-private")
		withoutLead(f, "")
		f.row("native-worker-private", 6, modelTaskCostPrice(2))
		history, _ := f.history(t, false)
		cost := history.Tasks[0].Cost
		requireModelTaskCostUSD(t, cost, 2)
		if cost.Status != taskcost.StatusPartial || cost.Reason != modelCostReasonLeadHistoryUnmeasured {
			t.Fatalf("unmapped lead cost = %#v", cost)
		}
	})
	t.Run("unread lead harness is unavailable", func(t *testing.T) {
		f := newModelTaskCostFixture(t)
		f.task("t-cost", "alpha", "alpha-1", "alpha-lead", 5, 10, 12)
		f.conversation("alpha", "alpha-1", "native-worker-private")
		withoutLead(f, "cursor-agent")
		f.row("native-worker-private", 6, modelTaskCostPrice(2))
		history, _ := f.history(t, false)
		cost := history.Tasks[0].Cost
		requireModelTaskCostUSD(t, cost, 2)
		if cost.Status != taskcost.StatusPartial || cost.Reason != modelCostReasonLeadHistoryUnmeasured {
			t.Fatalf("unread lead harness cost = %#v", cost)
		}
	})
}

func TestModelTaskCostAggregateLabelsMixedCostKinds(t *testing.T) {
	f := newModelTaskCostFixture(t)
	f.task("task-billed", "alpha", "alpha-1", "alpha-lead", 5, 10, 12)
	f.task("task-estimated", "alpha", "alpha-1", "alpha-lead", 20, 30, 32)
	f.conversation("alpha", "alpha-1", "native-worker-private")
	f.conversation("alpha", "alpha-lead", "native-lead-private")
	two, three := 2.0, 3.0
	ref := usage.SessionRef{Harness: "native-harness", ID: "native-worker-private"}
	f.rows[ref] = append(f.rows[ref],
		edge.HistoryLine{Session: ref.ID, At: f.at.Add(6 * time.Minute), Counts: edge.HistoryCounts{Cost: &two, CostKind: "provider-billed"}},
		edge.HistoryLine{Session: ref.ID, At: f.at.Add(25 * time.Minute), Counts: edge.HistoryCounts{Cost: &three, CostKind: "catalog estimate"}})
	history, _ := f.history(t, false)
	aggregate := history.Report.Models[0].CostPerAccepted
	requireModelTaskCostUSD(t, aggregate, 2.5)
	if aggregate.Status != taskcost.StatusOK || aggregate.CostKind != taskcost.CostKindMixed || aggregate.AcceptedTasks != 2 {
		t.Fatalf("mixed aggregate = %#v", aggregate)
	}
}

func TestModelTaskCostSortsNativeRowsBeforeRangeLookup(t *testing.T) {
	f := settledModelCostFixture(t, "alpha", "alpha-1", "alpha-lead")
	f.row("native-worker-private", 8, modelTaskCostPrice(1))
	f.row("native-worker-private", 11, modelTaskCostPrice(100))
	f.row("native-worker-private", 6, modelTaskCostPrice(2))
	f.row("native-lead-private", 7, modelTaskCostPrice(1))
	history, _ := f.history(t, false)
	cost := history.Tasks[0].Cost
	requireModelTaskCostUSD(t, cost, 4)
	if cost.Status != taskcost.StatusOK || cost.AcceptedRows != 3 {
		t.Fatalf("unsorted native rows lost cost: %#v", cost)
	}
}

func TestModelTaskCostRefusesIncompleteConversationIdentity(t *testing.T) {
	f := newModelTaskCostFixture(t)
	f.task("t-cost", "alpha", "alpha-1", "alpha-lead", 5, 10, 12)
	f.conversation("alpha", "alpha-lead", "native-lead-private")
	f.state.Input.Results[0].Result.AMQ.Conversations = append(f.state.Input.Results[0].Result.AMQ.Conversations,
		Conversation{Session: "alpha", Handle: "alpha-1", ID: "native-worker-private", State: "ready"})
	ref := usage.SessionRef{ID: "native-worker-private"}
	two := 2.0
	f.rows[ref] = append(f.rows[ref], edge.HistoryLine{Session: ref.ID, At: f.at.Add(6 * time.Minute), Counts: edge.HistoryCounts{Cost: &two}})
	f.row("native-lead-private", 7, modelTaskCostPrice(1))
	history, _ := f.history(t, false)
	if cost := history.Tasks[0].Cost; cost.USD != nil || cost.Status != taskcost.StatusUnavailable {
		t.Fatalf("incomplete conversation identity produced cost: %#v", cost)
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

func TestModelTaskCostSumsWorkingIntervalsAndPreservesPrivacy(t *testing.T) {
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
	requireModelTaskCostUSD(t, cost, 4.5)
	if cost.Status != taskcost.StatusOK || cost.Reason != "" || cost.AcceptedRows != 3 || cost.PricedRows != 3 {
		t.Fatalf("rework cost coverage = %#v", cost)
	}
	if len(history.Report.Models) != 1 {
		t.Fatalf("aggregate rows = %d, want one", len(history.Report.Models))
	}
	aggregate := history.Report.Models[0].CostPerAccepted
	requireModelTaskCostUSD(t, aggregate, 4.5)
	if aggregate.Status != taskcost.StatusOK || aggregate.AcceptedTasks != 1 || aggregate.CoveredTasks != 1 || aggregate.AcceptedRows != 3 || aggregate.PricedRows != 3 {
		t.Fatalf("aggregate cost = %#v", aggregate)
	}

	var text strings.Builder
	if err := WriteModelsText(&text, Model{Models: &history.Report}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "$4.50") || !strings.Contains(text.String(), "1 of 1 accepted tasks with cost") {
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

func TestModelTaskCostExcludesLeadReviewFromNextTask(t *testing.T) {
	f := newModelTaskCostFixture(t)
	f.task("t-x", "alpha", "alpha-1", "alpha-lead", 5, 10, 14)
	f.task("t-y", "alpha", "alpha-2", "alpha-lead", 11, 20, 22)
	f.conversation("alpha", "alpha-1", "native-w1")
	f.conversation("alpha", "alpha-2", "native-w2")
	f.conversation("alpha", "alpha-lead", "native-lead")
	f.row("native-w1", 6, modelTaskCostPrice(1))
	f.row("native-w2", 12, modelTaskCostPrice(2))
	f.row("native-lead", 13, modelTaskCostPrice(100))
	history, _ := f.history(t, false)
	tasks := modelHistoryTasksByID(history.Tasks)
	requireModelTaskCostUSD(t, tasks["t-x"].Cost, 1)
	y := tasks["t-y"].Cost
	requireModelTaskCostUSD(t, y, 2)
	if y.AcceptedRows != 1 {
		t.Fatalf("lead review leaked into the next task: %#v", y)
	}
}

func TestModelTaskCostOpenReviewWindow(t *testing.T) {
	f := newModelTaskCostFixture(t)
	f.event("x-assign", "alpha", "alpha-lead", "status", 5, map[string]any{"event": "assigned", "task": "t-x"}, "alpha-1")
	f.event("x-done", "alpha", "alpha-1", "handoff", 10, modelHistoryDelivery("t-x", strings.Repeat("a", 40), "S"), "alpha-lead")
	f.task("t-y", "alpha", "alpha-2", "alpha-lead", 11, 20, 22)
	f.conversation("alpha", "alpha-1", "native-w1")
	f.conversation("alpha", "alpha-2", "native-w2")
	f.conversation("alpha", "alpha-lead", "native-lead")
	f.row("native-w2", 12, modelTaskCostPrice(2))
	f.row("native-lead", 13, modelTaskCostPrice(100))
	history, _ := f.history(t, false)
	y := modelHistoryTasksByID(history.Tasks)["t-y"].Cost
	requireModelTaskCostUSD(t, y, 2)
	if y.AcceptedRows != 1 || y.Reason != taskcost.ReasonWorkerOnly {
		t.Fatalf("open review was not kept on its own task: %#v", y)
	}
}

func TestModelTaskCostReviewStartsAtFirstDelivery(t *testing.T) {
	f := newModelTaskCostFixture(t)
	f.event("x-assign", "alpha", "alpha-lead", "status", 5, map[string]any{"event": "assigned", "task": "t-x"}, "alpha-1")
	f.event("x-done-1", "alpha", "alpha-1", "handoff", 10, modelHistoryDelivery("t-x", strings.Repeat("a", 40), "S"), "alpha-lead")
	f.event("x-reopen", "alpha", "alpha-lead", "todo", 16, map[string]any{"task_ref": "t-x"}, "alpha-1")
	f.event("x-done-2", "alpha", "alpha-1", "handoff", 17, modelHistoryDelivery("t-x", strings.Repeat("b", 40), "S"), "alpha-lead")
	f.task("t-y", "alpha", "alpha-2", "alpha-lead", 11, 14, 16)
	f.conversation("alpha", "alpha-1", "native-w1")
	f.conversation("alpha", "alpha-2", "native-w2")
	f.conversation("alpha", "alpha-lead", "native-lead")
	f.row("native-w2", 12, modelTaskCostPrice(2))
	f.row("native-lead", 13, modelTaskCostPrice(100))
	history, _ := f.history(t, false)
	y := modelHistoryTasksByID(history.Tasks)["t-y"].Cost
	requireModelTaskCostUSD(t, y, 2)
	if y.AcceptedRows != 1 || y.Reason != taskcost.ReasonWorkerOnly {
		t.Fatalf("later delivery changed the next task's review coverage: %#v", y)
	}
}

func TestModelTaskCostDoesNotChargeThirdReviewer(t *testing.T) {
	f := settledModelCostFixture(t, "alpha", "alpha-1", "alpha-lead")
	f.event("third-review", "alpha", "alpha-2", "review_response", 11, modelHistoryReview("t-cost", "pass", 1, false), "alpha-1")
	f.event("owner-decision", "alpha", "user", "decision", 30, map[string]any{
		"event": "review_disposition", "version": 1, "task": "t-cost", "reviewed_event": "third-review",
		"dispositions": []any{map[string]any{"index": 0, "disposition": "agree"}}}, "alpha-lead")
	f.conversation("alpha", "alpha-2", "native-reviewer-private")
	f.conversation("alpha", "user", "native-owner-private")
	f.row("native-worker-private", 6, modelTaskCostPrice(2))
	f.row("native-lead-private", 6, modelTaskCostPrice(1))
	f.row("native-reviewer-private", 7, modelTaskCostPrice(30))
	f.row("native-owner-private", 7, modelTaskCostPrice(40))
	history, _ := f.history(t, false)
	cost := modelHistoryTasksByID(history.Tasks)["t-cost"].Cost
	requireModelTaskCostUSD(t, cost, 3)
	if cost.AcceptedRows != 2 {
		t.Fatalf("third reviewer or owner contributed rows: %#v", cost)
	}
}

func TestModelTaskCostReviewDoesNotOverlapReviewerOwnTask(t *testing.T) {
	build := func(withReview bool) ModelCost {
		f := settledModelCostFixture(t, "alpha", "alpha-1", "alpha-lead")
		f.task("t-peer", "alpha", "alpha-2", "beta-lead", 6, 9, 11)
		f.conversation("alpha", "alpha-2", "native-peer-private")
		f.row("native-peer-private", 7, modelTaskCostPrice(5))
		if withReview {
			f.event("second-review", "alpha", "alpha-2", "review_response", 80, modelHistoryReview("t-cost", "pass", 1, false), "alpha-1")
		}
		history, _ := f.history(t, false)
		return modelHistoryTasksByID(history.Tasks)["t-peer"].Cost
	}
	before, after := build(false), build(true)
	requireModelTaskCostUSD(t, before, 5)
	requireModelTaskCostUSD(t, after, 5)
	if before.Status != after.Status || before.Reason != after.Reason {
		t.Fatalf("review changed the reviewer's own task: before=%#v after=%#v", before, after)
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
		if aggregate := history.Report.Models[0].CostPerAccepted; aggregate.Status != taskcost.StatusPartial {
			t.Fatalf("partial task produced an OK aggregate: %#v", aggregate)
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
	if cost.USD != nil || cost.Status != taskcost.StatusUnavailable || cost.Reason != taskcost.ReasonNotExclusive || cost.AcceptedRows != 0 || cost.PricedRows != 0 {
		t.Fatalf("overlapping worker cost = %#v", cost)
	}
	if aggregate := history.Report.Models[0].CostPerAccepted; aggregate.AcceptedRows != 0 || aggregate.PricedRows != 0 {
		t.Fatalf("nonexclusive rows entered aggregate coverage: %#v", aggregate)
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
	key := f.state.BaseRoot + "#other-session-copy"
	message := f.state.Messages[key]
	message.Root = filepath.Join(f.state.BaseRoot, "alpha")
	message.Copies = []MessageCopy{{Root: message.Root, Session: "other"}}
	f.state.Messages[key] = message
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
	if cost.Status != taskcost.StatusOK || cost.Reason != "" {
		t.Fatalf("base-session cost = %#v", cost)
	}
}

func TestModelTaskCostDoesNotDoubleCountSelfLead(t *testing.T) {
	f := settledModelCostFixture(t, "alpha", "alpha-lead", "alpha-lead")
	f.row("native-lead-private", 6, modelTaskCostPrice(2))
	history, _ := f.history(t, false)
	cost := history.Tasks[0].Cost
	requireModelTaskCostUSD(t, cost, 2)
	if cost.Status != taskcost.StatusOK || cost.Reason != "" || cost.AcceptedRows != 1 || cost.PricedRows != 1 {
		t.Fatalf("self-led cost = %#v", cost)
	}
}

func TestModelTaskCostUsesDispatchAndFixProtocol(t *testing.T) {
	t.Run("dispatch task ref opens the first interval", func(t *testing.T) {
		f := newModelTaskCostFixture(t)
		f.event("dispatch-open", "alpha", "alpha-lead", "todo", 5, map[string]any{"task_ref": "t-doc"}, "alpha-1")
		f.event("dispatch-delivery", "alpha", "alpha-1", "status", 10, modelHistoryDelivery("t-doc", strings.Repeat("a", 40), "S"), "alpha-lead")
		f.event("dispatch-review", "alpha", "alpha-lead", "review_response", 12, modelHistoryReview("t-doc", "pass", 1, false), "alpha-1")
		f.conversation("alpha", "alpha-1", "native-worker-private")
		f.conversation("alpha", "alpha-lead", "native-lead-private")
		f.row("native-worker-private", 6, modelTaskCostPrice(2))
		f.row("native-lead-private", 6, modelTaskCostPrice(1))
		history, _ := f.history(t, false)
		cost := modelHistoryTasksByID(history.Tasks)["t-doc"].Cost
		requireModelTaskCostUSD(t, cost, 3)
		if cost.Status != taskcost.StatusOK || cost.Reason != "" {
			t.Fatalf("documented dispatch cost = %#v", cost)
		}
	})
	t.Run("fix verdict opens rework without a synthetic assignment", func(t *testing.T) {
		f := newModelTaskCostFixture(t)
		f.event("fix-open", "alpha", "alpha-lead", "todo", 5, map[string]any{"task_ref": "t-fix"}, "alpha-1")
		f.event("fix-first", "alpha", "alpha-1", "handoff", 10, modelHistoryDelivery("t-fix", strings.Repeat("a", 40), "S"), "alpha-lead")
		f.event("fix-verdict", "alpha", "alpha-lead", "review_response", 12, modelHistoryReview("t-fix", "fix", 1, false), "alpha-1")
		f.event("fix-final", "alpha", "alpha-1", "handoff", 20, modelHistoryDelivery("t-fix", strings.Repeat("b", 40), "S"), "alpha-lead")
		f.event("fix-pass", "alpha", "alpha-lead", "review_response", 22, modelHistoryReview("t-fix", "pass", 2, false), "alpha-1")
		f.conversation("alpha", "alpha-1", "native-worker-private")
		f.conversation("alpha", "alpha-lead", "native-lead-private")
		f.row("native-worker-private", 6, modelTaskCostPrice(2))
		f.row("native-worker-private", 15, modelTaskCostPrice(1))
		f.row("native-lead-private", 6, modelTaskCostPrice(0.5))
		f.row("native-lead-private", 15, modelTaskCostPrice(0.25))
		history, _ := f.history(t, false)
		cost := modelHistoryTasksByID(history.Tasks)["t-fix"].Cost
		requireModelTaskCostUSD(t, cost, 3.75)
		if cost.Status != taskcost.StatusOK || cost.Reason != "" || cost.AcceptedRows != 4 {
			t.Fatalf("fix-round cost = %#v", cost)
		}
	})
}

func TestModelTaskCostAllowsOtherWorkDuringReviewWait(t *testing.T) {
	f := newModelTaskCostFixture(t)
	f.event("wait-open", "alpha", "alpha-lead", "todo", 10, map[string]any{"task_ref": "t-wait"}, "alpha-1")
	f.event("wait-first", "alpha", "alpha-1", "handoff", 20, modelHistoryDelivery("t-wait", strings.Repeat("a", 40), "S"), "alpha-lead")
	f.event("wait-fix", "alpha", "alpha-lead", "review_response", 25, modelHistoryReview("t-wait", "fix", 1, false), "alpha-1")
	f.event("wait-final", "alpha", "alpha-1", "handoff", 40, modelHistoryDelivery("t-wait", strings.Repeat("b", 40), "S"), "alpha-lead")
	f.event("wait-pass", "alpha", "alpha-lead", "review_response", 45, modelHistoryReview("t-wait", "pass", 2, false), "alpha-1")
	f.task("t-during-review", "alpha", "alpha-1", "beta-lead", 21, 24, 26)
	f.conversation("alpha", "alpha-1", "native-worker-private")
	f.conversation("alpha", "alpha-lead", "native-lead-private")
	f.row("native-worker-private", 15, modelTaskCostPrice(1))
	f.row("native-worker-private", 22, modelTaskCostPrice(100))
	f.row("native-worker-private", 35, modelTaskCostPrice(2))
	f.row("native-lead-private", 15, modelTaskCostPrice(0.5))
	f.row("native-lead-private", 35, modelTaskCostPrice(0.5))
	history, _ := f.history(t, false)
	cost := modelHistoryTasksByID(history.Tasks)["t-wait"].Cost
	requireModelTaskCostUSD(t, cost, 4)
	if cost.Status != taskcost.StatusOK || cost.Reason != "" || cost.AcceptedRows != 4 {
		t.Fatalf("review-gap cost = %#v", cost)
	}
}

func TestModelTaskCostIgnoresOwnerDisposition(t *testing.T) {
	build := func(withDisposition bool) (ModelCost, ModelCost) {
		f := settledModelCostFixture(t, "alpha", "alpha-1", "alpha-lead")
		f.task("t-next", "alpha", "alpha-1", "alpha-lead", 40, 45, 47)
		f.row("native-worker-private", 6, modelTaskCostPrice(2))
		f.row("native-lead-private", 6, modelTaskCostPrice(1))
		f.row("native-worker-private", 41, modelTaskCostPrice(4))
		if withDisposition {
			f.event("owner-disposition", "alpha", "user", "decision", 30, map[string]any{"event": "review_disposition", "task": "t-cost"}, "alpha-lead")
		}
		history, _ := f.history(t, false)
		tasks := modelHistoryTasksByID(history.Tasks)
		return tasks["t-cost"].Cost, tasks["t-next"].Cost
	}
	costBefore, nextBefore := build(false)
	costAfter, nextAfter := build(true)
	if costBefore.Status != costAfter.Status || costBefore.Reason != costAfter.Reason || nextBefore.Status != nextAfter.Status || nextBefore.Reason != nextAfter.Reason {
		t.Fatalf("owner disposition changed costs: before=%#v/%#v after=%#v/%#v", costBefore, nextBefore, costAfter, nextAfter)
	}
	requireModelTaskCostUSD(t, costAfter, 3)
	requireModelTaskCostUSD(t, nextAfter, 4)
}

func TestModelTaskCostAuditAddsNoParticipants(t *testing.T) {
	build := func(withAudit bool) ModelCost {
		f := settledModelCostFixture(t, "alpha", "alpha-1", "alpha-lead")
		f.task("t-peer", "alpha", "alpha-2", "beta-lead", 6, 9, 11)
		f.conversation("alpha", "alpha-2", "native-peer-private")
		f.row("native-peer-private", 7, modelTaskCostPrice(5))
		if withAudit {
			f.event("late-audit", "alpha", "alpha-2", "status", 80, map[string]any{"event": "audited", "task": "t-cost", "sha": strings.Repeat("a", 40)})
			taskKey := modelCostTaskKey{root: filepath.Join(f.state.BaseRoot, "alpha"), id: "t-cost"}
			auditor := modelCostSeatKey{root: taskKey.root, seat: usage.RosterKey{Session: "alpha", Handle: "alpha-2"}}
			if newModelCostEventIndex(f.state.Messages).participants[taskKey][auditor] {
				t.Fatal("audit added the auditor as a task participant")
			}
		}
		history, _ := f.history(t, false)
		return modelHistoryTasksByID(history.Tasks)["t-peer"].Cost
	}
	before, after := build(false), build(true)
	if before.Status != after.Status || before.Reason != after.Reason {
		t.Fatalf("audit changed the auditor's own task: before=%#v after=%#v", before, after)
	}
	requireModelTaskCostUSD(t, after, 5)
}

func TestModelTaskCostMarksTakeoverUnmeasured(t *testing.T) {
	f := newModelTaskCostFixture(t)
	f.event("takeover-open", "alpha", "alpha-lead", "todo", 5, map[string]any{"task_ref": "t-takeover"}, "alpha-1")
	f.event("takeover-delivery", "alpha", "alpha-1", "handoff", 10, modelHistoryDelivery("t-takeover", strings.Repeat("a", 40), "S"), "alpha-lead")
	f.event("takeover-review", "alpha", "alpha-lead", "review_response", 12, modelHistoryReview("t-takeover", "takeover", 1, false), "alpha-1")
	f.conversation("alpha", "alpha-1", "native-worker-private")
	f.conversation("alpha", "alpha-lead", "native-lead-private")
	f.row("native-worker-private", 6, modelTaskCostPrice(2))
	f.row("native-lead-private", 6, modelTaskCostPrice(1))
	f.row("native-lead-private", 20, modelTaskCostPrice(50))
	history, _ := f.history(t, false)
	cost := modelHistoryTasksByID(history.Tasks)["t-takeover"].Cost
	requireModelTaskCostUSD(t, cost, 3)
	if cost.Status != taskcost.StatusPartial || cost.Reason != "takeover_unmeasured" || cost.AcceptedRows != 2 {
		t.Fatalf("takeover cost = %#v", cost)
	}
}

func TestModelTaskCostOverlapInvalidatesOnlyItsInterval(t *testing.T) {
	f := newModelTaskCostFixture(t)
	f.event("round-open", "alpha", "alpha-lead", "todo", 10, map[string]any{"task_ref": "t-rounds"}, "alpha-1")
	f.event("round-first", "alpha", "alpha-1", "handoff", 20, modelHistoryDelivery("t-rounds", strings.Repeat("a", 40), "S"), "alpha-lead")
	f.event("round-fix", "alpha", "alpha-lead", "review_response", 25, modelHistoryReview("t-rounds", "fix", 1, false), "alpha-1")
	f.event("round-final", "alpha", "alpha-1", "handoff", 40, modelHistoryDelivery("t-rounds", strings.Repeat("b", 40), "S"), "alpha-lead")
	f.event("round-pass", "alpha", "alpha-lead", "review_response", 45, modelHistoryReview("t-rounds", "pass", 2, false), "alpha-1")
	f.task("t-round-overlap", "alpha", "alpha-1", "beta-lead", 30, 35, 36)
	f.conversation("alpha", "alpha-1", "native-worker-private")
	f.conversation("alpha", "alpha-lead", "native-lead-private")
	f.row("native-worker-private", 15, modelTaskCostPrice(1))
	f.row("native-worker-private", 27, modelTaskCostPrice(2))
	f.row("native-worker-private", 31, modelTaskCostPrice(4))
	f.row("native-lead-private", 15, modelTaskCostPrice(0.5))
	f.row("native-lead-private", 27, modelTaskCostPrice(1))
	history, _ := f.history(t, false)
	cost := modelHistoryTasksByID(history.Tasks)["t-rounds"].Cost
	requireModelTaskCostUSD(t, cost, 1.5)
	if cost.Status != taskcost.StatusPartial || cost.Reason != taskcost.ReasonNotExclusive || cost.AcceptedRows != 2 || cost.PricedRows != 2 {
		t.Fatalf("partially overlapping task = %#v", cost)
	}
}

func TestModelTaskCostRejectsUnknownIntervalBounds(t *testing.T) {
	t.Run("start unknown", func(t *testing.T) {
		f := newModelTaskCostFixture(t)
		f.event("unknown-delivery", "alpha", "alpha-1", "handoff", 10, modelHistoryDelivery("t-start", strings.Repeat("a", 40), "S"), "alpha-lead")
		f.event("unknown-review", "alpha", "alpha-lead", "review_response", 12, modelHistoryReview("t-start", "pass", 1, false), "alpha-1")
		f.conversation("alpha", "alpha-1", "native-worker-private")
		f.conversation("alpha", "alpha-lead", "native-lead-private")
		f.row("native-worker-private", 6, modelTaskCostPrice(2))
		f.row("native-lead-private", 6, modelTaskCostPrice(1))
		history, _ := f.history(t, false)
		cost := modelHistoryTasksByID(history.Tasks)["t-start"].Cost
		if cost.USD != nil || cost.Status != taskcost.StatusUnavailable || cost.Reason != "start_unknown" || cost.AcceptedRows != 0 {
			t.Fatalf("missing-start cost = %#v", cost)
		}
	})
	t.Run("end unknown", func(t *testing.T) {
		f := settledModelCostFixture(t, "alpha", "alpha-1", "alpha-lead")
		f.event("unclosed-round", "alpha", "alpha-lead", "status", 50, map[string]any{"event": "assigned", "task": "t-cost"}, "alpha-1")
		f.row("native-worker-private", 6, modelTaskCostPrice(2))
		f.row("native-lead-private", 6, modelTaskCostPrice(1))
		f.row("native-worker-private", 60, modelTaskCostPrice(100))
		history, _ := f.history(t, false)
		cost := modelHistoryTasksByID(history.Tasks)["t-cost"].Cost
		requireModelTaskCostUSD(t, cost, 3)
		if cost.Status != taskcost.StatusPartial || cost.Reason != "end_unknown" || cost.AcceptedRows != 2 {
			t.Fatalf("unclosed-interval cost = %#v", cost)
		}
	})
}

func TestModelTaskCostRejectsDeliveryFromAnotherWorker(t *testing.T) {
	f := newModelTaskCostFixture(t)
	f.event("mismatch-other-open", "alpha", "alpha-lead", "status", 4, map[string]any{"event": "assigned", "task": "t-cost"}, "alpha-2")
	f.event("mismatch-open", "alpha", "alpha-lead", "todo", 5, map[string]any{"task_ref": "t-cost"}, "alpha-1")
	f.event("mismatch-delivery", "alpha", "alpha-2", "handoff", 10, modelHistoryDelivery("t-cost", strings.Repeat("a", 40), "S"), "alpha-lead")
	f.event("mismatch-review", "alpha", "alpha-lead", "review_response", 12, modelHistoryReview("t-cost", "pass", 1, false), "alpha-2")
	f.conversation("alpha", "alpha-2", "native-worker-private")
	f.conversation("alpha", "alpha-lead", "native-lead-private")
	f.row("native-worker-private", 6, modelTaskCostPrice(2))
	f.row("native-lead-private", 6, modelTaskCostPrice(1))
	history, _ := f.history(t, false)
	cost := modelHistoryTasksByID(history.Tasks)["t-cost"].Cost
	if cost.USD != nil || cost.Status != taskcost.StatusUnavailable || cost.Reason != taskcost.ReasonNotExclusive || cost.AcceptedRows != 0 {
		t.Fatalf("delivery from another worker did not fail closed: %#v", cost)
	}
}

func TestModelTaskCostInvalidRecordFailsClosed(t *testing.T) {
	f := settledModelCostFixture(t, "alpha", "alpha-1", "alpha-lead")
	f.event("invalid-assignment", "alpha", "alpha-1", "status", 6, map[string]any{"event": "assigned", "task": 17}, "alpha-lead")
	f.task("t-after-invalid", "alpha", "alpha-2", "alpha-lead", 20, 25, 27)
	f.conversation("alpha", "alpha-2", "native-after-invalid-private")
	f.row("native-worker-private", 6, modelTaskCostPrice(2))
	f.row("native-lead-private", 6, modelTaskCostPrice(1))
	f.row("native-after-invalid-private", 21, modelTaskCostPrice(4))
	f.row("native-lead-private", 21, modelTaskCostPrice(1))
	history, _ := f.history(t, false)
	tasks := modelHistoryTasksByID(history.Tasks)
	cost := tasks["t-cost"].Cost
	if cost.USD != nil || cost.Status != taskcost.StatusUnavailable || cost.Reason != taskcost.ReasonNotExclusive || cost.AcceptedRows != 0 {
		t.Fatalf("invalid lifecycle record did not fail closed: %#v", cost)
	}
	later := tasks["t-after-invalid"].Cost
	requireModelTaskCostUSD(t, later, 5)
	if later.Status != taskcost.StatusOK || later.Reason != "" {
		t.Fatalf("invalid record poisoned a later task: %#v", later)
	}
}

func TestModelTaskCostRepeatedDeliveryKeepsKnownIntervals(t *testing.T) {
	f := settledModelCostFixture(t, "alpha", "alpha-1", "alpha-lead")
	f.event("t-cost-delivery-retry", "alpha", "alpha-1", "handoff", 11, modelHistoryDelivery("t-cost", strings.Repeat("a", 40), "S"), "alpha-lead")
	f.task("t-next", "alpha", "alpha-1", "alpha-lead", 20, 30, 32)
	f.row("native-worker-private", 6, modelTaskCostPrice(2))
	f.row("native-worker-private", 25, modelTaskCostPrice(5))
	history, _ := f.history(t, false)
	tasks := modelHistoryTasksByID(history.Tasks)
	repeated := tasks["t-cost"].Cost
	requireModelTaskCostUSD(t, repeated, 2)
	if repeated.Status != taskcost.StatusPartial || repeated.Reason != taskcost.ReasonNotExclusive {
		t.Fatalf("repeated delivery did not retain its known interval: %#v", repeated)
	}
	later := tasks["t-next"].Cost
	requireModelTaskCostUSD(t, later, 5)
	if later.Status != taskcost.StatusOK || later.Reason != "" {
		t.Fatalf("repeated delivery poisoned a later task: %#v", later)
	}
}

func TestModelTaskCostLandDeliveryIsParticipantEvidence(t *testing.T) {
	f := settledModelCostFixture(t, "alpha", "alpha-1", "alpha-lead")
	f.task("t-next", "alpha", "alpha-1", "alpha-lead", 30, 40, 42)
	merge := strings.Repeat("f", 40)
	f.event("land-delivered", "alpha", "alpha-owner", "status", 14, map[string]any{
		"event": "delivered", "task": "t-cost", "sha": merge, "size": "S", "pr": 7, "head": strings.Repeat("a", 40),
	}, "alpha-owner")
	f.event("land-reviewed", "alpha", "alpha-owner", "status", 15, map[string]any{
		"event": "reviewed", "task": "t-cost", "verdict": "pass", "round": 1, "reviewer": "alpha-lead", "sha": merge, "false_done": false, "findings": []any{},
	}, "alpha-owner")
	f.row("native-worker-private", 6, modelTaskCostPrice(2))
	f.row("native-lead-private", 7, modelTaskCostPrice(1))
	f.row("native-worker-private", 35, modelTaskCostPrice(5))
	f.row("native-lead-private", 36, modelTaskCostPrice(1))
	history, _ := f.history(t, false)
	for id, want := range map[string]float64{"t-cost": 3, "t-next": 6} {
		cost := modelHistoryTasksByID(history.Tasks)[id].Cost
		requireModelTaskCostUSD(t, cost, want)
		if cost.Status != taskcost.StatusOK || cost.Reason != "" {
			t.Fatalf("land record changed %s cost: %#v", id, cost)
		}
	}
}

// Regresses the third-party finish found in the review of #3191: a seat that is
// neither builder nor requester records the merge while the assignment is
// open, and its event counted as a second worker of the task.
func TestModelTaskCostThirdPartyFinishIsParticipantEvidence(t *testing.T) {
	f := newModelTaskCostFixture(t)
	f.conversation("alpha", "alpha-1", "native-worker-private")
	f.conversation("alpha", "alpha-lead", "native-lead-private")
	f.event("work-todo", "alpha", "alpha-lead", "todo", 5, map[string]any{"task_ref": "t-cost"}, "alpha-1")
	merge := strings.Repeat("f", 40)
	f.event("finish-delivered", "alpha", "alpha-owner", "status", 10, map[string]any{
		"event": "delivered", "task": "t-cost", "seat": "alpha-1", "sha": merge, "size": "S",
	}, "alpha-owner")
	f.event("finish-reviewed", "alpha", "alpha-owner", "status", 11, map[string]any{
		"event": "reviewed", "task": "t-cost", "verdict": "pass", "round": 1, "reviewer": "alpha-lead", "sha": merge, "false_done": false, "findings": []any{},
	}, "alpha-owner")
	f.event("work-settled", "alpha", "alpha-lead", "decision", 12, nil, "alpha-1")
	key := f.state.BaseRoot + "#work-settled"
	settled := f.state.Messages[key]
	settled.Refs, settled.Labels = []string{"work-todo"}, []string{"settled-through"}
	f.state.Messages[key] = settled
	f.row("native-worker-private", 6, modelTaskCostPrice(2))
	f.row("native-lead-private", 7, modelTaskCostPrice(1))
	history, _ := f.history(t, false)
	cost := modelHistoryTasksByID(history.Tasks)["t-cost"].Cost
	if cost.Status != taskcost.StatusOK || cost.Reason != "" {
		t.Fatalf("third-party finish changed the cost: %#v", cost)
	}
	requireModelTaskCostUSD(t, cost, 3)
}

func TestModelCostHistoryFilterUsesExactSettledWindows(t *testing.T) {
	at := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	root := "/root"
	pass := "pass"
	index := modelCostEventIndex{events: map[modelCostSeatKey][]taskcost.TaskEvent{}, participants: map[modelCostTaskKey]map[modelCostSeatKey]bool{}}
	mapping := usage.Mapping{}
	tasks := []ModelTask{}
	add := func(taskID, handle string, start, end int, settled bool) {
		seat := modelCostSeatKey{root: root, seat: usage.RosterKey{Session: "alpha", Handle: handle}}
		taskKey := modelCostTaskKey{root: root, id: taskID}
		index.participants[taskKey] = map[modelCostSeatKey]bool{seat: true}
		index.events[seat] = append(index.events[seat], taskcost.TaskEvent{ID: taskID, At: at.Add(time.Duration(start) * time.Minute)})
		if end >= 0 {
			index.events[seat] = append(index.events[seat], taskcost.TaskEvent{ID: taskID, At: at.Add(time.Duration(end) * time.Minute), Delivered: true})
		}
		delivered := at.Add(time.Duration(max(end, 0)) * time.Minute)
		task := ModelTask{Task: taskID, Seat: handle, DeliveredAt: &delivered, seatRoot: root}
		if settled {
			task.FinalVerdict = &pass
		}
		tasks = append(tasks, task)
		ref := usage.SessionRef{Harness: usage.Claude, ID: "native-" + handle}
		mapping[ref] = seat.seat
	}
	add("exclusive", "exclusive", 5, 10, true)
	add("overlap", "overlap", 30, 50, true)
	add("other-overlap", "overlap", 35, 40, true)
	add("unknown", "unknown", 60, -1, true)
	add("unsettled", "unsettled", 70, 80, false)
	filter := modelCostHistoryFilter(mapping, index, tasks, ModelsWindow{Since: at, Until: at.Add(90 * time.Minute)}, modelCostIntervalCache{})
	window := func(start, end int) usage.HistoryWindow {
		return usage.HistoryWindow{Since: at.Add(time.Duration(start) * time.Minute), Until: at.Add(time.Duration(end) * time.Minute)}
	}
	want := map[usage.SessionRef][]usage.HistoryWindow{
		{Harness: usage.Claude, ID: "native-exclusive"}: {window(5, 10)},
		{Harness: usage.Claude, ID: "native-overlap"}:   {},
		{Harness: usage.Claude, ID: "native-unknown"}:   {{}},
	}
	if !reflect.DeepEqual(filter.Windows, want) {
		t.Fatalf("filter windows = %#v, want %#v", filter.Windows, want)
	}
}

// Field defect: a watch asked its compact snapshot, which has no message rows,
// and published an answer without any conversation.
func TestModelCostHistoryFilterRefusesACompactSnapshot(t *testing.T) {
	compact := settledModelCostFixture(t, "alpha", "alpha-1", "alpha-lead").state
	compact.Messages, compact.watch = nil, newWatchIndex()
	if filter, err := ModelCostHistoryFilter(compact); err == nil {
		t.Fatalf("a snapshot without messages gave the filter %+v", filter)
	}
}

func TestModelCostHistoryFilterExcludesUnrelatedSessions(t *testing.T) {
	f := settledModelCostFixture(t, "alpha", "alpha-1", "alpha-lead")
	f.row("native-worker-private", 6, modelTaskCostPrice(2))
	f.row("native-lead-private", 7, modelTaskCostPrice(1))
	unrelated := usage.SessionRef{Harness: usage.Claude, ID: "native-unrelated-private"}
	rows := f.rows
	rows[unrelated] = []edge.HistoryLine{{Session: unrelated.ID, At: f.at.Add(6 * time.Minute), Model: "model", Counts: edge.HistoryCounts{Cost: modelTaskCostPrice(1000)}}}
	state := f.state.WithModelCostHistory(rows, false)
	filter, err := ModelCostHistoryFilter(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, found := filter.Windows[unrelated]; found {
		t.Fatal("unrelated native session entered the cost filter")
	}
	allowed := map[string]bool{"native-worker-private": true, "native-lead-private": true, "native-1": true, "native-lead": true}
	for ref := range filter.Windows {
		if !allowed[ref.ID] {
			t.Fatalf("cost filter retained unrelated session %#v", ref)
		}
	}
	history, err := state.ModelHistory(f.at, f.at.Add(30*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	requireModelTaskCostUSD(t, history.Tasks[0].Cost, 3)
}

func TestModelTaskCostInvalidLeadHistoryKeepsKnownCostPartial(t *testing.T) {
	f := settledModelCostFixture(t, "alpha", "alpha-1", "alpha-lead")
	f.event("late-duplicate", "alpha", "alpha-owner", "handoff", 14, modelHistoryDelivery("t-cost", strings.Repeat("f", 40), "S"), "alpha-lead")
	f.row("native-worker-private", 6, modelTaskCostPrice(2))
	f.row("native-lead-private", 7, modelTaskCostPrice(1))
	history, _ := f.history(t, false)
	cost := modelHistoryTasksByID(history.Tasks)["t-cost"].Cost
	requireModelTaskCostUSD(t, cost, 3)
	if cost.Status != taskcost.StatusPartial || cost.Reason != taskcost.ReasonNotExclusive {
		t.Fatalf("invalid lead history did not retain a partial cost: %#v", cost)
	}
}

func TestModelTaskCostOpenOverlapIsStableAtDelivery(t *testing.T) {
	for _, delivered := range []bool{false, true} {
		f := settledModelCostFixture(t, "alpha", "alpha-1", "alpha-lead")
		f.event("open-overlap-assignment", "alpha", "alpha-lead", "status", 1, map[string]any{"event": "assigned", "task": "task-open-overlap"}, "alpha-1")
		if delivered {
			f.event("open-overlap-delivery", "alpha", "alpha-1", "handoff", 20, modelHistoryDelivery("task-open-overlap", strings.Repeat("e", 40), "S"), "alpha-lead")
		}
		f.row("native-worker-private", 3, modelTaskCostPrice(7))
		f.row("native-worker-private", 6, modelTaskCostPrice(2))
		history, _ := f.history(t, false)
		cost := modelHistoryTasksByID(history.Tasks)["t-cost"].Cost
		if cost.USD != nil || cost.Status != taskcost.StatusUnavailable || cost.Reason != taskcost.ReasonNotExclusive {
			t.Fatalf("open overlap changed after delivery=%t: %#v", delivered, cost)
		}
	}
}

func TestModelTaskCostOrdersEventsByTimestamp(t *testing.T) {
	f := newModelTaskCostFixture(t)
	f.event("z-open", "alpha", "alpha-lead", "status", 5, map[string]any{"event": "assigned", "task": "t-cost"}, "alpha-1")
	f.event("m-delivery", "alpha", "alpha-1", "handoff", 10, modelHistoryDelivery("t-cost", strings.Repeat("a", 40), "S"), "alpha-lead")
	f.event("a-review", "alpha", "alpha-lead", "review_response", 12, modelHistoryReview("t-cost", "pass", 1, false), "alpha-1")
	f.conversation("alpha", "alpha-1", "native-worker-private")
	f.conversation("alpha", "alpha-lead", "native-lead-private")
	f.row("native-worker-private", 6, modelTaskCostPrice(2))
	f.row("native-lead-private", 6, modelTaskCostPrice(1))
	history, _ := f.history(t, false)
	cost := modelHistoryTasksByID(history.Tasks)["t-cost"].Cost
	requireModelTaskCostUSD(t, cost, 3)
	if cost.Status != taskcost.StatusOK || cost.Reason != "" {
		t.Fatalf("timestamp-ordered cost = %#v", cost)
	}
}

func TestModelTaskCostAttributesDispatchPullLead(t *testing.T) {
	f := newModelTaskCostFixture(t)
	f.event("pull-open", "alpha", "alpha-1", "todo", 5, map[string]any{"task_ref": "t-pull", "dispatch_pull_requester": "alpha-lead"}, "alpha-1")
	f.event("pull-delivery", "alpha", "alpha-1", "handoff", 10, modelHistoryDelivery("t-pull", strings.Repeat("a", 40), "S"), "alpha-lead")
	f.event("pull-review", "alpha", "alpha-lead", "review_response", 12, modelHistoryReview("t-pull", "pass", 1, false), "alpha-1")
	f.conversation("alpha", "alpha-1", "native-worker-private")
	f.conversation("alpha", "alpha-lead", "native-lead-private")
	f.row("native-worker-private", 6, modelTaskCostPrice(2))
	f.row("native-lead-private", 6, modelTaskCostPrice(1))
	history, _ := f.history(t, false)
	cost := modelHistoryTasksByID(history.Tasks)["t-pull"].Cost
	requireModelTaskCostUSD(t, cost, 3)
	if cost.Status != taskcost.StatusOK || cost.Reason != "" {
		t.Fatalf("dispatch pull lead cost = %#v", cost)
	}
	f.event("pull-only-open", "alpha", "alpha-1", "todo", 15, map[string]any{"task_ref": "t-pull-only", "dispatch_pull_requester": "alpha-lead"}, "alpha-1")
	index := newModelCostEventIndex(f.state.Messages)
	taskKey := modelCostTaskKey{root: filepath.Join(f.state.BaseRoot, "alpha"), id: "t-pull-only"}
	lead := modelCostSeatKey{root: taskKey.root, seat: usage.RosterKey{Session: "alpha", Handle: "alpha-lead"}}
	if !index.leads[taskKey][lead] {
		t.Fatal("dispatch pull requester was not retained as lead")
	}
}

func TestModelTaskCostDeliveryRecipientIsLead(t *testing.T) {
	f := newModelTaskCostFixture(t)
	f.event("recipient-open", "alpha", "dispatcher", "status", 5, map[string]any{"event": "assigned", "task": "t-cost"}, "alpha-1")
	f.event("recipient-delivery", "alpha", "alpha-1", "handoff", 10, modelHistoryDelivery("t-cost", strings.Repeat("a", 40), "S"), "alpha-lead")
	f.event("recipient-review", "alpha", "alpha-lead", "review_response", 12, modelHistoryReview("t-cost", "pass", 1, false), "alpha-1")
	f.conversation("alpha", "alpha-1", "native-worker-private")
	f.conversation("alpha", "alpha-lead", "native-lead-private")
	f.row("native-worker-private", 6, modelTaskCostPrice(2))
	f.row("native-lead-private", 6, modelTaskCostPrice(1))
	history, _ := f.history(t, false)
	cost := modelHistoryTasksByID(history.Tasks)["t-cost"].Cost
	requireModelTaskCostUSD(t, cost, 3)
	if cost.AcceptedRows != 2 {
		t.Fatalf("delivery recipient lost lead cost: %#v", cost)
	}
}

func TestModelTaskCostDispatchCloseRejectsConflictingRefs(t *testing.T) {
	f := newModelTaskCostFixture(t)
	f.event("close-a-open", "alpha", "alpha-lead", "todo", 5, map[string]any{"task_ref": "task-close-a"}, "alpha-1")
	f.event("close-b-open", "alpha", "alpha-lead", "todo", 5, map[string]any{"task_ref": "task-close-b"}, "alpha-1")
	f.event("close-conflict", "alpha", "alpha-lead", "decision", 6, map[string]any{"dispatch_finish": "withdrawn"}, "alpha-1")
	key := f.state.BaseRoot + "#close-conflict"
	message := f.state.Messages[key]
	message.Refs = []string{"close-a-open", "close-b-open"}
	f.state.Messages[key] = message
	index := newModelCostEventIndex(f.state.Messages)
	root := filepath.Join(f.state.BaseRoot, "alpha")
	worker := modelCostSeatKey{root: root, seat: usage.RosterKey{Session: "alpha", Handle: "alpha-1"}}
	for _, id := range []string{"task-close-a", "task-close-b"} {
		if !index.isBad(modelCostTaskKey{root: root, id: id}, worker) {
			t.Fatalf("conflicting close did not fail closed for %s", id)
		}
	}
}

func TestModelTaskCostDispatchCloseAllowsReassignment(t *testing.T) {
	f := newModelTaskCostFixture(t)
	f.event("close-open", "alpha", "alpha-lead", "todo", 5, map[string]any{"task_ref": "t-cost"}, "alpha-1")
	f.event("close-settlement", "alpha", "alpha-lead", "decision", 6, map[string]any{"superseded_by": "next-assignment"}, "alpha-1")
	settlement := f.state.Messages[f.state.BaseRoot+"#close-settlement"]
	settlement.Refs = []string{"close-open"}
	settlement.Labels = []string{"settled-through"}
	f.state.Messages[f.state.BaseRoot+"#close-settlement"] = settlement
	f.event("next-assignment", "alpha", "alpha-lead", "status", 7, map[string]any{"event": "assigned", "task": "t-cost"}, "alpha-2")
	f.event("next-delivery", "alpha", "alpha-2", "handoff", 10, modelHistoryDelivery("t-cost", strings.Repeat("a", 40), "S"), "alpha-lead")
	f.event("next-review", "alpha", "alpha-lead", "review_response", 12, modelHistoryReview("t-cost", "pass", 1, false), "alpha-2")
	f.conversation("alpha", "alpha-2", "native-worker-private")
	f.conversation("alpha", "alpha-lead", "native-lead-private")
	f.row("native-worker-private", 8, modelTaskCostPrice(2))
	f.row("native-lead-private", 8, modelTaskCostPrice(1))
	history, _ := f.history(t, false)
	cost := modelHistoryTasksByID(history.Tasks)["t-cost"].Cost
	requireModelTaskCostUSD(t, cost, 3)
	if cost.Status != taskcost.StatusOK || cost.Reason != "" {
		t.Fatalf("settlement blocked reassignment: %#v", cost)
	}
}

func TestModelTaskCostDispatchFinishClosesWork(t *testing.T) {
	f := settledModelCostFixture(t, "alpha", "alpha-1", "alpha-lead")
	f.event("abandoned-open", "alpha", "alpha-lead", "todo", 20, map[string]any{"task_ref": "t-abandoned"}, "alpha-1")
	f.event("abandoned-finish", "alpha", "alpha-lead", "decision", 25, map[string]any{"dispatch_finish": "withdrawn"}, "alpha-1")
	finish := f.state.Messages[f.state.BaseRoot+"#abandoned-finish"]
	finish.Refs = []string{"abandoned-open"}
	f.state.Messages[f.state.BaseRoot+"#abandoned-finish"] = finish
	f.task("t-after-finish", "alpha", "alpha-1", "alpha-lead", 40, 45, 47)
	f.row("native-worker-private", 6, modelTaskCostPrice(2))
	f.row("native-lead-private", 6, modelTaskCostPrice(1))
	f.row("native-worker-private", 41, modelTaskCostPrice(4))
	history, _ := f.history(t, false)
	cost := modelHistoryTasksByID(history.Tasks)["t-after-finish"].Cost
	requireModelTaskCostUSD(t, cost, 4)
	if cost.Status != taskcost.StatusOK || cost.Reason != "" {
		t.Fatalf("dispatch finish left the old assignment open: %#v", cost)
	}
}

func TestModelTaskCostDispatchMoveSeparatesSeatTimelines(t *testing.T) {
	f := settledModelCostFixture(t, "alpha", "alpha-1", "alpha-lead")
	f.event("move-open", "alpha", "alpha-lead", "todo", 20, map[string]any{"task_ref": "t-move"}, "alpha-1")
	f.event("move-next", "alpha", "alpha-lead", "todo", 25, map[string]any{"task_ref": "t-move", "predecessor": "move-open"}, "alpha-2")
	f.event("move-settlement", "alpha", "alpha-lead", "decision", 25, map[string]any{"superseded_by": "move-next"}, "alpha-1")
	settlement := f.state.Messages[f.state.BaseRoot+"#move-settlement"]
	settlement.Refs = []string{"move-open"}
	settlement.Labels = []string{"settled-through"}
	f.state.Messages[f.state.BaseRoot+"#move-settlement"] = settlement
	f.event("move-delivery", "alpha", "alpha-2", "handoff", 30, modelHistoryDelivery("t-move", strings.Repeat("b", 40), "S"), "alpha-lead")
	f.event("move-review", "alpha", "alpha-lead", "review_response", 32, modelHistoryReview("t-move", "pass", 1, false), "alpha-2")
	f.conversation("alpha", "alpha-2", "native-new-worker-private")
	f.task("t-after-move", "alpha", "alpha-1", "beta-lead", 26, 28, 29)
	f.row("native-worker-private", 6, modelTaskCostPrice(2))
	f.row("native-lead-private", 6, modelTaskCostPrice(1))
	f.row("native-new-worker-private", 26, modelTaskCostPrice(3))
	f.row("native-lead-private", 26, modelTaskCostPrice(0.5))
	f.row("native-worker-private", 27, modelTaskCostPrice(4))
	history, _ := f.history(t, false)
	tasks := modelHistoryTasksByID(history.Tasks)
	moved := tasks["t-move"].Cost
	requireModelTaskCostUSD(t, moved, 3.5)
	if moved.Status != taskcost.StatusOK || moved.Reason != "" {
		t.Fatalf("moved task cost = %#v", moved)
	}
	later := tasks["t-after-move"].Cost
	requireModelTaskCostUSD(t, later, 4)
	if later.Status != taskcost.StatusPartial || later.Reason != modelCostReasonLeadHistoryUnmeasured {
		t.Fatalf("previous seat inherited the moved task: %#v", later)
	}
}

func TestModelTaskCostMatchesLeadToWorkerInterval(t *testing.T) {
	f := newModelTaskCostFixture(t)
	f.event("move-open", "alpha", "alpha-lead", "todo", 20, map[string]any{"task_ref": "t-move"}, "alpha-1")
	f.task("t-lead-other", "alpha", "alpha-3", "alpha-lead", 21, 23, 24)
	f.event("move-next", "alpha", "alpha-lead", "todo", 25, map[string]any{"task_ref": "t-move", "predecessor": "move-open"}, "alpha-2")
	f.event("move-settlement", "alpha", "alpha-lead", "decision", 25, map[string]any{"superseded_by": "move-next"}, "alpha-1")
	settlement := f.state.Messages[f.state.BaseRoot+"#move-settlement"]
	settlement.Refs = []string{"move-open"}
	settlement.Labels = []string{"settled-through"}
	f.state.Messages[f.state.BaseRoot+"#move-settlement"] = settlement
	f.event("move-back", "alpha", "alpha-lead", "todo", 30, map[string]any{"task_ref": "t-move", "predecessor": "move-next"}, "alpha-1")
	f.event("move-back-settlement", "alpha", "alpha-lead", "decision", 30, map[string]any{"superseded_by": "move-back"}, "alpha-2")
	backSettlement := f.state.Messages[f.state.BaseRoot+"#move-back-settlement"]
	backSettlement.Refs = []string{"move-next"}
	backSettlement.Labels = []string{"settled-through"}
	f.state.Messages[f.state.BaseRoot+"#move-back-settlement"] = backSettlement
	f.event("move-delivery", "alpha", "alpha-1", "handoff", 35, modelHistoryDelivery("t-move", strings.Repeat("b", 40), "S"), "alpha-lead")
	f.event("move-review", "alpha", "alpha-lead", "review_response", 37, modelHistoryReview("t-move", "pass", 1, false), "alpha-1")
	f.conversation("alpha", "alpha-1", "native-old-worker")
	f.conversation("alpha", "alpha-2", "native-new-worker")
	f.conversation("alpha", "alpha-lead", "native-lead")
	f.row("native-old-worker", 22, modelTaskCostPrice(2))
	f.row("native-old-worker", 32, modelTaskCostPrice(3))
	f.row("native-lead", 22, modelTaskCostPrice(0.5))
	f.row("native-lead", 32, modelTaskCostPrice(0.5))
	history, _ := f.history(t, false)
	cost := modelHistoryTasksByID(history.Tasks)["t-move"].Cost
	requireModelTaskCostUSD(t, cost, 5.5)
	if cost.AcceptedRows != 3 {
		t.Fatalf("lead exclusivity used the wrong move interval: %#v", cost)
	}
}

func TestModelTaskCostRequiresExplicitDeliveryTask(t *testing.T) {
	f := settledModelCostFixture(t, "alpha", "alpha-1", "alpha-lead")
	key := f.state.BaseRoot + "#t-cost-delivery"
	message := f.state.Messages[key]
	message.Context = map[string]any{"event": "delivered", "sha": strings.Repeat("a", 40), "size": "S", "seat": "alpha-1"}
	message.Labels = []string{"done", "task:t-cost"}
	f.state.Messages[key] = message
	f.row("native-worker-private", 6, modelTaskCostPrice(2))
	f.row("native-lead-private", 6, modelTaskCostPrice(1))
	history, _ := f.history(t, false)
	cost := modelHistoryTasksByID(history.Tasks)["t-cost"].Cost
	if cost.Status != taskcost.StatusPartial || cost.Reason != "end_unknown" || cost.USD != nil || cost.AcceptedRows != 0 {
		t.Fatalf("label-only delivery closed the interval: %#v", cost)
	}
}

func TestModelTaskCostScopesIdenticalIDsBySessionRoot(t *testing.T) {
	f := settledModelCostFixture(t, "alpha", "alpha-1", "alpha-lead")
	f.task("t-cost", "beta", "alpha-1", "alpha-lead", 7, 14, 16)
	f.conversation("beta", "alpha-1", "native-beta-worker-private")
	f.conversation("beta", "alpha-lead", "native-beta-lead-private")
	f.row("native-worker-private", 6, modelTaskCostPrice(2))
	f.row("native-lead-private", 6, modelTaskCostPrice(1))
	f.row("native-beta-worker-private", 8, modelTaskCostPrice(4))
	f.row("native-beta-lead-private", 8, modelTaskCostPrice(2))
	history, _ := f.history(t, false)
	if len(history.Tasks) != 2 {
		t.Fatalf("tasks = %d, want two root-scoped tasks", len(history.Tasks))
	}
	for session, want := range map[string]float64{"alpha": 3, "beta": 6} {
		root := filepath.Join(f.state.BaseRoot, session)
		found := false
		for _, task := range history.Tasks {
			if task.seatRoot == root {
				found = true
				requireModelTaskCostUSD(t, task.Cost, want)
			}
		}
		if !found {
			t.Fatalf("missing task in session root %q", session)
		}
	}
}

func TestModelTaskCostUsesRecipientCopySession(t *testing.T) {
	f := newModelTaskCostFixture(t)
	alphaRoot := filepath.Join(f.state.BaseRoot, "alpha")
	betaRoot := filepath.Join(f.state.BaseRoot, "beta")
	alpha := modelEventScope{root: alphaRoot, session: "alpha"}
	beta := modelEventScope{root: betaRoot, session: "beta"}
	cross := func(id string, canonical modelEventScope, other modelEventScope, from, kind string, minute int, context map[string]any, to ...string) {
		t.Helper()
		key := canonical.root + "#" + id
		f.state.Messages[key] = Message{
			Namespace: "models", Key: key, Root: canonical.root, Session: canonical.session,
			ID: id, From: from, Kind: kind, Created: f.at.Add(time.Duration(minute) * time.Minute).Format(time.RFC3339Nano),
			Context: context, EvidenceHash: id, To: to,
			Copies: []MessageCopy{{Root: canonical.root, Session: canonical.session}, {Root: other.root, Session: other.session}},
		}
	}
	cross("cross-open", beta, alpha, "beta-lead", "status", 5, map[string]any{"event": "assigned", "task": "t-cross"}, "alpha-1")
	delivery := modelHistoryDelivery("t-cross", strings.Repeat("a", 40), "S")
	delivery["seat"] = "alpha-1"
	cross("cross-delivery", alpha, beta, "alpha-1", "handoff", 10, delivery, "beta-lead")
	cross("cross-review", beta, alpha, "beta-lead", "review_response", 12, modelHistoryReview("t-cross", "pass", 1, false), "alpha-1")
	f.conversation("alpha", "alpha-1", "native-cross-worker-private")
	f.conversation("beta", "beta-lead", "native-cross-lead-private")
	f.row("native-cross-worker-private", 6, modelTaskCostPrice(2))
	f.row("native-cross-lead-private", 6, modelTaskCostPrice(1))
	history, _ := f.history(t, false)
	if len(history.Tasks) != 1 {
		t.Fatalf("tasks = %d, want one", len(history.Tasks))
	}
	requireModelTaskCostUSD(t, history.Tasks[0].Cost, 3)
	copyKey := alphaRoot + "#copy-only"
	f.state.Messages[copyKey] = Message{
		Namespace: "models", Key: copyKey, Root: alphaRoot, Session: "alpha", ID: "copy-only",
		From: "alpha-sender", To: []string{"beta-recipient"}, Kind: "handoff",
		Created: f.at.Add(20 * time.Minute).Format(time.RFC3339Nano),
		Context: modelHistoryDelivery("t-copy-only", strings.Repeat("d", 40), "S"),
		Copies:  []MessageCopy{{Root: alphaRoot, Session: "alpha"}, {Root: betaRoot, Session: "beta"}},
	}
	index := newModelCostEventIndex(f.state.Messages)
	betaTask := modelCostTaskKey{root: betaRoot, id: "t-copy-only"}
	foreignSender := modelCostSeatKey{root: betaRoot, seat: usage.RosterKey{Session: "beta", Handle: "alpha-sender"}}
	recipient := modelCostSeatKey{root: betaRoot, seat: usage.RosterKey{Session: "beta", Handle: "beta-recipient"}}
	if index.participants[betaTask][foreignSender] || !index.participants[betaTask][recipient] {
		t.Fatal("recipient copy changed sender or recipient participation")
	}
}
