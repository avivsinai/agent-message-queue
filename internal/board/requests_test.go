package board

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

var requestNow = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

// recordEnvelope stamps the exact wire envelope a decision record carries:
// kind decision, priority low, passive delivery. The reader checks the
// envelope, so a fixture that skips it is ordinary unread mail.
func recordEnvelope(m Message) Message {
	m.Priority = format.PriorityLow
	m.Notify = format.NotifyPassive
	return m
}

// requestMessage is one message held only in session's root of /base.
func requestMessage(id, kind, thread, from string, to []string, session string, at time.Time, refs ...string) Message {
	root := "/base/" + session
	return Message{Namespace: "/base", Key: "/base#" + id, Root: root, Session: session, Copies: []MessageCopy{{Root: root, Session: session, Agents: append([]string{from}, to...)}}, ID: id, Thread: thread, From: from, To: to, Subject: "subject " + id, Kind: kind, Body: "body " + id, Created: at.Format(time.RFC3339Nano), Refs: refs, EvidenceHash: digestValue(id)}
}

func requestSnapshot(messages ...Message) Snapshot {
	s := Snapshot{
		ProjectID: "project-test",
		Input:     Input{Dir: "/work", Results: []NamedResult{{Name: "amq", Result: Result{Status: StatusOK, AMQ: &AMQContext{Project: "proj"}}}, {Name: "amq-history", Result: Result{Status: StatusOK}}}},
		Tasks:     map[string]Task{},
		Facts:     map[string]AliasFact{},
		Messages:  map[string]Message{},
		Dismissed: map[string]bool{}, ActionCancelled: map[string]bool{},
	}
	for _, m := range messages {
		s.Messages[m.Key] = m
	}
	return s
}

func TestRequestScopeNeedsTheRootThatNamesTheHandle(t *testing.T) {
	ask := requestMessage("ask", "todo", "work", "lead", []string{"worker"}, "", requestNow.Add(-time.Hour))
	ask.Copies = []MessageCopy{{Root: "/base", Session: "", Agents: []string{"lead"}}, {Root: "/base/s1", Session: "s1", Agents: []string{"worker"}}}
	reply := requestMessage("reply", "status", "work", "worker", []string{"lead"}, "s1", requestNow, "ask")
	full := requestSnapshot(ask, reply).RequestView(requestNow)
	ask.Copies = ask.Copies[:1]
	pruned := requestSnapshot(ask, reply).RequestView(requestNow)
	if full.NoDirectReply != 0 || full.Recent[0].Recipients[0].Session != "s1" {
		t.Fatalf("both copies: %+v", full.Recent[0].Recipients)
	}
	if r := pruned.Recent[0].Recipients[0]; r.Scoped || pruned.NoDirectReply != 0 || pruned.UnknownScope != 1 {
		t.Fatalf("recipient copy pruned: %+v, headline %d, want unknown scope", r, pruned.NoDirectReply)
	}
}

// Pre-merge review finding: the digest covered only the request's own
// scopes, so a reply sender's scope change flipped the direct-reply
// observation while a label stayed current.
func TestDigestCoversReplySenderScope(t *testing.T) {
	ask := requestMessage("ask", "todo", "work", "lead", []string{"worker"}, "s1", requestNow.Add(-time.Hour))
	reply := requestMessage("reply", "status", "work", "worker", []string{"lead"}, "s1", requestNow, "ask")
	a := requestSnapshot(ask, reply).RequestView(requestNow).Recent[0]
	reply.Copies = []MessageCopy{{Root: "/base", Session: "", Agents: []string{"worker"}}, {Root: "/base/s1", Session: "s1", Agents: []string{"worker", "lead"}}}
	b := requestSnapshot(ask, reply).RequestView(requestNow).Recent[0]
	if len(a.Recipients[0].DirectReplies) != 1 || len(b.Recipients[0].DirectReplies) != 0 || a.EvidenceDigest == b.EvidenceDigest {
		t.Fatalf("replies %v -> %v, digest changed %v", a.Recipients[0].DirectReplies, b.Recipients[0].DirectReplies, a.EvidenceDigest != b.EvidenceDigest)
	}
}

