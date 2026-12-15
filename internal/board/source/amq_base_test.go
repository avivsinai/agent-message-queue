package source

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

// Field, 2026-11-30: a queue whose mailboxes sit directly under the base
// root had no seats on the Floor. The session list puts base-root
// mailboxes in an optional "base" block (no name, no kind), and the AMQ
// reader kept only "sessions" entries. The block appears only when at
// least one base mailbox exists. The reader read on the base path
// produces RosterEntries with Session "" and the unread count carried
// through: this is the fact the Floor prints.
func TestBuildAMQSeatsOfABaseQueueAppear(t *testing.T) {
	observed := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	cap := AMQCapture{
		Env:         []byte(`{"base_root":"/q","project":"p","peers":{}}`),
		SessionList: []byte(`{"sessions":[],"base":{"path":"/q","agents":["alice","bob"]}}`),
		Who: []byte(`[{"name":"","agents":[
			{"handle":"alice","active":true,"presence_source":"notifier_live"},
			{"handle":"bob"}
		]}]`),
		Doctor: map[string][]byte{
			"": []byte(`{"ops":{"agents":[
				{"handle":"alice","unread_count":3,"oldest_unread_age_seconds":12,"dlq_count":0},
				{"handle":"bob","unread_count":0,"dlq_count":0}
			]}}`),
		},
		DoctorErr: map[string]error{},
		ThreadOpen: []byte(`{
			"schema":"amq/thread-open/v1",
			"items":[]
		}`),
		ObservedAt: observed,
	}
	res := BuildAMQ(cap)
	if res.ReadFailed || res.Status != board.StatusOK {
		t.Fatalf("read degraded: %+v", res)
	}
	if len(res.AMQ.Sessions) != 1 || res.AMQ.Sessions[0].Name != "" || res.AMQ.Sessions[0].Path != "/q" {
		t.Fatalf("AMQ.Sessions = %+v, want one unnamed base session at /q", res.AMQ.Sessions)
	}
	var alice *board.RosterEntry
	for i := range res.Roster {
		if res.Roster[i].Handle == "alice" {
			alice = &res.Roster[i]
		}
	}
	if alice == nil {
		t.Fatalf("roster has no alice: %+v", res.Roster)
	}
	if alice.Session != "" {
		t.Fatalf("alice.Session = %q, want empty for a base-root seat", alice.Session)
	}
	if alice.UnreadCount != 3 {
		t.Fatalf("alice.UnreadCount = %d, want 3 (carried from doctor)", alice.UnreadCount)
	}
}

func TestInvalidBaseMailboxKeepsSessionShape(t *testing.T) {
	res := BuildAMQ(AMQCapture{
		Env:         []byte(`{"base_root":"/q","project":"p","peers":{}}`),
		SessionList: []byte(`{"sessions":[],"base":{"path":"/q","agents":["alice","--session"]}}`),
		Who:         []byte(`[{"name":"","agents":[{"handle":"alice"},{"handle":"--session"}]}]`),
		Doctor: map[string][]byte{"": []byte(`{"ops":{"agents":[
			{"handle":"alice","unread_count":0},
			{"handle":"--session","unread_count_error":"invalid mailbox"}
		]}}`)},
		DoctorErr:  map[string]error{},
		ThreadOpen: []byte(`{"schema":"amq/thread-open/v1","items":[]}`),
		ObservedAt: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC),
	})
	if res.ReadFailed || res.Coverage.Skipped != 1 || res.Coverage.Detail != "1 invalid mailbox name" {
		t.Fatalf("base read = %+v", res)
	}
	if len(res.Roster) != 1 || res.Roster[0].Handle != "alice" || res.Roster[0].Session != "" {
		t.Fatalf("base roster = %+v", res.Roster)
	}
	if len(res.AMQ.Sessions) != 1 || len(res.AMQ.Sessions[0].Agents) != 0 {
		t.Fatalf("base session shape changed: %+v", res.AMQ.Sessions)
	}
}

// Codex review, lqdo round 1: an amq that already emits eligible_count
// and passive_count but not yet the new eligible age field (a mixed
// upgrade) must not zero out the age and silently disable the stall
// trigger downstream. The reader falls back to the union age whenever
// eligible is nonzero and the age key is missing.
func TestParseDoctorOpsMixedVersionFallsBackToUnionAge(t *testing.T) {
	observed := time.Date(2026, 11, 30, 13, 0, 0, 0, time.UTC)
	rows, _, err := parseDoctorOps("session1", []byte(
		`{"ops":{"agents":[{"handle":"codex","unread_count":2,"eligible_count":1,"passive_count":1,"oldest_unread_age_seconds":3600}]}}`), observed)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("parseDoctorOps rows = %d, want 1", len(rows))
	}
	r := rows[0]
	if r.EligibleCount != 1 || r.PassiveCount != 1 {
		t.Fatalf("counts preserved: eligible=%d passive=%d, want 1 / 1", r.EligibleCount, r.PassiveCount)
	}
	if r.OldestEligibleUnreadAgeSeconds != 3600 {
		t.Errorf("OldestEligibleUnreadAgeSeconds = %v, want 3600 (union age fallback for a mixed doctor output)", r.OldestEligibleUnreadAgeSeconds)
	}
}
