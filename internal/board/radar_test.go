package board

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/format"
)

var radarNow = time.Date(2026, 12, 9, 4, 0, 0, 0, time.UTC)

func radarCard(head, decision, checks string) Card {
	return Card{
		ID:        "pr-1965",
		Authority: "github",
		Refs:      []Ref{{Kind: RefBead, ID: "demo-g1"}},
		Related:   []Token{{Ref: Ref{Kind: RefBead, ID: "demo-g1"}}},
		Items: []Item{
			{
				Source: "github",
				Ref:    Ref{Kind: RefForge, ID: "github.com/demo/project#1965"},
				Owner:  Owner{Kind: OwnerAgent, Handle: "builder", Session: "session1"},
				Evidence: []Evidence{
					{Field: "type", Value: ForgePullRequest, URL: "https://github.com/demo/project/pull/1965"},
					{Field: "headRefOid", Value: head},
					{Field: "reviewDecision", Value: decision},
					{Field: "checks", Value: checks},
					{Field: "mergeable", Value: "MERGEABLE"},
					{Field: "createdAt", Value: radarNow.Add(-2 * time.Hour).Format(time.RFC3339)},
					{Field: "reviewRequests", Value: "0"},
					{Field: "submittedReviews", Value: "0"},
					{Field: "reviewsComplete", Value: "true"},
				},
			},
			{Source: "beads", Ref: Ref{Kind: RefBead, ID: "demo-g1"}},
		},
	}
}

func radarProblemsOf(t *testing.T, kind ProblemKind, m Model) []Problem {
	t.Helper()
	m.Generation = 1
	m.PublishedAt = radarNow.Add(-time.Minute)
	m.Config = DefaultConfig()
	got, err := Check(m, DefaultConfig(), radarNow)
	if err != nil {
		t.Fatal(err)
	}
	var out []Problem
	for _, p := range got {
		if p.Kind == kind {
			out = append(out, p)
		}
	}
	return out
}

func TestRecordedPRWithdrawalSuppressesOnlyThatUnreviewedAlert(t *testing.T) {
	withdrawn := radarCard("1234567890123456789012345678901234567890", "", "SUCCESS")
	// PR #2256 kept alerting after its work was explicitly withdrawn.
	withdrawn.ID = "pr-2256"
	withdrawn.Items[0].Ref.ID = "github.com/demo/project#2256"
	withdrawn.Items[0].Evidence[0].URL = "https://github.com/demo/project/pull/2256"
	active := radarCard("abcdefabcdefabcdefabcdefabcdefabcdefabcd", "", "SUCCESS")
	active.ID = "pr-1966"
	active.Items[0].Ref.ID = "github.com/demo/project#1966"
	active.Items[0].Evidence[0].URL = "https://github.com/demo/project/pull/1966"
	bead := Item{Source: "beads", Ref: Ref{Kind: RefBead, ID: "demo-task"}, State: StateDone}
	withdrawn.Items[0].Relations = []Relation{{Kind: RelationSameWork, To: bead.Ref, Basis: "pr_trailer"}}
	opener := requestMessage("withdraw-dispatch", format.KindTodo, "work", "lead", []string{"builder"}, "s1", radarNow.Add(-2*time.Hour))
	opener.Thread = format.DispatchThreadID("demo-task")
	opener.Context = map[string]any{format.TaskRefKey: "demo-task"}
	decision := Message{
		Key: "/base#withdraw-decision", Namespace: "/base", Session: "s1", ID: "withdraw-decision",
		Kind: format.KindDecision, From: "lead", To: []string{"builder"}, Thread: opener.Thread,
		Refs: []string{opener.ID}, Labels: []string{"withdrawn"}, Created: radarNow.Add(-time.Hour).Format(time.RFC3339),
		Context: map[string]any{
			format.DispatchFinish:             "withdrawn",
			boardcontract.DispatchPullRequest: "demo/project#2256",
		},
	}
	s := requestSnapshot(opener, decision)
	s.Tasks = map[string]Task{"task": {ID: "task", Authority: "beads", Fact: bead}}
	s.Input.Results = append(s.Input.Results, NamedResult{Name: "github", Result: Result{Status: StatusOK, ObservedAt: radarNow, Items: []Item{withdrawn.Items[0], active.Items[0]}}})
	obs := NewObligationState()
	for _, m := range []Model{
		s.ProjectCheck(DefaultConfig(), radarNow, Freshness{}),
		s.ProjectCheckWith(DefaultConfig(), radarNow, Freshness{}, obs),
		s.ProjectCheckWith(DefaultConfig(), radarNow, Freshness{}, obs),
	} {
		if got := radarProblemsOf(t, ProblemPRUnreviewed, m); len(got) != 1 || !strings.Contains(got[0].Text, "#1966") {
			t.Fatalf("recorded withdrawal must suppress only PR #2256: %+v", got)
		}
		if got := radarProblemsOf(t, ProblemPRGreenNeedsApproval, m); len(got) != 1 || !strings.Contains(got[0].Text, "#2256") {
			t.Fatalf("withdrawal must not suppress unrelated PR alerts: %+v", got)
		}
	}
	foreign := decision
	foreign.FromProject = "other"
	m := requestSnapshot(opener, foreign).ProjectCheck(DefaultConfig(), radarNow, Freshness{})
	if m.withdrawnPRs["demo/project#2256"] {
		t.Fatal("foreign-project decision spoofed a local dispatch withdrawal")
	}
	assignee := decision
	assignee.From = "builder"
	assignee.Labels = []string{"done", "withdrawn"}
	m = requestSnapshot(opener, assignee).ProjectCheck(DefaultConfig(), radarNow, Freshness{})
	if m.withdrawnPRs["demo/project#2256"] {
		t.Fatal("assignee decision spoofed a requester/owner withdrawal")
	}
	owner := opener
	owner.From = reservedHuman
	ownerDecision := decision
	ownerDecision.From = reservedHuman
	ownerDecision.Labels = []string{"settled-through"}
	m = requestSnapshot(owner, ownerDecision).ProjectCheck(DefaultConfig(), radarNow, Freshness{})
	if !m.withdrawnPRs["demo/project#2256"] {
		t.Fatal("owner settled-through withdrawal lost its PR identity")
	}
}

func TestMergedPullRequestDoesNotAlertFromStaleOpenCard(t *testing.T) {
	head := "1234567890123456789012345678901234567890"
	open := radarCard(head, "REVIEW_REQUIRED", "SUCCESS")
	merged := open
	merged.Items = append([]Item(nil), open.Items...)
	merged.Items[0].State = StateDone
	merged.Items[0].Reason = Reason{Field: "mergedAt", Text: "merged", Since: radarNow.Add(-time.Minute)}
	merged.Items[0].Evidence = append(append([]Evidence(nil), open.Items[0].Evidence...), Evidence{Field: "mergedAt", Value: radarNow.Add(-time.Minute).Format(time.RFC3339)})
	closed := open
	closed.Items = append([]Item(nil), open.Items...)
	closed.Items[0].State = StateDone
	closed.Items[0].Reason = Reason{Field: "closedAt", Text: "closed", Since: radarNow.Add(-time.Minute)}
	for _, row := range []struct {
		name     string
		terminal Card
	}{
		{name: "merged stale open first", terminal: merged},
		{name: "merged terminal first", terminal: merged},
		{name: "closed stale open first", terminal: closed},
	} {
		t.Run(row.name, func(t *testing.T) {
			cards := []Card{open, row.terminal}
			if row.name == "merged terminal first" {
				cards[0], cards[1] = cards[1], cards[0]
			}
			m := Model{Columns: []ColumnView{{Cards: cards}}}
			if got := radarProblems(m, DefaultConfig(), radarNow); len(got) != 0 {
				t.Fatalf("terminal PR retained stale radar alert: %+v", got)
			}
		})
	}
}

func TestPRReadyNoticeIsOnePerApprovedHead(t *testing.T) {
	m := Model{Columns: []ColumnView{{Cards: []Card{radarCard("1234567890123456789012345678901234567890", "APPROVED", "SUCCESS")}}}}
	got := radarProblemsOf(t, ProblemPRReadyToMerge, m)
	if len(got) != 1 || !strings.Contains(got[0].Text, "#1965") {
		t.Fatalf("ready=%+v", got)
	}
	m.Columns[0].Cards[0].Items[0].Evidence[1].Value = "abcdefabcdefabcdefabcdefabcdefabcdefabcd"
	again := radarProblemsOf(t, ProblemPRReadyToMerge, m)
	if len(again) != 1 || again[0].Incident() == got[0].Incident() {
		t.Fatalf("new head=%+v", again)
	}
	assigned := radarCard("1234567890123456789012345678901234567890", "APPROVED", "SUCCESS")
	assigned.Items = assigned.Items[:1]
	assigned.Owners = []Owner{{Kind: OwnerAgent, Handle: "assigned-builder", Session: "s1"}}
	if linked := radarProblemsOf(t, ProblemPRReadyToMerge, Model{Columns: []ColumnView{{Cards: []Card{assigned}}}}); len(linked) != 1 {
		t.Fatalf("a card-owner-only bead join must still reach readiness: %+v", linked)
	}
}

