package main

import (
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func TestAnchorExactTaskIDWins(t *testing.T) {
	t.Parallel()
	m := board.Model{
		Catalogue: []board.TaskCatalogueEntry{{ID: "task-b", AdmissionAnchors: []string{"task-a"}}},
		Columns:   []board.ColumnView{{Cards: []board.Card{{ID: "task-b", Title: "B"}, {ID: "task-a", Title: "A"}}}},
	}
	c, err := taskCard(m, "task-a")
	if err != nil || c.ID != "task-a" {
		t.Fatalf("exact ID lost to an anchor: %q %v", c.ID, err)
	}
	c, err = taskCard(m, "task-b")
	if err != nil || c.ID != "task-b" {
		t.Fatalf("exact ID: %q %v", c.ID, err)
	}
}

func TestAnchorResolvesAndRefusesAmbiguity(t *testing.T) {
	t.Parallel()
	const anchor = "beads:.beads:demo-1"
	one := board.Model{
		Catalogue: []board.TaskCatalogueEntry{{ID: "task-b", AdmissionAnchors: []string{anchor}}},
		Columns:   []board.ColumnView{{Cards: []board.Card{{ID: "task-b", Title: "B"}, {ID: "task-c", Title: "C"}}}},
	}
	if c, err := taskCard(one, anchor); err != nil || c.ID != "task-b" {
		t.Fatalf("anchor did not resolve: %q %v", c.ID, err)
	}
	two := one
	two.Catalogue = append(two.Catalogue, board.TaskCatalogueEntry{ID: "task-c", AdmissionAnchors: []string{anchor}})
	if c, err := taskCard(two, anchor); err == nil {
		t.Fatalf("ambiguous anchor selected %q", c.ID)
	}
}
