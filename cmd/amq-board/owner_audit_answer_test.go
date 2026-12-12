package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/reviewaudit"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

const ownerAuditSummaryForHTML = "The <unsafe> case & initial errors are not tested."

func ownerAuditTestDocument() board.OwnerAuditQuestion {
	return board.NewOwnerAuditQuestion(board.OwnerAuditBatch{Version: 1, Task: "demo-1", ReviewedEvent: "2026-01-02T03-04-05.006Z_pid123_abcd1234", Session: "owner", Findings: []board.OwnerAuditBatchFinding{
		{Index: 0, Severity: "high", Miss: "X1", InBrief: true, Summary: ownerAuditSummaryForHTML},
		{Index: 1, Severity: "med", Miss: "X2", InBrief: false},
	}})
}

func ownerAuditTestDecisionContext() map[string]any {
	return map[string]any{"event": reviewaudit.DecisionEvent, "version": 1, "task": "demo-1", "reviewed_event": "2026-01-02T03-04-05.006Z_pid123_abcd1234", "dispositions": []any{
		map[string]any{"index": 0, "disposition": reviewaudit.Agree},
		map[string]any{"index": 1, "disposition": reviewaudit.FalseAlarm},
	}}
}

func (f *answerFixture) ownerAuditDecisionContext() map[string]any {
	context := ownerAuditTestDecisionContext()
	context["reviewed_event"] = f.reviewedEvent
	return context
}

func TestOwnerAuditBrowserAnswerIsOneTypedDecision(t *testing.T) {
	t.Parallel()
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "owner_audit")
	payload, _ := json.Marshal(map[string]any{"action": "answer", "item": "$ITEM", "context": f.ownerAuditDecisionContext()})
	if got := f.serve(f.request(string(payload))); got.Code != http.StatusOK {
		t.Fatalf("owner audit response = %d: %s", got.Code, got.Body.String())
	}
	var matches int
	for _, entry := range auditEntries(t, f, f.rootDir, "asker") {
		if entry.Kind != format.KindDecision || entry.Context["event"] != reviewaudit.DecisionEvent {
			continue
		}
		matches++
		decision, err := reviewaudit.ParseDecision(entry.Context)
		if err != nil || decision.Task != "demo-1" || decision.ReviewedEvent != f.reviewedEvent || len(decision.Dispositions) != 2 {
			t.Fatalf("decision = %#v, %v", decision, err)
		}
		if !slices.Contains(entry.Labels, "done") || decision.Dispositions[0].Disposition != reviewaudit.Agree || decision.Dispositions[1].Disposition != reviewaudit.FalseAlarm {
			t.Fatalf("decision dispositions = %#v, labels=%v", decision.Dispositions, entry.Labels)
		}
		want, _ := json.Marshal(f.ownerAuditDecisionContext())
		got, _ := json.Marshal(entry.Context)
		if string(got) != string(want) {
			t.Fatalf("owner decision was not canonical: %s; want %s", got, want)
		}
	}
	if matches != 1 {
		t.Fatalf("owner decisions = %d, want one", matches)
	}
}

func TestOwnerAuditBrowserDropsUnknownDecisionFields(t *testing.T) {
	t.Parallel()
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "owner_audit")
	context := f.ownerAuditDecisionContext()
	context["note"] = "browser supplied text must not reach the owner decision"
	context["decided"] = "Apply an unrelated policy"
	context["dispositions"].([]any)[0].(map[string]any)["why"] = "untrusted rationale"
	payload, _ := json.Marshal(map[string]any{"action": "answer", "item": "$ITEM", "context": context})
	if got := f.serve(f.request(string(payload))); got.Code != http.StatusOK {
		t.Fatalf("owner audit response = %d: %s", got.Code, got.Body.String())
	}
	want, _ := json.Marshal(f.ownerAuditDecisionContext())
	matches := 0
	for _, entry := range auditEntries(t, f, f.rootDir, "asker") {
		if entry.Kind != format.KindDecision || entry.Context["event"] != reviewaudit.DecisionEvent {
			continue
		}
		matches++
		got, _ := json.Marshal(entry.Context)
		if string(got) != string(want) {
			t.Fatalf("owner decision was not canonical: %s; want %s", got, want)
		}
	}
	if matches != 1 {
		t.Fatalf("owner decisions = %d, want one", matches)
	}
}

