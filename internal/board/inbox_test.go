package board

import (
	"encoding/json"
	stdhtml "html"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// A question to the owner that carries context.decision is one Inbox item
// with its options and one answer command per option; a stored decision that
// breaks the shape gives a plain question item. Needs you counts the item.
// Pre-merge review of the Inbox: an item with no answer command did not say
// why, a past reply-by did not read overdue, and the mail command drained 20
// of 27 unread.
func TestInboxListsADecisionForTheOwner(t *testing.T) {
	const valid = `{"decision":{"options":[{"label":"Today","summary":"Ships the fixes now.","pros":["sooner"],"cons":["two upgrades"]},{"label":"After the service","summary":"One release."}],"recommended":"After the service","blocking":true,"if_later":"The release waits."}}`
	for _, tc := range []struct {
		name, context, session string
		options                []string
		answers                int
		text                   []string
	}{
		{"valid decision", valid, "s1", []string{"Today", "After the service"}, 4, []string{"reply by " + clockWords(requestNow.Add(-time.Hour)) + " (overdue 1 h)", "mail: s1 27 unread, oldest 24 h\n    read: " + wrapProjectCommand("/base/s1", "s1", reservedHuman, "amq drain --me user --limit 27 --include-body") + " (Run from the project folder)"}},
		{"invalid stored decision", strings.Replace(valid, `"recommended":"After the service"`, `"recommended":"Never"`, 1), "s1", nil, 0, nil},
		{"requester in the base root", valid, "", []string{"Today", "After the service"}, 4, nil},
		{"why rides the recommendation", strings.Replace(valid, `"recommended":"After the service"`, `"recommended":"After the service","why":"one release, not two"`, 1), "s1", []string{"Today", "After the service"}, 4, []string{"Why recommended: one release, not two"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ask := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, tc.session, requestNow.Add(-time.Hour))
			ask.ReplyBy = "2026-11-01T11:00:00Z"
			if err := json.Unmarshal([]byte(tc.context), &ask.Context); err != nil {
				t.Fatal(err)
			}
			s := requestSnapshot(ask)
			s.Input.Results[0].Result.AMQ.Gates = []Gate{{Session: "s1", OpenCount: 27, OldestAgeSeconds: 86400}}
			s.Input.Results[0].Result.AMQ.Sessions = []SessionInfo{{Name: "s1", Path: "/base/s1"}}
			m := s.Project(DefaultConfig(), requestNow, "test")
			if len(m.Inbox.Items) != 1 {
				t.Fatalf("inbox items = %+v, want 1", m.Inbox.Items)
			}
			it := m.Inbox.Items[0]
			var labels []string
			for _, o := range it.Options {
				labels = append(labels, o.Label)
			}
			if !slices.Equal(labels, tc.options) || it.Blocking != (tc.options != nil) {
				t.Fatalf("options %v blocking %v, want %v", labels, it.Blocking, tc.options)
			}
			if tc.options != nil && it.Recommended != "After the service" {
				t.Errorf("recommended = %q", it.Recommended)
			}
			if len(it.Answer) != tc.answers || (tc.answers == 0) != (it.NoAnswer != "") {
				t.Fatalf("answers = %+v, no_answer %q, want %d", it.Answer, it.NoAnswer, tc.answers)
			}
			for i, label := range tc.options[:min(len(tc.options), tc.answers)] {
				want := wrapProjectCommand(filepath.Join("/base", tc.session), tc.session, reservedHuman, `printf '%s' `+Quote([]string{label})+" | amq reply --me user --id ask --kind answer --body -")
				if got := it.Answer[i].Command; got != want {
					t.Errorf("answer %d = %q, want %q", i, got, want)
				}
			}
			var text strings.Builder
			if err := WriteViewText(&text, m, "inbox"); err != nil {
				t.Fatal(err)
			}
			for _, want := range append([]string{"== Inbox ==  1 waits on you"}, tc.text...) {
				if !strings.Contains(text.String(), want) {
					t.Errorf("text lacks %q:\n%s", want, text.String())
				}
			}
		})
	}
}

func TestInboxQuestionShowsTriage(t *testing.T) {
	now := requestNow
	ask := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", now.Add(-time.Hour))
	context := `{"decision":{"options":[{"label":"Go"},{"label":"Wait"}]},"triage":{"look_for":"Check <price> & \"contrast\".","effort":"minutes","links":[{"label":"Open <preview>","url":"https://example.com/preview?a=1&b=2"},{"label":"Punycode","url":"https://xn--exmple-cua.com/x"}]}}`
	if err := json.Unmarshal([]byte(context), &ask.Context); err != nil {
		t.Fatal(err)
	}
	m := requestSnapshot(ask).Project(DefaultConfig(), now, "test")
	if len(m.Inbox.Items) != 1 {
		t.Fatalf("inbox items = %+v, want 1", m.Inbox.Items)
	}
	it := m.Inbox.Items[0]
	if it.LookFor != `Check <price> & "contrast".` || it.Effort != "minutes" || len(it.Links) != 2 || it.Links[0].Label != "Open <preview>" {
		t.Fatalf("triage = look_for %q, effort %q, links %+v", it.LookFor, it.Effort, it.Links)
	}
	if len(it.Answer) == 0 {
		t.Fatal("triage removed the question's answer commands")
	}
	raw, err := json.Marshal(it)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"look_for":`, `"effort":"minutes"`, `"links":[`} {
		if !strings.Contains(string(raw), field) {
			t.Errorf("Inbox JSON lacks %s: %s", field, raw)
		}
	}
	page := buildInboxPage(m.Inbox, now)
	if got := page.Items[0].Effort; got != "about 5 min" {
		t.Fatalf("effort words = %q, want about 5 min", got)
	}
	for effort, want := range map[string]string{"glance": "about 1 min", "deep": "15 min or more"} {
		if got := buildInboxItem(OwnerItem{Effort: effort}, now).Effort; got != want {
			t.Errorf("effort %q = %q, want %q", effort, got, want)
		}
	}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		` · about 5 min</span>`,
		`<strong>Look for:</strong> Check &lt;price&gt; &amp; &#34;contrast&#34;.`,
		`<a href="https://example.com/preview?a=1&amp;b=2" target="_blank" rel="noopener noreferrer">Open &lt;preview&gt;</a> (example.com)`,
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("Inbox page lacks %q", want)
		}
	}
	var terminal strings.Builder
	if err := WriteViewText(&terminal, m, "inbox"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		" · about 5 min\n",
		"    Look for: Check <price> & \"contrast\".\n",
		"    Open <preview> (example.com): https://example.com/preview?a=1&b=2\n",
		"    Punycode (xn--exmple-cua.com): https://xn--exmple-cua.com/x\n",
	} {
		if !strings.Contains(terminal.String(), want) {
			t.Errorf("terminal Inbox lacks %q:\n%s", want, terminal.String())
		}
	}
}

func TestTerminalInboxTriageCleansEveryValue(t *testing.T) {
	longURL := "https://example.com/" + strings.Repeat("long-path-", 20)
	model := Model{GeneratedAt: requestNow, Inbox: Inbox{Items: []OwnerItem{{
		ID: "question/terminal", Kind: "question", Title: "Check the terminal", Since: requestNow.Add(-time.Hour),
		LookFor: "check\u202ethis", Effort: "minutes",
		Links: []format.Link{
			{Label: "danger\x1b[31m", URL: longURL},
			{Label: "bad URL", URL: "https://example.com/\x1b[31m"},
		},
	}}}}
	var out strings.Builder
	if err := WriteViewText(&out, model, "inbox"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"    Look for: check?this\n",
		"    danger?[31m (example.com): " + longURL + "\n",
		"    bad URL (): https://example.com/?[31m\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("terminal Inbox lacks %q:\n%s", want, out.String())
		}
	}
	if strings.ContainsAny(out.String(), "\x1b\u202e") {
		t.Fatalf("terminal Inbox emitted a raw control character: %q", out.String())
	}
	var overview strings.Builder
	if err := writeOverview(&overview, model, 80); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(overview.String(), "  1 h · Check the terminal\n") {
		t.Fatalf("overview changed the item without triage facts:\n%s", overview.String())
	}
	for _, unwanted := range []string{"about 5 min", "Look for", "danger", longURL} {
		if strings.Contains(overview.String(), unwanted) {
			t.Errorf("overview exposes triage fact %q:\n%s", unwanted, overview.String())
		}
	}
}

