package usagecache

import (
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/usage"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

// Bead agent-message-queue-hvm4: an oversized save replaced the good facts with
// a file that the next load refused as corrupt.
func TestOversizeFactsRefusedAndPreviousFileStillLoads(t *testing.T) {
	store, err := New(t.TempDir() + "/usage")
	if err != nil {
		t.Fatal(err)
	}
	original := usage.Result{Failures: []usage.Fact[usage.Failure]{{
		Account: usage.Account{Provider: usage.ProviderCodex, Home: "first"},
		Value:   usage.Failure{Code: "saved"},
	}}}
	if err := store.SaveFacts(original); err != nil {
		t.Fatal(err)
	}
	oversize := usage.Result{Failures: []usage.Fact[usage.Failure]{{
		Account: usage.Account{Provider: usage.ProviderCodex, Home: "second"},
		Value:   usage.Failure{Detail: strings.Repeat("x", maxFile+1)},
	}}}
	if err := store.SaveFacts(oversize); err == nil || !strings.Contains(err.Error(), "exceeds usage cache") {
		t.Fatalf("oversize SaveFacts error = %v; want a size refusal", err)
	}
	got, err := store.LoadFacts()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Failures) != 1 || got.Failures[0].Value.Code != "saved" || got.Failures[0].Account.Home != "first" {
		t.Fatalf("facts after refused save = %+v; want the original facts", got.Failures)
	}
	if err := store.SaveFacts(original); err != nil {
		t.Fatalf("normal SaveFacts after the refusal: %v", err)
	}
}

// The journal shares the persistence helper and its reader's size contract.
func TestOversizeJournalRefusedAndPreviousFileStillLoads(t *testing.T) {
	store, err := New(t.TempDir() + "/usage")
	if err != nil {
		t.Fatal(err)
	}
	original := edge.Journal{Attempts: []usage.Attempt{{
		ID: "original", Operation: "read",
		Key:        usage.Account{Provider: usage.ProviderCodex, Home: "first"},
		ReservedAt: time.Unix(0, 0), DeadlineAt: time.Unix(1, 0), Interval: 1,
	}}}
	if err := store.SaveJournal(original); err != nil {
		t.Fatal(err)
	}
	oversize := original
	oversize.Attempts[0].ID = strings.Repeat("x", maxFile+1)
	if err := store.SaveJournal(oversize); err == nil || !strings.Contains(err.Error(), "exceeds usage cache") {
		t.Fatalf("oversize SaveJournal error = %v; want a size refusal", err)
	}
	got, err := store.LoadJournal()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Attempts) != 1 || got.Attempts[0].ID != "original" {
		t.Fatalf("journal after refused save = %+v; want the original entry", got)
	}
}
