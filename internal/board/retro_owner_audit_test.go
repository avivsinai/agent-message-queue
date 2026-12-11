package board

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/reviewaudit"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type ownerAuditFixture struct {
	t     *testing.T
	root  string
	files *fsq.DeliveryRoot
	state Snapshot
}

func newOwnerAuditFixture(t *testing.T) *ownerAuditFixture {
	t.Helper()
	rootPath := t.TempDir()
	if err := fsq.EnsureRootDirs(rootPath); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	files, err := fsq.OpenDeliveryRoot(rootPath, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = files.Close() })
	state := Snapshot{Messages: map[string]Message{}, Input: Input{Results: []NamedResult{
		{Name: "amq", Result: Result{Roster: []RosterEntry{{Session: "", Handle: "lead", Role: "lead"}}}},
	}}}
	return &ownerAuditFixture{t: t, root: rootPath, files: files, state: state}
}

func ownerAuditMessageID(n int) string {
	return fmt.Sprintf("2026-01-02T03-04-%02d.006Z_pid123_abcd%04d", n, n)
}

func (f *ownerAuditFixture) reviewed(eventID, suffix, task string, findings int) {
	f.t.Helper()
	items := []any{}
	for i := 0; i < findings; i++ {
		items = append(items, map[string]any{"sev": "med", "miss": "X2", "in_brief": true})
	}
	message := Message{Namespace: f.root, Root: f.root, Key: f.root + "#" + eventID + suffix, ID: eventID, Kind: format.KindReviewResponse,
		Context: map[string]any{"event": "reviewed", "task": task, "findings": items}, Body: "private review text"}
	f.state.Messages[message.Key] = message
}

func (f *ownerAuditFixture) decision(id, reviewedEvent, task, from string, dispositions ...reviewaudit.Disposition) {
	f.t.Helper()
	items := []any{}
	for _, item := range dispositions {
		items = append(items, map[string]any{"index": float64(item.Index), "disposition": item.Disposition})
	}
	context := map[string]any{"event": reviewaudit.DecisionEvent, "version": float64(1), "task": task, "reviewed_event": reviewedEvent, "dispositions": items}
	message := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: id, From: from, To: []string{"lead"},
		Thread: "owner-audit", Created: "2026-01-02T03:04:05Z", Kind: format.KindDecision, Context: context}, Body: "private decision text"}
	data, err := message.Marshal()
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.files.EnsureAgentDir(from, fsq.MailboxOutboxSent); err != nil {
		f.t.Fatal(err)
	}
	directory := "agents/" + from + "/outbox/sent"
	if _, err := f.files.WriteFileAtomic(directory, id+".md", data, 0o600); err != nil {
		f.t.Fatal(err)
	}
	stored := Message{Namespace: f.root, Root: f.root, Key: f.root + "#" + id, ID: id, Kind: format.KindDecision, Thread: "owner-audit", From: from, Context: context, Body: message.Body}
	f.state.Messages[stored.Key] = stored
}

func shareOwnerAuditNamespace(namespace string, states ...*Snapshot) {
	for _, state := range states {
		for key, message := range state.Messages {
			message.Namespace = namespace
			state.Messages[key] = message
		}
	}
}

func mergeOwnerAuditMessages(destination *Snapshot, sources ...Snapshot) {
	for _, source := range sources {
		for key, message := range source.Messages {
			destination.Messages[key] = message
		}
	}
}

