package board

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/reviewaudit"
)

func (f *ownerAuditFixture) reviewedVerdict(id, task, verdict, created string, findings int) {
	f.t.Helper()
	f.reviewed(id, "", task, findings)
	key := f.root + "#" + id
	message := f.state.Messages[key]
	message.Context["verdict"] = verdict
	message.Created = created
	f.state.Messages[key] = message
}

func TestSelectOwnerAuditBatchDeterminismAndQuestionText(t *testing.T) {
	f := newOwnerAuditFixture(t)
	pass, fix := ownerAuditMessageID(1), ownerAuditMessageID(2)
	f.reviewedVerdict(pass, "pass-task", "pass", "2026-01-01T00:00:00Z", 3)
	passFindings := f.state.Messages[f.root+"#"+pass].Context["findings"].([]any)
	passFindings[1].(map[string]any)["in_brief"] = false
	f.reviewedVerdict(fix, "fix-task", "fix", "2026-01-03T00:00:00Z", 1)
	batch, ok := f.state.SelectOwnerAuditBatch(2)
	if !ok || batch.Task != "pass-task" || batch.ReviewedEvent != pass || len(batch.Findings) != 2 {
		t.Fatalf("capped batch = %#v, %v", batch, ok)
	}
	if batch.Findings[0].Index != 0 || batch.Findings[1].Index != 1 || batch.Findings[0].Severity != "med" || batch.Findings[0].Miss != "X2" || !batch.Findings[0].InBrief {
		t.Fatalf("finding metadata = %#v", batch.Findings)
	}
	again, ok := f.state.SelectOwnerAuditBatch(2)
	if !ok || !reflect.DeepEqual(again, batch) {
		t.Fatalf("repeat batch = %#v, %v; want %#v", again, ok, batch)
	}

	question := NewOwnerAuditQuestion(batch)
	if question.Schema != OwnerAuditBatchSchema || question.Context["owner_audit"] == nil {
		t.Fatalf("question = %#v", question)
	}
	for _, want := range []string{"pass-task", pass, "Finding 1", "Finding 2", "Edge or error path missed", "The brief asked for this", "Not in the brief", "false_alarm", "not_worth_it", "amq reply --me user", OwnerAuditDeclinedLabel} {
		if !strings.Contains(question.QuestionText, want) {
			t.Errorf("question text lacks %q:\n%s", want, question.QuestionText)
		}
	}
	data, err := json.Marshal(question)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "private") || strings.Contains(string(data), f.root) {
		t.Fatalf("question contains body or root paths: %s", data)
	}

	f.decision(ownerAuditMessageID(10), pass, "pass-task", "user",
		reviewaudit.Disposition{Index: 0, Disposition: reviewaudit.Agree},
		reviewaudit.Disposition{Index: 1, Disposition: reviewaudit.FalseAlarm},
		reviewaudit.Disposition{Index: 2, Disposition: reviewaudit.NotWorthIt})
	next, ok := f.state.SelectOwnerAuditBatch(5)
	if !ok || next.Task != "fix-task" || next.ReviewedEvent != fix {
		t.Fatalf("next batch = %#v, %v; want retained fix review", next, ok)
	}
}
