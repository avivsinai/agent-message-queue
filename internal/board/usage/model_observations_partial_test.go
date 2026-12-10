package usage

import (
	"testing"
	"time"
)

// agent-message-queue-jkjz: unrelated unread files do not erase exact model
// transitions from a completely read mapped conversation.
func TestModelObservationsRetainCompleteSessionInPartialAccount(t *testing.T) {
	at := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	report := Report{Accounts: []Account{
		{Files: 2, Read: 1, Unlisted: true, Sessions: []Session{{
			Harness: Pi, ID: "incomplete", CoveragePartial: true,
			events: []event{{at: at, model: "provider/model-b"}},
		}}},
		{Files: 1, Read: 1, Sessions: []Session{{
			Harness: Pi, ID: "complete", events: []event{{at: at, model: "provider/model-a"}},
		}}},
	}}
	mapping := Mapping{
		{Harness: Pi, ID: "complete"}:   {Session: "session1", Handle: "builder"},
		{Harness: Pi, ID: "incomplete"}: {Session: "session1", Handle: "other"},
	}
	rows := report.ModelObservations(mapping)
	if len(rows) != 1 || rows[0].ConversationID != "complete" || rows[0].Model != "provider/model-a" {
		t.Fatalf("complete mapped observation = %#v", rows)
	}
}
