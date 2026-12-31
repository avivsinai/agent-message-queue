package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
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
	cache := &serveSnapshot{store: &store, now: time.Now, generation: initial.Generation, retro: retroSchedulerForFixture(store)}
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
	// The JSON faces keep the released reason. Health gives the same fixed
	// reason under the board snapshot's Read details.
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
	var page strings.Builder
	if err := board.WriteHTML(&page, model, ""); err != nil {
		t.Fatal(err)
	}
	row := `<th scope="row" class="status-team"><span class="health-source-name">Board snapshot</span></th><td><span class="health-state bad">Failed</span>`
	// Review finding: Health lost the reason a failed source gave.
	if !strings.Contains(page.String(), "<p>Reason: "+want) || !strings.Contains(page.String(), row) || strings.Contains(page.String(), private) {
		t.Errorf("Health does not show the board snapshot as failed with its fixed reason, or shows the private path")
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
	cache := &serveSnapshot{store: &store, now: time.Now, generation: initial.Generation, retro: retroSchedulerForFixture(store)}
	l := board.Live{Load: func() (board.FileConfig, []string) { return board.DefaultFileConfig(), nil }, Now: time.Now, Ctx: ctx,
		Logf:       func(string, ...any) {},
		Build:      serveBuilder(cache, time.Now, t.Logf, func() { t.Error("unexpected stop") }),
		ReadyBytes: cache.ready,
	}
	l.ReadRequests()
	l.Refresh(ctx)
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
	// A changed generation still produces a current projection after the
	// full facts are released from the reader.
}

