package board

import (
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
	model := Model{Columns: []ColumnView{{Cards: []Card{
		{ID: "build", Title: "build", Stage: StageInProgress, Owners: []Owner{{Kind: OwnerAgent, Session: "s1", Handle: "builder"}}},
		{ID: "review", Title: "review", Stage: StageInReview, ReviewVerdicts: []ReviewVerdict{
			{Verdict: "go", Seat: Participant{Session: "s1", Handle: "reviewer"}},
			{Verdict: "go", Historical: true, Seat: Participant{Session: "s1", Handle: "old"}},
		}},
		{ID: "rework", Title: "rework", Stage: StageInReview, ReviewVerdicts: []ReviewVerdict{{Verdict: "no_go", Seat: Participant{Session: "s1", Handle: "reviewer"}}}},
		{ID: "shipped", Stage: StageShipped},
	}}}}
	activity := TaskActivityReport{Active: []ActiveTaskActivity{
		{CardID: "build", Stage: "doing", StartedAt: &started, Owners: []TaskOwner{{Kind: "agent", Session: "s1", Handle: "builder"}}},
		{CardID: "review", Stage: "in_review", Owners: []TaskOwner{{Kind: "agent", Session: "s1", Handle: "reviewer"}}},
	}}
	seats := []plan.Seat{{Host: "host", Session: "s1", Handle: "builder"}, {Host: "host", Session: "s1", Handle: "reviewer"}}
	items, _ := planItems(Snapshot{HostID: "host"}, model, activity, seats, now)
	if len(items) != 3 {
		t.Fatalf("items = %d, want 3: %+v", len(items), items)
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
	if got := byID["review"].Read; len(got) != 1 || got[0] != "host/s1/reviewer" {
		t.Errorf("review read = %v", got)
	}
	if got := byID["review"].Working; len(got) != 1 || got[0] != "host/s1/reviewer" {
		t.Errorf("active reviewer working = %v", got)
	}
	if got := byID["rework"].Stage; got != plan.Rework {
		t.Errorf("negative verdict stage = %q, want rework", got)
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
	addBead := func(id string, beadState State, blocked bool) {
		ref, _ := Bead(id)
		alias := "beads:/work/.beads:" + id
		fact := Item{
			Source: "beads", Namespace: "/work/.beads", Ref: ref, Title: id + " title",
			State: beadState, Structural: true, Reason: Reason{Field: "status", Since: now.Add(-time.Hour)},
		}
		if blocked {
			fact.Evidence = []Evidence{{Field: "open_blocker", Value: "missing-dependency"}}
		}
		state.Tasks["task-"+id] = Task{ID: "task-" + id, Title: id + " title", Authority: alias, Aliases: []string{alias}}
		state.Facts[alias] = AliasFact{Alias: alias, Fact: fact, ObservedAt: now}
	}
	addBead("demo-ready", StateQueued, false)
	addBead("demo-blocked", StateBlocked, true)
	state.Input.Results = []NamedResult{
		{Name: "amq", Result: Result{
			Status: StatusOK, ObservedAt: now,
			Roster: []RosterEntry{
				{Session: "s1", Handle: "builder", ValidHandle: true, PresenceSource: "notifier_live"},
				{Session: "s1", Handle: "reviewer", ValidHandle: true},
				{Session: "s1", Handle: "person", Human: true, ValidHandle: true, PresenceSource: "notifier_live"},
			},
			AMQ: &AMQContext{
				Sessions:      []SessionInfo{{Name: "s1"}},
				Conversations: []Conversation{{Session: "s1", Handle: "reviewer", State: "ready"}},
			},
		}},
		{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: []Item{building, review, rework}}},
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
		"#41": plan.Building, "#42": plan.Review, "#43": plan.Rework,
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
	if got := seats["host/s1/reviewer"].Workers; got != 0 {
		t.Errorf("recorded-ready reviewer workers = %d, want 0 without a live process", got)
	}
	if _, found := seats["host/s1/person"]; found {
		t.Error("a roster human became an agent seat")
	}
}

func TestPlanWorldDisclosesMissingUsageAndMachine(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	state := Snapshot{BaseRoot: t.TempDir(), HostID: "host", Generation: 1, PublishedAt: now}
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
			t.Errorf("empty publication hides %q: %#v", field, computed.Unknown)
		}
	}
}
