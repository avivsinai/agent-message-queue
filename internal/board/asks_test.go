package board

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// askSnapshot is one current bead task plus n todos. The first todo names
// the task's bead inside a branch name, which relates it to the task without
// attaching it; each body is long and carries a sentinel.
func askSnapshot(n int, body string) Snapshot {
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	bead, _ := Bead("demo-abc")
	alias := "beads:/work/.beads:demo-abc"
	fact := Item{Ref: bead, Source: "beads", Title: "Deliver feature", State: StateActive, Structural: true, Owner: Owner{Kind: OwnerAgent, Handle: "worker"}}
	s := Snapshot{
		labelKey: testLabelKey,
		Input:    Input{Dir: "/work", Known: map[string]string{"demo-abc": "in_progress"}, Results: []NamedResult{{Name: "beads", Result: Result{Status: StatusOK, ObservedAt: now}}}},
		Tasks:    map[string]Task{"task-1": {ID: "task-1", Title: "Deliver feature", Authority: alias, Aliases: []string{alias}}},
		Facts:    map[string]AliasFact{alias: {Alias: alias, Fact: fact, ObservedAt: now}},
		Messages: map[string]Message{},
	}
	for i := range n {
		id := fmt.Sprintf("msg-%04d", i)
		subject := fmt.Sprintf("Follow-up %d", i)
		if i == 0 {
			subject = "Check feat/demo-abc-parser before release"
		}
		s.Messages["/work#"+id] = Message{Namespace: "/work", Key: "/work#" + id, Root: "/work", ID: id, Thread: "p2p/alpha__user", From: "alpha", To: []string{"user"}, Subject: subject, Kind: "todo", Body: body, Created: now.Add(-time.Duration(i) * time.Minute).Format(time.RFC3339Nano)}
	}
	return s
}

func renderFaces(t *testing.T, m Model, views ...string) (string, string) {
	t.Helper()
	var text, page strings.Builder
	if len(views) == 0 {
		if err := WriteText(&text, m); err != nil {
			t.Fatal(err)
		}
	} else {
		for _, view := range views {
			if err := WriteViewText(&text, m, view); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := WriteHTML(&page, m, "amq-board --html"); err != nil {
		t.Fatal(err)
	}
	return text.String(), page.String()
}

// A request that names a current task's bead id shows on that card as
// related context and names the task on its own row, without changing tasks
// or counts.
func TestRequestThatNamesABeadShowsOnItsTask(t *testing.T) {
	m := askSnapshot(1, "Please look at it.").Project(DefaultConfig(), time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC), "test")
	var cards []Card
	for _, column := range m.Columns {
		cards = append(cards, column.Cards...)
	}
	if len(cards) != 1 || len(m.Catalogue) != 1 || requestCount(m) != 1 {
		t.Fatalf("cards=%d catalogue=%d requests=%d, want 1 each", len(cards), len(m.Catalogue), requestCount(m))
	}
	if len(m.Asks) != 1 || strings.Contains(m.Asks[0].Key, "/work") {
		t.Fatalf("asks did not project one opaque public key: %+v", m.Asks)
	}
	if related := cards[0].Related; len(related) != 1 || related[0].Ref.ID != m.Asks[0].Key {
		t.Fatalf("card related = %+v, want the one ask", related)
	}
	text, page := renderFaces(t, m, "requests")
	// The web board has no Work card; the text fact sheet is the task face.
	if card := cardText(t, m, cards[0]); !strings.Contains(card, "1 request names this task") || !strings.Contains(card, "amq thread --id p2p/alpha__user") {
		t.Error("text card lacks the request count or its thread command")
	}
	// On the web the request itself is an Inbox row.
	inbox := viewHTML(t, page, `<section class="view view-inbox"`)
	if !strings.Contains(inbox, "Check feat/demo-abc-parser before release") {
		t.Error("the Inbox does not show the request")
	}
	if !strings.Contains(text, "todo · Check feat/demo-abc-parser before release · from alpha") {
		t.Error("the request row or the page does not name its task")
	}
}

// Installed amq-board 0.117.0 on a real machine, 2026-10-29: the default
// text view was 7,930 lines (2.77 MB) and the HTML 15.4 MB (Requests view
// 8.3 MB) because every unresolved ask carried its full body. Agent requests
// still show at most a body's first sentence. Owner todos show their bodies
// on their own cards. Text stays the same size as history grows. HTML adds
// only bounded hidden rows so filters can reach every current agent request.
func TestDefaultViewsStayBoundedWithoutAgentMessageBodies(t *testing.T) {
	const sentinel = "full-body-sentinel"
	body := "Please review the parser. " + strings.Repeat(sentinel+" ", 40)
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	agentRequests := func(n int) Snapshot {
		s := askSnapshot(n, body)
		for key, message := range s.Messages {
			message.To = []string{"worker"}
			s.Messages[key] = message
		}
		return s
	}
	small := agentRequests(40).Project(DefaultConfig(), now, "test")
	large := agentRequests(80).Project(DefaultConfig(), now, "test")
	if requestCount(large) != 80 {
		t.Fatalf("requests = %d, want 80", requestCount(large))
	}
	smallText, smallPage := renderFaces(t, small)
	largeText, largePage := renderFaces(t, large)
	for face, out := range map[string]string{"text": largeText, "html": largePage} {
		if strings.Contains(out, sentinel) {
			t.Errorf("%s view carries a message body", face)
		}
	}
	if !strings.Contains(largeText, "--json") {
		t.Error("text view does not point to --json")
	}
	if grow := len(largeText) - len(smallText); grow > 1024 {
		t.Errorf("text view grew %d bytes for 40 more requests", grow)
	}
	if grow := len(largePage) - len(smallPage); grow > 40*2048 {
		t.Errorf("html view grew %d bytes for 40 bounded overflow rows", grow)
	}
}

func TestOwnerTodoHTMLKeepsOneBodyPerTodo(t *testing.T) {
	const sentinel = "owner-body-sentinel"
	body := "Do the owner task. " + strings.Repeat(sentinel+" ", 40)
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	smallText, smallPage := renderFaces(t, askSnapshot(40, body).Project(DefaultConfig(), now, "test"))
	largeText, largePage := renderFaces(t, askSnapshot(80, body).Project(DefaultConfig(), now, "test"))
	// Review finding: moving the old size fixture to worker todos removed the
	// owner-todo bound. Text stays compact and HTML carries one body per todo.
	for _, text := range []string{smallText, largeText} {
		if strings.Contains(text, sentinel) {
			t.Error("owner todo body reached the compact text face")
		}
	}
	for name, got := range map[string]int{"small": strings.Count(smallPage, body), "large": strings.Count(largePage, body)} {
		want := 40
		if name == "large" {
			want = 80
		}
		if got != want {
			t.Errorf("%s HTML full-body count = %d, want %d", name, got, want)
		}
	}
	// The exact body count rejects a second copy. This bound also keeps the
	// lede and per-card markup fixed as the number of owner todos grows.
	if grow := len(largePage) - len(smallPage); grow > 40*(len(body)+2048) {
		t.Errorf("owner todo HTML grew %d bytes for 40 todos, want one body each", grow)
	}
}
