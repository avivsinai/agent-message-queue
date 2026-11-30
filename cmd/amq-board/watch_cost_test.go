package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// watchFixture acquires no installed tools: every source is unavailable and
// the history enumerator is the fixture runner, not an installed amq. The
// publication and generation probe use the real board store.
func watchFixture(t *testing.T) (*syncRun, *board.Live) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "claude-none"))
	t.Setenv("CODEX_HOME", filepath.Join(home, "codex-none"))
	root := filepath.Join(home, ".agent-mail")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(root, identity, "host-watch-test")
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
	store.ProjectID = initial.ProjectID
	script := filepath.Join(home, "history-fixture")
	body := "#!/bin/sh\nprintf '%s\\n' '{\"schema\":\"amq/thread-list/v1\",\"base_root\":\"" + root + "\",\"threads\":[],\"coverage\":{\"complete\":true,\"skipped\":[]}}'\n"
	if err = os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	runner := execRunner{amqExe: script, amqEnv: []string{"HOME=" + home}, amqValidate: func(context.Context) error { return nil }}
	env := board.Env{Dir: home, Now: time.Now, Run: runner, LookPath: func(string) (string, error) { return "", errors.New("not installed") }}
	cfg := board.DefaultFileConfig()
	cfg.SourceGitHub = false
	loader := &board.Live{Load: func() (board.FileConfig, []string) { return cfg, nil }, Now: time.Now, Logf: func(string, ...any) {}}
	return &syncRun{dir: home, env: env, store: store, loader: loader, memos: map[string]*providerMemo{}, limits: &serveLimits{}, watch: true, held: initial}, loader
}

func publicationFiles(t *testing.T, store board.Store) map[string]time.Time {
	t.Helper()
	out := map[string]time.Time{}
	for _, name := range []string{"snapshot.json", "journal.jsonl", "snapshot.backup.json", "snapshot.backup.journal.jsonl"} {
		info, err := os.Stat(filepath.Join(store.Dir, name))
		if err == nil {
			out[name] = info.ModTime()
		}
	}
	return out
}

func TestUnchangedWatchPassPublishesNothingButFreshness(t *testing.T) {
	run, _ := watchFixture(t)
	ctx := context.Background()
	first, err := run.pass(ctx)
	if err != nil {
		t.Fatal(err)
	}
	before := publicationFiles(t, run.store)
	second, err := run.pass(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if second.Generation != first.Generation {
		t.Fatalf("unchanged pass published generation %d after %d", second.Generation, first.Generation)
	}
	after := publicationFiles(t, run.store)
	if len(before) != len(after) {
		t.Fatalf("publication files changed: %v -> %v", before, after)
	}
	for name, modified := range before {
		if !after[name].Equal(modified) {
			t.Errorf("unchanged pass rewrote %s", name)
		}
	}
	stamp := run.store.Freshness()
	if stamp.Generation != second.Generation || stamp.At.IsZero() {
		t.Fatalf("quiet pass did not write its freshness stamp: %+v", stamp)
	}
}

func TestWatchPassPublishesConfigurationChange(t *testing.T) {
	run, loader := watchFixture(t)
	ctx := context.Background()
	cfg := board.DefaultFileConfig()
	cfg.SourceGitHub = false
	loader.Load = func() (board.FileConfig, []string) { return cfg, nil }
	first, err := run.pass(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Board.LivenessWindow = 2 * time.Hour
	second, err := run.pass(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if second.Generation <= first.Generation {
		t.Fatalf("configuration edit did not publish: %d -> %d", first.Generation, second.Generation)
	}
}

func TestWatchHeldStateReloadsAnotherWritersGeneration(t *testing.T) {
	run, _ := watchFixture(t)
	ctx := context.Background()
	file := filepath.Join(run.dir, "goal")
	item := board.Item{Ref: board.Ref{Kind: "codex-goal", ID: "119f0000-0000-4000-8000-000000000002"}, Namespace: file, Container: "019f0000-0000-7000-8000-000000000002", Title: "External publication", State: board.StateActive, Structural: true, UpdatedAt: time.Now()}
	external := run.store
	if _, err := external.CommitState(ctx, board.Acquisition{ProjectID: run.held.ProjectID, Input: board.Input{Results: []board.NamedResult{{Name: "codex-goals", Result: board.Result{Status: board.StatusOK, Items: []board.Item{item}, NativeScopes: map[string]board.NativeScope{file: {Complete: true}}}}}}}); err != nil {
		t.Fatal(err)
	}
	state, err := run.loadState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Tasks) != 1 {
		t.Fatalf("held state did not read the other writer's publication: %d tasks", len(state.Tasks))
	}
}

// x36b.19 (live watch profile): an unchanged publication replayed every
// journal operation on each watch pass, even with verified state in memory.
func TestWatchRetainedPublicationAvoidsReplay(t *testing.T) {
	run, _ := watchFixture(t)
	ctx := t.Context()
	generation := run.held.Generation + 1
	type op struct {
		Path  []string `json:"p"`
		Value any      `json:"v"`
	}
	ops := []op{{Path: []string{"generation"}, Value: generation}}
	for i := range 512 {
		ops = append(ops, op{Path: []string{"dismissed", fmt.Sprint(i)}, Value: true})
	}
	record, err := json.Marshal(struct {
		Generation uint64 `json:"generation"`
		Ops        []op   `json:"ops"`
	}{generation, ops})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(run.store.Dir, "journal.jsonl"), append(record, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run.loadState(ctx); err != nil {
		t.Fatal(err)
	}
	allocs := testing.AllocsPerRun(5, func() {
		got, err := run.loadState(ctx)
		if err != nil || got.Generation != generation || len(got.Dismissed) != 512 {
			t.Fatalf("retained publication = generation %d, %d dismissals, error %v", got.Generation, len(got.Dismissed), err)
		}
	})
	// Leave headroom for bounded file reads and locking. Replaying the
	// ordinary record would allocate for each of its 512 independent paths.
	if allocs > 200 {
		t.Fatalf("unchanged publication allocated %.0f times, want no journal replay", allocs)
	}
}
