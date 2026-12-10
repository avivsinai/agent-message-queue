package usage

import (
	"testing"
	"time"
)

// Unrelated unread files do not erase exact model transitions from a
// completely read mapped conversation.
func TestModelObservationsRetainCompleteSessionInPartialAccount(t *testing.T) {
	at := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	report := Report{Accounts: []Account{
		{Files: 2, Read: 1, Sessions: []Session{{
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

// A conversation split across accounts is one history. Any incomplete or
// unknown partition suppresses all of that conversation, not other seats.
func TestModelObservationsSuppressConversationWithPartialPartition(t *testing.T) {
	at := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	report := Report{Accounts: []Account{
		{Files: 1, Read: 1, Sessions: []Session{
			{Harness: Pi, ID: "shared", events: []event{{at: at, model: "provider/old"}}},
			{Harness: Pi, ID: "independent", events: []event{{at: at, model: "provider/complete"}}},
			{Harness: Pi, ID: "complete-split", events: []event{{at: at, model: "provider/shared"}}},
		}},
		{Files: 2, Read: 2, Sessions: []Session{
			{Harness: Pi, ID: "shared", CoveragePartial: true,
				events: []event{{at: at.Add(time.Minute), model: "provider/new"}}},
			{Harness: Pi, ID: "complete-split", events: []event{{at: at, model: "provider/shared"}}},
		}},
	}}
	rows := report.ModelObservations(Mapping{
		{Harness: Pi, ID: "shared"}:         {Session: "session1", Handle: "builder"},
		{Harness: Pi, ID: "independent"}:    {Session: "session1", Handle: "other"},
		{Harness: Pi, ID: "complete-split"}: {Session: "session1", Handle: "third"},
	})
	if len(rows) != 2 || rows[0].ConversationID != "independent" || rows[1].ConversationID != "complete-split" {
		t.Fatalf("partial partition leaked an older model: %#v", rows)
	}
}

// Unknown account coverage can hide another partition of an apparently
// complete row, so it is not positive proof of a complete conversation.
func TestModelObservationsSuppressConversationFromUnknownCoverage(t *testing.T) {
	at := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	for name, account := range map[string]Account{
		"unlisted": {Files: 1, Read: 1, Unlisted: true},
		"unread":   {Files: 2, Read: 1},
		"unknown":  {Files: 1, Read: 1, Unverified: 1},
	} {
		t.Run(name, func(t *testing.T) {
			account.Home = "/partial"
			account.Sessions = []Session{{Harness: Pi, ID: "shared", AccountKey: "pi@/partial", events: []event{{at: at, model: "provider/old"}}}}
			report := Report{Accounts: []Account{account}}
			rows := report.ModelObservations(Mapping{{Harness: Pi, ID: "shared"}: {Session: "session1", Handle: "builder"}})
			if len(rows) != 0 {
				t.Fatalf("unknown account coverage produced observations: %#v", rows)
			}
		})
	}
}

// A listed but unread conversation may emit no Session row. Listing evidence
// still suppresses its complete-looking partition in another account.
func TestModelObservationsSuppressListedUnreadConversation(t *testing.T) {
	at := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	report := Report{Accounts: []Account{
		{Files: 1, Read: 1, Sessions: []Session{
			{Harness: Pi, ID: "shared", events: []event{{at: at, model: "provider/old"}}},
			{Harness: Pi, ID: "independent", events: []event{{at: at, model: "provider/complete"}}},
		}},
		{Harness: Pi, Files: 1, Read: 0, ListedIDs: []string{"shared"}},
	}}
	rows := report.ModelObservations(Mapping{
		{Harness: Pi, ID: "shared"}:      {Session: "session1", Handle: "builder"},
		{Harness: Pi, ID: "independent"}: {Session: "session1", Handle: "other"},
	})
	if len(rows) != 1 || rows[0].ConversationID != "independent" {
		t.Fatalf("listed unread conversation leaked an old model: %#v", rows)
	}
}

// Incomplete enumeration leaves same-harness conversations in that home
// uncertain, but does not erase a complete history in another home.
func TestModelObservationsScopeUnlistedCoverageToHarnessHome(t *testing.T) {
	at := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	mapping := Mapping{
		{Harness: Pi, ID: "same-home"}:  {Session: "session1", Handle: "builder"},
		{Harness: Pi, ID: "other-home"}: {Session: "session1", Handle: "other"},
	}
	report := Report{Accounts: []Account{
		{Harness: Pi, Home: "/complete", Files: 2, Read: 2, Sessions: []Session{
			{Harness: Pi, ID: "same-home", AccountKey: "pi@/complete", events: []event{{at: at, model: "provider/old"}}},
			{Harness: Pi, ID: "other-home", AccountKey: "pi@/complete", events: []event{{at: at, model: "provider/complete"}}},
		}},
		{Harness: Pi, Home: "/partial", Files: 1, Read: 1, Unlisted: true},
	}}
	if rows := report.ModelObservations(mapping); len(rows) != 2 {
		t.Fatalf("different unlisted home hid complete histories: %#v", rows)
	}
	report.Accounts[1].Home = "/complete"
	if rows := report.ModelObservations(mapping); len(rows) != 0 {
		t.Fatalf("unlisted same-home account left apparent complete histories: %#v", rows)
	}
}
