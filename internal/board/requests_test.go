package board

import (
	"html"
	"path/filepath"
	"slices"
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

func requestMessageAtRoot(message Message, root string) Message {
	message.Namespace = filepath.Dir(root)
	message.Key = message.Namespace + "#" + message.ID
	message.Root = root
	for i := range message.Copies {
		message.Copies[i].Root = root
	}
	return message
}

func requestSnapshot(messages ...Message) Snapshot {
	s := Snapshot{
		labelKey:  testLabelKey,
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

func TestRequestEvidenceDigestKeyedOnlyForPathEvidence(t *testing.T) {
	absolute := requestMessage("absolute", "todo", "work", "lead", []string{"worker"}, "s1", requestNow)
	first := requestSnapshot(absolute).RequestView(requestNow).Recent[0].EvidenceDigest
	otherState := requestSnapshot(absolute)
	otherState.labelKey = []byte("abcdef0123456789abcdef0123456789")
	second := otherState.RequestView(requestNow).Recent[0].EvidenceDigest
	if first == second {
		t.Fatal("path-bearing request evidence ignored the install key")
	}
	relative := requestMessage("relative", "todo", "work", "lead", []string{"worker"}, "s1", requestNow)
	relative.Namespace, relative.Key, relative.Root = "base", "base#relative", "base/s1"
	relative.Copies = []MessageCopy{{Root: "base/s1", Session: "s1", Agents: []string{"lead", "worker"}}}
	legacyFirst := requestSnapshot(relative).RequestView(requestNow).Recent[0].EvidenceDigest
	otherState = requestSnapshot(relative)
	otherState.labelKey = []byte("abcdef0123456789abcdef0123456789")
	legacySecond := otherState.RequestView(requestNow).Recent[0].EvidenceDigest
	if legacyFirst != legacySecond {
		t.Fatal("relative-only request evidence changed with the install key")
	}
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
	if len(m.Asks) != 1 || m.Asks[0].Key != publicMessageKey(q.Key, testLabelKey) || m.Asks[0].Owner != (Participant{Session: "s1", Handle: "worker"}) || !m.Requests.Recent[0].Open {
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
	_, panel, found := strings.Cut(html, `<div class="inbox-decisions">`)
	if !found {
		t.Fatal("missing Inbox decisions panel")
	}
	panel, _, _ = strings.Cut(panel, `<details class="inbox-answered`)
	return []string{section, panel}
}

// Expired requests stay out of the current count, but unresolved owner
// questions remain answerable in the folded older-obligation group.
func TestExpiredOwnerQuestionStaysInOlderObligationsWithoutCurrentCount(t *testing.T) {
	q := requestMessage("expired", "question", "work", "lead", []string{reservedHuman}, "s1", requestNow.Add(-60*24*time.Hour))
	m := requestSnapshot(q).Project(DefaultConfig(), requestNow, "test")
	m.PublishedAt = requestNow
	m.Stale = false
	if m.Inbox.Older == nil || len(m.Inbox.Older.Owner) != 1 || len(m.Inbox.Older.Owner[0].Answer) == 0 {
		t.Fatalf("expired owner question lost its answer: %+v", m.Inbox.Older)
	}
	for _, panel := range renderedOwnerPanels(t, m) {
		if !strings.Contains(panel, q.Subject) {
			t.Errorf("older owner question not visible: %s", panel)
		}
		if strings.Contains(panel, "1 wait") {
			t.Errorf("older owner question became current: %s", panel)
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
	if !r.StaleResolved || len(r.SettleBy) != 1 || r.SettleBy[0].Handle != "bob" || !strings.Contains(r.SettleCommand, "--id review") || !strings.Contains(r.SettleCommand, "--me bob") || strings.Contains(r.SettleCommand, "thread settle") {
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
func TestExpiredResolvedRequestUsesExistingSettlementSelection(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	routed := requestMessageAtRoot(requestMessage("review", "review_request", "p2p/builder__reviewer", "builder", []string{"reviewer"}, "s1", requestNow.Add(-60*24*time.Hour)), root)
	s := requestSnapshot(routed)
	s.Tasks["bead-x"] = Task{ID: "bead-x", Attachments: []string{routed.Key}, Fact: Item{State: StateDone}}
	view := s.RequestView(requestNow)
	r := view.Older[0]
	if r.Open || !r.StaleResolved || len(r.SettleBy) != 1 || r.SettleBy[0].Handle != "reviewer" || r.Settlement == nil || r.Settlement.RequestID != routed.ID {
		t.Fatalf("older resolved request = %+v", r)
	}
	selected := SettledRequests(view, "reviewer", "s1", root, nil)
	if len(selected) != 1 || selected[0].NotYours || selected[0].Settlement == nil {
		t.Fatalf("exact local settlement selection = %+v", selected)
	}
	if got := SettledRequests(view, "reviewer", "", root, nil); len(got) != 1 || !got[0].NotYours || got[0].Settlement == nil {
		t.Fatalf("base seat inherited child authority: %+v", got)
	}
	done := requestMessageAtRoot(requestMessage("done", "status", routed.Thread, "reviewer", []string{"builder"}, "s1", requestNow, routed.ID), root)
	done.Labels = []string{"done"}
	done.Notify = format.NotifyPassive
	after := requestSnapshot(routed, done)
	after.Tasks = s.Tasks
	closed := after.RequestView(requestNow)
	if len(closed.Older) != 1 || closed.Older[0].Open || closed.Older[0].StaleResolved || closed.Older[0].Settlement != nil || closed.Older[0].ObligationState != ObligationClosed {
		t.Fatalf("precise reply did not close only the older request: %+v", closed.Older)
	}
}

// The answered fixture keeps the decision column open through both history
// groups; Mail is the sibling column, not a child of a prematurely closed row.
func TestAnsweredAndMailStayInsideInboxColumns(t *testing.T) {
	now := requestNow
	m := Model{GeneratedAt: now, Inbox: Inbox{
		Answered: []AnsweredItem{{ID: "answered", Title: "Answered"}},
		Decided:  []DecidedRecord{{ID: "decision", Title: "Decision", Since: now}},
		Mail:     []OwnerMail{{Session: "s1", Unread: 1, OldestAgeSeconds: 60}},
	}}
	data := buildPage(m, "")
	data.WriteToken = "live-token"
	var out strings.Builder
	if err := writePage(&out, m, data, boardViews, loadPageTemplate()); err != nil {
		t.Fatal(err)
	}
	if !hasHTMLParentClass(out.String(), "inbox-answered", "inbox-decisions") ||
		!hasHTMLParentClass(out.String(), "inbox-decided", "inbox-decisions") ||
		!hasHTMLParentClass(out.String(), "inbox-mail", "inbox-layout") {
		t.Fatal("answered, decided, or mail escaped its inbox column")
	}
}

// hasHTMLParentClass tracks the template's three container element types;
// void elements and inline markup never change the container stack.
func hasHTMLParentClass(document, childClass, parentClass string) bool {
	start := strings.Index(document, `class="inbox-layout"`)
	if start < 0 {
		return false
	}
	body := document[strings.LastIndex(document[:start], "<"):]
	type element struct {
		name    string
		classes []string
	}
	var stack []element
	for pos := 0; ; {
		start := strings.Index(body[pos:], "<")
		if start < 0 {
			return false
		}
		start += pos
		end := strings.Index(body[start:], ">")
		if end < 0 {
			return false
		}
		end += start
		tag := body[start+1 : end]
		pos = end + 1
		closing := strings.HasPrefix(tag, "/")
		name := strings.Fields(strings.TrimPrefix(tag, "/"))[0]
		if name != "div" && name != "section" && name != "details" {
			continue
		}
		if closing {
			for i := len(stack) - 1; i >= 0; i-- {
				if stack[i].name == name {
					stack = stack[:i]
					break
				}
			}
			continue
		}
		var classes []string
		if at := strings.Index(tag, `class="`); at >= 0 {
			rest := tag[at+len(`class="`):]
			value, _, _ := strings.Cut(rest, `"`)
			classes = strings.Fields(value)
		}
		if slices.Contains(classes, childClass) && len(stack) > 0 && slices.Contains(stack[len(stack)-1].classes, parentClass) {
			return true
		}
		stack = append(stack, element{name: name, classes: classes})
	}
}

func TestRequestResolvedTaskCarriesAnExactSettleCommand(t *testing.T) {
	routed := requestMessage("review", "review_request", "p2p/builder__reviewer", "builder", []string{"reviewer"}, "s1", requestNow.Add(-time.Hour))
	s := requestSnapshot(routed)
	s.Tasks["bead-x"] = Task{ID: "bead-x", Title: "closed bead", Attachments: []string{routed.Key}, Fact: Item{Ref: Ref{Kind: "bead", ID: "x"}, State: StateDone}}
	r := s.RequestView(requestNow).Recent[0]
	if !r.Open || !r.StaleResolved || len(r.SettleBy) != 1 || r.SettleBy[0].Handle != "reviewer" ||
		!strings.Contains(r.SettleCommand, "amq env --session s1 --me reviewer") || !strings.Contains(r.SettleCommand, "amq reply --id review") {
		t.Fatalf("resolved request = %+v", r)
	}
	assertPublicCommand(t, nil, r.SettleCommand, "/base/s1")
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

func TestRequestShowsLatestPartialHandbackBesideBoundTaskAndObligation(t *testing.T) {
	ask := requestMessage("ask-1", "todo", "work", "lead", []string{"worker"}, "s1", requestNow.Add(-2*time.Hour))
	ask.Context = map[string]any{format.TaskRefKey: "bead-1"}

	// Older partial status from worker must not overwrite the newer one.
	older := requestMessage("prog-old", "status", "work", "worker", []string{"lead"}, "s1", requestNow.Add(-45*time.Minute), "ask-1")
	older.Body = "Started slice 1."

	// Latest nonclosing partial status from worker directly referencing ask-1.
	newer := requestMessage("prog-new", "status", "work", "worker", []string{"lead"}, "s1", requestNow.Add(-15*time.Minute), "ask-1")
	newer.Body = "Slice 1 merged, slice 2 awaits review."

	// Same-thread chatter from another seat (even referencing ask-1) must not overwrite worker's progress.
	chatter := requestMessage("chatter", "status", "work", "bystander", []string{"lead"}, "s1", requestNow.Add(-5*time.Minute), "ask-1")
	chatter.Body = "Unrelated bystander chatter."

	// A reply to a different opener in the same thread must not overwrite ask-1's progress.
	otherAsk := requestMessage("ask-2", "todo", "work", "lead", []string{"worker"}, "s1", requestNow.Add(-90*time.Minute))
	otherAsk.Context = map[string]any{format.TaskRefKey: "unbound-bead"}
	otherReply := requestMessage("prog-other", "status", "work", "worker", []string{"lead"}, "s1", requestNow.Add(-2*time.Minute), "ask-2")
	otherReply.Body = "" // empty body exercises local read-action fallback

	s := requestSnapshot(ask, older, newer, chatter, otherAsk, otherReply)
	// Closed bead beside an open request must show both facts.
	s.Tasks["bead-1"] = Task{
		ID: "bead-1", Title: "Ship handback", Authority: "beads:bead-1",
		Fact: Item{State: StateDone, UpdatedAt: requestNow},
	}

	m := s.Project(DefaultConfig(), requestNow, "test")
	var req1, req2 *Request
	for i := range m.Requests.Recent {
		switch m.Requests.Recent[i].Message.ID {
		case "ask-1":
			req1 = &m.Requests.Recent[i]
		case "ask-2":
			req2 = &m.Requests.Recent[i]
		}
	}
	if req1 == nil || req2 == nil {
		t.Fatalf("recent requests = %+v, want ask-1 and ask-2", m.Requests.Recent)
	}
	// Partial status leaves ask-1 open and selects prog-new (not prog-old, chatter, or prog-other).
	if !req1.Open {
		t.Fatal("partial status closed ask-1; want Open=true")
	}
	prog1 := req1.Recipients[0].LatestProgress
	if prog1 == nil || prog1.MessageID != "prog-new" || prog1.Seat != (Participant{Session: "s1", Handle: "worker"}) || prog1.Summary != "Slice 1 merged, slice 2 awaits review." || prog1.Created.IsZero() {
		t.Fatalf("ask-1 latest_progress = %+v", prog1)
	}
	if len(req1.Tasks) != 1 || req1.Tasks[0].TaskID != "bead-1" || req1.Tasks[0].State != StateDone {
		t.Fatalf("ask-1 tasks = %+v, want bound closed bead-1", req1.Tasks)
	}
	// ask-2 references an unbound bead (not in s.Tasks) and has an empty-body partial status -> read action fallback.
	if !req2.Open || len(req2.Tasks) != 0 {
		t.Fatalf("ask-2 open=%v tasks=%+v, want open with no fabricated unbound task", req2.Open, req2.Tasks)
	}
	prog2 := req2.Recipients[0].LatestProgress
	if prog2 == nil || prog2.MessageID != "prog-other" || prog2.Summary != "" || prog2.Read == nil || !strings.Contains(prog2.Read.Command, "amq thread") {
		t.Fatalf("ask-2 latest_progress = %+v, want read action fallback when summary is empty", prog2)
	}

	text, page := renderFaces(t, m, "requests")
	for _, want := range []string{
		"obligation open",
		"Ship handback (bead-1): context.task_ref, recorded done",
		"worker in s1",
		"Slice 1 merged, slice 2 awaits review.",
		html.EscapeString(prog2.Read.Command),
	} {
		if !strings.Contains(page, want) {
			t.Errorf("HTML Requests lacks %q", want)
		}
	}
	for _, want := range []string{
		"obligation open · task bead-1 (recorded done)",
		"latest status · worker in s1 · 15 min ago: Slice 1 merged, slice 2 awaits review.",
		"latest status · worker in s1 · 2 min ago · " + prog2.Read.Command,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text Requests lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(page, "Started slice 1.") || strings.Contains(page, "Unrelated bystander chatter.") || strings.Contains(page, "unbound-bead") {
		t.Errorf("HTML Requests leaked older status, bystander chatter, or unbound bead")
	}

	// Closing status closes the obligation and is not reported as a partial handback.
	doneReply := requestMessage("done-1", "status", "work", "worker", []string{"lead"}, "s1", requestNow.Add(-1*time.Minute), "ask-1")
	doneReply.Labels = []string{"done"}
	doneReply.Body = "All slices finished."
	sClosed := requestSnapshot(ask, doneReply)
	sClosed.Tasks["bead-1"] = s.Tasks["bead-1"]
	mClosed := sClosed.Project(DefaultConfig(), requestNow, "test")
	if mClosed.Requests.Recent[0].Open || mClosed.Requests.Recent[0].Recipients[0].LatestProgress != nil {
		t.Fatalf("closing status = open:%v progress:%+v, want closed and no partial progress", mClosed.Requests.Recent[0].Open, mClosed.Requests.Recent[0].Recipients[0].LatestProgress)
	}

	// Incomplete reads preserve unknown source state.
	sIncomplete := requestSnapshot(ask, newer)
	sIncomplete.Input.Results = []NamedResult{
		{Name: "amq", Result: Result{Status: StatusOK, AMQ: &AMQContext{Project: "proj"}}},
		{Name: "amq-history", Result: Result{Status: StatusOK, Coverage: Coverage{Truncated: 1, Detail: "capped at 100"}}},
		{Name: "beads", Result: Result{Status: StatusUnavailable, ReadFailed: true}},
	}
	sIncomplete.Tasks["bead-1"] = Task{ID: "bead-1", Title: "Ship handback", Authority: "beads:bead-1", Fact: Item{UpdatedAt: requestNow}}
	mIncomplete := sIncomplete.Project(DefaultConfig(), requestNow, "test")
	if mIncomplete.Requests.Coverage.Complete {
		t.Fatal("incomplete amq-history read reported Coverage.Complete=true")
	}
	incText, incPage := renderFaces(t, mIncomplete, "requests")
	if !strings.Contains(incPage, "recorded unknown") || !strings.Contains(incPage, "partly read") || !strings.Contains(incPage, "read failed") {
		t.Errorf("incomplete HTML Requests did not preserve unknown source state")
	}
	if !strings.Contains(incText, "task bead-1 (recorded unknown)") {
		t.Errorf("incomplete text Requests lacks recorded unknown:\n%s", incText)
	}

	// Review finding (agent-message-queue-4x4f): an expired request outside
	// obligation_max_age with only a partial status must never claim closure.
	cfgShort := DefaultConfig()
	cfgShort.ObligationMaxAge = "30m"
	mExpired := s.Project(cfgShort, requestNow, "test")
	var expReq *Request
	for i := range mExpired.Requests.Recent {
		if mExpired.Requests.Recent[i].Message.ID == "ask-1" {
			expReq = &mExpired.Requests.Recent[i]
			break
		}
	}
	if expReq == nil || expReq.Open || expReq.ObligationState != ObligationExpired {
		t.Fatalf("expired partial request = %+v, want Open=false ObligationState=%q", expReq, ObligationExpired)
	}
	expText, expPage := renderFaces(t, mExpired, "requests")
	if strings.Contains(expPage, "obligation closed") || strings.Contains(expText, "obligation closed") {
		t.Fatalf("expired partial request falsely claimed obligation closed:\n%s", expText)
	}
	if !strings.Contains(expPage, "open before the obligation window") || !strings.Contains(expText, "open before the obligation window") {
		t.Fatalf("out of window now reports open before the obligation window:\n%s", expText)
	}

	// Review finding (agent-message-queue-4x4f): an empty-body status whose
	// thread cannot use non-consuming `amq thread` (e.g. leading `-`) must never
	// emit a consuming `amq read` command; report unavailable instead.
	dashAsk := requestMessage("ask-dash", "todo", "-work", "lead", []string{"worker"}, "s1", requestNow.Add(-10*time.Minute))
	dashReply := requestMessage("prog-dash", "status", "-work", "worker", []string{"lead"}, "s1", requestNow.Add(-5*time.Minute), "ask-dash")
	dashReply.Body = ""
	mDash := requestSnapshot(dashAsk, dashReply).Project(DefaultConfig(), requestNow, "test")
	dashProg := mDash.Requests.Recent[0].Recipients[0].LatestProgress
	if dashProg == nil || dashProg.Read != nil {
		t.Fatalf("unsafe-thread empty handback = %+v, want nil Read (never consuming amq read)", dashProg)
	}
	dashText, dashPage := renderFaces(t, mDash, "requests")
	if strings.Contains(dashPage, "amq read") || strings.Contains(dashText, "amq read") {
		t.Fatalf("unsafe-thread handback emitted consuming amq read:\n%s", dashText)
	}
	if !strings.Contains(dashPage, "summary and local read unavailable") || !strings.Contains(dashText, "summary and local read unavailable") {
		t.Fatalf("unsafe-thread empty handback did not report unavailable:\n%s", dashText)
	}
}

func TestRequestDeviationShowsAssigneeSubject(t *testing.T) {
	ask := requestMessage("ask", "todo", "work", "lead", []string{"worker"}, "s1", requestNow.Add(-time.Hour))
	reply := requestMessage("progress", "status", "work", "worker", []string{"lead"}, "s1", requestNow, ask.ID)
	reply.Labels = []string{"deviation"}
	reply.Subject = "Using the checked-in fixture"
	m := requestSnapshot(ask, reply).Project(DefaultConfig(), requestNow, "test")
	r := m.Requests.Recent[0]
	p := r.Recipients[0].LatestProgress
	if !r.Open || p == nil || !p.Deviation || p.Summary != reply.Subject {
		t.Fatalf("open=%v progress=%+v", r.Open, p)
	}
	text, page := renderFaces(t, m, "requests")
	for _, face := range []string{text, page} {
		if !strings.Contains(face, "deviated: "+reply.Subject) {
			t.Fatalf("missing deviation reason: %s", face)
		}
	}
}

func TestRequestShowsReplacementInAnotherThread(t *testing.T) {
	a := requestMessage("original", "todo", "old", "lead", []string{"worker"}, "s1", requestNow.Add(-2*time.Hour))
	b := requestMessage("successor", "todo", "new", "lead", []string{"other"}, "s1", requestNow.Add(-time.Hour))
	settle := requestMessage("marker", "decision", "old", "lead", []string{"worker"}, "s1", requestNow, a.ID)
	settle.Labels = []string{"settled-through"}
	settle.Notify = format.NotifyPassive
	settle.Context = map[string]any{"superseded_by": b.ID, "settlement_reason": "work moved"}
	m := requestSnapshot(a, b, settle).Project(DefaultConfig(), requestNow, "test")
	var original, successor *Request
	for i := range m.Requests.Recent {
		r := &m.Requests.Recent[i]
		switch r.Message.ID {
		case a.ID:
			original = r
		case b.ID:
			successor = r
		}
	}
	if original == nil || original.Open || successor == nil || !successor.Open {
		t.Fatalf("unexpected requests: %+v", m.Requests.Recent)
	}
	ref := original.ReplacedBy
	if ref == nil || ref.ID != b.ID || ref.Subject != b.Subject || ref.Read == nil || !strings.Contains(ref.Read.Command, "--id "+b.Thread) {
		t.Fatalf("original replacement = %+v", ref)
	}
	text, page := renderFaces(t, m, "requests")
	for _, face := range []string{text, page} {
		if !strings.Contains(face, "replaced by "+b.ID) {
			t.Fatalf("missing replacement: %s", face)
		}
	}
}

// agent-message-queue-iaof: an owner move settles the lead's opener via
// settled_for and supersedes it with user's successor todo; the board must
// show that replacement lineage.
func TestRequestShowsOwnerReplacement(t *testing.T) {
	a := requestMessage("original", "todo", "work/item", "lead", []string{"worker"}, "s1", requestNow.Add(-2*time.Hour))
	b := requestMessage("successor", "todo", "work/item", "user", []string{"other"}, "s1", requestNow.Add(-time.Hour))
	settle := requestMessage("marker", "decision", "work/item", "user", []string{"worker"}, "s1", requestNow, a.ID)
	settle.Labels = []string{"settled-through"}
	settle.Notify = format.NotifyPassive
	settle.Context = map[string]any{"settled_for": "lead", "superseded_by": b.ID, "settlement_reason": "owner moved work"}
	m := requestSnapshot(a, b, settle).Project(DefaultConfig(), requestNow, "test")
	var original *Request
	for i := range m.Requests.Recent {
		if m.Requests.Recent[i].Message.ID == a.ID {
			original = &m.Requests.Recent[i]
			break
		}
	}
	if original == nil || original.Open || original.ReplacedBy == nil || original.ReplacedBy.ID != b.ID {
		t.Fatalf("owner-replaced original = %+v, want closed with ReplacedBy=%s", original, b.ID)
	}
}
