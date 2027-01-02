package board

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func acquisitionTestInput(home string, at time.Time) Input {
	item := Item{Ref: Ref{Kind: "codex-goal", ID: "119f0000-0000-4000-8000-000000000001"}, Container: "019f0000-0000-7000-8000-000000000001", Namespace: home, Title: "Deliver task", State: StateActive, Structural: true, UpdatedAt: at}
	return Input{Dir: home, Results: []NamedResult{{Name: "codex-goals", Result: Result{Status: StatusOK, Items: []Item{item}, NativeScopes: map[string]NativeScope{home: {Complete: true}}, Roster: []RosterEntry{{Handle: "worker", PresenceSource: "notifier_live", LastSentAt: at, OldestUnreadAgeSeconds: 300}}}}}}
}

func acquisitionTestStore(t *testing.T) (Store, string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(base, identity, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	initial, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	return store, initial.ProjectID
}

// Review, 2026-11-29: fingerprint normalization erased source timestamps and
// wake evidence on an ordinary first commit, and suppressed a limit change.
func TestAcquisitionPublishesFactsAndChangedLimits(t *testing.T) {
	store, projectID := acquisitionTestStore(t)
	at := time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC)
	input := acquisitionTestInput(t.TempDir(), at)
	low := 10.0
	committed, err := store.CommitState(context.Background(), Acquisition{ProjectID: projectID, Input: input, Usage: &UsageView{Accounts: []AccountUsage{{Limits: []usage.Limit{{Name: "5h", UsedPercent: &low}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	r := committed.Input.Results[0].Result
	if !r.Roster[0].LastSentAt.Equal(at) || r.Roster[0].PresenceSource != "notifier_live" || r.Roster[0].OldestUnreadAgeSeconds != 300 {
		t.Fatalf("published roster lost clock or wake evidence: %+v", r.Roster[0])
	}
	facts := committed.Catalogue()
	if len(facts) != 1 || len(facts[0].Facts) != 1 {
		t.Fatalf("committed source facts = %+v", facts)
	}
	if got := facts[0].Facts[0].Fact.UpdatedAt; !got.Equal(at) {
		t.Fatalf("source fact update time = %v, want %v", got, at)
	}
	high := 99.0
	after, err := store.CommitState(context.Background(), Acquisition{ProjectID: projectID, Input: input, Usage: &UsageView{Accounts: []AccountUsage{{Limits: []usage.Limit{{Name: "5h", UsedPercent: &high}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if after.Generation != committed.Generation+1 {
		t.Fatalf("changed limit generation = %d, want %d", after.Generation, committed.Generation+1)
	}
	if got := *after.Usage.Accounts[0].Limits[0].UsedPercent; got != high {
		t.Fatalf("published limit = %.0f, want %.0f", got, high)
	}
}

// Review, 2026-11-29: a quiet watch skipped its floor check, so a stalled seat
// was discovered only by the later heartbeat instead of the next pass.
func TestNextQuietPassReportsAStalledSeatAtTheCurrentTime(t *testing.T) {
	store, projectID := acquisitionTestStore(t)
	start := time.Now().UTC().Add(-time.Second)
	input := acquisitionTestInput(t.TempDir(), start)
	input.Results = append(input.Results, NamedResult{Name: "amq", Result: Result{Status: StatusOK, ObservedAt: start, AMQ: &AMQContext{Sessions: []SessionInfo{{Name: "sample", Path: store.BaseRoot}}}, Roster: []RosterEntry{{Handle: "worker", Session: "sample", ValidHandle: true, Counted: true, UnreadCount: 1, OldestUnreadAgeSeconds: 1500, EligibleCount: 1, OldestEligibleUnreadAgeSeconds: 1500, LastSentAt: start.Add(-time.Hour), PresenceSource: "notifier_live"}}}})
	state, err := store.CommitState(context.Background(), Acquisition{ProjectID: projectID, Input: input})
	if err != nil {
		t.Fatal(err)
	}
	report := Notify(context.Background(), NotifyPlan{Sender: "floor", Recipients: []string{"lead"}, Session: "sample", Roster: []RosterEntry{{Handle: "floor", Session: "sample", ValidHandle: true}, {Handle: "lead", Session: "sample", ValidHandle: true}}, Store: store, Config: DefaultConfig(), Published: &state, Now: func() time.Time { return start.Add(6 * time.Minute) }})
	if report.Err != nil {
		t.Fatal(report.Err)
	}
	found := false
	for _, problem := range report.Problems {
		if problem.Kind == ProblemSeatStalled && problem.Handle == "worker" {
			found = true
		}
	}
	if !found {
		t.Fatalf("next quiet pass did not report the stalled seat: %+v", report)
	}
}

// Peer review 2026-11-29: a quiet pass ignored a newly drained owner receipt.
func TestAcquisitionPublishesAChangedAnswerReceipt(t *testing.T) {
	at := time.Date(2026, time.November, 29, 10, 0, 0, 0, time.UTC)
	input := acquisitionTestInput("/base", at)
	acquisition := Acquisition{Input: input}
	if !SameFacts(Snapshot{FactsDigest: FactsDigestVersion + ":" + DigestFacts(acquisition)}, acquisition) {
		t.Fatal("fixture precondition: identical acquisition changed facts")
	}
	acquisition.AnswerReceipts = map[string]AnswerReceipt{"/base#question": {Asker: "lead", ReadAt: at.Add(time.Minute)}}
	if SameFacts(Snapshot{FactsDigest: FactsDigestVersion + ":" + DigestFacts(inputAcquisition(input))}, acquisition) {
		t.Fatal("new drained receipt stayed on the quiet equality path")
	}
}

func inputAcquisition(input Input) Acquisition { return Acquisition{Input: input} }

func TestAcquisitionPublishesChangedOwnerFollows(t *testing.T) {
	base := Acquisition{Input: Input{Results: []NamedResult{{Name: "amq", Result: Result{Status: StatusOK, FollowsRead: true}}}}}
	digest := FactsDigestVersion + ":" + DigestFacts(base)
	changed := []Acquisition{
		{Input: Input{Results: []NamedResult{{Name: "amq", Result: Result{Status: StatusOK, FollowsRead: true, Follows: []OwnerFollow{{ID: "follow-1", State: "following"}}}}}}},
		{Input: Input{Results: []NamedResult{{Name: "amq", Result: Result{Status: StatusOK, FollowsRead: false, FollowReadErrors: []FollowReadError{{Reason: "unreadable writer sent"}}}}}}},
	}
	for _, next := range changed {
		if SameFacts(Snapshot{FactsDigest: digest}, next) {
			t.Fatalf("changed follow facts stayed on the quiet path: %+v", next.Input.Results[0].Result)
		}
	}
}

// Peer review 2026-11-29: reached and credit events are evidence, not the
// periodic app-server acquisition clock that the digest leaves out.
func TestEventLimitAsOfIsEvidence(t *testing.T) {
	at := time.Date(2026, time.November, 29, 10, 0, 0, 0, time.UTC)
	a := Acquisition{Input: Input{Now: at, Config: DefaultConfig()}, Usage: &UsageView{Accounts: []AccountUsage{{Limits: []usage.Limit{{Kind: "reached", Source: "codex", AsOf: at}}}}}}
	b := Acquisition{Input: Input{Now: at.Add(time.Minute), Config: DefaultConfig()}, Usage: &UsageView{Accounts: []AccountUsage{{Limits: []usage.Limit{{Kind: "reached", Source: "codex", AsOf: at.Add(time.Minute)}}}}}}
	if SameFacts(Snapshot{FactsDigest: FactsDigestVersion + ":" + DigestFacts(a)}, b) {
		t.Fatal("later reached-limit event was treated as unchanged")
	}
}
