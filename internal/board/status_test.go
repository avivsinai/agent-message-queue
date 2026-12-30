package board

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/presence"
)

func statusFixture(now time.Time) Model {
	m := Model{
		Config: DefaultConfig(), GeneratedAt: now, PublishedAt: now, Generation: 1, Version: "v-test",
		Sources: []SourceView{{Name: "amq", Status: StatusOK, Coverage: Coverage{Scope: "obligations since 2026-12-01"}}, {Name: "beads", Status: StatusOK, Partial: true, Coverage: Coverage{Skipped: 1, Detail: "1 beads with an invalid id"}}},
		Stations: []Station{
			{Session: "s1", Handle: "worker", State: StationWorking, Harness: "claude", Wake: StationWake{Live: true}, Status: "finished", HookActivity: &presence.HookActivity{State: "idle", ObservedAt: now.Add(-time.Minute).Format(time.RFC3339Nano)}},
			{Session: "s2", Handle: "worker", State: StationQuiet, HandleSessions: 2},
			{Session: "", Handle: "worker", State: StationQuiet, HandleSessions: 2},
		},
		Asks: []Ask{
			{Human: true, Kind: "question", Subject: "Ship the release?", From: Participant{Session: "s1", Handle: "worker"}},
			{Human: true, Kind: "review_request", Subject: "Foreign request", From: Participant{Project: "other", Session: "s2", Handle: "worker"}},
			{Human: true, Kind: "question", Subject: "Foreign base request", From: Participant{Project: "other", Handle: "worker"}},
		},
		Inbox: Inbox{Items: []OwnerItem{}},
		Usage: &UsageView{Fleet: []Usage{{Window: "7d"}}, SeatTurns: []SeatTurns{}},
	}
	for i := 0; i < 7; i++ {
		m.Inbox.Items = append(m.Inbox.Items, OwnerItem{ID: "/srv/agent-mail/agents/worker/inbox/cur/N" + string(rune('1'+i)), Title: "Owner question", Kind: "question", From: "worker", Since: now.Add(-time.Minute)})
	}
	m.openWork = []openWorkAsk{{Key: "request-2", Kind: "todo", Subject: "Implement Status", Owner: Participant{Session: "s2", Handle: "worker"}, Opened: now.Add(-time.Hour)}}
	return m
}

func TestStatusFromModelPreservesExactSeatProblemsAndCoverage(t *testing.T) {
	now := time.Date(2026, 12, 9, 4, 0, 0, 0, time.UTC)
	m := statusFixture(now)
	m.Sources = append(m.Sources,
		SourceView{Name: "github", Status: StatusUnavailable, ReadFailed: true, Detail: "read failed"},
		SourceView{Name: "optional", Status: StatusDisabled})
	problems := []Problem{
		{Kind: ProblemSeatSilentOnWork, Session: "s1", Handle: "worker", Request: "one"},
		{Kind: ProblemSeatSilentOnWork, Session: "s1", Handle: "worker", Request: "two"},
		{Kind: ProblemSeatStalled, Handle: "worker", Text: "ambiguous", ambiguousSession: true},
		{Kind: ProblemSeatStalled, Session: "", Handle: "worker", Text: "base session is exact"},
		{Kind: ProblemSourceFailed, Source: "github", Text: "github failed"},
	}
	v := statusFromModel(m, problems)
	if len(v.Problems) != 5 || len(v.Seats) != 3 || len(v.Coverage) != 4 {
		t.Fatalf("projection sizes = problems %d, seats %d, sources %d", len(v.Problems), len(v.Seats), len(v.Coverage))
	}
	if got := v.Seats[0].ProblemKinds; len(got) != 1 || got[0] != ProblemSeatSilentOnWork {
		t.Fatalf("s1 problem kinds = %v", got)
	}
	if len(v.Seats[1].ProblemKinds) != 0 {
		t.Fatalf("an ambiguous problem crossed sessions: %+v", v.Seats[1])
	}
	if got := v.Seats[2].ProblemKinds; len(got) != 1 || got[0] != ProblemSeatStalled {
		t.Fatalf("the exact unnamed base session lost its problem: %v", got)
	}
	if got := []int{len(v.Seats[0].Asks), len(v.Seats[1].Asks), len(v.Seats[2].Asks)}; got[0] != 1 || got[1] != 0 || got[2] != 0 {
		t.Fatalf("ask attribution = %v", got)
	}
	if m.Stations[0].Status != "finished" || m.Stations[0].State != StationWorking || v.Seats[0].Station.HookActivity.State != "idle" {
		t.Fatalf("activity or manual self-report was reinterpreted: %+v", v.Seats[0])
	}
	if !v.CoverageIncomplete {
		t.Fatal("partial and failed reads must keep Status incomplete")
	}
}

