package board

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestInstructionLifecycleEvidenceSurvivesPrune(t *testing.T) {
	s := Snapshot{Messages: map[string]Message{
		"action": {Key: "action", Thread: "owner-instructions", Kind: "event", Context: map[string]any{"instruction_lifecycle": map[string]any{"operation": "promote"}}},
		"plain":  {Key: "plain"},
	}}
	held := s.heldMessages()
	action := s.Messages["action"]
	reduced := newReductionMessage(action).message(action)
	if !s.HasInstructionLifecycle(t.Context()) || !held["action"] || held["plain"] || !hasInstructionLifecycle(reduced) {
		t.Fatalf("lifecycle evidence was not retained: held=%v, reduced=%#v", held, reduced.Context)
	}
}

func TestUnrecordedCaptureReadGate(t *testing.T) {
	created := time.Date(2026, time.January, 3, 12, 0, 0, 0, time.UTC)
	base := t.TempDir()
	capture := Message{ID: "capture-1", Root: base, Thread: "owner-instructions", Kind: "event", From: "user", Created: created.Format(time.RFC3339Nano), Context: map[string]any{}}
	messages := []Message{capture}
	hasCapture, evidenceRead := (Snapshot{BaseRoot: base, Messages: map[string]Message{"capture": capture}}).HasUnrecordedCapture(t.Context())
	if !HasUnrecordedCaptureMessages(messages, base) || !hasCapture || !evidenceRead {
		t.Fatal("a recent unlinked capture must enter the memo read")
	}
	promotion := Message{Thread: "owner-instructions", Kind: "event", Refs: []string{"capture-1"}, Context: map[string]any{"instruction_lifecycle": map[string]any{"operation": "promote"}}}
	if HasUnrecordedCaptureMessages([]Message{capture, promotion}, base) {
		t.Fatal("a promoted capture still triggers the all-records read")
	}
	child := capture
	child.Root = filepath.Join(base, "s1")
	if HasUnrecordedCaptureMessages([]Message{child}, base) {
		t.Fatal("a session-root capture triggers the base-root-only read")
	}
	capture.Context = nil
	hasCapture, evidenceRead = (Snapshot{BaseRoot: base, Messages: map[string]Message{"capture": capture}}).HasUnrecordedCapture(t.Context())
	if hasCapture || evidenceRead {
		t.Fatalf("unreadable capture evidence = has %v read %v", hasCapture, evidenceRead)
	}
}

func TestWatchStateKeepsInstructionLifecycle(t *testing.T) {
	ctx := t.Context()
	store, _ := acquisitionTestStore(t)
	base, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	entry := thread.Entry{ID: "promote-1", Thread: "owner-instructions", From: "lead", To: []string{"user"}, Kind: "event",
		Refs: []string{"capture-1"}, Context: map[string]any{"instruction_lifecycle": map[string]any{"operation": "promote", "assignee": "coder", "schema": float64(1)}}}
	blob, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	hash := evidenceDigest(blob)
	msg := MessageFromEntry(store.BaseRoot, store.BaseRoot, "", entry, hash)
	if _, err := store.saveEvidence(ctx, [][]byte{blob}, nil); err != nil {
		t.Fatal(err)
	}
	base.Messages[msg.Key] = msg
	base.Observations = map[string]MessageObservation{msg.Key: {FirstSeen: time.Unix(10, 0).UTC()}}
	raw, err := snapshotBytes(&base)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.Dir, "snapshot.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	full, err := store.ReadPublication(ctx, Snapshot{})
	if err != nil {
		t.Fatal(err)
	}
	watch, err := store.ReadWatchState(ctx, Snapshot{})
	if err != nil {
		t.Fatal(err)
	}
	heldWatch, err := watch.heldMessagesWithHistory(ctx, watch)
	if err != nil {
		t.Fatal(err)
	}
	if !full.HasInstructionLifecycle(ctx) || !watch.HasInstructionLifecycle(ctx) || !heldWatch[msg.Key] {
		t.Fatalf("lifecycle evidence lost: full=%v watch=%v held=%v", full.HasInstructionLifecycle(ctx), watch.HasInstructionLifecycle(ctx), heldWatch[msg.Key])
	}
}

