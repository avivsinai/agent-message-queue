package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	usagefacts "github.com/avivsinai/agent-message-queue/usage"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

// The watch never reads the harness transcripts into its own heap. It starts
// this program again as a child that reads them, merges the machine history,
// prints one compact result and ends, which returns its memory.
const (
	// transcriptCommand is internal: only the watch runs it.
	transcriptCommand = "transcript-pass"
	// transcriptInterval is the shortest time between two child starts. A
	// child starts with a pass and a pass publishes its figures, so on a busy
	// board a figure gets up to two watchEventGap older than this.
	transcriptInterval = 5 * time.Minute
	// transcriptDeadline ends a child that hangs, before the next is due.
	transcriptDeadline = 4 * time.Minute
	// transcriptHistoryDeadline bounds the collection of new history. The
	// merge after it takes no context; only transcriptDeadline ends it.
	transcriptHistoryDeadline = 2 * time.Minute
	// The child reads every transcript from its start of the window, not
	// only what was added, so its budgets are at least these. The time has
	// a limit below transcriptDeadline: a large budget then ends in a
	// partial read and not in a killed child.
	transcriptBudgetWall    = time.Minute
	transcriptBudgetWallMax = 3 * time.Minute
	transcriptBudgetBytes   = 4 << 30
	maxTranscriptRequest    = 64 << 20
	maxTranscriptResult     = 16 << 20
)

// transcriptRequest is everything a usage and history read needs. The child
// gets it on stdin, because LabelKey and native session IDs are private.
type transcriptRequest struct {
	Program         string
	Now             time.Time
	Roots           []string
	Conversations   []board.Conversation
	Config          boardusage.Config
	LabelKey        []byte
	Limits          *usagefacts.Result
	ModelCostFilter *transcriptModelCostFilter
}

// transcriptModelCostFilter is the JSON wire form of native response windows.
// SessionRef is deliberately a struct map key in memory and cannot be encoded
// as a JSON object key.
type transcriptModelCostFilter struct {
	Windows []transcriptModelCostWindow
}

type transcriptModelCostWindow struct {
	Harness string
	Session string
	Windows []boardusage.HistoryWindow
}

func newTranscriptModelCostFilter(filter *boardusage.HistoryResponseFilter) *transcriptModelCostFilter {
	if filter == nil {
		return nil
	}
	refs := make([]boardusage.SessionRef, 0, len(filter.Windows))
	for ref := range filter.Windows {
		refs = append(refs, ref)
	}
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].Harness != refs[j].Harness {
			return refs[i].Harness < refs[j].Harness
		}
		return refs[i].ID < refs[j].ID
	})
	wire := &transcriptModelCostFilter{Windows: make([]transcriptModelCostWindow, 0, len(refs))}
	for _, ref := range refs {
		windows := append([]boardusage.HistoryWindow(nil), filter.Windows[ref]...)
		sort.Slice(windows, func(i, j int) bool {
			if !windows[i].Since.Equal(windows[j].Since) {
				return windows[i].Since.Before(windows[j].Since)
			}
			return windows[i].Until.Before(windows[j].Until)
		})
		wire.Windows = append(wire.Windows, transcriptModelCostWindow{Harness: ref.Harness, Session: ref.ID, Windows: windows})
	}
	return wire
}

func (f *transcriptModelCostFilter) usageFilter() *boardusage.HistoryResponseFilter {
	if f == nil {
		return nil
	}
	filter := &boardusage.HistoryResponseFilter{Windows: make(map[boardusage.SessionRef][]boardusage.HistoryWindow, len(f.Windows))}
	for _, row := range f.Windows {
		filter.Windows[boardusage.SessionRef{Harness: row.Harness, ID: row.Session}] = row.Windows
	}
	return filter
}

