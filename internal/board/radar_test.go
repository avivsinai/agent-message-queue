package board

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

var radarNow = time.Date(2026, 12, 9, 4, 0, 0, 0, time.UTC)

func radarCard(head, decision, checks string) Card {
	return Card{ID: "pr-1965", Authority: "github", Refs: []Ref{{Kind: RefBead, ID: "demo-g1"}}, Related: []Token{{Ref: Ref{Kind: RefBead, ID: "demo-g1"}}}, Items: []Item{{Source: "github", Ref: Ref{Kind: RefForge, ID: "github.com/demo/project#1965"}, Owner: Owner{Kind: OwnerAgent, Handle: "builder", Session: "session1"}, Evidence: []Evidence{
		{Field: "type", Value: ForgePullRequest, URL: "https://github.com/demo/project/pull/1965"}, {Field: "headRefOid", Value: head}, {Field: "reviewDecision", Value: decision}, {Field: "checks", Value: checks}, {Field: "mergeable", Value: "MERGEABLE"}, {Field: "createdAt", Value: radarNow.Add(-2 * time.Hour).Format(time.RFC3339)}, {Field: "reviewRequests", Value: "0"}, {Field: "submittedReviews", Value: "0"},
	}}}}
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

func TestAMQApprovalIsStructuredTaskBound(t *testing.T) {
	for _, responses := range []map[string]bool{nil, {"demo-g2": true}, {"demo-g1": true}} {
		m := Model{ReviewResponses: responses, Columns: []ColumnView{{Cards: []Card{radarCard("1234567890123456789012345678901234567890", "", "SUCCESS")}}}}
		if got := radarProblemsOf(t, ProblemPRReadyToMerge, m); (len(got) == 1) != responses["demo-g1"] {
			t.Fatalf("%v ready=%+v", responses, got)
		}
	}
}

func TestRedHasHeadFailureAndBuilder(t *testing.T) {
	c := radarCard("1234567890123456789012345678901234567890", "", "FAILURE")
	c.Items[0].Evidence = append(c.Items[0].Evidence, Evidence{Field: "ci_failed_name", Value: "lint"}, Evidence{Field: "ci_failed_url", URL: "https://github.com/demo/project/runs/987"})
	got := radarProblemsOf(t, ProblemPRCIFailed, Model{Columns: []ColumnView{{Cards: []Card{c}}}})
	if len(got) != 1 || got[0].Handle != "builder" || !strings.Contains(got[0].Text, "1234567890") || !strings.Contains(got[0].Text, "lint") {
		t.Fatalf("red=%+v", got)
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
				Stations: []Station{{Session: "s1", Handle: "amit"}}, Forge: []Card{tc}}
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

func TestAMQReviewNeedsARequesterDoneAndCurrentRequest(t *testing.T) {
	for _, row := range []struct {
		name      string
		label     string
		recipient bool
		want      bool
	}{
		{"requester done", "done", true, true},
		{"reviewer done is not requester acceptance", "done", false, false},
		{"review response prose is not GO", "", true, false},
		{"withdrawn stays open", "withdrawn", true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			from := "reviewer"
			if row.recipient {
				from = "lead"
			}
			request := reviewMessage("ask", "lead", []string{"reviewer"}, radarNow.Add(-time.Hour), nil)
			response := reviewMessage("response", from, []string{func() string {
				if row.recipient {
					return "reviewer"
				}
				return "lead"
			}()}, radarNow, []string{"ask"})
			response.Kind, response.Labels = "status", []string{row.label}
			responses := requestSnapshot(request, response).reviewResponses()
			if responses["demo-g1"] != row.want {
				t.Fatalf("responses=%+v", responses)
			}
		})
	}
	old := reviewMessage("ask", "lead", []string{"reviewer"}, radarNow.Add(-2*time.Hour), nil)
	answer := reviewMessage("answer", "lead", []string{"reviewer"}, radarNow.Add(-time.Hour), []string{"ask"})
	answer.Kind, answer.Labels = "status", []string{"done"}
	recut := reviewMessage("recut", "lead", []string{"reviewer"}, radarNow, nil)
	if requestSnapshot(old, answer, recut).reviewResponses()["demo-g1"] {
		t.Fatal("open replacement reuses the old GO")
	}
}

// Tests use this existing fixture lineage; its FrontMatter is not a GO source.
func reviewMessage(id, from string, to []string, at time.Time, refs []string) Message {
	m := requestMessage(id, "review_request", "review/demo-g1", from, to, "s1", at, refs...)
	m.Context = map[string]any{"task_ref": "demo-g1"}
	return m
}

func TestUnreleasedReachesNextAndFlowFaces(t *testing.T) {
	c := radarCard("", "", "")
	c.Items[0].Evidence = append(c.Items[0].Evidence,
		Evidence{Field: "mergedAt", Value: radarNow.Add(-2 * time.Hour).Format(time.RFC3339)},
		Evidence{Field: "latest_release", Value: "v1.0.0@" + radarNow.Add(-24*time.Hour).Format(time.RFC3339)})
	m := Model{Generation: 1, Config: DefaultConfig(), GeneratedAt: radarNow, PublishedAt: radarNow,
		Historical: []Card{c}, Flow: []StageView{{ID: StageShipped}}, Stations: []Station{{Session: "s1", Handle: "amit"}}}
	addRadarFlowCards(&m, radarNow)
	if len(m.Unreleased) != 1 || m.Unreleased[0].Count != 1 || len(m.Next) != 1 || m.Next[0].Command != "scripts/release.sh" {
		t.Fatalf("unreleased=%+v next=%+v", m.Unreleased, m.Next)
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
	for _, want := range []string{"scripts/release.sh", "v1.0.0", "1 merged PR"} {
		if !strings.Contains(next.String(), want) || !strings.Contains(flow.String(), want) || !strings.Contains(html.String(), want) {
			t.Errorf("release faces miss %q", want)
		}
	}
}
