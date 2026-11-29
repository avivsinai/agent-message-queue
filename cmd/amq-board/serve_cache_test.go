package main

import (
	"context"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"path/filepath"
)

// Review, 2026-11-29: serve's cached model kept a stale unread age and missed
// the stalled-seat threshold on a refresh with an unchanged generation.
func TestServeRefreshProjectsCachedSnapshotAtTheCurrentTime(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(base, identity, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err = store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	initial, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	start := initial.PublishedAt
	initial.Input.Results = []board.NamedResult{{Name: "amq", Result: board.Result{Status: board.StatusOK, ObservedAt: start, AMQ: &board.AMQContext{Sessions: []board.SessionInfo{{Name: "sample", Path: base}}}, Roster: []board.RosterEntry{{Handle: "worker", Session: "sample", ValidHandle: true, Counted: true, UnreadCount: 1, OldestUnreadAgeSeconds: 1500, LastSentAt: start.Add(-time.Hour), PresenceSource: "notifier_live"}}}}}
	if _, err = store.CommitState(ctx, board.Acquisition{ProjectID: initial.ProjectID, Input: initial.Input}); err != nil {
		t.Fatal(err)
	}
	initial, err = store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	now := start
	build := serveBuilder(&serveSnapshot{store: &store, generation: initial.Generation, state: initial}, func() time.Time { return now }, t.Logf, func() { t.Fatal("unexpected stop") })
	cfg := board.DefaultFileConfig()
	first := build(ctx, cfg, false)
	if len(first.Stations) != 1 {
		t.Fatalf("stations = %d, want 1", len(first.Stations))
	}
	now = start.Add(6 * time.Minute)
	later := build(ctx, cfg, false)
	if later.Stations[0].State != board.StationStalled {
		t.Fatalf("state = %s, want stalled at the current projection time", later.Stations[0].State)
	}
	if got, want := later.Stations[0].OldestUnreadAgeSeconds, 1860.0; got != want {
		t.Fatalf("unread age = %.0fs, want %.0fs", got, want)
	}
}