// Review #2168 F1: the owner's answer must resolve the review bound by the
// audit question, not disappear because the owner replied from another root.
func TestProjectOwnerAuditsResolvesAnswerAtAuditRoot(t *testing.T) {
	lead, owner := newOwnerAuditFixture(t), newOwnerAuditFixture(t)
	reviewed, questionID, decisionID := ownerAuditMessageID(1), ownerAuditMessageID(2), ownerAuditMessageID(3)
	lead.reviewedVerdict(reviewed, "demo-1", "pass", "2026-01-01T00:00:00Z", 1)
	review := lead.state.Messages[lead.root+"#"+reviewed]
	review.Session, review.EvidenceHash = "source", "f1-review"
	lead.state.Messages[review.Key] = review
	lead.state.Input.Results = []NamedResult{{Name: "amq", Result: Result{Roster: []RosterEntry{{Session: "source", Handle: "lead", Role: "lead"}}}}}
	batch, ok := lead.state.SelectOwnerAuditBatch(1)
	if !ok {
		t.Fatal("fixture has no owner-audit batch")
	}
	lead.state.Messages["shared-base#"+questionID] = Message{Namespace: "shared-base", Root: lead.root, Session: "source", Key: "shared-base#" + questionID,
		ID: questionID, Kind: format.KindQuestion, From: "lead", To: []string{thread.HumanHandle}, Labels: []string{OwnerAuditLabel}, Context: batch.Context(),
		Copies: []MessageCopy{{Root: lead.root, Session: "source", Agents: []string{"lead"}}, {Root: owner.root, Session: "owner", Agents: []string{thread.HumanHandle}}}}
	owner.decision(decisionID, reviewed, "demo-1", thread.HumanHandle, reviewaudit.Disposition{Index: 0, Disposition: reviewaudit.Agree})
	decision := owner.state.Messages[owner.root+"#"+decisionID]
	decision.Refs = []string{questionID}
	owner.state.Messages[decision.Key] = decision
	shareOwnerAuditNamespace("shared-base", &lead.state, &owner.state)
	mergeOwnerAuditMessages(&lead.state, owner.state)
	audits := lead.state.ProjectOwnerAudits()
	if len(audits) != 1 || audits[0].Disposition != reviewaudit.Agree || audits[0].root != lead.root {
		t.Fatalf("owner answer did not resolve the audit's review: %#v", audits)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*Snapshot, *Message, *Message, *string)
		valid  bool
	}{
		{name: "last ref", valid: true, mutate: func(_ *Snapshot, decision *Message, _ *Message, _ *string) {
			decision.Refs = []string{"other", questionID}
		}},
		{name: "wrong last ref", mutate: func(_ *Snapshot, decision *Message, _ *Message, _ *string) {
			decision.Refs = []string{questionID, "other"}
		}},
		{name: "proof root", mutate: func(_ *Snapshot, _ *Message, _ *Message, proofRoot *string) { *proofRoot = "/foreign" }},
		{name: "owner copy", mutate: func(_ *Snapshot, _ *Message, question *Message, _ *string) { question.Copies[1].Agents = nil }},
		{name: "reviewed event", mutate: func(_ *Snapshot, decision *Message, _ *Message, _ *string) {
			decision.Context["reviewed_event"] = "other"
		}},
		{name: "task", mutate: func(_ *Snapshot, decision *Message, _ *Message, _ *string) { decision.Context["task"] = "other" }},
		{name: "peer project", mutate: func(_ *Snapshot, _ *Message, question *Message, _ *string) { question.FromProject = "peer" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := lead.state
			state.Messages = maps.Clone(lead.state.Messages)
			decisionCopy := state.Messages[owner.root+"#"+decisionID]
			decisionCopy.Context = maps.Clone(decisionCopy.Context)
			question := state.Messages["shared-base#"+questionID]
			question.Copies = append([]MessageCopy(nil), question.Copies...)
			proofRoot := owner.root
			tc.mutate(&state, &decisionCopy, &question, &proofRoot)
			state.Messages[question.Key] = question
			root, ok := state.answeredAuditRoot(decisionCopy, proofRoot)
			if ok != tc.valid || tc.valid && root != lead.root {
				t.Fatalf("answeredAuditRoot = %q, %t; want valid=%t at %q", root, ok, tc.valid, lead.root)
			}
		})
	}
	t.Run("legacy question inherits retained session", func(t *testing.T) {
		state := lead.state
		state.Messages = maps.Clone(lead.state.Messages)
		question := state.Messages["shared-base#"+questionID]
		question.Context = maps.Clone(question.Context)
		batchContext := maps.Clone(question.Context["owner_audit"].(map[string]any))
		delete(batchContext, "session")
		question.Context["owner_audit"] = batchContext
		state.Messages[question.Key] = question
		decisionCopy := state.Messages[owner.root+"#"+decisionID]
		root, ok := state.answeredAuditRoot(decisionCopy, owner.root)
		if !ok || root != lead.root {
			t.Fatalf("legacy answer did not resolve at retained question root %q: %q, %t", lead.root, root, ok)
		}
	})
	t.Run("roster change preserves history", func(t *testing.T) {
		state := lead.state
		state.Input.Results = nil
		audits := state.ProjectOwnerAudits()
		if len(audits) != 1 || audits[0].Disposition != reviewaudit.Agree {
			t.Fatalf("live roster changed a proved decision: %#v", audits)
		}
		if _, offered := state.SelectOwnerAuditBatch(1); offered {
			t.Fatal("a decided finding was offered again after the roster changed")
		}
	})
}

