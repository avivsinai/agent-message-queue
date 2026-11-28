package board

import (
	"strings"
	"testing"
	"time"
)

// Live board 2026-11-28 (bead agent-message-queue-sfci row (a)): a bead
// whose work is finished and a pull request merged for it each kept their
// own card — the bead In progress, the PR In review — instead of one card.
// One same-work group is one card: the tracker item IS the card (its
// title, plain line, owner); the merged PR becomes a fact line, and the
// card's stage is the furthest proven: shipped.
func TestFlowDoneBeadAndMergedPRAreOneShippedCard(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	s := Snapshot{Tasks: map[string]Task{}, Facts: map[string]AliasFact{}, Messages: map[string]Message{}}

	prRef, _ := GitHubRepoRef("acme/app", 1664)
	merged := Item{Ref: prRef, Title: "One needs-you rule", State: StateDone, Structural: true,
		Owner: Owner{Kind: OwnerAgent, Handle: "worker"},
		Evidence: []Evidence{
			{Field: "type", Value: ForgePullRequest},
			{Field: "checks", Value: "SUCCESS"},
			{Field: "mergedAt", At: now.Add(-24 * time.Hour)},
		}}

	alias := "beads:/work/.beads:x36b.10"
	fact := Item{Source: "beads", Namespace: "/work/.beads", Ref: Ref{Kind: RefBead, ID: "x36b.10"},
		Title: "x36b.10", State: StateDone, Structural: true,
		Owner:     Owner{Kind: OwnerAgent, Handle: "worker"},
		Reason:    Reason{Field: "status", Since: now.Add(-48 * time.Hour)},
		Relations: []Relation{{Kind: RelationSameWork, To: prRef, Basis: "external_ref"}},
		Evidence:  []Evidence{{Field: "closed_at", At: now.Add(-24 * time.Hour)}}}
	s.Tasks["task-x36b"] = Task{ID: "task-x36b", Title: "One needs-you rule and an honest queue", Authority: alias, Aliases: []string{alias}}
	s.Facts[alias] = AliasFact{Alias: alias, Fact: fact, ObservedAt: now}
	s.Input.Results = []NamedResult{{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: []Item{merged}}}}

	m := s.Project(DefaultConfig(), now, "test")
	stages := map[string]Stage{}
	for _, v := range m.Flow {
		for _, id := range v.CardIDs {
			stages[id] = v.ID
		}
	}
	if stages["task-x36b"] != StageShipped {
		t.Fatalf("the done bead with its merged PR is in %q, want shipped; stages=%v", stages["task-x36b"], stages)
	}
	for id := range stages {
		if id == prRef.String() {
			t.Errorf("the merged PR kept its own card beside the bead card")
		}
	}
	card := m.FlowCards()["task-x36b"]
	if len(card.Items) != 2 {
		t.Fatalf("card holds %d items, want the bead and the merged PR", len(card.Items))
	}
	// Ruling 2: the merged PR becomes a fact line on the card.
	want := "PR #1664"
	found := false
	for _, f := range card.Facts {
		if strings.Contains(f, want) {
			found = true
		}
	}
	if !found {
		t.Errorf("card facts = %v, want a line naming %s", card.Facts, want)
	}
}