func TestOwnerInstructionViewShowsLifecycleAndExactWords(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, time.January, 3, 12, 0, 0, 0, time.UTC)
	const hostile = "REASON\r\x1b[2J\x1b[31mFORGED \u202eevil<script>"
	m := Build(Input{Now: now, Config: DefaultConfig(), Results: []NamedResult{{Name: "amq", Result: Result{
		Status: StatusOK, InstructionsRead: true, InstructionHistoryUnread: true, InstructionsTruncated: 2,
		Instructions: []OwnerInstruction{
			{ID: "open-1", Type: "instruction", State: "open", Created: now.Add(-25 * time.Hour).Format(time.RFC3339), PromotionID: "promote-open-1", CurrentID: "promote-open-1", PromotedAt: now.Add(-25 * time.Hour).Format(time.RFC3339), Assignee: "worker-a", Words: "Review the release evidence."},
			{ID: "done-1", Type: "decision", State: "done", Created: now.Add(-time.Hour).Format(time.RFC3339), Assignee: "worker-b", Words: "Use the safe option.", Reason: "Evidence is attached."},
			{ID: "ghost\nFAKE-ROW [instruction/open]", Type: "instruction", State: "deviated", Created: now.Add(-time.Hour).Format(time.RFC3339), Assignee: "worker\rforged", Words: hostile, Reason: hostile},
			{ID: "deviated-1", Root: root, Type: "instruction", State: "deviated", Created: now.Add(-time.Hour).Format(time.RFC3339), CurrentID: "resolve-deviated-1", Reason: "Verified subset", Words: "Use the verified subset."},
			{ID: "accepted-1", Type: "instruction", State: "deviated", Created: now.Add(-time.Hour).Format(time.RFC3339), CurrentID: "accept-deviated-1", AcceptedID: "accept-deviated-1", Reason: "Verified subset", Words: "Accepted subset."},
			{ID: "standing-1", Type: "standing_order", State: "open", Created: now.Add(-time.Hour).Format(time.RFC3339), PromotionID: "promote-standing", PromotedAt: now.Add(-time.Hour).Format(time.RFC3339), Words: "Keep the standing rule."},
			{ID: "picture-1", Type: "instruction", State: "done", Created: now.Add(-time.Hour).Format(time.RFC3339), Words: "Open [image: /private/queue/agents/user/remote-files/legacy.png]"},
			{ID: "owner-open", Type: "standing_order", State: "open", Created: now.Add(-time.Hour).Format(time.RFC3339), PromotionID: "promote-owner", CurrentID: "promote-owner", PromotedAt: now.Add(-time.Hour).Format(time.RFC3339), Assignee: thread.HumanHandle, Words: "Owner assigned row."},
		},
	}}}})
	if len(m.Instructions) != 8 || !m.Instructions[0].Overdue || m.Instructions[1].Overdue {
		t.Fatalf("built instructions = %#v", m.Instructions)
	}
	var view *ViewSpec
	for i := range boardViews {
		if boardViews[i].ID == "instructions" {
			view = &boardViews[i]
			break
		}
	}
	if view == nil {
		t.Fatal("owner instructions view is not registered")
	}
	fields, err := json.Marshal(view.fields(m))
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	view.text(&text, m)
	page := buildPage(m, "")
	var html strings.Builder
	if err := writePage(&html, m, page, viewsForConfig(Config{}), pageTemplate()); err != nil {
		t.Fatal(err)
	}
	for name, output := range map[string]string{"json": string(fields), "text": text.String(), "html": html.String()} {
		if strings.Contains(output, "/private/") || !strings.Contains(output, "[picture attached]") {
			t.Errorf("%s leaked an instruction picture path", name)
		}
		for _, want := range []string{"Review the release evidence.", "Use the safe option.", "open", "done"} {
			if !strings.Contains(output, want) {
				t.Errorf("%s does not contain %q", name, want)
			}
		}
	}
	if !strings.Contains(text.String(), "overdue") || !strings.Contains(html.String(), "Overdue") {
		t.Fatal("overdue is not shown in text and HTML")
	}
	historyFields := view.JSONFields(m)
	if historyFields["instructions_truncated"] != 2 || historyFields["instruction_history_unread"] != true ||
		!strings.Contains(text.String(), "2 omitted") || !strings.Contains(text.String(), "Deviation history not read") ||
		!strings.Contains(html.String(), "2 older changes are not shown.") ||
		!strings.Contains(html.String(), `<p class="read-error">The board could not check for messages you typed that are not tracked yet. Older changes to these instructions are too large to read, so some may be missing.</p>`) {
		t.Fatalf("history signals fields=%#v text=%q html=%q", historyFields, text.String(), html.String())
	}
	if !strings.Contains(html.String(), "Evidence is attached.") {
		t.Fatal("resolution reason is not shown in HTML")
	}
	if strings.Count(html.String(), `data-dispatch-form="instruction.accept"`) != 1 ||
		!strings.Contains(html.String(), "You accepted the other way.") || strings.Contains(html.String(), ">accept-deviated-1") || !strings.Contains(text.String(), "deviation accepted: accept-deviated-1") ||
		!strings.Contains(html.String(), "Only you can do this, in a terminal. Ask the coordinator for the exact command.") ||
		strings.Contains(html.String(), "amq instruction accept deviated-1") ||
		!strings.Contains(text.String(), "amq env --me user --shell sh") || !strings.Contains(text.String(), "Owner instructions (8 open or deviated)") {
		t.Fatalf("deviation acceptance controls or accepted state are missing: text=%s", text.String())
	}
	for name, output := range map[string]string{"text": text.String(), "html": html.String()} {
		if strings.ContainsAny(output, "\r\x1b") || strings.Contains(output, "\u202e") {
			t.Errorf("%s contains a raw control or bidi rune", name)
		}
		if strings.Contains(output, "\nFAKE-ROW") {
			t.Errorf("%s contains a forged instruction row", name)
		}
	}
	if strings.Contains(html.String(), "evil<script>") {
		t.Fatal("HTML contains an unescaped hostile script element")
	}
	if strings.Count(html.String(), "It is overdue ") != 1 || strings.Count(text.String(), "overdue clock:") != 1 {
		t.Fatal("standing order shows an overdue clock line")
	}
	if strings.Contains(html.String(), `<button type="submit"`) && strings.Contains(html.String(), "Accept this deviation") {
		t.Fatal("read-only HTML contains an Accept submit button")
	}
	for _, action := range []string{"instruction.done", "instruction.drop", "instruction.again"} {
		if strings.Contains(html.String(), `data-dispatch-form="`+action+`"`) {
			t.Fatalf("read-only HTML contains %s writer", action)
		}
	}
	ownerPage := buildPage(m, "")
	ownerPage.WriteToken = "owner-token"
	var ownerHTML strings.Builder
	if err := writePage(&ownerHTML, m, ownerPage, viewsForConfig(Config{}), pageTemplate()); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"instruction.done", "instruction.drop", "instruction.again"} {
		if !strings.Contains(ownerHTML.String(), `data-dispatch-form="`+action+`" data-item="open-1" data-expect="promote-open-1"`) {
			t.Errorf("owner HTML lacks %s for the current open row", action)
		}
	}
	if !strings.Contains(ownerHTML.String(), `data-write-token="owner-token"`) {
		t.Fatal("instructions-only owner page lacks its write-token binding")
	}
	if strings.Contains(ownerHTML.String(), `data-dispatch-form="instruction.done" data-item="done-1"`) ||
		strings.Contains(ownerHTML.String(), `data-dispatch-form="instruction.again" data-item="standing-1"`) ||
		strings.Contains(ownerHTML.String(), `data-dispatch-form="instruction.again" data-item="owner-open"`) {
		t.Fatal("terminal, unassigned, or self-assigned row contains an invalid instruction action")
	}
}