// transcriptResult holds figures only, never transcript text. The child
// prints it before the history part, then the error of that part as a second
// JSON value, empty when there is none.
type transcriptResult struct {
	Program      string
	Usage        *board.UsageView
	Observations []boardusage.ModelObservation
	Uses         boardusage.ModelUses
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

// transcriptStart runs one child to its end. It calls figures at most once,
// as soon as the child has the usage figures; an error after that call is an
// error of the history part.
type transcriptStart func(ctx context.Context, request transcriptRequest, figures func(transcriptResult)) error

// transcriptWatch holds the last compact result and runs at most one child.
type transcriptWatch struct {
	start transcriptStart
	logf  func(string, ...any)
	stops boardusage.PiStops
	// read has an entry when a usage read ended and no pass has used it.
	read chan struct{}

	mu              sync.Mutex
	startedAt       time.Time
	cancel          context.CancelFunc // non-nil while a child runs
	done            chan struct{}
	view            *board.UsageView
	observations    []boardusage.ModelObservation
	uses            boardusage.ModelUses
	failed          bool // the newest read gave no result
	modelCostFilter *boardusage.HistoryResponseFilter
}

// newTranscriptWatch starts from the figures of the last publication, so a
// restarted watch shows them until its first child ends.
func newTranscriptWatch(held board.Snapshot, start transcriptStart, logf func(string, ...any)) *transcriptWatch {
	w := &transcriptWatch{start: start, logf: logf, read: make(chan struct{}, 1)}
	if held.Usage != nil && held.Usage.NotReadWhy == "" {
		w.view, w.observations = held.Usage, held.ModelObservations
	}
	w.setModelCostSnapshot(held)
	return w
}

// setModelCostSnapshot derives native response windows in the watch, which
// already owns the verified board evidence. The history child never runs a
// facts command or reads a published board just to reconstruct this filter.
func (w *transcriptWatch) setModelCostSnapshot(state board.Snapshot) {
	filter, err := board.ModelCostHistoryFilter(state)
	w.mu.Lock()
	if err == nil {
		w.modelCostFilter = &filter
	} else {
		w.modelCostFilter = nil
	}
	w.mu.Unlock()
	if err != nil {
		w.logf("amq-board: model cost history filter: %v\n", err)
	}
}

// usage returns the figures of the last child beside the model stops of this
// moment, and starts the next child when one is due. It never waits for one.
func (w *transcriptWatch) usage(request transcriptRequest) *board.UsageView {
	stops := w.stops.Read(request.Config.SessionFiles[boardusage.Pi], request.Roots)
	w.mu.Lock()
	request.ModelCostFilter = newTranscriptModelCostFilter(w.modelCostFilter)
	defer w.mu.Unlock()
	if since := request.Now.Sub(w.startedAt); w.cancel == nil && (since < 0 || since >= transcriptInterval) {
		w.run(request)
	}
	if w.view == nil {
		return board.UnreadUsage(w.failed).WithCurrent(request.Conversations, stops, nil, nil, time.Time{})
	}
	var heldSince time.Time
	if at := w.view.ReadAt(); w.failed || request.Now.Sub(at) > board.LimitsStaleAfter {
		heldSince = at
	}
	return w.view.WithCurrent(request.Conversations, stops, w.observations, w.uses, heldSince)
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
		read := false
		err := w.start(ctx, request, func(result transcriptResult) {
			read = true
			w.mu.Lock()
			w.view, w.observations, w.uses, w.failed = result.Usage, result.Observations, result.Uses, false
			w.mu.Unlock()
			w.signal()
		})
		stopped := errors.Is(ctx.Err(), context.Canceled)
		cancel()
		w.mu.Lock()
		w.cancel, w.failed = nil, !read
		w.mu.Unlock()
		switch {
		case stopped || err == nil:
		case read:
			w.logf("amq-board: history pass: %v\n", err)
		default:
			w.logf("amq-board: transcript pass failed, no new usage figures: %v\n", err)
			w.signal()
		}
	}()
}

// signal asks for one pass that publishes the outcome of a usage read.
func (w *transcriptWatch) signal() {
	select {
	case w.read <- struct{}{}:
	default:
	}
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

// transcriptsRead signals that a usage read ended since the last pass.
func (r *syncRun) transcriptsRead() <-chan struct{} {
	if r == nil || r.transcripts == nil {
		return nil
	}
	return r.transcripts.read
}

// errNotThisRelease names the remedy: the watch keeps its image, but each
// later child would start from the same replaced file.
var errNotThisRelease = errors.New("the program file is not this release any more; restart the watch")

// transcriptProgram is the file a child starts from. On Linux it is the
// running image itself, also after a package upgrade replaced or removed the
// file it was started from. On macOS the watch runs from its private copy.
func transcriptProgram() (string, error) {
	if runtime.GOOS == "linux" {
		return "/proc/self/exe", nil
	}
	return os.Executable()
}

// startTranscriptChild runs this program as the child. Its stdin stays open
// while it works: the child ends when the pipe closes, so it never outlives
// a watch that was killed.
func startTranscriptChild(ctx context.Context, request transcriptRequest, figures func(transcriptResult), logf func(string, ...any)) error {
	program, err := transcriptProgram()
	if err != nil {
		return err
	}
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(run, program, transcriptCommand)
	cmd.Args[0] = os.Args[0]
	killProcessGroupOnCancel(cmd)
	cmd.WaitDelay = pipeCloseDelay
	var stderr firstLine
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); errors.Is(err, os.ErrNotExist) {
		return errNotThisRelease
	} else if err != nil {
		return err
	}
	if json.NewEncoder(in).Encode(request) != nil {
		// The child is gone or ends now; its end says why.
		_ = in.Close()
	}
	results := json.NewDecoder(io.LimitReader(out, maxTranscriptResult))
	var result transcriptResult
	var historyError string
	readErr := results.Decode(&result)
	if readErr == nil {
		if result.Program != version || result.Usage == nil {
			readErr = errNotThisRelease
		} else {
			figures(result)
			readErr = results.Decode(&historyError)
		}
	}
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		// Nobody reads the rest, so the child must not wait for a reader.
		cancel()
	}
	waitErr := cmd.Wait()
	return transcriptOutcome(ctx, readErr, waitErr, historyError, stderr.line(), logf)
}