func TestApprovalMustBeStructuredAndCurrentHeadMergeable(t *testing.T) {
	for _, row := range []struct {
		name                        string
		decision, checks, mergeable string
		isDraft                     bool
	}{{"green approved", "APPROVED", "SUCCESS", "MERGEABLE", false}, {"no approval", "", "SUCCESS", "MERGEABLE", false}, {"changes requested", "CHANGES_REQUESTED", "SUCCESS", "MERGEABLE", false}, {"draft", "APPROVED", "SUCCESS", "MERGEABLE", true}, {"pending", "APPROVED", "PENDING", "MERGEABLE", false}, {"conflict", "APPROVED", "SUCCESS", "CONFLICTING", false}} {
		t.Run(row.name, func(t *testing.T) {
			c := radarCard("1234567890123456789012345678901234567890", row.decision, row.checks)
			if row.isDraft {
				c.Items[0].Evidence = append(c.Items[0].Evidence, Evidence{Field: "isDraft", Value: "true"})
			}
			c.Items[0].Evidence[4].Value = row.mergeable
			again := radarProblemsOf(t, ProblemPRReadyToMerge, Model{Columns: []ColumnView{{Cards: []Card{c}}}})
			want := row.decision == "APPROVED" && row.checks == "SUCCESS" && !row.isDraft && row.mergeable == "MERGEABLE"
			if (len(again) == 1) != want {
				t.Fatalf("ready=%+v", again)
			}
		})
	}
}

func TestGreenWithoutGitHubApprovalNeedsLeadDecision(t *testing.T) {
	for _, decision := range []string{"", "REVIEW_REQUIRED", "CHANGES_REQUESTED"} {
		m := Model{Columns: []ColumnView{{Cards: []Card{radarCard("1234567890123456789012345678901234567890", decision, "SUCCESS")}}}}
		got := radarProblemsOf(t, ProblemPRGreenNeedsApproval, m)
		if len(got) != 1 || len(radarProblemsOf(t, ProblemPRReadyToMerge, m)) != 0 {
			t.Fatalf("%q green needs decision=%+v", decision, got)
		}
	}
	if got := problemLabel(ProblemPRGreenNeedsApproval); got != "PR green, needs approval" {
		t.Fatalf("face label = %q", got)
	}
}

func TestInstructionOverdueLabel(t *testing.T) {
	if got := problemLabel(ProblemInstructionOverdue); got != "Instruction overdue" {
		t.Fatalf("instruction overdue label = %q", got)
	}
}

func TestRedHasHeadFailureAndBeadBuilder(t *testing.T) {
	c := radarCard("1234567890123456789012345678901234567890", "", "FAILURE")
	c.Items[0].Owner = Owner{Kind: OwnerHuman, Handle: "repo-owner"}
	c.Items[0].Evidence = append(c.Items[0].Evidence, Evidence{Field: "ci_failed_name", Value: "lint"}, Evidence{Field: "ci_failed_url", URL: "https://github.com/demo/project/runs/987"})
	forge := c
	forge.Related, forge.Authority = nil, ""
	c.Owners = []Owner{{Kind: OwnerAgent, Handle: "assigned-builder", Session: "session1"}}
	m := Model{Forge: []Card{forge}, Columns: []ColumnView{{Cards: []Card{c}}}}
	got := radarProblemsOf(t, ProblemPRCIFailed, m)
	if len(got) != 1 || got[0].Handle != "assigned-builder" || !strings.Contains(got[0].Text, "1234567890") || !strings.Contains(got[0].Text, "lint") {
		t.Fatalf("red=%+v", got)
	}
	red := radarProblemsOf(t, ProblemPRCIFailed, Model{Forge: []Card{forge}})
	if len(red) != 1 || red[0].Handle != "" || red[0].Session != "" {
		t.Fatalf("unlinked external PR addressed its forge author: %+v", red)
	}
}

// 02mv: the floor asked the lead to find a reviewer while a live seat
// already held an open AMQ review request for the linked pull request.
func TestLinkedPullRequestWithOpenFleetReview(t *testing.T) {
	now := radarNow
	ask := requestMessage("gate", "review_request", "review", "builder", []string{"reviewer"}, "s1", now.Add(-time.Hour))
	s := requestSnapshot(ask)
	pr := radarCard("1234567890123456789012345678901234567890", "", "SUCCESS").Items[0]
	bead := Item{Source: "beads", Ref: Ref{Kind: RefBead, ID: "demo-task"}, State: StateActive}
	pr.Relations = []Relation{{Kind: RelationSameWork, To: bead.Ref, Basis: "pr_trailer"}}
	s.Tasks = map[string]Task{"task": {ID: "task", Authority: "beads", Fact: bead, Attachments: []string{ask.Key}}}
	s.Input.Results = []NamedResult{
		{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: []Item{pr}}},
		{Name: "amq", Result: Result{Status: StatusOK, ObservedAt: now, AMQ: &AMQContext{Sessions: []SessionInfo{{Name: "s1", Path: "/base/s1"}}}, Roster: []RosterEntry{{Session: "s1", Handle: "reviewer", ValidHandle: true, Counted: true, PresenceSource: "notifier_live"}}}},
	}
	m := s.ProjectCheck(DefaultConfig(), now, Freshness{})
	if len(radarProblemsOf(t, ProblemPRUnreviewed, m)) != 0 || len(radarProblemsOf(t, ProblemPRGreenNeedsApproval, m)) != 1 || len(radarProblemsOf(t, ProblemPRReadyToMerge, m)) != 0 {
		t.Fatalf("open review request should suppress reviewer search and preserve missing approval: %+v", radarProblems(m, DefaultConfig(), now))
	}
}

func TestOldUnreviewedOpenPRReachesAllFaces(t *testing.T) {
	c := radarCard("1234567890123456789012345678901234567890", "", "SUCCESS")
	c.Related, c.Authority = nil, ""
	c.Items[0].Owner = Owner{Kind: OwnerUnmapped, Display: "contributor"}
	for _, row := range []struct {
		name   string
		mutate func(*Card)
		want   bool
	}{{"old and zero reviews", func(*Card) {}, true}, {"recent", func(c *Card) { c.Items[0].Evidence[5].Value = radarNow.Add(-30 * time.Minute).Format(time.RFC3339) }, false}, {"review requested", func(c *Card) { c.Items[0].Evidence[6].Value = "1" }, false}, {"submitted review", func(c *Card) { c.Items[0].Evidence[7].Value = "1" }, false}, {"no current head", func(c *Card) { c.Items[0].Evidence[1].Value = "" }, false}} {
		t.Run(row.name, func(t *testing.T) {
			tc := c
			row.mutate(&tc)
			got := radarProblemsOf(t, ProblemPRUnreviewed, Model{Forge: []Card{tc}})
			if len(got) == 1 && got[0].Incident() != `["pr_unreviewed","demo/project#1965@1234567890123456789012345678901234567890"]` {
				t.Errorf("per-head incident = %q", got[0].Incident())
			}
			if (len(got) == 1) != row.want {
				t.Fatalf("unreviewed=%+v", got)
			}
			if !row.want {
				return
			}
			m := Model{Generation: 1, Config: DefaultConfig(), GeneratedAt: radarNow, PublishedAt: radarNow,
				Stations: []Station{{Session: "s1", Handle: "builder"}}, Forge: []Card{tc}}
			var text, html bytes.Buffer
			if err := WriteText(&text, m); err != nil {
				t.Fatal(err)
			}
			if err := WriteHTML(&html, m, ""); err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"PR unreviewed", "PR #1965"} {
				if !strings.Contains(text.String(), want) || !strings.Contains(html.String(), want) {
					t.Errorf("face misses %q", want)
				}
			}
			encoded, err := json.Marshal(got)
			if err != nil || !strings.Contains(string(encoded), `"card_id":"demo/project#1965@1234567890123456789012345678901234567890"`) {
				t.Errorf("JSON = %s (%v)", encoded, err)
			}
		})
	}
}

