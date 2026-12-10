package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/reviewaudit"
)

func ownerAuditTestDocument() board.OwnerAuditQuestion {
	return board.NewOwnerAuditQuestion(board.OwnerAuditBatch{Version: 1, Task: "demo-1", ReviewedEvent: "2026-01-02T03-04-05.006Z_pid123_abcd1234", Findings: []board.OwnerAuditBatchFinding{
		{Index: 0, Severity: "high", Miss: "X1", InBrief: true},
		{Index: 1, Severity: "med", Miss: "X2", InBrief: false},
	}})
}

func ownerAuditTestDecisionContext() map[string]any {
	return map[string]any{"event": reviewaudit.DecisionEvent, "version": 1, "task": "demo-1", "reviewed_event": "2026-01-02T03-04-05.006Z_pid123_abcd1234", "dispositions": []any{
		map[string]any{"index": 0, "disposition": reviewaudit.Agree},
		map[string]any{"index": 1, "disposition": reviewaudit.FalseAlarm},
	}}
}

func TestOwnerAuditBrowserAnswerIsOneTypedDecision(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "owner_audit")
	payload, _ := json.Marshal(map[string]any{"action": "answer", "item": "$ITEM", "context": ownerAuditTestDecisionContext()})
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
		if err != nil || decision.Task != "demo-1" || decision.ReviewedEvent != "2026-01-02T03-04-05.006Z_pid123_abcd1234" || len(decision.Dispositions) != 2 {
			t.Fatalf("decision = %#v, %v", decision, err)
		}
		if !slices.Contains(entry.Labels, "done") || decision.Dispositions[0].Disposition != reviewaudit.Agree || decision.Dispositions[1].Disposition != reviewaudit.FalseAlarm {
			t.Fatalf("decision dispositions = %#v, labels=%v", decision.Dispositions, entry.Labels)
		}
	}
	if matches != 1 {
		t.Fatalf("owner decisions = %d, want one", matches)
	}
}

func TestOwnerAuditDeclineClosesWithTypedLabels(t *testing.T) {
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
	for _, tc := range []struct {
		name        string
		disposition string
		context     map[string]any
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

func TestOwnerAuditHTMLHasOneChoiceGroupPerFinding(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "owner_audit")
	page := httptest.NewRecorder()
	f.handler.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "http://"+actionHost+"/read/", nil))
	body := page.Body.String()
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
	if !strings.Contains(body, "high / X1") || !strings.Contains(body, "med / X2") {
		t.Fatalf("audit metadata missing:\n%s", body)
	}
}

func TestOwnerAuditRejectsDuplicateFindingKeys(t *testing.T) {
	f := newAnswerFixtureMode(t, buildAnswerCLI(t), "", false, false, "owner_audit")
	raw := `{"action":"answer","item":"$ITEM","context":{"event":"review_disposition","version":1,"task":"job","reviewed_event":"event","dispositions":[{"index":0,"index":1,"disposition":"agree"},{"index":1,"disposition":"false_alarm"}]}}`
	if got := f.serve(f.request(raw)); got.Code != http.StatusBadRequest {
		t.Fatalf("duplicate finding key response = %d, want 400", got.Code)
	}
}
