package board

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/format"
)

type inboxQuestionBodyProjection struct {
	Body        string `json:"body"`
	BodyCut     bool   `json:"body_cut"`
	ThreadOlder int    `json:"thread_older"`
	Thread      []struct {
		ID   string `json:"id"`
		Body string `json:"body"`
	} `json:"thread"`
}

func inboxQuestionBodyForTest(t *testing.T, item OwnerItem) inboxQuestionBodyProjection {
	t.Helper()
	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	var body inboxQuestionBodyProjection
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	return body
}

// An Inbox question without structured options shows its full body and a
// bounded thread, so the owner can read and answer the actual question.
func TestInboxQuestionShowsFullBodyAndBoundedThread(t *testing.T) {
	ask := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
	ask.Body = "Investigation is done.\n\n1. Approve <script>alert('no')</script>?\n2. Reject it?"
	if err := json.Unmarshal([]byte(`{"decision":{"options":[{"label":"Approve"},{"label":"Reject"}]}}`), &ask.Context); err != nil {
		t.Fatal(err)
	}
	s := requestSnapshot(ask)
	for i := 0; i < 21; i++ {
		id := fmt.Sprintf("note-%02d", i)
		message := requestMessage(id, "status", ask.Thread, "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Duration(50-i)*time.Minute))
		message.Body = "thread " + id
		s.Messages[message.Key] = message
	}
	m := s.Project(DefaultConfig(), requestNow, "test")
	if len(m.Inbox.Items) != 1 {
		t.Fatalf("Inbox items = %d, want 1", len(m.Inbox.Items))
	}
	body := inboxQuestionBodyForTest(t, m.Inbox.Items[0])
	if body.Body != ask.Body {
		t.Fatalf("question body = %q, want %q", body.Body, ask.Body)
	}
	if len(body.Thread) != 20 || body.ThreadOlder != 2 || body.Thread[0].ID != "note-01" || body.Thread[19].ID != "note-20" {
		t.Fatalf("thread bound = %d messages, %d older, first %q, last %q", len(body.Thread), body.ThreadOlder, body.Thread[0].ID, body.Thread[19].ID)
	}

	var page strings.Builder
	if err := writeLiveHTML(&page, m, "write-token", ""); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Investigation is done.\n\n1. Approve &lt;script&gt;alert(&#39;no&#39;)&lt;/script&gt;?\n2. Reject it?",
		"<summary>Thread, 22 messages</summary>", "2 older messages not shown", "thread note-20", "lead in s1",
		`data-own-words`, `<span class="option-head">Answer in your own words</span>`, "data-answer", "data-acknowledge",
		`data-option="Approve"`, `data-option="Reject"`,
	} {
		if !strings.Contains(page.String(), want) {
			t.Errorf("Inbox page lacks %q", want)
		}
	}
	if strings.Contains(page.String(), "Terminal commands") {
		t.Error("the card still offers a Terminal commands section")
	}
	if strings.Contains(page.String(), "<script>alert('no')</script>") {
		t.Fatal("question body was rendered as markup")
	}
}

func TestOwnerTodoShowsFullBody(t *testing.T) {
	todo := requestMessage("owner-todo", format.KindTodo, "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
	todo.Body = "Check the answered card.\nKeep the chosen option visible.\nShow every option.\nKeep the answer note.\nPreserve the other lines.\n<script>alert('no')</script>"
	m := requestSnapshot(todo).Project(DefaultConfig(), requestNow, "test")
	if len(m.Inbox.Items) != 1 || m.Inbox.Items[0].Body != todo.Body {
		t.Fatalf("owner todo body = %+v", m.Inbox.Items)
	}
	var page strings.Builder
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	// Review finding: an owner todo showed only its summary, hiding the work
	// the owner had to do. The card keeps the whole body and escapes it.
	for _, want := range []string{"Check the answered card.", "Preserve the other lines.", "&lt;script&gt;alert(&#39;no&#39;)&lt;/script&gt;", "<summary>Read the whole task</summary>"} {
		if !strings.Contains(page.String(), want) {
			t.Errorf("owner todo page lacks %q", want)
		}
	}
	if strings.Contains(page.String(), "<script>alert('no')</script>") {
		t.Fatal("owner todo body was rendered as markup")
	}
}

func TestOwnerTodoBodyStaysOutOfJSON(t *testing.T) {
	todo := requestMessage("owner-todo-json", format.KindTodo, "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
	todo.Body = "Page-only task text."
	m := requestSnapshot(todo).Project(DefaultConfig(), requestNow, "test")
	if len(m.Inbox.Items) != 1 || m.Inbox.Items[0].Body != todo.Body {
		t.Fatalf("owner todo page body = %+v", m.Inbox.Items)
	}
	raw, err := json.Marshal(m.Inbox.Items[0])
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	// Review finding: adding the page body also changed the released JSON
	// shape. Todo text stays page-only and the machine face keeps its old fields.
	for _, key := range []string{"body", "body_cut"} {
		if _, found := fields[key]; found {
			t.Errorf("owner todo JSON gained %q: %s", key, raw)
		}
	}
}

// Question and review bodies have a hard display bound and never present the
// truncated text as the complete message. A review card shows its whole
// request and thread before Approve, as a question card does.
func TestInboxQuestionCapsLongBodyWithTerminalFallback(t *testing.T) {
	for _, tc := range []struct{ kind, more string }{
		{format.KindQuestion, "Read the whole question"},
		{format.KindReviewRequest, "Read the whole request"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			ask := requestMessage("ask", tc.kind, "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
			ask.Body = strings.Repeat("q", 16<<10) + "cut-tail"
			s := requestSnapshot(ask)
			note := requestMessage("note", "status", ask.Thread, "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Minute))
			note.Body = "The diff is on the branch."
			s.Messages[note.Key] = note
			m := s.Project(DefaultConfig(), requestNow, "test")
			if len(m.Inbox.Items) != 1 || m.Inbox.Items[0].Kind != tc.kind {
				t.Fatalf("projected items = %+v", m.Inbox.Items)
			}
			body := inboxQuestionBodyForTest(t, m.Inbox.Items[0])
			if len(body.Body) != 16<<10 || !body.BodyCut || strings.Contains(body.Body, "cut-tail") {
				t.Fatalf("body cap = %d bytes, cut = %t", len(body.Body), body.BodyCut)
			}
			if len(body.Thread) != 2 || body.Thread[1].Body != note.Body {
				t.Fatalf("thread = %+v, want the request and its note", body.Thread)
			}
			var page strings.Builder
			if err := WriteHTML(&page, m, ""); err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"<details class=\"item-details question-body\"", "<summary>" + tc.more + "</summary>", `Message is longer than the board shows. Use ` + tc.more + ` to see the rest.`, "The diff is on the branch."} {
				if !strings.Contains(page.String(), want) {
					t.Errorf("long %s page lacks %q", tc.kind, want)
				}
			}
			// Review finding: the note that the text is cut sat inside the
			// closed fold, so it did not show next to Approve. It stands
			// under the first lines, before the fold of the whole text.
			if !inOrder(page.String(), `</p><p class="note question-cut">Message is longer than the board shows.`, `<details class="item-details question-body"`) {
				t.Errorf("long %s page puts the cut note inside the fold", tc.kind)
			}
		})
	}
}

// No command or copy button shows on a card. A live card keeps its board
// answer control. A read-only card tells the owner the next step in plain
// words. A tool approval also names its external owner channel.
func TestCardsKeepBoardActionOrPlainGuidanceWithoutCopyButtons(t *testing.T) {
	// A question card comes from a real question message through the
	// projection, so its answer plan and its options are ones the board makes.
	question := func(options bool) Model {
		ask := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
		ask.Body = "The login page fails on Safari. Which scope?"
		if options {
			if err := json.Unmarshal([]byte(`{"decision":{"recommended":"Full rewrite","options":[{"label":"Small fix"},{"label":"Full rewrite"}]}}`), &ask.Context); err != nil {
				t.Fatal(err)
			}
		}
		m := requestSnapshot(ask).Project(DefaultConfig(), requestNow, "test")
		if len(m.Inbox.Items) != 1 || m.Inbox.Items[0].question == nil || m.Inbox.Items[0].Read == nil || (len(m.Inbox.Items[0].Options) > 0) != options {
			t.Fatalf("projected question = %+v", m.Inbox.Items)
		}
		return m
	}
	// A review card comes from a real review request through the projection,
	// with the read and answer commands the board makes for it.
	review := func() Model {
		ask := requestMessage("review", "review_request", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
		m := requestSnapshot(ask).Project(DefaultConfig(), requestNow, "test")
		if len(m.Inbox.Items) != 1 || m.Inbox.Items[0].Kind != "review_request" || m.Inbox.Items[0].Read == nil {
			t.Fatalf("projected review = %+v", m.Inbox.Items)
		}
		return m
	}
	// A tool approval card comes from approval store records, attached after
	// the projection as the board service does.
	gate := func() Model {
		m := requestSnapshot().Project(DefaultConfig(), requestNow, "test")
		attachToolApprovals(&m, fixtureToolApprovalSet())
		if len(m.Inbox.Items) == 0 || m.Inbox.Items[0].toolApprovalID == "" {
			t.Fatalf("attached tool approvals = %+v", m.Inbox.Items)
		}
		return m
	}
	for _, tc := range []struct {
		name        string
		model       Model
		writeToken  string
		guidance    string
		boardAnswer bool
	}{
		{name: "answerable question", model: question(false), writeToken: "token", boardAnswer: true},
		{name: "review with page answers", model: review(), writeToken: "token", boardAnswer: true},
		{name: "question on a read-only page", model: question(false), guidance: "Only you can do this, in a terminal. Ask the coordinator for the exact command."},
		{name: "gate on a read-only page", model: gate(), guidance: "Use the authenticated board action or the tool's real owner channel."},
		{name: "options on a read-only page", model: question(true), guidance: "Only you can do this, in a terminal. Ask the coordinator for the exact command."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := tc.model
			// The page copies the public command: paths become labels.
			item := publicPathModel(m).Inbox.Items[0]
			var page strings.Builder
			var err error
			if tc.writeToken == "" {
				err = WriteHTML(&page, m, "")
			} else {
				err = writeLiveHTML(&page, m, tc.writeToken, "")
			}
			if err != nil {
				t.Fatal(err)
			}
			card := readOptionBoxCard(t, page.String(), inboxAnchor(item.ID))
			if tc.boardAnswer && !strings.Contains(page.String(), `data-answer disabled`) {
				t.Error("the live card has no board answer button")
			}
			if tc.guidance != "" && !strings.Contains(card.visible, tc.guidance) {
				t.Errorf("the card says %q; want %q", card.visible, tc.guidance)
			}
			assertNoCopyCommandSurface(t, page.String())
			if card.commandField || strings.Contains(card.visible, "amq ") {
				t.Errorf("a command shows on the card: field %t, text %q", card.commandField, card.visible)
			}
		})
	}
}

// Public question text keeps local roots and picture paths behind the
// board's existing privacy boundary. A project folder with a long mixed
// name, which the message mask hides in part, still shows as its label.
func TestInboxQuestionBodyKeepsPublicPrivacyPass(t *testing.T) {
	for _, dir := range []string{"/work", "/work/run0123456789abcdefABCDEF0123456789"} {
		t.Run(dir, func(t *testing.T) {
			ask := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow)
			ask.Body = "Inspect " + dir + "/private/report.go\n[image: /work/private/evidence.png]"
			s := requestSnapshot(ask)
			s.Input.Dir = dir
			m := s.Project(DefaultConfig(), requestNow, "test")
			var page strings.Builder
			if err := WriteHTML(&page, m, ""); err != nil {
				t.Fatal(err)
			}
			for _, private := range []string{dir + "/private", "/work/", "evidence.png"} {
				if strings.Contains(page.String(), private) {
					t.Errorf("public Inbox exposes %q", private)
				}
			}
			for _, want := range []string{"Inspect " + projectLabel(m.Project, m.Dir) + "/private/report.go", "[picture attached]"} {
				if !strings.Contains(page.String(), want) {
					t.Errorf("redacted Inbox body lacks %q", want)
				}
			}
		})
	}
}

// reviewCardModel projects one review request to the owner. An empty
// session puts the requester and the owner in the base root.
func reviewCardModel(t *testing.T, session string) (Model, OwnerItem) {
	t.Helper()
	ask := requestMessage("review", format.KindReviewRequest, "p2p/lead__user", "lead", []string{reservedHuman}, session, requestNow.Add(-time.Hour))
	if session == "" {
		ask.Root, ask.Copies[0].Root = "/base", "/base"
	}
	m := requestSnapshot(ask).Project(DefaultConfig(), requestNow, "test")
	if len(m.Inbox.Items) != 1 || m.Inbox.Items[0].Kind != format.KindReviewRequest || m.Inbox.Items[0].Read == nil {
		t.Fatalf("projected review = %+v", m.Inbox.Items)
	}
	return m, m.Inbox.Items[0]
}

// A review request card answers on the page: Approve, Request changes and
// the owner's own words. The page runs the card's own copied answer command
// with --json, and the Inbox JSON and terminal text keep the released words.
func TestReviewCardAnswersOnThePageWithItsCopiedCommand(t *testing.T) {
	m, item := reviewCardModel(t, "s1")
	if item.question == nil || !item.question.IsReview() {
		t.Fatalf("the review card has no page answer plan: %+v", item.question)
	}
	var copied []string
	for _, a := range item.Answer {
		if strings.HasPrefix(a.Label, "complete: ") {
			copied = a.Argv
		}
	}
	if !slices.Contains(copied, format.KindReviewResponse) || !slices.Contains(copied, "--refs") {
		t.Fatalf("copied answer = %q", copied)
	}
	if want := append(slices.Clone(copied), "--json"); !slices.Equal(item.question.ReviewArgv(), want) {
		t.Errorf("page send = %q, want the copied answer plus --json %q", item.question.ReviewArgv(), want)
	}
	var live strings.Builder
	if err := writeLiveHTML(&live, m, "token", ""); err != nil {
		t.Fatal(err)
	}
	page := live.String()
	card := page[strings.LastIndex(page[:strings.Index(page, `id="`+inboxAnchor(item.ID)+`"`)], "<article"):]
	card = card[:strings.Index(card, "</article>")]
	for _, want := range []string{`data-question="`, `data-option="Approve" data-letter="A" disabled`, `data-option="Request changes" data-letter="B" disabled`, `aria-label="What to change"`, "Answer in your own words"} {
		if !strings.Contains(card, want) {
			t.Errorf("the live review card lacks %q", want)
		}
	}
	if strings.Contains(card, "data-acknowledge") {
		t.Error("the live review card offers Acknowledge, which sends a different command")
	}
	var static strings.Builder
	if err := WriteHTML(&static, m, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(static.String(), `data-option="Approve"`) {
		t.Error("a read-only page offers the review answers")
	}
	raw, err := json.Marshal(m.Inbox)
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	writeInbox(&text, m.Inbox, requestNow, true)
	for _, face := range []string{string(raw), text.String()} {
		if !strings.Contains(face, "review_response") {
			t.Errorf("a released face lost the copied answer command:\n%s", face)
		}
		for _, word := range []string{"Approve", "Request changes", "Answer this review"} {
			if strings.Contains(face, word) {
				t.Errorf("a released face shows the page word %q", word)
			}
		}
	}
}

// The page's review answers open with the verdict words the review radar
// reads: Approve reads as go, Request changes as changes requested. Request
// changes needs the owner's words, and a review takes no acknowledgement.
func TestReviewPageAnswersCarryTheVerdictTheRadarReads(t *testing.T) {
	m, item := reviewCardModel(t, "s1")
	verdict := func(q AnswerRequest) (string, string) {
		t.Helper()
		_, body, err := q.Select(m.Inbox)
		if err != nil {
			t.Fatalf("%+v: %v", q, err)
		}
		got, _ := extractAMQReviewVerdict(Message{Kind: format.KindReviewResponse, Body: body}, MessageDerived{}, Message{}, false, MessageDerived{})
		return body, got
	}
	if body, got := verdict(AnswerRequest{Action: "answer", Item: item.ID, Option: reviewApprove}); body != "Go\nApproved." || got != boardcontract.ReviewVerdictGo {
		t.Errorf("Approve sends %q, radar reads %q", body, got)
	}
	if body, got := verdict(AnswerRequest{Action: "answer", Item: item.ID, Option: reviewRequestChanges, Text: "Add a test for the empty list."}); body != "Changes requested\nAdd a test for the empty list." || got != boardcontract.ReviewVerdictChangesRequested {
		t.Errorf("Request changes sends %q, radar reads %q", body, got)
	}
	if body, _ := verdict(AnswerRequest{Action: "answer", Item: item.ID, Text: "Looks fine, merge after CI."}); body != "Looks fine, merge after CI." {
		t.Errorf("own words send %q", body)
	}
	for _, q := range []AnswerRequest{
		{Action: "answer", Item: item.ID, Option: reviewRequestChanges},
		{Action: "answer", Item: item.ID, Option: reviewApprove, Text: "extra"},
		{Action: "answer", Item: item.ID, Disposition: "acknowledge", Text: ownerAcknowledgeText},
		{Action: "answer", Item: item.ID, Option: "Later"},
	} {
		if _, _, err := q.Select(m.Inbox); err == nil {
			t.Errorf("review accepted %+v", q)
		}
	}
}

// A review card never takes the signed answer path: a plain review is a
// two-way answer, and a review with a one-way decision keeps its copied
// answers only, with no page answer at all.
func TestReviewCardNeverTakesTheSignedAnswerPath(t *testing.T) {
	m, item := reviewCardModel(t, "s1")
	if _, oneWay, err := OneWayAnswerDigest(AnswerRequest{Action: "answer", Item: item.ID, Option: reviewApprove}, m.Inbox, ""); err != nil || oneWay {
		t.Fatalf("a plain review answer took the signed path: one-way %t, %v", oneWay, err)
	}
	ask := requestMessage("review", format.KindReviewRequest, "p2p/lead__user", "lead", []string{reservedHuman}, "s1", requestNow.Add(-time.Hour))
	if err := json.Unmarshal([]byte(`{"decision":{"blocking":true,"door":"one-way","options":[{"label":"Ship"},{"label":"Hold"}]}}`), &ask.Context); err != nil {
		t.Fatal(err)
	}
	m = requestSnapshot(ask).Project(DefaultConfig(), requestNow, "test")
	if len(m.Inbox.Items) != 1 || m.Inbox.Items[0].Door != DoorOneWay {
		t.Fatalf("projected one-way review = %+v", m.Inbox.Items)
	}
	if m.Inbox.Items[0].question != nil {
		t.Error("a one-way review got a page answer plan")
	}
	var live strings.Builder
	if err := writeLiveHTML(&live, m, "token", ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(live.String(), `data-question="`) || strings.Contains(live.String(), `data-option="Approve"`) {
		t.Error("the one-way review card offers page answers")
	}
}

// A review from the base root has no answer command. Its card keeps the
// read-only view and says, in one plain sentence, to answer in the terminal.
// The JSON keeps the released reason.
func TestBaseRootReviewCardSaysToAnswerInTheTerminal(t *testing.T) {
	m, item := reviewCardModel(t, "")
	if item.NoAnswer != baseRootRequesterReason || item.question != nil {
		t.Fatalf("base-root review: no answer %q, plan %+v", item.NoAnswer, item.question)
	}
	var live strings.Builder
	if err := writeLiveHTML(&live, m, "token", ""); err != nil {
		t.Fatal(err)
	}
	card := readOptionBoxCard(t, live.String(), inboxAnchor(item.ID))
	if !strings.Contains(card.visible, "Answer this review in the terminal.") || strings.Contains(card.visible, "--session") {
		t.Errorf("base-root review card says %q", card.visible)
	}
	if strings.Contains(live.String(), `data-question="`) || strings.Contains(live.String(), `data-option="Approve"`) {
		t.Error("the base-root review card offers page answers")
	}
	raw, err := json.Marshal(m.Inbox)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), baseRootRequesterReason) || strings.Contains(string(raw), "Answer this review") {
		t.Errorf("the JSON lost the released reason: %s", raw)
	}
}