// A single merge triggered a release notice two minutes later (lz76).
func TestUnreleasedMergeShowsSummaryWithoutReleasePrompt(t *testing.T) {
	c := radarCard("", "", "")
	c.Items[0].Evidence = append(c.Items[0].Evidence,
		Evidence{Field: "mergedAt", Value: radarNow.Add(-2 * time.Minute).Format(time.RFC3339)},
		Evidence{Field: "latest_release", Value: "v1.0.0@" + radarNow.Add(-24*time.Hour).Format(time.RFC3339)})
	m := Model{Generation: 1, Config: DefaultConfig(), GeneratedAt: radarNow, PublishedAt: radarNow,
		Historical: []Card{c}, Flow: []StageView{{ID: StageShipped}}, Stations: []Station{{Session: "s1", Handle: "builder"}}}
	addRadarFlowCards(&m, radarNow)
	if len(m.Unreleased) != 1 || m.Unreleased[0].Count != 1 || len(m.Next) != 0 {
		t.Fatalf("unreleased=%+v next=%+v", m.Unreleased, m.Next)
	}
	problems, err := Check(m, m.Config, radarNow)
	if err != nil || len(problems) != 0 {
		t.Fatalf("notifying check for one merged PR = %+v, %v", problems, err)
	}
	if nextViewFields(m)["unreleased"] == nil || flowViewFields(m)["unreleased"] == nil || statusForModel(m).Unreleased == nil {
		t.Fatal("JSON view lost the release summary")
	}
	var next, flow, status, html bytes.Buffer
	if err := WriteViewText(&next, m, "next"); err != nil {
		t.Fatal(err)
	}
	if err := WriteViewText(&flow, m, "flow"); err != nil {
		t.Fatal(err)
	}
	if err := WriteViewText(&status, m, "status"); err != nil {
		t.Fatal(err)
	}
	if err := WriteHTML(&html, m, ""); err != nil {
		t.Fatal(err)
	}
	for name, face := range map[string]string{"next": next.String(), "flow": flow.String(), "status": status.String()} {
		for _, want := range []string{"2 min ago", "v1.0.0", "1 merged PR"} {
			if !strings.Contains(face, want) {
				t.Errorf("%s misses %q", name, want)
			}
		}
		if strings.Contains(face, "scripts/release.sh") {
			t.Errorf("%s prompted for a release", name)
		}
	}
	// The web board has no Work page; Health names the unreleased merges
	// without the merge age and without a release prompt.
	health := viewHTML(t, html.String(), `<section class="view view-status"`)
	if !strings.Contains(health, "Unreleased demo/project") || !strings.Contains(health, "since v1.0.0.") {
		t.Error("Health misses the release summary")
	}
	// Merges that wait for a release are a normal state, not stopped work.
	if !strings.Contains(health, `<span class="status-machine-state quiet">not released</span>`) {
		t.Error("Health marks the unreleased merges as stopped work")
	}
	if strings.Contains(html.String(), "scripts/release.sh") {
		t.Error("page prompted for a release")
	}
}

func TestNotifyCardTransitionsDeliverOnce(t *testing.T) {
	const repo = "github.com/demo/project"
	pr := func(number int, evidence ...Evidence) Item {
		return Item{Source: "github", Ref: Ref{Kind: RefForge, ID: fmt.Sprintf("%s#%d", repo, number)},
			Evidence: append([]Evidence{{Field: "type", Value: ForgePullRequest, URL: fmt.Sprintf("https://%s/pull/%d", repo, number)},
				{Field: "headRefOid", Value: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}, {Field: "mergeable", Value: "CONFLICTING"},
				{Field: "mergeStateStatus", Value: "DIRTY"}, {Field: "createdAt", Value: radarNow.Add(-time.Hour).Format(time.RFC3339)}}, evidence...)}
	}
	builder := Owner{Kind: OwnerAgent, Handle: "builder", Session: "s1"}
	model := Model{Generation: 1, PublishedAt: radarNow.Add(-time.Minute),
		Sources: []SourceView{{Name: "github", Status: StatusOK}, {Name: "beads", Status: StatusOK}, {Name: "usage", Partial: true}},
		Forge: []Card{{ID: "stacked-pulls", current: true, Owners: []Owner{builder}, Items: []Item{
			pr(11, Evidence{Field: "headRefName", Value: "fix/base"}, Evidence{Field: "baseRefName", Value: "main"}, Evidence{Field: "defaultBranch", Value: "main"}, Evidence{Field: "mergedAt", Value: radarNow.Add(-time.Minute).Format(time.RFC3339)}, Evidence{Field: "merge_sha", Value: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}),
			pr(12, Evidence{Field: "headRefName", Value: "fix/stacked"}, Evidence{Field: "baseRefName", Value: "fix/base"}, Evidence{Field: "defaultBranch", Value: "main"}),
		}}}}
	originalBase := model.Forge[0].Items[0]
	model.Forge[0].Items[0].Evidence = append(model.Forge[0].Items[0].Evidence, Evidence{Field: "fork_head", Value: "true"})
	for _, problem := range radarProblems(model, DefaultConfig(), radarNow) {
		if problem.Kind == ProblemStackBaseMerged {
			t.Fatal("fork head was treated as a stacked base")
		}
	}
	model.Forge[0].Items[0] = originalBase
	stackedMerge := model.Forge[0].Items[0]
	stackedMerge.State = StateDone
	stackedMerge.Evidence = append(stackedMerge.Evidence, Evidence{Field: "default_base_merge", Value: "false"})
	if _, _, acceptable := flowStage(stackedMerge, nil, radarNow.Add(-time.Hour)); acceptable {
		t.Fatal("stack base merge became a shipped card")
	}
	base := Item{Source: "beads", Ref: Ref{Kind: RefBead, ID: "demo-dep"}, State: StateDone, Reason: Reason{Since: radarNow.Add(-time.Minute)}}
	blocked := Item{Source: "beads", Ref: Ref{Kind: RefBead, ID: "demo-card"}, State: StateBlocked, Owner: builder,
		Relations: []Relation{{Basis: "blocks", To: Ref{Kind: RefBead, ID: "demo-dep"}}}}
	card := Card{ID: "bead:demo-card", current: true, Stage: StageReady, Title: "Next card", Items: []Item{blocked}}
	card.Owners = []Owner{builder}
	store, ctx := noticeStore(t), context.Background()
	plan, runner := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "builder", ValidHandle: true})
	plan.Projected = func(Snapshot, time.Time) Model { return model }
	now := radarNow
	plan.Now = func() time.Time { return now }
	now = now.Add(plan.Config.ReadyGrace + time.Minute)
	for pass := 0; pass < 2; pass++ {
		report := Notify(ctx, plan)
		if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 1 {
			t.Fatalf("stack pass=%d: report=%+v notice=%v calls=%+v", pass, report.Err, report.NoticeErr, runner.calls)
		}
	}
	body := runner.calls[0].body
	for _, want := range []string{"PR #12", "base PR #11", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "CONFLICTING", "DIRTY", "merge main", "re-request review"} {
		if !strings.Contains(body, want) {
			t.Errorf("stack notice %q lacks %q", body, want)
		}
	}
	if runner.calls[0].argv[5] != "builder" {
		t.Fatalf("stack recipient = %q", runner.calls[0].argv[5])
	}
	model.Forge[0].Owners = nil
	model.Forge[0].Items[0].Evidence[len(model.Forge[0].Items[0].Evidence)-1].Value = "cccccccccccccccccccccccccccccccccccccccc"
	model.Forge[0].Items[1].Owner = Owner{Kind: OwnerContributor}
	contributorReport := Notify(ctx, plan)
	if contributorReport.Err != nil || contributorReport.NoticeErr != nil || len(runner.calls) != 2 || runner.calls[1].argv[5] != "lead" {
		t.Fatalf("contributor stacked PR was not lead-routed: %+v %+v", contributorReport, runner.calls)
	}
	runner.calls = nil
	model.Forge = nil
	base.State = StateOpenUnowned
	model.Historical = []Card{{Items: []Item{base}}}
	model.Columns = []ColumnView{{Cards: []Card{card}}}
	plan.Projected = func(Snapshot, time.Time) Model { return model }
	report := Notify(ctx, plan)
	if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 0 {
		t.Fatalf("open dependency delivered: %+v %+v", report, runner.calls)
	}
	plan.Session = "s2"
	plan.Roster = []RosterEntry{{Session: "s2", Handle: "floor", ValidHandle: true},
		{Session: "s2", Handle: "lead", ValidHandle: true}, {Session: "s2", Handle: "builder", ValidHandle: true}}
	report = Notify(ctx, plan)
	plan.Session = "s1"
	plan.Roster = append(plan.Roster, RosterEntry{Session: "s1", Handle: "floor", ValidHandle: true},
		RosterEntry{Session: "s1", Handle: "lead", ValidHandle: true}, RosterEntry{Session: "s1", Handle: "builder", ValidHandle: true})
	if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 0 {
		t.Fatalf("foreign-session dependency delivered: %+v %+v", report, runner.calls)
	}
	base.State, blocked.State = StateDone, StateQueued
	model.Historical[0].Items[0] = base
	card.Items[0] = blocked
	if problems := radarUnblockedCards(model); len(problems) != 1 {
		t.Fatalf("closed dependency problems = %+v", problems)
	}
	for pass := 0; pass < 2; pass++ {
		report := Notify(ctx, plan)
		if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 1 {
			t.Fatalf("dependency pass=%d: report=%+v notice=%v calls=%+v", pass, report.Err, report.NoticeErr, runner.calls)
		}
	}
	if runner.calls[0].argv[5] != "builder" || !strings.Contains(runner.calls[0].body, "unblocked: demo-dep closed") {
		t.Fatalf("dependency notice = %+v", runner.calls[0])
	}
	delivered, err := store.readDelivered()
	if err != nil || delivered[plan.deliveredPair(`["card_unblocked","unblocked:bead:demo-card:demo-dep"]`, "builder")].IsZero() {
		t.Fatalf("dependency delivery was not retained: %+v, %v", delivered, err)
	}
}