func TestInboxQuestionHidesInvalidStoredTriage(t *testing.T) {
	for _, tc := range []struct {
		name, triage, contextError string
		answers, shown             bool
	}{
		{"invalid block", `{"look_for":"Hidden with the bad block","links":[{"label":"Bad","url":"javascript:alert(1)"}]}`, "", true, false},
		{"repeated context key", `{"look_for":"Hidden with the bad block","links":[{"label":"Bad","url":"https://example.com/javascript:"}]}`, "context.triage.look_for", false, false},
		{"non-ASCII host", `{"look_for":"Hidden with the bad block","effort":"minutes","links":[{"label":"Bad","url":"https://exаmple.com/x"}]}`, "", true, false},
		{"percent-encoded non-ASCII host", `{"look_for":"Hidden with the bad block","effort":"minutes","links":[{"label":"Bad","url":"https://ex%D0%B0mple.com/x"}]}`, "", true, false},
		{"punycode control", `{"look_for":"Shown with the valid block","effort":"minutes","links":[{"label":"Good","url":"https://xn--exmple-cua.com/x"}]}`, "", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ask := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
			context := `{"decision":{"options":[{"label":"Go"},{"label":"Wait"}]},"triage":` + tc.triage + `}`
			if err := json.Unmarshal([]byte(context), &ask.Context); err != nil {
				t.Fatal(err)
			}
			ask.ContextError = tc.contextError
			m := requestSnapshot(ask).Project(DefaultConfig(), requestNow, "test")
			it := m.Inbox.Items[0]
			// Terminal Inbox triage covers the valid control on the text face.
			if tc.shown {
				if it.LookFor != "Shown with the valid block" || it.Effort != "minutes" || len(it.Links) != 1 || it.Links[0].Host() != "xn--exmple-cua.com" {
					t.Fatalf("valid triage left the model: %+v", it)
				}
				raw, err := json.Marshal(it)
				if err != nil {
					t.Fatal(err)
				}
				for _, field := range []string{`"look_for":"Shown with the valid block"`, `"effort":"minutes"`, `"url":"https://xn--exmple-cua.com/x"`} {
					if !strings.Contains(string(raw), field) {
						t.Errorf("Inbox JSON lacks %s: %s", field, raw)
					}
				}
				var out strings.Builder
				if err := WriteHTML(&out, m, ""); err != nil {
					t.Fatal(err)
				}
				want := `<a href="https://xn--exmple-cua.com/x" target="_blank" rel="noopener noreferrer">Good</a> (xn--exmple-cua.com)`
				if !strings.Contains(out.String(), want) {
					t.Fatalf("Inbox page lacks the valid link and host: %s", out.String())
				}
				if len(it.Answer) == 0 || buildInboxItem(it, requestNow).QuestionKey == "" {
					t.Fatal("valid triage removed the decision's answers")
				}
				return
			}
			if it.LookFor != "" || it.Effort != "" || len(it.Links) != 0 {
				t.Errorf("invalid triage reached the model: look_for %q, effort %q, links %+v", it.LookFor, it.Effort, it.Links)
			}
			raw, err := json.Marshal(it)
			if err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{`"look_for"`, `"effort"`, `"links"`} {
				if strings.Contains(string(raw), key) {
					t.Errorf("Inbox JSON without triage carries %s: %s", key, raw)
				}
			}
			if tc.answers && (len(it.Answer) == 0 || buildInboxItem(it, requestNow).QuestionKey == "") {
				t.Fatal("invalid triage removed the valid decision's answers")
			}
			var out strings.Builder
			if err := WriteHTML(&out, m, ""); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out.String(), "javascript:") || strings.Contains(out.String(), "Hidden with the bad block") {
				t.Fatal("invalid stored triage reached the Inbox page")
			}
			var text strings.Builder
			if err := WriteViewText(&text, m, "inbox"); err != nil {
				t.Fatal(err)
			}
			for _, hidden := range []string{"Hidden with the bad block", "javascript:", "exаmple.com", "ex%D0%B0mple.com"} {
				if strings.Contains(text.String(), hidden) {
					t.Fatalf("invalid stored triage reached the text Inbox: %s", text.String())
				}
			}
			if tc.answers && !strings.Contains(text.String(), "answer A:") {
				t.Fatalf("invalid triage removed the text answer commands: %s", text.String())
			}
		})
	}
}

// Live board 2026-11-28: PR #1664 asked for the owner's review, was flagged
// Needs you on Flow, and appeared in neither the Inbox nor the count: the
// Inbox read only the Waiting column and needsYou only task cards. The Flow
// attention line, the Inbox headline and the navigation count must read the
// same number, and the PR must be an Inbox row.
func TestInboxCountsAFlaggedPullRequestTheSameAsTheHeadline(t *testing.T) {
	now := requestNow
	ref, _ := GitHubRepoRef("acme/app", 1664)
	pr := Item{Ref: ref, Title: "fix(wake): cancel a peer doorbell", State: StateNeedsHuman,
		WaitsOn: []Owner{{Kind: OwnerHuman, Display: "owner"}},
		Reason:  Reason{Field: "reviewRequests", Text: "your review requested", Since: now.Add(-15 * time.Hour)},
		Evidence: []Evidence{
			{Field: "type", Value: ForgePullRequest, Text: "PR #1664", URL: "https://github.com/acme/app/pull/1664"},
			{Field: "summary", Value: "A peer doorbell is cancelled twice."},
		}}
	s := requestSnapshot()
	s.Input.Results = append(s.Input.Results, NamedResult{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: []Item{pr}}})
	m := s.Project(DefaultConfig(), now, "test")
	if len(m.Inbox.Items) != 1 {
		t.Fatalf("inbox items = %+v, want the flagged PR", m.Inbox.Items)
	}
	it := m.Inbox.Items[0]
	if it.Kind != "review_request" || it.Title != "Review #1664: fix(wake): cancel a peer doorbell" || it.Link != "https://github.com/acme/app/pull/1664" || it.Since.IsZero() {
		t.Fatalf("PR item = %+v", it)
	}
	headline := len(m.Inbox.Items)
	var text strings.Builder
	if err := WriteText(&text, m); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "needs you 1") {
		t.Errorf("text header lacks \"needs you 1\":\n%s", text.String())
	}
	nav := buildInboxPage(m.Inbox, now).Count
	if headline != 1 || nav != 1 {
		t.Fatalf("attention=%d nav=%d, want 1 and 1", headline, nav)
	}
	page := buildInboxPage(m.Inbox, now)
	if len(page.Items) != 1 || page.Items[0].Link == "" {
		t.Fatalf("page items = %+v", page.Items)
	}
}

// A decision bead that no question names is an Inbox row that says the
// options have not been sent, with no answer command; the notifier reports
// it once as decision_without_options. A question whose context.task_ref names
// the task folds the task into the question row.
// inboxQuestionSnapshot builds a snapshot with one unassigned decision task
// (bead demo-9) and zero or more questions naming it in context.task_ref.
func inboxQuestionSnapshot(now time.Time, questionContext string, owner Owner) (Snapshot, []string) {
	s := requestSnapshot()
	ref, _ := Bead("demo-9")
	alias := "beads:/work/.beads:demo-9"
	fact := Item{Source: "beads", Namespace: "/work/.beads", Ref: ref, Title: "demo-9", State: StateNeedsHuman, Structural: true,
		Owner:    owner,
		Reason:   Reason{Field: "issue_type", Text: "decision waits on you", Since: now.Add(-time.Hour)},
		Evidence: []Evidence{{Field: "issue_type", Value: "decision"}}}
	s.Tasks["task-decision"] = Task{ID: "task-decision", Title: "demo-9", Authority: alias, Aliases: []string{alias}}
	s.Facts[alias] = AliasFact{Alias: alias, Fact: fact, ObservedAt: now}
	var keys []string
	if questionContext != "" {
		ask := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", now.Add(-time.Hour))
		if err := json.Unmarshal([]byte(questionContext), &ask.Context); err != nil {
			panic(err)
		}
		s.Messages[ask.Key] = ask
		keys = append(keys, ask.Key)
	}
	return s, keys
}

