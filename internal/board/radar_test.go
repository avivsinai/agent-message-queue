package board

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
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
	if nextViewFields(m)["unreleased"] == nil || flowViewFields(m)["unreleased"] == nil {
		t.Fatal("JSON view lost the release summary")
	}
	var next, flow, html bytes.Buffer
	if err := WriteViewText(&next, m, "next"); err != nil {
		t.Fatal(err)
	}
	if err := WriteViewText(&flow, m, "flow"); err != nil {
		t.Fatal(err)
	}
	if err := WriteHTML(&html, m, ""); err != nil {
		t.Fatal(err)
	}
	for name, face := range map[string]string{"next": next.String(), "flow": flow.String(), "page": html.String()} {
		for _, want := range []string{"2 min ago", "v1.0.0", "1 merged PR"} {
			if !strings.Contains(face, want) {
				t.Errorf("%s misses %q", name, want)
			}
		}
		if strings.Contains(face, "scripts/release.sh") {
			t.Errorf("%s prompted for a release", name)
		}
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
