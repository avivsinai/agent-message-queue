package board

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	usagefacts "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/plan"
)

func TestPlanItemsSeparatesWorkingFromRead(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	started := now.Add(-20 * time.Minute)
	stageEntered := now.Add(-5 * time.Minute)
	requested := now.Add(-30 * time.Minute)
	model := Model{Columns: []ColumnView{{Cards: []Card{
		{ID: "build", Title: "build", Stage: StageInProgress, Owners: []Owner{{Kind: OwnerAgent, Session: "s1", Handle: "builder"}}},
		{ID: "review", Title: "review", Stage: StageInReview, StageEntered: stageEntered, OpenedAt: now.Add(-2 * time.Hour), Owners: []Owner{{Kind: OwnerAgent, Session: "s1", Handle: "builder"}}},
		{ID: "rework", Title: "rework", Stage: StageInReview, ReviewVerdicts: []ReviewVerdict{{Verdict: "no_go", Seat: Participant{Session: "s1", Handle: "reviewer"}}}},
		{ID: "ready", Title: "ready", Stage: StageReady, Owners: []Owner{{Kind: OwnerAgent, Session: "s1", Handle: "builder"}},
			Items: []Item{{Ref: Ref{Kind: RefBead, ID: "ready"}, State: StateQueued, UpdatedAt: now.Add(-80 * time.Hour)}}},
		{ID: "owner", Title: "owner", Stage: StageReady, Owners: []Owner{{Kind: OwnerHuman, Handle: "person"}}, Items: []Item{{Ref: Ref{Kind: RefBead, ID: "owner"}, Evidence: []Evidence{{Field: "issue_type", Value: "decision"}}}}},
		{ID: "shipped", Stage: StageShipped},
	}}}, openWork: []openWorkAsk{{Kind: "review_request", BeadID: "review", Owner: Participant{Session: "s1", Handle: "reviewer"}, Opened: requested}}}
	activity := TaskActivityReport{Active: []ActiveTaskActivity{
		{CardID: "build", Stage: "doing", StartedAt: &started, Owners: []TaskOwner{{Kind: "agent", Session: "s1", Handle: "builder"}}},
		{CardID: "review", Stage: "in_review", Owners: []TaskOwner{
			{Kind: "agent", Session: "s1", Handle: "builder"},
			{Kind: "agent", Session: "s1", Handle: "reviewer"},
		}},
	}}
	seats := []plan.Seat{{Host: "host", Session: "s1", Handle: "builder"}, {Host: "host", Session: "s1", Handle: "reviewer"}}
	items, _ := planItems(Snapshot{HostID: "host"}, &taskActivityPlan{model: model}, activity, seats, now)
	if len(items) != 5 {
		t.Fatalf("items = %d, want 5: %+v", len(items), items)
	}
	byID := map[string]plan.Item{}
	for _, item := range items {
		byID[item.ID] = item
		if item.Class != plan.SizeUnknown {
			t.Errorf("%s model size inferred as %q", item.ID, item.Class)
		}
	}
	if got := byID["build"].Working; len(got) != 1 || got[0] != "host/s1/builder" {
		t.Errorf("working = %v", got)
	}
	if got := byID["build"].Read; len(got) != 0 {
		t.Errorf("builder read = %v, want none", got)
	}
	if got := byID["review"].Read; len(got) != 0 {
		t.Errorf("unverdicted review read = %v", got)
	}
	if got := byID["rework"].Read; len(got) != 1 || got[0] != "host/s1/reviewer" {
		t.Errorf("rework read = %v", got)
	}
	if got := byID["review"].Working; len(got) != 1 || got[0] != "host/s1/reviewer" {
		t.Errorf("builder activity became review work: %v", got)
	}
	if got := byID["review"].Asked; len(got) != 1 || got[0] != "host/s1/reviewer" {
		t.Errorf("requested reviewers = %v", got)
	}
	if !byID["review"].Since.Equal(stageEntered) || !byID["review"].OpenedAt.Equal(now.Add(-2*time.Hour)) {
		t.Errorf("review times = since %s opened %s", byID["review"].Since, byID["review"].OpenedAt)
	}
	if got := byID["ready"].Assignee; got != "host/s1/builder" {
		t.Errorf("ready assignee = %q", got)
	}
	if got := byID["ready"]; !got.Since.IsZero() || !got.ReadySince.Equal(now.Add(-80*time.Hour)) {
		t.Errorf("ready wait = %+v", got)
	}
	if got := byID["build"]; !got.Since.Equal(started) || got.LastEvent != "work started" || !got.LastEventAt.Equal(started) {
		t.Errorf("build timing = %+v", got)
	}
	if got := byID["owner"].Stage; got != plan.Owner || len(byID["owner"].Working) != 0 {
		t.Errorf("owner-only card = %+v", byID["owner"])
	}
	if got := byID["rework"].Stage; got != plan.Rework {
		t.Errorf("negative verdict stage = %q, want rework", got)
	}
}

