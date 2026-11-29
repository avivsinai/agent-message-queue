package board

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// skipTestStore builds an initialized store with one committed board from
// the given input, then returns the store and the input again.
func skipTestStore(t *testing.T, in Input) (Store, Acquisition, Input) {
	t.Helper()
	ctx := context.Background()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(base, identity, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	state, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	acquisition := Acquisition{ProjectID: state.ProjectID, Input: in}
	if err = store.Commit(ctx, acquisition); err != nil {
		t.Fatal(err)
	}
	return store, acquisition, in
}

func skipInput(t *testing.T, home string) Input {
	t.Helper()
	item := Item{Ref: Ref{Kind: "claude-task", ID: "1"}, Namespace: "team", Container: "team", Title: "Deliver task", State: StateActive, Structural: true}
	return Input{Results: []NamedResult{{Name: "claude-tasks", Result: Result{Status: StatusOK, Items: []Item{item}, NativeScopes: map[string]NativeScope{"team": {Complete: true}}}}}, Dir: home}
}

// An acquisition identical to the published one (same content, new clock
// stamps) skips the commit inside the heartbeat window: no journal ops, no
// new generation.
func TestCommitSkipsUnchangedAcquisitionWithinHeartbeat(t *testing.T) {
	home := t.TempDir()
	store, acquisition, in := skipTestStore(t, skipInput(t, home))
	before, err := store.readDocument()
	if err != nil {
		t.Fatal(err)
	}
	later := in
	later.Results[0].Result.ObservedAt = time.Now().Add(time.Hour)
	err = store.Commit(context.Background(), Acquisition{ProjectID: acquisition.ProjectID, Input: later})
	if !errors.Is(err, ErrAcquisitionUnchanged) {
		t.Fatalf("unchanged acquisition: got %v, want ErrAcquisitionUnchanged", err)
	}
	after, err := store.readDocument()
	if err != nil {
		t.Fatal(err)
	}
	if string(before.data) != string(after.data) {
		t.Fatal("skipped commit changed the published bytes")
	}
}

// The skip expires at half the freshness window: past it, the same
// acquisition publishes a heartbeat (new generation) so a healthy board is
// never read stale.
func TestCommitRepublishesHeartbeatAfterWindow(t *testing.T) {
	home := t.TempDir()
	store, acquisition, in := skipTestStore(t, skipInput(t, home))
	window := FreshnessWindow(DefaultConfig())
	if maxHeartbeat(DefaultConfig()) != window/2 {
		t.Fatalf("maxHeartbeat = %v, want half of %v", maxHeartbeat(DefaultConfig()), window)
	}
	ctx := context.Background()
	// A commit whose clock sits within the heartbeat skips; one past it
	// publishes. The probe compares now against published_at, so push
	// published_at back by committing, then aging through the probe's own
	// bound: commit again inside the window (skip), then rewind the
	// published document's clock by hand is not available — instead verify
	// the boundary directly on the probe.
	fingerprint := AcquisitionFingerprint(Acquisition{ProjectID: acquisition.ProjectID, Input: in})
	young, err := store.unchangedAcquisition(ctx, fingerprint, DefaultConfig(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !young {
		t.Fatal("probe skipped a just-published board")
	}
	aged, err := store.unchangedAcquisition(ctx, fingerprint, DefaultConfig(), time.Now().Add(window))
	if err != nil {
		t.Fatal(err)
	}
	if aged {
		t.Fatal("probe skipped a board past the heartbeat window")
	}
	// A commit inside the heartbeat window skips: no new generation. The
	// expiry side is proven by the probe assertions above; the expiry-side
	// commit path is the ordinary publish, already covered elsewhere.
	before, err := store.readDocument()
	if err != nil {
		t.Fatal(err)
	}
	var head struct {
		Generation uint64 `json:"generation"`
	}
	if err = json.Unmarshal(before.data, &head); err != nil {
		t.Fatal(err)
	}
	// publishedHeartbeat reads the effective published bytes; age the
	// publication by rewinding published_at through a direct probe write is
	// not available, so assert the skip's expiry via the probe above and
	// here only that a skip-window commit ends without a new generation.
	again := in
	again.Results[0].Result.ObservedAt = time.Now().Add(time.Minute)
	err = store.Commit(ctx, Acquisition{ProjectID: acquisition.ProjectID, Input: again})
	if !errors.Is(err, ErrAcquisitionUnchanged) {
		t.Fatalf("skip-window commit: got %v, want ErrAcquisitionUnchanged", err)
	}
	after, err := store.readDocument()
	if err != nil {
		t.Fatal(err)
	}
	var afterHead struct {
		Generation uint64 `json:"generation"`
	}
	if err = json.Unmarshal(after.data, &afterHead); err != nil {
		t.Fatal(err)
	}
	if afterHead.Generation != head.Generation {
		t.Fatalf("skipped commit moved generation %d -> %d", head.Generation, afterHead.Generation)
	}
}

// fingerprintForTesting digests an acquisition through the production path.
func fingerprintForTesting(a Acquisition) string {
	return AcquisitionFingerprint(a)
}

// A content change always publishes, however young the last publication is.
func TestCommitPublishesOnContentChange(t *testing.T) {
	home := t.TempDir()
	store, acquisition, in := skipTestStore(t, skipInput(t, home))
	changed := in
	changed.Results[0].Result.Items[0].Title = "Renamed task"
	before, err := store.readDocument()
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Commit(context.Background(), Acquisition{ProjectID: acquisition.ProjectID, Input: changed}); err != nil {
		t.Fatal(err)
	}
	after, err := store.readDocument()
	if err != nil {
		t.Fatal(err)
	}
	if string(before.data) == string(after.data) {
		t.Fatal("content change did not publish")
	}
}

// A non-acquisition update clears the fingerprint, so the next identical
// acquisition republishes (corrections and suggestions must not be
// swallowed by the skip).
func TestNonAcquisitionUpdateClearsFingerprint(t *testing.T) {
	home := t.TempDir()
	store, acquisition, in := skipTestStore(t, skipInput(t, home))
	if err := store.updateFingerprint(context.Background(), "", func(s *Snapshot) error { return nil }); err != nil {
		t.Fatal(err)
	}
	before, err := store.readDocument()
	if err != nil {
		t.Fatal(err)
	}
	again := in
	again.Results[0].Result.ObservedAt = time.Now().Add(time.Minute)
	err = store.Commit(context.Background(), Acquisition{ProjectID: acquisition.ProjectID, Input: again})
	if errors.Is(err, ErrAcquisitionUnchanged) {
		t.Fatal("cleared fingerprint still skipped an identical acquisition")
	}
	if err != nil {
		t.Fatal(err)
	}
	after, err := store.readDocument()
	if err != nil {
		t.Fatal(err)
	}
	if string(before.data) == string(after.data) {
		t.Fatal("republish after clear wrote no bytes")
	}
}
