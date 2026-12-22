package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestResolveInstructionCoordinator(t *testing.T) {
	roster := []board.RosterEntry{{Session: "hub", Handle: "coordinator", Role: "coordinator", ValidHandle: true}}
	root := publishInstructionCoordinatorBoard(t, roster)
	defer func() { _ = root.Close() }()
	useTestBoardCompanion(t)
	route, source, err := resolveInstructionCoordinator(root, nil)
	if err != nil || source != "published_role" || route.Session != "hub" || route.Handle != "coordinator" {
		t.Fatalf("route = %+v, source = %q, err = %v", route, source, err)
	}

	home, err := amqhome.Dir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, board.ConfigFile), []byte(`{"liveness_window":"1ns"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err = resolveInstructionCoordinator(root, nil)
	if err == nil || !strings.Contains(err.Error(), "start the board, or pass --to") || exitcode.GetExitCode(err) != exitcode.ExitActionRequired {
		t.Fatalf("stale route err = %v", err)
	}
}

func TestResolveInstructionCoordinatorExplicitRouteBypassesBoard(t *testing.T) {
	explicit := board.TeamCoordinator{Session: "explicit", Handle: "recipient"}
	route, source, err := resolveInstructionCoordinator(nil, &explicit)
	if err != nil || source != "flag" || route != explicit {
		t.Fatalf("route = %+v, source = %q, err = %v", route, source, err)
	}
}

func publishInstructionCoordinatorBoard(t *testing.T, roster []board.RosterEntry) *fsq.DeliveryRoot {
	t.Helper()
	clearSendMailboxTestEnv(t)
	t.Setenv("HOME", t.TempDir())
	base := sessionRoot(t, t.TempDir(), "", "source", "coordinator")
	store := staleBoardStore(t, base)
	if err := store.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	initial, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	sessions := []board.SessionInfo{{Name: "hub", Path: filepath.Join(base, "hub")}}
	published, err := store.CommitState(t.Context(), board.Acquisition{ProjectID: initial.ProjectID, Input: board.Input{Now: now, Results: []board.NamedResult{
		{Name: "amq", Result: board.Result{Status: board.StatusOK, ObservedAt: now, AMQ: &board.AMQContext{BaseRoot: base, Sessions: sessions}, Roster: roster}},
		{Name: "amq-history", Result: board.Result{Status: board.StatusOK, ObservedAt: now}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.WriteFreshness(published, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	home, err := amqhome.EnsureDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "board-host-id"), []byte(store.HostID), 0o600); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(base, identity)
	if err != nil {
		t.Fatal(err)
	}
	return root
}
