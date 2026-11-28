package board

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func atkPR(now time.Time, title string) Item {
	ref, _ := GitHubRepoRef("acme/app", 1664)
	return Item{Ref: ref, Title: title, State: StateNeedsHuman,
		WaitsOn: []Owner{{Kind: OwnerHuman, Display: "owner"}},
		Reason:  Reason{Field: "reviewRequests", Text: "your review requested", Since: now.Add(-15 * time.Hour)},
		Evidence: []Evidence{
			{Field: "type", Value: ForgePullRequest, Text: "PR #1664", URL: "https://github.com/acme/app/pull/1664"},
			{Field: "summary", Value: "A <script>alert(1)</script> \"q\" summary."},
		}}
}

func atkSnap(now time.Time, withPR bool, decisionState State, issueType string, owner Owner, qctx ...string) (Snapshot, []string) {
	s := requestSnapshot()
	if withPR {
		s.Input.Results = append(s.Input.Results, NamedResult{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: []Item{atkPR(now, "<script>x</script> \"t\"")}}})
	}
	ref, _ := Bead("demo-9")
	alias := "beads:/work/.beads:demo-9"
	fact := Item{Source: "beads", Namespace: "/work/.beads", Ref: ref, Title: "demo-9", State: decisionState, Structural: true,
		Owner:    owner,
		Reason:   Reason{Field: "issue_type", Text: "decision waits on you", Since: now.Add(-time.Hour)},
		Evidence: []Evidence{{Field: "issue_type", Value: issueType}}}
	s.Tasks["task-decision"] = Task{ID: "task-decision", Title: "demo-9", Authority: alias, Aliases: []string{alias}}
	s.Facts[alias] = AliasFact{Alias: alias, Fact: fact, ObservedAt: now}
	var ids []string
	for i, c := range qctx {
		ask := requestMessage(fmt.Sprintf("ask%d", i), "question", "p2p/lead__user", "lead", []string{reservedHuman}, fmt.Sprintf("s%d", i+1), now.Add(-time.Hour))
		if err := json.Unmarshal([]byte(c), &ask.Context); err != nil {
			panic(err)
		}
		s.Messages[ask.Key] = ask
		ids = append(ids, ask.Key)
	}
	return s, ids
}

func atkReport(t *testing.T, label string, m Model, now time.Time) {
	t.Helper()
	var text strings.Builder
	_ = WriteText(&text, m)
	hl := ""
	for _, l := range strings.Split(text.String(), "\n") {
		if strings.Contains(l, "needs you ") {
			hl = l
			break
		}
	}
	html := ""
	var hb strings.Builder
	if err := WriteHTML(&hb, m, ""); err == nil {
		html = hb.String()
	}
	attn := ""
	if i := strings.Index(html, `id="needs-you"`); i >= 0 {
		attn = html[i : i+400]
	}
	kinds := []string{}
	for _, it := range m.Inbox.Items {
		kinds = append(kinds, it.Kind+":"+it.Title)
	}
	m.PublishedAt = now
	probs, err := Check(m, DefaultConfig(), now)
	pk := []string{}
	for _, p := range probs {
		if p.Kind == ProblemDecisionWithoutOptions {
			pk = append(pk, p.Incident())
		}
	}
	t.Logf("%s: items=%d %v | needsYou=%d nav=%d | textHL=%q | attn=%q | check err=%v dwo=%v", label, len(m.Inbox.Items), kinds, needsYou(m).count, buildInboxPage(m.Inbox, now).Count, hl, strings.ReplaceAll(attn[:min(len(attn), 260)], "\n", " "), err, pk)
}