// Review #2168 F3 and mutants M12/M18: copies are one finding, and proof may
// be in a later root after an unreadable first root.
func TestProjectOwnerAuditsDeduplicatesCopies(t *testing.T) {
	source, owner := newOwnerAuditFixture(t), newOwnerAuditFixture(t)
	reviewed, decisionID := ownerAuditMessageID(1), ownerAuditMessageID(2)
	source.reviewed(reviewed, "", "demo-1", 1)
	review := source.state.Messages[source.root+"#"+reviewed]
	review.Root, review.Session, review.EvidenceHash = "/000-review", "source", "shared-review"
	review.Copies = []MessageCopy{{Root: owner.root, Session: "owner"}}
	source.state.Messages[review.Key] = review
	if audits := source.state.ProjectOwnerAudits(); len(audits) != 1 || audits[0].ReasonCode != "unaudited" {
		t.Fatalf("unaudited retained copies produced duplicate rows: %#v", audits)
	}
	owner.decision(decisionID, reviewed, "demo-1", thread.HumanHandle, reviewaudit.Disposition{Index: 0, Disposition: reviewaudit.Agree})
	decision := owner.state.Messages[owner.root+"#"+decisionID]
	decision.Root = "/000-unproven"
	decision.Copies = []MessageCopy{{Root: owner.root, Session: "owner"}}
	owner.state.Messages[decision.Key] = decision
	shareOwnerAuditNamespace("shared-base", &source.state, &owner.state)
	mergeOwnerAuditMessages(&source.state, owner.state)
	audits := source.state.ProjectOwnerAudits()
	if len(audits) != 1 || audits[0].Disposition != reviewaudit.Agree {
		t.Fatalf("retained copies produced duplicate or unresolved rows: %#v", audits)
	}
}

// Mutant N06: a clean root sorts first; a later conflicting copy must still
// make the one logical row fail closed on every run.
func TestProjectOwnerAuditsKeepsCopyConflict(t *testing.T) {
	f := newOwnerAuditFixture(t)
	reviewed := ownerAuditMessageID(1)
	f.reviewed(reviewed, "", "demo-1", 1)
	clean := f.state.Messages[f.root+"#"+reviewed]
	clean.Root, clean.EvidenceHash = "/000-clean", "shared-conflict"
	f.state.Messages[clean.Key] = clean
	f.reviewed(reviewed, "-a", "demo-1", 1)
	f.reviewed(reviewed, "-b", "demo-2", 1)
	for _, suffix := range []string{"-a", "-b"} {
		message := f.state.Messages[f.root+"#"+reviewed+suffix]
		message.Root, message.EvidenceHash = "/zzz-conflict", "shared-conflict"
		f.state.Messages[message.Key] = message
	}
	audits := f.state.ProjectOwnerAudits()
	if len(audits) != 1 || audits[0].ReasonCode != "conflict" {
		t.Fatalf("a conflicting copy was lost during row merging: %#v", audits)
	}
	if _, offered := f.state.SelectOwnerAuditBatch(1); offered {
		t.Fatal("a conflicted finding was offered for audit")
	}
}