func TestInboxDecisionWithoutOptionsAndQuestionFold(t *testing.T) {
	const withBead = `{"decision":{"options":[{"label":"Go"},{"label":"Not yet"}],"recommended":"Go","blocking":true},"task_ref":"demo-9"}`
	for _, tc := range []struct {
		name, context string
		items         int
		wantSummary   string
		wantProblems  int
	}{
		{"no question names the task", "", 1, "The options have not been sent yet.", 1},
		{"a question names the task", withBead, 1, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := requestNow
			s := requestSnapshot()
			ref, _ := Bead("demo-9")
			alias := "beads:/work/.beads:demo-9"
			// Owner items only: an unassigned decision is the owner's to
			// make (agent-message-queue-x36b.10 review, seen on 1500a966).
			fact := Item{Source: "beads", Namespace: "/work/.beads", Ref: ref, Title: "demo-9", State: StateNeedsHuman, Structural: true,
				Owner:    Owner{Kind: OwnerNone},
				Reason:   Reason{Field: "issue_type", Text: "decision waits on you", Since: now.Add(-time.Hour)},
				Evidence: []Evidence{{Field: "issue_type", Value: "decision"}}}
			s.Tasks["task-decision"] = Task{ID: "task-decision", Title: "demo-9", Authority: alias, Aliases: []string{alias}}
			s.Facts[alias] = AliasFact{Alias: alias, Fact: fact, ObservedAt: now}
			if tc.context != "" {
				ask := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", now.Add(-time.Hour))
				if err := json.Unmarshal([]byte(tc.context), &ask.Context); err != nil {
					t.Fatal(err)
				}
				s.Messages[ask.Key] = ask
			}
			m := s.Project(DefaultConfig(), now, "test")
			m.PublishedAt = now
			m.Stale = false
			if len(m.Inbox.Items) != tc.items {
				t.Fatalf("inbox items = %+v, want %d", m.Inbox.Items, tc.items)
			}
			problems, err := Check(m, DefaultConfig(), now)
			if err != nil {
				t.Fatal(err)
			}
			withoutOptions := 0
			for _, p := range problems {
				if p.Kind == ProblemDecisionWithoutOptions {
					withoutOptions++
				}
			}
			if withoutOptions != tc.wantProblems {
				t.Fatalf("decision_without_options problems = %d, want %d (%+v)", withoutOptions, tc.wantProblems, problems)
			}
			if tc.wantSummary != "" {
				var found bool
				for _, it := range m.Inbox.Items {
					if it.Summary == tc.wantSummary && len(it.Options) == 0 {
						found = true
					}
				}
				if !found {
					t.Fatalf("no item reads %q: %+v", tc.wantSummary, m.Inbox.Items)
				}
			}
		})
	}
}

// A decision task folds only into a question that is itself an Inbox row: a
// question past the obligation rule (expired under 14d) folds nothing and
// the task keeps its row with "The options have not been sent yet." Seen in
// review round two of agent-message-queue-x36b.10: a 30-day-old question
// made the task vanish from the Inbox and the counts.
func TestInboxExpiredQuestionFoldsNoTask(t *testing.T) {
	now := requestNow
	opt := `{"decision":{"options":[{"label":"Go"},{"label":"No"}]},"task_ref":"demo-9"}`
	s, keys := inboxQuestionSnapshot(now, opt, Owner{Kind: OwnerNone})
	_ = keys
	for k, m := range s.Messages {
		m.Created = now.Add(-30 * 24 * time.Hour).Format(time.RFC3339Nano)
		s.Messages[k] = m
	}
	m := s.Project(DefaultConfig(), now, "test")
	if len(m.Inbox.Items) != 1 {
		t.Fatalf("inbox items = %+v, want 1: the task must keep its row", m.Inbox.Items)
	}
	it := m.Inbox.Items[0]
	if it.Kind != "bead" || it.Summary != "The options have not been sent yet." {
		t.Fatalf("row kind=%q summary=%q, want the unsent-options task row", it.Kind, it.Summary)
	}
}

// The page executes with every Inbox row kind present: a plain message card,
// a flagged pull request row and a decision row with no options render in
// one page. A row template that reads a field the struct lacks makes
// amq-board --html exit 1 with no file written, so every row kind executes
// here.
func TestPageRendersEveryInboxRowKind(t *testing.T) {
	now := requestNow
	s, _ := inboxQuestionSnapshot(now, "", Owner{Kind: OwnerNone})
	ref, _ := GitHubRepoRef("acme/app", 1664)
	pr := Item{Source: "github", Namespace: "acme/app", Ref: ref, Title: "fix the fold", State: StateNeedsHuman, Structural: true,
		Reason:   Reason{Field: "review", Text: "waits on your review", Since: now.Add(-15 * time.Hour)},
		Evidence: []Evidence{{Field: "type", Value: ForgePullRequest, Text: "PR #1664"}, {Field: FieldSummary, Text: "one-line fix"}, {Field: "url", URL: "https://github.com/acme/app/pull/1664"}}}
	s.Input.Results = append(s.Input.Results, NamedResult{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: []Item{pr}}})
	plain := requestMessage("plain-update", "status", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", now.Add(-time.Minute))
	s.Messages[plain.Key] = plain
	s.Input.Results[0].Result.AMQ.Gates = []Gate{
		{Session: "s1", OpenCount: 2, OldestAgeSeconds: 100},
		{Session: "s2", OpenCount: 3, OldestAgeSeconds: 127 * 24 * 3600},
		{Session: "s3", OpenCount: 1, OldestAgeSeconds: 130 * 24 * 3600},
	}
	m := s.Project(DefaultConfig(), now, "test")
	if m.Inbox.OldMail == nil || len(m.Inbox.messages) != 1 {
		t.Fatalf("fixture has old mail %v and %d plain messages, want both", m.Inbox.OldMail != nil, len(m.Inbox.messages))
	}
	var b strings.Builder
	if err := WriteHTML(&b, m, ""); err != nil {
		t.Fatalf("WriteHTML: %v", err)
	}
	if !strings.Contains(b.String(), `data-inbox-kind="message"`) {
		t.Error("the plain message card is not on the page")
	}
}

// The owner removed the Inbox Mail tab: every question card was also an
// unread mail message, so the tab listed the same items again. A question
// shows once, as its card. A plain message to the owner does not disappear:
// it is one read-only card with its subject and text. Read mail (older than
// the unread count) and the owner's own messages stay off the page.
func TestInboxShowsAPlainMessageOnceAndAQuestionOnce(t *testing.T) {
	now := requestNow
	s := requestSnapshot(
		requestMessage("read-update", "status", "p2p/lead__user", "lead", []string{reservedHuman}, "collab", now.Add(-4*time.Hour)),
		requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "collab", now.Add(-3*time.Hour)),
		requestMessage("update", "status", "p2p/lead__user", "lead", []string{reservedHuman}, "collab", now.Add(-2*time.Hour)),
		requestMessage("own-note", "status", "p2p/lead__user", reservedHuman, []string{"lead"}, "collab", now.Add(-time.Hour)),
	)
	s.Input.Results[0].Result.AMQ.Gates = []Gate{{Session: "collab", OpenCount: 2, OldestAgeSeconds: (3 * time.Hour).Seconds()}}
	m := s.Project(DefaultConfig(), now, "test")
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	html := withoutEmbeddedAssets(out.String())
	if n := strings.Count(html, "subject ask"); n != 1 {
		t.Errorf("the question shows %d times, want once", n)
	}
	cards := regexp.MustCompile(`(?s)<article class="card owner-item owner-message".*?</article>`).FindAllString(html, -1)
	if len(cards) != 1 || !strings.Contains(cards[0], "subject update") || !strings.Contains(cards[0], "body update") || !strings.Contains(cards[0], "from lead") {
		t.Fatalf("plain message cards = %q, want one card with the subject, text and sender", cards)
	}
	if strings.Contains(cards[0], "<button") || strings.Contains(cards[0], "data-command") || strings.Contains(cards[0], "amq ") {
		t.Errorf("the plain message card has a control or a command: %s", cards[0])
	}
	for _, gone := range []string{"subject read-update", "subject own-note", `data-inbox-tab="mail"`} {
		if strings.Contains(html, gone) {
			t.Errorf("page shows %q", gone)
		}
	}
	// A plain message asks nothing: it is not waiting work.
	if !strings.Contains(html, `aria-label="Inbox, 1 waiting"`) || !strings.Contains(html, `data-inbox-filter="message" aria-pressed="false">Messages 1</button>`) {
		t.Error("the Inbox count or the Messages chip is wrong")
	}
}