func TestStatusProblemsUsePublicMessageKeys(t *testing.T) {
	now := time.Date(2026, 12, 8, 21, 30, 0, 0, time.UTC)
	base := "/work/.agent-mail"
	sessionRoot := base + "/s1"
	msgKey := base + "#req-1"
	msg := Message{Namespace: base, Key: msgKey, Root: sessionRoot, ID: "req-1", Thread: "p2p/builder__lead", From: "lead", To: []string{"builder"},
		Subject: "Ship silence check", Kind: "todo", Created: now.Add(-45 * time.Minute).Format(time.RFC3339Nano),
		Copies: []MessageCopy{{Root: sessionRoot, Session: "s1", Agents: []string{"lead", "builder"}}}}
	snap := Snapshot{labelKey: testLabelKey, Schema: SnapshotSchema, Generation: 1, PublishedAt: now, Messages: map[string]Message{msgKey: msg},
		Input: Input{Config: DefaultConfig(), Now: now, Results: []NamedResult{
			{Name: "beads", Result: Result{Status: StatusOK, ObservedAt: now}},
			{Name: "amq", Result: Result{Status: StatusOK, ObservedAt: now,
				AMQ:    &AMQContext{Sessions: []SessionInfo{{Name: "s1", Path: sessionRoot}}},
				Roster: []RosterEntry{{Session: "s1", Handle: "builder", ValidHandle: true, Counted: true, PresenceSource: "notifier_live", LastReadAt: now.Add(-45 * time.Minute)}}}},
		}}}
	m := snap.Project(DefaultConfig(), now, "test")
	problems := floorProblems(m, now, nil)
	if len(problems) != 1 || problems[0].Request != msgKey {
		t.Fatalf("private check problems = %+v", problems)
	}
	view, err := SelectView(context.Background(), "status", snap.ViewContext(context.Background()), &m, false)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(view.JSONFields(m))
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	writeStatus(&text, m)
	for _, output := range [][]byte{data, []byte(text.String())} {
		if bytes.Contains(output, []byte(msgKey)) {
			t.Fatalf("Status published a raw request key: %s", output)
		}
		if !bytes.Contains(output, []byte("seat_silent_on_work")) {
			t.Fatalf("Status lost the silent-seat problem: %s", output)
		}
	}
	if !bytes.Contains(data, []byte(publicMessageKey(msgKey, testLabelKey))) {
		t.Fatalf("Status JSON lost the public request key: %s", data)
	}
}

func TestStatusCoverageOmitsNativeListLocations(t *testing.T) {
	now := time.Date(2026, time.December, 10, 10, 0, 0, 0, time.UTC)
	m := statusFixture(now)
	const home, list = "/private/claude-home", "private-list"
	gap := UnboundClaudeListGap(testLabelKey, home, list) + "; two unreadable lists"
	m.Sources = []SourceView{{Name: "claude-tasks", Status: StatusDegraded, Partial: true, Detail: gap, Coverage: Coverage{Detail: gap}}}
	v := statusFromModel(m, nil)
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	writeStatus(&text, m)
	for _, output := range []string{string(raw), text.String()} {
		if strings.Contains(output, home) || strings.Contains(output, list) {
			t.Fatalf("Status exposed a native list location: %s", output)
		}
		if !strings.Contains(output, "unbound native task list") || !strings.Contains(output, "two unreadable lists") {
			t.Fatalf("Status lost its public coverage reason: %s", output)
		}
	}
	if m.Sources[0].Coverage.Detail != gap {
		t.Fatal("Status projection changed the private source evidence")
	}
}

func TestStatusShowsUnreleasedWorkAndOnlyAMQPublisherLag(t *testing.T) {
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	m := statusFixture(now)
	m.Version = "0.249.0"
	m.Historical = []Card{{Items: []Item{{Source: "github", Ref: Ref{Kind: RefForge, ID: "avivsinai/agent-message-queue#2163"}, Evidence: []Evidence{
		{Field: "type", Value: ForgePullRequest},
		{Field: "mergedAt", Value: now.Add(-time.Hour).Format(time.RFC3339)},
		{Field: "latest_release", Value: "v0.250.0@" + now.Add(-30*time.Minute).Format(time.RFC3339)},
	}}}}}
	m.Unreleased = []UnreleasedSummary{{Repo: "avivsinai/agent-message-queue", Count: 8, Oldest: now.Add(-time.Hour), Release: "v0.250.0", ReleaseAt: now.Add(-30 * time.Minute)}}
	v := statusFromModel(m, nil)
	if len(v.Unreleased) != 1 || v.BoardPublisher != "board publisher v0.249.0; latest AMQ release v0.250.0" {
		t.Fatalf("release projection = %+v", v)
	}
	var text strings.Builder
	writeStatus(&text, m)
	for _, want := range []string{"Unreleased avivsinai/agent-message-queue: 8 merged PRs since v0.250.0", v.BoardPublisher} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("Status text lacks %q: %s", want, text.String())
		}
	}
	page := statusViewPage(nil, m).(statusPage)
	// The page says it in plain words; the text face keeps the short form.
	if len(page.Releases) != 1 || page.BoardPublisher != "This board runs version 0.249.0. AMQ 0.250.0 is out." {
		t.Fatalf("Status HTML data = %+v", page)
	}
	m.Version = "0.250.0"
	if got := statusFromModel(m, nil).BoardPublisher; got != "" {
		t.Fatalf("same release claimed publisher lag: %q", got)
	}
	m.Version = "0.251.0"
	if got := statusFromModel(m, nil).BoardPublisher; got != "" {
		t.Fatalf("newer publisher claimed lag: %q", got)
	}
	m.Version = "0.249.0"
	m.Unreleased[0].Repo = "example/other"
	m.Historical[0].Items[0].Ref.ID = "example/other#1"
	if got := statusFromModel(m, nil).BoardPublisher; got != "" {
		t.Fatalf("unrelated repository release claimed AMQ publisher lag: %q", got)
	}

	// Release evidence remains on merged PRs after Unreleased becomes empty.
	m.Unreleased = nil
	m.Historical[0].Items[0].Ref.ID = "avivsinai/agent-message-queue#2163"
	if got := statusFromModel(m, nil).BoardPublisher; got != "board publisher v0.249.0; latest AMQ release v0.250.0" {
		t.Fatalf("just-released AMQ version did not show publisher lag: %q", got)
	}
}