// agent-message-queue-f7ug: transient mergeable/checks flickers on the same PR
// head pruned the delivered ledger and re-sent pr_green_needs_approval 4 times.
func TestPRNoticesDeduplicatePerHeadAcrossTransientFlickers(t *testing.T) {
	headA := "4d1bfdf2d59a20fe58c9992fba32930c1d722bc5"
	headB := "9999999999999999999999999999999999999999"
	c := radarCard(headA, "REVIEW_REQUIRED", "SUCCESS")
	c.Items[0].Evidence[7].Value = "1" // already has a review so only pr_green_needs_approval fires
	model := Model{
		Generation:  1,
		PublishedAt: radarNow.Add(-time.Minute),
		Sources:     []SourceView{{Name: "github", Status: StatusOK}},
		Columns:     []ColumnView{{Cards: []Card{c}}},
	}

	store := noticeStore(t)
	plan, runner := noticeTestPlan(t, store)
	plan.Recipients = []string{"lead"}
	plan.Now = func() time.Time { return radarNow }
	plan.Projected = func(Snapshot, time.Time) Model { return model }
	plan.PRHeadOpen = func(context.Context, string, int, string) bool { return true }

	// 4 passes on the same head with transient UNKNOWN/PENDING flickers -> 1 notice total.
	states := []struct{ mergeable, checks string }{
		{"MERGEABLE", "SUCCESS"},
		{"UNKNOWN", "SUCCESS"},
		{"MERGEABLE", "SUCCESS"},
		{"MERGEABLE", "PENDING"},
		{"MERGEABLE", "SUCCESS"},
		{"MERGEABLE", "SUCCESS"},
	}
	for i, st := range states {
		model.Columns[0].Cards[0].Items[0].Evidence[4].Value = st.mergeable
		model.Columns[0].Cards[0].Items[0].Evidence[3].Value = st.checks
		report := Notify(context.Background(), plan)
		if report.Err != nil || report.NoticeErr != nil {
			t.Fatalf("pass %d: err=%v noticeErr=%v", i, report.Err, report.NoticeErr)
		}
	}
	if len(runner.calls) != 1 {
		t.Fatalf("same head sent %d notices across flickers, want 1: %+v", len(runner.calls), runner.calls)
	}

	// Pushing a new head notifies once for headB and prunes old headA.
	model.Columns[0].Cards[0].Items[0].Evidence[1].Value = headB
	model.Columns[0].Cards[0].Items[0].Evidence[4].Value = "MERGEABLE"
	model.Columns[0].Cards[0].Items[0].Evidence[3].Value = "SUCCESS"
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 2 {
		t.Fatalf("new head: calls=%d err=%v noticeErr=%v", len(runner.calls), report.Err, report.NoticeErr)
	}
	delivered, err := store.readDelivered()
	if err != nil {
		t.Fatal(err)
	}
	if !delivered[plan.deliveredPair(`["pr_green_needs_approval","demo/project#1965@`+headA+`"]`, "lead")].IsZero() {
		t.Fatalf("stale headA entry was not pruned after head advanced to headB: %+v", delivered)
	}
}

