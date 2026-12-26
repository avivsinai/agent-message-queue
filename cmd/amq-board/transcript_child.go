package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime/debug"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	usagefacts "github.com/avivsinai/agent-message-queue/usage"
)

// The watch never reads the harness transcripts into its own heap. It starts
// this program again as a child that reads them, merges the machine history,
// prints one compact result and ends, which returns its memory.
const (
	// transcriptCommand is internal: only the watch runs it.
	transcriptCommand = "transcript-pass"
	// transcriptInterval is the shortest time between two child starts, so
	// also the age a usage figure can reach on a busy board.
	transcriptInterval = 5 * time.Minute
	// transcriptDeadline ends a child that hangs, before the next is due.
	transcriptDeadline = 4 * time.Minute
	// transcriptHistoryDeadline bounds the history part, so that a slow
	// history never costs the usage figures.
	transcriptHistoryDeadline = 2 * time.Minute
	// The child reads every transcript from its start of the window, not
	// only what was added, so its budgets are at least these.
	transcriptBudgetWall  = time.Minute
	transcriptBudgetBytes = 4 << 30
	maxTranscriptRequest  = 64 << 20
	maxTranscriptResult   = 16 << 20
)

// transcriptRequest is everything a usage read needs. The child gets it on
// stdin, because LabelKey is private.
type transcriptRequest struct {
	Program       string
	Now           time.Time
	Roots         []string
	Conversations []board.Conversation
	Config        boardusage.Config
	LabelKey      []byte
	Limits        *usagefacts.Result
}

// transcriptResult holds figures only, never transcript text.
type transcriptResult struct {
	Program      string
	Usage        *board.UsageView
	Observations []boardusage.ModelObservation
	HistoryError string
}

// report reads the transcripts in this process.
func (r transcriptRequest) report() boardusage.Report {
	return boardusage.Read(r.Config, r.Now, r.Roots, board.UsageMapping(r.Conversations))
}

// view adds the plan limits to report. The model observations come from the
// physical read, before the limits split one home into account groups.
func (r transcriptRequest) view(report boardusage.Report) *board.UsageView {
	mapping := board.UsageMapping(r.Conversations)
	observations := report.ModelObservations(mapping)
	if r.Limits != nil {
		report = board.WithPlanLimits(r.LabelKey, report, *r.Limits, r.Now)
	}
	return board.WithUsageModelObservations(board.Model{Conversations: r.Conversations}, report, mapping, observations).Usage
}

// transcriptStart runs one child to its end.
type transcriptStart func(ctx context.Context, request transcriptRequest) (transcriptResult, error)

// transcriptWatch holds the last compact result and runs at most one child.
type transcriptWatch struct {
	start transcriptStart
	logf  func(string, ...any)
	stops boardusage.PiStops
	// read has an entry when a child ended and no pass has used its result.
	read chan struct{}

	mu           sync.Mutex
	startedAt    time.Time
	cancel       context.CancelFunc // non-nil while a child runs
	done         chan struct{}
	view         *board.UsageView
	observations []boardusage.ModelObservation
	failed       bool // the newest read gave no result
}

// newTranscriptWatch starts from the figures of the last publication, so a
// restarted watch shows them until its first child ends.
func newTranscriptWatch(held board.Snapshot, start transcriptStart, logf func(string, ...any)) *transcriptWatch {
	return &transcriptWatch{start: start, logf: logf, read: make(chan struct{}, 1), view: held.Usage, observations: held.ModelObservations}
}

// usage returns the figures of the last child beside the model stops of this
// moment, and starts the next child when one is due. It never waits for one.
func (w *transcriptWatch) usage(request transcriptRequest) *board.UsageView {
	stops := w.stops.Read(request.Config.SessionFiles[boardusage.Pi], request.Roots)
	w.mu.Lock()
	defer w.mu.Unlock()
	if since := request.Now.Sub(w.startedAt); w.cancel == nil && (since < 0 || since >= transcriptInterval) {
		w.run(request)
	}
	if w.view == nil {
		return nil
	}
	var heldSince time.Time
	if at := w.view.ReadAt(); w.failed || request.Now.Sub(at) > board.LimitsStaleAfter {
		heldSince = at
	}
	return w.view.WithCurrent(request.Conversations, stops, w.observations, heldSince)
}

