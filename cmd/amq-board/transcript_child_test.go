package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// watchWithUsage is a watch of an empty project whose usage read is on or
// off. No harness is on its PATH.
func watchWithUsage(t *testing.T, enabled bool, start transcriptStart) *syncRun {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", filepath.Join(home, "bin"))
	run, loader := watchFixture(t)
	loader.Load = func() (board.FileConfig, []string) {
		cfg := board.DefaultFileConfig()
		cfg.SourceGitHub = false
		cfg.Usage.Enabled = enabled
		return cfg, nil
	}
	run.transcripts = newTranscriptWatch(run.held, start, t.Logf)
	return run
}

// The child here never ends its history part: a slow merge must not cost the
// figures.
func TestWatchPassPublishesTheTranscriptChildsFigures(t *testing.T) {
	var starts atomic.Int32
	run := watchWithUsage(t, true, func(ctx context.Context, request transcriptRequest, figures func(transcriptResult)) error {
		starts.Add(1)
		figures(transcriptResult{Usage: &board.UsageView{
			Fleet: []board.Usage{{Window: boardusage.Window7d, WindowTo: request.Now, Fresh: 42}},
		}, Uses: boardusage.ModelUses{"alpha/worker": {{Model: "model-x", From: request.Now, To: request.Now, Uses: 1}}}})
		<-ctx.Done()
		return ctx.Err()
	})
	defer run.stopTranscripts()
	if _, err := run.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	<-run.transcriptsRead()
	state, err := run.pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if state.Usage == nil || len(state.Usage.Fleet) != 1 || state.Usage.Fleet[0].Fresh != 42 || !state.Usage.HeldSince.IsZero() {
		t.Fatalf("published usage = %+v, want the child's figures", state.Usage)
	}
	if uses := state.ModelUses["alpha/worker"]; len(uses) != 1 || uses[0].Model != "model-x" {
		t.Fatalf("published model uses = %+v, want the child's", state.ModelUses)
	}
	if got := starts.Load(); got != 1 {
		t.Fatalf("children after two passes = %d, want 1", got)
	}
}

// Review of #2992: a child that ended well wrote why it did not save the
// merge state, and the watch dropped the line.
func TestTranscriptChildThatEndsWellLogsItsFirstStderrLine(t *testing.T) {
	t.Parallel()
	const line = "2026/12/27 06:45:18 amq-board: history merge state not saved: disk full"
	var stderr firstLine
	_, _ = io.WriteString(&stderr, line+"\nmore\n")
	var logged strings.Builder
	logf := func(format string, args ...any) { _, _ = fmt.Fprintf(&logged, format, args...) }
	if err := transcriptOutcome(context.Background(), nil, nil, "", stderr.line(), logf); err != nil {
		t.Fatal(err)
	}
	if got := logged.String(); got != line+"\n" {
		t.Fatalf("log = %q, want the first line of the child", got)
	}
}

func TestWatchWithUsageOffStartsNoTranscriptChild(t *testing.T) {
	run := watchWithUsage(t, false, func(context.Context, transcriptRequest, func(transcriptResult)) error {
		t.Error("usage is off, but a transcript child started")
		return nil
	})
	if _, err := run.pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	run.stopTranscripts()
}

// An automatic retry follows a model stop after two minutes, so a pass reads
// the stop, and its end, from the session file and not from the last child,
// also when no child has read any figures yet.
func TestWatchPassSeesAModelStopWithoutANewTranscriptChild(t *testing.T) {
	t.Parallel()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(home, "agent", "sessions", "--work-demo--", "session.jsonl")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	text := `{"type":"session","version":3,"id":"session","cwd":"/work/demo"}` + "\n"
	write := func(row string) {
		t.Helper()
		text += row + "\n"
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	answer := `{"type":"message","id":"a","timestamp":"2026-12-26T10:00:00Z","message":{"role":"assistant","model":"demo","content":[],"stopReason":"toolUse"}}`
	write(answer)

	starts := 0
	seen := make(chan struct{})
	watch := newTranscriptWatch(board.Snapshot{}, func(_ context.Context, _ transcriptRequest, figures func(transcriptResult)) error {
		starts++
		<-seen
		figures(transcriptResult{Usage: &board.UsageView{}})
		return nil
	}, t.Logf)
	conversations := []board.Conversation{{Session: "s1", Handle: "builder", Provider: boardusage.Pi, ID: "session", State: "ready", SessionFile: file}}
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	pass := func(after time.Duration) *board.UsageView {
		return watch.usage(transcriptRequest{Now: now.Add(after), Roots: []string{"/work/demo"}, Conversations: conversations,
			Config: boardusage.Config{SessionFiles: board.UsageSessionFiles(conversations)}})
	}
	stop := `{"type":"message","id":"e","timestamp":"2026-12-26T10:01:30Z","message":{"role":"assistant","model":"demo","content":[],"stopReason":"error","errorMessage":"502 bad gateway"}}`
	write(stop)
	if view := pass(0); len(view.ModelStops) != 1 || view.NotReadWhy != "The first usage read is not finished yet." {
		t.Fatalf("view before the first figures = %+v, want the stop and the reason", view)
	}
	close(seen)
	<-watch.read
	write(answer)
	if stops := pass(time.Minute).ModelStops; len(stops) != 0 {
		t.Fatalf("a working seat has stops: %+v", stops)
	}
	write(stop)
	if stops := pass(2 * time.Minute).ModelStops; len(stops) != 1 || stops[file].SessionID != "session" {
		t.Fatalf("stops in the next pass = %+v, want the one of the session", stops)
	}
	write(answer)
	if stops := pass(3 * time.Minute).ModelStops; len(stops) != 0 {
		t.Fatalf("the seat works again, but its stop stays: %+v", stops)
	}
	if starts != 1 {
		t.Fatalf("children = %d, want 1", starts)
	}
}
