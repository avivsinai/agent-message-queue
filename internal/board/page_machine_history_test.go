package board

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

func completeHistoryPass(now time.Time) *edge.HistoryPass {
	return &edge.HistoryPass{State: "complete", StartedAt: now.Add(-time.Second), FinishedAt: now, ErrorCodes: []string{}}
}

func TestProjectMachineHistoryWindowsAndSafeGrouping(t *testing.T) {
	now := time.Date(2026, time.December, 9, 14, 34, 56, 0, time.FixedZone("test", 2*60*60))
	hour := now.UTC().Truncate(time.Hour)
	recorded, subagent := 3.5, 0.25
	firstCwd := "/test/root/team/project"
	secondCwd := `C:\test\other\project`
	nativeRoot, nativeOther := "native-root-private", "native-other-private"
	merge := usage.HistoryMerge{
		Stats: usage.HistoryMergeStats{Revision: 17, CacheHit: true},
		Buckets: []usage.HistoryBucket{
			{Time: hour, Model: "claude-test-model", Cwd: firstCwd, Session: nativeRoot, Harness: "claude",
				Counts: usage.Counts{In: 1000, Out: 200, CacheRead: 300, CacheWrite: 50, CacheWrite1h: 25, Cost: &recorded}, CostKind: usage.ListPrice},
			{Time: hour, Model: "claude-test-model", Cwd: firstCwd, Session: nativeRoot, Harness: "claude", Subagent: true,
				Counts: usage.Counts{In: 20, Out: 5, CacheRead: 40, CacheWrite: 10, CacheWrite1h: 5, Cost: &subagent}, CostKind: usage.ListPrice},
			{Time: hour.Add(-5 * time.Hour), Model: "unregistered-model", Cwd: secondCwd, Session: nativeOther, Harness: "pi",
				Counts: usage.Counts{In: 4, Out: 2, CacheRead: 30, CacheWrite: 12, CacheWrite1h: 8, Unpriced: 48}},
			{Time: hour.Add(-6 * time.Hour), Model: "claude-test-model", Cwd: firstCwd, Session: nativeRoot, Harness: "claude",
				Counts: usage.Counts{In: 10, Out: 1, CacheRead: 10, CacheWrite: 3, Unpriced: 24}},
			{Time: hour.Add(time.Hour), Model: "future-model", Harness: "pi", Counts: usage.Counts{In: 900}},
		},
	}
	mapping := usage.Mapping{usage.SessionRef{Harness: "claude", ID: nativeRoot}: {Session: "board-session", Handle: "worker"}}
	recent := projectMachineHistory(merge, completeHistoryPass(now), now, "5h", mapping, TeamView{}, firstCwd, testLabelKey)
	if got, want := *recent.TokenTotal, (MachineTokens{Input: 1024, Output: 207, CacheRead: 370, CacheWrite: 72, Fresh: 1303, Total: 1673}); got != want {
		t.Fatalf("5h tokens = %+v, want %+v", got, want)
	}
	if len(recent.Models) != 2 || recent.Models[0].CostUSD == nil || *recent.Models[0].CostUSD != 3.75 {
		t.Fatalf("model ordering or cost = %+v", recent.Models)
	}
	if recent.Models[0].CostKind != "list_price_equivalent" || recent.Models[1].CostKind != "unpriced" {
		t.Fatalf("model cost kinds = %+v", recent.Models)
	}
	if len(recent.Seats) != 1 || recent.Seats[0].Handle != "worker" || recent.Seats[0].Session != "board-session" {
		t.Fatalf("seat attribution = %+v", recent.Seats)
	}
	seat := recent.Seats[0]
	if seat.CostUSD == nil || *seat.CostUSD != 3.75 || !seat.Subagent.Recorded || seat.Subagent.CostUSD == nil || *seat.Subagent.CostUSD != 0.25 {
		t.Fatalf("subagent share is not inside the seat total: %+v", seat)
	}
	if seat.Subagent.Tokens.Total != 75 {
		t.Fatalf("subagent tokens = %+v", seat.Subagent)
	}
	if len(recent.Other) != 1 || len(recent.Other[0].Harness) != 1 || recent.Other[0].Harness[0] != "pi" {
		t.Fatalf("other-session grouping = %+v", recent.Other)
	}
	if recent.Other[0].Tokens.Total != 48 || recent.Other[0].Label == nativeOther {
		t.Fatalf("native session leaked or other tokens are wrong: %+v", recent.Other[0])
	}
	if len(recent.Projects) != 2 {
		t.Fatalf("projects = %+v", recent.Projects)
	}
	expectedProjects := map[string]MachineHistoryProject{}
	for _, cwd := range []string{firstCwd, secondCwd} {
		digest := keyedLabel(testLabelKey, "machine-history-project", "project", cwd)
		expectedProjects["p-"+digest[:16]] = MachineHistoryProject{ID: "p-" + digest[:16], Label: "project (" + digest[:6] + ")"}
	}
	for _, project := range recent.Projects {
		expected, ok := expectedProjects[project.ID]
		if !ok || project.Label != expected.Label {
			t.Fatalf("history project lost its keyed domain: %+v", project)
		}
	}
	encoded, err := json.Marshal(recent)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{firstCwd, secondCwd, nativeRoot, nativeOther, "/test/root/team", `C:\test\other`} {
		if strings.Contains(string(encoded), private) {
			t.Fatalf("history JSON leaks %q", private)
		}
	}
	if len(recent.Hourly) != 2 || !recent.Hourly[len(recent.Hourly)-1].Current || !recent.Hourly[len(recent.Hourly)-1].Partial {
		t.Fatalf("UTC-hour boundaries = %+v", recent.Hourly)
	}
	if got := recent.From.Format(time.RFC3339); got != "2026-12-09T07:00:00Z" {
		t.Fatalf("window start = %s", got)
	}
	if recent.CostUSD == nil || *recent.CostUSD != 3.75 || recent.CostKind != "list_price_equivalent" {
		t.Fatalf("machine cost = %+v + %v", recent.CostUSD, recent.CostKind)
	}
	if recent.State != "partial" || recent.IndexRevision != 17 {
		t.Fatalf("current-hour state = %q, revision = %d", recent.State, recent.IndexRevision)
	}

	everyMerge := merge
	everyMerge.Buckets = everyMerge.Buckets[:len(everyMerge.Buckets)-1] // The future row is outside finite windows, not part of the totals fixture.
	everything := projectMachineHistory(everyMerge, completeHistoryPass(now), now, "all", mapping, TeamView{}, firstCwd, testLabelKey)
	if everything.TokenTotal.Input != 1034 || everything.TokenTotal.Fresh != 1317 || everything.TokenTotal.Total != 1697 {
		t.Fatalf("all-time totals = %+v", everything.TokenTotal)
	}
	if everything.UnpricedTokens == nil || *everything.UnpricedTokens != 72 {
		t.Fatalf("unpriced all-time tokens = %d", everything.UnpricedTokens)
	}
	if got := everything.From.Format(time.RFC3339); got != "2026-12-09T06:00:00Z" {
		t.Fatalf("all-time lower bound = %s", got)
	}
	if everything.Other[0].CostUSD != nil {
		t.Fatal("unpriced response acquired a zero dollar value")
	}
}

