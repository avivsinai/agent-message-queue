package board

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestInboxShowsQuestionSettledInChat(t *testing.T) {
	question := requestMessage("ask-chat", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "owner", requestNow.Add(-3*time.Hour))
	chat := requestMessage("owner-chat", "status", "terminal-chat", reservedHuman, []string{"lead"}, "owner", requestNow.Add(-2*time.Hour))
	chat.Copies = []MessageCopy{{Root: t.TempDir(), Session: "owner", Agents: []string{reservedHuman, "lead"}}}
	writeOwnerChatFile(t, chat.Copies[0].Root, format.Header{ID: chat.ID, To: chat.To, Thread: chat.Thread, Kind: chat.Kind, Created: chat.Created})
	settlement := recordEnvelope(requestMessage("settle-chat", "decision", question.Thread, reservedHuman, []string{reservedHuman}, "owner", requestNow.Add(-time.Hour), question.ID))
	settlement.Labels = []string{"settled-through"}
	settlement.Context = map[string]any{"settled_for": "lead", "settlement_reason": "answered in the terminal", "settled_in_chat": chat.ID}
	m := requestSnapshot(question, chat, settlement).Project(DefaultConfig(), requestNow, "test")
	if len(m.Inbox.Items) != 0 {
		t.Fatalf("settled question still waits: %+v", m.Inbox.Items)
	}
	if len(m.Inbox.Answered) != 1 {
		t.Fatalf("settled chat rows = %+v", m.Inbox.Answered)
	}
	got := m.Inbox.Answered[0]
	if got.Answer != "settled in chat" || got.Read == nil || !strings.Contains(got.Read.Command, "terminal-chat") {
		t.Fatalf("settled chat = %+v", got)
	}
	text, page := renderFaces(t, m, "inbox")
	for face, out := range map[string]string{"text": text, "html": page} {
		if out = strings.ToLower(out); !strings.Contains(out, "settled in chat") || strings.Contains(out, "not read yet") {
			t.Errorf("%s settled chat rendering:\n%s", face, out)
		}
	}
}

func TestAnsweredRowsShowQuestionAndAnswer(t *testing.T) {
	for _, tc := range []struct {
		name     string
		decision bool
	}{
		{name: "decision options and note", decision: true},
		{name: "plain answer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			question := requestMessage("ask-detail", format.KindQuestion, "p2p/lead__user", "lead", []string{reservedHuman}, "owner", requestNow.Add(-3*time.Hour))
			question.Body = "Choose the safe scope.\nKeep the parser unchanged.\nAdd a regression test.\nReport the result.\nDo not change the API.\n<script>alert('no')</script>"
			answer := requestMessage("answer-detail", format.KindAnswer, question.Thread, reservedHuman, []string{"lead"}, "owner", requestNow.Add(-2*time.Hour), question.ID)
			answer.Body = "Small fix\nThis keeps the API stable."
			if tc.decision {
				if err := json.Unmarshal([]byte(`{"decision":{"options":[{"label":"Small fix"},{"label":"Full rewrite"}]}}`), &question.Context); err != nil {
					t.Fatal(err)
				}
			} else {
				answer.Body = "Use the small fix\nThis keeps the API stable."
			}
			m := requestSnapshot(question, answer).Project(DefaultConfig(), requestNow, "test")
			var page strings.Builder
			if err := WriteHTML(&page, m, ""); err != nil {
				t.Fatal(err)
			}
			row := regexp.MustCompile(`(?s)<article class="answered-row".*?</article>`).FindString(page.String())
			direct := answeredDirectContent(row)
			for _, want := range []string{"Choose the safe scope.", "<summary>Read the whole question</summary>", "This keeps the API stable.", "&lt;script&gt;alert(&#39;no&#39;)&lt;/script&gt;"} {
				if !strings.Contains(direct, want) {
					t.Errorf("answered card text lacks %q:\n%s", want, direct)
				}
			}
			if strings.Contains(row, "<script>alert('no')</script>") {
				t.Error("answered question body was rendered as markup")
			}
			if tc.decision {
				// Review finding: an answered decision showed only the chosen words,
				// so the owner could not check the question or the other options.
				for _, want := range []string{`<div class="option selected"><span class="option-head">Small fix</span> <span class="recommended">Chosen</span></div>`, `<div class="option"><span class="option-head">Full rewrite</span></div>`} {
					if !strings.Contains(direct, want) {
						t.Errorf("answered decision lacks %q:\n%s", want, direct)
					}
				}
			} else if strings.Contains(row, "Full rewrite") || !strings.Contains(row, "You answered <b>Use the small fix</b>") {
				// Review finding: a plain answered question lost its text and answer.
				t.Errorf("plain answered row = %s", row)
			}
		})
	}
}