// The text Requests row carries the same deadline words as the page: a
// future due reads "(in 7 d)", a past due "(overdue 20 min)", and a plain
// todo has no distance. The old text printed only the clock with
// ", overdue", so this row shape is new.
func TestRequestTextRowCarriesTheDeadlineDistance(t *testing.T) {
	future := requestMessage("ask-future", "todo", "work", "lead", []string{"worker"}, "s1", requestNow.Add(-time.Hour))
	future.ReplyBy = requestNow.Add(7 * 24 * time.Hour).Format(time.RFC3339)
	past := requestMessage("ask-past", "todo", "work", "lead", []string{"reviewer"}, "s1", requestNow.Add(-time.Hour))
	pastDue := requestNow.Add(-20 * time.Minute)
	past.ReplyBy = pastDue.Format(time.RFC3339)
	plain := requestMessage("ask-plain", "todo", "work", "lead", []string{"worker"}, "s1", requestNow.Add(-2*time.Hour))
	// A scoped base-root recipient used to print "user in " on the request row.
	base := requestMessage("base-question", "question", "work", "lead", []string{reservedHuman}, "", requestNow.Add(-time.Hour))
	base.ReplyBy = future.ReplyBy
	m := requestSnapshot(future, past, plain, base).Project(DefaultConfig(), requestNow, "test")
	text, page := renderFaces(t, m, "requests")
	due, _ := time.Parse(time.RFC3339, future.ReplyBy)
	for _, want := range []string{
		"question · subject base-question · from lead in base root → user in base root · 1 h ago · reply by " + clockWords(due),
		"todo · subject ask-future · from lead in s1 → worker in s1 · 1 h ago · reply by " + clockWords(due) + " (in 7 d)",
		"todo · subject ask-past · from lead in s1 → reviewer in s1 · 1 h ago · reply by " + clockWords(pastDue) + " (overdue 20 min)",
		"todo · subject ask-plain · from lead in s1 → worker in s1 · 2 h ago\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text Requests lacks the ruled row %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, ", overdue") {
		t.Error("the text row kept the old overdue wording")
	}
	// The page repeats the words with warning ink on the past row, and the
	// clock carries its zone word from the one server-side formatter.
	for _, want := range []string{clockWords(due), "(in 7 d)", clockWords(pastDue), "(overdue 20 min)"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page Requests lacks %q", want)
		}
	}
	if strings.Contains(page, ">15:04<") || strings.Contains(page, "(overdue 20m)") {
		t.Error("the page kept the bare clock or the m-unit distance")
	}
}