// agent-message-queue-f7ug: AMQ review_response verdicts count for unreviewed
// and approval state; CHANGES REQUESTED over AMQ means waiting on builder, not
// waiting on the lead for approval.
func TestAMQReviewResponsesCountForUnreviewedAndChangesRequested(t *testing.T) {
	now := radarNow
	headA := "4d1bfdf2d59a20fe58c9992fba32930c1d722bc5"

	buildSnapshot := func(head string, msgs ...Message) Snapshot {
		s := requestSnapshot(msgs...)
		pr := radarCard(head, "REVIEW_REQUIRED", "SUCCESS").Items[0]
		pr.Ref.ID = "github.com/demo/project#2088"
		pr.Evidence[0].URL = "https://github.com/demo/project/pull/2088"
		bead := Item{Source: "beads", Ref: Ref{Kind: RefBead, ID: "demo-emwj"}, State: StateActive, Owner: Owner{Kind: OwnerAgent, Handle: "builder", Session: "s1"}}
		pr.Relations = []Relation{{Kind: RelationSameWork, To: bead.Ref, Basis: "pr_trailer"}}
		s.Tasks = map[string]Task{"task": {ID: "task", Authority: "beads", Fact: bead}}
		s.Input.Results = []NamedResult{
			{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: []Item{pr}}},
			{Name: "amq", Result: Result{Status: StatusOK, ObservedAt: now, AMQ: &AMQContext{Sessions: []SessionInfo{{Name: "s1", Path: "/base/s1"}}}, Roster: []RosterEntry{
				{Session: "s1", Handle: "builder", ValidHandle: true, Counted: true, PresenceSource: "notifier_live"},
				{Session: "s1", Handle: "reviewer", ValidHandle: true, Counted: true, PresenceSource: "notifier_live"},
			}}},
		}
		return s
	}

	t.Run("AMQ changes requested suppresses lead approval and unreviewed alarms until new head", func(t *testing.T) {
		req := requestMessage("req-2088", format.KindReviewRequest, "Review PR #2088", "builder", []string{"reviewer"}, "s1", now.Add(-50*time.Minute))
		resp := Message{
			Key: "s1#resp-2088", Namespace: "s1", Session: "s1", ID: "resp-2088",
			Kind: format.KindReviewResponse, From: "reviewer", To: []string{"builder"},
			Thread: req.Thread, Subject: "Re: Review PR #2088",
			Body:    "HOLD / Changes requested on " + headA + ":\n1. Fix session check.",
			Refs:    []string{req.ID},
			Created: now.Add(-20 * time.Minute).Format(time.RFC3339),
			Copies:  []MessageCopy{{Session: "s1", Agents: []string{"builder", "reviewer"}}},
		}
		m := buildSnapshot(headA, req, resp).ProjectCheck(DefaultConfig(), now, Freshness{})
		if got := radarProblemsOf(t, ProblemPRGreenNeedsApproval, m); len(got) != 0 {
			t.Fatalf("changes requested over AMQ still alerted lead for approval: %+v", got)
		}
		if got := radarProblemsOf(t, ProblemPRUnreviewed, m); len(got) != 0 {
			t.Fatalf("reviewed PR still fired pr_unreviewed: %+v", got)
		}

		// Persisted snapshots omit Body and keep Derived.Summary: changes requested still applies.
		persisted := resp
		persisted.Derived = &MessageDerived{Summary: Sentence(resp.Body)}
		persisted.Body = ""
		mPersisted := buildSnapshot(headA, req, persisted).ProjectCheck(DefaultConfig(), now, Freshness{})
		if got := radarProblemsOf(t, ProblemPRGreenNeedsApproval, mPersisted); len(got) != 0 {
			t.Fatalf("persisted snapshot changes requested still alerted lead: %+v", got)
		}

		// Same reviewer later sending GO on the same head clears their changes_requested hold.
		respGo := Message{
			Key: "s1#resp-2088-go", Namespace: "s1", Session: "s1", ID: "resp-2088-go",
			Kind: format.KindReviewResponse, From: "reviewer", To: []string{"builder"},
			Thread: req.Thread, Subject: "Re: Review PR #2088",
			Body:    "GO on " + headA,
			Refs:    []string{req.ID},
			Created: now.Add(-5 * time.Minute).Format(time.RFC3339),
			Copies:  []MessageCopy{{Session: "s1", Agents: []string{"builder", "reviewer"}}},
		}
		mCleared := buildSnapshot(headA, req, resp, respGo).ProjectCheck(DefaultConfig(), now, Freshness{})
		if got := radarProblemsOf(t, ProblemPRGreenNeedsApproval, mCleared); len(got) != 0 {
			t.Fatalf("later GO on same head did not clear approval request: got=%+v", got)
		}
		if got := radarProblemsOf(t, ProblemPRReadyToMerge, mCleared); len(got) != 1 {
			t.Fatalf("later GO on same head did not establish readiness: got=%+v", got)
		}
		if got := radarProblemsOf(t, ProblemPRUnreviewed, mCleared); len(got) != 0 {
			t.Fatalf("later GO on same head fired pr_unreviewed: %+v", got)
		}

		// A later review_response with only a progress note (no verdict) does
		// not clear the same reviewer's hold on the same head, and alone does
		// not suppress pr_unreviewed.
		note := resp
		note.ID, note.Key = "resp-2088-note", "s1#resp-2088-note"
		note.Body = "I will check again on " + headA
		note.Created = now.Add(-10 * time.Minute).Format(time.RFC3339)
		mNote := buildSnapshot(headA, req, resp, note).ProjectCheck(DefaultConfig(), now, Freshness{})
		if got := radarProblemsOf(t, ProblemPRGreenNeedsApproval, mNote); len(got) != 0 {
			t.Fatalf("later non-verdict note cleared hold: got=%+v", got)
		}
		mNoteOnly := buildSnapshot(headA, req, note).ProjectCheck(DefaultConfig(), now, Freshness{})
		if got := radarProblemsOf(t, ProblemPRUnreviewed, mNoteOnly); len(got) != 1 {
			t.Fatalf("standalone progress note suppressed pr_unreviewed: got=%+v", got)
		}

		// agent-message-queue-ha67: a typed transfer retires only the sending
		// seat's review; it is not evidence that anyone reviewed the head.
		transfer := note
		transfer.ID, transfer.Key = "resp-2088-transfer", "s1#resp-2088-transfer"
		transfer.Body = "Transferred to agy"
		transfer.Context = map[string]any{boardcontract.ReviewVerdictKey: map[string]any{
			"verdict": boardcontract.ReviewVerdictTransferred, "commit": headA, "transfer_to": "agy",
		}}
		mTransferOnly := buildSnapshot(headA, req, transfer).ProjectCheck(DefaultConfig(), now, Freshness{})
		if got := radarProblemsOf(t, ProblemPRUnreviewed, mTransferOnly); len(got) != 1 {
			t.Fatalf("standalone typed transfer suppressed pr_unreviewed: got=%+v", got)
		}
		for _, messages := range [][]Message{{req, resp, transfer}, {req, transfer, resp}} {
			mTransferredHold := buildSnapshot(headA, messages...).ProjectCheck(DefaultConfig(), now, Freshness{})
			reviewed := mTransferredHold.reviewedPRs["github.com/demo/project#2088"]
			if reviewed.reviewedHead || reviewed.priorHead != nil || len(reviewed.bySeat) != 0 {
				t.Fatalf("transferred hold remained review evidence: %+v", reviewed)
			}
		}
		shortHold := resp
		shortHold.Body = "HOLD on " + headA[:12]
		for _, messages := range [][]Message{{req, shortHold, transfer}, {req, transfer, shortHold}} {
			mShortHold := buildSnapshot(headA, messages...).ProjectCheck(DefaultConfig(), now, Freshness{})
			reviewed := mShortHold.reviewedPRs["github.com/demo/project#2088"]
			// A short prose token is unknown, not a distinct historical commit:
			// it is dropped before indexing, so it produces no observation and no
			// prior, and the full-head transfer still retires the seat's review.
			if reviewed.reviewedHead || reviewed.priorHead != nil || len(reviewed.bySeat) != 0 {
				t.Fatalf("short-head hold survived its full-head transfer: %+v", reviewed)
			}
		}
		oldHeadTransfer := transfer
		oldHeadTransfer.Context = map[string]any{boardcontract.ReviewVerdictKey: map[string]any{
			"verdict": boardcontract.ReviewVerdictTransferred, "commit": "1234567890123456789012345678901234567890", "transfer_to": "agy",
		}}
		mOldHeadTransfer := buildSnapshot(headA, req, resp, oldHeadTransfer).ProjectCheck(DefaultConfig(), now, Freshness{})
		if reviewed := mOldHeadTransfer.reviewedPRs["github.com/demo/project#2088"]; !reviewed.reviewedHead {
			t.Fatalf("old-head transfer retired current-head review: %+v", reviewed)
		}
		other := resp
		other.ID, other.Key, other.From = "resp-2088-other", "s1#resp-2088-other", "agy"
		other.Copies = []MessageCopy{{Session: "s1", Agents: []string{"builder", "reviewer", "agy"}}}
		mOtherReview := buildSnapshot(headA, req, other, transfer).ProjectCheck(DefaultConfig(), now, Freshness{})
		otherReviewed := mOtherReview.reviewedPRs["github.com/demo/project#2088"]
		if !otherReviewed.reviewedHead || otherReviewed.priorSeat.Handle != "agy" || len(otherReviewed.bySeat) != 1 {
			t.Fatalf("transfer erased another reviewer's evidence: %+v", otherReviewed)
		}

		// Explicit leading GO takes precedence over explanatory prose like "no blocking findings".
		goProse := resp
		goProse.ID, goProse.Key = "resp-2088-go-prose", "s1#resp-2088-go-prose"
		goProse.Body = "GO on " + headA + " - no blocking findings."
		mGoProse := buildSnapshot(headA, req, goProse).ProjectCheck(DefaultConfig(), now, Freshness{})
		if got := radarProblemsOf(t, ProblemPRGreenNeedsApproval, mGoProse); len(got) != 0 {
			t.Fatalf("explicit GO with prose still requested approval: got=%+v", got)
		}
		if got := radarProblemsOf(t, ProblemPRReadyToMerge, mGoProse); len(got) != 1 {
			t.Fatalf("explicit GO with prose did not establish readiness: got=%+v", got)
		}
		if got := radarProblemsOf(t, ProblemPRUnreviewed, mGoProse); len(got) != 0 {
			t.Fatalf("explicit GO with prose fired pr_unreviewed: got=%+v", got)
		}
	})

	t.Run("short prose token is not promoted to the current head", func(t *testing.T) {
		req := requestMessage("req-2088", format.KindReviewRequest, "Review PR #2088", "builder", []string{"reviewer"}, "s1", now.Add(-50*time.Minute))
		// A GO carried only in prose as a short (12-hex) token must not mark the
		// current head reviewed, even though it is a prefix of the head.
		shortGo := Message{
			Key: "s1#resp-2088-short", Namespace: "s1", Session: "s1", ID: "resp-2088-short",
			Kind: format.KindReviewResponse, From: "reviewer", To: []string{"builder"},
			Thread: req.Thread, Subject: "Re: Review PR #2088",
			Body:    "GO on " + headA[:12],
			Refs:    []string{req.ID},
			Created: now.Add(-5 * time.Minute).Format(time.RFC3339),
			Copies:  []MessageCopy{{Session: "s1", Agents: []string{"builder", "reviewer"}}},
		}
		m := buildSnapshot(headA, req, shortGo).ProjectCheck(DefaultConfig(), now, Freshness{})
		unreviewed := radarProblemsOf(t, ProblemPRUnreviewed, m)
		if len(unreviewed) != 1 {
			t.Fatalf("short prose token suppressed pr_unreviewed (promoted to current): got=%+v", unreviewed)
		}
		reviewed := m.reviewedPRs["github.com/demo/project#2088"]
		if reviewed.reviewedHead {
			t.Fatalf("short prose token marked the current head reviewed: %+v", reviewed)
		}
		// A short token is unknown, not a distinct historical commit: it leaves
		// no prior observation, so the pr_unreviewed notice is the ordinary
		// re-review request, not a false "head moved" routed to the reviewer.
		if reviewed.priorHead != nil {
			t.Fatalf("short prose token left a prior observation (would fire head-moved): %+v", reviewed)
		}
		for _, p := range unreviewed {
			if strings.Contains(p.Text, "has moved to head") || p.Handle == "reviewer" {
				t.Fatalf("short prose token produced a false head-moved notice to the reviewer: %+v", p)
			}
		}
		// A full-head GO on the same messages does mark it reviewed.
		fullGo := shortGo
		fullGo.ID, fullGo.Key = "resp-2088-full", "s1#resp-2088-full"
		fullGo.Body = "GO on " + headA
		mFull := buildSnapshot(headA, req, fullGo).ProjectCheck(DefaultConfig(), now, Freshness{})
		if got := radarProblemsOf(t, ProblemPRUnreviewed, mFull); len(got) != 0 {
			t.Fatalf("full-head GO fired pr_unreviewed: got=%+v", got)
		}
		// A full 64-hex head GO must also be recognized, not left unreviewed.
		head64 := headA + headA[:24]
		req64 := requestMessage("req-2088-64", format.KindReviewRequest, "Review PR #2088", "builder", []string{"reviewer"}, "s1", now.Add(-50*time.Minute))
		go64 := requestMessage("resp-2088-go64", format.KindReviewResponse, req64.Thread, "reviewer", []string{"builder"}, "s1", now.Add(-5*time.Minute), req64.ID)
		go64.Subject = "Re: Review PR #2088"
		go64.Body = "GO on " + head64
		m64 := buildSnapshot(head64, req64, go64).ProjectCheck(DefaultConfig(), now, Freshness{})
		if got := radarProblemsOf(t, ProblemPRUnreviewed, m64); len(got) != 0 {
			t.Fatalf("full 64-hex head GO fired pr_unreviewed: got=%+v", got)
		}
	})

	t.Run("explicit short reply token does not inherit the parent prose head", func(t *testing.T) {
		// Parent and reply share the /base namespace so the parent join actually
		// happens. The parent subject names the full current head; the reply uses
		// the real CLI default subject ("Re: " + req.Subject), which quotes that
		// head, and its body explicitly names a short token. The explicit short
		// body token is unknown, so the reply must not inherit the quoted subject
		// head (or the parent prose head) and be promoted. Cover keyword-led,
		// Markdown-backtick-wrapped, bare, punctuation-terminated, pure-decimal,
		// PR-ref-plus-token, and embedded-full-id token forms.
		for _, body := range []string{"GO on deadbee12345", "GO on `deadbee12345`", "GO on abc123", "GO deadbee12345", "GO abc123", "GO deadbee12345.", "GO on 60941537359", "GO #2088 deadbee12345", "GO on " + headA + "xyz"} {
			req := requestMessage("req-2088p", format.KindReviewRequest, "Review PR #2088", "builder", []string{"reviewer"}, "s1", now.Add(-50*time.Minute))
			req.Subject = "Review PR #2088 at " + headA
			reply := requestMessage("resp-2088p", format.KindReviewResponse, req.Thread, "reviewer", []string{"builder"}, "s1", now.Add(-5*time.Minute), req.ID)
			reply.Subject = "Re: " + req.Subject
			reply.Body = body
			m := buildSnapshot(headA, req, reply).ProjectCheck(DefaultConfig(), now, Freshness{})
			unreviewed := radarProblemsOf(t, ProblemPRUnreviewed, m)
			if len(unreviewed) != 1 {
				t.Fatalf("body %q: explicit short reply token inherited the quoted/parent head and suppressed pr_unreviewed: got=%+v", body, unreviewed)
			}
			if reviewed := m.reviewedPRs["github.com/demo/project#2088"]; reviewed.reviewedHead {
				t.Fatalf("body %q: explicit short reply token marked the current head reviewed: %+v", body, reviewed)
			}
		}
		// A reply with no commit reference of its own does inherit the parent's
		// full prose head and is recognized.
		req := requestMessage("req-2088p", format.KindReviewRequest, "Review PR #2088", "builder", []string{"reviewer"}, "s1", now.Add(-50*time.Minute))
		req.Subject = "Review PR #2088 at " + headA
		noRef := requestMessage("resp-2088n", format.KindReviewResponse, req.Thread, "reviewer", []string{"builder"}, "s1", now.Add(-5*time.Minute), req.ID)
		noRef.Subject = "Re: Review PR #2088"
		noRef.Body = "GO"
		mInherit := buildSnapshot(headA, req, noRef).ProjectCheck(DefaultConfig(), now, Freshness{})
		if got := radarProblemsOf(t, ProblemPRUnreviewed, mInherit); len(got) != 0 {
			t.Fatalf("reply with no commit reference did not inherit the parent prose head: got=%+v", got)
		}
	})

	t.Run("structured stale parent head is not overridden by current-head prose", func(t *testing.T) {
		// The parent carries a structured handoff for an OLD full head, while its
		// prose subject names the current head. The structured handoff is
		// authoritative: the old head stays stale, so the current head remains
		// unreviewed even though the reply prose names it.
		req := requestMessage("req-2088s", format.KindReviewRequest, "Review PR #2088", "builder", []string{"reviewer"}, "s1", now.Add(-50*time.Minute))
		req.Subject = "Review PR #2088 at " + headA
		req.Context = map[string]any{boardcontract.HandoffKey: map[string]any{"commit": strings.Repeat("b", 40)}}
		reply := requestMessage("resp-2088s", format.KindReviewResponse, req.Thread, "reviewer", []string{"builder"}, "s1", now.Add(-5*time.Minute), req.ID)
		reply.Subject = "Re: " + req.Subject
		reply.Body = "GO on " + headA
		m := buildSnapshot(headA, req, reply).ProjectCheck(DefaultConfig(), now, Freshness{})
		if got := radarProblemsOf(t, ProblemPRUnreviewed, m); len(got) != 1 {
			t.Fatalf("current-head prose overrode the structured stale parent head and suppressed pr_unreviewed: got=%+v", got)
		}
		if reviewed := m.reviewedPRs["github.com/demo/project#2088"]; reviewed.reviewedHead {
			t.Fatalf("structured stale parent head was promoted to current: %+v", reviewed)
		}
	})

	t.Run("plain GO with stale structured parent stays stale", func(t *testing.T) {
		// No SHA in the reply at all: a structured parent handoff short-circuits
		// prose, so the stale structured head is retained and the current head
		// (named only in the quoted subject) is NOT promoted.
		req := requestMessage("req-2088t", format.KindReviewRequest, "Review PR #2088", "builder", []string{"reviewer"}, "s1", now.Add(-50*time.Minute))
		req.Subject = "Review PR #2088 at " + headA
		req.Context = map[string]any{boardcontract.HandoffKey: map[string]any{"commit": strings.Repeat("b", 40)}}
		reply := requestMessage("resp-2088t", format.KindReviewResponse, req.Thread, "reviewer", []string{"builder"}, "s1", now.Add(-5*time.Minute), req.ID)
		reply.Subject = "Re: " + req.Subject
		reply.Body = "GO"
		m := buildSnapshot(headA, req, reply).ProjectCheck(DefaultConfig(), now, Freshness{})
		if got := radarProblemsOf(t, ProblemPRUnreviewed, m); len(got) != 1 {
			t.Fatalf("plain GO inherited quoted current prose over stale structured handoff: got=%+v", got)
		}
		if reviewed := m.reviewedPRs["github.com/demo/project#2088"]; reviewed.reviewedHead {
			t.Fatalf("plain GO promoted stale structured parent to current: %+v", reviewed)
		}
	})

	t.Run("plain GO with current structured parent is reviewed without prose SHA", func(t *testing.T) {
		// A structured parent handoff for the CURRENT head needs no SHA in prose:
		// plain GO is reviewed against the structured head.
		req := requestMessage("req-2088u", format.KindReviewRequest, "Review PR #2088", "builder", []string{"reviewer"}, "s1", now.Add(-50*time.Minute))
		req.Subject = "Review PR #2088"
		req.Context = map[string]any{boardcontract.HandoffKey: map[string]any{"commit": headA}}
		reply := requestMessage("resp-2088u", format.KindReviewResponse, req.Thread, "reviewer", []string{"builder"}, "s1", now.Add(-5*time.Minute), req.ID)
		reply.Subject = "Re: " + req.Subject
		reply.Body = "GO"
		m := buildSnapshot(headA, req, reply).ProjectCheck(DefaultConfig(), now, Freshness{})
		if got := radarProblemsOf(t, ProblemPRUnreviewed, m); len(got) != 0 {
			t.Fatalf("plain GO lost current structured parent: got=%+v", got)
		}
	})

	t.Run("AMQ review_response suppresses pr_unreviewed while builder self-reply does not", func(t *testing.T) {
		req := requestMessage("req-2093", format.KindReviewRequest, "Review PR #2088", "builder", []string{"reviewer"}, "s1", now.Add(-90*time.Minute))
		req.Context = map[string]any{boardcontract.HandoffKey: map[string]any{"commit": headA}}
		resp := Message{
			Key: "s1#resp-go", Namespace: "s1", Session: "s1", ID: "resp-go",
			Kind: format.KindReviewResponse, From: "reviewer", To: []string{"builder"},
			Thread: req.Thread, Subject: "Re: Review PR #2088",
			Body:    "GO on " + headA,
			Refs:    []string{req.ID},
			Context: map[string]any{boardcontract.ReviewVerdictKey: map[string]any{"verdict": boardcontract.ReviewVerdictGo, "commit": headA}},
			Created: now.Add(-30 * time.Minute).Format(time.RFC3339),
			Copies:  []MessageCopy{{Session: "s1", Agents: []string{"builder", "reviewer"}}},
		}
		m := buildSnapshot(headA, req, resp).ProjectCheck(DefaultConfig(), now, Freshness{})
		if got := radarProblemsOf(t, ProblemPRUnreviewed, m); len(got) != 0 {
			t.Fatalf("AMQ review_response verdict still fired pr_unreviewed: %+v", got)
		}
		// AMQ GO establishes fleet readiness without changing GitHub reviewDecision.
		if got := radarProblemsOf(t, ProblemPRGreenNeedsApproval, m); len(got) != 0 {
			t.Fatalf("AMQ GO with GitHub REVIEW_REQUIRED: got=%+v, want no approval request", got)
		}
		if got := radarProblemsOf(t, ProblemPRReadyToMerge, m); len(got) != 1 {
			t.Fatalf("AMQ GO with GitHub REVIEW_REQUIRED: got=%+v, want pr_ready_to_merge", got)
		}

		// Builder sending a self review_response must not suppress pr_unreviewed.
		selfResp := resp
		selfResp.Key, selfResp.ID, selfResp.From = "s1#resp-self", "resp-self", "builder"
		mSelf := buildSnapshot(headA, selfResp).ProjectCheck(DefaultConfig(), now, Freshness{})
		if got := radarProblemsOf(t, ProblemPRUnreviewed, mSelf); len(got) != 1 {
			t.Fatalf("builder self-response suppressed pr_unreviewed: %+v", got)
		}
	})
}