func answeredDirectContent(row string) string {
	direct, _, _ := strings.Cut(row, `<div class="question-thread-content"`)
	return direct
}

func TestAnsweredDecisionMarksTypedChoice(t *testing.T) {
	for _, tc := range []struct {
		name, answer, chosen, other string
	}{
		{name: "option number", answer: "2", chosen: "Full rewrite", other: "Small fix"},
		{name: "folded label", answer: "small fix", chosen: "Small fix", other: "Full rewrite"},
		{name: "mention before label", answer: "@lead Small fix", chosen: "Small fix", other: "Full rewrite"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			question := requestMessage("ask-typed", format.KindQuestion, "p2p/lead__user", "lead", []string{reservedHuman}, "owner", requestNow.Add(-3*time.Hour))
			if err := json.Unmarshal([]byte(`{"decision":{"options":[{"label":"Small fix"},{"label":"Full rewrite"}]}}`), &question.Context); err != nil {
				t.Fatal(err)
			}
			answer := requestMessage("answer-typed", format.KindAnswer, question.Thread, reservedHuman, []string{"lead"}, "owner", requestNow.Add(-2*time.Hour), question.ID)
			answer.Body = tc.answer
			m := requestSnapshot(question, answer).Project(DefaultConfig(), requestNow, "test")
			var page strings.Builder
			if err := WriteHTML(&page, m, ""); err != nil {
				t.Fatal(err)
			}
			direct := answeredDirectContent(regexp.MustCompile(`(?s)<article class="answered-row".*?</article>`).FindString(page.String()))
			// Review finding: exact string equality missed the option numbers,
			// folded labels, and chat mentions accepted by the shared answer rule.
			if !strings.Contains(direct, `<div class="option selected"><span class="option-head">`+tc.chosen+`</span> <span class="recommended">Chosen</span></div>`) ||
				!strings.Contains(direct, `<div class="option"><span class="option-head">`+tc.other+`</span></div>`) {
				t.Errorf("typed answer %q marked the wrong option:\n%s", tc.answer, direct)
			}
		})
	}
}

func TestAnsweredPermissionQuestionShowsRealChoice(t *testing.T) {
	question := requestMessage("ask-permission", format.KindQuestion, "p2p/lead__user", "lead", []string{reservedHuman}, "owner", requestNow.Add(-3*time.Hour))
	question.Labels = []string{permlearn.QuestionLabel}
	if err := json.Unmarshal([]byte(`{"decision":{"options":[{"label":"Allow once"},{"label":"Keep blocked"}]}}`), &question.Context); err != nil {
		t.Fatal(err)
	}
	answer := requestMessage("answer-permission", format.KindAnswer, question.Thread, reservedHuman, []string{"lead"}, "owner", requestNow.Add(-2*time.Hour), question.ID)
	answer.Body = "Allow once"
	m := requestSnapshot(question, answer).Project(DefaultConfig(), requestNow, "test")
	var page strings.Builder
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	direct := answeredDirectContent(regexp.MustCompile(`(?s)<article class="answered-row".*?</article>`).FindString(page.String()))
	// Review finding: the open-card permission filter removed the phone's real
	// choice from answered history. History keeps every original option.
	for _, want := range []string{`<div class="option selected"><span class="option-head">Allow once</span> <span class="recommended">Chosen</span></div>`, `<div class="option"><span class="option-head">Keep blocked</span></div>`} {
		if !strings.Contains(direct, want) {
			t.Errorf("answered permission question lacks %q:\n%s", want, direct)
		}
	}
}