func TestProjectMachineHistoryRetainsCapacityStateAndArrays(t *testing.T) {
	now := time.Date(2026, time.December, 9, 12, 30, 0, 0, time.UTC)
	merge := usage.HistoryMerge{Stats: usage.HistoryMergeStats{Revision: 8, Pending: true, More: true, Full: true, UnindexedFiles: 3, CacheHit: true}}
	got := projectMachineHistory(merge, &edge.HistoryPass{State: "partial", More: true, StartedAt: now.Add(-time.Second), FinishedAt: now, ErrorCodes: []string{}}, now, "7d", nil, TeamView{}, "", testLabelKey)
	if got.State != "partial" || got.State == "last complete" || !got.Full || got.UnindexedFiles != 3 || got.IndexRevision != 8 {
		t.Fatalf("capacity state = %+v", got)
	}
	partialRead := projectMachineHistory(merge, &edge.HistoryPass{State: "partial", More: true, ErrorCodes: []string{"cache_read"}}, now, "7d", nil, TeamView{}, "", testLabelKey)
	if partialRead.State != "partial" {
		t.Fatalf("a partial source read became a failed pass: %q", partialRead.State)
	}
	for _, code := range []string{"history_full", "history_pending"} {
		if !containsString(got.ErrorCodes, code) {
			t.Fatalf("capacity codes = %v", got.ErrorCodes)
		}
	}
	if got.Hourly == nil || got.Models == nil || got.Seats == nil || got.Projects == nil || got.Other == nil || got.Teams == nil || got.OtherOnMachine.Projects == nil || got.ErrorCodes == nil || got.Pass.ErrorCodes == nil {
		t.Fatal("disabled or empty history must allocate every collection")
	}
	collecting := projectMachineHistory(usage.HistoryMerge{Stats: usage.HistoryMergeStats{Pending: true}}, nil, now, "5h", nil, TeamView{}, "", testLabelKey)
	if collecting.State != "pending" || collecting.TokenTotal != nil || collecting.CostUSD != nil || collecting.UnpricedTokens != nil {
		t.Fatalf("pending cache miss = %+v", collecting)
	}
}

