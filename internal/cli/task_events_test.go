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
	validDelivered := `{"event":"delivered","task":"demo-1","sha":"` + taskEventSHA + `","size":"S","merged_at":"2026-12-30T12:00:00Z"}`
	validReviewed := `{"event":"reviewed","task":"demo-1","verdict":"fix","round":1,"findings":[{"sev":"high","miss":"X1","in_brief":true}],"false_done":false}`
	validBriefChanged := `{"event":"reviewed","task":"demo-1","verdict":"fix","round":1,"findings":[],"false_done":false,"brief_changed":"change-message"}`
	validAudited := `{"event":"audited","task":"demo-1","findings":[],"agrees_with_lead":true}`
	withSummary := func(summary string) string {
		quoted, _ := json.Marshal(summary)
		return strings.Replace(validReviewed, `"in_brief":true`, `"in_brief":true,"summary":`+string(quoted), 1)
	}
	tests := []struct {
		name    string
		labels  []string
		context string
		want    string
	}{
		{name: "delivered", context: validDelivered},
		{name: "reviewed without an optional finding summary", context: validReviewed},
		{name: "brief change round", context: validBriefChanged},
		{name: "brief change rejects true", context: strings.Replace(validBriefChanged, `"brief_changed":"change-message"`, `"brief_changed":true`, 1), want: "context.brief_changed"},
		{name: "brief change rejects false", context: strings.Replace(validBriefChanged, `"brief_changed":"change-message"`, `"brief_changed":false`, 1), want: "context.brief_changed"},
		{name: "brief change rejects an empty reference", context: strings.Replace(validBriefChanged, `"brief_changed":"change-message"`, `"brief_changed":""`, 1), want: "context.brief_changed"},
		{name: "brief change rejects a non-string reference", context: strings.Replace(validBriefChanged, `"brief_changed":"change-message"`, `"brief_changed":17`, 1), want: "context.brief_changed"},
		{name: "brief change rejects null", context: strings.Replace(validBriefChanged, `"brief_changed":"change-message"`, `"brief_changed":null`, 1), want: "context.brief_changed"},
		{name: "brief change requires fix", context: strings.Replace(validBriefChanged, `"fix"`, `"pass"`, 1), want: "context.brief_changed"},
		{name: "brief change requires no findings", context: strings.Replace(validBriefChanged, `"findings":[]`, `"findings":[{"sev":"high","miss":"X1","in_brief":true}]`, 1), want: "context.brief_changed"},
		{name: "brief change requires false done false", context: strings.Replace(validBriefChanged, `"false_done":false`, `"false_done":true`, 1), want: "context.brief_changed"},
		{name: "audited", context: validAudited},
		{name: "audit agreement can be unknown", context: strings.Replace(validAudited, `"agrees_with_lead":true`, `"agrees_with_lead":null`, 1)},
		{name: "pass can retain a high finding", context: strings.Replace(validReviewed, `"fix"`, `"pass"`, 1)},
		{name: "takeover can be the first review", context: strings.Replace(validReviewed, `"fix"`, `"takeover"`, 1)},
		{name: "unknown event is untouched", context: `{"event":"future","task":17,"other":null}`},
		{name: "no task label is untouched", labels: []string{"status"}, context: `{"event":"delivered","task":17}`},
		{name: "label and context task differ", context: validDelivered, labels: []string{"task:demo-2"}, want: "context.task"},
		{name: "task label needs an id", labels: []string{"task:"}, context: validDelivered, want: "--labels"},
		{name: "escape label needs an id", labels: []string{"task:demo-1", "fix-of:"}, context: validDelivered, want: "--labels"},
		{name: "one task label only", labels: []string{"task:demo-1", "task:demo-2"}, context: validDelivered, want: "--labels"},
		{name: "a later event version can add fields", context: strings.Replace(validDelivered, `,"size"`, `,"extra":true,"size"`, 1)},
		{name: "delivered needs a full commit", context: strings.Replace(validDelivered, taskEventSHA, "0123456", 1), want: "context.sha"},
		{name: "delivered size", context: strings.Replace(validDelivered, `"S"`, `"XS"`, 1), want: "context.size"},
		{name: "delivered seat is a handle", context: strings.Replace(validDelivered, `"size"`, `"seat":"Bad Seat","size"`, 1), want: "context.seat"},
		{name: "task id syntax", context: strings.Replace(validDelivered, `"demo-1"`, `"not a task"`, 1), want: "context.task"},
		{name: "reviewed verdict", context: strings.Replace(validReviewed, `"fix"`, `"retry"`, 1), want: "context.verdict"},
		{name: "reviewed round is positive", context: strings.Replace(validReviewed, `"round":1`, `"round":0`, 1), want: "context.round"},
		{name: "reviewed round is an integer", context: strings.Replace(validReviewed, `"round":1`, `"round":1.5`, 1), want: "context.round"},
		{name: "reviewed false done is boolean", context: strings.Replace(validReviewed, `"false_done":false`, `"false_done":"no"`, 1), want: "context.false_done"},
		{name: "reviewed findings are a list", context: strings.Replace(validReviewed, `"findings":[{"sev":"high","miss":"X1","in_brief":true}]`, `"findings":null`, 1), want: "context.findings"},
		{name: "finding severity", context: strings.Replace(validReviewed, `"high"`, `"critical"`, 1), want: "context.findings[0].sev"},
		{name: "finding miss", context: strings.Replace(validReviewed, `"X1"`, `"X9"`, 1), want: "context.findings[0].miss"},
		{name: "finding in brief is boolean", context: strings.Replace(validReviewed, `"in_brief":true`, `"in_brief":"yes"`, 1), want: "context.findings[0].in_brief"},
		{name: "audited agreement is boolean or null", context: strings.Replace(validAudited, `"agrees_with_lead":true`, `"agrees_with_lead":"yes"`, 1), want: "context.agrees_with_lead"},
		{name: "a later finding version can add fields", context: strings.Replace(validAudited, `"findings":[]`, `"findings":[{"sev":"med","miss":"X2","in_brief":false,"extra":1}]`, 1)},
		{name: "optional finding summary", context: withSummary("The error path is untested.")},
		{name: "finding summary allows 120 Unicode code points", context: withSummary(strings.Repeat("א", 120))},
		{name: "finding summary over 120 code points", context: withSummary(strings.Repeat("x", 121)), want: "context.findings[0].summary"},
		{name: "finding summary control", context: withSummary("first line\nsecond line"), want: "control character"},
		{name: "finding summary bidi", context: withSummary("left \u202eright"), want: "bidi"},
		{name: "finding summary is not a type", context: strings.Replace(withSummary("text"), `"text"`, `null`, 1), want: "context.findings[0].summary"},
		{name: "finding summary is trimmed", context: withSummary(" leading"), want: "white space"},
		{name: "finding summary is not code markup", context: withSummary("Use `read` here"), want: "code markup"},
		{name: "finding summary has a Unix path", context: withSummary("Inspect /srv/work/task/finding for failures."), want: "absolute file path"},
		{name: "finding summary has a home-relative path", context: withSummary("Inspect ~/src/task/finding for failures."), want: "absolute file path"},
		{name: "finding summary has a Windows path", context: withSummary(`Inspect C:\work\file for failures.`), want: "absolute file path"},
		{name: "finding summary trims path parentheses", context: withSummary("Inspect (/srv/work/task/finding) before editing."), want: "absolute file path"},
		{name: "finding summary trims path quotes", context: withSummary(`Inspect "/srv/work/task/finding", before editing.`), want: "absolute file path"},
		{name: "audited summary remains a forward-compatible extra member", context: strings.Replace(validAudited, `"findings":[]`, `"findings":[{"sev":"high","miss":"X1","in_brief":true,"summary":null}]`, 1)},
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
		"--notify", "passive",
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

func TestReplyDeliversTypedTaskEventWithNullableAudit(t *testing.T) {
	root := t.TempDir()
	for _, agent := range []string{"alice", "bob"} {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			t.Fatal(err)
		}
	}
	configureSendTestRoot(t, root, "alice", "bob")
	opener := runSendJSONForTest(t, "--root", root, "--me", "alice", "--to", "bob", "--kind", "todo", "--body", "Review the change.", "--json")["id"].(string)

	err := runReply([]string{"--root", root, "--me", "bob", "--id", opener,
		"--notify", "passive",
		"--labels", "task:demo-1", "--context", `{"event":"delivered","task":"demo-1","sha":"short","size":"S"}`,
		"--body", "Invalid result.", "--json"})
	if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "context.sha") {
		t.Fatalf("invalid reply error = %v (exit %d)", err, GetExitCode(err))
	}

	stdout, stderr, err := captureEnvOutput(t, func() error {
		return runReply([]string{"--root", root, "--me", "bob", "--id", opener,
			"--notify", "passive",
			"--labels", "task:demo-1",
			"--context", `{"event":"audited","task":"demo-1","findings":[],"agrees_with_lead":null,"future":"kept"}`,
			"--body", "The diff is unavailable.", "--json"})
	})
	if err != nil {
		t.Fatalf("valid reply: %v (stderr %s)", err, stderr)
	}
	var result struct{ ID string }
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("reply output: %v (%s)", err, stdout)
	}
	message, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, "alice"), result.ID+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if message.Header.Context["agrees_with_lead"] != nil || message.Header.Context["future"] != "kept" {
		t.Fatalf("reply context = %+v", message.Header.Context)
	}
}

