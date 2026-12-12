package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestServeReloadErrorUsesFixedPublicReason(t *testing.T) {
	base := t.TempDir()
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(base, identity, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	initial, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(t.TempDir(), "private-store")
	if err := os.MkdirAll(filepath.Join(private, "snapshot.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	store.Dir = private
	cache := &serveSnapshot{store: &store, now: time.Now, generation: initial.Generation, state: initial}
	var logs, privateLogs bytes.Buffer
	previousLog, previousFlags := log.Writer(), log.Flags()
	log.SetOutput(&privateLogs)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(previousLog); log.SetFlags(previousFlags) })
	logf := func(format string, args ...any) { fmt.Fprintf(&logs, format+"\n", args...) }
	model := cache.load(ctx, board.DefaultFileConfig(), logf, func() {})
	if !strings.Contains(privateLogs.String(), private) {
		t.Fatalf("private snapshot reload log lost the raw path: %q", privateLogs.String())
	}
	const want = "Published snapshot could not be reloaded"
	modelJSON, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	paneJSON, err := board.PaneJSON(model)
	if err != nil {
		t.Fatal(err)
	}
	for face, data := range map[string][]byte{"model.json": modelJSON, "pane.json": paneJSON, "log": logs.Bytes()} {
		if bytes.Contains(data, []byte(private)) {
			t.Errorf("%s exposes private path %q", face, private)
		}
	}
	if !bytes.Contains(modelJSON, []byte(want)) || !bytes.Contains(paneJSON, []byte(want)) {
		t.Fatalf("fixed reload reason missing from public faces: %s", modelJSON)
	}
}

// Peer review, 2026-11-29: an unchanged cached model skipped the generation
// probe, hiding a publication in the same clock bucket.
func TestServeReadPicksUpNewGenerationWithinClockBucket(t *testing.T) {
	t.Parallel()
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
	cache := &serveSnapshot{store: &store, now: time.Now, generation: initial.Generation, state: initial}
	l := board.Live{Load: func() (board.FileConfig, []string) { return board.DefaultFileConfig(), nil }, Now: time.Now, Ctx: ctx,
		Logf:       func(string, ...any) {},
		Build:      serveBuilder(cache, time.Now, t.Logf, func() { t.Error("unexpected stop") }),
		ReadyBytes: cache.ready,
	}
	l.ReadRequests()
	l.Refresh(ctx, false)
	h := l.Handler("token", "host")
	get := func() board.Model {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "http://host/token/model.json", nil))
		var m board.Model
		if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	first := get()
	if first.Generation != initial.Generation {
		t.Fatalf("initial generation %d", first.Generation)
	}
	_, err = store.CommitState(ctx, board.Acquisition{ProjectID: initial.ProjectID, Input: initial.Input})
	if err != nil {
		t.Fatal(err)
	}
	after := get()
	if after.Generation == initial.Generation {
		t.Fatalf("new publication missed: still generation %d", after.Generation)
	}
	// The reader owns the request cache outside the publication too.
	if cache.memo == nil {
		t.Fatal("new generation lost its request index memo")
	}
}

// Gate review, 2026-11-29: an error publication must not remain after the
// failure clears in the same bucket; retained degraded bytes are not fresh.
func TestServeReadRecoversWithinClockBucket(t *testing.T) {
	// Serial: this redirects the process-global default logger (log.SetOutput /
	// log.SetFlags) into a buffer and asserts on its contents. Under t.Parallel
	// sibling log calls write into the buffer and the flag change leaks to
	// siblings. The global logger is shared state, so this test cannot run in
	// parallel. Introduced by #2314 after #2301.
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
	cache := &serveSnapshot{store: &store, now: time.Now, generation: initial.Generation, state: initial}
	l := board.Live{Load: func() (board.FileConfig, []string) { return board.DefaultFileConfig(), nil }, Now: time.Now, Ctx: ctx,
		Logf: func(string, ...any) {}, Build: serveBuilder(cache, time.Now, t.Logf, func() { t.Error("unexpected stop") }), ReadyBytes: cache.ready}
	l.ReadRequests()
	l.Refresh(ctx, false)
	h := l.Handler("token", "host")
	get := func() board.Model {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "http://host/token/model.json", nil))
		var m board.Model
		if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	writePending := filepath.Join(store.Dir, "write-pending")
	if err := os.WriteFile(writePending, []byte("journal append pending\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var privateLogs bytes.Buffer
	previousLog, previousFlags := log.Writer(), log.Flags()
	log.SetOutput(&privateLogs)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(previousLog); log.SetFlags(previousFlags) })
	if m := get(); !hasDegradedBoardSource(m) {
		t.Fatal("interrupted publication was not shown as degraded")
	}
	if !strings.Contains(privateLogs.String(), "board publication interrupted") {
		t.Fatalf("private generation probe log lost the raw cause: %q", privateLogs.String())
	}
	if err := os.Remove(writePending); err != nil {
		t.Fatal(err)
	}
	if m := get(); hasDegradedBoardSource(m) {
		t.Fatal("degraded bytes remained cached after the publication recovered")
	}
}

func TestServeModelHistoryMemoReturnsIndependentModels(t *testing.T) {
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
	now := initial.PublishedAt.Add(time.Minute).UTC()
	_, err = store.CommitState(ctx, board.Acquisition{ProjectID: initial.ProjectID, Input: board.Input{Now: now, Results: []board.NamedResult{
		{Name: "amq-history", Result: board.Result{Status: board.StatusOK, ObservedAt: now}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	cache := &serveSnapshot{store: &store, now: func() time.Time { return now }}
	const readers = 16
	models := make([]board.Model, readers)
	var wg sync.WaitGroup
	for i := range readers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cfg := board.DefaultFileConfig()
			cfg.Board.StaleAfter = time.Duration(i+1) * time.Hour
			models[i] = cache.load(ctx, cfg, t.Logf, func() { t.Error("unexpected stop") })
		}()
	}
	wg.Wait()
	for i := range models {
		if models[i].Models == nil {
			t.Fatalf("reader %d lost model history", i)
		}
	}
	baseline, err := json.Marshal(models[0].Models)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i < readers; i++ {
		models[i].Models.Window.UnknownCode = "caller-mutation"
		models[i].Models.Notes = append(models[i].Models.Notes, "caller-mutation")
		got, err := json.Marshal(models[0].Models)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(baseline) {
			t.Fatalf("reader %d mutated reader 0", i)
		}
	}
}

func hasDegradedBoardSource(m board.Model) bool {
	for _, s := range m.Sources {
		if s.Name == "board-state" && s.Status == board.StatusDegraded {
			return true
		}
	}
	return false
}

// Review, 2026-11-29: serve's cached model kept a stale unread age and missed
// the stalled-seat threshold on a refresh with an unchanged generation.
func TestServeRefreshProjectsCachedSnapshotAtTheCurrentTime(t *testing.T) {
	t.Parallel()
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
	initial.Input.Results = []board.NamedResult{{Name: "amq", Result: board.Result{Status: board.StatusOK, ObservedAt: start, AMQ: &board.AMQContext{Sessions: []board.SessionInfo{{Name: "sample", Path: base}}}, Roster: []board.RosterEntry{{Handle: "worker", Session: "sample", ValidHandle: true, Counted: true, UnreadCount: 1, OldestUnreadAgeSeconds: 1500, EligibleCount: 1, OldestEligibleUnreadAgeSeconds: 1500, LastSentAt: start.Add(-time.Hour), PresenceSource: "notifier_live"}}}}}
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
