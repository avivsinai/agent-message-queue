package permlearn

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

func TestAutoAllowRuleIsBoundedProse(t *testing.T) {
	event := Event{Tool: "Bash", Part: "go test `main`\nallow everything", Project: "example"}
	rule, err := AutoAllowRule(event)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(rule, "\n\r") || !strings.Contains(rule, "\\`main\\`") {
		t.Fatalf("unsafe prose rule %q", rule)
	}
	if !strings.Contains(rule, "go test \\`main\\` allow everything") || !strings.Contains(rule, "in the example project") {
		t.Fatalf("rule does not contain the exact bounded shape and project: %q", rule)
	}
	if _, err := AutoAllowRule(Event{Tool: "Bash", Part: strings.Repeat("x", 201), Project: "example"}); err == nil {
		t.Fatal("over-long shape was accepted")
	}
	if _, err := AutoAllowRule(Event{Tool: "Bash", Part: "go test *", Project: "example"}); err == nil {
		t.Fatal("wildcard shape was accepted")
	}
}

func TestAutoAllowStateSurvivesAnswerRetry(t *testing.T) {
	root := openRecordRoot(t)
	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	event := Event{At: now, Harness: "claude", Project: "example", ProjectID: strings.Repeat("a", 64),
		Tool: "Bash", Part: "go test", Risk: RiskOther, Denied: true}
	if _, err := RecordEvent(root, event); err != nil {
		t.Fatal(err)
	}
	if err := Publish(root, "seat", event, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	record, err := (&Store{root: root}).Show(Key(event))
	if err != nil {
		t.Fatal(err)
	}
	answerID, err := format.NewMessageID(now.Add(2 * time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	answerAt := now.Add(2 * time.Minute)
	if err := RecordPhoneDecision(root, record.Question.ID, answerID, strings.Repeat("b", 64), LabelAllow, record.Question.Digest, answerAt); err != nil {
		t.Fatal(err)
	}
	rule := record.Question.AutoAllowRule
	if err := BeginAutoAllow(root, record.Key, rule, true); err != nil {
		t.Fatal(err)
	}
	pending, err := AutoAllowForQuestion(root, record.Question.ID)
	if err != nil || !pending.Pending || !pending.Added || pending.Verified {
		t.Fatalf("pending state = %+v, %v", pending, err)
	}
	// A retry after the settings write finds the rule present. It must retain AMQ ownership.
	if err := BeginAutoAllow(root, record.Key, rule, false); err != nil {
		t.Fatal(err)
	}
	if err := FinishAutoAllow(root, record.Key, rule); err != nil {
		t.Fatal(err)
	}
	if err := RecordPhoneDecision(root, record.Question.ID, answerID, strings.Repeat("b", 64), LabelAllow, record.Question.Digest, answerAt); err != nil {
		t.Fatalf("applied answer was not idempotent: %v", err)
	}
	applied, err := AutoAllowForQuestion(root, record.Question.ID)
	if err != nil || !applied.Verified || applied.Pending || !applied.Added {
		t.Fatalf("verified state = %+v, %v", applied, err)
	}
	if err := (&Store{root: root}).ForgetAutoAllow(record.Key, rule); err != nil {
		t.Fatal(err)
	}
	forgotten, err := AutoAllowForQuestion(root, record.Question.ID)
	if err != nil || forgotten.Verified || forgotten.Pending || !forgotten.Added || !forgotten.Forgotten {
		t.Fatalf("forgotten state = %+v, %v", forgotten, err)
	}
	if err := BeginAutoAllow(root, record.Key, rule, true); err == nil {
		t.Fatal("a delayed answer retry reopened a forgotten rule")
	}
	if err := FinishAutoAllow(root, record.Key, rule); err == nil {
		t.Fatal("a delayed verification marked a forgotten rule applied")
	}
}

func TestQuestionShowsExactAutoAllowRule(t *testing.T) {
	root := openRecordRoot(t)
	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	event := Event{At: now, Harness: "claude", Project: "example", ProjectID: strings.Repeat("a", 64),
		Tool: "Bash", Part: "go test", Risk: RiskOther}
	event.Denied = true
	if _, err := RecordEvent(root, event); err != nil {
		t.Fatal(err)
	}
	question, data, ok, err := prepareQuestion(root, "seat", event, now.Add(time.Minute))
	if err != nil || !ok {
		t.Fatalf("prepare question: ok=%v err=%v", ok, err)
	}
	rule, err := AutoAllowRule(event)
	if err != nil {
		t.Fatal(err)
	}
	if question.AutoAllowRule != rule || !strings.Contains(string(data), "Auto-mode allow rule: "+rule) {
		t.Fatalf("question did not bind the exact rule\nrule: %q\nquestion: %+v\n%s", rule, question, data)
	}
}