// Status now uses the managed-launch roles that main publishes. Working is
// the exact declared seat's Floor state; role and request totals are not
// inferred from handles or reply labels.
func TestStatusCountsDeclaredWorkingRolesAndOpenRequests(t *testing.T) {
	now := time.Date(2026, 12, 9, 4, 0, 0, 0, time.UTC)
	m := statusFixture(now)
	m.Roster = []RosterSession{
		{Session: "alpha", Agents: []RosterAgent{
			{RosterEntry: RosterEntry{Session: "alpha", Handle: "lead-alpha", Role: "lead"}},
			{RosterEntry: RosterEntry{Session: "alpha", Handle: "coder-a", Role: "coder"}},
			{RosterEntry: RosterEntry{Session: "alpha", Handle: "coder-b", Role: "coder"}},
		}},
		{Session: "beta", Agents: []RosterAgent{{RosterEntry: RosterEntry{Session: "beta", Handle: "lead-beta", Role: "lead"}}}},
	}
	m.Stations = []Station{
		{Session: "alpha", Handle: "lead-alpha", State: StationWorking},
		{Session: "alpha", Handle: "coder-a", State: StationWorking},
		{Session: "alpha", Handle: "coder-b", State: StationQuiet},
		{Session: "beta", Handle: "lead-beta", State: StationQuiet},
	}
	m.Requests.Recent = []Request{{Open: true}, {Open: false}}
	m.Requests.Coverage.Complete = true
	v := statusFromModel(m, nil)
	if v.TeamsWorking == nil || *v.TeamsWorking != 1 || v.TeamsTotal != 2 || v.CodersWorking == nil || *v.CodersWorking != 1 || v.CodersTotal != 2 || v.OpenRequests == nil || *v.OpenRequests != 1 || v.OpenRequestsPartial {
		t.Fatalf("working/request counts = teams %v/%d, coders %v/%d, requests %v", v.TeamsWorking, v.TeamsTotal, v.CodersWorking, v.CodersTotal, v.OpenRequests)
	}
	for _, code := range v.Missing {
		if code == statusMissingTeamRoles {
			t.Fatalf("declared roles are still reported missing: %v", v.Missing)
		}
	}
	var text strings.Builder
	writeStatus(&text, m)
	for _, want := range []string{"Teams working: 1 of 2 teams", "Coders working: 1 of 2 coders", "Open requests: 1 open"} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("Status text lacks %q: %s", want, text.String())
		}
	}
	m.Stations[0].State = StationQuiet
	m.Stations[1].State = StationQuiet
	v = statusFromModel(m, nil)
	if v.TeamsWorking == nil || *v.TeamsWorking != 0 || v.CodersWorking == nil || *v.CodersWorking != 0 {
		t.Fatalf("quiet declared seats became working: teams %v, coders %v", v.TeamsWorking, v.CodersWorking)
	}
}

func declaredStatusAgent(session, handle, role string) RosterAgent {
	return RosterAgent{RosterEntry: RosterEntry{Session: session, Handle: handle, Role: role}}
}

func TestStatusWithholdsWorkingCountsWithUnmeasuredSeat(t *testing.T) {
	now := time.Now()
	m := Model{
		Config: DefaultConfig(), Generation: 1, GeneratedAt: now, PublishedAt: now,
		Roster:   []RosterSession{{Session: "alpha", Agents: []RosterAgent{declaredStatusAgent("alpha", "lead", "lead"), declaredStatusAgent("alpha", "worker", "implementer")}}},
		Stations: []Station{{Session: "alpha", Handle: "lead", State: StationQuiet}, {Session: "alpha", Handle: "worker", State: StationNotMeasured}},
	}
	v := statusForModel(m)
	if v.TeamsWorking != nil || v.CodersWorking != nil {
		t.Fatalf("unmeasured seats produced exact counts: %+v", v)
	}
	var b strings.Builder
	writeStatus(&b, m)
	for _, text := range []string{"Teams working: not measured (measurement incomplete)", "Coders working: not measured (measurement incomplete)"} {
		if !strings.Contains(b.String(), text) {
			t.Fatalf("missing %q in %q", text, b.String())
		}
	}
}