func TestProjectMachineHistoryGroupsTailAndKeepsExplicitZero(t *testing.T) {
	now := time.Date(2026, time.December, 9, 12, 30, 0, 0, time.UTC)
	costs := make([]float64, 22)
	buckets := make([]usage.HistoryBucket, 0, len(costs))
	for i := range costs {
		costs[i] = float64(i + 1)
		buckets = append(buckets, usage.HistoryBucket{Time: now, Model: "model-" + strconv.Itoa(i), Harness: "pi", Counts: usage.Counts{In: 1, Cost: &costs[i], Unpriced: 1}})
	}
	got := projectMachineHistory(usage.HistoryMerge{Buckets: buckets}, completeHistoryPass(now), now, "all", nil, TeamView{}, "", testLabelKey)
	if len(got.Models) != machineHistoryModelLimit+1 {
		t.Fatalf("model rows = %d", len(got.Models))
	}
	other := got.Models[len(got.Models)-1]
	if !other.Other || other.Tokens.Input != 2 || other.CostUSD == nil || *other.CostUSD != 3 || other.Unpriced != 2 {
		t.Fatalf("model tail did not reconcile: %+v", other)
	}
	freeCost := 0.0
	free := projectMachineHistory(usage.HistoryMerge{Buckets: []usage.HistoryBucket{{Time: now, Model: "reported-free", Harness: "pi", Counts: usage.Counts{Cost: &freeCost}, CostKind: usage.ListPrice}}}, completeHistoryPass(now), now, "all", nil, TeamView{}, "", testLabelKey).Models[0]
	if free.Model != "reported-free" || free.CostUSD == nil || *free.CostUSD != 0 || free.CostKind != "list_price_equivalent" {
		t.Fatalf("recorded zero became unknown or estimated: %+v", free)
	}
}