func TestOwnerAuditDeclineClosesWithTypedLabels(t *testing.T) {
	t.Parallel()
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "owner_audit")
	if got := f.serve(f.request(`{"action":"answer","item":"$ITEM","disposition":"declined"}`)); got.Code != http.StatusOK {
		t.Fatalf("decline response = %d: %s", got.Code, got.Body.String())
	}
	matches := 0
	for _, entry := range auditEntries(t, f, f.rootDir, "asker") {
		if slices.Contains(entry.Labels, board.OwnerAuditDeclinedLabel) {
			matches++
			if entry.Kind != format.KindDecision || !slices.Contains(entry.Labels, "done") || entry.Context["event"] == reviewaudit.DecisionEvent {
				t.Fatalf("decline record = %+v", entry)
			}
		}
	}
	if matches != 1 {
		t.Fatalf("decline records = %d, want one", matches)
	}
}

func TestOwnerAuditRejectsWrongFindingRefs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		disposition string
		context     map[string]any
		eventSuffix string
	}{
		{name: "unknown index", context: func() map[string]any {
			context := ownerAuditTestDecisionContext()
			context["dispositions"] = []any{map[string]any{"index": 9, "disposition": reviewaudit.Agree}, map[string]any{"index": 1, "disposition": reviewaudit.FalseAlarm}}
			return context
		}()},
		{name: "missing index", context: func() map[string]any {
			context := ownerAuditTestDecisionContext()
			context["dispositions"] = []any{map[string]any{"index": 0, "disposition": reviewaudit.Agree}}
			return context
		}()},
		{name: "different reviewed event", context: ownerAuditTestDecisionContext(), eventSuffix: "-other"},
		{name: "wrong task", context: func() map[string]any {
			context := ownerAuditTestDecisionContext()
			context["task"] = "other"
			return context
		}()},
		{name: "decline with dispositions", disposition: "declined", context: ownerAuditTestDecisionContext()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "owner_audit")
			payload := map[string]any{"action": "answer", "item": "$ITEM"}
			if tc.disposition != "" {
				payload["disposition"] = tc.disposition
			}
			if tc.context != nil {
				tc.context["reviewed_event"] = f.reviewedEvent + tc.eventSuffix
				payload["context"] = tc.context
			}
			body, _ := json.Marshal(payload)
			if got := f.serve(f.request(string(body))); got.Code != http.StatusConflict {
				t.Fatalf("response = %d: %s", got.Code, got.Body.String())
			}
			for _, entry := range auditEntries(t, f, f.rootDir, "asker") {
				if entry.Kind == format.KindDecision && (entry.Context["event"] == reviewaudit.DecisionEvent || slices.Contains(entry.Labels, board.OwnerAuditDeclinedLabel)) {
					t.Fatalf("invalid answer delivered: %+v", entry)
				}
			}
		})
	}
}

func TestOwnerAuditRefusesAgentSessionEnvironment(t *testing.T) {
	t.Parallel()
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "owner_audit")
	state, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const refusal = "Restart the board from the service or an owner terminal"
	for _, marker := range []string{sessionguard.ClaudeSessionEnv, sessionguard.ClaudeHostSessionEnv, sessionguard.ClaudeEnv, sessionguard.ClaudeChildSessionEnv, sessionguard.AIAgentEnv, sessionguard.CodexThreadEnv, sessionguard.PiSessionEnv, sessionguard.ManagedSessionEnv} {
		runner := f.env.Run.(execRunner)
		runner.amqEnv = append(slices.Clone(runner.amqEnv), marker+"=agent-session")
		f.env.Run = runner
		if got := ownerAnswerNotice(f.env); got != "" {
			t.Fatalf("%s blocked ordinary owner actions: %q", marker, got)
		}
		for _, request := range []board.AnswerRequest{
			{Action: "answer", Item: f.key, Context: json.RawMessage(`{"note":"should not reach AMQ"}`)},
			{Action: "answer", Item: f.key, Disposition: "declined"},
			{Action: "add-order"},
		} {
			result := submitAnswer(t.Context(), f.store, f.env, state, request, func(context.Context) bool { return true })
			if result.Reason != refusal || result.ID != "" || result.CheckThread != "" {
				t.Fatalf("%s answer result = %+v", marker, result)
			}
		}
	}
	for _, entry := range auditEntries(t, f, f.rootDir, "asker") {
		if entry.Kind == format.KindDecision || slices.Contains(entry.Labels, board.OwnerAuditDeclinedLabel) {
			t.Fatalf("agent-shell attempt delivered: %+v", entry)
		}
	}

	plain := newAnswerFixture(t, buildAnswerCLI(t), "")
	state, err = plain.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	runner := plain.env.Run.(execRunner)
	runner.amqEnv = append(runner.amqEnv, "CLAUDE_CODE_SESSION_ID=agent-session")
	plain.env.Run = runner
	result := submitAnswer(t.Context(), plain.store, plain.env, state,
		board.AnswerRequest{Action: "answer", Item: plain.key, Option: "Later"}, func(context.Context) bool { return true })
	if result.Reason != refusal || result.ID != "" || result.CheckThread != "" || len(plain.answers(t)) != 0 {
		t.Fatalf("marked board owner answer = %+v", result)
	}
}