// The board cannot read mail for the owner. Under the plain message cards,
// once and not per card, one line says to read them in the terminal and one
// Copy button copies the read command without showing it. The command reads
// every session that has a card. With no message card there is no line and
// no button.
func TestInboxMessageCardsShareOneReadLine(t *testing.T) {
	now := requestNow
	const line = "Read these messages in your terminal."
	page := func(s Snapshot) string {
		t.Helper()
		var out strings.Builder
		if err := WriteHTML(&out, s.Project(DefaultConfig(), now, "test"), ""); err != nil {
			t.Fatal(err)
		}
		return withoutEmbeddedAssets(out.String())
	}
	s := requestSnapshot(
		requestMessage("update", "status", "p2p/lead__user", "lead", []string{reservedHuman}, "collab", now.Add(-2*time.Hour)),
		requestMessage("note", "status", "p2p/lead__user", "lead", []string{reservedHuman}, "collab", now.Add(-time.Hour)),
		requestMessage("other", "status", "p2p/lead__user", "lead", []string{reservedHuman}, "review", now.Add(-30*time.Minute)),
	)
	s.BaseRoot = "/base"
	s.Input.Results[0].Result.AMQ.Gates = []Gate{
		{Session: "collab", OpenCount: 2, OldestAgeSeconds: (2 * time.Hour).Seconds()},
		{Session: "review", OpenCount: 1, OldestAgeSeconds: (30 * time.Minute).Seconds()},
	}
	html := page(s)
	cards := regexp.MustCompile(`(?s)<article class="card owner-item owner-message".*?</article>`).FindAllStringIndex(html, -1)
	if len(cards) != 3 {
		t.Fatalf("message cards = %d, want 3", len(cards))
	}
	if n := strings.Count(html, line); n != 1 {
		t.Fatalf("the read line shows %d times, want once", n)
	}
	if at := strings.Index(html, line); at < cards[len(cards)-1][1] {
		t.Error("the read line is not under the message cards")
	}
	buttons := regexp.MustCompile(`<button type="button" class="btn copy" data-command="([^"]*)" data-project-folder>Copy read command</button>`).FindAllStringSubmatch(html, -1)
	if len(buttons) != 1 {
		t.Fatalf("read buttons = %d, want one", len(buttons))
	}
	command := stdhtml.UnescapeString(buttons[0][1])
	for _, want := range []string{"--session collab", "--session review", "amq drain --me user --limit 2 --include-body", "amq drain --me user --limit 1 --include-body"} {
		if !strings.Contains(command, want) {
			t.Errorf("read command %q lacks %q", command, want)
		}
	}
	visible := regexp.MustCompile(`(?s)<[^>]*>`).ReplaceAllString(html, " ")
	if strings.Contains(visible, "amq drain") || strings.Contains(visible, "amq env") {
		t.Error("the read command is visible on the page")
	}

	none := requestSnapshot(requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "collab", now.Add(-time.Hour)))
	none.BaseRoot = "/base"
	none.Input.Results[0].Result.AMQ.Gates = []Gate{{Session: "collab", OpenCount: 1, OldestAgeSeconds: time.Hour.Seconds()}}
	if html := page(none); strings.Contains(html, line) || strings.Contains(html, "Copy read command") || strings.Contains(html, "data-owner-messages-read") {
		t.Error("a page with no message card shows the read line")
	}

	// Unread mail with no card, a decision or the owner's own note that amq
	// thread settle writes, is counted on the read line, and its session is
	// in the read command.
	decision := requestMessage("decided", format.KindDecision, "p2p/lead__user", "lead", []string{reservedHuman}, "review", now.Add(-40*time.Minute))
	settled := requestMessage("settled", format.KindDecision, "p2p/lead__user", reservedHuman, []string{reservedHuman}, "review", now.Add(-20*time.Minute))
	// Review finding: a question, review or task that the owner had not read
	// was never counted, also when it was closed or answered and so had no
	// card. A task that arrived done then gave "Nothing waits on you" and no
	// read command.
	finished := requestMessage("finished", format.KindTodo, "p2p/lead__user", "lead", []string{reservedHuman}, "review", now.Add(-40*time.Minute))
	finished.Labels = []string{"done"}
	asked := requestMessage("asked", format.KindQuestion, "p2p/lead__user", "lead", []string{reservedHuman}, "review", now.Add(-50*time.Minute))
	answer := requestMessage("answer", format.KindAnswer, asked.Thread, reservedHuman, []string{"lead"}, "review", now.Add(-45*time.Minute), asked.ID)
	for _, row := range []struct {
		name     string
		messages []Message
		gates    []Gate
		note     string
	}{
		{"with cards", []Message{requestMessage("update", "status", "p2p/lead__user", "lead", []string{reservedHuman}, "collab", now.Add(-time.Hour)), decision, settled},
			[]Gate{{Session: "collab", OpenCount: 1, OldestAgeSeconds: time.Hour.Seconds()}, {Session: "review", OpenCount: 2, OldestAgeSeconds: time.Hour.Seconds()}},
			"Read these messages in your terminal, and 2 more unread messages."},
		{"no card", []Message{decision}, []Gate{{Session: "review", OpenCount: 1, OldestAgeSeconds: time.Hour.Seconds()}},
			"1 unread message for you. Read it in your terminal."},
		{"closed task", []Message{finished}, []Gate{{Session: "review", OpenCount: 1, OldestAgeSeconds: time.Hour.Seconds()}},
			"1 unread message for you. Read it in your terminal."},
		{"answered question still unread", []Message{asked, answer}, []Gate{{Session: "review", OpenCount: 1, OldestAgeSeconds: time.Hour.Seconds()}},
			"1 unread message for you. Read it in your terminal."},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := requestSnapshot(row.messages...)
			s.BaseRoot = "/base"
			s.Input.Results[0].Result.AMQ.Gates = row.gates
			html := page(s)
			if !strings.Contains(html, `<p class="note">`+row.note+`</p>`) {
				t.Errorf("the read line does not say %q", row.note)
			}
			buttons := regexp.MustCompile(`data-command="([^"]*)" data-project-folder>Copy read command</button>`).FindAllStringSubmatch(html, -1)
			if len(buttons) != 1 || !strings.Contains(stdhtml.UnescapeString(buttons[0][1]), "--session review") {
				t.Errorf("read buttons = %q, want one that reads the review session", buttons)
			}
			if strings.Contains(html, "subject decided") || strings.Contains(html, "subject settled") {
				t.Error("a decision got a message card")
			}
		})
	}
}

// A question's thread in the JSON views: the Inbox view reads each body from
// the evidence, and the views that read no bodies leave the field out
// instead of printing an empty text.
func TestOwnerThreadBodyIsFilledOrLeftOut(t *testing.T) {
	store, project := acquisitionTestStore(t)
	acquisition := Acquisition{ProjectID: project, Input: Input{Dir: store.BaseRoot}}
	for i, entry := range []thread.Entry{
		{ID: "ask", Thread: "p2p/lead__user", From: "lead", To: []string{reservedHuman}, Kind: format.KindQuestion, Subject: "Which path?", Body: "Which path should we take?"},
		{ID: "note", Thread: "p2p/lead__user", From: "lead", To: []string{reservedHuman}, Kind: format.KindStatus, Subject: "More", Body: "The old path is slow."},
	} {
		entry.Created = requestNow.Add(time.Duration(i-2) * time.Hour).Format(time.RFC3339Nano)
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		message := MessageFromEntry(store.BaseRoot, store.BaseRoot, "", entry, evidenceDigest(raw))
		message.Copies = []MessageCopy{{Root: store.BaseRoot, Agents: []string{"lead", reservedHuman}}}
		acquisition.Messages = append(acquisition.Messages, message)
		acquisition.Evidence = append(acquisition.Evidence, raw)
	}
	if err := store.Commit(t.Context(), acquisition); err != nil {
		t.Fatal(err)
	}
	for _, view := range []string{"inbox", "home", "status"} {
		t.Run(view, func(t *testing.T) {
			state, err := store.ReadView(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			model := state.ProjectFresh(DefaultConfig(), requestNow, "test", Freshness{})
			spec, err := SelectView(t.Context(), view, state, &model, false)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(spec.JSONFields(model))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(raw), `"thread":[`) {
				t.Fatalf("the %s view has no question thread: %s", view, raw)
			}
			if strings.Contains(string(raw), `"body":""`) {
				t.Errorf("the %s view prints an empty body: %s", view, raw)
			}
			if view == "inbox" && !strings.Contains(string(raw), "The old path is slow.") {
				t.Errorf("the Inbox view lacks the thread body: %s", raw)
			}
		})
	}
}

// A published snapshot keeps no message bodies: a message card reads its
// text from the evidence, as a question card does. A project folder in the
// subject or the text shows by its label.
func TestInboxMessageCardsReadThePublishedStore(t *testing.T) {
	store, project := acquisitionTestStore(t)
	note := thread.Entry{ID: "note", Thread: "p2p/lead__user", From: "lead", To: []string{reservedHuman}, Kind: format.KindStatus,
		Subject: "Report in " + store.BaseRoot + "/out", Body: "See " + store.BaseRoot + "/out/report.md for the numbers.", Created: requestNow.Add(-time.Hour).Format(time.RFC3339Nano)}
	raw, err := json.Marshal(note)
	if err != nil {
		t.Fatal(err)
	}
	message := MessageFromEntry(store.BaseRoot, store.BaseRoot, "", note, evidenceDigest(raw))
	message.Copies = []MessageCopy{{Root: store.BaseRoot, Agents: []string{"lead", reservedHuman}}}
	gates := []Gate{{Session: "", OpenCount: 1, OldestAgeSeconds: time.Hour.Seconds()}}
	acquisition := Acquisition{ProjectID: project, Messages: []Message{message}, Evidence: [][]byte{raw},
		Input: Input{Dir: store.BaseRoot, Results: []NamedResult{{Name: "amq", Result: Result{Status: StatusOK, ObservedAt: requestNow, AMQ: &AMQContext{Gates: gates}}}}}}
	if err := store.Commit(t.Context(), acquisition); err != nil {
		t.Fatal(err)
	}
	state, err := store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	model := state.ProjectFresh(DefaultConfig(), requestNow, "test", Freshness{})
	if err := state.FillModel(t.Context(), &model, true); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := WriteHTML(&out, model, ""); err != nil {
		t.Fatal(err)
	}
	cards := regexp.MustCompile(`(?s)<article class="card owner-item owner-message".*?</article>`).FindAllString(out.String(), -1)
	label := projectLabel(model.Project, store.BaseRoot)
	if len(cards) != 1 || !strings.Contains(cards[0], "See "+label+"/out/report.md for the numbers.") || !strings.Contains(cards[0], "Report in "+label+"/out") {
		t.Fatalf("message cards = %q, want one card with the text and subject under the label %q", cards, label)
	}
	if strings.Contains(cards[0], store.BaseRoot) {
		t.Errorf("the message card shows the project folder: %s", cards[0])
	}
}

