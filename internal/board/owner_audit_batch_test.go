package board

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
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
	source := f.state.Messages[f.root+"#"+pass]
	source.Session = "source"
	source.EvidenceHash = "pass-evidence"
	source.Copies = []MessageCopy{{Root: f.root + "/owner", Session: "owner"}}
	f.state.Messages[source.Key] = source
	f.state.Input.Results = []NamedResult{{Name: "amq", Result: Result{Roster: []RosterEntry{{Session: "source", Handle: "lead", Role: "lead"}, {Session: "", Handle: "lead", Role: "lead"}}}}}
	passFindings := f.state.Messages[f.root+"#"+pass].Context["findings"].([]any)
	passFindings[0].(map[string]any)["summary"] = "The failed read path is untested."
	passFindings[1].(map[string]any)["in_brief"] = false
	f.reviewedVerdict(fix, "fix-task", "fix", "2026-01-03T00:00:00Z", 1)
	batch, ok := f.state.SelectOwnerAuditBatch(2)
	if !ok || batch.Task != "pass-task" || batch.ReviewedEvent != pass || len(batch.Findings) != 2 {
		t.Fatalf("capped batch = %#v, %v", batch, ok)
	}
	if batch.Findings[0].Index != 0 || batch.Findings[1].Index != 1 || batch.Findings[0].Severity != "med" || batch.Findings[0].Miss != "X2" || !batch.Findings[0].InBrief || batch.Findings[0].Summary != "The failed read path is untested." || batch.Findings[1].Summary != "" {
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
	parsed, ok := ParseOwnerAuditBatch(question.Context)
	if !ok || !reflect.DeepEqual(parsed.Findings, batch.Findings) {
		t.Fatalf("summary round trip = %#v, %v; want %#v", parsed.Findings, ok, batch.Findings)
	}
	questionMessage := Message{Namespace: "base", Root: batch.root, Session: batch.Session, Kind: format.KindQuestion, From: "lead", Labels: []string{OwnerAuditLabel}, Context: question.Context}
	bound, ok := parseOwnerAuditQuestion(questionMessage)
	if !ok || bound.root != batch.root || !isOwnerAuditQuestion(questionMessage) {
		t.Fatalf("valid owner question did not bind its session: %#v, %t", bound, ok)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*Message)
	}{
		{name: "unlabeled", mutate: func(message *Message) { message.Labels = nil }},
		{name: "wrong kind", mutate: func(message *Message) { message.Kind = format.KindStatus }},
		{name: "wrong session", mutate: func(message *Message) { message.Session = "other" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			message := questionMessage
			tc.mutate(&message)
			if isOwnerAuditQuestion(message) {
				t.Fatal("invalid owner-audit question was recognized")
			}
		})
	}
	for _, tc := range []struct {
		name        string
		from        string
		fromProject string
		roster      []RosterEntry
		want        bool
	}{
		{name: "unique lead", from: "lead", roster: []RosterEntry{{Session: "source", Handle: "lead", Role: "lead"}}, want: true},
		{name: "coder sender", from: "worker", roster: []RosterEntry{{Session: "source", Handle: "lead", Role: "lead"}, {Session: "source", Handle: "worker", Role: "coder"}}},
		{name: "peer sender", from: "lead", fromProject: "peer", roster: []RosterEntry{{Session: "source", Handle: "lead", Role: "lead"}}},
		{name: "ambiguous leads", from: "lead", roster: []RosterEntry{{Session: "source", Handle: "lead", Role: "lead"}, {Session: "source", Handle: "second", Role: "lead"}}},
		{name: "no lead", from: "lead", roster: []RosterEntry{{Session: "source", Handle: "lead", Role: "coder"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := f.state
			state.Input.Results = []NamedResult{{Name: "amq", Result: Result{Roster: tc.roster}}}
			message := questionMessage
			message.From, message.FromProject = tc.from, tc.fromProject
			_, authorized := state.authorizedOwnerAuditQuestion(message)
			if authorized != tc.want {
				t.Fatalf("authorized = %t, want %t", authorized, tc.want)
			}
		})
	}
	withoutSession := batch.Context()
	delete(withoutSession["owner_audit"].(map[string]any), "session")
	if _, ok := ParseOwnerAuditBatch(withoutSession); ok {
		t.Fatal("a batch without its source session was accepted")
	}
	fields := question.Context["owner_audit"].(map[string]any)["findings"].([]any)
	if fields[0].(map[string]any)["summary"] != "The failed read path is untested." {
		t.Fatalf("summary not retained in question context: %#v", fields[0])
	}
	if _, present := fields[1].(map[string]any)["summary"]; present {
		t.Fatal("a missing summary must stay absent, rather than become an empty placeholder")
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
	var published map[string]any
	if err := json.Unmarshal(data, &published); err != nil {
		t.Fatal(err)
	}
	if got := published["subject"]; got != "Audit 2 review findings for pass-task" {
		t.Errorf("published subject = %v; want Audit 2 review findings for pass-task", got)
	}
	if got := published["batch"].(map[string]any)["session"]; got != "source" {
		t.Errorf("published session = %v; want source", got)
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

func TestOwnerAuditOnlyOwnerDecisionsConsumeFindings(t *testing.T) {
	f := newOwnerAuditFixture(t)
	eventID := ownerAuditMessageID(1)
	f.reviewedVerdict(eventID, "demo-1", "pass", "2026-01-01T00:00:00Z", 1)
	f.state.Input.Results = []NamedResult{{Result: Result{Roster: []RosterEntry{{Session: "", Handle: "lead", Role: "lead"}}}}}
	if batch, ok := f.state.SelectOwnerAuditBatch(1); !ok || batch.ReviewedEvent != eventID {
		t.Fatalf("fixture has no selectable finding: %#v, %v", batch, ok)
	}
	f.decision(ownerAuditMessageID(90), eventID, "demo-1", "agent", reviewaudit.Disposition{Index: 0, Disposition: reviewaudit.Agree})
	batch, ok := f.state.SelectOwnerAuditBatch(1)
	if !ok || batch.ReviewedEvent != eventID {
		t.Fatalf("non-owner disposition consumed the finding: batch=%#v ok=%v", batch, ok)
	}
	f.decision(ownerAuditMessageID(91), eventID, "demo-1", "user", reviewaudit.Disposition{Index: 0, Disposition: reviewaudit.Agree})
	if batch, ok := f.state.SelectOwnerAuditBatch(1); ok {
		t.Fatalf("valid owner decision left the finding selectable: %#v", batch)
	}
}

func TestOwnerAuditLegacyBatchWithoutSessionSuppressesDuplicate(t *testing.T) {
	for _, tc := range []struct {
		name    string
		message func(root string, batch OwnerAuditBatch) Message
	}{
		{name: "retained base question", message: func(root string, batch OwnerAuditBatch) Message {
			return Message{Namespace: root, Root: root, Session: "", Context: batch.Context()}
		}},
		{name: "missing root evidence", message: func(root string, batch OwnerAuditBatch) Message {
			return Message{Namespace: root, Session: "missing", Context: batch.Context()}
		}},
		{name: "ambiguous root evidence", message: func(root string, batch OwnerAuditBatch) Message {
			return Message{Namespace: root, Root: "/alpha-one", Session: "alpha", Context: batch.Context(), Copies: []MessageCopy{{Root: "/alpha-one", Session: "alpha"}, {Root: "/alpha-two", Session: "alpha"}}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOwnerAuditFixture(t)
			f.state.Input.Results = []NamedResult{{Name: "amq-history", Result: Result{Status: StatusOK, Roster: []RosterEntry{{Session: "", Handle: "lead", Role: "lead"}}}}}
			f.reviewedVerdict(ownerAuditMessageID(1), "demo-1", "pass", "2026-01-01T00:00:00Z", 1)
			batch, ok := f.state.SelectOwnerAuditBatch(1)
			if !ok {
				t.Fatal("fixture has no owner-audit batch")
			}
			question := tc.message(f.root, batch)
			delete(question.Context["owner_audit"].(map[string]any), "session")
			now := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
			question.Key, question.ID, question.Thread = f.root+"#legacy-batch", "legacy-batch", "owner-audit"
			question.From, question.To, question.Kind = "lead", []string{"user"}, "question"
			question.Created, question.Labels = now.Add(-time.Hour).Format(time.RFC3339), []string{OwnerAuditLabel}
			f.state.Messages[question.Key] = question
			cfg := DefaultConfig()
			cfg.OwnerAudit.Enabled = true
			decision, proposed := f.state.OwnerAuditGate(cfg, now)
			if decision.Due || decision.Reason != "open_batch" || proposed.ReviewedEvent != "" {
				t.Fatalf("legacy open batch did not suppress a duplicate: decision=%+v proposed=%#v", decision, proposed)
			}
		})
	}
}

func TestOwnerAuditRejectsMalformedFindingSummaries(t *testing.T) {
	for _, tc := range []struct {
		name    string
		summary any
	}{
		{name: "over 120 code points", summary: strings.Repeat("x", 121)},
		{name: "control character", summary: "First line\nSecond line"},
		{name: "bidi character", summary: "Left \u202eright"},
		{name: "null rather than text", summary: nil},
		{name: "absolute path", summary: "Inspect /srv/work/file before fixing."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOwnerAuditFixture(t)
			f.reviewedVerdict(ownerAuditMessageID(1), "demo-1", "fix", "2026-01-01T00:00:00Z", 1)
			f.state.Messages[f.root+"#"+ownerAuditMessageID(1)].Context["findings"].([]any)[0].(map[string]any)["summary"] = tc.summary
			if batch, ok := f.state.SelectOwnerAuditBatch(5); ok {
				t.Fatalf("malformed source summary was accepted: %#v", batch)
			}
			batch := OwnerAuditBatch{Version: 1, Task: "demo-1", ReviewedEvent: ownerAuditMessageID(1), Findings: []OwnerAuditBatchFinding{{Index: 0, Severity: "high", Miss: "X1", InBrief: true}}}
			context := batch.Context()
			context["owner_audit"].(map[string]any)["findings"].([]any)[0].(map[string]any)["summary"] = tc.summary
			if parsed, ok := ParseOwnerAuditBatch(context); ok {
				t.Fatalf("malformed batch summary was accepted: %#v", parsed)
			}
		})
	}
}