// run starts a child for request. The caller holds mu.
func (w *transcriptWatch) run(request transcriptRequest) {
	request.Program = version
	ctx, cancel := context.WithTimeout(context.Background(), transcriptDeadline)
	done := make(chan struct{})
	// Without its monotonic reading the time also counts a system sleep.
	w.startedAt, w.cancel, w.done = request.Now.Round(0), cancel, done
	go func() {
		defer close(done)
		result, err := w.start(ctx, request)
		if err == nil && (result.Program != version || result.Usage == nil) {
			err = errors.New("the child is another release")
		}
		stopped := errors.Is(ctx.Err(), context.Canceled)
		cancel()
		w.mu.Lock()
		w.cancel = nil
		if err == nil {
			w.view, w.observations, w.failed = result.Usage, result.Observations, false
		} else {
			w.failed = true
		}
		w.mu.Unlock()
		switch {
		case stopped:
			return
		case err != nil:
			w.logf("amq-board: transcript pass failed, the last figures stay: %v\n", err)
		case result.HistoryError != "":
			w.logf("amq-board: history pass: %s\n", result.HistoryError)
		}
		select {
		case w.read <- struct{}{}:
		default:
		}
	}()
}

// stop ends a running child and waits until it is gone.
func (w *transcriptWatch) stop() {
	w.mu.Lock()
	cancel, done := w.cancel, w.done
	w.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

func (r *syncRun) stopTranscripts() {
	if r != nil && r.transcripts != nil {
		r.transcripts.stop()
	}
}

// transcriptsRead signals that a child ended since the last pass.
func (r *syncRun) transcriptsRead() <-chan struct{} {
	if r == nil || r.transcripts == nil {
		return nil
	}
	return r.transcripts.read
}

// startTranscriptChild runs this program as the child. Its stdin stays open
// while it works: the child ends when the pipe closes, so it never outlives
// a watch that was killed.
func startTranscriptChild(ctx context.Context, request transcriptRequest) (transcriptResult, error) {
	var result transcriptResult
	program, err := os.Executable()
	if err != nil {
		return result, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, transcriptCommand)
	killProcessGroupOnCancel(cmd)
	cmd.WaitDelay = pipeCloseDelay
	out := &limitBuffer{max: maxTranscriptResult, overflow: cancel}
	cmd.Stdout, cmd.Stderr = out, os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return result, err
	}
	defer func() { _ = in.Close() }()
	if err := cmd.Start(); err != nil {
		return result, err
	}
	sendErr := json.NewEncoder(in).Encode(request)
	if err := cmd.Wait(); err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("%w: %w", ctx.Err(), err)
		}
		return result, err
	}
	if sendErr != nil {
		return result, sendErr
	}
	if err := json.Unmarshal(out.buf, &result); err != nil {
		return result, fmt.Errorf("transcript pass result: %w", err)
	}
	return result, nil
}

// runTranscriptChild is the child: it reads one request, prints one result
// and ends.
func runTranscriptChild(args []string, stdin io.Reader, stdout io.Writer) int {
	in := json.NewDecoder(io.LimitReader(stdin, maxTranscriptRequest))
	var request transcriptRequest
	if err := in.Decode(&request); len(args) != 0 || err != nil {
		fmt.Fprintln(os.Stderr, "amq-board: "+transcriptCommand+" is run by sync --watch only")
		return exitUsage
	}
	if request.Program != version {
		fmt.Fprintf(os.Stderr, "amq-board: transcript pass: this is release %s, the watch is %s\n", version, request.Program)
		return exitGeneral
	}
	time.AfterFunc(transcriptDeadline, func() { os.Exit(exitGeneral) })
	go func() {
		_, _ = io.Copy(io.Discard, stdin)
		os.Exit(exitGeneral)
	}()
	if _, set := os.LookupEnv("GOGC"); !set {
		debug.SetGCPercent(watchGCPercent)
	}
	request.Config.BudgetWall = max(request.Config.BudgetWall, transcriptBudgetWall)
	request.Config.BudgetBytes = max(request.Config.BudgetBytes, transcriptBudgetBytes)
	result := transcriptResult{Program: version, Usage: request.view(request.report())}
	result.Observations = result.Usage.ModelObservations()
	// The transcript rows are dead now; the history merge has its own peak.
	debug.FreeOSMemory()
	ctx, cancel := context.WithTimeout(context.Background(), transcriptHistoryDeadline)
	defer cancel()
	if err := publishHistory(ctx, request.Config); err != nil {
		result.HistoryError = err.Error()
	}
	if err := json.NewEncoder(stdout).Encode(result); err != nil {
		fmt.Fprintln(os.Stderr, "amq-board: transcript pass:", err)
		return exitGeneral
	}
	return 0
}

// publishHistory runs one history pass with the state the last one saved.
func publishHistory(ctx context.Context, cfg boardusage.Config) error {
	fx, err := limitsEffects()
	if err != nil {
		return err
	}
	store, err := historyViewStore(fx)
	if err != nil {
		return err
	}
	return (&historyPublisher{}).publishHistoryView(ctx, cfg, fx, store)
}