// The owner asked what to do with "220 recent requests with no direct reply
// observed" at the top of the board (2026-11-09): nearly all were requests
// between agents. The headline counts only requests to the owner; the
// agents' count stays in the Requests section.
func TestRequestHeadlineCountsOnlyRequestsToTheOwner(t *testing.T) {
	toOwner := requestMessage("ask-owner", "question", "", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
	toOwner.Labels = []string{"ruling"}
	toOwner.ReplyBy = "2026-11-09T10:00:00Z"
	toAgent := requestMessage("ask-agent", "review_request", "", "lead", []string{"worker"}, "s1", requestNow.Add(-time.Hour))
	m := requestSnapshot(toOwner, toAgent).Project(DefaultConfig(), requestNow, "test")
	text, page := renderFaces(t, m, "requests", "inbox")
	if !strings.Contains(page, "1 item waits on you in the Inbox") {
		t.Error("the HTML attention line lacks the counted open ruling")
	}
	due, _ := time.Parse(time.RFC3339, toOwner.ReplyBy)
	if !strings.Contains(text, "subject ask-owner · from lead in s1 · 1 h · default at "+clockWords(due)) {
		t.Errorf("Inbox ruling lacks the default time: %s", text)
	}
	agents := "1 recent request to agents has no direct reply observed. Agents often answer with a new message instead of a reply, so this is their bookkeeping, not work for you."
	if !strings.Contains(page, `<p class="request-note">`+agents+`</p>`) || !strings.Contains(text, "== Requests (outside task counts) ==\n  1 item waits on you in the Inbox\n    "+agents+"\n") {
		t.Errorf("the Requests section does not keep the agents' count apart from the owner's")
	}

}

// PR #1548 review: answering a shared question left the human listed while
// the worker still owed. Each rendered owner panel must follow the reducer.
func TestAnsweredOwnerLeavesOnlyWorkersObligation(t *testing.T) {
	q := requestMessage("shared", "question", "work", "lead", []string{reservedHuman, "worker"}, "s1", requestNow.Add(-time.Hour))
	q.ReplyBy = requestNow.Format(time.RFC3339)
	answer := requestMessage("answer", "answer", "work", reservedHuman, []string{"lead"}, "s1", requestNow, q.ID)
	m := requestSnapshot(q, answer).Project(DefaultConfig(), requestNow, "test")
	if len(m.Asks) != 1 || m.Asks[0].Key != q.Key || m.Asks[0].Owner != (Participant{Session: "s1", Handle: "worker"}) || !m.Requests.Recent[0].Open {
		t.Fatalf("asks = %+v, request open = %v", m.Asks, m.Requests.Recent[0].Open)
	}
	for _, panel := range renderedOwnerPanels(t, m) {
		if strings.Contains(panel, q.Subject) {
			t.Errorf("answered owner still has a row for %q: %s", q.Subject, panel)
		}
	}
}

// PR #1548 review: a progress reply removed an open question from Needs you.
func TestOwnerProgressKeepsQuestionInNeedsYou(t *testing.T) {
	q := requestMessage("pending", "question", "work", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
	progress := requestMessage("progress", "status", "work", reservedHuman, []string{"lead"}, "s1", requestNow, q.ID)
	m := requestSnapshot(q, progress).Project(DefaultConfig(), requestNow, "test")
	// The attention line links to the Inbox; the Inbox holds the question
	// row (old format: "question · subject pending · from lead in s1 · no
	// default") and the count both faces read is the Inbox's item count.
	text, html := renderFaces(t, m)
	if !strings.Contains(text, "== Inbox ==") || !strings.Contains(text, "from lead in s1 · 1 h · subject pending") {
		t.Errorf("open owner question missing from the Inbox rows:\n%s", text)
	}
	if !strings.Contains(html, `1 item waits on you in the Inbox`) {
		t.Errorf("attention line missing:\n%s", cutNeedsYou(html))
	}
}

func cutNeedsYou(html string) string {
	_, panel, found := strings.Cut(html, `id="needs-you"`)
	if !found {
		return ""
	}
	panel, _, _ = strings.Cut(panel, "</section>")
	return panel
}

func renderedOwnerPanels(t *testing.T, m Model) []string {
	t.Helper()
	text, html := renderFaces(t, m)
	_, section, found := strings.Cut(text, "== Inbox ==")
	if !found {
		t.Fatal("missing Inbox text section")
	}
	section, _, _ = strings.Cut(section, "\n== ")
	_, panel, found := strings.Cut(html, `id="needs-you"`)
	if !found {
		t.Fatal("missing Needs you HTML panel")
	}
	panel, _, _ = strings.Cut(panel, "</section>")
	return []string{section, panel}
}

// The first real project run of 0.154.0 showed 13 owner requests from two to
// four months ago that the ordinary workflow could no longer close.
func TestExpiredOwnerQuestionLeavesNeedsYouAndHeadline(t *testing.T) {
	q := requestMessage("expired", "question", "work", "lead", []string{reservedHuman}, "s1", requestNow.Add(-60*24*time.Hour))
	m := requestSnapshot(q).Project(DefaultConfig(), requestNow, "test")
	m.PublishedAt = requestNow
	m.Stale = false
	for _, panel := range renderedOwnerPanels(t, m) {
		if strings.Contains(panel, q.Subject) {
			t.Errorf("expired owner question visible: %s", panel)
		}
	}
	var text strings.Builder
	if err := WriteText(&text, m); err != nil {
		t.Fatal(err)
	}
	headline, _, _ := strings.Cut(text.String(), "\n")
	if !strings.Contains(headline, "needs you 0") {
		t.Errorf("headline: %s", headline)
	}
}

// 9x8o round 1: handoff --bead carried only context.task_ref; without a
// manual owner attachment the closed work never reached its projected row.
func TestRequestResolvedTaskRefDoesNotLoseOwners(t *testing.T) {
	review := requestMessage("review", "review_request", "work", "alice", []string{"bob", "carol"}, "s1", requestNow.Add(-time.Hour))
	review.Context = map[string]any{"task_ref": "demo-x1"}
	s := requestSnapshot(review)
	s.Tasks["demo-x1"] = Task{ID: "demo-x1", Fact: Item{State: StateDone}}
	r := s.RequestView(requestNow).Recent[0]
	if !r.StaleResolved || len(r.SettleBy) != 2 || r.SettleCommand != "" {
		t.Fatalf("literal task_ref or multi-owner scope lost: %+v", r)
	}
	review.To = []string{"bob"}
	r = requestSnapshot(review).RequestView(requestNow).Recent[0]
	if r.StaleResolved || len(r.SettleBy) != 0 || r.SettleCommand != "" {
		t.Fatalf("request without known done work offered settlement: %+v", r)
	}
	s = requestSnapshot(review)
	s.Tasks["demo-x1"] = Task{ID: "demo-x1", Fact: Item{State: StateDone}}
	r = s.RequestView(requestNow).Recent[0]
	if !r.StaleResolved || len(r.SettleBy) != 1 || r.SettleBy[0].Handle != "bob" || !strings.Contains(r.SettleCommand, "--id 'review'") || !strings.Contains(r.SettleCommand, "--me 'bob'") || strings.Contains(r.SettleCommand, "thread settle") {
		t.Fatalf("self-claimed bead's precise settle command = %+v", r)
	}

	// A merged PR is sufficient even if the bead is still open. Direct
	// context.task_ref bindings must share the attachment alias evidence.
	s.Tasks["demo-x1"] = Task{ID: "demo-x1", Aliases: []string{"github:repo/pull/99"}, Fact: Item{State: StateActive}}
	s.Facts["github:repo/pull/99"] = AliasFact{Fact: Item{State: StateDone}}
	r = s.RequestView(requestNow).Recent[0]
	if !r.StaleResolved || r.SettleCommand == "" {
		t.Fatalf("merged PR behind direct bead ref not resolved: %+v", r)
	}
}

// The reduced obligation, not "no reply observed", selects the exact command.
// Field: obligations for a closed bead or merged PR were triaged by hand.
// The reduced obligation and evidence, not prose, produce a one-request command.
func TestRequestResolvedTaskCarriesAnExactSettleCommand(t *testing.T) {
	routed := requestMessage("review", "review_request", "p2p/builder__reviewer", "builder", []string{"reviewer"}, "s1", requestNow.Add(-time.Hour))
	s := requestSnapshot(routed)
	s.Tasks["bead-x"] = Task{ID: "bead-x", Title: "closed bead", Attachments: []string{routed.Key}, Fact: Item{Ref: Ref{Kind: "bead", ID: "x"}, State: StateDone}}
	r := s.RequestView(requestNow).Recent[0]
	want := "amq reply --id 'review' --root '/base/s1' --me 'reviewer' --kind status --labels done --notify passive --ignore-session-pin --body 'This request needs nothing more; this done marker closes only its own request.'"
	if !r.Open || !r.StaleResolved || len(r.SettleBy) != 1 || r.SettleBy[0].Handle != "reviewer" || r.SettleCommand != want {
		t.Fatalf("resolved request = %+v", r)
	}
	s.Tasks["bead-x"] = Task{ID: "bead-x", Attachments: []string{routed.Key}, Authority: "beads:x", Aliases: []string{"github:repo/pull/12"}, Fact: Item{Ref: Ref{Kind: "bead", ID: "x"}, State: StateActive}}
	s.Facts["github:repo/pull/12"] = AliasFact{Fact: Item{Ref: Ref{Kind: "github", ID: "12"}, State: StateDone}}
	r = s.RequestView(requestNow).Recent[0]
	if !r.StaleResolved || r.SettleCommand == "" {
		t.Fatalf("same-work PR's merged state did not resolve the row: %+v", r)
	}
	s.Facts["github:repo/pull/12"] = AliasFact{Fact: Item{State: StateActive}}
	r = s.RequestView(requestNow).Recent[0]
	if r.StaleResolved || r.SettleCommand != "" {
		t.Fatalf("unresolved task was presented for settlement: %+v", r)
	}
}