func TestOwnerInstructionViewShowsSourceSeatAndPromoter(t *testing.T) {
	var rows []OwnerInstruction
	if err := json.Unmarshal([]byte(`[{"id":"open-1","type":"instruction","state":"open","created":"2026-01-02T11:00:00Z","promotion_id":"promote-1","current_id":"promote-1","promoted_at":"2026-01-02T12:00:00Z","source_seat":"lead","promoted_by":"user","assignee":"worker-a","words":"Review the release evidence."}]`), &rows); err != nil {
		t.Fatal(err)
	}
	m := Build(Input{Now: time.Date(2026, time.January, 3, 12, 0, 0, 0, time.UTC), Config: DefaultConfig(),
		Results: []NamedResult{{Name: "amq", Result: Result{Status: StatusOK, InstructionsRead: true, Instructions: rows}}}})
	var view *ViewSpec
	for i := range boardViews {
		if boardViews[i].ID == "instructions" {
			view = &boardViews[i]
			break
		}
	}
	fields, err := json.Marshal(view.fields(m))
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	view.text(&text, m)
	var html strings.Builder
	if err := writePage(&html, m, buildPage(m, ""), viewsForConfig(Config{}), pageTemplate()); err != nil {
		t.Fatal(err)
	}
	for name, output := range map[string]string{"json": string(fields), "text": text.String(), "html": html.String()} {
		for _, want := range []string{"lead", "user"} {
			if !strings.Contains(output, want) {
				t.Errorf("%s omits %q", name, want)
			}
		}
	}
	if !strings.Contains(text.String(), "typed_in=lead") || !strings.Contains(text.String(), "promoted_by=user") {
		t.Fatalf("text source seat/promoter = %s", text.String())
	}
	if strings.Contains(text.String(), "author=") || strings.Contains(string(fields), "author") {
		t.Fatalf("source seat was mislabeled as author: %s %s", text.String(), fields)
	}
	// The page names the owner "you" in plain words, never "Promoted by: user".
	if !strings.Contains(html.String(), "Typed into lead.") || !strings.Contains(html.String(), "Recorded by you.") || strings.Contains(html.String(), "Promoted by") {
		t.Fatalf("HTML source seat/promoter = %s", html.String())
	}
}