func TestProjectMachineHistoryUsesSharedTeamMetadata(t *testing.T) {
	model, doc := machineHistoryFixtureModel(t)
	before := machineHistoryFields(model)
	var red, blue MachineHistorySeat
	for _, seat := range before.Seats {
		switch seat.Handle {
		case "red-seat":
			red = seat
		case "blue-seat":
			blue = seat
		}
	}
	model.Dir = "/work/blue"
	model.Usage = &UsageView{PricesAsOf: "2026-12-03"}
	model.Roster = []RosterSession{{Session: "alpha", Agents: []RosterAgent{
		{RosterEntry: RosterEntry{Session: "alpha", Handle: "red-seat", Role: "code_reviewer", Harness: "claude"}},
		{RosterEntry: RosterEntry{Session: "alpha", Handle: "coordinator", Role: "coordinator", Harness: "claude"}},
		{RosterEntry: RosterEntry{Session: "alpha", Handle: "metadata-only", Role: "plan", Harness: "pi"}},
	}}}
	model = WithMachineHistorySnapshot(model, &doc)
	history := *model.MachineHistory
	if history.PricesAsOf != "2026-12-03" || len(history.Teams) != 1 || history.Teams[0].SeatCount != 3 {
		t.Fatalf("shared team metadata = %+v", history.Teams)
	}
	team := history.Teams[0]
	if team.Name != "alpha" || len(team.Seats) != 3 || team.Seats[0].Handle != "red-seat" || team.Seats[0].Role != "code reviewer" || team.Seats[0].Program != "claude" {
		t.Fatalf("team or seat metadata = %+v", team)
	}
	if team.Usage.CostUSD == nil || red.CostUSD == nil || *team.Usage.CostUSD != *red.CostUSD || *team.Usage.CostUSD <= 0 {
		t.Fatalf("team cost did not come from history: team=%v red=%v", team.Usage.CostUSD, red.CostUSD)
	}
	if team.Seats[0].Subagent.CostUSD == nil || red.Subagent.CostUSD == nil || *team.Seats[0].Subagent.CostUSD != *red.Subagent.CostUSD {
		t.Fatalf("included subagent share = %+v", team.Seats[0].Subagent)
	}
	for _, seat := range team.Seats[1:] {
		if seat.Usage.Recorded || seat.Usage.Tokens != nil || seat.Usage.CostUSD != nil || seat.Usage.Unpriced != nil {
			t.Fatalf("metadata-only seat fabricated history: %+v", seat)
		}
	}
	if team.Seats[2].Handle != "metadata-only" || team.Seats[2].Program != "pi" {
		t.Fatalf("declared seat without history was lost: %+v", team.Seats)
	}
	if !history.ProjectNotOnTeam.Recorded || history.ProjectNotOnTeam.Tokens == nil || history.ProjectNotOnTeam.CostUSD == nil {
		t.Fatalf("current project's non-team seat was not grouped: %+v", history.ProjectNotOnTeam)
	}
	if *history.ProjectNotOnTeam.Tokens != blue.Tokens || *history.ProjectNotOnTeam.CostUSD != *blue.CostUSD {
		t.Fatalf("project usage changed the history figures: project=%+v seat=%+v", history.ProjectNotOnTeam, blue)
	}
	if history.OtherOnMachine.Sessions == nil || *history.OtherOnMachine.Sessions != 1 || len(history.OtherOnMachine.Projects) != 1 {
		t.Fatalf("other-machine grouping = %+v", history.OtherOnMachine)
	}
	if history.OtherOnMachine.Projects[0].Label != "orange" {
		t.Fatalf("unsafe other-project label = %+v", history.OtherOnMachine.Projects)
	}
	encoded, err := json.Marshal(history)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"native-red", "native-blue", "native-unmapped", "/work/blue", "/work/orange"} {
		if strings.Contains(string(encoded), private) {
			t.Fatalf("team projection leaks %q", private)
		}
	}
}

func TestHistoryProjectDirUsesTheProjectBoundary(t *testing.T) {
	for _, test := range []struct {
		cwd  string
		want bool
	}{
		{"/work/project", true},
		{"/work/project/nested", true},
		{"/work/project-other", false},
		{"/work/other/project", false},
		{"", false},
	} {
		if got := historyProjectDir(test.cwd, "/work/project"); got != test.want {
			t.Errorf("historyProjectDir(%q) = %v, want %v", test.cwd, got, test.want)
		}
	}
}

func TestMachineHistoryUsesSharedDisclosureGlyph(t *testing.T) {
	// Every Usage disclosure carries one class, and the one shared rule pair
	// in page.css draws the marker of every disclosure toggle.
	css := assetText(t, "page.css")
	for _, selector := range []string{
		"details > summary:not(.btn)::before { content: \"\";",
		"details[open] > summary:not(.btn)::before { transform: translateY(-3px) rotate(45deg); }",
	} {
		if !strings.Contains(css, selector) {
			t.Errorf("usage disclosures do not share the marker state %q", selector)
		}
	}
	model, _ := machineHistoryFixtureModel(t)
	var page strings.Builder
	if err := WriteHTML(&page, model, ""); err != nil {
		t.Fatal(err)
	}
	html := page.String()
	if all, marked := strings.Count(html, "<details"), strings.Count(html, `<details class="usage-disclosure`); marked == 0 {
		t.Fatal("the Usage page has no disclosure with the shared marker")
	} else if usage := html[strings.Index(html, `id="usage"`):strings.Index(html, `id="usage-models"`)]; strings.Count(usage, "<details") != strings.Count(usage, `<details class="usage-disclosure`) {
		t.Errorf("a Usage disclosure lacks the shared marker class: %d of %d on the page", marked, all)
	}
}