func TestAnsweredRowWithoutThreadShowsDirectText(t *testing.T) {
	question := requestMessage("ask-no-thread", format.KindQuestion, "p2p/lead__user", "lead", []string{reservedHuman}, "owner", requestNow.Add(-3*time.Hour))
	question.Body = "Question text without a retained thread."
	answer := requestMessage("answer-no-thread", format.KindAnswer, question.Thread, reservedHuman, []string{"lead"}, "owner", requestNow.Add(-2*time.Hour), question.ID)
	answer.Body = "Small fix\nNote without a retained thread."
	items := answeredItems(map[string]Message{question.Key: question, answer.Key: answer}, nil, requestNow, projectIdentityCache{}, testLabelKey, nil)
	if len(items) != 1 || items[0].bodyKey != publicMessageKey(question.Key, testLabelKey) {
		t.Fatalf("answered items or public body key = %+v", items)
	}
	m := Model{GeneratedAt: requestNow, Config: DefaultConfig(), labelKey: testLabelKey, Inbox: Inbox{Answered: items}}
	var page strings.Builder
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	row := regexp.MustCompile(`(?s)<article class="answered-row".*?</article>`).FindString(page.String())
	// Review finding: testing only the repeated thread let the direct body and
	// answer note disappear. A row with no thread must stand on its own text.
	for _, want := range []string{`<p class="question-text">Question text without a retained thread.</p>`, `<p class="question-text"><strong>Note:</strong> Note without a retained thread.</p>`} {
		if !strings.Contains(row, want) {
			t.Errorf("answered row without thread lacks %q:\n%s", want, row)
		}
	}
}

func TestAnsweredRowDoesNotRepeatItsThread(t *testing.T) {
	question := requestMessage("ask-once", format.KindQuestion, "p2p/lead__user", "lead", []string{reservedHuman}, "owner", requestNow.Add(-3*time.Hour))
	question.Body = "Show this question once."
	answer := requestMessage("answer-once", format.KindAnswer, question.Thread, reservedHuman, []string{"lead"}, "owner", requestNow.Add(-2*time.Hour), question.ID)
	m := requestSnapshot(question, answer).Project(DefaultConfig(), requestNow, "test")
	var page strings.Builder
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	row := regexp.MustCompile(`(?s)<article class="answered-row".*?</article>`).FindString(page.String())
	// Review finding: the direct question and the retained thread drew the same
	// opener twice. The direct card keeps it and the thread keeps later messages.
	if got := strings.Count(row, question.Body); got != 1 {
		t.Errorf("question occurrences = %d, want 1:\n%s", got, row)
	}
	// Review finding: the answer's line and note stood in the row and again in
	// the thread below it.
	if got := strings.Count(row, answer.Body); got != 1 {
		t.Errorf("answer occurrences = %d, want 1:\n%s", got, row)
	}
}

func TestAnsweredNoteRules(t *testing.T) {
	decision := recordEnvelope(requestMessage("decision-note", format.KindDecision, "p2p/lead__user", reservedHuman, []string{"lead"}, "owner", requestNow))
	if err := json.Unmarshal([]byte(`{"decision":{"door":"two-way","decided":"Small fix","options":[{"label":"Small fix"},{"label":"Full rewrite"}]}}`), &decision.Context); err != nil {
		t.Fatal(err)
	}
	decision.Body = "Small fix\nThe record already shows this note."
	for _, tc := range []struct {
		name, body, want string
		decision         bool
	}{
		{name: "leading blank lines", body: "\n\nSmall fix\nOnly the note", want: "Only the note"},
		{name: "long one line answer", body: strings.Repeat("x", ownerQuestionBodyLimit+100)},
		{name: "decision record guard", body: decision.Body, decision: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := decision
			if !tc.decision {
				answer = requestMessage("plain-note", format.KindAnswer, "p2p/lead__user", reservedHuman, []string{"lead"}, "owner", requestNow)
				answer.Body = tc.body
			}
			// Review finding: raw-newline splitting repeated the answer after
			// leading blanks. One-line answers and decision records add no note.
			if got := answeredNote(answer); got != tc.want {
				t.Errorf("answeredNote() = %q, want %q", got, tc.want)
			}
		})
	}
}