// Regression for amit's PR #3252 review: one GO hid a second required reader.
func TestPlanItemsSecondReviewSurvivesFirstGO(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		openWork []openWorkAsk
		activity TaskActivityReport
	}{
		{name: "requested", openWork: []openWorkAsk{{
			Kind: "review_request", BeadID: "review",
			Owner: Participant{Session: "s1", Handle: "reviewer2"}, Opened: now.Add(-time.Hour),
		}}},
		{name: "working", activity: TaskActivityReport{Active: []ActiveTaskActivity{{
			CardID: "review", Stage: "in_review",
			Owners: []TaskOwner{{Kind: "agent", Session: "s1", Handle: "reviewer2"}},
		}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := Model{Columns: []ColumnView{{Cards: []Card{{
				ID: "review", Stage: StageInReview,
				Owners:         []Owner{{Kind: OwnerAgent, Session: "s1", Handle: "builder"}},
				ReviewVerdicts: []ReviewVerdict{{Verdict: "go", Created: now.Add(-time.Minute), Seat: Participant{Session: "s1", Handle: "reviewer1"}}},
			}}}}, openWork: tc.openWork}
			seats := []plan.Seat{
				{Host: "host", Session: "s1", Handle: "builder"},
				{Host: "host", Session: "s1", Handle: "reviewer1"},
				{Host: "host", Session: "s1", Handle: "reviewer2"},
			}
			items, _ := planItems(Snapshot{HostID: "host"}, &taskActivityPlan{model: model}, tc.activity, seats, now)
			if len(items) != 1 {
				t.Fatalf("items = %+v", items)
			}
			if items[0].Stage != plan.Review || items[0].Reviews != 2 {
				t.Fatalf("one GO with another reader outstanding = stage %q reviews %d, want review/2; item=%+v", items[0].Stage, items[0].Reviews, items[0])
			}
			// A review found that the first approval reset the other reader's wait.
			if len(tc.openWork) > 0 && !items[0].Since.Equal(tc.openWork[0].Opened) {
				t.Errorf("review since = %s, want first open request at %s", items[0].Since, tc.openWork[0].Opened)
			}
			if len(tc.openWork) > 0 {
				// An undated request for changes cannot use the earlier review's clock.
				model.Columns[0].Cards[0].ReviewVerdicts[0] = ReviewVerdict{Verdict: "no-go"}
				repairs, _ := planItems(Snapshot{HostID: "host"}, &taskActivityPlan{model: model}, tc.activity, seats, now)
				if len(repairs) != 1 || repairs[0].Stage != plan.Rework || !repairs[0].Since.IsZero() {
					t.Errorf("repair without dated verdict = %+v", repairs)
				}
			}
		})
	}
}

func TestPlanSeatsKeepsUsageOnlySeatExternal(t *testing.T) {
	s := Snapshot{HostID: "host", Usage: &UsageView{Accounts: []AccountUsage{{
		Key: "account", Workers: []WorkerUsage{{Session: "s2", Handle: "remote"}},
	}}}}
	seats := planSeats(s, nil)
	if len(seats) != 1 {
		t.Fatalf("seats = %+v", seats)
	}
	if !seats[0].External || seats[0].Workers != 1 || seats[0].Account != "account" {
		t.Fatalf("usage-only seat = %+v", seats[0])
	}
}

func TestPlanWindowUsesReportedPercentAndFreshness(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	reset := now.Add(time.Hour)
	used := 25.0
	window, ok := planWindow(usagefacts.Limit{Kind: "window", Name: "5h", Status: "fresh", UsedPercent: &used, WindowMinutes: 300, AsOf: now, ResetsAt: &reset}, now)
	if !ok || window.Used == nil || *window.Used != .25 {
		t.Fatalf("window = %+v, %v", window, ok)
	}
	if _, ok := planWindow(usagefacts.Limit{Kind: "window", Status: "stale", UsedPercent: &used, WindowMinutes: 300, AsOf: now, ResetsAt: &reset}, now); ok {
		t.Fatal("stale window became capacity")
	}
}

func TestPlanMachinesOmitsStaleLoad(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	fresh := MachineLoad{At: now.Add(-time.Minute), Load1: 2.5, LoadKnown: true, Cores: 8}
	if got := planMachines("host", fresh, now); len(got) != 1 || got[0].Load == nil || *got[0].Load != 2.5 {
		t.Fatalf("fresh machine = %+v", got)
	}
	fresh.At = now.Add(-machineLoadOldAfter - time.Second)
	if got := planMachines("host", fresh, now); got != nil {
		t.Fatalf("stale machine = %+v", got)
	}
}

