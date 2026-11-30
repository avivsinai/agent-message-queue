package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

// Store-gate review: reading a quiet watch's fresh stamp must not re-age an
// individual AMQ unread measurement, and retro accepts the same stamp.
func TestWatchCommandReadsACompletedQuietPass(t *testing.T) {
	run, _ := watchFixture(t)
	state, err := run.store.ReadContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	published := state.PublishedAt
	result := board.Result{Status: board.StatusOK, ObservedAt: published, AMQ: &board.AMQContext{Sessions: []board.SessionInfo{{Name: "s1", Path: run.store.BaseRoot}}}, Roster: []board.RosterEntry{
		{Session: "s1", Handle: "lead", ValidHandle: true, Counted: true, UnreadCount: 1, OldestUnreadAgeSeconds: 301, EligibleCount: 1, OldestEligibleUnreadAgeSeconds: 301, LastReadAt: published.Add(-time.Hour), PresenceSource: "notifier_live"},
	}}
	state, err = run.store.CommitState(context.Background(), board.Acquisition{ProjectID: state.ProjectID, Input: board.Input{Dir: run.dir, Now: published, Results: []board.NamedResult{{Name: "amq", Result: result}}}})
	if err != nil {
		t.Fatal(err)
	}
	run.held, run.hasHeld = state, true
	later := published.Add(31 * time.Minute)
	run.env.Now = func() time.Time { return later }
	run.loader.Now = func() time.Time { return later }
	if err := run.store.WriteFreshness(state, later); err != nil {
		t.Fatal(err)
	}
	model := run.held.ProjectFresh(board.DefaultConfig(), later, "test", run.store.Freshness())
	if len(model.Stations) != 1 || model.Stations[0].OldestUnreadAgeSeconds != 2161 || model.Stations[0].State != board.StationStalled {
		t.Fatalf("unread observation was rewritten instead of aged: %+v", model.Stations)
	}
	for _, result := range model.Sources {
		if result.Name == "amq" && !result.ObservedAt.Equal(published) {
			t.Fatalf("confirmation rewrote the source measurement: %+v", result)
		}
	}
	oldOut := os.Stdout
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = write
	code := retroPublishedAt(state, board.DefaultFileConfig(), "14d", true, run.store.Freshness(), later)
	_ = write.Close()
	os.Stdout = oldOut
	out, _ := io.ReadAll(read)
	_ = read.Close()
	var report struct {
		PublishedAt time.Time `json:"published_at"`
		Requests    int       `json:"requests"`
	}
	if err := json.Unmarshal(out, &report); err != nil || code != 0 || report.Requests != 0 || !report.PublishedAt.Equal(later) {
		t.Fatalf("retro rejected the completed quiet pass: exit %d, report %+v, error %v, output %q", code, report, err, out)
	}
}
