package board

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestInboxCopyButtonsBecomePlainInstructions(t *testing.T) {
	now := requestNow
	read := &Action{Label: "read exact thread", Command: "read command"}
	m := Model{GeneratedAt: now, Config: DefaultConfig(), labelKey: testLabelKey, Inbox: Inbox{
		Items: []OwnerItem{{
			ID: "question", Kind: "question", Title: "Choose a path", Body: "The body is cut.", BodyCut: true,
			Options: []OwnerOption{{Label: "A"}}, Answer: []Action{{Label: "answer A", Command: "answer command"}}, Read: read,
		}},
		Answered: []AnsweredItem{
			{ID: "shown", Title: "Shown thread", Answer: "A", AnsweredAt: now, Read: read, thread: []OwnerThreadMessage{{From: "lead", Body: "Thread text"}}},
			{ID: "missing", Title: "Missing thread", Answer: "B", AnsweredAt: now, Read: read},
		},
	}}
	m.Requests.Recent = []Request{inboxBetweenRequest("between", now)}
	var out strings.Builder
	if err := WriteHTML(&out, m, ""); err != nil {
		t.Fatal(err)
	}
	section := viewHTML(t, out.String(), `<section class="view view-inbox"`)
	for _, want := range []string{
		"This copy of the board is read-only. Open the live board to answer.",
		"Only you can do this, in a terminal. Ask the coordinator for the exact command.",
		"You can read the thread above.",
		"Use Read the whole question to see the rest.",
	} {
		if !strings.Contains(section, want) {
			t.Errorf("Inbox lacks %q", want)
		}
	}
	if got := strings.Count(section, "Ask the coordinator to read this thread to you."); got != 2 {
		t.Errorf("coordinator thread instructions = %d, want 2", got)
	}
	assertNoCopyCommandSurface(t, section)
}

func TestInboxOverruleKeepsBoardActionAndPlainFallbacks(t *testing.T) {
	record := recordEnvelope(requestMessage("rec", "decision", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-2*time.Hour)))
	if err := json.Unmarshal([]byte(`{"decision":{"options":[{"label":"Three retries"},{"label":"One retry"}],"decided":"Three retries","door":"two-way"}}`), &record.Context); err != nil {
		t.Fatal(err)
	}
	m := requestSnapshot(record).Project(DefaultConfig(), requestNow, "test")
	var live strings.Builder
	if err := writeLiveHTML(&live, m, "write-token", ""); err != nil {
		t.Fatal(err)
	}
	section := viewHTML(t, live.String(), `<section class="view view-inbox"`)
	for _, want := range []string{
		"To change this decision, use an Overrule: choose button.",
		"Overrule: choose One retry",
		"Use the same Overrule: choose button to check the result.",
		"Ask the coordinator to read this thread to you.",
	} {
		if !strings.Contains(section, want) {
			t.Errorf("writable Inbox lacks %q", want)
		}
	}
	assertNoCopyCommandSurface(t, section)
	var readOnly strings.Builder
	if err := WriteHTML(&readOnly, m, ""); err != nil {
		t.Fatal(err)
	}
	section = viewHTML(t, readOnly.String(), `<section class="view view-inbox"`)
	if !strings.Contains(section, "This copy of the board is read-only. Open the live board to answer.") {
		t.Error("read-only overrule lacks the live-board instruction")
	}
	assertNoCopyCommandSurface(t, section)
}

func assertNoCopyCommandSurface(t *testing.T, source string) {
	t.Helper()
	for _, unwanted := range []string{"data-command=", "data-answer-command=", "data-copy-text"} {
		if strings.Contains(source, unwanted) {
			t.Errorf("page retains %s", unwanted)
		}
	}
	if regexp.MustCompile(`<button[^>]*class="[^"]*\bcopy\b`).MatchString(source) {
		t.Error("page retains a command copy button")
	}
}