// Mutant M09: two exact sent records are ambiguous, not owner proof.
func TestProjectOwnerAuditsRejectsDuplicateOwnerProof(t *testing.T) {
	first, second := newOwnerAuditFixture(t), newOwnerAuditFixture(t)
	reviewed, decisionID := ownerAuditMessageID(1), ownerAuditMessageID(2)
	first.reviewed(reviewed, "", "demo-1", 1)
	first.decision(decisionID, reviewed, "demo-1", thread.HumanHandle, reviewaudit.Disposition{Index: 0, Disposition: reviewaudit.Agree})
	second.decision(decisionID, reviewed, "demo-1", thread.HumanHandle, reviewaudit.Disposition{Index: 0, Disposition: reviewaudit.Agree})
	decision := first.state.Messages[first.root+"#"+decisionID]
	decision.Copies = []MessageCopy{{Root: second.root, Session: "second"}}
	first.state.Messages[decision.Key] = decision
	audits := first.state.ProjectOwnerAudits()
	if len(audits) != 1 || audits[0].Disposition != "" || audits[0].ReasonCode != "not_owner" {
		t.Fatalf("two sent records were accepted as one owner proof: %#v", audits)
	}
}

func TestProjectOwnerAuditsJoinsBySessionRoot(t *testing.T) {
	t.Run("foreign decision stays missing", func(t *testing.T) {
		alpha, beta := newOwnerAuditFixture(t), newOwnerAuditFixture(t)
		reviewed := ownerAuditMessageID(1)
		alpha.decision(ownerAuditMessageID(2), reviewed, "demo-1", thread.HumanHandle, reviewaudit.Disposition{Index: 0, Disposition: reviewaudit.Agree})
		beta.reviewed(reviewed, "", "demo-1", 1)
		shareOwnerAuditNamespace("shared-base", &alpha.state, &beta.state)
		mergeOwnerAuditMessages(&alpha.state, beta.state)
		var foreignMissing, betaUnaudited bool
		for _, audit := range alpha.state.ProjectOwnerAudits() {
			if audit.Disposition != "" {
				t.Fatalf("a decision crossed session roots: %+v", audit)
			}
			foreignMissing = foreignMissing || audit.root == alpha.root && audit.ReasonCode == "missing_ref"
			betaUnaudited = betaUnaudited || audit.root == beta.root && audit.ReasonCode == "unaudited"
		}
		if !foreignMissing || !betaUnaudited {
			t.Fatalf("foreign decision or local unaudited row was lost: missing=%t unaudited=%t", foreignMissing, betaUnaudited)
		}
	})
	t.Run("same id stays session local", func(t *testing.T) {
		alpha, beta := newOwnerAuditFixture(t), newOwnerAuditFixture(t)
		reviewed := ownerAuditMessageID(1)
		alpha.reviewed(reviewed, "", "demo-1", 1)
		beta.reviewed(reviewed, "", "demo-1", 1)
		beta.decision(ownerAuditMessageID(2), reviewed, "demo-1", thread.HumanHandle, reviewaudit.Disposition{Index: 0, Disposition: reviewaudit.Agree})
		shareOwnerAuditNamespace("shared-base", &alpha.state, &beta.state)
		mergeOwnerAuditMessages(&alpha.state, beta.state)
		var alphaUnaudited, betaDecided bool
		var decided int
		for _, audit := range alpha.state.ProjectOwnerAudits() {
			alphaUnaudited = alphaUnaudited || audit.root == alpha.root && audit.ReasonCode == "unaudited"
			betaDecided = betaDecided || audit.root == beta.root && audit.Disposition == reviewaudit.Agree
			if audit.Disposition != "" {
				decided++
			}
		}
		if !alphaUnaudited || !betaDecided || decided != 1 {
			t.Fatalf("same-ID rows crossed: alpha unaudited=%t beta decided=%t decided=%d", alphaUnaudited, betaDecided, decided)
		}
	})
}

