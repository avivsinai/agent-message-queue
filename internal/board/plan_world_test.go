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
		{ID: "ready", Title: "ready", Stage: StageReady, Owners: []Owner{{Kind: OwnerAgent, Session: "s1", Handle: "builder"}}},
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
	items, _ := planItems(Snapshot{HostID: "host"}, model, activity, seats, now)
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
				ReviewVerdicts: []ReviewVerdict{{Verdict: "go", Seat: Participant{Session: "s1", Handle: "reviewer1"}}},
			}}}}, openWork: tc.openWork}
			seats := []plan.Seat{
				{Host: "host", Session: "s1", Handle: "builder"},
				{Host: "host", Session: "s1", Handle: "reviewer1"},
				{Host: "host", Session: "s1", Handle: "reviewer2"},
			}
			items, _ := planItems(Snapshot{HostID: "host"}, model, tc.activity, seats, now)
			if len(items) != 1 {
				t.Fatalf("items = %+v", items)
			}
			if items[0].Stage != plan.Review || items[0].Reviews != 2 {
				t.Fatalf("one GO with another reader outstanding = stage %q reviews %d, want review/2; item=%+v", items[0].Stage, items[0].Reviews, items[0])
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
				{Session: "s1", Handle: "builder", ValidHandle: true, PresenceSource: "notifier_live"},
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