func TestPlanHistoryProjectsMeasuredBuildReviewAndRepair(t *testing.T) {
	state, created := modelHistoryFixture(t)
	state.HostID = "host"
	const task = "task-1"
	// The delivered bead is closed and its facts are gone. Its assignment to
	// the delivering seat must preserve the build start and replace activity.
	state.Facts = map[string]AliasFact{}
	state.Messages[state.BaseRoot+"#assignment"] = Message{
		Namespace: "models", Root: state.BaseRoot, Key: state.BaseRoot + "#assignment", ID: "assignment",
		Kind: format.KindTodo, Thread: format.DispatchThreadID(task), Session: "alpha", From: "alpha-lead", To: []string{"alpha-1"},
		Created: created.Format(time.RFC3339Nano), Context: map[string]any{"task_ref": task},
	}
	activitySeconds, fallbackSeconds := 9999.0, 7200.0
	activity := TaskActivityReport{History: []HistoryTaskActivity{
		{CardID: task, BeadID: task, Owners: []TaskOwner{{Kind: "agent", Session: "alpha", Handle: "alpha-1"}}, StartedAt: &created, CompletedAt: created.Add(time.Hour), ActiveSeconds: &activitySeconds, Exclusive: true},
		{CardID: "task-activity-only", BeadID: "task-activity-only", Owners: []TaskOwner{{Kind: "agent", Session: "alpha", Handle: "alpha-1"}}, StartedAt: &created, CompletedAt: created.Add(2 * time.Hour), ActiveSeconds: &fallbackSeconds, Exclusive: true},
	}}
	for _, review := range []struct {
		requestID, responseID, reviewer string
		requestAt, responseAt           time.Time
		round                           int
		verdict                         string
	}{
		{"request-1a", "response-1a", "alpha-lead", created.Add(60 * time.Minute), created.Add(70 * time.Minute), 1, "fix"},
		{"request-1b", "response-1b", "auditor", created.Add(62 * time.Minute), created.Add(75 * time.Minute), 1, "fix"},
		{"request-2", "response-2", "alpha-lead", created.Add(100 * time.Minute), created.Add(115 * time.Minute), 2, "pass"},
	} {
		requestKey := state.BaseRoot + "#" + review.requestID
		state.Messages[requestKey] = Message{
			Namespace: "models", Root: state.BaseRoot, Key: requestKey, ID: review.requestID,
			Kind: format.KindReviewRequest, Thread: "p2p/alpha-1__" + review.reviewer, Session: "alpha", From: "alpha-1", To: []string{review.reviewer},
			Created: review.requestAt.Format(time.RFC3339Nano), Context: map[string]any{"task_ref": task},
		}
		reviewContext := modelHistoryReview(task, review.verdict, review.round, false)
		reviewContext["sha"] = strings.Repeat("a", 40)
		modelHistoryEvent(t, &state, created, review.responseID, "alpha", review.reviewer, format.KindReviewResponse,
			int(review.responseAt.Sub(created)/time.Minute), reviewContext, "task:"+task)
		responseKey := state.BaseRoot + "#" + review.responseID
		response := state.Messages[responseKey]
		response.Thread = "p2p/alpha-1__" + review.reviewer
		response.To = []string{"alpha-1"}
		response.Refs = []string{review.requestID}
		state.Messages[responseKey] = response
	}
	modelHistoryEvent(t, &state, created, "delivery", "alpha", "alpha-1", "handoff", 120,
		modelHistoryDelivery(task, strings.Repeat("a", 40), "S"), "task:"+task)
	// This delivery has neither a recorded start nor an assignment. Its
	// activity row remains the only usable build measurement.
	modelHistoryEvent(t, &state, created, "delivery-activity-only", "alpha", "alpha-1", "handoff", 140,
		modelHistoryDelivery("task-activity-only", strings.Repeat("b", 40), "M"), "task:task-activity-only")

	rows := planHistory(state, Model{}, activity, nil, []plan.Seat{
		{Host: "host", Session: "alpha", Handle: "alpha-1"},
		{Host: "host", Session: "alpha", Handle: "alpha-lead"},
		{Host: "host", Session: "alpha", Handle: "auditor"},
	}, created.Add(180*time.Minute))
	var builds, reviewDurations, verdicts, repairs []plan.HistoryRow
	for _, row := range rows {
		switch {
		case row.Kind == plan.Build:
			builds = append(builds, row)
		case row.Kind == plan.Inspect && row.HoursUnknown && row.Pass != nil:
			verdicts = append(verdicts, row)
		case row.Kind == plan.Inspect && !row.HoursUnknown:
			reviewDurations = append(reviewDurations, row)
		case row.Kind == plan.Repair:
			repairs = append(repairs, row)
		}
	}
	if len(builds) != 2 || len(reviewDurations) != 2 || len(verdicts) != 3 || len(repairs) != 1 || len(rows) != 8 {
		t.Fatalf("projected history counts: builds=%d review durations=%d verdicts=%d repairs=%d all=%#v", len(builds), len(reviewDurations), len(verdicts), len(repairs), rows)
	}
	for _, row := range builds {
		if row.Size == "S" {
			if row.HoursUnknown || row.Hours != 1 || row.StartedAt.IsZero() || !row.FinishedAt.Equal(created.Add(60*time.Minute)) {
				t.Fatalf("measured build = %#v", row)
			}
		} else if row.Hours != 2 {
			t.Fatalf("activity fallback = %#v", row)
		}
	}
	for _, row := range reviewDurations {
		wantReviews := 1
		if row.Round == 1 {
			wantReviews = 2
		}
		if row.Hours != 0.25 || row.Reviews != wantReviews || row.Pass != nil || row.Size != "S" {
			t.Errorf("review duration = %#v", row)
		}
	}
	seenReviewers := map[string]bool{}
	for _, row := range verdicts {
		if row.Round == 1 {
			if row.Pass == nil || *row.Pass || row.Reviews != 2 {
				t.Errorf("rejection = %#v", row)
			}
			seenReviewers[row.Reviewer] = true
		} else if row.Pass == nil || !*row.Pass || row.Reviewer != "host/alpha/alpha-lead" {
			t.Errorf("later pass = %#v", row)
		}
	}
	if !seenReviewers["host/alpha/alpha-lead"] || !seenReviewers["host/alpha/auditor"] {
		t.Fatalf("two-reader outcomes = %#v", verdicts)
	}
	if repairs[0].HoursUnknown || repairs[0].Hours != 25.0/60.0 || repairs[0].Size != "S" || !repairs[0].StartedAt.Equal(created.Add(75*time.Minute)) || !repairs[0].FinishedAt.Equal(created.Add(100*time.Minute)) {
		t.Fatalf("repair = %#v", repairs[0])
	}

	world := func(copies int) plan.Plan {
		history := []plan.HistoryRow{}
		for range copies {
			history = append(history, rows...)
		}
		return plan.Compute(plan.World{Now: created, Items: []plan.Item{{ID: "new", Title: "fix parser", Class: plan.Small, Stage: plan.Ready, Reviews: 1}}, History: history})
	}
	hours := func(estimates []plan.Estimate, name string) float64 {
		for _, estimate := range estimates {
			if estimate.Name == name {
				return estimate.Hours
			}
		}
		t.Fatalf("missing estimate %q in %#v", name, estimates)
		return 0
	}
	before := world(2).Estimates
	if hours(before, "review:S") != 0.1 || hours(before, "rework:S") != 0.31 {
		t.Fatalf("fewer than five samples replaced starts: %#v", before)
	}
	after := world(5).Estimates
	if hours(after, "build:S") != 1 || hours(after, "review:S") != 0.25 || hours(after, "rework:S") != 25.0/60.0 {
		t.Fatalf("learned estimates = %#v", after)
	}
}

func TestPlanHistoryRetainsAllTypedRoundReviewers(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	review := retroDeliveryReviewState{namespace: "models", task: "task-1", rounds: map[int]*retroDeliveryReviewRound{}}
	for i, reviewer := range []string{"reader-a", "reader-b"} {
		review.add(modelEvent{kind: modelEventReviewed, round: 1, verdict: "fix", reviewer: reviewer,
			messageID: "response-" + reviewer, at: now.Add(time.Duration(i+1) * time.Minute),
			seat: usagefacts.RosterKey{Session: "reviewers", Handle: reviewer}})
	}
	rows := (retroDeliveryReviewIndex{}).history(&review, "", time.Time{}, now.Add(time.Hour))
	if len(rows) != 2 || rows[0].reviewer != "reader-a" || rows[1].reviewer != "reader-b" {
		t.Fatalf("typed two-reader history = %#v", rows)
	}
	review.add(modelEvent{kind: modelEventReviewed, round: 1, verdict: "pass", reviewer: "reader-a",
		messageID: "conflict", at: now.Add(3 * time.Minute), seat: usagefacts.RosterKey{Session: "reviewers", Handle: "reader-a"}})
	if rows := (retroDeliveryReviewIndex{}).history(&review, "", time.Time{}, now.Add(time.Hour)); len(rows) != 0 {
		t.Fatalf("conflicting typed verdicts became learning outcomes: %#v", rows)
	}
}

