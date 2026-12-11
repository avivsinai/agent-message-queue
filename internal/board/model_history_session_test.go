package board

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func modelHistorySetScope(t *testing.T, state *Snapshot, key, root, session string) Message {
	t.Helper()
	message, ok := state.Messages[key]
	if !ok {
		t.Fatalf("message %q is missing", key)
	}
	message.Root, message.Session = root, session
	message.Copies = []MessageCopy{{Root: root, Session: session}}
	state.Messages[key] = message
	return message
}

func TestModelHistoryReviewDoesNotCrossSessionRoots(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "d-a", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-shared", strings.Repeat("a", 40), "S"), "task:t-shared")
	modelHistoryEvent(t, &state, created, "r-b", "beta", "beta-lead", "review_response", 31, modelHistoryReview("t-shared", "fix", 1, false), "task:t-shared")
	modelHistorySetScope(t, &state, state.BaseRoot+"#d-a", "/session-roots/alpha", "alpha")
	modelHistorySetScope(t, &state, state.BaseRoot+"#r-b", "/session-roots/beta", "beta")
	since, until := created.Add(10*time.Minute), created.Add(90*time.Minute)
	history, err := state.ModelHistory(since, until)
	if err != nil {
		t.Fatal(err)
	}
	var task ModelTask
	for _, candidate := range history.Tasks {
		if candidate.Task == "t-shared" && candidate.Seat == "alpha-1" {
			task = candidate
		}
	}
	if task.Seat != "alpha-1" {
		t.Fatalf("alpha delivery is missing: %+v", history.Tasks)
	}
	if task.FinalVerdict != nil {
		t.Fatalf("another session's review settled the delivery: %+v", task)
	}
	if task.seatRoot != "/session-roots/alpha" || task.leadRoot != "" {
		t.Fatalf("owner roots crossed sessions: seat=%q lead=%q", task.seatRoot, task.leadRoot)
	}
	reviews, err := state.RetroReviewReport(since, until)
	if err != nil {
		t.Fatal(err)
	}
	for _, seat := range reviews.Seats {
		if seat.Handle == "beta-lead" && seat.Commits != 0 {
			t.Fatalf("another session's review verified a SHA: %+v", seat)
		}
	}
}

