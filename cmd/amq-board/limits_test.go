package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/usagecache"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

// Configured Claude homes reach only Claude's bounded auth read; Codex's
// request and cadence remain separate for the same configured fleet.
func TestLimitsRequestUsesConfiguredHarnessHomes(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"codex", "claude"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	claudeHome, codexHome := filepath.Join(dir, "c-home"), filepath.Join(dir, "x-home")
	homes := map[string][]string{boardusage.Claude: {claudeHome}, boardusage.Codex: {codexHome}}
	got := limitsRequest(boardusage.Config{Homes: homes}, 3*time.Second)
	if got.Claude.Bin != filepath.Join(dir, "claude") || !slices.Equal(got.Claude.Homes, []string{claudeHome}) {
		t.Errorf("Claude request = %+v", got.Claude)
	}
	if got.Codex.Bin != filepath.Join(dir, "codex") || !slices.Equal(got.Codex.Homes, []string{codexHome}) {
		t.Errorf("Codex request = %+v", got.Codex)
	}
	if got.Interval != 5*time.Minute || got.Deadline != 3*time.Second {
		t.Errorf("cadence = %s, deadline = %s", got.Interval, got.Deadline)
	}
	if !slices.Equal(got.History.Homes[boardusage.Claude], []string{claudeHome}) {
		t.Errorf("history request = %+v", got.History)
	}
}

func TestHistoryPassDoesNotRunFactsCommands(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bin, transcriptHome := filepath.Join(home, "bin"), filepath.Join(home, "transcripts")
	path := filepath.Join(transcriptHome, "projects", "demo", "one.jsonl")
	for _, dir := range []string{bin, filepath.Dir(path)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	header := `{"sessionId":"session","timestamp":"2026-12-08T10:00:00Z","cwd":"/work/demo","type":"progress"}` + "\n"
	row := `{"sessionId":"session","requestId":"request","timestamp":"2026-12-08T10:00:00Z","version":"2.1.267","type":"assistant","message":{"id":"one","model":"claude-sonnet-4-6","usage":{"input_tokens":1,"output_tokens":2}}}` + "\n"
	if err := os.WriteFile(path, []byte(header+row), 0o600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(home, "facts-called")
	for _, name := range []string{"claude", "codex"} {
		script := "#!/bin/sh\n" + fmt.Sprintf("echo called >> %q\n", marker) + "exit 0\n"
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	t.Setenv("HOME", home)
	base := filepath.Join(home, ".agent-mail")
	if err := fsq.EnsureRootDirs(base); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	facts, err := board.NewStore(base, identity, "host-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := facts.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	published, err := facts.ReadContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := publishHistory(context.Background(), transcriptRequest{Now: time.Now(), Config: boardusage.Config{Homes: map[string][]string{"claude": {transcriptHome}}},
		Board: transcriptBoard{BaseRoot: base, BaseRootID: identity, HostID: "host-test", ProjectID: published.ProjectID}}); err != nil {
		t.Fatal(err)
	}
	if calls, err := os.ReadFile(marker); !os.IsNotExist(err) {
		t.Fatalf("history ran a facts command: %q, %v", calls, err)
	}
	store, err := usagecache.New(filepath.Join(home, ".amq", "usage"))
	if err != nil {
		t.Fatal(err)
	}
	history, err := store.History()
	if err != nil {
		t.Fatal(err)
	}
	index, err := history.LoadIndex()
	if err != nil || len(index.Files) != 1 {
		t.Fatalf("history did not collect the transcript: files=%d, %v", len(index.Files), err)
	}
	if _, found := loadModelCostHistoryDocument(history, modelCostProject(identity, published.ProjectID)); !found {
		t.Fatal("the pass stored no usage answer for its project")
	}
	viewStore, ok := history.(edge.HistoryViewPersistence)
	if !ok {
		t.Fatal("history store cannot hold its derived view")
	}
	view, err := loadHistoryView(viewStore)
	if err != nil || view == nil {
		t.Fatalf("derived view: %v, %v", view, err)
	}
	if len(view.Merge.Buckets) != 1 || view.SourceTime.IsZero() {
		t.Fatalf("derived view is incomplete: %+v", view)
	}
	journal, err := history.LoadJournal()
	if err != nil || journal.History == nil || journal.History.State != "complete" || journal.History.FilesDiscovered != 1 || journal.History.FilesRead != 1 {
		t.Fatalf("history journal pass is incomplete: %+v, %v", journal.History, err)
	}
	bucket := view.Merge.Buckets[0]
	if bucket.CostKind != "" || bucket.Counts.Cost != nil || bucket.Counts.Unpriced != 3 {
		t.Fatalf("unpriced transcript acquired a recorded or zero-dollar figure: %+v", bucket)
	}
}

func TestStoreFailureUsesFixedPublicDetail(t *testing.T) {
	const private = "/private/usage/cache"
	var logs bytes.Buffer
	previous, flags := log.Writer(), log.Flags()
	log.SetOutput(&logs)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(previous); log.SetFlags(flags) })
	result := storeFailure(errors.New("open " + private + ": permission denied"))
	if len(result.Failures) != 1 || result.Failures[0].Value.Detail != "usage cache unreadable" {
		t.Fatalf("failures = %+v", result.Failures)
	}
	if strings.Contains(result.Failures[0].Value.Detail, private) {
		t.Fatal("raw cache error reached the public failure detail")
	}
	if !strings.Contains(logs.String(), private) {
		t.Fatalf("private usage cache log lost the raw cause: %q", logs.String())
	}
}