// transcriptOutcome returns the error of a child that ended. The first stderr
// line of a child that ended well goes to logf as it is: the child's own log
// gave it a time and the name of the program.
func transcriptOutcome(ctx context.Context, readErr, waitErr error, historyError, stderr string, logf func(string, ...any)) error {
	// A release without this command, or with another request, exits so. The
	// runtime uses the same status for a crash, but not with this name.
	var exit *exec.ExitError
	otherUsage := errors.As(waitErr, &exit) && exit.ExitCode() == exitUsage && strings.HasPrefix(stderr, "amq-board: ")
	if stderr != "" && readErr == nil && waitErr == nil {
		logf("%s\n", stderr)
	}
	switch {
	case otherUsage || errors.Is(readErr, errNotThisRelease):
		return errNotThisRelease
	case readErr == nil && waitErr == nil && historyError == "":
		return nil
	case readErr == nil && waitErr == nil:
		return errors.New(historyError)
	case ctx.Err() != nil:
		return ctx.Err()
	}
	err := waitErr
	if err == nil || readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		err = fmt.Errorf("transcript pass result: %w", readErr)
	}
	if stderr != "" {
		err = fmt.Errorf("%s: %w", stderr, err)
	}
	return err
}

// firstLine keeps the first line of a child's stderr, which names the cause
// of a crash, so that the log of the watch gets one line of it and not a dump.
type firstLine struct{ text []byte }

func (l *firstLine) Write(p []byte) (int, error) {
	if len(l.text) < stderrTail && !bytes.Contains(l.text, []byte("\n")) {
		l.text = append(l.text, p[:min(len(p), stderrTail)]...)
	}
	return len(p), nil
}

func (l *firstLine) line() string {
	line, _, _ := bytes.Cut(l.text, []byte("\n"))
	return string(line)
}

// runTranscriptChild is the child: it reads one request, prints the usage
// result, then the history error, and ends.
func runTranscriptChild(args []string, stdin io.Reader, stdout io.Writer) int {
	in := json.NewDecoder(io.LimitReader(stdin, maxTranscriptRequest))
	var request transcriptRequest
	if err := in.Decode(&request); len(args) != 0 || err != nil {
		fmt.Fprintln(os.Stderr, "amq-board: "+transcriptCommand+" is run by sync --watch only")
		return exitUsage
	}
	out := json.NewEncoder(stdout)
	if request.Program != version {
		// The watch reads the other release from the result.
		_ = out.Encode(transcriptResult{Program: version})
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
	if err := out.Encode(request.read()); err != nil {
		fmt.Fprintln(os.Stderr, "amq-board: transcript pass:", err)
		return exitGeneral
	}
	// The transcript rows are dead now; the history merge has its own peak.
	debug.FreeOSMemory()
	ctx, cancel := context.WithTimeout(context.Background(), transcriptHistoryDeadline)
	defer cancel()
	historyError := ""
	if err := publishHistory(ctx, request.Config, request.Now, request.ModelCostFilter.usageFilter()); err != nil {
		historyError = err.Error()
	}
	if err := out.Encode(historyError); err != nil {
		fmt.Fprintln(os.Stderr, "amq-board: transcript pass:", err)
		return exitGeneral
	}
	return 0
}

// read is the usage part of the child.
func (r transcriptRequest) read() transcriptResult {
	r.Config.BudgetWall = min(max(r.Config.BudgetWall, transcriptBudgetWall), transcriptBudgetWallMax)
	r.Config.BudgetBytes = max(r.Config.BudgetBytes, transcriptBudgetBytes)
	report := r.report()
	view := r.view(report)
	return transcriptResult{Program: version, Usage: view, Observations: view.ModelObservations(), Uses: r.modelUses(report)}
}

// modelUses reads which model each seat used, and when: from report for the
// harnesses that the usage history does not keep, and from that history, as
// the last collection left it, for the others.
func (r transcriptRequest) modelUses(report boardusage.Report) boardusage.ModelUses {
	mapping := board.ModelUseMapping(r.Conversations)
	uses := report.ModelUses(mapping)
	store, err := readHistoryViewStore()
	if errors.Is(err, fs.ErrNotExist) {
		return uses
	}
	if err == nil {
		var kept boardusage.ModelUses
		kept, err = boardusage.HistoryModelUses(store, mapping)
		uses = uses.Merge(kept, time.Time{})
	}
	if err != nil && !errors.Is(err, edge.ErrHistoryPending) {
		log.Printf("amq-board: model uses: %v", err)
	}
	return uses
}

// publishHistory runs one history pass with the state the last one saved.
// started is the start of this child in the watch.
func publishHistory(ctx context.Context, cfg boardusage.Config, started time.Time, filter *boardusage.HistoryResponseFilter) error {
	fx, err := limitsEffects()
	if err != nil {
		return err
	}
	store, err := historyViewStore(fx)
	if err != nil {
		return err
	}
	publisher := &historyPublisher{started: started, modelCostFilter: filter}
	return publisher.publishHistoryView(ctx, cfg, fx, store)
}