func TestAgentBoardRefusesEveryOwnerActionBeforeReservation(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "", func(f *answerFixture) {
		f.environment = []string{sessionguard.ClaudeSessionEnv + "=agent-session"}
	})
	tests := []struct {
		name    string
		request board.AnswerRequest
	}{
		{name: "answer", request: board.AnswerRequest{Action: "answer", Item: f.key, Option: "Later"}},
		{name: "overrule", request: board.AnswerRequest{Action: "overrule", Item: f.key, Option: "Later"}},
		{name: "add order", request: board.AnswerRequest{Action: "add-order", Text: "Keep the owner informed"}},
		{name: "withdraw order", request: board.AnswerRequest{Action: "withdraw-order", Item: f.key}},
		{name: "send", request: board.AnswerRequest{Action: board.ActionSendHandle, ActionID: ownerSendTestID("A-000000000001"), Handle: "worker", Kind: "todo", Text: "Work"}},
		{name: "model", request: board.AnswerRequest{Action: board.ActionChangeModel, ActionID: ownerSendTestID("A-000000000002"), Session: "source", Handle: "worker", Kind: "question", Model: "sonnet", CurrentModel: "opus"}},
		{name: "coder removal", request: board.AnswerRequest{Action: board.ActionRemoveCoder, ActionID: ownerSendTestID("A-000000000003"), Session: "source", Handle: "worker", Kind: "question"}},
		{name: "close", request: board.AnswerRequest{Action: board.ActionCloseSession, ActionID: ownerSendTestID("A-000000000004"), Session: "source", Generation: "generation-1"}},
		{name: "resume", request: board.AnswerRequest{Action: board.ActionResumeSession, ActionID: ownerSendTestID("A-000000000005"), Session: "source"}},
		{name: "dispatch assign", request: board.AnswerRequest{Action: board.ActionDispatchAssign, ActionID: ownerSendTestID("A-000000000006"), Item: "proj-1", Handle: "worker"}},
		{name: "dispatch reopen", request: board.AnswerRequest{Action: board.ActionDispatchReopen, ActionID: ownerSendTestID("A-000000000007"), Item: "proj-1", Handle: "worker"}},
		{name: "dispatch move", request: board.AnswerRequest{Action: board.ActionDispatchMove, ActionID: ownerSendTestID("A-000000000008"), Item: "proj-1", Handle: "worker", Reason: "Reassign", Expect: f.opener}},
		{name: "dispatch finish", request: board.AnswerRequest{Action: board.ActionDispatchFinish, ActionID: ownerSendTestID("A-000000000009"), Item: "proj-1", Disposition: "done", Reason: "Finished"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fields := map[string]string{"action": tc.request.Action}
			for name, value := range map[string]string{
				"item": tc.request.Item, "option": tc.request.Option, "text": tc.request.Text,
				"action_id": tc.request.ActionID, "session": tc.request.Session, "handle": tc.request.Handle,
				"kind": tc.request.Kind, "generation": tc.request.Generation, "model": tc.request.Model,
				"current_model": tc.request.CurrentModel, "reason": tc.request.Reason,
				"disposition": tc.request.Disposition, "pr": tc.request.PR, "expect": tc.request.Expect,
				"audience_role": tc.request.AudienceRole, "audience_session": tc.request.AudienceSession,
			} {
				if value != "" {
					fields[name] = value
				}
			}
			body, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			response := f.serve(f.request(string(body)))
			var result board.AnswerResult
			if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if response.Code != http.StatusConflict || result.Reason != ownerWriteRefusalReason || result.CheckThread != "" || result.Indeterminate {
				t.Fatalf("response = %d %+v", response.Code, result)
			}
			entries, err := os.ReadDir(filepath.Join(f.store.Dir, "owner-actions"))
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("owner action was reserved: %v", entries)
			}
		})
	}
	if answers := f.answers(t); len(answers) != 0 {
		t.Fatalf("agent board delivered answers: %v", answers)
	}
}