func TestThirdChangesRequestedRoundAlertsLeadAndGOSettlesIt(t *testing.T) {
	now := radarNow
	card := radarCard("4444444444444444444444444444444444444444", "CHANGES_REQUESTED", "SUCCESS")
	req := requestMessage("req-rounds", format.KindReviewRequest, "review-rounds", "builder", []string{"reviewer"}, "s1", now.Add(-2*time.Hour))
	req.Context = map[string]any{boardcontract.HandoffKey: map[string]any{"pull_request": "https://github.com/demo/project/pull/1965"}}
	messages := []Message{req}
	for round := 1; round <= 3; round++ {
		head := fmt.Sprintf("%040x", round)
		resp := requestMessage(fmt.Sprintf("resp-round-%d", round), format.KindReviewResponse, req.Thread, "reviewer", []string{"builder"}, "s1", now.Add(time.Duration(round)*time.Minute), req.ID)
		resp.Context = map[string]any{boardcontract.ReviewVerdictKey: map[string]any{"verdict": boardcontract.ReviewVerdictChangesRequested, "commit": head}}
		messages = append(messages, resp)
	}
	s := requestSnapshot(messages...)
	s.Input.Results = append(s.Input.Results, NamedResult{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: card.Items}})
	compact := s
	compact.Messages = nil
	compact.watch = newWatchIndex()
	secondRequest := requestMessage("req-other-pr", format.KindReviewRequest, req.Thread, "builder", []string{"reviewer"}, "s1", now.Add(-90*time.Minute))
	secondRequest.Context = map[string]any{boardcontract.HandoffKey: map[string]any{"pull_request": "https://github.com/demo/project/pull/1966"}}
	compact.watch.putMessage(messages[0])
	compact.watch.putMessage(secondRequest)
	for _, message := range messages[1:] {
		compact.watch.putMessage(message)
	}
	var compactKeys []string
	for key := range compact.reviewResponseKeys(map[string]*openPRTarget{"github.com/demo/project#1965": {refID: "github.com/demo/project#1965", head: "4444444444444444444444444444444444444444"}}, map[int][]string{1965: {"github.com/demo/project#1965"}}) {
		compactKeys = append(compactKeys, key)
	}
	if len(compactKeys) != 3 {
		t.Fatalf("compact watch admitted %d historical review responses, want 3", len(compactKeys))
	}
	explicitResponse := messages[1]
	explicitResponse.Key, explicitResponse.ID = "/base#resp-explicit", "resp-explicit"
	explicitResponse.Context[boardcontract.HandoffKey] = map[string]any{"pull_request": "https://github.com/demo/project/pull/1965"}
	compact.watch.putMessage(explicitResponse)
	admitted := false
	for key := range compact.reviewResponseKeys(map[string]*openPRTarget{"github.com/demo/project#1965": {refID: "github.com/demo/project#1965", head: "4444444444444444444444444444444444444444"}}, map[int][]string{1965: {"github.com/demo/project#1965"}}) {
		admitted = admitted || key == explicitResponse.Key
	}
	if !admitted {
		t.Fatal("compact watch lost an explicit response PR binding")
	}

	// agent-message-queue-twd8: a prose-only PR reference (no handoff.pull_request)
	// must retain the prior reviewer route after the head moves. The parent names
	// the PR only in first-line prose and carries only a commit handoff; each
	// structured verdict pins an old head. The compact watch must still admit all
	// three responses for the current open PR.
	proseReq := requestMessage("req-prose", format.KindReviewRequest, "prose-rounds", "builder", []string{"reviewer"}, "s1", now.Add(-2*time.Hour))
	proseReq.Body = "PR #1965 ready for review"
	proseReq.Context = map[string]any{boardcontract.HandoffKey: map[string]any{"commit": "0000000000000000000000000000000000000001"}}
	proseWatch := newWatchIndex()
	proseWatch.putMessage(proseReq)
	for round := 1; round <= 3; round++ {
		resp := requestMessage(fmt.Sprintf("resp-prose-%d", round), format.KindReviewResponse, proseReq.Thread, "reviewer", []string{"builder"}, "s1", now.Add(time.Duration(round)*time.Minute), proseReq.ID)
		resp.Context = map[string]any{boardcontract.ReviewVerdictKey: map[string]any{"verdict": boardcontract.ReviewVerdictChangesRequested, "commit": fmt.Sprintf("%040x", round)}}
		resp.Body = fmt.Sprintf("CHANGES REQUESTED #1965 %040x", round)
		proseWatch.putMessage(resp)
	}
	proseSnap := Snapshot{watch: proseWatch}
	var proseKeys []string
	for key := range proseSnap.reviewResponseKeys(map[string]*openPRTarget{"github.com/demo/project#1965": {refID: "github.com/demo/project#1965", head: "4444444444444444444444444444444444444444"}}, map[int][]string{1965: {"github.com/demo/project#1965"}}) {
		proseKeys = append(proseKeys, key)
	}
	if len(proseKeys) != 3 {
		t.Fatalf("compact watch admitted %d prose-only prior review responses after a head change, want 3", len(proseKeys))
	}

	// Beyond admission count: the full projection must route the replacement head
	// back to the prior reviewer (not "no reviews") and must not approve it.
	proseFull := requestSnapshot(func() []Message {
		out := []Message{proseReq}
		for round := 1; round <= 3; round++ {
			resp := requestMessage(fmt.Sprintf("resp-prose-%d", round), format.KindReviewResponse, proseReq.Thread, "reviewer", []string{"builder"}, "s1", now.Add(time.Duration(round)*time.Minute), proseReq.ID)
			resp.Context = map[string]any{boardcontract.ReviewVerdictKey: map[string]any{"verdict": boardcontract.ReviewVerdictChangesRequested, "commit": fmt.Sprintf("%040x", round)}}
			resp.Body = fmt.Sprintf("CHANGES REQUESTED #1965 %040x", round)
			out = append(out, resp)
		}
		return out
	}()...)
	proseCard := radarCard("4444444444444444444444444444444444444444", "CHANGES_REQUESTED", "SUCCESS")
	proseFull.Input.Results = append(proseFull.Input.Results, NamedResult{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: proseCard.Items}})
	proseModel := proseFull.ProjectCheck(DefaultConfig(), now, Freshness{})
	unreviewed := radarProblemsOf(t, ProblemPRUnreviewed, proseModel)
	if len(unreviewed) != 1 || unreviewed[0].Handle != "reviewer" || strings.Contains(unreviewed[0].Text, "no reviews") {
		t.Fatalf("prose-only prior review did not route replacement head to prior reviewer: %+v", unreviewed)
	}
	if ready := radarProblemsOf(t, ProblemPRReadyToMerge, proseModel); len(ready) != 0 {
		t.Fatalf("an earlier-head prose verdict must not approve the new head: %+v", ready)
	}
	m := s.ProjectCheck(DefaultConfig(), now, Freshness{})
	got := radarProblemsOf(t, ProblemPRReviewRounds, m)
	if len(got) != 1 || !strings.Contains(got[0].Text, "3 changes-requested rounds") || !strings.Contains(got[0].Text, "demo/project#1965") {
		t.Fatalf("third changes-requested round = %+v", got)
	}
	if got[0].Handle != "" || got[0].Incident() != `["pr_review_rounds","/base","review-rounds","github.com/demo/project#1965","3"]` {
		t.Fatalf("review-round incident = %+v / %q", got[0], got[0].Incident())
	}
	if again := radarProblemsOf(t, ProblemPRReviewRounds, m); len(again) != 1 || again[0].Incident() != got[0].Incident() {
		t.Fatalf("unchanged round re-alerted: %+v", again)
	}
	progress := requestMessage("resp-round-progress", format.KindReviewResponse, req.Thread, "reviewer", []string{"builder"}, "s1", now.Add(4*time.Minute), req.ID)
	progress.Context = map[string]any{boardcontract.ReviewVerdictKey: map[string]any{"commit": "0000000000000000000000000000000000000003"}}
	s.Messages[progress.Key] = progress
	m = s.ProjectCheck(DefaultConfig(), now, Freshness{})
	if got := radarProblemsOf(t, ProblemPRReviewRounds, m); len(got) != 1 {
		t.Fatalf("untyped progress settled review-round alert: %+v", got)
	}
	m.PublishedAt = now
	store := noticeStore(t)
	plan, runner := noticeTestPlan(t, store)
	plan.Projected = func(Snapshot, time.Time) Model { return m }
	plan.Now = func() time.Time { return now }
	for pass := 0; pass < 2; pass++ {
		report := Notify(context.Background(), plan)
		if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 1 {
			t.Fatalf("third-round pass %d: report=%+v calls=%+v", pass, report, runner.calls)
		}
	}
	if call := runner.calls[0]; call.argv[5] != "lead" || !strings.Contains(call.body, "3 changes-requested rounds") || !strings.Contains(call.body, "demo/project#1965") {
		t.Fatalf("lead review-round notice = %+v", call)
	}

	roundFour := requestMessage("resp-round-4", format.KindReviewResponse, req.Thread, "reviewer", []string{"builder"}, "s1", now.Add(4*time.Minute), req.ID)
	roundFour.Context = map[string]any{boardcontract.ReviewVerdictKey: map[string]any{"verdict": boardcontract.ReviewVerdictChangesRequested, "commit": "0000000000000000000000000000000000000004"}}
	s.Messages[roundFour.Key] = roundFour
	m = s.ProjectCheck(DefaultConfig(), now, Freshness{})
	m.PublishedAt = now
	report := Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 2 {
		t.Fatalf("fourth round must notify once: report=%+v calls=%+v", report, runner.calls)
	}

	goResp := requestMessage("resp-round-go", format.KindReviewResponse, req.Thread, "reviewer", []string{"builder"}, "s1", now.Add(6*time.Minute), req.ID)
	goResp.Context = map[string]any{boardcontract.ReviewVerdictKey: map[string]any{"verdict": boardcontract.ReviewVerdictGo, "commit": "0000000000000000000000000000000000000004"}}
	s.Messages[goResp.Key] = goResp
	m = s.ProjectCheck(DefaultConfig(), now, Freshness{})
	m.PublishedAt = now
	if got := radarProblemsOf(t, ProblemPRReviewRounds, m); len(got) != 0 {
		t.Fatalf("GO did not settle review-round alert: %+v", got)
	}
	report = Notify(context.Background(), plan)
	if report.Err != nil || report.NoticeErr != nil || len(runner.calls) != 2 {
		t.Fatalf("GO must settle without another notice: report=%+v calls=%+v", report, runner.calls)
	}
}