// A served review card reads its request and its thread from the evidence:
// a published snapshot keeps no bodies, so a card with a wrong body key
// would show Approve with no request text.
func TestInboxReviewCardReadsThePublishedStore(t *testing.T) {
	store, project := acquisitionTestStore(t)
	acquisition := Acquisition{ProjectID: project, Input: Input{Dir: store.BaseRoot}}
	for i, entry := range []thread.Entry{
		{ID: "review", Thread: "p2p/lead__user", From: "lead", To: []string{reservedHuman}, Kind: format.KindReviewRequest, Subject: "Review the retry change", Body: "The retry loop now stops after three tries. The backoff doubles each time."},
		{ID: "note", Thread: "p2p/lead__user", From: "lead", To: []string{reservedHuman}, Kind: format.KindStatus, Subject: "Branch", Body: "The diff is on the branch."},
	} {
		entry.Created = requestNow.Add(time.Duration(i-2) * time.Hour).Format(time.RFC3339Nano)
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		message := MessageFromEntry(store.BaseRoot, store.BaseRoot, "", entry, evidenceDigest(raw))
		message.Copies = []MessageCopy{{Root: store.BaseRoot, Agents: []string{"lead", reservedHuman}}}
		acquisition.Messages = append(acquisition.Messages, message)
		acquisition.Evidence = append(acquisition.Evidence, raw)
	}
	if err := store.Commit(t.Context(), acquisition); err != nil {
		t.Fatal(err)
	}
	state, err := store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	model := state.ProjectFresh(DefaultConfig(), requestNow, "test", Freshness{})
	if err := state.FillModel(t.Context(), &model, true); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := WriteHTML(&out, model, ""); err != nil {
		t.Fatal(err)
	}
	cards := regexp.MustCompile(`(?s)<article class="card owner-item" data-inbox-kind="review".*?</article>`).FindAllString(out.String(), -1)
	if len(cards) != 1 {
		t.Fatalf("review cards = %q, want one", cards)
	}
	// The request text sits above the folded thread, which repeats it. The
	// summary shows only its first sentence.
	head, thread, folded := strings.Cut(cards[0], `<details class="question-thread">`)
	if !strings.Contains(head, "The backoff doubles each time.") {
		t.Errorf("the review card shows no request text above Approve: %s", cards[0])
	}
	if !folded || !strings.Contains(thread, "The diff is on the branch.") {
		t.Errorf("the review card's thread lacks its note: %s", cards[0])
	}
}

// Mail in the base root is read too: the one Copy button drains the base
// root next to the named sessions, and with only base-root mail it still
// shows. The released mail rows keep no base-root command.
func TestInboxReadLineCoversBaseRootMail(t *testing.T) {
	now := requestNow
	base := requestMessage("base", "status", "p2p/lead__user", "lead", []string{reservedHuman}, "", now.Add(-time.Hour))
	base.Root, base.Copies[0].Root = "/base", "/base"
	for _, row := range []struct {
		name     string
		messages []Message
		gates    []Gate
		sessions []string
	}{
		{"mixed", []Message{base, requestMessage("update", "status", "p2p/lead__user", "lead", []string{reservedHuman}, "collab", now.Add(-2*time.Hour))},
			[]Gate{{Session: "", OpenCount: 1, OldestAgeSeconds: time.Hour.Seconds()}, {Session: "collab", OpenCount: 1, OldestAgeSeconds: (2 * time.Hour).Seconds()}},
			[]string{"", "collab"}},
		{"base root only", []Message{base}, []Gate{{Session: "", OpenCount: 1, OldestAgeSeconds: time.Hour.Seconds()}}, []string{""}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := requestSnapshot(row.messages...)
			s.BaseRoot = "/base"
			s.Input.Results[0].Result.AMQ.Gates = row.gates
			m := s.Project(DefaultConfig(), now, "test")
			for _, mail := range m.Inbox.Mail {
				if mail.Session == "" && mail.Read != nil {
					t.Fatalf("the released base-root mail row gained a command: %+v", mail.Read)
				}
			}
			var out strings.Builder
			if err := WriteHTML(&out, m, ""); err != nil {
				t.Fatal(err)
			}
			html := withoutEmbeddedAssets(out.String())
			buttons := regexp.MustCompile(`<button type="button" class="btn copy" data-command="([^"]*)" data-project-folder>Copy read command</button>`).FindAllStringSubmatch(html, -1)
			if len(buttons) != 1 {
				t.Fatalf("read buttons = %d, want one", len(buttons))
			}
			command := stdhtml.UnescapeString(buttons[0][1])
			var sessions []string
			for _, env := range regexp.MustCompile(`amq env (?:--session (\S+) )?--me user --shell sh`).FindAllStringSubmatch(command, -1) {
				sessions = append(sessions, env[1])
			}
			if !slices.Equal(sessions, row.sessions) || strings.Count(command, "amq drain --me user --limit 1 --include-body") != len(row.sessions) {
				t.Fatalf("read command drains %q, want %q: %s", sessions, row.sessions, command)
			}
			visible := regexp.MustCompile(`(?s)<[^>]*>`).ReplaceAllString(html, " ")
			if strings.Contains(visible, "amq drain") || strings.Contains(visible, "amq env") {
				t.Error("the read command is visible on the page")
			}
		})
	}
}

// The read line belongs to the message cards: a kind chip that hides every
// message card hides the line, and the Messages chip shows it again.
func TestInboxReadLineFollowsTheMessageCards(t *testing.T) {
	now := requestNow
	s := requestSnapshot(
		requestMessage("update", "status", "p2p/lead__user", "lead", []string{reservedHuman}, "collab", now.Add(-2*time.Hour)),
		requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "collab", now.Add(-time.Hour)),
	)
	s.BaseRoot = "/base"
	s.Input.Results[0].Result.AMQ.Gates = []Gate{{Session: "collab", OpenCount: 2, OldestAgeSeconds: (2 * time.Hour).Seconds()}}
	var out strings.Builder
	if err := WriteHTML(&out, s.Project(DefaultConfig(), now, "test"), ""); err != nil {
		t.Fatal(err)
	}
	runServedPage(t, out.String(), `
  const view = document.getElementById("inbox");
  const read = view.querySelector("[data-owner-messages-read]");
  const kindChip = kind => view.querySelectorAll("[data-inbox-filter]").find(c => c.dataset.inboxFilter === kind);
  go("#inbox");
  assert.ok(read && !read.hidden, "the read line is hidden with every card shown");
  fire("click", kindChip("question"));
  assert.ok(read.hidden, "the read line shows with every message card hidden");
  fire("click", kindChip("message"));
  assert.ok(!read.hidden, "the Messages chip did not show the read line");
`)

	// Unread mail with no card keeps the line under All, though no message
	// card shows.
	only := requestSnapshot(
		requestMessage("decided", format.KindDecision, "p2p/lead__user", "lead", []string{reservedHuman}, "collab", now.Add(-2*time.Hour)),
		requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "collab", now.Add(-time.Hour)),
	)
	only.BaseRoot = "/base"
	only.Input.Results[0].Result.AMQ.Gates = []Gate{{Session: "collab", OpenCount: 2, OldestAgeSeconds: (2 * time.Hour).Seconds()}}
	out.Reset()
	if err := WriteHTML(&out, only.Project(DefaultConfig(), now, "test"), ""); err != nil {
		t.Fatal(err)
	}
	runServedPage(t, out.String(), `
  const view = document.getElementById("inbox");
  const read = view.querySelector("[data-owner-messages-read]");
  const kindChip = kind => view.querySelectorAll("[data-inbox-filter]").find(c => c.dataset.inboxFilter === kind);
  go("#inbox");
  assert.ok(read && !read.hidden, "unread mail with no card hid the read line");
  fire("click", kindChip("question"));
  assert.ok(read.hidden, "the Questions chip kept the read line");
`)
}