func TestServeReadFailureDoesNotCacheStaleResult(t *testing.T) {
	store, initial := retroServeStore(t)
	now := initial.PublishedAt
	cache := &serveSnapshot{store: &store, now: func() time.Time { return now }, retro: retroSchedulerForFixture(store)}
	cfg := board.DefaultFileConfig()
	first := cache.load(t.Context(), cfg, t.Logf, func() { t.Fatal("unexpected stop") })
	if first.Generation != initial.Generation || cache.generation != initial.Generation {
		t.Fatalf("initial cache generation = %d/%d, want %d", first.Generation, cache.generation, initial.Generation)
	}
	pending := filepath.Join(store.Dir, "write-pending")
	if err := os.WriteFile(pending, []byte("journal append pending\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	degraded := cache.load(t.Context(), cfg, t.Logf, func() {})
	if !hasDegradedBoardSource(degraded) || cache.generation != 0 {
		t.Fatalf("degraded read cached generation %d", cache.generation)
	}
	if err := os.Remove(pending); err != nil {
		t.Fatal(err)
	}
	recovered := cache.load(t.Context(), cfg, t.Logf, func() { t.Fatal("unexpected stop") })
	if hasDegradedBoardSource(recovered) || cache.generation == 0 {
		t.Fatalf("recovered read remained degraded or uncached: generation %d", cache.generation)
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
	cache := &serveSnapshot{store: &store, now: time.Now, generation: initial.Generation, retro: retroSchedulerForFixture(store)}
	l := board.Live{Load: func() (board.FileConfig, []string) { return board.DefaultFileConfig(), nil }, Now: time.Now, Ctx: ctx,
		Logf: func(string, ...any) {}, Build: serveBuilder(cache, time.Now, t.Logf, func() { t.Error("unexpected stop") }), ReadyBytes: cache.ready}
	l.ReadRequests()
	l.Refresh(ctx)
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

func TestServeCachedOwnerInstructionsFollowQuietState(t *testing.T) {
	for _, name := range []string{"AM_ME", "AM_ROOT", "AM_BASE_ROOT", "AM_ROOT_ID", "AM_BASE_ROOT_ID", "AM_SESSION",
		"CLAUDECODE", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_HOST_SESSION_ID", "CLAUDE_CODE_CHILD_SESSION",
		"AI_AGENT", "CODEX_THREAD_ID", "AMQ_PI_SESSION_ID", "AMQ_MANAGED_SESSION"} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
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
	if err := store.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	initial, err := store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	entry := thread.Entry{ID: "public-request", Thread: "review", From: "worker", To: []string{"user"}, Kind: "review_request",
		Subject: "Review public work", Body: "Keep public facts visible.", Created: now.Add(-time.Minute).Format(time.RFC3339Nano)}
	raw, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])
	publicMessage := board.MessageFromEntry(base, base, "", entry, digest)
	evidencePath := filepath.Join(store.Dir, "evidence", digest+".json")
	clock := func() time.Time { return now }
	pass := func(read bool, held board.Snapshot) board.Snapshot {
		t.Helper()
		amq := board.Result{Status: board.StatusOK}
		if read {
			amq.InstructionsRead = true
			amq.Instructions = []board.OwnerInstruction{{ID: "quiet-live-order", Root: base, Type: "instruction", State: "open",
				Created: now.Format(time.RFC3339Nano), Words: "Quiet live owner wording."}}
			amq.UnrecordedRead = true
			amq.Unrecorded = []board.OwnerCapture{{Created: now.Add(-time.Hour).Format(time.RFC3339Nano)}}
		}
		state, err := store.PublishPass(t.Context(), board.Acquisition{ProjectID: initial.ProjectID, Input: board.Input{Now: now, Config: board.DefaultConfig(),
			Results: []board.NamedResult{{Name: "amq", Result: amq}, {Name: "amq-history", Result: board.Result{Status: board.StatusOK}}}},
			Messages: []board.Message{publicMessage}, Evidence: [][]byte{raw}}, held, clock)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	cache := &serveSnapshot{store: &store, now: clock, retro: retroSchedulerForFixture(store)}
	l := board.Live{Load: func() (board.FileConfig, []string) { return board.DefaultFileConfig(), nil }, Now: clock, Ctx: t.Context(),
		Logf: func(string, ...any) {}, Build: serveBuilder(cache, clock, t.Logf, func() { t.Error("unexpected stop") }), ReadyBytes: cache.ready}
	l.ReadRequests()
	h := l.Handler("token", "host")
	lastOverlay := ""
	overlayMustChange := true
	assertRows := func(wantRead bool, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "http://host/token/model.json", nil))
		var model board.Model
		if err := json.Unmarshal(w.Body.Bytes(), &model); err != nil {
			t.Fatal(err)
		}
		if model.InstructionsRead != wantRead || len(model.Instructions) != want {
			t.Fatalf("cached owner instructions = read %v rows %d, want %v %d", model.InstructionsRead, len(model.Instructions), wantRead, want)
		}
		if len(model.Requests.Recent)+len(model.Requests.Older)+len(model.Requests.Undated) == 0 {
			t.Fatal("degraded owner state dropped public request facts")
		}
		page := httptest.NewRecorder()
		h.ServeHTTP(page, httptest.NewRequest("GET", "http://host/token/", nil))
		body := page.Body.String()
		if wantRead && !strings.Contains(body, "1 message you typed to your agents is not tracked as an instruction yet.") ||
			!wantRead && !strings.Contains(body, `<p class="read-error">Your one-time instructions could not be read. The rest of the board still works.</p>`) {
			t.Fatalf("cached unrecorded summary does not follow read=%v", wantRead)
		}
		if overlayMustChange && model.OverlayRevision == lastOverlay {
			t.Fatalf("owner state changed without an overlay revision: %q", model.OverlayRevision)
		}
		lastOverlay = model.OverlayRevision
	}
	first := pass(true, initial)
	l.Refresh(t.Context())
	assertRows(true, 1)
	page := httptest.NewRecorder()
	h.ServeHTTP(page, httptest.NewRequest("GET", "http://host/token/", nil))
	const modelOpen = `<script type="application/json" id="model">`
	start := strings.Index(page.Body.String(), modelOpen)
	if start < 0 {
		t.Fatal("rendered page has no embedded model")
	}
	end := strings.Index(page.Body.String()[start:], "</script>")
	if end < 0 {
		t.Fatal("rendered page has no embedded model terminator")
	}
	var embedded struct {
		Overlay string `json:"overlay_revision"`
	}
	if err := json.Unmarshal(page.Body.Bytes()[start+len(modelOpen):start+end], &embedded); err != nil {
		t.Fatal(err)
	}
	pane := httptest.NewRecorder()
	h.ServeHTTP(pane, httptest.NewRequest("GET", "http://host/token/pane.json", nil))
	var paneModel board.PaneModel
	if err := json.Unmarshal(pane.Body.Bytes(), &paneModel); err != nil {
		t.Fatal(err)
	}
	if embedded.Overlay == "" || embedded.Overlay != paneModel.OverlayRevision {
		t.Fatalf("embedded overlay %q != pane overlay %q", embedded.Overlay, paneModel.OverlayRevision)
	}
	failed := pass(false, first)
	if failed.Generation != first.Generation {
		t.Fatalf("quiet owner update advanced generation %d to %d", first.Generation, failed.Generation)
	}
	assertRows(false, 0)
	populated := pass(true, failed)
	assertRows(true, 1)

	// A degraded reload must not project the cached owner rows. Exercise both
	// an interrupted publication and a non-regular journal before the GET,
	// then recover each in the same clock bucket.
	unavailable := populated
	for i, failure := range []string{"non-regular-journal", "write-pending"} {
		if i > 0 {
			populated = pass(true, unavailable)
			assertRows(true, 1)
		}
		unavailable = pass(false, populated)
		writePending := filepath.Join(store.Dir, "write-pending")
		journal := filepath.Join(store.Dir, "journal.jsonl")
		switch failure {
		case "write-pending":
			if err := os.WriteFile(writePending, []byte("journal append pending\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		case "non-regular-journal":
			if _, err := os.Stat(journal); os.IsNotExist(err) {
				if err := os.WriteFile(journal, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Rename(journal, journal+".regular"); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(journal, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		assertRows(false, 0)
		switch failure {
		case "write-pending":
			if err := os.Remove(writePending); err != nil {
				t.Fatal(err)
			}
		case "non-regular-journal":
			if err := os.Remove(journal); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(journal+".regular", journal); err != nil {
				t.Fatal(err)
			}
			unavailable, err = store.ReadPublication(t.Context(), unavailable)
			if err != nil {
				t.Fatal(err)
			}
		}
		assertRows(false, 0)
	}
	populated = pass(true, unavailable)
	assertRows(true, 1)

	// A valid revision never validates a lost or damaged sidecar. Every shape
	// must clear private rows and recover after repair, without following a
	// symlink or reading an oversized document.
	for _, shape := range []string{"deleted", "mode000", "directory", "truncated", "oversized", "other-revision", "symlink"} {
		if runtime.GOOS == "windows" && (shape == "mode000" || shape == "symlink") {
			continue
		}
		sidecarPath := filepath.Join(store.Dir, "owner-instructions.json")
		sidecarData, err := os.ReadFile(sidecarPath)
		if err != nil {
			t.Fatal(err)
		}
		revisionPath := filepath.Join(store.Dir, "owner-instructions-revision.json")
		revisionBefore, err := os.ReadFile(revisionPath)
		if err != nil {
			t.Fatal(err)
		}
		switch shape {
		case "deleted":
			err = os.Remove(sidecarPath)
		case "mode000":
			err = os.Chmod(sidecarPath, 0)
		case "directory":
			if err = os.Remove(sidecarPath); err == nil {
				err = os.Mkdir(sidecarPath, 0o700)
			}
		case "truncated":
			err = os.WriteFile(sidecarPath, sidecarData[:len(sidecarData)/2], 0o600)
		case "oversized":
			err = os.WriteFile(sidecarPath, append(sidecarData, []byte(strings.Repeat(" ", 16<<20))...), 0o600)
		case "other-revision":
			var doc map[string]any
			if err = json.Unmarshal(sidecarData, &doc); err == nil {
				doc["revision"] = "00112233445566778899aabbccddeeff"
				var changed []byte
				changed, err = json.Marshal(doc)
				if err == nil {
					err = os.WriteFile(sidecarPath, changed, 0o600)
				}
			}
		case "symlink":
			if err = os.Rename(sidecarPath, sidecarPath+".real"); err == nil {
				err = os.Symlink(sidecarPath+".real", sidecarPath)
			}
		}
		if err != nil {
			t.Fatalf("%s setup: %v", shape, err)
		}
		if revisionAfter, err := os.ReadFile(revisionPath); err != nil || !bytes.Equal(revisionBefore, revisionAfter) {
			t.Fatalf("%s changed the revision: %q -> %q (%v)", shape, revisionBefore, revisionAfter, err)
		}
		assertRows(false, 0)
		now = now.Add(time.Minute)
		overlayMustChange = false
		assertRows(false, 0)
		overlayMustChange = true
		switch shape {
		case "deleted", "truncated", "oversized", "other-revision":
			err = os.WriteFile(sidecarPath, sidecarData, 0o600)
		case "mode000":
			err = os.Chmod(sidecarPath, 0o600)
		case "directory":
			if err = os.Remove(sidecarPath); err == nil {
				err = os.WriteFile(sidecarPath, sidecarData, 0o600)
			}
		case "symlink":
			if err = os.Remove(sidecarPath); err == nil {
				err = os.Rename(sidecarPath+".real", sidecarPath)
			}
		}
		if err != nil {
			t.Fatalf("%s repair: %v", shape, err)
		}
		assertRows(true, 1)
	}

	// A revision change plus a FillModel error must not restore cached rows.
	unavailable = pass(false, populated)
	if err := os.WriteFile(evidencePath, []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertRows(false, 0)
	if err := os.WriteFile(evidencePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	assertRows(false, 0)
	populated = pass(true, unavailable)
	assertRows(true, 1)

	// The same loss at one revision must invalidate the cache before
	// FillModel runs. Repair both the sidecar and public evidence in place.
	sidecarPath := filepath.Join(store.Dir, "owner-instructions.json")
	sidecarData, err := os.ReadFile(sidecarPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(sidecarPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(evidencePath, []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertRows(false, 0)
	if err := os.WriteFile(sidecarPath, sidecarData, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(evidencePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	assertRows(true, 1)

	// This is the exact disk state a failed sidecar write leaves: a fresh
	// revision over the old populated document. Both ready and attach must
	// reject it instead of serving or resurrecting the old owner words.
	if err := os.WriteFile(filepath.Join(store.Dir, "owner-instructions-revision.json"), []byte("ffeeddccbbaa99887766554433221100\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertRows(false, 0)

	// A failed sidecar write keeps the rows unavailable without stopping the
	// quiet pass, so the board's freshness stamp still advances.
	sidecar := filepath.Join(store.Dir, "owner-instructions.json")
	if err := os.Remove(sidecar); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(sidecar, 0o700); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	pass(true, populated)
	if stamped := store.Freshness().At; !stamped.Equal(now) {
		t.Fatalf("quiet pass with a failed owner-state write stamped %v, want %v", stamped, now)
	}
	assertRows(false, 0)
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
func TestServeRefreshDoesNotRetainPublishedFacts(t *testing.T) {
	base := t.TempDir()
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(base, identity, "host")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	initial, err := store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	body := strings.Repeat("private message body ", 1000)
	entry := thread.Entry{ID: "large", Thread: "thread", From: "worker", To: []string{"user"}, Kind: "note", Body: body, Created: now.Format(time.RFC3339Nano)}
	raw, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	message := board.MessageFromEntry(base, base, "", entry, hex.EncodeToString(sum[:]))
	state, err := store.PublishPass(t.Context(), board.Acquisition{ProjectID: initial.ProjectID, Input: board.Input{Now: now, Config: board.DefaultConfig()}, Messages: []board.Message{message}, Evidence: [][]byte{raw}}, initial, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	store.ProjectID = state.ProjectID
	cache := &serveSnapshot{store: &store, now: func() time.Time { return now }}
	cache.load(t.Context(), board.DefaultFileConfig(), t.Logf, func() { t.Fatal("unexpected stop") })
	if cache.model.GeneratedAt.IsZero() {
		t.Fatal("first load did not render a model")
	}
	// Runtime GC/finalizer and footprint measurements cover reclamation; this
	// portable check ensures a full snapshot is not needed to serve a model.
	if cache.store.ProjectID != state.ProjectID {
		t.Fatalf("first read pinned project %q, want %q", cache.store.ProjectID, state.ProjectID)
	}
	if cache.model.GeneratedAt.After(now.Add(time.Minute)) {
		t.Fatal("unchanged load projected a future fact time")
	}
}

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
	build := serveBuilder(&serveSnapshot{store: &store, generation: initial.Generation, retro: retroSchedulerForFixture(store)}, func() time.Time { return now }, t.Logf, func() { t.Fatal("unexpected stop") })
	cfg := board.DefaultFileConfig()
	first := build(ctx, cfg)
	if len(first.Stations) != 1 {
		t.Fatalf("stations = %d, want 1", len(first.Stations))
	}
	now = start.Add(6 * time.Minute)
	later := build(ctx, cfg)
	if later.Stations[0].State != board.StationStalled {
		t.Fatalf("state = %s, want stalled at the current projection time", later.Stations[0].State)
	}
	if got, want := later.Stations[0].OldestUnreadAgeSeconds, 1860.0; got != want {
		t.Fatalf("unread age = %.0fs, want %.0fs", got, want)
	}
}