func TestAgentBoardReplaysSavedOwnerActions(t *testing.T) {
	t.Parallel()
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	state, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	versionOK := func(context.Context) bool { return true }
	send := board.AnswerRequest{Action: board.ActionSendHandle, ActionID: ownerSendTestID("A-00000000000a"), Handle: "worker", Kind: "todo", Text: "Inspect once"}
	first := submitOwnerSend(t.Context(), f.store, f.env, state, send, versionOK)
	if first.ID == "" || first.Replayed || len(ownerSends(t, f)) != 1 {
		t.Fatalf("plain send = %+v", first)
	}
	runner := f.env.Run.(execRunner)
	runner.amqEnv = append(slices.Clone(runner.amqEnv), sessionguard.ClaudeSessionEnv+"=agent-session")
	f.env.Run = runner
	replayed := submitOwnerSend(t.Context(), f.store, f.env, state, send, versionOK)
	if !replayed.Replayed || replayed.ID != first.ID || replayed.Thread != first.Thread || len(ownerSends(t, f)) != 1 {
		t.Fatalf("marked-board send replay = %+v", replayed)
	}

	closeStore := board.Store{Dir: t.TempDir()}
	closeRequest := ownerLaunchTestQuestion(board.ActionCloseSession, "A-00000000000b", "generation-1")
	closeRunner := &ownerLaunchFakeRunner{t: t, replies: map[string][]byte{
		"amq launch close --session collab --dry-run --json":                    []byte(`{"schema":"amq/launch-close/v1","session":"collab","generation":"generation-1","dry_run":true,"outcome":"would_close","exit_code":0}`),
		"amq launch close --session collab --if-generation generation-1 --json": []byte(`{"schema":"amq/launch-close/v1","session":"collab","dry_run":false,"outcome":"closed","exit_code":0}`),
	}}
	closed := dispatchOwnerLaunch(t.Context(), closeStore, closeRunner, t.TempDir(), closeRequest)
	if closed.ID == "" || closed.Replayed || closed.Outcome != "closed" {
		t.Fatalf("plain close = %+v", closed)
	}
	markedEnv := board.Env{Run: execRunner{amqEnv: []string{sessionguard.ClaudeSessionEnv + "=agent-session"}}, Now: time.Now}
	closeReplay := submitOwnerLaunch(t.Context(), closeStore, markedEnv, board.Snapshot{}, closeRequest, versionOK)
	if !closeReplay.Replayed || closeReplay.ID != closed.ID || closeReplay.Outcome != closed.Outcome {
		t.Fatalf("marked-board close replay = %+v", closeReplay)
	}
	if got := closeRunner.count("amq", "launch", "close", "--session", "collab", "--if-generation", "generation-1", "--json"); got != 1 {
		t.Fatalf("close replay repeated the write: %d calls", got)
	}
}