// Mail for you splits at the obligation age: newer mail is one row per
// session with its read command, older mail is one folded line with no
// command, so old mail never shouts.
func TestInboxMailSplitsAtObligationAge(t *testing.T) {
	now := requestNow
	s := requestSnapshot()
	s.Input.Results[0].Result.AMQ.Gates = []Gate{
		{Session: "s1", OpenCount: 4, OldestAgeSeconds: (20 * time.Minute).Seconds()},
		{Session: "s2", OpenCount: 12, OldestAgeSeconds: (127 * 24 * time.Hour).Seconds()},
		{Session: "s3", OpenCount: 21, OldestAgeSeconds: (130 * 24 * time.Hour).Seconds()},
	}
	m := s.Project(DefaultConfig(), now, "test")
	in := m.Inbox
	if len(in.Mail) != 1 || in.Mail[0].Session != "s1" {
		t.Fatalf("mail rows = %+v, want only s1", in.Mail)
	}
	if in.OldMail == nil || in.OldMail.Sessions != 2 || in.OldMail.Unread != 33 {
		t.Fatalf("old mail = %+v, want 2 sessions, 33 unread", in.OldMail)
	}
	var text strings.Builder
	if err := WriteText(&text, m); err != nil {
		t.Fatal(err)
	}
	out := text.String()
	if !strings.Contains(out, "mail: s1 4 unread") {
		t.Errorf("text lacks the s1 mail row:\n%s", out)
	}
	if strings.Contains(out, "mail: s2") || strings.Contains(out, "mail: s3") {
		t.Errorf("old sessions still have their own mail lines:\n%s", out)
	}
}

// Agent-message-queue-x36b.10 review, seen on 1500a966: the mail split re-parsed obligation_max_age as
// seconds-of-seconds, so "1h" folded nothing and printed an absurd max age.
// The split uses the ask cutoff's rule exactly: "1h" folds 3601 s, keeps
// 3599 s, and "0" (expiry disabled) folds nothing with no max-age line.
func TestInboxMailSplitUsesTheObligationRuleUnits(t *testing.T) {
	cfg := DefaultConfig()
	cfg.ObligationMaxAge = "1h"
	s := requestSnapshot()
	s.Input.Results[0].Result.AMQ.Gates = []Gate{
		{Session: "s1", OpenCount: 2, OldestAgeSeconds: 3599},
		{Session: "s2", OpenCount: 2, OldestAgeSeconds: 3601},
	}
	s.Input.Results[0].Result.AMQ.Sessions = []SessionInfo{{Name: "s1", Path: "/base/s1"}, {Name: "s2", Path: "/base/s2"}}
	in := s.Project(cfg, requestNow, "test").Inbox
	if len(in.Mail) != 1 || in.Mail[0].Session != "s1" {
		t.Fatalf("mail rows = %+v, want only s1 (3599s)", in.Mail)
	}
	if in.OldMail == nil || in.OldMail.Sessions != 1 || in.OldMail.Unread != 2 {
		t.Fatalf("old mail = %+v, want s2 folded", in.OldMail)
	}
	if in.MaxAge != "1h0m0s" {
		t.Fatalf("max age = %q, want 1h0m0s", in.MaxAge)
	}
	if len(in.OldMail.Rows) != 1 || in.OldMail.Rows[0].Session != "s2" || in.OldMail.Rows[0].Read == nil {
		t.Fatalf("old mail rows = %+v, want s2 with its read command", in.OldMail.Rows)
	}
	cfg.ObligationMaxAge = "0"
	s = requestSnapshot()
	s.Input.Results[0].Result.AMQ.Gates = []Gate{
		{Session: "s1", OpenCount: 2, OldestAgeSeconds: 127 * 24 * 3600},
		{Session: "s2", OpenCount: 3, OldestAgeSeconds: 400 * 24 * 3600},
	}
	in = s.Project(cfg, requestNow, "test").Inbox
	// A zero cutoff disables expiry: nothing folds even when every
	// session's oldest message is far past any real age.
	if len(in.Mail) != 2 || in.OldMail != nil {
		t.Fatalf("mail = %+v old = %+v, want two open rows and nothing folded", in.Mail, in.OldMail)
	}
}

// Agent-message-queue-x36b.10 review, seen on 1500a966: the review row was "Review #1664" with no age,
// and the Flow attention line's oldest was empty. The row carries the PR's
// title and its opened time.
func TestInboxReviewRowCarriesTitleAndAge(t *testing.T) {
	now := requestNow
	ref, _ := GitHubRepoRef("acme/app", 1664)
	created := now.Add(-15 * time.Hour)
	pr := Item{Ref: ref, Title: "fix(wake): cancel a peer doorbell", State: StateNeedsHuman,
		WaitsOn: []Owner{{Kind: OwnerHuman, Display: "owner"}},
		Evidence: []Evidence{
			{Field: "type", Value: ForgePullRequest, Text: "PR #1664", URL: "https://github.com/acme/app/pull/1664"},
			{Field: "createdAt", At: created},
		}}
	s := requestSnapshot()
	s.Input.Results = append(s.Input.Results, NamedResult{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: []Item{pr}}})
	m := s.Project(DefaultConfig(), now, "test")
	if len(m.Inbox.Items) != 1 {
		t.Fatalf("inbox items = %+v", m.Inbox.Items)
	}
	it := m.Inbox.Items[0]
	if it.Title != "Review #1664: fix(wake): cancel a peer doorbell" {
		t.Fatalf("title = %q, want the PR's title after the number", it.Title)
	}
	if !it.Since.Equal(created) {
		t.Fatalf("since = %v, want the PR's opened time %v", it.Since, created)
	}
	page := buildInboxPage(m.Inbox, now)
	if len(page.Items) != 1 || page.Items[0].Age == "" {
		t.Fatalf("the review row has no age: %+v", page.Items)
	}
}

// The one-way mark rides only a VALID decision on an open obligation owed
// to the human: the item shows "One-way door" on its first line, the
// options stay the answer, and a not-valid block never marks the item.
func TestInboxOneWayDoorMark(t *testing.T) {
	ask := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
	if err := json.Unmarshal([]byte(`{"decision":{"options":[{"label":"Go","summary":"Ships the unreversible release."},{"label":"Not yet"}],"door":"one-way","blocking":true}}`), &ask.Context); err != nil {
		t.Fatal(err)
	}
	m := requestSnapshot(ask).Project(DefaultConfig(), requestNow, "test")
	if len(m.Inbox.Items) != 1 {
		t.Fatalf("inbox items = %d, want 1", len(m.Inbox.Items))
	}
	it := m.Inbox.Items[0]
	if it.Door != "one-way" {
		t.Fatalf("door = %q, want one-way", it.Door)
	}
	if len(it.Options) != 2 || !it.Blocking {
		t.Fatalf("options %v blocking %v, want the options as the answer", it.Options, it.Blocking)
	}
	var text strings.Builder
	if err := WriteText(&text, m); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), "[One-way door]") {
		t.Errorf("text lacks the one-way mark:\n%s", text.String())
	}
	// A not-valid one-way block (blocking false here) leaves the item
	// unmarked and without options.
	bad := requestMessage("bad", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
	if err := json.Unmarshal([]byte(`{"decision":{"options":[{"label":"Go"}],"door":"one-way","blocking":false}}`), &bad.Context); err != nil {
		t.Fatal(err)
	}
	m2 := requestSnapshot(bad).Project(DefaultConfig(), requestNow, "test")
	if len(m2.Inbox.Items) != 1 || m2.Inbox.Items[0].Door != "" || m2.Inbox.Items[0].NoAnswer == "" {
		t.Fatalf("not-valid block marked the item: door %q no-answer %q", m2.Inbox.Items[0].Door, m2.Inbox.Items[0].NoAnswer)
	}
}

// The page executes the one-way shape and shows the mark beside the title;
// the flow card carries the same mark (row 5c of the round-three list).
func TestInboxOneWayDoorPage(t *testing.T) {
	ask := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
	if err := json.Unmarshal([]byte(`{"decision":{"options":[{"label":"Go","summary":"Ships the unreversible release."},{"label":"Not yet"}],"door":"one-way","blocking":true}}`), &ask.Context); err != nil {
		t.Fatal(err)
	}
	m := requestSnapshot(ask).Project(DefaultConfig(), requestNow, "test")
	page := &strings.Builder{}
	if err := WriteHTML(page, m, "amq-board --html"); err != nil {
		t.Fatalf("WriteHTML failed on the one-way shape: %v", err)
	}
	if !strings.Contains(page.String(), "One-way door") {
		t.Errorf("page lacks the one-way mark")
	}
	if !strings.Contains(page.String(), `class="mark mark-door"`) {
		t.Errorf("page lacks the door glyph")
	}
	// The combined shape: one not-valid item beside the one-way item and a
	// Decided row, so the page executes every shape of the mark at once.
	bad := requestMessage("bad", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-2*time.Hour))
	if err := json.Unmarshal([]byte(`{"decision":{"options":[{"label":"Go"}],"door":"one-way","blocking":false}}`), &bad.Context); err != nil {
		t.Fatal(err)
	}
	rec := requestMessage("rec", "decision", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-3*time.Hour))
	if err := json.Unmarshal([]byte(`{"decision":{"options":[{"label":"Go"},{"label":"Not yet"}],"door":"two-way","decided":"Go"}}`), &rec.Context); err != nil {
		t.Fatal(err)
	}
	m2 := requestSnapshot(ask, bad, rec).Project(DefaultConfig(), requestNow, "test")
	page2 := &strings.Builder{}
	if err := WriteHTML(page2, m2, "amq-board --html"); err != nil {
		t.Fatalf("WriteHTML failed on the combined shape: %v", err)
	}
	html2 := page2.String()
	if !strings.Contains(html2, "One-way door") || strings.Count(html2, "not valid") < 1 {
		t.Errorf("the combined page lost the mark or the not-valid line")
	}
}

