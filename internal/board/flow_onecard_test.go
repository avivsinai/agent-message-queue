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

// An epic is not a card (bead agent-message-queue-sfci ruling 3): a child
// bead's card names its parent epic with the snapshot's progress.
func TestFlowChildCardNamesItsEpic(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	s := Snapshot{Tasks: map[string]Task{}, Facts: map[string]AliasFact{}, Messages: map[string]Message{}}
	add := func(task, id string, state State, relations ...Relation) {
		alias := "beads:/work/.beads:" + id
		fact := Item{Source: "beads", Namespace: "/work/.beads", Ref: Ref{Kind: RefBead, ID: id},
			Title: id, State: state, Structural: true,
			Owner: Owner{Kind: OwnerAgent, Handle: "worker"}, Relations: relations,
			Reason: Reason{Field: "status", Since: now.Add(-time.Hour)}}
		if state == StateDone {
			fact.Evidence = []Evidence{{Field: "closed_at", At: now.Add(-time.Hour)}}
		}
		s.Tasks[task] = Task{ID: task, Title: id, Authority: alias, Aliases: []string{alias}}
		s.Facts[alias] = AliasFact{Alias: alias, Fact: fact, ObservedAt: now}
	}
	parentRef := Ref{Kind: RefBead, ID: "x36b"}
	add("task-child-1", "x36b.10", StateActive, Relation{Kind: RelationRelated, To: parentRef, Basis: "parent-child"})
	add("task-child-2", "x36b.11", StateDone, Relation{Kind: RelationRelated, To: parentRef, Basis: "parent-child"})
	add("task-epic", "x36b", StateActive)

	m := s.Project(DefaultConfig(), now, "test")
	card := m.FlowCards()["task-child-1"]
	if card.Epic == nil {
		t.Fatalf("the child card names no epic")
	}
	if card.Epic.ID != "x36b" || card.Epic.Of != 2 || card.Epic.Done != 1 {
		t.Errorf("epic = %+v, want x36b, 1 of 2 done", card.Epic)
	}
	// The epic itself is not a card: no card carries its ref as its own
	// authority item with an epic issue type. (The epic bead's own card is
	// the epic's work; the ruling governs the child's words, which the
	// faces render from Epic.)
	if e := m.FlowCards()["task-epic"]; e.Epic != nil {
		t.Errorf("the epic bead's own card claims a parent: %+v", e.Epic)
	}
}