func TestAtk(t *testing.T) {
	now := requestNow
	agent := Owner{Kind: OwnerAgent, Handle: "claude"}
	opt := `{"decision":{"options":[{"label":"Go"},{"label":"No"}],"recommended":"Go"},"task_ref":"demo-9"}`
	for _, tc := range []struct {
		name string
		pr   bool
		st   State
		typ  string
		ctx  []string
	}{
		{"PR+task+question-names-it", true, StateNeedsHuman, "decision", []string{opt}},
		{"PR+task no question", true, StateNeedsHuman, "decision", nil},
		{"question names missing bead", false, StateNeedsHuman, "decision", []string{`{"task_ref":"demo-77"}`}},
		{"question names task, task not decision", false, StateNeedsHuman, "task", []string{opt}},
		{"closed decision task", false, StateDone, "decision", nil},
		{"two questions same task", false, StateNeedsHuman, "decision", []string{opt, opt}},
		{"bead number", false, StateNeedsHuman, "decision", []string{`{"task_ref":5}`}},
		{"bead object", false, StateNeedsHuman, "decision", []string{`{"task_ref":{"a":1}}`}},
		{"bead long", false, StateNeedsHuman, "decision", []string{`{"task_ref":"` + strings.Repeat("a", 100000) + `"}`}},
		{"question second session only", false, StateNeedsHuman, "decision", []string{`{}`, opt}},
	} {
		s, keys := atkSnap(now, tc.pr, tc.st, tc.typ, agent, tc.ctx...)
		_ = keys
		m := s.Project(DefaultConfig(), now, "test")
		atkReport(t, tc.name, m, now)
	}
	// dismissed question
	s, keys := atkSnap(now, false, StateNeedsHuman, "decision", agent, opt)
	s.Dismissed[keys[0]] = true
	atkReport(t, "dismissed question", s.Project(DefaultConfig(), now, "test"), now)
	s, keys = atkSnap(now, false, StateNeedsHuman, "decision", agent, opt)
	s.ActionCancelled[keys[0]] = true
	atkReport(t, "cancelled question", s.Project(DefaultConfig(), now, "test"), now)
	// expired obligation
	s, _ = atkSnap(now, false, StateNeedsHuman, "decision", agent)
	old := requestMessage("oldq", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", now.Add(-30*24*time.Hour))
	s.Messages[old.Key] = old
	atkReport(t, "expired question 30d", s.Project(DefaultConfig(), now, "test"), now)
}

func TestAtkMail(t *testing.T) {
	now := requestNow
	for _, maxAge := range []string{"", "1h", "0", "0s"} {
		cfg := DefaultConfig()
		cfg.ObligationMaxAge = maxAge
		s := requestSnapshot()
		s.Input.Results[0].Result.AMQ.Gates = []Gate{
			{Session: "s1", OpenCount: 4, OldestAgeSeconds: 3599},
			{Session: "s2", OpenCount: 4, OldestAgeSeconds: 3600},
			{Session: "s3", OpenCount: 4, OldestAgeSeconds: 14*24*3600 - 1},
			{Session: "s4", OpenCount: 4, OldestAgeSeconds: 14 * 24 * 3600},
		}
		m := s.Project(cfg, now, "test")
		rows := []string{}
		for _, r := range m.Inbox.Mail {
			rows = append(rows, r.Session)
		}
		t.Logf("maxAge=%q rows=%v old=%+v maxAgeStr=%q", maxAge, rows, m.Inbox.OldMail, m.Inbox.MaxAge)
	}
}

func TestAtkXSS(t *testing.T) {
	now := requestNow
	for _, url := range []string{"https://github.com/acme/app/pull/1664", "javascript:alert(1)", "https://x.test/\" onmouseover=\"alert(1)"} {
		pr := atkPR(now, "<script>x</script> \"t\"")
		pr.Evidence[0].URL = url
		s := requestSnapshot()
		s.Input.Results = append(s.Input.Results, NamedResult{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: []Item{pr}}})
		m := s.Project(DefaultConfig(), now, "test")
		var hb, tb strings.Builder
		_ = WriteHTML(&hb, m, "")
		_ = WriteText(&tb, m)
		h := hb.String()
		i := strings.Index(h, "Open pull request")
		t.Logf("url=%q row=%q | script-in-html=%v script-in-text=%v", url, h[max(0, i-160):i+30], strings.Contains(h, "<script>x"), strings.Contains(tb.String(), "<script>"))
	}
}