// A one-way card has no Acknowledge, since the sign-off path refuses it; a
// two-way card keeps it.
func TestInboxAcknowledgeOnlyOnTwoWayCards(t *testing.T) {
	cfg := DefaultConfig()
	render := func(door string) string {
		ask := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
		if err := json.Unmarshal([]byte(`{"decision":{"options":[{"label":"Go"},{"label":"Not yet"}],"door":"`+door+`","blocking":true}}`), &ask.Context); err != nil {
			t.Fatal(err)
		}
		m := requestSnapshot(ask).Project(cfg, requestNow, "test")
		var page strings.Builder
		if err := writeLiveHTML(&page, m, "write-token", ""); err != nil {
			t.Fatal(err)
		}
		return withoutEmbeddedAssets(page.String())
	}
	if page := render("one-way"); strings.Contains(page, "data-acknowledge") || !strings.Contains(page, `data-one-way="true"`) {
		t.Error("a one-way card offers Acknowledge")
	}
	if page := render("two-way"); !strings.Contains(page, "data-acknowledge") || strings.Contains(page, `data-one-way="true"`) {
		t.Error("a two-way card lost Acknowledge or took the sign-off path")
	}
	cfg.OneWayAnswers = OneWayOrdinary
	if page := render("one-way"); strings.Contains(page, `data-one-way="true"`) || !strings.Contains(page, `data-door="one-way"`) {
		t.Error("an unsigned one-way card took the sign-off path or lost its mark")
	}
}

// A bead labelled door:two-way is not marked "One-way door", and its answers
// do not take the one-way sign-off path.
func TestInboxTwoWayBeadIsNotMarkedOneWay(t *testing.T) {
	s := requestSnapshot()
	s.BaseRoot = "/base"
	s.Input.Known = map[string]string{"demo-7": "open"}
	s.Input.Results = append(s.Input.Results, NamedResult{Name: "beads", Result: Result{Status: StatusOK, ObservedAt: requestNow, Namespace: "/work/.beads"}})
	ref, _ := Bead("demo-7")
	alias := "beads:/work/.beads:demo-7"
	fact := Item{Source: "beads", Namespace: "/work/.beads", Ref: ref, Title: "The owner renames the default", State: StateNeedsHuman, Structural: true,
		Owner:     Owner{Kind: OwnerHuman, Display: "you"},
		Reason:    Reason{Field: "labels", Text: "this task is yours to do", Since: requestNow.Add(-time.Hour)},
		BeadCards: &BeadCards{Human: true, Door: DoorTwoWay, PlainLine: "Rename the default; it can be renamed back."},
	}
	s.Tasks["task-human"] = Task{ID: "task-human", Title: fact.Title, Authority: alias, Aliases: []string{alias}}
	s.Facts[alias] = AliasFact{Alias: alias, Fact: fact, ObservedAt: requestNow}
	m := s.Project(DefaultConfig(), requestNow, "test")
	if len(m.Inbox.Items) != 1 || m.Inbox.Items[0].Door != DoorTwoWay {
		t.Fatalf("inbox items = %+v, want the two-way bead row", m.Inbox.Items)
	}
	var page strings.Builder
	if err := writeLiveHTML(&page, m, "write-token", ""); err != nil {
		t.Fatal(err)
	}
	if html := withoutEmbeddedAssets(page.String()); strings.Contains(html, "One-way door") || strings.Contains(html, `data-one-way="true"`) || strings.Contains(html, `data-door=`) {
		t.Error("a two-way bead is marked as a one-way door")
	}
}

// The task join reads context.task_ref through format.ParseTaskRef, the
// one shape rule: a value the format refuses (white space such as U+00A0,
// which the old local check accepted) joins nothing, and a message whose
// context_error is set joins nothing.
func TestInboxTaskRefJoinUsesFormatShape(t *testing.T) {
	now := requestNow
	// U+00A0 inside the ref: the format refuses white space anywhere.
	const nbspRef = `{"decision":{"options":[{"label":"Go"},{"label":"No"}]},"task_ref":"demo\u00a09"}`
	s, _ := inboxQuestionSnapshot(now, nbspRef, Owner{Kind: OwnerNone})
	m := s.Project(DefaultConfig(), now, "test")
	joined := false
	for _, it := range m.Inbox.Items {
		if it.Kind == "hidden" || (it.Kind == "question" && it.Bead == "demo-9") {
			joined = true
		}
	}
	if joined {
		t.Fatalf("a ref with U+00A0 joined the task: items = %+v", m.Inbox.Items)
	}
	found := false
	for _, it := range m.Inbox.Items {
		if it.Kind == "bead" && it.Summary == "The options have not been sent yet." {
			found = true
		}
	}
	if !found {
		t.Fatalf("the task lost its unsent-options row: items = %+v", m.Inbox.Items)
	}
	// A message whose context is ambiguous joins nothing, whatever the ref
	// says.
	s2, _ := inboxQuestionSnapshot(now, `{"decision":{"options":[{"label":"Go"},{"label":"No"}]},"task_ref":"demo-9"}`, Owner{Kind: OwnerNone})
	for k, msg := range s2.Messages {
		msg.ContextError = "context.decision.decided"
		s2.Messages[k] = msg
	}
	m2 := s2.Project(DefaultConfig(), now, "test")
	for _, it := range m2.Inbox.Items {
		if it.Kind == "hidden" || (it.Kind == "question" && it.Bead == "demo-9") {
			t.Fatalf("an ambiguous message joined the task: items = %+v", m2.Inbox.Items)
		}
	}
}

// The author's words on a review row (bead agent-message-queue-sfci, design
// row anatomy F1) (bead agent-message-queue-sfci, design
// row anatomy F1): the owner words are "you" only for the owner of the work.
// A review row says who pushed the PR: "pushed from your account" for the
// viewer's own PR, "pushed by a contributor" for an outside author.
func TestInboxReviewRowSaysWhoPushedThePullRequest(t *testing.T) {
	now := requestNow
	for author, want := range map[string]string{
		"your account": "pushed from your account",
		"contributor":  "pushed by contributor",
	} {
		ref, _ := GitHubRepoRef("acme/app", 1664)
		pr := Item{Ref: ref, Title: "fix(wake): cancel a peer doorbell", State: StateNeedsHuman,
			WaitsOn: []Owner{{Kind: OwnerHuman, Display: "owner"}},
			Reason:  Reason{Field: "reviewRequests", Text: "your review requested", Since: now.Add(-15 * time.Hour)},
			Evidence: []Evidence{
				{Field: "type", Value: ForgePullRequest, Text: "PR #1664", URL: "https://github.com/acme/app/pull/1664"},
				{Field: "author", Value: author, Text: "some-login"},
			}}
		s := requestSnapshot()
		s.Input.Results = append(s.Input.Results, NamedResult{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: []Item{pr}}})
		m := s.Project(DefaultConfig(), now, "test")
		if len(m.Inbox.Items) != 1 {
			t.Fatalf("inbox items = %+v, want the flagged PR", m.Inbox.Items)
		}
		if got := m.Inbox.Items[0].From; got != want {
			t.Errorf("author %q reads %q, want %q", author, got, want)
		}
	}
}