func TestOwnerInstructionViewReportsAnOptionalReadFailure(t *testing.T) {
	m := Model{GeneratedAt: time.Date(2026, time.January, 3, 12, 0, 0, 0, time.UTC), Instructions: []OwnerInstruction{}}
	var view *ViewSpec
	for i := range boardViews {
		if boardViews[i].ID == "instructions" {
			view = &boardViews[i]
			break
		}
	}
	if view == nil {
		t.Fatal("owner instructions view is not registered")
	}
	fields, err := json.Marshal(view.fields(m))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(fields), `"instructions_read":false`) ||
		!strings.Contains(string(fields), `"unrecorded_owner_messages":{"read":false,"status":"not read","count":null,"oldest_age_seconds":null,"scope":"base_root"}`) {
		t.Fatalf("fields = %s, want explicit not-read states", fields)
	}
	var text strings.Builder
	view.text(&text, m)
	if !strings.Contains(text.String(), "Owner instructions not read") ||
		!strings.Contains(text.String(), "Owner messages not recorded: not read; base root only.") {
		t.Errorf("text does not report both optional read failures: %s", text.String())
	}
	// Rules says one failed read once, in one red line in plain words, never
	// twice in grey lines like "not recorded: not read; base root only".
	rules := rulesSection(t, m)
	if strings.Count(rules, `class="read-error"`) != 1 ||
		!strings.Contains(rules, `<p class="read-error">Your one-time instructions could not be read. The rest of the board still works.</p>`) {
		t.Errorf("Rules does not report the failed read as one red line:\n%s", rules)
	}
	for _, jargon := range []string{"not recorded", "not read", "base root", "Owner instructions"} {
		if strings.Contains(rules, jargon) {
			t.Errorf("Rules shows %q", jargon)
		}
	}
	m.InstructionsRead = true
	m.UnrecordedRead = true
	text.Reset()
	view.text(&text, m)
	if strings.Contains(text.String(), "not read") || !strings.Contains(text.String(), "0 owner messages not recorded; base root only.") {
		t.Fatalf("successful empty reads = %q", text.String())
	}
	// A successful read of nothing needs no line on the page.
	if rules := rulesSection(t, m); strings.Contains(rules, "read-error") || strings.Contains(rules, "messages you typed") || strings.Contains(rules, "0 owner") {
		t.Errorf("Rules reports a successful empty read:\n%s", rules)
	}
	// Each partial failure is one plain sentence in the same red line.
	m.UnrecordedRead, m.InstructionHistoryUnread = false, true
	if rules := rulesSection(t, m); strings.Count(rules, `class="read-error"`) != 1 ||
		!strings.Contains(rules, `<p class="read-error">The board could not check for messages you typed that are not tracked yet. Older changes to these instructions are too large to read, so some may be missing.</p>`) {
		t.Errorf("Rules partial read failures:\n%s", rules)
	}
}