func TestPlanHistoryLeavesIncompleteTwoReaderDurationUnknown(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	size := "S"
	row := RetroDeliveryRow{Size: &size, historyReviews: []retroDeliveryReviewHistory{
		{round: 1, verdict: "fix", reviewer: "reader-a", session: "reviewers", requestID: "request-a", responseID: "response-a", requestedAt: now, reviewedAt: now.Add(10 * time.Minute)},
		{round: 1, verdict: "fix", reviewer: "reader-b", session: "reviewers", responseID: "response-b", reviewedAt: now.Add(15 * time.Minute)},
		{round: 2, verdict: "pass", reviewer: "reader-a", session: "reviewers", requestID: "request-next", responseID: "response-next", requestedAt: now.Add(30 * time.Minute), reviewedAt: now.Add(35 * time.Minute)},
		{round: 3, reviewer: "reader-a", session: "reviewers", requestID: "request-untyped", responseID: "response-untyped", requestedAt: now.Add(40 * time.Minute), reviewedAt: now.Add(45 * time.Minute)},
	}}
	seats := []plan.Seat{{Host: "host", Session: "reviewers", Handle: "reader-a"}, {Host: "host", Session: "reviewers", Handle: "reader-b"}}
	rows := planDeliveryHistory(row, "host", newPlanSeatIdentity("host", seats), nil, seats)
	verdicts := 0
	for _, history := range rows {
		if history.Kind == plan.Build {
			t.Errorf("missing build start became a duration sample: %#v", history)
		}
		if history.Kind == plan.Inspect && history.Round == 1 && !history.HoursUnknown {
			t.Errorf("one reader without request timing produced a complete round duration: %#v", history)
		}
		if history.Kind == plan.Inspect && history.Round == 3 && !history.HoursUnknown {
			t.Errorf("reply without a typed verdict produced a review duration: %#v", history)
		}
		if history.Kind == plan.Inspect && history.Round == 1 && history.Pass != nil {
			verdicts++
		}
		if history.Kind == plan.Repair && (!history.StartedAt.Equal(now.Add(15*time.Minute)) || !history.FinishedAt.Equal(now.Add(30*time.Minute))) {
			t.Errorf("repair does not start at the latest rejection: %#v", history)
		}
	}
	if verdicts != 2 {
		t.Fatalf("two reader outcomes = %d, rows=%#v", verdicts, rows)
	}
}

func TestPlanHistoryJoinsStructuredReviewVerdicts(t *testing.T) {
	state, created := modelHistoryFixture(t)
	state.HostID = "host"
	const task = "task-structured"
	if state.Tasks == nil {
		state.Tasks = map[string]Task{}
	}
	state.Tasks[task] = Task{ID: task, Aliases: []string{task}, Fact: Item{State: StateDone, UpdatedAt: created}}
	heads := []string{strings.Repeat("b", 40), strings.Repeat("c", 40)}
	for i, round := range []struct {
		requestID, responseID string
		requestAt, responseAt time.Time
		verdict               string
	}{
		{"request-structured-1", "response-structured-1", created.Add(60 * time.Minute), created.Add(70 * time.Minute), "changes_requested"},
		{"request-structured-2", "response-structured-2", created.Add(100 * time.Minute), created.Add(115 * time.Minute), "go"},
	} {
		requestKey := "models#" + round.requestID
		state.Messages[requestKey] = Message{
			Namespace: "models", Key: requestKey, Root: state.BaseRoot, ID: round.requestID,
			Session: "alpha", From: "alpha-1", To: []string{"alpha-lead"}, Kind: format.KindReviewRequest,
			Thread: "p2p/alpha-1__alpha-lead", Created: round.requestAt.Format(time.RFC3339Nano),
			Copies:  []MessageCopy{{Session: "alpha", Agents: []string{"alpha-1", "alpha-lead"}}},
			Context: map[string]any{"handoff": map[string]any{"commit": heads[i], "reviewer": "alpha-lead"}, "task_ref": task},
		}
		responseKey := "models#" + round.responseID
		state.Messages[responseKey] = Message{
			Namespace: "models", Key: responseKey, Root: state.BaseRoot, ID: round.responseID,
			Session: "alpha", From: "alpha-lead", To: []string{"alpha-1"}, Kind: format.KindReviewResponse,
			Thread: "p2p/alpha-1__alpha-lead", Refs: []string{round.requestID}, Created: round.responseAt.Format(time.RFC3339Nano),
			Copies:  []MessageCopy{{Session: "alpha", Agents: []string{"alpha-1", "alpha-lead"}}},
			Context: map[string]any{"review_verdict": map[string]any{"verdict": round.verdict, "commit": heads[i]}},
		}
	}
	unansweredKey := "models#request-structured-unanswered"
	state.Messages[unansweredKey] = Message{
		Namespace: "models", Key: unansweredKey, Root: state.BaseRoot, ID: "request-structured-unanswered",
		Session: "alpha", From: "alpha-1", To: []string{"alpha-lead"}, Kind: format.KindReviewRequest,
		Thread: "p2p/alpha-1__alpha-lead", Created: created.Add(80 * time.Minute).Format(time.RFC3339Nano),
		Copies:  []MessageCopy{{Session: "alpha", Agents: []string{"alpha-1", "alpha-lead"}}},
		Context: map[string]any{"handoff": map[string]any{"commit": strings.Repeat("d", 40), "reviewer": "alpha-lead"}, "task_ref": task},
	}
	delivery := modelHistoryDelivery(task, strings.Repeat("a", 40), "S")
	delivery["head"] = heads[1]
	modelHistoryEvent(t, &state, created, "delivery-structured", "alpha", "alpha-1", "handoff", 120, delivery, "task:"+task)

	rows := planHistory(state, Model{}, TaskActivityReport{}, nil, []plan.Seat{
		{Host: "host", Session: "alpha", Handle: "alpha-1"},
		{Host: "host", Session: "alpha", Handle: "alpha-lead"},
	}, created.Add(180*time.Minute))
	var durations, verdicts, repairs []plan.HistoryRow
	for _, row := range rows {
		switch {
		case row.Kind == plan.Inspect && !row.HoursUnknown:
			durations = append(durations, row)
		case row.Kind == plan.Inspect && row.Pass != nil:
			verdicts = append(verdicts, row)
		case row.Kind == plan.Repair:
			repairs = append(repairs, row)
		}
	}
	if len(durations) != 2 || len(verdicts) != 2 || len(repairs) != 1 {
		t.Fatalf("structured verdict history: durations=%d verdicts=%d repairs=%d rows=%#v", len(durations), len(verdicts), len(repairs), rows)
	}
	durationByRound := map[int]plan.HistoryRow{}
	for _, row := range durations {
		durationByRound[row.Round] = row
	}
	if durationByRound[1].Hours != 10.0/60.0 || durationByRound[3].Hours != 0.25 {
		t.Errorf("structured review durations = %#v", durations)
	}
	verdictByRound := map[int]plan.HistoryRow{}
	for _, row := range verdicts {
		verdictByRound[row.Round] = row
	}
	if verdictByRound[1].Pass == nil || *verdictByRound[1].Pass || verdictByRound[3].Pass == nil || !*verdictByRound[3].Pass {
		t.Errorf("structured review outcomes = %#v", verdicts)
	}
	if repairs[0].Hours != 10.0/60.0 || !repairs[0].StartedAt.Equal(created.Add(70*time.Minute)) || !repairs[0].FinishedAt.Equal(created.Add(80*time.Minute)) {
		t.Errorf("structured repair = %#v", repairs[0])
	}
}

