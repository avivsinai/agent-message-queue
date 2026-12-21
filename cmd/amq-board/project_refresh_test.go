package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

type projectRefreshFixture struct {
	store board.Store
	base  string
	dir   string
}

func newProjectRefreshFixture(t *testing.T) projectRefreshFixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(base, identity, "fixture-host")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	return projectRefreshFixture{store: store, base: base, dir: filepath.Join(base, board.ProjectDirectory)}
}

func projectRefreshRecord(title string) board.ProjectRecord {
	return board.ProjectRecord{
		SchemaVersion: 1, Key: "alpha", Title: title, Status: "active",
		UpdatedAt: "2026-12-08T12:00:00Z",
		Areas:     []board.ProjectArea{}, Pieces: []board.ProjectPiece{}, Tasks: []board.ProjectTask{},
	}
}

func (f projectRefreshFixture) makeDirectory(t *testing.T) {
	t.Helper()
	if err := os.MkdirAll(f.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.dir, "manifest.json"), []byte(`{"schema_version":1,"layer":"projects","owns":["extensions/projects/*.json"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f projectRefreshFixture) write(t *testing.T, name, data string) {
	t.Helper()
	f.makeDirectory(t)
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f projectRefreshFixture) writeRecord(t *testing.T, title string) {
	t.Helper()
	data, err := json.Marshal(projectRefreshRecord(title))
	if err != nil {
		t.Fatal(err)
	}
	f.write(t, "alpha.json", string(data))
}

func (f projectRefreshFixture) published(t *testing.T) board.Snapshot {
	t.Helper()
	state, err := f.store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func TestProjectMetadataRefreshesWithoutChangingCoreFacts(t *testing.T) {
	t.Parallel()
	f := newProjectRefreshFixture(t)
	f.writeRecord(t, "First public title")
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	state := f.published(t)
	acquisition := board.Acquisition{ProjectID: state.ProjectID, Input: state.Input, ProjectsDigest: f.store.ReadProjectsDigest(t.Context())}
	first, err := f.store.PublishPass(t.Context(), acquisition, state, clock)
	if err != nil {
		t.Fatal(err)
	}
	if first.ProjectsDigest == "" || !board.SameFacts(first, acquisition) {
		t.Fatal("publication did not retain the two separate digests")
	}
	data, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "First public title") {
		t.Fatal("a companion record was persisted into the board snapshot")
	}
	cfg := board.FileConfig{Board: board.DefaultConfig()}
	cache := serveSnapshot{store: &f.store, now: clock, retro: retroSchedulerForFixture(f.store)}
	logf := func(string, ...any) {}
	served := cache.load(t.Context(), cfg, logf, func() {})
	if served.Projects == nil || served.Projects.State != "ready" || served.Projects.Projects[0].Title != "First public title" {
		t.Fatalf("first live project set = %+v", served.Projects)
	}

	// An unchanged generation retains its cached typed set instead of rereading
	// companion files for every HTTP model request. The next pass sees the edit.
	f.writeRecord(t, "Second public title")
	cached := cache.load(t.Context(), cfg, logf, func() {})
	if cached.Projects.Projects[0].Title != "First public title" {
		t.Fatal("unchanged publication unexpectedly reread project metadata")
	}
	acquisition.ProjectsDigest = f.store.ReadProjectsDigest(t.Context())
	if board.SameFacts(first, acquisition) {
		t.Fatal("a Project-only metadata change did not change publication identity")
	}
	second, err := f.store.PublishPass(t.Context(), acquisition, first, clock)
	if err != nil {
		t.Fatal(err)
	}
	if second.Generation != first.Generation+1 || second.FactsDigest != first.FactsDigest {
		t.Fatalf("Project metadata changed Core facts: generation %d→%d", first.Generation, second.Generation)
	}
	refreshed := cache.load(t.Context(), cfg, logf, func() {})
	if refreshed.Generation != second.Generation || refreshed.Projects.Projects[0].Title != "Second public title" {
		t.Fatalf("updated project model = %+v", refreshed.Projects)
	}

	// One unreadable Companion file degrades only the typed Project page.
	f.write(t, "alpha.json", "not JSON")
	acquisition.ProjectsDigest = f.store.ReadProjectsDigest(t.Context())
	third, err := f.store.PublishPass(t.Context(), acquisition, second, clock)
	if err != nil {
		t.Fatal(err)
	}
	degraded := cache.load(t.Context(), cfg, logf, func() {})
	if degraded.Projects.State != "ready" || len(degraded.Projects.Projects) != 1 || degraded.Projects.Projects[0].ErrorCode != "invalid_json_document" || len(degraded.Projects.ErrorCodes) != 1 || degraded.Projects.ErrorCodes[0] != "invalid_json_document" {
		t.Fatalf("degraded Project set = %+v", degraded.Projects)
	}
	if degraded.Generation != third.Generation || third.FactsDigest != second.FactsDigest {
		t.Fatal("Project damage was promoted into unrelated board evidence")
	}
}

func TestWatchDirectoriesDiscoversOptionalProjectsSafely(t *testing.T) {
	t.Parallel()
	f := newProjectRefreshFixture(t)
	f.makeDirectory(t)
	state := board.Snapshot{BaseRoot: f.base}
	root := boardContext{Root: f.base, BaseRoot: f.base}
	dirs, err := WatchDirectories(state, root, f.base)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(dirs.Paths, f.dir) {
		t.Fatal("existing canonical Projects directory is not watched")
	}
	if err := os.RemoveAll(f.dir); err != nil {
		t.Fatal(err)
	}
	dirs, err = WatchDirectories(state, root, f.base)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(dirs.Paths, filepath.Dir(f.dir)) {
		t.Fatal("absent Projects directory did not retain a real parent watch")
	}
	if runtime.GOOS == "windows" {
		return
	}
	actual := filepath.Join(f.base, "actual-projects")
	if err := os.Mkdir(actual, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(actual, f.dir); err != nil {
		t.Fatal(err)
	}
	dirs, err = WatchDirectories(state, root, f.base)
	if err != nil {
		t.Fatalf("optional Projects symlink stopped unrelated watches: %v", err)
	}
	if !slices.Contains(dirs.Paths, filepath.Dir(f.dir)) || slices.Contains(dirs.Paths, f.dir) {
		t.Fatal("watch followed the unsafe Projects symlink")
	}
	owners := board.Model{}
	f.store.AttachProjects(t.Context(), &owners)
	if owners.Projects == nil || owners.Projects.State != "refused" {
		t.Fatal("watch isolation did not preserve companion-read refusal")
	}
}