// rulesSection renders the page and cuts out the Rules view.
func rulesSection(t *testing.T, m Model) string {
	t.Helper()
	var html strings.Builder
	if err := writePage(&html, m, buildPage(m, ""), viewsForConfig(Config{}), pageTemplate()); err != nil {
		t.Fatal(err)
	}
	return viewHTML(t, withoutEmbeddedAssets(html.String()), `<section class="view" id="rules"`)
}

func instructionOverdueForTest(t *testing.T, m Model, now time.Time) []Problem {
	t.Helper()
	problems, err := Check(m, DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	var overdue []Problem
	for _, problem := range problems {
		if problem.Kind == ProblemInstructionOverdue {
			overdue = append(overdue, problem)
		}
	}
	return overdue
}

func TestCheckFlagsOnlyPromotedInstructionsOverdue(t *testing.T) {
	now := time.Date(2026, time.January, 3, 12, 0, 0, 0, time.UTC)
	promoted := func(id string, at time.Time) OwnerInstruction {
		return OwnerInstruction{ID: id, Type: "instruction", State: "open", Created: at.Format(time.RFC3339),
			PromotionID: "promote-" + id, CurrentID: "promote-" + id, PromotedAt: at.Format(time.RFC3339), Assignee: "worker-a"}
	}
	old := promoted("open-old", now.Add(-24*time.Hour))
	old.Words = "Review the release evidence."
	m := Model{Generation: 1, PublishedAt: now, GeneratedAt: now, InstructionsRead: true, Instructions: []OwnerInstruction{
		old,
		promoted("open-new", now.Add(-24*time.Hour+time.Second)),
		{ID: "done-old", Type: "instruction", State: "done", PromotionID: "done-promotion", PromotedAt: now.Add(-72 * time.Hour).Format(time.RFC3339)},
		{ID: "conflicted-old", Type: "instruction", State: "open", ErrorCode: "conflict", PromotionID: "conflict-promotion", PromotedAt: now.Add(-72 * time.Hour).Format(time.RFC3339)},
		{ID: "bad-time", Type: "instruction", State: "open", PromotionID: "bad-promotion", PromotedAt: "not-a-time"},
		{ID: "legacy-open", Type: "instruction", State: "open", Created: now.Add(-72 * time.Hour).Format(time.RFC3339)},
		{ID: "standing-old", Type: "standing_order", State: "open", PromotionID: "standing-promotion", PromotedAt: now.Add(-30 * time.Hour).Format(time.RFC3339)},
		{ID: "recent-promotion", Type: "instruction", State: "open", Created: now.Add(-30 * time.Hour).Format(time.RFC3339), PromotionID: "recent-promotion", PromotedAt: now.Add(-2 * time.Hour).Format(time.RFC3339)},
	}}
	overdue := instructionOverdueForTest(t, m, now)
	if len(overdue) != 1 {
		t.Fatalf("overdue problems = %#v", overdue)
	}
	problem := overdue[0]
	if problem.Request != "open-old" || problem.Handle != "worker-a" || strings.Contains(problem.Text, "Review the release evidence.") {
		t.Fatalf("problem = %#v", problem)
	}
	encoded, err := json.Marshal(problem)
	if err != nil || strings.Contains(string(encoded), "Review the release evidence.") {
		t.Fatalf("problem JSON exposes owner words: %s, %v", encoded, err)
	}
}

func TestOwnerInstructionViewSummarizesUnrecordedCaptures(t *testing.T) {
	created := time.Date(2026, time.January, 3, 12, 0, 0, 0, time.UTC)
	m := Model{Generation: 1, PublishedAt: created, GeneratedAt: created.Add(16 * time.Minute), InstructionsRead: true, UnrecordedRead: true, Unrecorded: []OwnerCapture{
		{Created: created.Format(time.RFC3339Nano)},
		{Created: created.Add(time.Minute).Format(time.RFC3339Nano)},
		{Created: created.Add(2 * time.Minute).Format(time.RFC3339Nano)},
	}}
	if got := instructionOverdueForTest(t, m, m.GeneratedAt); len(got) != 0 {
		t.Fatalf("unrecorded captures became a check problem: %#v", got)
	}
	view, err := boardViews.lookup("instructions")
	if err != nil {
		t.Fatal(err)
	}
	fields, err := json.Marshal(view.fields(m))
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	view.text(&text, m)
	if want := "2 owner messages not recorded; oldest 16m0s; base root only."; !strings.Contains(text.String(), want) {
		t.Errorf("text omits %q: %s", want, text.String())
	}
	// Rules words the same count for the owner: no Go duration, no root.
	if want := `<p class="note rules-line">2 messages you typed to your agents are not tracked as instructions yet. The oldest was typed 16 min ago.</p>`; !strings.Contains(rulesSection(t, m), want) {
		t.Errorf("Rules omits %q", want)
	}
	for _, want := range []string{`"status":"read"`, `"count":2`, `"oldest_age_seconds":960`, `"scope":"base_root"`} {
		if !strings.Contains(string(fields), want) {
			t.Errorf("JSON omits %s: %s", want, fields)
		}
	}
	if strings.Contains(string(fields), created.Format(time.RFC3339Nano)) {
		t.Fatalf("owner summary leaked a capture timestamp: %s", fields)
	}
	m.Unrecorded = m.Unrecorded[1:2]
	text.Reset()
	view.text(&text, m)
	if !strings.Contains(text.String(), "1 owner message not recorded; oldest 15m0s; base root only.") {
		t.Fatalf("singular summary = %q", text.String())
	}
	if want := "1 message you typed to your agents is not tracked as an instruction yet. It was typed 15 min ago."; !strings.Contains(rulesSection(t, m), want) {
		t.Errorf("Rules omits %q", want)
	}
}

func TestInstructionOverdueUsesReferencedRequestAssigneeProgress(t *testing.T) {
	now := time.Date(2026, time.January, 3, 12, 0, 0, 0, time.UTC)
	instruction := func(id string) OwnerInstruction {
		return OwnerInstruction{ID: id, Type: "instruction", State: "open", Created: now.Add(-30 * time.Hour).Format(time.RFC3339),
			PromotionID: "promote-" + id, CurrentID: "promote-" + id, PromotedAt: now.Add(-30 * time.Hour).Format(time.RFC3339), Assignee: "worker-a", Words: id}
	}
	progressReset := instruction("progress-reset")
	progressReset.ProgressAt = now.Add(-10 * time.Hour).Format(time.RFC3339)
	m := Model{Generation: 1, PublishedAt: now, GeneratedAt: now, InstructionsRead: true,
		Instructions: []OwnerInstruction{progressReset, instruction("other-seat"), instruction("without-ref")},
	}
	overdue := instructionOverdueForTest(t, m, now)
	if len(overdue) != 2 || overdue[0].Request != "other-seat" || overdue[1].Request != "without-ref" {
		t.Fatalf("overdue problems = %#v, want other-seat and without-ref only", overdue)
	}
}