func TestModelHistoryReviewJoinsThroughDeliveryCopy(t *testing.T) {
	for _, test := range []struct {
		name   string
		minute int
	}{{name: "inside window", minute: 31}, {name: "after window", minute: 95}} {
		t.Run(test.name, func(t *testing.T) {
			state, created := modelHistoryFixture(t)
			modelHistoryEvent(t, &state, created, "d-copy", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-copy", strings.Repeat("a", 40), "S"), "task:t-copy")
			modelHistoryEvent(t, &state, created, "r-copy", "beta", "beta-lead", "review_response", test.minute, modelHistoryReview("t-copy", "pass", 1, false), "task:t-copy")
			modelHistorySetScope(t, &state, state.BaseRoot+"#d-copy", "/session-roots/alpha", "alpha")
			review := modelHistorySetScope(t, &state, state.BaseRoot+"#r-copy", "/session-roots/beta", "beta")
			review.Copies = []MessageCopy{{Root: "/session-roots/beta", Session: "beta"}, {Root: "/session-roots/alpha", Session: "alpha"}}
			state.Messages[review.Key] = review
			history, err := state.ModelHistory(created.Add(10*time.Minute), created.Add(90*time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			if len(history.Tasks) != 1 || history.Tasks[0].FinalVerdict == nil || *history.Tasks[0].FinalVerdict != "pass" {
				t.Fatalf("delivery copy did not join its review: %+v", history.Tasks)
			}
			task := history.Tasks[0]
			if task.seatRoot != "/session-roots/alpha" || task.leadRoot != "/session-roots/beta" {
				t.Fatalf("owner roots were replaced by join scopes: seat=%q lead=%q", task.seatRoot, task.leadRoot)
			}
			data, err := json.Marshal(history)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), "/session-roots/") {
				t.Fatalf("private session roots entered model history JSON: %s", data)
			}
		})
	}
}

func TestModelHistoryLateFixReviewJoinsThroughDeliveryCopy(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "d-original-late", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-original-late", strings.Repeat("a", 40), "S"), "task:t-original-late")
	fixed := modelHistoryDelivery("t-fix-late", strings.Repeat("b", 40), "M")
	fixed["fix-of"] = "t-original-late"
	modelHistoryEvent(t, &state, created, "d-fix-late", "alpha", "alpha-1", "handoff", 40, fixed, "task:t-fix-late", "task:fix-of:t-original-late")
	modelHistoryEvent(t, &state, created, "r-fix-late", "beta", "beta-lead", "review_response", 95, modelHistoryReview("t-fix-late", "pass", 1, false), "task:t-fix-late", "task:fix-of:t-original-late")
	modelHistorySetScope(t, &state, state.BaseRoot+"#d-original-late", "/session-roots/alpha", "alpha")
	modelHistorySetScope(t, &state, state.BaseRoot+"#d-fix-late", "/session-roots/alpha", "alpha")
	review := modelHistorySetScope(t, &state, state.BaseRoot+"#r-fix-late", "/session-roots/beta", "beta")
	review.Copies = []MessageCopy{{Root: "/session-roots/beta", Session: "beta"}, {Root: "/session-roots/alpha", Session: "alpha"}}
	state.Messages[review.Key] = review
	history, err := state.ModelHistory(created.Add(10*time.Minute), created.Add(90*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, task := range history.Tasks {
		if task.Task != "t-fix-late" {
			continue
		}
		found = true
		if task.FinalVerdict == nil || *task.FinalVerdict != "pass" {
			t.Fatalf("late fix review did not join its delivery copy: %+v", task)
		}
	}
	if !found {
		t.Fatalf("fix delivery is missing: %+v", history.Tasks)
	}
}

func TestModelHistoryReviewSettlesOnlyFirstMatchingDelivery(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "d-first-a", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-first", strings.Repeat("a", 40), "S"), "task:t-first")
	modelHistoryEvent(t, &state, created, "d-first-b", "beta", "beta-1", "handoff", 31, modelHistoryDelivery("t-first", strings.Repeat("b", 40), "M"), "task:t-first")
	modelHistoryEvent(t, &state, created, "r-first", "beta", "beta-lead", "review_response", 32, modelHistoryReview("t-first", "pass", 1, false), "task:t-first")
	modelHistorySetScope(t, &state, state.BaseRoot+"#d-first-a", "/session-roots/alpha", "alpha")
	modelHistorySetScope(t, &state, state.BaseRoot+"#d-first-b", "/session-roots/beta", "beta")
	review := modelHistorySetScope(t, &state, state.BaseRoot+"#r-first", "/session-roots/beta", "beta")
	review.Copies = []MessageCopy{{Root: "/session-roots/beta", Session: "beta"}, {Root: "/session-roots/alpha", Session: "alpha"}}
	state.Messages[review.Key] = review
	history, err := state.ModelHistory(created.Add(10*time.Minute), created.Add(90*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	settled := 0
	for _, task := range history.Tasks {
		switch task.Seat {
		case "alpha-1":
			if task.FinalVerdict != nil {
				t.Fatalf("one review also settled alpha: %+v", task)
			}
		case "beta-1":
			if task.FinalVerdict == nil || *task.FinalVerdict != "pass" {
				t.Fatalf("first matching beta delivery did not settle: %+v", task)
			}
		}
		if task.FinalVerdict != nil && (*task.FinalVerdict == "pass" || *task.FinalVerdict == "takeover") {
			settled++
		}
	}
	if settled != 1 {
		t.Fatalf("one review settled %d tasks, want one", settled)
	}
	reportSettled := 0
	for _, model := range history.Report.Models {
		reportSettled += model.Tasks.Delivered - model.Tasks.AwaitingReview
	}
	if reportSettled != 1 {
		t.Fatalf("Models report counted %d settled tasks, want one", reportSettled)
	}
	reviews, err := state.RetroReviewReport(created.Add(10*time.Minute), created.Add(90*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	commits := 0
	for _, seat := range reviews.Seats {
		commits += seat.Commits
	}
	if commits != 1 {
		t.Fatalf("one review verified %d commits, want one", commits)
	}
}

func TestModelHistoryLateFixReviewRejectsOtherLineage(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "d-lineage-original", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-lineage-original", strings.Repeat("a", 40), "S"), "task:t-lineage-original")
	fixed := modelHistoryDelivery("t-lineage-fix", strings.Repeat("b", 40), "M")
	fixed["fix-of"] = "t-lineage-original"
	modelHistoryEvent(t, &state, created, "d-lineage-fix", "beta", "beta-1", "handoff", 40, fixed, "task:t-lineage-fix", "task:fix-of:t-lineage-original")
	modelHistoryEvent(t, &state, created, "r-lineage-fix", "alpha", "alpha-lead", "review_response", 95, modelHistoryReview("t-lineage-fix", "pass", 1, false), "task:t-lineage-fix", "task:fix-of:t-lineage-original")
	modelHistorySetScope(t, &state, state.BaseRoot+"#d-lineage-original", "/session-roots/alpha", "alpha")
	modelHistorySetScope(t, &state, state.BaseRoot+"#d-lineage-fix", "/session-roots/beta", "beta")
	review := modelHistorySetScope(t, &state, state.BaseRoot+"#r-lineage-fix", "/session-roots/alpha", "alpha")
	review.Copies = []MessageCopy{{Root: "/session-roots/alpha", Session: "alpha"}, {Root: "/session-roots/beta", Session: "beta"}}
	state.Messages[review.Key] = review
	history, err := state.ModelHistory(created.Add(10*time.Minute), created.Add(90*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	found, scopedOriginal := false, false
	for _, task := range history.Tasks {
		if task.Task == "t-lineage-original" && task.key.root == "/session-roots/beta" {
			scopedOriginal = true
			if task.ModelReason != "original_delivery_missing" || task.Escaped == nil || !*task.Escaped {
				t.Fatalf("beta lost its scoped missing-original diagnosis: %+v", task)
			}
		}
		if task.Task != "t-lineage-fix" || task.Seat != "beta-1" {
			continue
		}
		found = true
		if task.FinalVerdict != nil {
			t.Fatalf("late review settled a different session's fix lineage: %+v", task)
		}
	}
	if !found {
		t.Fatalf("beta fix delivery is missing: %+v", history.Tasks)
	}
	if !scopedOriginal {
		t.Fatalf("beta missing-original diagnosis is absent: %+v", history.Tasks)
	}
}

func TestModelHistoryReviewDoesNotCrossBaseNamespace(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "d-base-scope", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-base-scope", strings.Repeat("a", 40), "S"), "task:t-base-scope")
	modelHistoryEvent(t, &state, created, "r-base-scope", "alpha", "alpha-lead", "review_response", 31, modelHistoryReview("t-base-scope", "pass", 1, false), "task:t-base-scope")
	modelHistorySetScope(t, &state, state.BaseRoot+"#d-base-scope", "/session-roots/alpha", "alpha")
	review := modelHistorySetScope(t, &state, state.BaseRoot+"#r-base-scope", "/session-roots/alpha", "alpha")
	review.Namespace = "other-base"
	state.Messages[review.Key] = review
	history, err := state.ModelHistory(created.Add(10*time.Minute), created.Add(90*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range history.Tasks {
		if task.Task == "t-base-scope" && task.Seat == "alpha-1" && task.FinalVerdict != nil {
			t.Fatalf("another base namespace settled the delivery: %+v", task)
		}
	}
}

func modelHistoryOrderRun(t *testing.T, canonical string, copies []string) []string {
	t.Helper()
	state, created := modelHistoryFixture(t)
	for i, session := range []string{"alpha", "beta"} {
		modelHistoryEvent(t, &state, created, "d-order-"+session, session, session+"-1", "handoff", 30, modelHistoryDelivery("t-order", strings.Repeat(string(rune('a'+i)), 40), "S"), "task:t-order")
	}
	modelHistoryEvent(t, &state, created, "r-order", canonical, "alpha-lead", "review_response", 31, modelHistoryReview("t-order", "pass", 1, false), "task:t-order")
	review := state.Messages[state.BaseRoot+"#r-order"]
	for _, session := range copies {
		review.Copies = append(review.Copies, MessageCopy{Root: state.BaseRoot, Session: session})
	}
	state.Messages[review.Key] = review
	history, err := state.ModelHistory(created.Add(10*time.Minute), created.Add(90*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	var seats []string
	for _, task := range history.Tasks {
		if task.Task == "t-order" && task.FinalVerdict != nil {
			seats = append(seats, task.Seat)
		}
	}
	return seats
}

func TestModelHistoryReviewJoinDoesNotDependOnCopyOrder(t *testing.T) {
	first := modelHistoryOrderRun(t, "gamma", []string{"gamma", "alpha", "beta"})
	second := modelHistoryOrderRun(t, "gamma", []string{"beta", "gamma", "alpha"})
	if len(first) != 1 || len(second) != 1 || strings.Join(first, ",") != strings.Join(second, ",") {
		t.Fatalf("copy order changed the review join: %v vs %v", first, second)
	}
}

func TestModelHistoryLateFixDeliveryUsesOriginalScope(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "d-late-original", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-late-original", strings.Repeat("a", 40), "S"), "task:t-late-original")
	fixed := modelHistoryDelivery("t-late-fix", strings.Repeat("b", 40), "M")
	fixed["fix-of"] = "t-late-original"
	modelHistoryEvent(t, &state, created, "d-late-fix", "alpha", "alpha-1", "handoff", 95, fixed, "task:t-late-fix", "task:fix-of:t-late-original")
	modelHistoryEvent(t, &state, created, "r-late-fix", "beta", "beta-lead", "review_response", 100, modelHistoryReview("t-late-fix", "pass", 1, false), "task:t-late-fix", "task:fix-of:t-late-original")
	modelHistorySetScope(t, &state, state.BaseRoot+"#d-late-original", "/session-roots/alpha", "alpha")
	modelHistorySetScope(t, &state, state.BaseRoot+"#d-late-fix", "/session-roots/alpha", "alpha")
	review := modelHistorySetScope(t, &state, state.BaseRoot+"#r-late-fix", "/session-roots/beta", "beta")
	review.Copies = []MessageCopy{{Root: "/session-roots/beta", Session: "beta"}, {Root: "/session-roots/alpha", Session: "alpha"}}
	state.Messages[review.Key] = review
	history, err := state.ModelHistory(created.Add(10*time.Minute), created.Add(90*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, task := range history.Tasks {
		if task.Task != "t-late-fix" {
			continue
		}
		found = true
		if task.FinalVerdict == nil || *task.FinalVerdict != "pass" {
			t.Fatalf("late fix delivery lost its original lineage: %+v", task)
		}
	}
	if !found {
		t.Fatalf("late fix delivery is missing: %+v", history.Tasks)
	}
}

func TestModelHistoryOrdersSameTaskBySessionRoot(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "a-zeta", "beta", "beta-1", "handoff", 30, modelHistoryDelivery("t-root-order", strings.Repeat("a", 40), "S"), "task:t-root-order")
	modelHistoryEvent(t, &state, created, "z-alpha", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-root-order", strings.Repeat("b", 40), "S"), "task:t-root-order")
	modelHistorySetScope(t, &state, state.BaseRoot+"#a-zeta", "/session-roots/zeta", "beta")
	modelHistorySetScope(t, &state, state.BaseRoot+"#z-alpha", "/session-roots/alpha", "alpha")
	for i := 0; i < 8; i++ {
		history, err := state.ModelHistory(created.Add(10*time.Minute), created.Add(90*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if len(history.Tasks) != 2 || history.Tasks[0].key.root != "/session-roots/alpha" || history.Tasks[1].key.root != "/session-roots/zeta" {
			t.Fatalf("run %d did not order equal tasks by root: %+v", i, history.Tasks)
		}
	}
}

func TestModelHistoryMissingOriginalKeepsScopedDiagnosis(t *testing.T) {
	for _, test := range []struct {
		name          string
		original, fix int
		wantReason    string
		wantDelivered bool
	}{
		{name: "missing original", original: 0, fix: 40, wantReason: "original_delivery_missing"},
		{name: "fix before original", original: 40, fix: 30, wantReason: "original_delivery_missing"},
		{name: "normal order", original: 30, fix: 40, wantDelivered: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			state, created := modelHistoryFixture(t)
			if test.original != 0 {
				modelHistoryEvent(t, &state, created, "d-diagnosis-original", "alpha", "alpha-1", "handoff", test.original, modelHistoryDelivery("t-diagnosis-original", strings.Repeat("a", 40), "S"), "task:t-diagnosis-original")
				modelHistorySetScope(t, &state, state.BaseRoot+"#d-diagnosis-original", "/session-roots/alpha", "alpha")
			}
			fixed := modelHistoryDelivery("t-diagnosis-fix", strings.Repeat("b", 40), "M")
			fixed["fix-of"] = "t-diagnosis-original"
			modelHistoryEvent(t, &state, created, "d-diagnosis-fix", "alpha", "alpha-1", "handoff", test.fix, fixed, "task:t-diagnosis-fix", "task:fix-of:t-diagnosis-original")
			modelHistorySetScope(t, &state, state.BaseRoot+"#d-diagnosis-fix", "/session-roots/alpha", "alpha")
			if test.name == "normal order" {
				modelHistoryEvent(t, &state, created, "r-diagnosis-original", "alpha", "alpha-lead", "review_response", 50, modelHistoryReview("t-diagnosis-original", "pass", 1, false), "task:t-diagnosis-original")
				modelHistorySetScope(t, &state, state.BaseRoot+"#r-diagnosis-original", "/session-roots/alpha", "alpha")
			}
			history, err := state.ModelHistory(created.Add(10*time.Minute), created.Add(90*time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, task := range history.Tasks {
				if task.Task != "t-diagnosis-original" || task.key.root != "/session-roots/alpha" {
					continue
				}
				found = true
				if task.ModelReason != test.wantReason || task.Escaped == nil || !*task.Escaped || (task.DeliveredAt != nil) != test.wantDelivered {
					t.Fatalf("missing-original diagnosis = %+v, want reason %q delivered=%v", task, test.wantReason, test.wantDelivered)
				}
			}
			if !found {
				t.Fatalf("scoped original diagnosis is missing: %+v", history.Tasks)
			}
			if test.name == "normal order" {
				escapes := 0
				for _, model := range history.Report.Models {
					escapes += model.Tasks.Escapes
				}
				if escapes != 1 {
					t.Fatalf("normal escape count = %d, want one", escapes)
				}
			}
		})
	}
}

func TestModelHistoryCopySortUsesRootBeforeSession(t *testing.T) {
	for _, test := range []struct {
		name    string
		reverse bool
	}{{name: "root order"}, {name: "reversed copies", reverse: true}} {
		t.Run(test.name, func(t *testing.T) {
			state, created := modelHistoryFixture(t)
			modelHistoryEvent(t, &state, created, "d-copy-sort-zeta", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-copy-sort", strings.Repeat("a", 40), "S"), "task:t-copy-sort")
			modelHistoryEvent(t, &state, created, "d-copy-sort-alpha", "beta", "beta-1", "handoff", 30, modelHistoryDelivery("t-copy-sort", strings.Repeat("b", 40), "S"), "task:t-copy-sort")
			modelHistoryEvent(t, &state, created, "r-copy-sort", "gamma", "alpha-lead", "review_response", 31, modelHistoryReview("t-copy-sort", "pass", 1, false), "task:t-copy-sort")
			modelHistorySetScope(t, &state, state.BaseRoot+"#d-copy-sort-zeta", "/session-roots/zeta", "alpha")
			modelHistorySetScope(t, &state, state.BaseRoot+"#d-copy-sort-alpha", "/session-roots/alpha", "zeta")
			review := modelHistorySetScope(t, &state, state.BaseRoot+"#r-copy-sort", "/session-roots/gamma", "gamma")
			copies := []MessageCopy{{Root: "/session-roots/alpha", Session: "zeta"}, {Root: "/session-roots/zeta", Session: "alpha"}}
			if test.reverse {
				copies[0], copies[1] = copies[1], copies[0]
			}
			review.Copies = copies
			state.Messages[review.Key] = review
			history, err := state.ModelHistory(created.Add(10*time.Minute), created.Add(90*time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			var seats []string
			for _, task := range history.Tasks {
				if task.Task == "t-copy-sort" && task.FinalVerdict != nil {
					seats = append(seats, task.Seat)
				}
			}
			if len(seats) != 1 || seats[0] != "beta-1" {
				t.Fatalf("root ordering did not select the alpha root: %v", seats)
			}
		})
	}
}

func TestModelHistorySameIDSeparateSessionRoots(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "shared-id", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-root-a", strings.Repeat("a", 40), "S"), "task:t-root-a")
	modelHistorySetScope(t, &state, state.BaseRoot+"#shared-id", "/session-roots/alpha", "alpha")
	other := state.Messages[state.BaseRoot+"#shared-id"]
	other.Key = state.BaseRoot + "#shared-id-other"
	other.Root, other.Session = "/session-roots/beta", "beta"
	other.Copies = []MessageCopy{{Root: other.Root, Session: other.Session}}
	other.Context = modelHistoryDelivery("t-root-b", strings.Repeat("b", 40), "M")
	other.Labels = []string{"task:t-root-b"}
	state.Messages[other.Key] = other
	history, err := state.ModelHistory(created.Add(10*time.Minute), created.Add(90*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(history.Tasks) != 2 {
		t.Fatalf("equal IDs in different session roots collapsed: %+v", history.Tasks)
	}
}

func TestModelQualityFindingsStayInSession(t *testing.T) {
	at := time.Date(2026, time.January, 2, 4, 0, 0, 0, time.UTC)
	pass, inBrief := "pass", true
	keyA := modelTaskKey{namespace: "base", root: "/session-roots/alpha", session: "alpha", task: "t-shared"}
	keyB := modelTaskKey{namespace: "base", root: "/session-roots/beta", session: "beta", task: "t-shared"}
	task := func(key modelTaskKey, sha string) ModelTask {
		return ModelTask{Task: key.task, key: key, Model: "model", ModelStatus: ModelConfirmed, Team: "team", SHA: &sha, DeliveredAt: &at, FinalVerdict: &pass}
	}
	finding := func(key modelTaskKey) ModelFinding {
		return ModelFinding{Task: key.task, key: key, Model: "model", ModelStatus: ModelConfirmed, Miss: "miss", MsgID: "shared-review", Round: 1, Severity: "P1", InBrief: &inBrief, ReviewedAt: &at}
	}
	history := ModelHistory{
		Report:   ModelsReport{Window: ModelsWindow{Since: at.Add(-time.Hour), Until: at.Add(time.Hour)}},
		Tasks:    []ModelTask{task(keyA, strings.Repeat("a", 40)), task(keyB, strings.Repeat("b", 40))},
		Findings: []ModelFinding{finding(keyA), finding(keyB)},
	}
	rows := aggregateModelQuality(history)
	if len(rows) != 1 || len(rows[0].Tagged) != 1 || rows[0].Tagged[0].Count != 2 || len(rows[0].Tagged[0].Examples) != 2 {
		t.Fatalf("session findings were merged or dropped: %+v", rows)
	}
	shas := map[string]bool{}
	for _, example := range rows[0].Tagged[0].Examples {
		shas[example.SHA] = true
	}
	if !shas[strings.Repeat("a", 40)] || !shas[strings.Repeat("b", 40)] {
		t.Fatalf("finding examples crossed session SHAs: %+v", rows[0].Tagged[0].Examples)
	}
}

func TestModelHistoryFixOfDoesNotCrossSessionRoots(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "d-original", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-original", strings.Repeat("a", 40), "S"), "task:t-original")
	modelHistoryEvent(t, &state, created, "fix-other", "beta", "beta-1", "event", 31, map[string]any{"event": "fix-of", "task": "t-original", "fix-of": "t-original"}, "task:fix-of:t-original")
	modelHistorySetScope(t, &state, state.BaseRoot+"#d-original", "/session-roots/alpha", "alpha")
	modelHistorySetScope(t, &state, state.BaseRoot+"#fix-other", "/session-roots/beta", "beta")
	history, err := state.ModelHistory(created.Add(10*time.Minute), created.Add(90*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range history.Tasks {
		if task.Task == "t-original" && task.Seat == "alpha-1" && task.Escaped != nil && *task.Escaped {
			t.Fatalf("another session's fix marked this delivery escaped: %+v", task)
		}
	}
}

func modelHistoryTaskForSeat(tasks []ModelTask, id, seat string) *ModelTask {
	for i := range tasks {
		if tasks[i].Task == id && tasks[i].Seat == seat {
			return &tasks[i]
		}
	}
	return nil
}

func TestModelHistoryDiagnosticsKeepReviewLineageInSession(t *testing.T) {
	state, created := modelHistoryFixture(t)
	modelHistoryEvent(t, &state, created, "r-alpha-note", "alpha", "alpha-lead", "review_response", 31, modelHistoryReview("t-shared-note", "fix", 1, false), "task:t-shared-note")
	modelHistorySetScope(t, &state, state.BaseRoot+"#r-alpha-note", "/session-roots/alpha", "alpha")
	modelHistoryEvent(t, &state, created, "a-beta-note", "beta", "beta-lead", "status", 32, map[string]any{"event": "audited", "task": "t-shared-note", "sha": strings.Repeat("b", 40)})
	modelHistorySetScope(t, &state, state.BaseRoot+"#a-beta-note", "/session-roots/beta", "beta")
	history, err := state.ModelHistory(created.Add(10*time.Minute), created.Add(90*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	reviewNote := false
	for _, note := range history.Report.Notes {
		if strings.HasPrefix(note, "delivery_missing=") {
			t.Fatalf("alpha review marked beta placeholder as reviewed lineage: %v", history.Report.Notes)
		}
		reviewNote = reviewNote || strings.HasPrefix(note, "review_before_delivery=1:")
	}
	if !reviewNote {
		t.Fatalf("canonical review-before-delivery diagnosis is missing: %v", history.Report.Notes)
	}
}

func TestModelHistoryAuditJoinsThroughDeliveryCopy(t *testing.T) {
	state, created := modelHistoryFixture(t)
	sha := strings.Repeat("a", 40)
	modelHistoryEvent(t, &state, created, "d-audit-copy", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-audit-copy", sha, "S"), "task:t-audit-copy")
	modelHistorySetScope(t, &state, state.BaseRoot+"#d-audit-copy", "/session-roots/alpha", "alpha")
	modelHistoryEvent(t, &state, created, "a-audit-copy", "beta", "beta-lead", "status", 31, map[string]any{"event": "audited", "task": "t-audit-copy", "sha": sha})
	audit := modelHistorySetScope(t, &state, state.BaseRoot+"#a-audit-copy", "/session-roots/beta", "beta")
	audit.Copies = []MessageCopy{{Root: "/session-roots/beta", Session: "beta"}, {Root: "/session-roots/alpha", Session: "alpha"}}
	state.Messages[audit.Key] = audit
	history, err := state.ModelHistory(created.Add(10*time.Minute), created.Add(90*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if task := modelHistoryTaskForSeat(history.Tasks, "t-audit-copy", "alpha-1"); task == nil || !task.Audited {
		t.Fatalf("copied audit did not mark alpha delivery: %+v", history.Tasks)
	}
	for _, task := range history.Tasks {
		if task.Task == "t-audit-copy" && task.DeliveredAt == nil {
			t.Fatalf("copied audit created an orphan in another session: %+v", history.Tasks)
		}
	}
}

func TestModelHistoryAuditJoinSkipsMismatchedSHA(t *testing.T) {
	state, created := modelHistoryFixture(t)
	sha := strings.Repeat("a", 40)
	modelHistoryEvent(t, &state, created, "d-audit-sha-alpha", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-audit-sha", sha, "S"), "task:t-audit-sha")
	modelHistorySetScope(t, &state, state.BaseRoot+"#d-audit-sha-alpha", "/session-roots/alpha", "alpha")
	modelHistoryEvent(t, &state, created, "d-audit-sha-beta", "beta", "beta-1", "handoff", 31, modelHistoryDelivery("t-audit-sha", strings.Repeat("b", 40), "M"), "task:t-audit-sha")
	modelHistorySetScope(t, &state, state.BaseRoot+"#d-audit-sha-beta", "/session-roots/beta", "beta")
	modelHistoryEvent(t, &state, created, "a-audit-sha", "beta", "beta-lead", "status", 32, map[string]any{"event": "audited", "task": "t-audit-sha", "sha": sha})
	audit := modelHistorySetScope(t, &state, state.BaseRoot+"#a-audit-sha", "/session-roots/beta", "beta")
	audit.Copies = append(audit.Copies, MessageCopy{Root: "/session-roots/alpha", Session: "alpha"})
	state.Messages[audit.Key] = audit
	history, err := state.ModelHistory(created.Add(10*time.Minute), created.Add(90*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	alpha, beta := modelHistoryTaskForSeat(history.Tasks, "t-audit-sha", "alpha-1"), modelHistoryTaskForSeat(history.Tasks, "t-audit-sha", "beta-1")
	if alpha == nil || !alpha.Audited || beta == nil || beta.Audited {
		t.Fatalf("audit did not skip the canonical SHA mismatch: %+v", history.Tasks)
	}
}

func TestModelHistoryLateAuditJoinsThroughDeliveryCopy(t *testing.T) {
	state, created := modelHistoryFixture(t)
	sha := strings.Repeat("a", 40)
	modelHistoryEvent(t, &state, created, "d-audit-late", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-audit-late", sha, "S"), "task:t-audit-late")
	modelHistorySetScope(t, &state, state.BaseRoot+"#d-audit-late", "/session-roots/alpha", "alpha")
	modelHistoryEvent(t, &state, created, "a-audit-late", "beta", "beta-lead", "status", 100, map[string]any{"event": "audited", "task": "t-audit-late", "sha": sha})
	audit := modelHistorySetScope(t, &state, state.BaseRoot+"#a-audit-late", "/session-roots/beta", "beta")
	audit.Copies = append(audit.Copies, MessageCopy{Root: "/session-roots/alpha", Session: "alpha"})
	state.Messages[audit.Key] = audit
	history, err := state.ModelHistory(created.Add(10*time.Minute), created.Add(90*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if task := modelHistoryTaskForSeat(history.Tasks, "t-audit-late", "alpha-1"); task == nil || !task.Audited {
		t.Fatalf("late copied audit lost the retained delivery: %+v", history.Tasks)
	}
	if len(history.Tasks) != 1 {
		t.Fatalf("late copied audit created a placeholder: %+v", history.Tasks)
	}
}

func TestModelHistoryCopiedAuditSettlesOneDeliveryInStableOrder(t *testing.T) {
	for _, test := range []struct {
		name   string
		copies []string
	}{{name: "alpha first", copies: []string{"gamma", "alpha", "beta"}}, {name: "beta first", copies: []string{"beta", "gamma", "alpha"}}} {
		t.Run(test.name, func(t *testing.T) {
			state, created := modelHistoryFixture(t)
			sha := strings.Repeat("a", 40)
			modelHistoryEvent(t, &state, created, "d-audit-alpha", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-audit-order", sha, "S"), "task:t-audit-order")
			modelHistorySetScope(t, &state, state.BaseRoot+"#d-audit-alpha", "/session-roots/alpha", "alpha")
			modelHistoryEvent(t, &state, created, "d-audit-beta", "beta", "beta-1", "handoff", 31, modelHistoryDelivery("t-audit-order", sha, "M"), "task:t-audit-order")
			modelHistorySetScope(t, &state, state.BaseRoot+"#d-audit-beta", "/session-roots/beta", "beta")
			modelHistoryEvent(t, &state, created, "a-audit-order", "gamma", "gamma-lead", "status", 32, map[string]any{"event": "audited", "task": "t-audit-order", "sha": sha})
			audit := modelHistorySetScope(t, &state, state.BaseRoot+"#a-audit-order", "/session-roots/gamma", "gamma")
			audit.Copies = nil
			for _, session := range test.copies {
				audit.Copies = append(audit.Copies, MessageCopy{Root: "/session-roots/" + session, Session: session})
			}
			state.Messages[audit.Key] = audit
			history, err := state.ModelHistory(created.Add(10*time.Minute), created.Add(90*time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			audited := 0
			for _, task := range history.Tasks {
				if task.Audited {
					audited++
				}
				if task.DeliveredAt == nil {
					t.Fatalf("unmatched canonical audit made a placeholder: %+v", history.Tasks)
				}
			}
			alpha, beta := modelHistoryTaskForSeat(history.Tasks, "t-audit-order", "alpha-1"), modelHistoryTaskForSeat(history.Tasks, "t-audit-order", "beta-1")
			if audited != 1 || alpha == nil || !alpha.Audited || beta == nil || beta.Audited {
				t.Fatalf("audit assignment is not stable and singular: %+v", history.Tasks)
			}
		})
	}
}

func TestModelHistoryLegacyAndCurrentScopesProjectSamePublicHistory(t *testing.T) {
	projections := map[bool]string{}
	for _, legacy := range []bool{true, false} {
		state, created := modelHistoryFixture(t)
		modelHistoryEvent(t, &state, created, "d-legacy-scope", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-legacy-scope", strings.Repeat("a", 40), "S"), "task:t-legacy-scope")
		modelHistoryEvent(t, &state, created, "r-legacy-scope", "beta", "beta-lead", "review_response", 31, modelHistoryReview("t-legacy-scope", "pass", 1, false), "task:t-legacy-scope")
		if !legacy {
			modelHistorySetScope(t, &state, state.BaseRoot+"#d-legacy-scope", "/session-roots/alpha", "alpha")
			modelHistorySetScope(t, &state, state.BaseRoot+"#r-legacy-scope", "/session-roots/beta", "beta")
		}
		history, err := state.ModelHistory(created.Add(10*time.Minute), created.Add(90*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if task := modelHistoryTaskForSeat(history.Tasks, "t-legacy-scope", "alpha-1"); task == nil || task.FinalVerdict != nil {
			t.Fatalf("review crossed old or current session scopes: legacy=%t tasks=%+v", legacy, history.Tasks)
		}
		// Each fixture has a different temporary checkout path. It is not part
		// of the legacy session-scope behavior under test.
		for i := range history.Tasks {
			history.Tasks[i].Repo = nil
		}
		raw, err := json.Marshal(history)
		if err != nil {
			t.Fatal(err)
		}
		projections[legacy] = string(raw)
	}
	if projections[true] != projections[false] {
		t.Fatalf("legacy and current public projections differ:\nlegacy=%s\ncurrent=%s", projections[true], projections[false])
	}
}