func TestProjectOwnerAuditsMixedVerdictsAndUnaudited(t *testing.T) {
	f := newOwnerAuditFixture(t)
	reviewed := ownerAuditMessageID(1)
	decision := ownerAuditMessageID(2)
	unaudited := ownerAuditMessageID(3)
	f.reviewed(reviewed, "", "demo-1", 3)
	f.reviewed(unaudited, "", "demo-2", 1)
	f.decision(decision, reviewed, "demo-1", thread.HumanHandle,
		reviewaudit.Disposition{Index: 0, Disposition: reviewaudit.Agree},
		reviewaudit.Disposition{Index: 1, Disposition: reviewaudit.FalseAlarm},
		reviewaudit.Disposition{Index: 2, Disposition: reviewaudit.NotWorthIt})
	got := f.state.ProjectOwnerAudits()
	for i := range got {
		got[i].root = ""
		got[i].evidenceHash = ""
	}
	want := []OwnerAudit{
		{ReviewedEvent: reviewed, Index: 0, Disposition: reviewaudit.Agree, DecisionMessageID: decision},
		{ReviewedEvent: reviewed, Index: 1, Disposition: reviewaudit.FalseAlarm, DecisionMessageID: decision},
		{ReviewedEvent: reviewed, Index: 2, Disposition: reviewaudit.NotWorthIt, DecisionMessageID: decision},
		{ReviewedEvent: unaudited, Index: 0, ReasonCode: "unaudited"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("owner audits = %#v, want %#v", got, want)
	}
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "private") {
		t.Fatalf("owner audits expose message bodies: %s", data)
	}
}