func TestPlanHistoryDeduplicatesRedeliveredHandoff(t *testing.T) {
	state, created := modelHistoryFixture(t)
	state.HostID = "host"
	state.Facts = map[string]AliasFact{}
	const task = "task-redelivered"
	assignment := func(id string, at time.Time) {
		key := state.BaseRoot + "#" + id
		state.Messages[key] = Message{
			Namespace: "models", Root: state.BaseRoot, Key: key, ID: id,
			Kind: format.KindTodo, Thread: format.DispatchThreadID(task), Session: "alpha", From: "alpha-lead", To: []string{"alpha-1"},
			Created: at.Format(time.RFC3339Nano), Context: map[string]any{"task_ref": task},
		}
	}
	assignment("assignment-redelivered-1", created)
	requestKey := state.BaseRoot + "#request-redelivered"
	state.Messages[requestKey] = Message{
		Namespace: "models", Root: state.BaseRoot, Key: requestKey, ID: "request-redelivered",
		Kind: format.KindReviewRequest, Thread: "p2p/alpha-1__alpha-lead", Session: "alpha", From: "alpha-1", To: []string{"alpha-lead"},
		Created: created.Add(60 * time.Minute).Format(time.RFC3339Nano), Context: map[string]any{"task_ref": task},
	}
	modelHistoryEvent(t, &state, created, "response-redelivered", "alpha", "alpha-lead", format.KindReviewResponse, 70, map[string]any{"task": task})
	responseKey := state.BaseRoot + "#response-redelivered"
	response := state.Messages[responseKey]
	response.Thread, response.To, response.Refs = "p2p/alpha-1__alpha-lead", []string{"alpha-1"}, []string{"request-redelivered"}
	state.Messages[responseKey] = response
	sha := strings.Repeat("d", 40)
	for _, delivery := range []struct {
		id     string
		minute int
	}{{"delivery-redelivered-1", 120}, {"delivery-redelivered-duplicate", 121}} {
		modelHistoryEvent(t, &state, created, delivery.id, "alpha", "alpha-1", "handoff", delivery.minute, modelHistoryDelivery(task, sha, "S"), "task:"+task)
	}
	assignment("assignment-redelivered-2", created.Add(130*time.Minute))
	modelHistoryEvent(t, &state, created, "delivery-redelivered-reassigned", "alpha", "alpha-1", "handoff", 140, modelHistoryDelivery(task, sha, "S"), "task:"+task)

	rows := planHistory(state, Model{}, TaskActivityReport{}, nil, []plan.Seat{{Host: "host", Session: "alpha", Handle: "alpha-1"}}, created.Add(180*time.Minute))
	var builds []plan.HistoryRow
	for _, row := range rows {
		if row.Kind == plan.Build {
			builds = append(builds, row)
		}
	}
	if len(builds) != 2 {
		t.Fatalf("redelivered handoff builds = %d, want duplicate once plus reassignment once: %#v", len(builds), rows)
	}
	if builds[0].Hours != 10.0/60.0 || !builds[0].StartedAt.Equal(created.Add(130*time.Minute)) || builds[1].Hours != 1 || !builds[1].StartedAt.Equal(created) {
		t.Fatalf("redelivered handoff intervals = %#v", builds)
	}
}

func TestPlanHistoryBoundsNewestCompletions(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	activity := TaskActivityReport{History: make([]HistoryTaskActivity, planHistoryLimit+1)}
	for i := range activity.History {
		started := now.Add(-24*time.Hour - time.Duration(i)*time.Second)
		seconds := 60.0
		activity.History[i] = HistoryTaskActivity{
			CardID: "card", Exclusive: true, StartedAt: &started,
			CompletedAt: now.Add(-time.Duration(i) * time.Second), ActiveSeconds: &seconds,
		}
	}
	rows := planHistory(Snapshot{HostID: "host"}, Model{}, activity, nil, nil, now)
	if len(rows) != planHistoryLimit {
		t.Fatalf("history = %d, want %d", len(rows), planHistoryLimit)
	}
	if !rows[0].FinishedAt.Equal(now) || !rows[len(rows)-1].FinishedAt.Equal(now.Add(-(planHistoryLimit-1)*time.Second)) {
		t.Fatalf("history bounds = %s .. %s", rows[0].FinishedAt, rows[len(rows)-1].FinishedAt)
	}
}

