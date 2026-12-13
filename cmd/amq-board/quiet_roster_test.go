package main

import (
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func TestQuietFloorUsesThePinnedNamedSession(t *testing.T) {
	t.Parallel()
	base := filepath.Join(string(filepath.Separator), "project", ".agent-mail")
	root := filepath.Join(base, "session1")
	state := board.Snapshot{Input: board.Input{Results: []board.NamedResult{{
		Name: "amq", Result: board.Result{
			AMQ: &board.AMQContext{Sessions: []board.SessionInfo{{Name: "session1", Path: root}}},
			Roster: []board.RosterEntry{
				{Session: "session1", Handle: "floor", ValidHandle: true},
				{Session: "session2", Handle: "another", ValidHandle: true},
			},
		},
	}}}}
	session, roster, err := heldFloorRoster(state, "session1", root)
	if err != nil || session != "session1" || len(roster) != 1 || roster[0].Handle != "floor" {
		t.Fatalf("pinned floor = %q, %+v, %v", session, roster, err)
	}
	if _, _, err := heldFloorRoster(state, "session1", base); err == nil {
		t.Fatal("the base root incorrectly selected a named session")
	}
}
