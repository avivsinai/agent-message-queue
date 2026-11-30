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