func TestOwnerAuditHTMLHasOneChoiceGroupPerFinding(t *testing.T) {
	t.Parallel()
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "owner_audit")
	page := httptest.NewRecorder()
	f.handler.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "http://"+actionHost+"/read/", nil))
	body := page.Body.String()
	if page.Code != http.StatusOK || strings.Contains(f.log.String(), "not rendered") {
		t.Fatalf("audit page render = %d: %s", page.Code, f.log.String())
	}
	for _, tc := range []struct {
		fragment string
		count    int
	}{
		{"data-owner-audit data-reviewed-event", 1}, {`class="audit-finding"`, 2}, {`data-audit-disposition=`, 6},
		{`<button type="button" data-audit-submit`, 1}, {"data-audit-decline hidden", 1}, {`<details class="own-words"`, 0},
	} {
		if got := strings.Count(body, tc.fragment); got != tc.count {
			t.Errorf("HTML has %d of %q, want %d\n%s", got, tc.fragment, tc.count, body)
		}
	}
	if !strings.Contains(body, "--kind decision") || !strings.Contains(body, "@dispositions.json") || !strings.Contains(body, "Owner review dispositions.") {
		t.Fatalf("audit fallback is not a typed decision:\n%s", body)
	}
	for _, want := range []string{"high / Tests missing or weak · The brief asked for this", "med / Edge or error path missed · Not in the brief", "The &lt;unsafe&gt; case &amp; initial errors are not tested.", "<legend>Finding 1</legend>", "<legend>Finding 2</legend>", "Read the review for finding 1", "Read the review for finding 2"} {
		if !strings.Contains(body, want) {
			t.Fatalf("audit metadata lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "<legend>Finding 0</legend>") {
		t.Fatal("audit finding ordinals must start at one")
	}
	if strings.Contains(body, "The <unsafe>") || strings.Count(body, `class="audit-finding-summary"`) != 1 {
		t.Fatal("summary must be escaped once, and absent for the legacy finding")
	}
	reviewURL := "review?event=" + url.QueryEscape(f.reviewedEvent) + "&session=source"
	if !strings.Contains(body, `href="`+strings.ReplaceAll(reviewURL, "&", "&amp;")+`" target="_blank" rel="noopener"`) {
		t.Fatalf("audit does not link the exact review:\n%s", body)
	}
	review := httptest.NewRecorder()
	f.handler.ServeHTTP(review, httptest.NewRequest(http.MethodGet, "http://"+actionHost+"/read/"+reviewURL, nil))
	if review.Code != http.StatusOK || !strings.Contains(review.Body.String(), "the changed branch has no test") || !strings.Contains(review.Body.String(), "an unavailable source must not produce an empty audit") {
		t.Fatalf("review response = %d: %s", review.Code, review.Body.String())
	}
	for _, path := range []string{"review", "review?event=unknown", "review?event=" + url.QueryEscape(f.reviewedEvent) + "&event=duplicate"} {
		refused := httptest.NewRecorder()
		f.handler.ServeHTTP(refused, httptest.NewRequest(http.MethodGet, "http://"+actionHost+"/read/"+path, nil))
		if refused.Code != http.StatusNotFound {
			t.Fatalf("review %q returned %d", path, refused.Code)
		}
	}
}

// Review #2168 F4: a coder cannot open an owner audit for the session lead.
func TestOwnerAuditRefusesCoderQuestion(t *testing.T) {
	t.Parallel()
	var coderKey string
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "owner_audit", func(f *answerFixture) {
		document := ownerAuditTestDocument()
		document.Batch.ReviewedEvent = f.reviewedEvent
		document.Batch.Session = "source"
		document = board.NewOwnerAuditQuestion(document.Batch)
		contextJSON, _ := json.Marshal(document.Context)
		raw := f.run("send", "--from-session", "source", "--session", "owner", "--me", "worker", "--to", "user", "--kind", "question", "--labels", board.OwnerAuditLabel, "--subject", "Coder audit question", "--body", document.QuestionText, "--thread", "publish", "--context", string(contextJSON), "--json")
		var sent struct{ ID string }
		if err := json.Unmarshal(raw, &sent); err != nil {
			t.Fatal(err)
		}
		coderKey = filepath.Dir(f.rootDir) + "#" + sent.ID
	})
	page := httptest.NewRecorder()
	f.handler.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "http://"+actionHost+"/read/", nil))
	body := page.Body.String()
	if !strings.Contains(body, "Coder audit question") || strings.Count(body, "data-owner-audit data-reviewed-event") != 1 {
		t.Fatalf("coder question rendered owner controls: title=%t cards=%d", strings.Contains(body, "Coder audit question"), strings.Count(body, "data-owner-audit data-reviewed-event"))
	}
	payload, _ := json.Marshal(map[string]any{"action": "answer", "item": coderKey, "context": f.ownerAuditDecisionContext()})
	if got := f.serve(f.request(string(payload))); got.Code != http.StatusConflict {
		t.Errorf("coder audit answer response = %d, want %d: %s", got.Code, http.StatusConflict, got.Body.String())
	}
	for _, entry := range auditEntries(t, f, f.rootDir, "asker") {
		if entry.Kind == format.KindDecision && entry.Context["event"] == reviewaudit.DecisionEvent {
			t.Errorf("coder audit answer was recorded: %+v", entry)
		}
	}
}