func TestPlanCardStageKeepsUnknownBlocker(t *testing.T) {
	stage, blocked, _ := planCardStage(Card{ID: "blocked", Stage: StageBlocked})
	if stage != plan.Ready || !blocked {
		t.Fatalf("stage = %q blocked=%v", stage, blocked)
	}
}

func TestPlanDeliveryHistoryReviewerFeedsRejectionEstimate(t *testing.T) {
	state, created := modelHistoryFixture(t)
	state.HostID = "host"
	sha := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	modelHistoryEvent(t, &state, created, "d-plan", "alpha", "alpha-1", "handoff", 30, modelHistoryDelivery("t-plan", sha, "S"), "task:t-plan")
	modelHistoryEvent(t, &state, created, "r-plan", "alpha", "agy", "review_response", 31, modelHistoryReview("t-plan", "pass", 1, false), "task:t-plan")
	retroDeliveryAddGitHub(t, &state, created, []CommitChecks{{Repository: "octo-org/demo", SHA: sha, Verdict: "SUCCESS"}})
	state.Input.Results = append(state.Input.Results, NamedResult{Result: Result{Items: []Item{{Ref: Ref{Kind: RefForge, ID: "octo-org/demo#1"}}}}})
	until := created.Add(90 * time.Minute)
	builder := plan.Seat{Host: "host", Session: "alpha", Handle: "alpha-1", Workers: 1}
	reviewer := plan.Seat{Host: "host", Session: "reviewers", Handle: "agy", Workers: 1}
	seats := []plan.Seat{builder, reviewer}
	rows := planHistory(state, Model{}, TaskActivityReport{}, nil, seats, until)
	wantReviewer := "host/reviewers/agy"
	gotReviewer := ""
	for _, row := range rows {
		if row.Kind == plan.Inspect {
			gotReviewer = row.Reviewer
		}
	}
	if gotReviewer != wantReviewer {
		t.Errorf("delivery reviewer = %q, want %q", gotReviewer, wantReviewer)
	}
	// Make the project fallback nonzero so the expected zero can come only
	// from the delivery review joined to this reviewer seat.
	failed := false
	rows = append(rows, plan.HistoryRow{Kind: plan.Inspect, Reviewer: "host/reviewers/other", Size: plan.Small, HoursUnknown: true, Pass: &failed})
	computed := plan.Compute(plan.World{
		Project: "project", Host: "host", Now: until, Generation: 1,
		Items: []plan.Item{{ID: "review", Stage: plan.Review, Holder: "host/alpha/alpha-1", Authors: []string{"host/alpha/alpha-1"}, Class: plan.Small, Since: created}},
		Seats: seats, History: rows,
	})
	for _, move := range computed.Moves {
		if move.Verb != plan.Inspect || move.Seat != wantReviewer {
			continue
		}
		rate, ok := move.Because.Numbers["reviewer_rejection_rate"]
		if ok && rate == 0 {
			return
		}
	}
	t.Fatalf("delivery review did not supply the reviewer's rejection estimate: %#v", computed.Moves)
}

