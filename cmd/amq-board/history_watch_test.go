package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
)

func TestWatchRunsHistoryAfterFactsPublication(t *testing.T) {
	s, state := newWatchFixture(t, nil)
	var order []string
	historyCalls := 0
	s.acquire = func(context.Context) (board.Snapshot, error) {
		order = append(order, "publish")
		return state, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.history = func(ctx context.Context) {
		historyCalls++
		order = append(order, "history")
		cancel()
	}
	if code := s.await(ctx); code != 0 {
		t.Fatalf("exit code = %d", code)
	}
	if strings.Join(order, ",") != "publish,history" {
		t.Fatalf("turn order = %v", order)
	}
	if historyCalls != 1 {
		t.Fatalf("history calls after one acquisition = %d, want one", historyCalls)
	}
}

func TestWatchDisabledUsageDoesNotTouchHistory(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	path := filepath.Join(home, "transcripts", "projects", "demo", "one.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	header := `{"sessionId":"session","timestamp":"2026-12-08T10:00:00Z","cwd":"/work/demo","type":"progress"}` + "\n"
	if err := os.WriteFile(path, []byte(header), 0o600); err != nil {
		t.Fatal(err)
	}
	run, loader := watchFixture(t)
	loader.Load = func() (board.FileConfig, []string) {
		cfg := board.DefaultFileConfig()
		cfg.SourceGitHub = false
		cfg.Usage.Enabled = false
		cfg.Usage.Config.Homes = map[string][]string{boardusage.Claude: {filepath.Join(home, "transcripts")}}
		return cfg, nil
	}
	if _, err := run.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"index.json", "journal.json", "view.json"} {
		if _, err := os.Stat(filepath.Join(home, ".amq", "usage", "history-v1", name)); !os.IsNotExist(err) {
			t.Errorf("disabled usage created %s: %v", name, err)
		}
	}
}

func newHistoryRecoveryScheduler(t *testing.T) (*eventScheduler, *strings.Builder) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	source := filepath.Join(home, "transcripts")
	cache := filepath.Join(home, ".amq", "usage", "history-v1")
	for _, dir := range []string{source, cache} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(cache, "view.json"), []byte(`{"schema":999}`), 0o600); err != nil {
		t.Fatal(err)
	}
	run, loader := watchFixture(t)
	loader.Load = func() (board.FileConfig, []string) {
		cfg := board.DefaultFileConfig()
		cfg.SourceGitHub = false
		cfg.Usage.Enabled = true
		cfg.Usage.Config.Homes = map[string][]string{boardusage.Claude: {source}}
		return cfg, nil
	}
	messages := &strings.Builder{}
	scheduler := startEventScheduler(run, nil, func(format string, args ...any) {
		_, _ = fmt.Fprintf(messages, format, args...)
	}, time.Now)
	return scheduler, messages
}

func TestWatchHistoryReportsDerivedViewRecovery(t *testing.T) {
	scheduler, messages := newHistoryRecoveryScheduler(t)
	// The history call returns as soon as its work completes. This is only a
	// hang guard, not a performance assertion under a loaded CI worker.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	scheduler.history(ctx)
	if !strings.Contains(messages.String(), "history view is invalid") {
		t.Fatalf("derived-view recovery was silent: %q", messages.String())
	}
}

func TestWatchHistoryReportsRecoveryErrorAfterDeadline(t *testing.T) {
	scheduler, messages := newHistoryRecoveryScheduler(t)
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	scheduler.history(ctx)
	if !strings.Contains(messages.String(), "history view is invalid") || !strings.Contains(messages.String(), context.DeadlineExceeded.Error()) {
		t.Fatalf("deadline discarded the recovery error: %q", messages.String())
	}
}

func TestWatchHistoryReportsRecoveryErrorAfterCancellation(t *testing.T) {
	scheduler, messages := newHistoryRecoveryScheduler(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	scheduler.history(ctx)
	if !strings.Contains(messages.String(), "history view is invalid") || !strings.Contains(messages.String(), context.Canceled.Error()) {
		t.Fatalf("cancellation discarded the recovery error: %q", messages.String())
	}
}

type historyNilCauseError struct{}

func (historyNilCauseError) Error() string { return "nil cause" }
func (historyNilCauseError) Unwrap() error { return nil }

type historyEmptyJoinError struct{}

func (historyEmptyJoinError) Error() string   { return "empty join" }
func (historyEmptyJoinError) Unwrap() []error { return nil }

func TestHistoryCancellationOnly(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{name: "plain cancellation", err: context.Canceled, want: true},
		{name: "wrapped cancellation", err: fmt.Errorf("history: %w", context.Canceled), want: true},
		{name: "joined recovery error", err: errors.Join(context.Canceled, errors.New("bad")), want: false},
		{name: "deadline", err: context.DeadlineExceeded, want: false},
		{name: "nil cause leaf", err: historyNilCauseError{}, want: false},
		{name: "empty join leaf", err: historyEmptyJoinError{}, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := historyCancellationOnly(tc.err); got != tc.want {
				t.Fatalf("historyCancellationOnly(%v) = %t, want %t", tc.err, got, tc.want)
			}
		})
	}
}

func TestWatchHistoryStaysQuietForPlainCancellation(t *testing.T) {
	scheduler, messages := newHistoryRecoveryScheduler(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(home, ".amq", "usage", "history-v1", "view.json")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	scheduler.history(ctx)
	if messages.Len() != 0 {
		t.Fatalf("plain cancellation was reported: %q", messages.String())
	}
}