func TestStatusWithholdsAllTilesOnStalePublication(t *testing.T) {
	now := time.Now()
	m := Model{
		Config: Config{LivenessWindow: 15 * time.Minute}, GeneratedAt: now, PublishedAt: now.Add(-time.Hour),
		Roster:   []RosterSession{{Session: "alpha", Agents: []RosterAgent{declaredStatusAgent("alpha", "worker", "implementer")}}},
		Stations: []Station{{Session: "alpha", Handle: "worker", State: StationWorking}},
		Requests: RequestView{Recent: []Request{{Open: true}}, Coverage: RequestCoverage{Complete: true}},
	}
	v := statusForModel(m)
	if v.Unavailable == "" || v.TeamsWorking != nil || v.CodersWorking != nil || v.OpenRequests != nil {
		t.Fatalf("stale publication retained counts: %+v", v)
	}
	page := statusViewPage(&pageData{}, m).(statusPage)
	if page.Board.State != "out of date" || !page.Board.Alert {
		t.Errorf("stale board row = %+v", page.Board)
	}
	if page.Age != "board 1 h old" {
		t.Fatalf("section snapshot age = %q", page.Age)
	}
	var text strings.Builder
	writeStatus(&text, m)
	for _, line := range []string{"Needs you: check unavailable\n", "Teams working: check unavailable\n", "Coders working: check unavailable\n", "Open requests: check unavailable\n"} {
		if !strings.Contains(text.String(), line) {
			t.Errorf("stale Status text lacks %q:\n%s", line, text.String())
		}
	}
	spec, err := boardViews.lookup("status")
	if err != nil {
		t.Fatal(err)
	}
	if view := spec.fields(m)["status"].(StatusView); view.OpenRequests != nil {
		t.Fatalf("stale selected data retained exact requests: %+v", view)
	}
}

func TestStatusMarksPartialRequestCountAsLowerBound(t *testing.T) {
	now := time.Now()
	m := Model{GeneratedAt: now, PublishedAt: now, Requests: RequestView{Recent: []Request{{Open: true}}}}
	v := statusForModel(m)
	if v.OpenRequests == nil || *v.OpenRequests != 1 || !v.OpenRequestsPartial {
		t.Fatalf("partial request count = %+v", v)
	}
	var b strings.Builder
	writeStatus(&b, m)
	if !strings.Contains(b.String(), "Open requests: at least 1 open") {
		t.Fatalf("partial text claim = %q", b.String())
	}
}

func TestStatusUsesDeclaredNonLeadRolesAndExactSession(t *testing.T) {
	m := Model{
		Roster: []RosterSession{
			{Session: "coordinator", Agents: []RosterAgent{declaredStatusAgent("coordinator", "coordinator", "coordinator")}},
			{Session: "alpha", Agents: []RosterAgent{declaredStatusAgent("alpha", "worker", "implementer")}},
			{Session: "beta", Agents: []RosterAgent{declaredStatusAgent("beta", "worker", "reviewer"), declaredStatusAgent("beta", "unknown-seat", "")}},
		},
		Stations: []Station{
			{Session: "coordinator", Handle: "coordinator", State: StationWorking},
			{Session: "alpha", Handle: "worker", State: StationQuiet},
			{Session: "beta", Handle: "worker", State: StationWorking},
			{Session: "beta", Handle: "unknown-seat", State: StationQuiet},
			{Session: "extra", Handle: "observer", State: StationQuiet},
		},
	}
	m.GeneratedAt, m.PublishedAt = time.Now(), time.Now()
	v := statusForModel(m)
	if v.TeamsWorking == nil || *v.TeamsWorking != 1 || v.TeamsTotal != 2 || v.CodersWorking == nil || *v.CodersWorking != 1 || v.CodersTotal != 2 {
		t.Fatalf("non-lead/exact-session counts = %+v", v)
	}
}

func TestStatusCoordinatorOnlySessionIsNotATeam(t *testing.T) {
	now := time.Now()
	for _, human := range []bool{false, true} {
		t.Run(fmt.Sprintf("human=%t", human), func(t *testing.T) {
			seat := declaredStatusAgent("fleet", "coordinator", "coordinator")
			seat.Human = human
			m := Model{
				GeneratedAt: now, PublishedAt: now,
				Roster:   []RosterSession{{Session: "fleet", Agents: []RosterAgent{seat}}},
				Stations: []Station{{Session: "fleet", Handle: "coordinator", State: StationWorking}},
			}
			v := statusFromModel(m, nil)
			if v.TeamsTotal != 0 || v.TeamsWorking != nil {
				t.Fatalf("coordinator-only session counted as a team: %+v", v)
			}
			missing := false
			for _, code := range v.Missing {
				missing = missing || code == statusMissingTeamRoles
			}
			if !missing {
				t.Fatalf("coordinator-only session hid missing team roles: %v", v.Missing)
			}
			var text strings.Builder
			writeStatus(&text, m)
			if !strings.Contains(text.String(), "Teams working: not measured (no declared team roles)") {
				t.Fatalf("coordinator-only text count = %s", text.String())
			}
		})
	}
}

