package board

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

// An epic that has children is not a card on Flow (bead
// agent-message-queue-sfci ruling E; RATIFIED: epics are not cards); its
// children carry "Part of". An epic with no children is a card like any
// task.
func TestEpicWithChildrenStaysOffFlow(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	s := Snapshot{Tasks: map[string]Task{}, Facts: map[string]AliasFact{}, Messages: map[string]Message{}}
	add := func(task, id string, state State, epic bool, relations ...Relation) {
		alias := "beads:/work/.beads:" + id
		fact := Item{Source: "beads", Namespace: "/work/.beads", Ref: Ref{Kind: RefBead, ID: id},
			Title: id, State: state, Structural: true,
			Owner:     Owner{Kind: OwnerAgent, Handle: "worker"},
			Reason:    Reason{Field: "status", Since: now.Add(-time.Hour)},
			Relations: relations}
		if epic {
			fact.Evidence = []Evidence{{Field: "issue_type", Value: "epic", At: now.Add(-time.Hour)}}
		}
		s.Tasks[task] = Task{ID: task, Title: id, Authority: alias, Aliases: []string{alias}}
		s.Facts[alias] = AliasFact{Alias: alias, Fact: fact, ObservedAt: now}
	}
	parentRef := Ref{Kind: RefBead, ID: "x36b"}
	add("task-child", "x36b.10", StateActive, false, Relation{Kind: RelationRelated, To: parentRef, Basis: "parent-child"})
	add("task-epic", "x36b", StateActive, true)
	m := s.Project(DefaultConfig(), now, "test")
	stages := map[string]Stage{}
	for _, v := range m.Flow {
		for _, id := range v.CardIDs {
			stages[id] = v.ID
		}
	}
	if _, ok := stages["task-epic"]; ok {
		t.Errorf("the epic with a child sits on Flow: %v", stages)
	}
	if _, ok := stages["task-child"]; !ok {
		t.Errorf("the child vanished from Flow")
	}

	// An epic with no children is a card like any task.
	s2 := Snapshot{Tasks: map[string]Task{}, Facts: map[string]AliasFact{}, Messages: map[string]Message{}}
	add2 := func(task, id string) {
		alias := "beads:/work/.beads:" + id
		fact := Item{Source: "beads", Namespace: "/work/.beads", Ref: Ref{Kind: RefBead, ID: id},
			Title: id, State: StateActive, Structural: true,
			Owner:    Owner{Kind: OwnerAgent, Handle: "worker"},
			Reason:   Reason{Field: "status", Since: now.Add(-time.Hour)},
			Evidence: []Evidence{{Field: "issue_type", Value: "epic", At: now.Add(-time.Hour)}}}
		s2.Tasks[task] = Task{ID: task, Title: id, Authority: alias, Aliases: []string{alias}}
		s2.Facts[alias] = AliasFact{Alias: alias, Fact: fact, ObservedAt: now}
	}
	add2("task-lone-epic", "y1")
	m2 := s2.Project(DefaultConfig(), now, "test")
	stages2 := map[string]Stage{}
	for _, v := range m2.Flow {
		for _, id := range v.CardIDs {
			stages2[id] = v.ID
		}
	}
	if _, ok := stages2["task-lone-epic"]; !ok {
		t.Errorf("the childless epic is not a card: %v", stages2)
	}
}

// The facts lines reach the text face too (ruling H): a joined card's PR
// facts line prints under the card line, same words as the HTML face.
func TestFlowTextFacePrintsFactLines(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	s := Snapshot{Tasks: map[string]Task{}, Facts: map[string]AliasFact{}, Messages: map[string]Message{}}
	prRef, _ := GitHubRepoRef("acme/app", 1664)
	merged := Item{Ref: prRef, Title: "One needs-you rule", State: StateDone, Structural: true,
		Owner:    Owner{Kind: OwnerAgent, Handle: "worker"},
		Evidence: []Evidence{{Field: "type", Value: ForgePullRequest}, {Field: "checks", Value: "SUCCESS"}, {Field: "mergedAt", At: now.Add(-24 * time.Hour)}}}
	alias := "beads:/work/.beads:x36b.10"
	fact := Item{Source: "beads", Namespace: "/work/.beads", Ref: Ref{Kind: RefBead, ID: "x36b.10"},
		Title: "x36b.10", State: StateDone, Structural: true,
		Owner:     Owner{Kind: OwnerAgent, Handle: "worker"},
		Reason:    Reason{Field: "status", Since: now.Add(-48 * time.Hour)},
		Relations: []Relation{{Kind: RelationSameWork, To: prRef, Basis: "external_ref"}},
		Evidence:  []Evidence{{Field: "closed_at", At: now.Add(-24 * time.Hour)}}}
	s.Tasks["task-x36b"] = Task{ID: "task-x36b", Title: "One needs-you rule", Authority: alias, Aliases: []string{alias}}
	s.Facts[alias] = AliasFact{Alias: alias, Fact: fact, ObservedAt: now}
	s.Input.Results = []NamedResult{{Name: "github", Result: Result{Status: StatusOK, ObservedAt: now, Items: []Item{merged}}}}
	m := s.Project(DefaultConfig(), now, "test")
	var out bytes.Buffer
	if err := WriteViewText(&out, m, "flow"); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if !strings.Contains(text, "PR #1664") {
		t.Errorf("the text face has no PR facts line:\n%s", text)
	}
}