func TestHistoryProjectLabelsKeepHomeAndNativeIDsOpaque(t *testing.T) {
	home := "/fixture/local-account"
	t.Setenv("HOME", home)
	now := time.Date(2026, 12, 15, 16, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, cwd, want string
	}{
		{name: "home", cwd: home, want: "Home"},
		{name: "claude UUID", cwd: "/fixture/019f0000-0000-7000-8000-000000000001"},
		{name: "codex thread", cwd: "/fixture/rollout-019f0000-0000-7000-8000-000000000001"},
		{name: "pi session", cwd: "/fixture/2026-10-22T10-00-00-000Z_eeeeeeee-0000-4000-8000-000000000005"},
		{name: "ordinary project", cwd: "/fixture/project-alpha", want: "project-alpha"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := projectMachineHistory(usage.HistoryMerge{Buckets: []usage.HistoryBucket{{
				Time: now, Cwd: tc.cwd, Session: "019f0000-0000-7000-8000-000000000001", Harness: "pi", Model: "generic",
			}}}, nil, now, "all", nil, TeamView{}, "/fixture/current-project", testLabelKey)

			if len(view.OtherOnMachine.Projects) != 1 {
				t.Fatalf("project rows = %+v", view.OtherOnMachine.Projects)
			}
			row := view.OtherOnMachine.Projects[0]
			want := tc.want
			if want == "" {
				want = row.ID
				if want == "" || strings.Contains(want, "019f0000") || strings.Contains(want, "eeeeeeee") {
					t.Fatalf("native label is not an opaque reference: %+v", row)
				}
			}
			if row.Label != want {
				t.Errorf("project label = %q, want %q", row.Label, want)
			}
		})
	}
}

func TestHistoryEquivalentWorkingDirectoriesMergeOneProject(t *testing.T) {
	home := "/fixture/local-account"
	t.Setenv("HOME", home)
	now := time.Date(2026, 12, 15, 16, 0, 0, 0, time.UTC)
	bucket := func(cwd, id string, input int64) usage.HistoryBucket {
		return usage.HistoryBucket{Time: now, Cwd: cwd, Session: id, Harness: "pi", Model: "generic", Counts: usage.Counts{In: input}}
	}
	view := projectMachineHistory(usage.HistoryMerge{Buckets: []usage.HistoryBucket{
		bucket(home, "019f0000-0000-7000-8000-000000000001", 3),
		bucket(home+"/", "019f0000-0000-7000-8000-000000000002", 4),
	}}, nil, now, "all", nil, TeamView{}, "/fixture/current-project", testLabelKey)

	if len(view.OtherOnMachine.Projects) != 1 {
		t.Fatalf("equivalent home paths produced separate project rows: %+v", view.OtherOnMachine.Projects)
	}
	row := view.OtherOnMachine.Projects[0]
	if row.Label != "Home" || row.Tokens.Input != 7 {
		t.Fatalf("merged home project = %+v", row)
	}
}

func TestMachineHistoryOtherProjectsKeepTheReferenceLimit(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	costs := make([]float64, 12)
	buckets := make([]usage.HistoryBucket, 0, len(costs))
	for i := range costs {
		costs[i] = float64(i + 1)
		buckets = append(buckets, usage.HistoryBucket{Time: now, Model: "demo", Harness: "pi", Cwd: "/work/" + strconv.Itoa(i),
			Session: "private-session-" + strconv.Itoa(i), Counts: usage.Counts{In: 1, Cost: &costs[i]}, CostKind: usage.ListPrice})
	}
	history := projectMachineHistory(usage.HistoryMerge{Buckets: buckets}, completeHistoryPass(now), now, "all", nil, TeamView{}, "", testLabelKey)
	if len(history.OtherOnMachine.Projects) != machineHistoryOtherProjectLimit || len(history.Projects) != len(costs) {
		t.Fatalf("other-folder bound = %d, complete projects = %d", len(history.OtherOnMachine.Projects), len(history.Projects))
	}
	if got := history.OtherOnMachine.Projects[0].CostUSD; got == nil || *got != costs[len(costs)-1] {
		t.Fatalf("most expensive other project was not first: %+v", history.OtherOnMachine.Projects)
	}
	encoded, err := json.Marshal(history)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "private-session-") || strings.Contains(string(encoded), "/work/") {
		t.Fatal("bounded project list exposed raw attribution")
	}
}