func TestStatusViewMatchesFacesAndLeavesMissingDataExplicit(t *testing.T) {
	now := time.Date(2026, 12, 9, 4, 0, 0, 0, time.UTC)
	m := statusFixture(now)
	var html bytes.Buffer
	if err := WriteHTML(&html, m, ""); err != nil {
		t.Fatal(err)
	}
	page := html.String()
	for _, text := range []string{"for the coordinator to fix", "Sources", "This computer", "seat_silent_on_work", "The board read part of this source.", "1 of 3 live"} {
		if !strings.Contains(page, text) {
			t.Errorf("Status HTML lacks %q", text)
		}
	}
	// Review finding: the menu said "16 need a look" over "15 problems". The
	// menu counts the problems and the sources not read in full, and the lead
	// fact names both parts.
	lead := statusViewPage(nil, m).(statusPage)
	if got, want := healthLookCount(m, statusForModel(m)), lead.ProblemCount+1; got != want || !strings.Contains(page, "The board does not read <b>1 of 2 sources</b> in full.") || !strings.Contains(page, needLookWords(want)) {
		t.Errorf("the menu counts %d, the lead names %d problems and the sources not read:\n%s", got, lead.ProblemCount, sourceBlock(t, page, `<p class="lead">`, "</p>"))
	}
	// Review finding: Health said "this Mac" on every platform.
	if strings.Contains(strings.ToLower(page), "this mac") {
		t.Error("Status HTML says this Mac")
	}
	// A source read in part gives its reason under Read details. A read
	// scope stays off the page.
	if !strings.Contains(page, "<p>Reason: 1 beads with an invalid id</p>") || strings.Contains(page, "obligations since") {
		t.Error("Status HTML lacks the reason of a source read in part, or shows its scope")
	}
	noChecks := m
	noChecks.openWork = nil
	if got := statusViewPage(nil, noChecks).(statusPage).Empty; got != "No problems found. The board could not read every source, so it can miss a problem." {
		t.Fatalf("partial-read empty state = %q", got)
	}
	if got := statusViewPage(nil, m).(statusPage).ProblemCount; got != 1 {
		t.Fatalf("listed problems = %d, want 1", got)
	}
	if strings.Contains(page, "0 of $0.00") {
		t.Fatalf("Status invented a missing zero: %s", page)
	}
	var text strings.Builder
	writeStatus(&text, m)
	for _, want := range []string{"Needs you: 7", "not measured (no declared team roles)", "seat_silent_on_work: s2/worker", "Coverage beads: ok; 1 beads with an invalid id", "Lead turns: no turn counts yet."} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("Status text lacks %q:\n%s", want, text.String())
		}
	}
	view, err := boardViews.lookup("status")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(view.JSONFields(m))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"view":"status"`, `"problem_kinds":["seat_silent_on_work"]`, `"turn_coverage":[]`, `"missing":["team_roles_unavailable"`, `"coverage_incomplete":true`} {
		if !strings.Contains(string(encoded), want) {
			t.Errorf("Status JSON lacks %s: %s", want, encoded)
		}
	}
	empty := statusFromModel(Model{}, nil)
	encoded, err = json.Marshal(empty)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"problems", "seats", "coverage", "needs_you", "lead_turns", "turn_coverage", "missing"} {
		if strings.Contains(string(encoded), `"`+key+`":null`) {
			t.Errorf("Status %s is null: %s", key, encoded)
		}
	}
}

// Page-selection review: Status keeps its facts when only Status renders,
// but does not leave links to pages outside that publication.
func TestStatusOnlyPageSetHasNoCrossViewLinks(t *testing.T) {
	m := statusFixture(time.Date(2026, 12, 9, 4, 0, 0, 0, time.UTC))
	m.Config.Pages = []string{"status"}
	var html bytes.Buffer
	if err := WriteHTML(&html, m, ""); err != nil {
		t.Fatal(err)
	}
	page := withoutEmbeddedAssets(html.String())
	start := strings.Index(page, `id="health"`)
	if start < 0 {
		t.Fatal("Status-only page set has no Status section")
	}
	status := page[start:]
	for _, link := range []string{`href="#inbox"`, `href="#teams"`, `data-view-link="inbox"`, `data-view-link="teams"`, `class="status-tile" href=`} {
		if strings.Contains(status, link) {
			t.Errorf("Status-only page set retains cross-view link %q", link)
		}
	}
	if !strings.Contains(status, "for the coordinator to fix") {
		t.Error("Status problems disappeared with their links")
	}
	assertNoDanglingFragments(t, page)
}

func TestStatusUnresolvedCardOwnerCannotAttachToBaseRoot(t *testing.T) {
	now := time.Date(2026, 12, 9, 4, 0, 0, 0, time.UTC)
	owner := Owner{Kind: OwnerAgent, Handle: "worker"}
	door := Card{ID: "release", Title: "Release", Refs: []Ref{{Kind: RefBead, ID: "release"}}, Owners: []Owner{owner}, Items: []Item{{BeadCards: &BeadCards{Door: DoorOneWay}}}}
	decision := Card{ID: "decision", Title: "Decision", Owners: []Owner{owner}, Items: []Item{{State: StateNeedsHuman, Evidence: []Evidence{{Field: "issue_type", Value: "decision"}}}}}
	owner.Kind = OwnerHuman
	decision.Owners = []Owner{owner}
	for _, test := range []struct {
		name string
		kind ProblemKind
		card Card
	}{
		{name: "door", kind: ProblemDoorWithoutGo, card: door},
		{name: "decision", kind: ProblemDecisionWithoutOptions, card: decision},
	} {
		t.Run(test.name, func(t *testing.T) {
			m := statusFixture(now)
			m.Asks, m.openWork, m.Flow = nil, nil, []StageView{{ID: StageInReview, CardIDs: []string{test.card.ID}}}
			m.Columns = []ColumnView{{ID: ColumnWaiting, Cards: []Card{test.card}}}
			problems, err := Check(m, m.Config, now)
			if err != nil {
				t.Fatal(err)
			}
			var found bool
			for _, problem := range problems {
				if problem.Kind == test.kind {
					found = true
					if !problem.ambiguousSession {
						t.Fatalf("unresolved owner is not marked ambiguous: %+v", problem)
					}
				}
			}
			if !found {
				t.Fatalf("%s was not produced: %+v", test.kind, problems)
			}
			view := statusFromModel(m, problems)
			if len(view.Seats[2].ProblemKinds) != 0 {
				t.Fatalf("unresolved owner attached to base-root worker: %+v", view.Seats[2])
			}
		})
	}
}

// The Sources states mixed "OK" with lower-case words, and a source turned
// off in the board settings showed "off" like a problem. The grey style of
// a turned-off source was lost when the page was redesigned.
func TestHealthSourceStatesShareOneStyleAndGreyTheTurnedOff(t *testing.T) {
	now := time.Date(2026, 12, 9, 4, 0, 0, 0, time.UTC)
	state := Snapshot{Input: Input{Results: []NamedResult{
		{Name: "amq", Result: Result{Status: StatusOK, ObservedAt: now}},
		{Name: "linear", Result: Result{Status: StatusDisabled}},
	}}}
	health := viewHTML(t, renderClarityPage(t, state.Project(DefaultConfig(), now, "test")), `<section class="view view-status"`)
	for _, want := range []string{`<span class="health-state">Read</span>`, `<span class="health-state muted">Turned off</span>`} {
		if !strings.Contains(health, want) {
			t.Errorf("Health Sources lack %s", want)
		}
	}
	if got := cssRuleDeclarations(assetText(t, "health.css"), ".health-state.muted"); got["color"] != "var(--muted)" {
		t.Errorf("a turned-off source state sets %v, want the muted colour", got)
	}
}

// Health says a failure in plain words and gives the source's public reason
// under Read details. The published snapshot turns a reader error with a
// path into the generic reason, so no path or reader words reach the page.
func TestStatusSourceErrorStaysOffThePage(t *testing.T) {
	now := time.Date(2026, 12, 9, 4, 0, 0, 0, time.UTC)
	const failed, partly = "The board could not read this source.", "The board read part of this source."
	for _, row := range []struct {
		name               string
		result             Result
		fact, reason, note string
	}{
		{"beads", Result{Status: StatusDegraded, Detail: "bd: open /home/owner/.beads/db: database is locked"}, "database is locked", genericSourceFailure, failed},
		{"beads", Result{Status: StatusUnavailable, Detail: "optional state is absent", Coverage: Coverage{Detail: "optional state is absent", Scope: "/home/owner/.beads"}}, "optional state is absent", genericSourceFailure, failed},
		{"beads", Result{Status: StatusUnavailable, Detail: "bd not on PATH"}, "", "bd not on PATH", failed},
		// Review finding: a source read in part lost its reason, and history
		// that skipped one record said the board could not read it at all.
		{"amq", Result{Status: StatusOK, Coverage: Coverage{Skipped: 1, Detail: "1 unreadable messages"}}, "", "1 unreadable messages", partly},
		{"amq-history", Result{Status: StatusDegraded, Coverage: Coverage{Unresolved: 1, Detail: "history enumeration skipped 1 records"}}, "", "history enumeration skipped 1 records", partly},
		// Review finding: a source that was only out of date gave the reason
		// "not every record assessed", a cause it did not have. It names no
		// reason; its row says when the board last read it.
		{"beads", Result{Status: StatusOK, ObservedAt: now.Add(-24 * time.Hour)}, "", "", "The board has not read this source recently."},
	} {
		state := Snapshot{Input: Input{Results: []NamedResult{{Name: row.name, Result: row.result}}}}
		m := publicErrorSnapshot(state).Project(DefaultConfig(), now, "test")
		health := viewHTML(t, renderClarityPage(t, m), `<section class="view view-status"`)
		sources, _, _ := strings.Cut(health[strings.Index(health, `<table class="status-table health-sources">`):], "</table>")
		if row.fact != "" && strings.Contains(health, row.fact) || strings.Contains(health, "/home/owner") {
			t.Errorf("Health shows reader words or a path:\n%s", sources)
		}
		if !strings.Contains(sources, "<p>"+row.note+"</p>") || row.reason != "" && !strings.Contains(sources, "<p>Reason: "+row.reason+"</p>") || row.reason == "" && strings.Contains(sources, "Reason:") {
			t.Errorf("Health lacks the plain line %q or the reason %q:\n%s", row.note, row.reason, sources)
		}
	}
}

func TestStatusOptionalAbsentToolIsNotAnAlert(t *testing.T) {
	m := statusFixture(time.Now())
	model := Build(Input{Results: []NamedResult{{Name: "claude-tasks", Result: Result{Status: StatusUnavailable, HomeAbsent: true}}}})
	if len(model.Sources) != 1 || !model.Sources[0].HomeAbsent {
		t.Fatalf("typed absence was lost in the source view: %+v", model.Sources)
	}
	m.Sources = []SourceView{{Name: "amq", Status: StatusOK}, {Name: "codex-goals", Status: StatusUnavailable, HomeAbsent: true, Detail: "reader-provided token", Partial: true, Coverage: Coverage{Detail: "native optional data is not present"}}}
	v := statusForModel(m)
	if v.CoverageIncomplete {
		t.Fatalf("not-installed tool caused coverage failure: %+v", v)
	}
	page := statusViewPage(&pageData{}, m).(statusPage)
	if len(page.Sources) != 2 || page.Sources[1].Alert || !page.Sources[1].Muted || page.Sources[1].State != "Not set up" {
		t.Fatalf("absent optional tool presentation = %+v", page.Sources)
	}
	// It is no part of the source count and adds no words to Health in the menu.
	if page.SourcesFull != 1 || page.SourcesTotal != 1 || healthLookCount(m, StatusView{}) != 0 {
		t.Fatalf("absent optional tool counts as a problem: %d of %d sources", page.SourcesFull, page.SourcesTotal)
	}
	if row := page.Sources[1]; strings.Contains(row.Note+row.Gap, "/private/example") {
		t.Fatalf("absent tool exposed its home: %+v", row)
	}
	var text strings.Builder
	if err := WriteViewText(&text, m, "status"); err != nil {
		t.Fatal(err)
	}
	if got := text.String(); !strings.Contains(got, "codex-goals not present") || strings.Contains(got, "codex-goals unavailable") || strings.Contains(got, "Coverage codex-goals") {
		t.Fatalf("absent optional tool became a text read failure: %s", got)
	}
	text.Reset()
	if err := WriteViewText(&text, m, "sources"); err != nil {
		t.Fatal(err)
	}
	if got := text.String(); !strings.Contains(got, "codex-goals not present: ") || strings.Contains(got, "codex-goals unavailable") {
		t.Fatalf("the sources view calls an absent optional tool unavailable: %s", got)
	}
	m.Sources[1].HomeAbsent = false
	m.Sources[1].Detail = "Claude home is absent"
	if !statusForModel(m).CoverageIncomplete || statusAbsentTool(m.Sources[1]) || !statusViewPage(&pageData{}, m).(statusPage).Sources[1].Alert {
		t.Fatalf("legacy English detail is still deciding absence: %+v", m.Sources[1])
	}
	// Review of bead agent-message-queue-olnb: a source that failed did not
	// mark Health in the menu when no other source was read in part.
	m.Sources[1].Partial = false
	if healthLookCount(m, StatusView{}) == 0 {
		t.Fatalf("a failed source adds no words to Health in the menu: %+v", m.Sources[1])
	}
}

func TestStatusCoverageUsesTextReadRules(t *testing.T) {
	now := time.Date(2026, 12, 9, 4, 0, 0, 0, time.UTC)
	m := statusFixture(now)
	m.openWork = nil
	m.Sources = []SourceView{{Name: "amq", Status: StatusOK, ObservedAt: now.Add(-FreshnessWindow(m.Config) - time.Minute)}}
	v := statusForModel(m)
	if !v.CoverageIncomplete {
		t.Fatal("the text face reports an old source as incomplete, Status does not")
	}
	problemCount, note := statusProblemSummary(v)
	if problemCount != "0" || !strings.Contains(note, "coverage incomplete") {
		t.Fatalf("incomplete coverage still has a definitive problem total: %q %q", problemCount, note)
	}
	m.Sources = nil
	v = statusForModel(m)
	if !v.CoverageIncomplete {
		t.Fatal("no source facts cannot mean complete coverage")
	}
	if got := statusViewPage(nil, m).(statusPage).Empty; got != "No problems found. No source is turned on, so the board checked nothing." {
		t.Fatalf("empty coverage verdict = %q", got)
	}
	m.Sources = []SourceView{{Name: "beads", Status: StatusDisabled}}
	view := statusForModel(m)
	if !view.CoverageIncomplete {
		t.Fatal("all sources disabled is not complete coverage")
	}
	rendered := statusViewPage(nil, m).(statusPage)
	if rendered.Empty != "No problems found. No source is turned on, so the board checked nothing." || len(rendered.Sources) != 1 || !rendered.Sources[0].Muted {
		t.Fatalf("disabled source presentation = %+v", rendered)
	}
}

func TestStatusLeadTurnsUsesCountsAndPricedShares(t *testing.T) {
	now := time.Date(2026, 12, 9, 4, 0, 0, 0, time.UTC)
	m := statusFixture(now)
	doorbell, owner, seat := 0.25, 0.75, 2.0
	m.Usage.Accounts = []AccountUsage{{Kind: usage.KindMetered, Workers: []WorkerUsage{{Session: "s1", Handle: "worker", Usage: []Usage{{Window: "7d", CostUSD: &seat}}}}}}
	m.Usage.SeatTurns = []SeatTurns{
		{Session: "s1", Handle: "worker", DoorbellTurns: 1, OwnerTurns: 3, DoorbellCost: &doorbell, OwnerCost: &owner, PromptsSince: now.Add(-time.Hour)},
		{Session: "s2", Handle: "worker", DoorbellTurns: 2, OwnerTurns: 2, DoorbellUnpriced: 10, Unmeasured: 1},
	}
	p := statusTurnRows(m.Usage, m.GeneratedAt)
	if len(p) != 2 || p[0].Share != 25 || p[0].CostShare != "12.5%" {
		t.Fatalf("priced turn rows = %+v", p)
	}
	if p[1].Share != 50 || p[1].CostShare != "" {
		t.Fatalf("unpriced turns acquired a zero cost share: %+v", p[1])
	}
	var text strings.Builder
	writeStatus(&text, m)
	for _, want := range []string{"worker: AMQ mail woke 1 of 4 turns (25%) and they cost $0.25 (12.5% of seat cost), since " + now.Add(-time.Hour).Local().Format("3:04 PM") + ". You started the rest.", "2 of 4 turns (50%). Mail-turn cost: not priced. Owner turns: 2."} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("turn text lacks %q:\n%s", want, text.String())
		}
	}
	older := now.Add(-50 * time.Hour)
	m.Usage.SeatTurns = []SeatTurns{{Session: "s1", Handle: "worker", DoorbellTurns: 1, OwnerTurns: 1, DoorbellCost: &doorbell, OwnerCost: &owner, DoorbellUnpriced: 1, PromptsSince: older}}
	text.Reset()
	writeStatus(&text, m)
	want := "they cost $0.25 (lower bound), since " + older.Local().Format("2006-01-02 15:04 MST") + ". You started the rest."
	if !strings.Contains(text.String(), want) {
		t.Fatalf("partial turn cost or older date = %q; want %q", text.String(), want)
	}
	m.Usage = nil
	v := statusForModel(m)
	if v.TurnsUnavailable == "" || len(v.LeadTurns) != 0 {
		t.Fatalf("missing usage became zero turns: %+v", v)
	}
}

func TestStatusTurnsWithoutFleetAndInternalTokens(t *testing.T) {
	m := statusFixture(time.Date(2026, 12, 9, 4, 0, 0, 0, time.UTC))
	m.Usage = &UsageView{SeatTurns: []SeatTurns{{Session: "s1", Handle: "worker", DoorbellTurns: 1}}}
	if rows := statusTurnRows(m.Usage, m.GeneratedAt); len(rows) != 1 {
		t.Fatalf("turns without a fleet row panicked or disappeared: %+v", rows)
	}
	if err := statusForModel(m); err.TurnsNote != "" {
		t.Fatalf("nonexistent fleet totals added a turn coverage note: %+v", err)
	}
	stored := 101.0
	windowTokens := "last 7 d: 20 fresh, 10 cached, 8 output tokens"
	us := []Usage{{Window: usage.Window7d, Label: "last 7 d", Fresh: 20, CacheRead: 10, Out: 8, Unpriced: 38, CostUSD: &stored}}
	rows := statusTurnRows(&UsageView{
		Fleet: us, Accounts: []AccountUsage{{Kind: usage.KindInternal, Workers: []WorkerUsage{{Session: "s1", Handle: "worker", Usage: us}}}},
		SeatTurns: []SeatTurns{{Session: "s1", Handle: "worker", DoorbellTurns: 1, DoorbellCost: &stored, OwnerCost: &stored}},
	}, m.GeneratedAt)
	if len(rows) != 1 || !strings.Contains(rows[0].Sentence, "Mail-turn cost: not measured") || !strings.Contains(rows[0].Sentence, "Seat tokens: "+windowTokens) {
		t.Fatalf("internal turn facts = %+v", rows)
	}
	if strings.Contains(rows[0].Sentence, "$101.00") || strings.Contains(rows[0].Sentence, windowTokens+" of "+windowTokens) {
		t.Fatalf("mail turns claimed whole-window tokens as their cost: %s", rows[0].Sentence)
	}
}

func TestStatusRefusesToCallAStalePublicationHealthy(t *testing.T) {
	now := time.Date(2026, 12, 9, 4, 0, 0, 0, time.UTC)
	m := Model{Config: DefaultConfig(), GeneratedAt: now, PublishedAt: now.Add(-time.Hour), Generation: 1}
	if statusForModel(m).Unavailable == "" {
		t.Fatal("stale Status claimed its checks were available")
	}
	view, err := boardViews.lookup("status")
	if err != nil {
		t.Fatal(err)
	}
	if err := view.prepare(context.Background(), Snapshot{}, &m, false); err == nil {
		t.Fatal("selected Status did not propagate the freshness refusal")
	}
}