// agent-message-queue-vvzf: a replacement head returns to its AMQ reviewer;
// it is not an unreviewed PR and the old verdict does not approve the new head.
func TestAMQTransferRetiresEarlierHeadInEitherInputOrder(t *testing.T) {
	headA := "4d1bfdf2d59a20fe58c9992fba32930c1d722bc5"
	headB := "1234567890123456789012345678901234567890"
	seat := Participant{Session: "s1", Handle: "reviewer"}
	hold := ReviewVerdict{Seat: seat, Commit: headA, Verdict: boardcontract.ReviewVerdictHold,
		Historical: true, Created: radarNow.Add(-2 * time.Hour), ResponseID: "hold"}
	transfer := ReviewVerdict{Seat: seat, Commit: headA, Verdict: boardcontract.ReviewVerdictTransferred,
		TransferTo: "agy", Historical: true, Created: radarNow.Add(-time.Hour), ResponseID: "transfer"}
	for _, verdicts := range [][]ReviewVerdict{{hold, transfer}, {transfer, hold}} {
		card := radarCard(headB, "REVIEW_REQUIRED", "SUCCESS")
		card.ReviewVerdicts = verdicts
		m := Model{Columns: []ColumnView{{Cards: []Card{card}}}}
		got := radarProblemsOf(t, ProblemPRUnreviewed, m)
		if len(got) != 1 || got[0].Handle != "" || !strings.Contains(got[0].Text, "no reviews") {
			t.Fatalf("transferred earlier-head verdict routed re-review: %+v", got)
		}
	}
}