func TestOwnerAuditRejectsDuplicateFindingKeys(t *testing.T) {
	t.Parallel()
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "owner_audit")
	raw := `{"action":"answer","item":"$ITEM","context":{"event":"review_disposition","version":1,"task":"job","reviewed_event":"event","dispositions":[{"index":0,"index":1,"disposition":"agree"},{"index":1,"disposition":"false_alarm"}]}}`
	if got := f.serve(f.request(raw)); got.Code != http.StatusBadRequest {
		t.Fatalf("duplicate finding key response = %d, want 400", got.Code)
	}
}

// Review #2168: a question cannot link or answer a review from another session.
func TestOwnerAuditRefusesCrossSessionReview(t *testing.T) {
	t.Parallel()
	var crossKey, foreignID string
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "owner_audit", func(f *answerFixture) {
		f.run("session", "create", "foreign")
		reviewContext := `{"event":"reviewed","task":"demo-1","verdict":"fix","round":1,"findings":[{"sev":"high","miss":"X1","in_brief":true,"summary":"` + ownerAuditSummaryForHTML + `"},{"sev":"med","miss":"X2","in_brief":false}],"false_done":false}`
		raw := f.run("send", "--from-session", "foreign", "--session", "foreign", "--me", "asker", "--to", "worker", "--kind", "review_response", "--thread", "review-foreign", "--labels", "task:demo-1", "--body", "Foreign review text.", "--context", reviewContext, "--json")
		var review struct{ ID string }
		if err := json.Unmarshal(raw, &review); err != nil {
			t.Fatal(err)
		}
		foreignID = review.ID
		document := ownerAuditTestDocument()
		document.Batch.ReviewedEvent = foreignID
		document = board.NewOwnerAuditQuestion(document.Batch)
		contextJSON, _ := json.Marshal(document.Context)
		raw = f.run("send", "--from-session", "source", "--session", "owner", "--me", "asker", "--to", "user", "--kind", "question", "--labels", board.OwnerAuditLabel, "--subject", "Cross-session audit", "--body", document.QuestionText, "--thread", "publish", "--context", string(contextJSON), "--json")
		var sent struct{ ID string }
		if err := json.Unmarshal(raw, &sent); err != nil {
			t.Fatal(err)
		}
		crossKey = filepath.Dir(f.rootDir) + "#" + sent.ID
	})
	page := httptest.NewRecorder()
	f.handler.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "http://"+actionHost+"/read/", nil))
	body := page.Body.String()
	if !strings.Contains(body, "Cross-session audit") || strings.Count(body, "data-owner-audit data-reviewed-event") != 1 {
		t.Errorf("cross-session review rendered as an audit: title=%t cards=%d", strings.Contains(body, "Cross-session audit"), strings.Count(body, "data-owner-audit data-reviewed-event"))
	}
	decision := f.ownerAuditDecisionContext()
	decision["reviewed_event"] = foreignID
	payload, _ := json.Marshal(map[string]any{"action": "answer", "item": crossKey, "context": decision})
	if got := f.serve(f.request(string(payload))); got.Code != http.StatusConflict {
		t.Errorf("cross-session answer response = %d, want %d: %s", got.Code, http.StatusConflict, got.Body.String())
	}
	for _, entry := range auditEntries(t, f, f.rootDir, "asker") {
		if entry.Kind == format.KindDecision && entry.Context["event"] == reviewaudit.DecisionEvent {
			t.Errorf("cross-session answer was recorded: %+v", entry)
		}
	}
}

// Review #2168: audit context without its label stays an ordinary question.
func TestOwnerAuditContextRequiresLabel(t *testing.T) {
	t.Parallel()
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "owner_audit", func(f *answerFixture) {
		document := ownerAuditTestDocument()
		document.Batch.ReviewedEvent = f.reviewedEvent
		document = board.NewOwnerAuditQuestion(document.Batch)
		contextJSON, _ := json.Marshal(document.Context)
		f.run("send", "--from-session", "source", "--session", "owner", "--me", "asker", "--to", "user", "--kind", "question", "--subject", "Unlabeled audit context", "--body", "Answer as a plain question.", "--thread", "publish", "--context", string(contextJSON), "--json")
	})
	page := httptest.NewRecorder()
	f.handler.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "http://"+actionHost+"/read/", nil))
	body := page.Body.String()
	if !strings.Contains(body, "Unlabeled audit context") || strings.Count(body, "data-owner-audit data-reviewed-event") != 1 {
		t.Fatalf("unlabeled context rendered as an audit: title=%t cards=%d", strings.Contains(body, "Unlabeled audit context"), strings.Count(body, "data-owner-audit data-reviewed-event"))
	}
}