func TestSendDeliversOwnerReviewDisposition(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	root := t.TempDir()
	for _, agent := range []string{"user", "lead"} {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			t.Fatal(err)
		}
	}
	configureSendTestRoot(t, root, "user", "lead")
	context := `{"event":"review_disposition","version":1,"task":"demo-1","reviewed_event":"2026-01-02T03-04-05.006Z_pid123_abcd1234","dispositions":[{"index":0,"disposition":"agree"}]}`
	result := runSendJSONForTest(t, "--root", root, "--me", "user", "--to", "lead", "--kind", "decision", "--context", context,
		"--subject", "Review finding disposition", "--body", "Owner decision.", "--json")
	id := result["id"].(string)
	message, err := format.ReadMessageFile(filepath.Join(root, "agents", "user", "outbox", "sent", id+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if message.Header.Kind != format.KindDecision || message.Header.From != "user" || message.Header.Context["event"] != "review_disposition" {
		t.Fatalf("owner decision = %+v", message.Header)
	}
}

func TestReviewDispositionCLIRefusesAgentsAndOtherKinds(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	root := t.TempDir()
	for _, agent := range []string{"user", "lead"} {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			t.Fatal(err)
		}
	}
	configureSendTestRoot(t, root, "user", "lead")
	opener := runSendJSONForTest(t, "--root", root, "--me", "lead", "--to", "user", "--kind", "todo", "--body", "Review task", "--json")["id"].(string)
	context := `{"event":"review_disposition","version":1,"task":"demo-1","reviewed_event":"2026-01-02T03-04-05.006Z_pid123_abcd1234","dispositions":[{"index":0,"disposition":"agree"}]}`
	for _, tc := range []struct {
		name string
		run  func() error
	}{
		{"send agent", func() error {
			return runSend([]string{"--root", root, "--me", "lead", "--to", "user", "--kind", "decision", "--context", context, "--body", "Agent copy"})
		}},
		{"send other kind", func() error {
			return runSend([]string{"--root", root, "--me", "user", "--to", "lead", "--kind", "answer", "--context", context, "--body", "Not a decision"})
		}},
		{"reply agent", func() error {
			return runReply([]string{"--root", root, "--me", "lead", "--id", opener, "--kind", "decision", "--context", context, "--body", "Agent copy"})
		}},
		{"reply other kind", func() error {
			return runReply([]string{"--root", root, "--me", "user", "--id", opener, "--kind", "answer", "--context", context, "--body", "Not a decision"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.run(); GetExitCode(err) != ExitUsage {
				t.Fatalf("error = %v (exit %d), want usage refusal", err, GetExitCode(err))
			}
			assertNoOwnerOutboxMessages(t, root)
		})
	}
}

func TestReviewDispositionRequiresOwnerTerminalForSendAndReply(t *testing.T) {
	for _, marker := range ownerProofAgentMarkers() {
		t.Run(marker, func(t *testing.T) {
			setOptionalEnv(t, envMe, "", false)
			t.Setenv("CLAUDE_CODE_SESSION_ID", "")
			t.Setenv("CLAUDE_CODE_HOST_SESSION_ID", "")
			t.Setenv("CODEX_THREAD_ID", "")
			t.Setenv(marker, "agent-session")
			root := t.TempDir()
			for _, agent := range []string{"user", "lead"} {
				if err := fsq.EnsureAgentDirs(root, agent); err != nil {
					t.Fatal(err)
				}
			}
			configureSendTestRoot(t, root, "user", "lead")
			opener := runSendJSONForTest(t, "--root", root, "--me", "lead", "--to", "user", "--kind", "todo", "--body", "Review task", "--json")["id"].(string)
			context := `{"event":"review_disposition","version":1,"task":"demo-1","reviewed_event":"2026-01-02T03-04-05.006Z_pid123_abcd1234","dispositions":[{"index":0,"disposition":"agree"}]}`
			for _, run := range []func() error{
				func() error {
					return runSend([]string{"--root", root, "--me", "user", "--to", "lead", "--kind", "decision", "--context", context, "--body", "Owner decision"})
				},
				func() error {
					return runReply([]string{"--root", root, "--me", "user", "--id", opener, "--kind", "decision", "--context", context, "--body", "Owner decision"})
				},
			} {
				if err := run(); GetExitCode(err) != ExitContextMismatch {
					t.Fatalf("agent-session error = %v (exit %d), want context mismatch", err, GetExitCode(err))
				}
				assertNoOwnerOutboxMessages(t, root)
			}
		})
	}
}