func TestAMQReviewOnEarlierHeadRequestsReReview(t *testing.T) {
	headA := "4d1bfdf2d59a20fe58c9992fba32930c1d722bc5"
	headB := "1234567890123456789012345678901234567890"
	card := radarCard(headB, "REVIEW_REQUIRED", "SUCCESS")
	card.ReviewVerdicts = []ReviewVerdict{{
		Seat: Participant{Session: "s1", Handle: "reviewer"}, Commit: headA,
		Verdict: boardcontract.ReviewVerdictChangesRequested, Historical: true,
		Created: radarNow.Add(-time.Hour), ResponseID: "resp-vvzf",
	}}
	m := Model{Columns: []ColumnView{{Cards: []Card{card}}}}
	got := radarProblemsOf(t, ProblemPRUnreviewed, m)
	if len(got) != 1 || got[0].Handle != "reviewer" || got[0].Session != "s1" ||
		!strings.Contains(got[0].Text, headB[:10]) || strings.Contains(got[0].Text, "no reviews") {
		t.Fatalf("replacement head notice = %+v, want one re-review to the earlier reviewer", got)
	}
	if len(radarProblemsOf(t, ProblemPRReadyToMerge, m)) != 0 {
		t.Fatal("an earlier-head AMQ verdict must not make the replacement head merge-ready")
	}
}
func TestOpenAMQReviewRequestSuppressesDuplicateReReview(t *testing.T) {
	now := radarNow
	headA := "4d1bfdf2d59a20fe58c9992fba32930c1d722bc5"
	headB := "1234567890123456789012345678901234567890"
	card := radarCard(headB, "REVIEW_REQUIRED", "SUCCESS")
	card.ReviewVerdicts = []ReviewVerdict{{
		Seat: Participant{Session: "s2", Handle: "reviewer"}, Commit: headA,
		Verdict: boardcontract.ReviewVerdictChangesRequested, Historical: true,
		Created: now.Add(-time.Hour), ResponseID: "resp-old",
	}}
	req := requestMessage("req-open-review", format.KindReviewRequest, "Review PR #1965", "builder", []string{"reviewer"}, "s2", now.Add(-30*time.Minute))
	req.Copies = []MessageCopy{{Root: "/base/s2", Session: "s2", Agents: []string{"builder", "reviewer"}}}
	pr := card.Items[0]
	bead := Item{Source: "beads", Ref: Ref{Kind: RefBead, ID: "demo-open-review"}, State: StateActive}
	pr.Relations = []Relation{{Kind: RelationSameWork, To: bead.Ref, Basis: "pr_trailer"}}
	s := requestSnapshot(req)
	s.Tasks = map[string]Task{"task": {ID: "task", Authority: "beads", Fact: bead, Attachments: []string{req.Key}}}
	s.Input.Results = []NamedResult{
		{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: []Item{pr}}},
		{Name: "amq", Result: Result{Status: StatusOK, ObservedAt: now, AMQ: &AMQContext{Sessions: []SessionInfo{{Name: "s2", Path: "/base/s2"}}}}},
	}
	m := s.ProjectCheck(DefaultConfig(), now, Freshness{})
	if !m.openReviewPRs["github.com/demo/project#1965"] || len(m.requestedPRs) != 0 {
		t.Fatalf("request maps: all=%v live=%v", m.openReviewPRs, m.requestedPRs)
	}
	if got := radarProblemsOf(t, ProblemPRUnreviewed, m); len(got) != 0 {
		t.Fatalf("open request produced duplicate re-review: %+v", got)
	}
}

func TestAMQHeadlessResponseDoesNotRequestReReview(t *testing.T) {
	now := radarNow
	headB := "1234567890123456789012345678901234567890"
	req := requestMessage("req-headless", format.KindReviewRequest, "Review PR #2088", "builder", []string{"reviewer"}, "s1", now.Add(-time.Hour))
	resp := Message{
		Key: "s1#resp-headless", Namespace: "s1", Session: "s1", ID: "resp-headless",
		Kind: format.KindReviewResponse, From: "reviewer", To: []string{"builder"},
		Thread: req.Thread, Subject: req.Subject, Refs: []string{req.ID}, Body: "HOLD until fixed.",
		Created: now.Add(-30 * time.Minute).Format(time.RFC3339),
		Copies:  []MessageCopy{{Session: "s1", Agents: []string{"builder", "reviewer"}}},
	}
	s := requestSnapshot(req, resp)
	pr := radarCard(headB, "REVIEW_REQUIRED", "SUCCESS").Items[0]
	pr.Ref.ID = "github.com/demo/project#2088"
	pr.Evidence[0].URL = "https://github.com/demo/project/pull/2088"
	bead := Item{Source: "beads", Ref: Ref{Kind: RefBead, ID: "demo-headless"}, State: StateActive}
	pr.Relations = []Relation{{Kind: RelationSameWork, To: bead.Ref, Basis: "pr_trailer"}}
	s.Tasks = map[string]Task{"task": {ID: "task", Authority: "beads", Fact: bead}}
	s.Input.Results = []NamedResult{
		{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: []Item{pr}}},
		{Name: "amq", Result: Result{Status: StatusOK, ObservedAt: now, AMQ: &AMQContext{Sessions: []SessionInfo{{Name: "s1", Path: "/base/s1"}}}}},
	}
	m := s.ProjectCheck(DefaultConfig(), now, Freshness{})
	got := radarProblemsOf(t, ProblemPRUnreviewed, m)
	if len(got) != 1 || got[0].Handle != "" || !strings.Contains(got[0].Text, "no reviews") {
		t.Fatalf("headless response = %+v, want no prior-review attribution", got)
	}
}