func publishedAnsweredPage(t *testing.T, withFolder bool) (string, Model, string) {
	t.Helper()
	store, project := acquisitionTestStore(t)
	body := "Published question text."
	note := "Published answer note."
	if withFolder {
		body = "Inspect " + store.BaseRoot + "/private/question.go"
		note = "See " + store.BaseRoot + "/private/note.go"
	}
	acquisition := Acquisition{ProjectID: project, Input: Input{Dir: store.BaseRoot}}
	for i, entry := range []thread.Entry{
		{ID: "published-ask", Thread: "p2p/lead__user", From: "lead", To: []string{reservedHuman}, Kind: format.KindQuestion, Subject: "Published question", Body: body},
		{ID: "published-answer", Thread: "p2p/lead__user", From: reservedHuman, To: []string{"lead"}, Kind: format.KindAnswer, Body: "Small fix\n" + note, Refs: []string{"published-ask"}},
	} {
		entry.Created = requestNow.Add(time.Duration(i-3) * time.Hour).Format(time.RFC3339Nano)
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		message := MessageFromEntry(store.BaseRoot, store.BaseRoot, "owner", entry, evidenceDigest(raw))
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
	if len(model.Inbox.Answered) != 1 || model.Inbox.Answered[0].body != "" || model.Inbox.Answered[0].answerNote != "" {
		t.Fatalf("published row started with unverified text: %+v", model.Inbox.Answered)
	}
	if err := state.FillModel(t.Context(), &model, true); err != nil {
		t.Fatal(err)
	}
	var page strings.Builder
	if err := WriteHTML(&page, model, ""); err != nil {
		t.Fatal(err)
	}
	row := regexp.MustCompile(`(?s)<article class="answered-row".*?</article>`).FindString(page.String())
	return answeredDirectContent(row), model, store.BaseRoot
}

func TestAnsweredRowReadsPublishedStore(t *testing.T) {
	direct, _, _ := publishedAnsweredPage(t, false)
	// Review finding: the served snapshot has no bodies. Both evidence refills
	// are required, and the repeated thread cannot satisfy these assertions.
	for _, want := range []string{`<p class="question-text">Published question text.</p>`, `<p class="question-text"><strong>Note:</strong> Published answer note.</p>`} {
		if !strings.Contains(direct, want) {
			t.Errorf("published answered card lacks %q:\n%s", want, direct)
		}
	}
}

func TestAnsweredRowLabelsPublishedFolders(t *testing.T) {
	direct, model, root := publishedAnsweredPage(t, true)
	// Review finding: skipping the direct-body privacy pass exposed the local
	// project folder even though the retained thread used its public label.
	label := projectLabel(model.Project, root)
	if strings.Contains(direct, root) || strings.Contains(direct, teamMaskText(root)) {
		t.Errorf("published answered card exposes its local folder:\n%s", direct)
	}
	for _, want := range []string{`<p class="question-text">Inspect ` + label + `/private/question.go</p>`, `<strong>Note:</strong> See ` + label + `/private/note.go</p>`} {
		if !strings.Contains(direct, want) {
			t.Errorf("published answered card lacks %q:\n%s", want, direct)
		}
	}
}

func TestInboxKeepsOwnerAnswersAndTheirReadReceipt(t *testing.T) {
	question := requestMessage("ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "owner", requestNow.Add(-3*time.Hour))
	answer := requestMessage("answer", "answer", "p2p/lead__user", reservedHuman, []string{"lead"}, "owner", requestNow.Add(-2*time.Hour), "ask")
	answer.Body = "Take the second option"
	oldQuestion := requestMessage("old-ask", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "owner", requestNow.Add(-30*time.Hour))
	oldAnswer := requestMessage("old-answer", "answer", "p2p/lead__user", reservedHuman, []string{"lead"}, "owner", requestNow.Add(-13*time.Hour), "old-ask")
	state := requestSnapshot(question, answer, oldQuestion, oldAnswer)
	state.AnswerReceipts = map[string]AnswerReceipt{
		"/base#answer": {Asker: "lead", ReadAt: requestNow.Add(-time.Hour)},
	}
	m := state.Project(DefaultConfig(), requestNow, "test")
	if len(m.Inbox.Items) != 0 {
		t.Fatalf("answered questions still wait: %+v", m.Inbox.Items)
	}
	if len(m.Inbox.Answered) != 1 {
		t.Fatalf("answered rows = %+v, want only the last 12 hours", m.Inbox.Answered)
	}
	got := m.Inbox.Answered[0]
	if got.ID != publicMessageKey("/base#answer", testLabelKey) || got.Answer != "Take the second option" || got.ReadBy != "lead" || !got.ReadAt.Equal(requestNow.Add(-time.Hour)) {
		t.Fatalf("answered = %+v", got)
	}
	var page strings.Builder
	if err := WriteHTML(&page, m, ""); err != nil {
		t.Fatal(err)
	}
	html := withoutEmbeddedAssets(page.String())
	rows := regexp.MustCompile(`(?s)<article class="answered-row".*?</article>`).FindAllString(html, -1)
	if len(rows) != 1 {
		t.Fatalf("answered rows on the page = %d, want 1", len(rows))
	}
	// The row says the answer and its read receipt, and opens on the question
	// and the earlier thread as text, with no terminal command to run.
	for _, want := range []string{"subject ask", "You answered <b>Take the second option</b>", `Read by lead <time datetime="2026-11-01T11:00:00Z">1 h ago</time>`,
		`<details class="item-details row-open"`, `<p class="question-text">body ask</p>`, `<p class="question-text">body old-answer</p>`} {
		if !strings.Contains(rows[0], want) {
			t.Errorf("the answered row lacks %q:\n%s", want, rows[0])
		}
	}
	if visible := regexp.MustCompile(`(?s)<[^>]*>`).ReplaceAllString(rows[0], " "); strings.Contains(visible, "amq ") {
		t.Errorf("the answered row shows a command: %s", visible)
	}
	// Nothing waits: the lead fact says so with the age of the last answer,
	// and Waiting shows the last answers under it.
	if !strings.Contains(html, `<p class="lead"><b>Nothing waits on you.</b> Your last answer was 2 h ago.</p>`) || !strings.Contains(html, `Your last answers <span class="inbox-group-count" data-inbox-rows-count>1</span>`) {
		t.Error("the quiet Inbox lacks its lead fact or the last answers")
	}
	runServedPage(t, page.String(), `
  const part = name => document.querySelectorAll("[data-inbox-panel]").find(p => p.dataset.inboxPanel === name);
  go("#inbox");
  assert.ok(!part("waiting").hidden && !part("answered").hidden, "a quiet Waiting does not show the last answers");
  go("#inbox/between");
  assert.ok(part("waiting").hidden && part("answered").hidden, "the last answers show on another tab");
`)
	var text strings.Builder
	if err := WriteText(&text, m); err != nil {
		t.Fatal(err)
	}
	if out := text.String(); !strings.Contains(out, "Answered · 1 in the last 12h") || strings.Contains(out, "Take the second option") {
		t.Fatalf("default text did not summarize the answered question:\n%s", out)
	}
	text.Reset()
	if err := WriteViewText(&text, m, "inbox"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Answered · last 12h", "Take the second option", "read by lead at 2026-11-01T11:00:00Z"} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("text lacks %q:\n%s", want, text.String())
		}
	}
}
