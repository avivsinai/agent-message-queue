package board

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestStoredProjectionRoundTrip(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(base, identity, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Init(ctx); err != nil {
		t.Fatal(err)
	}
	cfg := DefaultFileConfig()
	cfg.Board.TeamRoots = []TeamRepository{{Name: "demo", ProjectRoot: "/work/demo"}}
	cfg.Usage.Hosts = []usage.Host{{Name: "laptop", Command: []string{"fetch-usage", "private-value"}}}
	initial, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	state, err := store.CommitState(ctx, Acquisition{ProjectID: initial.ProjectID, Input: Input{Config: cfg.Board, Now: now}})
	if err != nil {
		t.Fatal(err)
	}
	store.ProjectID = state.ProjectID
	model := Model{Schema: Schema, BaseRoot: base, Generation: state.Generation, PublishedAt: now, GeneratedAt: now, Project: "stored-project"}
	if err := store.WriteStoredProjection(ctx, state, model, cfg); err != nil {
		t.Fatal(err)
	}
	got, found, err := store.ReadStoredProjection(ctx, cfg)
	if err != nil || !found || got.Project != "stored-project" || got.Generation != state.Generation {
		t.Fatalf("ReadStoredProjection = project %q generation %d, found=%v, err=%v", got.Project, got.Generation, found, err)
	}
	data, err := os.ReadFile(filepath.Join(store.Dir, "projection.json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte(base)) {
		t.Fatal("stored public projection contains the private base root")
	}
	// Review finding: the command of another computer can hold a private value.
	if bytes.Contains(data, []byte("private-value")) {
		t.Fatal("stored public projection contains the command of another computer")
	}
}

func TestLiveServesStoredPageDuringInitialRefresh(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	now := time.Now().UTC()
	stored := Model{Schema: Schema, Generation: 1, PublishedAt: now.Add(-2 * time.Hour), GeneratedAt: now.Add(-2 * time.Hour), Project: "stored-project", Config: DefaultConfig()}
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	live := &Live{
		Load: func() (FileConfig, []string) { return DefaultFileConfig(), nil },
		Build: func(context.Context, FileConfig) Model {
			once.Do(func() { close(started) })
			<-release
			return Model{Schema: Schema, Generation: 2, PublishedAt: now, GeneratedAt: now, Project: "fresh-project", Config: DefaultConfig()}
		},
		Now: func() time.Time { return now }, Logf: func(string, ...any) {}, Ctx: ctx,
	}
	live.ReadRequests()
	live.SeedStored(ctx, stored)
	go live.Refresh(ctx)
	<-started

	const token, host = "test-token", "localhost:8080"
	handler := live.Handler(token, host)
	response := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		r := httptest.NewRecorder()
		handler.ServeHTTP(r, httptest.NewRequest(http.MethodGet, "http://"+host+"/"+token+"/", nil))
		response <- r
	}()
	select {
	case r := <-response:
		if body := r.Body.String(); !strings.Contains(body, "stored-project") || !strings.Contains(body, "snapshot-stale is-stale") {
			t.Fatal("stored page omitted its project or stale marker")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stored page waited for the fresh projection")
	}

	close(release)
	live.Wait()
	r := httptest.NewRecorder()
	handler.ServeHTTP(r, httptest.NewRequest(http.MethodGet, "http://"+host+"/"+token+"/", nil))
	if body := r.Body.String(); !strings.Contains(body, "fresh-project") || strings.Contains(body, "stored-project") {
		t.Fatal("fresh projection did not replace the stored page")
	}
}