// The field defect (2026-11-06): a session sat 8 hours on an unanswered
// prompt and the board showed nothing. A seat whose doctor dialog object
// waits past dialog_wait is one blocking Inbox item with no answer command
// and the wake check as Details; a marker older than the wake's quiet hold
// reads may still wait and never blocks, because its age is not proof the
// prompt closed. A seat with no dialog object gives no item.
func TestInboxShowsASeatWaitingOnAPrompt(t *testing.T) {
	s := requestSnapshot()
	s.Input.Results[0].Result.AMQ = &AMQContext{Project: "proj", Sessions: []SessionInfo{{Name: "s1", Path: "/q/s1"}}}
	s.Input.Results[0].Result.Roster = []RosterEntry{{
		Session: "s1", Handle: "worker", ValidHandle: true, Counted: true,
		Dialog: &RosterDialog{State: "open", OpenedAt: requestNow.Add(-5 * time.Minute).Format(time.RFC3339), Harness: harness.Claude, What: "Bash"},
	}}
	m := s.Project(DefaultConfig(), requestNow, "test")
	if len(m.Inbox.Items) != 1 {
		t.Fatalf("inbox items = %+v, want 1", m.Inbox.Items)
	}
	it := m.Inbox.Items[0]
	if !it.Blocking || it.Title != "worker waits on a prompt" || it.Kind != "prompt" || it.Since.IsZero() {
		t.Fatalf("item = %+v, want blocking worker waits on a prompt with the marker's age", it)
	}
	if !strings.Contains(it.Summary, "permission prompt (Bash)") || !strings.Contains(it.Summary, "Only someone at that terminal") {
		t.Fatalf("summary = %q", it.Summary)
	}
	if len(it.Answer) != 0 || it.NoAnswer != "" {
		t.Fatalf("answers = %+v, no_answer %q; a prompt has no answer command", it.Answer, it.NoAnswer)
	}
	if it.Read == nil || it.Read.Command != wrapProjectCommand("/q/s1", "s1", "worker", "amq wake check --me worker --json --locate-seat") {
		t.Fatalf("read = %+v, want the wake check command", it.Read)
	}

	// A marker older than the wake's quiet hold is unconfirmed: the item
	// stays, non-blocking, and says the wait is not confirmed.
	s.Input.Results[0].Result.Roster[0].Dialog.State = "unconfirmed"
	s.Input.Results[0].Result.Roster[0].Dialog.OpenedAt = requestNow.Add(-3 * time.Hour).Format(time.RFC3339)
	m = s.Project(DefaultConfig(), requestNow, "test")
	if len(m.Inbox.Items) != 1 || m.Inbox.Items[0].Blocking {
		t.Fatalf("items = %+v, want one unconfirmed item that does not block", m.Inbox.Items)
	}
	if !strings.Contains(m.Inbox.Items[0].Summary, "may still show a prompt") {
		t.Fatalf("summary = %q, want may still wait", m.Inbox.Items[0].Summary)
	}
	if m.Inbox.Items[0].Title != "worker may still wait on a prompt" {
		t.Fatalf("title = %q, want may still wait on a prompt", m.Inbox.Items[0].Title)
	}

	// Review round two: a blocking question, an ordinary question and an
	// open prompt sort by the one rule - the blocking items first, oldest
	// first, the prompt among them.
	cfg := DefaultConfig()
	cfg.DialogWait = 20 * time.Minute
	s.Input.Results[0].Result.Roster[0].Dialog = &RosterDialog{State: "open", OpenedAt: requestNow.Add(-12 * time.Minute).Format(time.RFC3339), Harness: harness.Claude, What: "Bash"}
	m = s.Project(cfg, requestNow, "test")
	if len(m.Inbox.Items) != 0 {
		t.Fatalf("items = %+v, want none: a 12-minute prompt under a 20-minute dialog_wait is under the one threshold", m.Inbox.Items)
	}
	s.Input.Results[0].Result.Roster[0].Dialog.OpenedAt = requestNow.Add(-25 * time.Minute).Format(time.RFC3339)
	m = s.Project(cfg, requestNow, "test")
	if len(m.Inbox.Items) != 1 || !m.Inbox.Items[0].Blocking {
		t.Fatalf("items = %+v, want one blocking item past the shared threshold", m.Inbox.Items)
	}

	// One threshold for both states on both faces: an unconfirmed marker
	// also earns its Inbox item only past dialog_wait, the same threshold
	// the check problem uses. A 12-minute unconfirmed marker under a
	// 20-minute dialog_wait stays out of the Inbox.
	s.Input.Results[0].Result.Roster[0].Dialog = &RosterDialog{State: "unconfirmed", OpenedAt: requestNow.Add(-12 * time.Minute).Format(time.RFC3339), Harness: harness.Claude, What: "Bash"}
	m = s.Project(cfg, requestNow, "test")
	if len(m.Inbox.Items) != 0 {
		t.Fatalf("items = %+v, want none: a 12-minute unconfirmed marker under a 20-minute dialog_wait is under the one threshold", m.Inbox.Items)
	}
	s.Input.Results[0].Result.Roster[0].Dialog.OpenedAt = requestNow.Add(-25 * time.Minute).Format(time.RFC3339)
	m = s.Project(cfg, requestNow, "test")
	if len(m.Inbox.Items) != 1 || m.Inbox.Items[0].Blocking {
		t.Fatalf("items = %+v, want one non-blocking unconfirmed item past the shared threshold", m.Inbox.Items)
	}

	// No dialog object (an older amq binary) or a measured none: no item.
	s.Input.Results[0].Result.Roster[0].Dialog = nil
	if m := s.Project(DefaultConfig(), requestNow, "test"); len(m.Inbox.Items) != 0 {
		t.Fatalf("items = %+v, want none without a dialog object", m.Inbox.Items)
	}
}

// The unconfirmed prompt item says "not confirmed" wherever its age shows:
// the text row's meta and the page's item-meta line.
func TestInboxUnconfirmedPromptMetaSaysNotConfirmed(t *testing.T) {
	s := requestSnapshot()
	s.Input.Results[0].Result.AMQ = &AMQContext{Project: "proj", Sessions: []SessionInfo{{Name: "s1", Path: "/q/s1"}}}
	s.Input.Results[0].Result.Roster = []RosterEntry{{
		Session: "s1", Handle: "worker", ValidHandle: true, Counted: true,
		Dialog: &RosterDialog{State: "unconfirmed", OpenedAt: requestNow.Add(-3 * time.Hour).Format(time.RFC3339), Harness: harness.Pi, What: "ui_prompt"},
	}}
	m := s.Project(DefaultConfig(), requestNow, "test")
	if len(m.Inbox.Items) != 1 {
		t.Fatalf("items = %+v, want one", m.Inbox.Items)
	}
	// The text row.
	var b strings.Builder
	writeInbox(&b, m.Inbox, requestNow, true)
	if line := b.String(); !strings.Contains(line, "may still wait on a prompt") ||
		!strings.Contains(line, "3 h · not confirmed") {
		t.Fatalf("text row = %q, want the age and the not-confirmed note", line)
	}
	// The page item.
	pi := buildInboxItem(m.Inbox.Items[0], requestNow)
	if !pi.Unconfirmed || !strings.Contains(pi.Age, "ago") {
		t.Fatalf("page item = %+v, want the unconfirmed mark beside its age", pi)
	}
	var page strings.Builder
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page.String(), "not confirmed") {
		t.Error("the page's item-meta lacks the not-confirmed note")
	}
	// A confirmed prompt item does not carry the note.
	s.Input.Results[0].Result.Roster[0].Dialog = &RosterDialog{State: "open", OpenedAt: requestNow.Add(-10 * time.Minute).Format(time.RFC3339), Harness: harness.Claude, What: "Bash"}
	m = s.Project(DefaultConfig(), requestNow, "test")
	if len(m.Inbox.Items) != 1 || !m.Inbox.Items[0].Blocking {
		t.Fatalf("items = %+v, want one blocking", m.Inbox.Items)
	}
	if itemUnconfirmedNote(m.Inbox.Items[0]) != "" {
		t.Error("a confirmed prompt item says not confirmed")
	}
}

// The unconfirmed prompt item leaves the Inbox at obligation_max_age, the
// one mail-expiry window: an item a day inside the window stays, one past
// it is gone. A wrong change here (dropping the condition) fails the
// second half.
func TestInboxUnconfirmedPromptLeavesAtObligationMaxAge(t *testing.T) {
	s := requestSnapshot()
	s.Input.Results[0].Result.AMQ = &AMQContext{Project: "proj", Sessions: []SessionInfo{{Name: "s1", Path: "/q/s1"}}}
	s.Input.Results[0].Result.Roster = []RosterEntry{{
		Session: "s1", Handle: "worker", ValidHandle: true, Counted: true,
		Dialog: &RosterDialog{State: "unconfirmed", OpenedAt: requestNow.Add(-13 * 24 * time.Hour).Format(time.RFC3339), Harness: harness.Pi, What: "ui_prompt"},
	}}
	cfg := DefaultConfig()
	if m := s.Project(cfg, requestNow, "test"); len(m.Inbox.Items) != 1 {
		t.Fatalf("items = %+v, want the 13-day unconfirmed item inside the %s window", m.Inbox.Items, cfg.obligationMaxAge())
	}
	s.Input.Results[0].Result.Roster[0].Dialog.OpenedAt = requestNow.Add(-15 * 24 * time.Hour).Format(time.RFC3339)
	if m := s.Project(cfg, requestNow, "test"); len(m.Inbox.Items) != 0 {
		t.Fatalf("items = %+v, want none past the obligation window", m.Inbox.Items)
	}
	// A confirmed prompt is not on the mail-expiry clock: its wait is a
	// fact, and it blocks until someone answers it.
	s.Input.Results[0].Result.Roster[0].Dialog = &RosterDialog{State: "open", OpenedAt: requestNow.Add(-15 * 24 * time.Hour).Format(time.RFC3339), Harness: harness.Claude, What: "Bash"}
	if m := s.Project(cfg, requestNow, "test"); len(m.Inbox.Items) != 1 || !m.Inbox.Items[0].Blocking {
		t.Fatalf("items = %+v, want the confirmed prompt still blocking", m.Inbox.Items)
	}
}