func TestProjectOwnerAuditsUnknownReasons(t *testing.T) {
	for _, tc := range []struct {
		name          string
		reason        string
		reviewedEvent string
		index         int
		setup         func(*ownerAuditFixture, string, string)
	}{
		{"agent copy", "not_owner", "", 0, func(f *ownerAuditFixture, reviewed, decision string) {
			f.decision(decision, reviewed, "demo", "agent", reviewaudit.Disposition{Index: 0, Disposition: reviewaudit.Agree})
		}},
		{"owner header without sent record", "not_owner", "", 0, func(f *ownerAuditFixture, reviewed, decision string) {
			f.decision(decision, reviewed, "demo", "user", reviewaudit.Disposition{Index: 0, Disposition: reviewaudit.Agree})
			if err := os.Remove(f.root + "/agents/user/outbox/sent/" + decision + ".md"); err != nil {
				f.t.Fatal(err)
			}
		}},
		{"sent kind mismatch", "not_owner", "", 0, func(f *ownerAuditFixture, reviewed, decision string) {
			f.decision(decision, reviewed, "demo", "user", reviewaudit.Disposition{Index: 0, Disposition: reviewaudit.Agree})
			path := f.root + "/agents/user/outbox/sent/" + decision + ".md"
			sent, err := format.ReadMessageFile(path)
			if err != nil {
				f.t.Fatal(err)
			}
			sent.Header.Kind = format.KindTodo
			data, err := sent.Marshal()
			if err != nil {
				f.t.Fatal(err)
			}
			if _, err := f.files.WriteFileAtomic("agents/user/outbox/sent", decision+".md", data, 0o600); err != nil {
				f.t.Fatal(err)
			}
		}},
		{"sent thread mismatch", "not_owner", "", 0, func(f *ownerAuditFixture, reviewed, decision string) {
			f.decision(decision, reviewed, "demo", "user", reviewaudit.Disposition{Index: 0, Disposition: reviewaudit.Agree})
			key := f.root + "#" + decision
			message := f.state.Messages[key]
			message.Thread = "different-thread"
			f.state.Messages[key] = message
		}},
		{"forged board context", "not_owner", "", 0, func(f *ownerAuditFixture, reviewed, decision string) {
			f.decision(decision, reviewed, "demo", "user", reviewaudit.Disposition{Index: 0, Disposition: reviewaudit.Agree})
			key := f.root + "#" + decision
			message := f.state.Messages[key]
			message.Context = map[string]any{"event": reviewaudit.DecisionEvent, "version": float64(1), "task": "demo", "reviewed_event": reviewed, "dispositions": []any{map[string]any{"index": float64(0), "disposition": reviewaudit.FalseAlarm}}}
			f.state.Messages[key] = message
		}},
		{"other session root", "missing_ref", "", 0, func(f *ownerAuditFixture, reviewed, decision string) {
			other := newOwnerAuditFixture(t)
			other.decision(decision, reviewed, "demo", "user", reviewaudit.Disposition{Index: 0, Disposition: reviewaudit.Agree})
			message := other.state.Messages[other.root+"#"+decision]
			message.Namespace = f.root
			f.state.Messages[f.root+"#"+decision] = message
		}},
		{"duplicate", "duplicate", "", 0, func(f *ownerAuditFixture, reviewed, decision string) {
			f.decision(decision, reviewed, "demo", "user", reviewaudit.Disposition{Index: 0, Disposition: reviewaudit.Agree})
			f.decision(ownerAuditMessageID(12), reviewed, "demo", "user", reviewaudit.Disposition{Index: 0, Disposition: reviewaudit.Agree})
		}},
		{"conflict", "conflict", "", 0, func(f *ownerAuditFixture, reviewed, decision string) {
			f.decision(decision, reviewed, "demo", "user", reviewaudit.Disposition{Index: 0, Disposition: reviewaudit.Agree})
			f.decision(ownerAuditMessageID(12), reviewed, "demo", "user", reviewaudit.Disposition{Index: 0, Disposition: reviewaudit.FalseAlarm})
		}},
		{"missing reviewed event", "missing_ref", ownerAuditMessageID(20), 0, func(f *ownerAuditFixture, reviewed, decision string) {
			f.decision(decision, ownerAuditMessageID(20), "demo", "user", reviewaudit.Disposition{Index: 0, Disposition: reviewaudit.Agree})
		}},
		{"missing finding index", "missing_ref", "", 2, func(f *ownerAuditFixture, reviewed, decision string) {
			f.decision(decision, reviewed, "demo", "user", reviewaudit.Disposition{Index: 2, Disposition: reviewaudit.Agree})
		}},
		{"wrong task", "missing_ref", "", 0, func(f *ownerAuditFixture, reviewed, decision string) {
			f.decision(decision, reviewed, "other", "user", reviewaudit.Disposition{Index: 0, Disposition: reviewaudit.Agree})
		}},
		{"duplicate within decision", "duplicate", "", 0, func(f *ownerAuditFixture, reviewed, decision string) {
			f.decision(decision, reviewed, "demo", "user", reviewaudit.Disposition{Index: 0, Disposition: reviewaudit.Agree}, reviewaudit.Disposition{Index: 0, Disposition: reviewaudit.Agree})
		}},
		{"ambiguous reviewed event", "conflict", "", 0, func(f *ownerAuditFixture, reviewed, decision string) {
			f.reviewed(reviewed, "-second", "demo", 1)
			key := f.root + "#" + reviewed + "-second"
			message := f.state.Messages[key]
			message.EvidenceHash = "different-message-evidence"
			f.state.Messages[key] = message
			f.decision(decision, reviewed, "demo", "user", reviewaudit.Disposition{Index: 0, Disposition: reviewaudit.Agree})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOwnerAuditFixture(t)
			reviewed, decision := ownerAuditMessageID(1), ownerAuditMessageID(2)
			f.reviewed(reviewed, "", "demo", 1)
			tc.setup(f, reviewed, decision)
			got := f.state.ProjectOwnerAudits()
			targetEvent := tc.reviewedEvent
			if targetEvent == "" {
				targetEvent = reviewed
			}
			found := 0
			for _, audit := range got {
				if audit.ReviewedEvent == targetEvent && audit.Index == tc.index && audit.ReasonCode == tc.reason {
					found++
					if audit.Disposition != "" || audit.DecisionMessageID != "" {
						t.Fatalf("unknown audit has a decision: %#v", audit)
					}
				} else if audit.ReasonCode != "unaudited" {
					t.Fatalf("unexpected owner audit %#v in %#v", audit, got)
				}
			}
			if found != 1 {
				t.Fatalf("owner audits = %#v, want %s[%d] unknown %q", got, targetEvent, tc.index, tc.reason)
			}
		})
	}
}
