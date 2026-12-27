package board

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// A source that failed in pass 1 and is disabled in pass 2 keeps its old
// `source_failed` for ever when the disabled result carries no observation
// time: the store holds the older result because the new one looks older.
// A failure carries its actual observation time; a disabled source has no
// read time and replaces that failure through the no-clock commit path.
func TestAcquireStampsEveryResultWithItsPassTime(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	env := Env{Now: func() time.Time { return now }, LookPath: func(string) (string, error) { return "", nil }}
	failing := failingSource{}
	ctx := context.Background()
	pass1 := Acquire(ctx, env, []Source{failing}, DefaultConfig(), "test")
	input := pass1
	if !input.Results[0].Result.ReadFailed {
		t.Fatal("pass 1 did not record the failed read")
	}
	if !input.Results[0].Result.ObservedAt.Equal(now) {
		t.Fatalf("failed read observed at %v, want the pass time %v", input.Results[0].Result.ObservedAt, now)
	}
	input = Acquire(ctx, env, []Source{Disabled{SourceName: "flaky"}}, DefaultConfig(), "test")
	if input.Results[0].Result.Status != StatusDisabled || input.Results[0].Result.ReadFailed {
		t.Fatalf("pass 2 = %s readFailed=%v, want a disabled healthy result", input.Results[0].Result.Status, input.Results[0].Result.ReadFailed)
	}
	if !input.Results[0].Result.ObservedAt.IsZero() {
		t.Fatalf("disabled result observed at %v, want no read time", input.Results[0].Result.ObservedAt)
	}
	// The store must replace the failed pass-1 result with the disabled
	// pass-2 result, or check keeps reporting source_failed for ever.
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
	initial, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Commit(ctx, Acquisition{ProjectID: initial.ProjectID, Input: pass1}); err != nil {
		t.Fatal(err)
	}
	if err = store.Commit(ctx, Acquisition{ProjectID: initial.ProjectID, Input: input}); err != nil {
		t.Fatal(err)
	}
	state, err := store.ReadContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := state.Input.Results[0]; got.Result.Status != StatusDisabled || got.Result.ReadFailed || !got.Result.ObservedAt.IsZero() {
		t.Fatalf("stored result = %s readFailed=%v observedAt=%v; want the disabled pass-2 result", got.Result.Status, got.Result.ReadFailed, got.Result.ObservedAt)
	}
	problems, err := Check(state.Project(DefaultConfig(), now, "test"), DefaultConfig(), now)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		if p.Kind == ProblemSourceFailed {
			t.Fatalf("disabled source still reports source_failed: %s", p.Text)
		}
	}
}

type failingBeadResolver struct{ err error }

func (failingBeadResolver) Name() string                { return "beads" }
func (failingBeadResolver) Discover(Env) (bool, Result) { return true, Result{} }
func (f failingBeadResolver) Read(_ context.Context, env Env) Result {
	return Result{Status: StatusOK, ObservedAt: env.Now(), BeadIDs: map[string]string{"demo-open": "open"}, Items: []Item{{Mentions: []Mention{{Token: "demo-closed"}}}}}
}
func (f failingBeadResolver) ResolveBeads(context.Context, Env, []string) (map[string]string, error) {
	return nil, f.err
}

func TestAcquireBeadResolutionErrorsStayOutOfPublicFaces(t *testing.T) {
	const private = "/private/project/.beads/beads.db"
	now := time.Now()
	env := Env{Now: func() time.Time { return now }, LookPath: func(string) (string, error) { return "", nil }}
	input := Acquire(context.Background(), env, []Source{failingBeadResolver{err: errors.New("lstat " + private + ": permission denied")}}, DefaultConfig(), "test")
	if got := input.Results[0].Result.Coverage.Detail; got != "1 mentioned bead ids not resolved" {
		t.Fatalf("coverage detail = %q", got)
	}
	model := Snapshot{Input: input}.Project(DefaultConfig(), now, "test")
	model.PublishedAt = now
	modelJSON, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	paneJSON, err := PaneJSON(model)
	if err != nil {
		t.Fatal(err)
	}
	problems, _ := Check(model, DefaultConfig(), now)
	checkJSON, err := json.Marshal(problems)
	if err != nil {
		t.Fatal(err)
	}
	for face, data := range map[string][]byte{"model.json": modelJSON, "pane.json": paneJSON, "check": checkJSON} {
		if bytes.Contains(data, []byte(private)) {
			t.Errorf("%s exposes private path %q", face, private)
		}
	}
}

type panicSource struct{ value any }

func (panicSource) Name() string                { return "panic" }
func (panicSource) Discover(Env) (bool, Result) { return true, Result{} }
func (s panicSource) Read(context.Context, Env) Result {
	panic(s.value)
}

func TestReadIsolatedDoesNotPublishPanicText(t *testing.T) {
	const private = "/private/source/state"
	var logs bytes.Buffer
	previous, flags := log.Writer(), log.Flags()
	log.SetOutput(&logs)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(previous); log.SetFlags(flags) })
	result := readIsolated(context.Background(), Env{}, panicSource{value: errors.New("open " + private)})
	if result.Detail != "source failed" || !result.ReadFailed {
		t.Fatalf("panic result = %+v", result)
	}
	if !strings.Contains(logs.String(), private) || !strings.Contains(logs.String(), "goroutine") {
		t.Fatalf("private panic log lost the value or stack: %q", logs.String())
	}
}

type failingSource struct{}

func (failingSource) Name() string                { return "flaky" }
func (failingSource) Discover(Env) (bool, Result) { return true, Result{} }
func (failingSource) Read(context.Context, Env) Result {
	return Result{Status: StatusDegraded, ReadFailed: true, Detail: "read failed", ObservedAt: time.Time{}}
}
