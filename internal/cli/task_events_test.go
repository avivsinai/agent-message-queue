package cli

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const taskEventSHA = "0123456789abcdef0123456789abcdef01234567"

func taskEventContext(t *testing.T, raw string) map[string]any {
	t.Helper()
	var context map[string]any
	if err := json.Unmarshal([]byte(raw), &context); err != nil {
		t.Fatal(err)
	}
	return context
}

func TestValidateTaskEvent(t *testing.T) {
	validDelivered := `{"event":"delivered","task":"demo-1","sha":"` + taskEventSHA + `","size":"S"}`
	validReviewed := `{"event":"reviewed","task":"demo-1","verdict":"fix","round":1,"findings":[{"sev":"high","miss":"X1","in_brief":true}],"false_done":false}`
	validAudited := `{"event":"audited","task":"demo-1","findings":[],"agrees_with_lead":true}`
	tests := []struct {
		name    string
		labels  []string
		context string
		want    string
	}{
		{name: "delivered", context: validDelivered},
		{name: "reviewed", context: validReviewed},
		{name: "audited", context: validAudited},
		{name: "unknown event is untouched", context: `{"event":"future","task":17,"other":null}`},
		{name: "no task label is untouched", labels: []string{"status"}, context: `{"event":"delivered","task":17}`},
		{name: "label and context task differ", context: validDelivered, labels: []string{"task:demo-2"}, want: "context.task"},
		{name: "task label needs an id", labels: []string{"task:"}, context: validDelivered, want: "--labels"},
		{name: "escape label needs an id", labels: []string{"task:demo-1", "fix-of:"}, context: validDelivered, want: "--labels"},
		{name: "one task label only", labels: []string{"task:demo-1", "task:demo-2"}, context: validDelivered, want: "--labels"},
		{name: "known event rejects an extra field", context: strings.Replace(validDelivered, `,"size"`, `,"extra":true,"size"`, 1), want: "context.extra"},
		{name: "delivered needs a full commit", context: strings.Replace(validDelivered, taskEventSHA, "0123456", 1), want: "context.sha"},
		{name: "delivered size", context: strings.Replace(validDelivered, `"S"`, `"XS"`, 1), want: "context.size"},
		{name: "task id syntax", context: strings.Replace(validDelivered, `"demo-1"`, `"not a task"`, 1), want: "context.task"},
		{name: "reviewed verdict", context: strings.Replace(validReviewed, `"fix"`, `"retry"`, 1), want: "context.verdict"},
		{name: "reviewed round is positive", context: strings.Replace(validReviewed, `"round":1`, `"round":0`, 1), want: "context.round"},
		{name: "reviewed round is an integer", context: strings.Replace(validReviewed, `"round":1`, `"round":1.5`, 1), want: "context.round"},
		{name: "reviewed false done is boolean", context: strings.Replace(validReviewed, `"false_done":false`, `"false_done":"no"`, 1), want: "context.false_done"},
		{name: "reviewed findings are a list", context: strings.Replace(validReviewed, `"findings":[{"sev":"high","miss":"X1","in_brief":true}]`, `"findings":null`, 1), want: "context.findings"},
		{name: "finding severity", context: strings.Replace(validReviewed, `"high"`, `"critical"`, 1), want: "context.findings[0].sev"},
		{name: "finding miss", context: strings.Replace(validReviewed, `"X1"`, `"X9"`, 1), want: "context.findings[0].miss"},
		{name: "finding in brief is boolean", context: strings.Replace(validReviewed, `"in_brief":true`, `"in_brief":"yes"`, 1), want: "context.findings[0].in_brief"},
		{name: "audited agreement is boolean", context: strings.Replace(validAudited, `"agrees_with_lead":true`, `"agrees_with_lead":"yes"`, 1), want: "context.agrees_with_lead"},
		{name: "audited uses the same findings", context: strings.Replace(validAudited, `"findings":[]`, `"findings":[{"sev":"med","miss":"X2","in_brief":false,"extra":1}]`, 1), want: "context.findings[0].extra"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			labels := test.labels
			if labels == nil {
				labels = []string{"task:demo-1"}
			}
			err := validateTaskEvent(taskEventContext(t, test.context), labels)
			if test.want == "" {
				if err != nil {
					t.Fatalf("valid event refused: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want text %q", err, test.want)
			}
		})
	}
}

func TestSendDeliversTypedTaskEvent(t *testing.T) {
	root := t.TempDir()
	for _, agent := range []string{"alice", "bob"} {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			t.Fatal(err)
		}
	}
	configureSendTestRoot(t, root, "alice", "bob")
	result := runSendJSONForTest(t,
		"--root", root, "--me", "alice", "--to", "bob", "--kind", "status",
		"--labels", "task:demo-1,fix-of:demo-0",
		"--context", `{"event":"delivered","task":"demo-1","sha":"`+taskEventSHA+`","size":"M"}`,
		"--subject", "demo result", "--body", "Implemented and checked.", "--json")
	id := result["id"].(string)
	message, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, "bob"), id+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if message.Header.Context["event"] != "delivered" || message.Header.Context["task"] != "demo-1" || message.Header.Context["sha"] != taskEventSHA {
		t.Fatalf("delivered context = %+v", message.Header.Context)
	}
	if len(message.Header.Labels) != 2 || message.Header.Labels[0] != "task:demo-1" || message.Header.Labels[1] != "fix-of:demo-0" {
		t.Fatalf("delivered labels = %v", message.Header.Labels)
	}
}
