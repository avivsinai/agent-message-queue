package board

import (
	"strings"
	"testing"
	"time"
)

// The facts line renders on every face that shows the card (bead
// agent-message-queue-sfci ruling 2): the summary is the card's 3rd line,
// the facts line its 4th, one entry per forge member.
func TestHTMLFlowCardShowsFactsLine(t *testing.T) {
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
	var page strings.Builder
	if err := WriteHTML(&page, m, "amq-board --html"); err != nil {
		t.Fatal(err)
	}
	html := page.String()
	for _, want := range []string{
		`<span class="card-fact">PR #1664 ● merged ● CI green</span>`,
		`<li>PR #1664 ● merged ● CI green</li>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("the card face does not show the facts line %q", want)
		}
	}
}

// The epic line renders on the faces (bead agent-message-queue-sfci
// ruling 3): a child card says "Part of: <title> (<d> of <t> done)".
func TestHTMLChildCardShowsPartOfLine(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	s := Snapshot{Tasks: map[string]Task{}, Facts: map[string]AliasFact{}, Messages: map[string]Message{}}
	parentRef := Ref{Kind: RefBead, ID: "x36b"}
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
	add("task-child-1", "x36b.10", StateActive, Relation{Kind: RelationRelated, To: parentRef, Basis: "parent-child"})
	add("task-child-2", "x36b.11", StateDone, Relation{Kind: RelationRelated, To: parentRef, Basis: "parent-child"})
	add("task-epic", "x36b", StateActive)

	m := s.Project(DefaultConfig(), now, "test")
	var page strings.Builder
	if err := WriteHTML(&page, m, "amq-board --html"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page.String(), `Part of: x36b (1 of 2 done)`) {
		t.Error("the child card does not say Part of with the epic's progress")
	}
}