func TestPlanWorldProjectsPublishedStagesNamesAndLiveSeats(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	const head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	pr := func(number int, title string, extra ...Evidence) Item {
		ref, _ := GitHubRepoRef("acme/app", number)
		return Item{
			Source: "github", Ref: ref, Title: title, State: StateActive, Structural: true,
			Owner: Owner{Kind: OwnerAgent, Handle: "builder"},
			Evidence: append([]Evidence{
				{Field: "type", Value: ForgePullRequest},
				{Field: "reviewDecision", Value: "REVIEW_REQUIRED"},
				{Field: "createdAt", At: now.Add(-time.Hour)},
			}, extra...),
		}
	}
	building := pr(41, "Build the collector", Evidence{Field: "isDraft", Value: "true"})
	review := pr(42, "Review the collector")
	rework := pr(43, "Repair the collector", Evidence{Field: "headRefOid", Value: head})
	approved := pr(44, "Merge the collector")
	approved.Evidence[1].Value = "APPROVED"

	state := Snapshot{
		BaseRoot: t.TempDir(), HostID: "host", Generation: 1, PublishedAt: now,
		Tasks: map[string]Task{}, Facts: map[string]AliasFact{}, Usage: &UsageView{},
		Messages: map[string]Message{
			"s1#request": {
				Key: "s1#request", Namespace: "s1", ID: "request", Kind: format.KindReviewRequest,
				From: "builder", To: []string{"reviewer"}, Thread: "p2p/builder__reviewer",
				Subject: "Review #43", Created: now.Add(-30 * time.Minute).Format(time.RFC3339),
				Copies:  []MessageCopy{{Session: "s1", Agents: []string{"builder", "reviewer"}}},
				Context: map[string]any{boardcontract.HandoffKey: map[string]any{"commit": head, "reviewer": "reviewer", "pull_request": "https://github.com/acme/app/pull/43"}},
			},
			"s1#response": {
				Key: "s1#response", Namespace: "s1", ID: "response", Kind: format.KindReviewResponse,
				From: "reviewer", To: []string{"builder"}, Thread: "p2p/builder__reviewer", Refs: []string{"request"},
				Created: now.Add(-20 * time.Minute).Format(time.RFC3339),
				Copies:  []MessageCopy{{Session: "s1", Agents: []string{"builder", "reviewer"}}},
				Context: map[string]any{boardcontract.ReviewVerdictKey: map[string]any{"verdict": boardcontract.ReviewVerdictChangesRequested, "commit": head}},
			},
		},
	}
	addBead := func(target *Snapshot, id string, beadState State, blocked bool) {
		ref, _ := Bead(id)
		alias := "beads:/work/.beads:" + id
		fact := Item{
			Source: "beads", Namespace: "/work/.beads", Ref: ref, Title: id + " title",
			State: beadState, Structural: true, Reason: Reason{Field: "status", Since: now.Add(-time.Hour)},
		}
		if blocked {
			fact.Evidence = []Evidence{{Field: "open_blocker", Value: "missing-dependency"}}
		}
		target.Tasks["task-"+id] = Task{ID: "task-" + id, Title: id + " title", Authority: alias, Aliases: []string{alias}}
		target.Facts[alias] = AliasFact{Alias: alias, Fact: fact, ObservedAt: now}
	}
	addBead(&state, "demo-ready", StateQueued, false)
	addBead(&state, "demo-blocked", StateBlocked, true)
	state.Input.Results = []NamedResult{
		{Name: "amq", Result: Result{
			Status: StatusOK, ObservedAt: now,
			Roster: []RosterEntry{
				{Session: "s1", Handle: "builder", Role: "release", ValidHandle: true, PresenceSource: "notifier_live"},
				{Session: "s1", Handle: "reviewer", ValidHandle: true},
				{Session: "s1", Handle: "person", Human: true, ValidHandle: true, PresenceSource: "notifier_live"},
			},
			AMQ: &AMQContext{
				Sessions:      []SessionInfo{{Name: "s1"}},
				Conversations: []Conversation{{Session: "s1", Handle: "reviewer", State: "ready"}},
			},
		}},
		{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: []Item{building, review, rework, approved}}},
	}
	fresh := Freshness{Generation: 1, At: now, Machine: MachineLoad{At: now, Load1: 1, LoadKnown: true, Cores: 4}}
	world, err := state.PlanWorld(DefaultConfig(), fresh)
	if err != nil {
		t.Fatal(err)
	}
	items := map[string]plan.Item{}
	for _, item := range world.Items {
		items[item.ID] = item
	}
	wantStages := map[string]plan.Stage{
		"#41": plan.Building, "#42": plan.Review, "#43": plan.Rework, "#44": plan.Merge,
		"demo-ready": plan.Ready, "demo-blocked": plan.Ready,
	}
	if len(items) != len(wantStages) {
		t.Fatalf("items = %#v, want %d public names", world.Items, len(wantStages))
	}
	for id, want := range wantStages {
		item, ok := items[id]
		if !ok || item.Stage != want {
			t.Errorf("item %q = %#v, want stage %q; all items: %#v", id, item, want, world.Items)
		}
	}
	if got := items["#41"].Holder; got != "host/s1/builder" {
		t.Errorf("holder = %q, want the unambiguous roster identity", got)
	}
	if got := items["demo-blocked"].Blockers; len(got) != 1 || got[0] != "missing-dependency" {
		t.Errorf("blockers = %v", got)
	}
	seats := map[string]plan.Seat{}
	for _, seat := range world.Seats {
		seats[plan.SeatID(seat.Host, seat.Session, seat.Handle)] = seat
	}
	if got := seats["host/s1/builder"].Workers; got != 1 {
		t.Errorf("live builder workers = %d, want 1", got)
	}
	if got := seats["host/s1/builder"].Role; got != "release" {
		t.Errorf("builder role = %q", got)
	}
	if got := seats["host/s1/reviewer"].Workers; got != 0 {
		t.Errorf("recorded-ready reviewer workers = %d, want 0 without a live process", got)
	}
	if _, found := seats["host/s1/person"]; found {
		t.Error("a roster human became an agent seat")
	}

	cloneState := func() Snapshot {
		cloned := state
		cloned.Tasks = maps.Clone(state.Tasks)
		cloned.Facts = maps.Clone(state.Facts)
		cloned.Input.Results = slices.Clone(state.Input.Results)
		cloned.Input.Results[0].Result.Roster = slices.Clone(state.Input.Results[0].Result.Roster)
		cloned.Input.Results[1].Result.Items = slices.Clone(state.Input.Results[1].Result.Items)
		return cloned
	}
	linkBead := func(item Item, id string) Item {
		ref, _ := Bead(id)
		item.Relations = []Relation{{Kind: RelationSameWork, To: ref, Basis: "regression"}}
		return item
	}
	worldByID := func(t *testing.T, world plan.World) map[string]plan.Item {
		t.Helper()
		out := map[string]plan.Item{}
		for _, item := range world.Items {
			out[item.ID] = item
		}
		return out
	}

	// Regression for kd4u1: a bead assigned to user without the human label was offered to a builder.
	t.Run("a queued bead assigned to the owner waits for the owner", func(t *testing.T) {
		cloned := cloneState()
		cloned.Messages = nil
		cloned.Input.Results[1].Result.Items = nil
		alias := cloned.Tasks["task-demo-ready"].Authority
		fact := cloned.Facts[alias]
		fact.Fact.Owner = Owner{Kind: OwnerHuman, Display: "user"}
		fact.Fact.Reason.Field = "assignee"
		cloned.Facts[alias] = fact
		world, err := cloned.PlanWorld(DefaultConfig(), fresh)
		if err != nil {
			t.Fatal(err)
		}
		moves := plan.Explain(world, "demo-ready")
		if len(moves) != 1 || moves[0].Verb != plan.Wait || moves[0].Because.WaitFor != "the owner" {
			t.Fatalf("owner assignment = %+v, want one wait for the owner", moves)
		}
	})

	t.Run("closed pull requests never name an open card", func(t *testing.T) {
		cloned := cloneState()
		addBead(&cloned, "demo-closed-pr", StateQueued, false)
		addBead(&cloned, "demo-open-pr", StateQueued, false)
		closed := pr(44, "Merged pull request")
		closed.State = StateDone
		closedOpen := pr(45, "Closed pull request")
		closedOpen.State = StateDone
		open := pr(46, "Open pull request")
		cloned.Input.Results[1].Result.Items = append(cloned.Input.Results[1].Result.Items,
			linkBead(closed, "demo-closed-pr"),
			linkBead(closedOpen, "demo-open-pr"), linkBead(open, "demo-open-pr"))
		world, err := cloned.PlanWorld(DefaultConfig(), fresh)
		if err != nil {
			t.Fatal(err)
		}
		items := worldByID(t, world)
		if _, found := items["#44"]; found {
			t.Error("a merged pull request named its open bead")
		}
		if _, found := items["#45"]; found {
			t.Error("a closed pull request won over the open pull request")
		}
		if _, found := items["demo-closed-pr"]; !found {
			t.Errorf("closed-pull card has no bead fallback: %#v", world.Items)
		}
		if _, found := items["#46"]; !found {
			t.Errorf("open pull request did not name its card: %#v", world.Items)
		}
	})

	t.Run("backlog is neither ready nor blocked", func(t *testing.T) {
		cloned := cloneState()
		addBead(&cloned, "demo-backlog", StateOpenUnowned, false)
		world, err := cloned.PlanWorld(DefaultConfig(), fresh)
		if err != nil {
			t.Fatal(err)
		}
		if got := worldByID(t, world)["demo-backlog"].Stage; got != plan.Backlog {
			t.Fatalf("backlog stage = %q, want %q", got, plan.Backlog)
		}
		computed := plan.Compute(world)
		stage := computed.Stages[0]
		if stage.Ready != 1 || stage.Blocked != 1 || stage.Backlog != 1 {
			t.Fatalf("build counts = ready %d blocked %d backlog %d: %#v", stage.Ready, stage.Blocked, stage.Backlog, computed.Stages)
		}
		if !strings.Contains(stage.Takers(), "1 ready, 1 blocked, 1 backlog") || !strings.Contains(computed.Constraint, "1 ready, 1 blocked, 1 backlog") {
			t.Fatalf("backlog counts are hidden: takers=%q constraint=%q", stage.Takers(), computed.Constraint)
		}
		for _, move := range computed.Moves {
			if move.Item == "demo-backlog" && move.Verb != plan.Wait {
				t.Fatalf("backlog received work: %#v", move)
			}
		}
	})

	t.Run("holders use the one live matching seat or stay unknown", func(t *testing.T) {
		cloned := cloneState()
		cloned.Input.Results[0].Result.Roster = append(cloned.Input.Results[0].Result.Roster,
			RosterEntry{Session: "s2", Handle: "builder", ValidHandle: true},
			RosterEntry{Session: "s2", Handle: "reviewer", ValidHandle: true})
		unheld := pr(47, "No live holder", Evidence{Field: "isDraft", Value: "true"})
		unheld.Owner = Owner{Kind: OwnerAgent, Handle: "reviewer"}
		cloned.Input.Results[1].Result.Items = append(cloned.Input.Results[1].Result.Items, unheld)
		world, err := cloned.PlanWorld(DefaultConfig(), fresh)
		if err != nil {
			t.Fatal(err)
		}
		items := worldByID(t, world)
		if got := items["#41"].Holder; got != "host/s1/builder" || items["#41"].HolderUnknown {
			t.Errorf("one live builder did not hold the card: %#v", items["#41"])
		}
		if got := items["#47"]; got.Holder != "" || !got.HolderUnknown {
			t.Errorf("offline duplicate holders were not disclosed: %#v", got)
		}
		if got, want := items["#42"].Authors, []string{"host/s1/builder", "host/s2/builder"}; !slices.Equal(got, want) {
			t.Errorf("session-less duplicate authors = %v, want every matching seat %v", got, want)
		}
		for _, move := range plan.Compute(world).Moves {
			if move.Item == "#42" && move.Verb == plan.Inspect && strings.HasSuffix(move.Seat, "/builder") {
				t.Errorf("a duplicate-handle author could review their own work: %#v", move)
			}
		}
		found := false
		for _, unknown := range plan.Compute(world).Unknown {
			found = found || unknown.Field == "holder" && unknown.Item == "#47"
		}
		if !found {
			t.Error("the unresolved holder is absent from plan unknowns")
		}
	})

	t.Run("review without a known author says so", func(t *testing.T) {
		cloned := cloneState()
		unknownAuthor := pr(48, "Unknown author")
		unknownAuthor.Owner = Owner{Kind: OwnerUnmapped, Handle: "outside"}
		cloned.Input.Results[1].Result.Items = append(cloned.Input.Results[1].Result.Items, unknownAuthor)
		world, err := cloned.PlanWorld(DefaultConfig(), fresh)
		if err != nil {
			t.Fatal(err)
		}
		if got := worldByID(t, world)["#48"]; len(got.Authors) != 0 {
			t.Fatalf("unknown author became known: %#v", got.Authors)
		}
		found := false
		for _, unknown := range plan.Compute(world).Unknown {
			found = found || unknown.Field == "author" && unknown.Item == "#48" && unknown.Effect == "check that the reviewer did not build it"
		}
		if !found {
			t.Error("the unknown PR author is absent from plan unknowns")
		}
	})
}

func TestPlanWorldDisclosesMissingUsageAndMachine(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	state := Snapshot{
		BaseRoot: t.TempDir(), HostID: "host", Generation: 1, PublishedAt: now,
		Input: Input{Now: now, Config: DefaultConfig(), Results: []NamedResult{{Name: "amq", Result: Result{
			Status: StatusOK, ObservedAt: now,
			Roster: []RosterEntry{{Session: "s1", Handle: "reader", ValidHandle: true, Counted: true, PresenceSource: "notifier_live", LastReadAt: now}},
			AMQ:    &AMQContext{Sessions: []SessionInfo{{Name: "s1"}}},
		}}}},
	}
	world, err := state.PlanWorld(DefaultConfig(), Freshness{Generation: 1, At: now})
	if err != nil {
		t.Fatal(err)
	}
	computed := plan.Compute(world)
	fields := map[string]bool{}
	for _, unknown := range computed.Unknown {
		fields[unknown.Field] = true
	}
	for _, field := range []string{"usage", "machine.host"} {
		if !fields[field] {
			t.Errorf("empty publication hides %q: seats %#v unknown %#v", field, world.Seats, computed.Unknown)
		}
	}
}
