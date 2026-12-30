package board

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
)

func wipTestSnapshot(now time.Time) Snapshot {
	s := Snapshot{Tasks: map[string]Task{}, Facts: map[string]AliasFact{}, Messages: map[string]Message{}}
	pr := func(n int, state State, since time.Time, task string, draft bool) Item {
		ref, _ := GitHubRepoRef("acme/demo", n)
		it := Item{Ref: ref, State: state, Structural: true, UpdatedAt: since, Reason: Reason{Since: since},
			Evidence: []Evidence{{Field: "type", Value: ForgePullRequest}}}
		if draft {
			it.Evidence = append(it.Evidence, Evidence{Field: "isDraft", Value: "true"})
		}
		if task != "" {
			it.Relations = []Relation{{Kind: RelationSameWork, To: Ref{Kind: RefBead, ID: task}, Basis: "pr_trailer"}}
		}
		return it
	}
	old := now.Add(-48 * time.Hour)
	bead := func(id string, state State, updated time.Time) {
		alias := "beads:/work/.beads:" + id
		fact := Item{Source: "beads", Namespace: "/work/.beads", Ref: Ref{Kind: RefBead, ID: id}, Title: id, State: state, Structural: true,
			Owner: Owner{Kind: OwnerAgent, Handle: "builder"}, UpdatedAt: updated, Reason: Reason{Since: updated}}
		s.Tasks["task-"+id] = Task{ID: "task-" + id, Title: id, Authority: alias, Aliases: []string{alias}, Fact: fact}
		s.Facts[alias] = AliasFact{Alias: alias, Fact: fact, ObservedAt: now}
	}
	bead("demo-active", StateActive, now)
	bead("demo-stale", StateActive, old)
	bead("demo-review", StateActive, old)
	bead("demo-draft", StateActive, now)
	bead("demo-closed", StateDone, now)
	seat := func(session, handle, role, presence string) RosterEntry {
		return RosterEntry{Session: session, Handle: handle, Role: role, ValidHandle: true, Counted: true, PresenceSource: presence}
	}
	s.Input.Results = []NamedResult{
		{Name: "amq", Result: Result{Status: StatusOK, ObservedAt: now, AMQ: &AMQContext{Sessions: []SessionInfo{{Name: "s1"}, {Name: "s2"}}}, Roster: []RosterEntry{
			seat("s1", "builder", "builder", "notifier_live"), seat("s2", "builder", "", "notifier_live"),
			seat("s1", "reviewer", "reviewer", "notifier_live"), seat("s1", "lead", "lead", "notifier_live"),
		}}},
		{Name: "beads", Result: Result{Status: StatusOK, ObservedAt: now}},
		{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now.Add(-5 * time.Minute), Items: []Item{
			pr(1, StateActive, old, "demo-review", false),
			pr(2, StateActive, now, "demo-draft", true),
			pr(3, StateActive, now, "demo-closed", false),
			pr(4, StateActive, now, "", false),
			pr(5, StateDone, now.Add(-time.Hour), "", false),
			pr(6, StateDone, now.Add(-6*24*time.Hour), "", false),
			pr(7, StateDone, now.Add(-8*24*time.Hour), "", false),
		}}},
	}
	return s
}

func TestWIPFactsProjection(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	facts, err := wipFacts(wipTestSnapshot(now), DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	merged := 2
	want := boardcontract.WIPFacts{
		Schema:       boardcontract.WIPFactsSchema,
		ObservedAt:   now.Add(-5 * time.Minute),
		LiveBuilders: 2,
		Merged:       &merged,
		// A closed task cannot be reconciled with Beads, so only its PR counts.
		// demo-review is as old as demo-stale: review comes first (PR #3150, finding 12).
		Reviews: []boardcontract.WIPReview{{PR: "github.com/acme/demo#1", Task: "demo-review"}, {PR: "github.com/acme/demo#3"}, {PR: "github.com/acme/demo#4"}},
		Stale:   []string{"demo-stale"},
	}
	seats := map[boardcontract.WIPSeat]bool{}
	for _, seat := range facts.Seats {
		seats[seat] = true
	}
	if len(facts.Seats) != 4 || !seats[boardcontract.WIPSeat{Session: "s1", Handle: "builder"}] || !seats[boardcontract.WIPSeat{Session: "s2", Handle: "builder"}] {
		t.Errorf("seats = %+v", facts.Seats)
	}
	facts.Seats = nil
	if !reflect.DeepEqual(facts, want) {
		got, _ := json.Marshal(facts)
		expected, _ := json.Marshal(want)
		t.Errorf("got  %s\nwant %s", got, expected)
	}
}

func TestWIPFactsNeedACompleteMergeWindow(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	for name, change := range map[string]func(*Result, *Config){
		"cut list":        func(r *Result, _ *Config) { r.Coverage.Window = "merged PRs since yesterday" },
		"skipped records": func(r *Result, _ *Config) { r.Coverage.Skipped = 1 },
		"short setting":   func(_ *Result, cfg *Config) { cfg.ShippedWindow = 24 * time.Hour },
		"source off":      func(r *Result, _ *Config) { *r = Result{Status: StatusDisabled} },
	} {
		s, cfg := wipTestSnapshot(now), DefaultConfig()
		change(&s.Input.Results[2].Result, &cfg)
		facts, err := wipFacts(s, cfg, now)
		if err != nil || facts.Merged != nil {
			t.Errorf("%s: merged = %v, err = %v", name, facts.Merged, err)
		}
	}
}

// PR #3150 finding 5: a pass with a failed read still published a decision.
func TestPublishWIPFactsKeepsTheLastGoodRead(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	store := Store{Dir: t.TempDir()}
	path := filepath.Join(store.Dir, filepath.Base(boardcontract.WIPFactsPath))
	read := func() time.Time {
		t.Helper()
		raw, err := os.ReadFile(path)
		var facts boardcontract.WIPFacts
		if err != nil || json.Unmarshal(raw, &facts) != nil {
			t.Fatalf("facts %s: %v", raw, err)
		}
		return facts.ObservedAt
	}
	if err := store.PublishWIPFacts(wipTestSnapshot(now), DefaultConfig(), now); err != nil {
		t.Fatal(err)
	}
	first := read()
	if info, err := os.Stat(path); err != nil || info.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Fatalf("mode %v, err %v", info.Mode(), err)
	}
	for i, name := range []string{"amq", "beads", "github"} {
		s := wipTestSnapshot(now.Add(time.Minute))
		s.Input.Results[i].Result.ReadFailed = true
		if err := store.PublishWIPFacts(s, DefaultConfig(), now.Add(time.Minute)); err == nil {
			t.Errorf("published after %s did not read", name)
		}
	}
	// An older pass that finishes late does not win.
	if err := store.PublishWIPFacts(wipTestSnapshot(now.Add(-time.Minute)), DefaultConfig(), now); err != nil {
		t.Fatal(err)
	}
	if got := read(); !got.Equal(first) {
		t.Fatalf("facts moved from %s to %s", first, got)
	}
	if err := store.PublishWIPFacts(wipTestSnapshot(now.Add(time.Minute)), DefaultConfig(), now.Add(time.Minute)); err != nil || !read().After(first) {
		t.Fatalf("a newer read did not replace the facts: %v", err)
	}
}
