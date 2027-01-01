package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/loginservice"
	"github.com/avivsinai/agent-message-queue/internal/passkey"
)

func readPublishedSnapshot(runCtx context.Context) (board.Snapshot, board.Store, board.FileConfig, board.Freshness, error) {
	dir, err := os.Getwd()
	if err != nil {
		return board.Snapshot{}, board.Store{}, board.FileConfig{}, board.Freshness{}, err
	}
	cfg, warnings := loadConfig(dir)
	for _, w := range warnings {
		fmt.Fprintln(os.Stderr, "amq-board: config:", w)
	}
	printDeprecations(cfg)
	store, err := resolveStore(runCtx, newEnv(dir, execRunner{}))
	if err != nil {
		return board.Snapshot{}, board.Store{}, cfg, board.Freshness{}, err
	}
	state, err := store.ReadView(runCtx)
	return state, store, cfg, store.Freshness(), err
}

// checkNotifyContext resolves and pins the live project route independently
// of a published snapshot, which is allowed to be stale.
func checkNotifyContext(ctx context.Context) (board.Store, board.Env, board.FileConfig, string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return board.Store{}, board.Env{}, board.FileConfig{}, "", err
	}
	cfg, warnings := loadConfig(dir)
	for _, w := range warnings {
		fmt.Fprintln(os.Stderr, "amq-board: config:", w)
	}
	printDeprecations(cfg)
	store, env, err := resolveBoardContext(ctx, newEnv(dir, execRunner{}))
	if err != nil {
		return board.Store{}, board.Env{}, cfg, "", err
	}
	if err := env.Run.(execRunner).amqValidate(ctx); err != nil {
		return board.Store{}, board.Env{}, cfg, "", err
	}
	bc, err := readBoardContext(ctx, env)
	return store, env, cfg, bc.Session, err
}

// notifyRoster asks the live AMQ root directly, under the same command
// binding as delivery. Name is the session name, empty for the base queue.
func notifyRoster(ctx context.Context, env board.Env) ([]board.RosterEntry, error) {
	bc, err := readBoardContext(ctx, env)
	if err != nil {
		return nil, err
	}
	raw, err := env.Run.Run(ctx, env.Dir, []string{"amq", "who", "--json"})
	if err != nil {
		return nil, err
	}
	var scopes []struct {
		Name, Scope, Root string
		Agents            []struct {
			Handle string `json:"handle"`
		} `json:"agents"`
	}
	if err := json.Unmarshal(raw, &scopes); err != nil {
		return nil, err
	}
	root, err := filepath.EvalSymlinks(bc.Root)
	if err != nil {
		return nil, err
	}
	baseRoot, err := filepath.EvalSymlinks(bc.BaseRoot)
	if err != nil {
		return nil, err
	}
	var roster []board.RosterEntry
	for _, scope := range scopes {
		scopeRoot, err := filepath.EvalSymlinks(scope.Root)
		if err != nil {
			return nil, err
		}
		local := scopeRoot == root
		baseScope := scope.Scope == "base" && scope.Name == "" && scopeRoot == baseRoot
		sessionScope := scope.Scope == "session" && scope.Name != "" && filepath.Dir(scopeRoot) == baseRoot
		if !local && !baseScope && !sessionScope {
			continue
		}
		for _, agent := range scope.Agents {
			if fsq.ValidateHandle(agent.Handle) != nil {
				continue
			}
			session := scope.Name
			if local && scope.Scope != "base" {
				session = bc.Session
			}
			roster = append(roster, board.RosterEntry{Session: session, Handle: agent.Handle, ValidHandle: true})
		}
	}
	return roster, nil
}

func boardSyncLog(stderr *os.File) io.Writer {
	path := outputFilePath(stderr)
	if !strings.HasSuffix(path, "/extensions/board/watch.log") {
		return stderr
	}
	return loginservice.LogSink(path, stderr)
}

func boardServeLog(stderr *os.File) io.Writer {
	path := outputFilePath(stderr)
	if !strings.HasSuffix(path, "/extensions/board/serve.log") {
		return stderr
	}
	return loginservice.LogSink(path, stderr)
}

var errBoardWatcherRunning = errors.New("another board watcher runs on this board")

// watchGCPercent bounds the dead heap of a long-running watch in proportion to
// its live heap. A fixed limit near the live heap makes the collector run all
// the time.
const watchGCPercent = 35

func runSync(args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runSyncWithContext(ctx, args)
}

func runSyncWithContext(parent context.Context, args []string) int {
	// launchd can restart a watch that fails before it resolves its project.
	// Its inherited log continues to belong to the installed unit on a reroute.
	log := boardSyncLog(os.Stderr)
	flags := flag.NewFlagSet("amq-board sync", flag.ContinueOnError)
	flags.SetOutput(log)
	noSelfUpgrade := flags.Bool("no-self-upgrade", false, "keep the running release until restart")
	init := flags.Bool("init", false, "initialize the project store for the first time")
	metricsOut := metricsPathFlag(flags, "metrics-out", metricsFilePath)
	watch := flags.Bool("watch", false, "react to queue/read requests; otherwise acquire every ten minutes")
	session := sessionFlag(flags, "resolve the board and floor notices in this AMQ session")
	notify := flags.String("notify", "", "send floor problems to these handles and override the digest recipient (with --watch)")
	as := flags.String("as", "", "observer for floor notices and the daily digest (with --watch)")
	// --suggestions was retired in this release; the flag is accepted for
	// compatibility but prints a deprecation warning when set.
	suggestions := flags.Bool("suggestions", false, "deprecated; fails with exit 2")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsage
	}
	if flags.NArg() != 0 {
		return exitUsage
	}
	if *suggestions {
		_, _ = fmt.Fprintln(log, "amq-board sync: --suggestions was removed in this release; local-model suggestions no longer run. The CLI exits with code 2. There is no replacement flag.")
		return exitUsage
	}
	if *notify != "" && !*watch {
		_, _ = fmt.Fprintln(log, "amq-board sync: --notify requires --watch")
		return exitUsage
	}
	if *as != "" && !*watch {
		_, _ = fmt.Fprintln(log, "amq-board sync: --as requires --watch")
		return exitUsage
	}
	recipients, err := watchRecipients(*notify, *as)
	if err != nil {
		_, _ = fmt.Fprintln(log, "amq-board sync:", err)
		return exitUsage
	}
	if *watch {
		if err := boardRunFromStore(version); err != nil {
			_, _ = fmt.Fprintln(log, "amq-board: keeps running from the installed image:", err)
		}
		if _, set := os.LookupEnv("GOGC"); !set {
			debug.SetGCPercent(watchGCPercent)
		}
	}
	dir, err := os.Getwd()
	if err != nil {
		_, _ = fmt.Fprintln(log, err)
		return exitGeneral
	}
	ctx := parent
	env := newEnv(dir, execRunner{})
	bc, err := readBoardRoute(ctx, env, *session)
	if err != nil {
		_, _ = fmt.Fprintln(log, err)
		return exitcode.GetExitCode(err)
	}
	store, env, err := resolveBoardSession(ctx, env, *session)
	if err != nil {
		_, _ = fmt.Fprintln(log, err)
		return exitcode.GetExitCode(err)
	}
	if *init {
		if err = store.Init(ctx); err != nil {
			_, _ = fmt.Fprintln(log, err)
			return exitGeneral
		}
	}
	if *watch {
		wanted, lockErr := startBoardWatchIntentLock(store.Dir, log)
		if lockErr == nil {
			defer wanted()
			var release func()
			release, lockErr = waitBoardWatchLock(ctx, store.Dir, log)
			if lockErr == nil {
				defer release()
			}
		}
		if lockErr != nil {
			if !errors.Is(lockErr, errBoardWatcherRunning) {
				_, _ = fmt.Fprintln(log, lockErr)
			}
			return exitGeneral
		}
	}
	var initial board.Snapshot
	if *watch {
		initial, err = store.ReadWatchState(ctx, board.Snapshot{})
	} else {
		initial, err = store.ReadContext(ctx)
	}
	if err != nil {
		_, _ = fmt.Fprintln(log, err)
		return exitGeneral
	}
	store.ProjectID = initial.ProjectID
	// Reuse the view's last-good configuration rule, without running a view.
	loader := &board.Live{Load: func() (board.FileConfig, []string) { return loadConfig(dir) }, Now: time.Now, Logf: func(f string, a ...any) { _, _ = fmt.Fprintf(log, f+"\n", a...) }}
	if err := validateDailyDigestRecipients(loader.ReloadConfig().Board, recipients, *as, bc.Session); *watch && err != nil {
		_, _ = fmt.Fprintln(log, "amq-board sync: daily digest is off:", err)
	}
	token := &ghToken{}
	memos := map[string]*providerMemo{}
	limits := &serveLimits{}
	logf := func(format string, args ...any) { _, _ = fmt.Fprintf(log, format, args...) }
	run := &syncRun{metricsOut: *metricsOut, dir: dir, env: env, store: store, session: bc.Session, root: bc.Root, loader: loader, token: token, memos: memos, limits: limits, watch: *watch, notifier: *as, held: initial, retroRunner: env.Run}
	if *watch {
		run = newWatchRun(dir, env, store, bc, initial, loader, logf)
		run.metricsOut, run.notifier = *metricsOut, *as
	}
	floor := floorStep(run, *as, recipients, log)
	if *watch {
		sched := startEventScheduler(run, floor, logf, time.Now)
		sched.followed = &followedStep{run: run, observer: *as, recipients: recipients, logf: logf}
		baseRoot := initial.BaseRoot
		initial = board.Snapshot{}
		stateDir := boardStoreStateDir(baseRoot)
		ctrl := newBoardWatchController(stateDir, *noSelfUpgrade, logf)
		sched.refresh = &boardRefreshDriver{ctrl: ctrl, process: "watch", logf: logf, now: time.Now}
		return sched.await(ctx)
	}
	code := watchLoop(ctx, false, run.pass, nil, func(context.Context) bool { return true }, log)
	if *init && code == 0 && ctx.Err() == nil {
		printNewBoardSteps(os.Stdout)
	}
	return code
}

const boardInitCommand = "amq-board sync --init"

// printNewBoardSteps says how the owner opens a new board and, when the
// account has no passkey, how to add the one that signs approvals.
func printNewBoardSteps(stdout io.Writer) {
	_, _ = fmt.Fprintln(stdout, "To open the board, run: amq-board serve")
	if file, err := passkey.OwnerFile(); err == nil {
		if keys, err := file.Keys(); err == nil && len(keys) != 0 {
			return
		}
	}
	_, _ = fmt.Fprintf(stdout, "To approve team requests on the board, add a passkey in your own terminal: %s\n", passkeyAddCommand)
}

// watchRecipients validates the arguments both ways of starting a watch accept.
func watchRecipients(notify, observer string) ([]string, error) {
	if observer == "" {
		if notify != "" {
			return nil, errors.New("--notify and --as are required together")
		}
		return nil, nil
	}
	if fsq.ValidateHandle(observer) != nil {
		return nil, fmt.Errorf("invalid observer %q", observer)
	}
	if notify == "" {
		return nil, nil
	}
	handles := strings.Split(notify, ",")
	for i, h := range handles {
		handles[i] = strings.TrimSpace(h)
		if fsq.ValidateHandle(handles[i]) != nil {
			return nil, fmt.Errorf("invalid recipient %q", handles[i])
		}
	}
	return handles, nil
}

const unrecordedRefreshInterval = time.Hour

type unrecordedMemo struct {
	valid      bool
	read       bool
	retry      bool
	generation uint64
	checkedAt  time.Time
	captures   []board.OwnerCapture
}

func newWatchRun(dir string, env board.Env, store board.Store, bc boardContext, initial board.Snapshot, loader *board.Live, logf func(string, ...any)) *syncRun {
	run := &syncRun{dir: dir, env: env, store: store, session: bc.Session, root: bc.Root, loader: loader, token: &ghToken{}, memos: map[string]*providerMemo{}, limits: &serveLimits{}, watch: true, held: initial, retroRunner: env.Run}
	run.projection = &serveSnapshot{store: &run.store, now: time.Now, history: readHistoryViewStore, retroDir: dir, retroRunner: env.Run, skipRetro: true, storedCopy: true}
	run.transcripts = newTranscriptWatch(initial, func(ctx context.Context, request transcriptRequest, figures func(transcriptResult)) error {
		return startTranscriptChild(ctx, request, figures, logf)
	}, logf)
	return run
}

// syncRun holds what one sync process keeps between passes.
type syncRun struct {
	metricsOut string
	dir        string
	env        board.Env
	store      board.Store
	session    string
	root       string
	loader     *board.Live
	token      *ghToken
	memos      map[string]*providerMemo
	limits     *serveLimits
	// transcripts is the watch's short-lived reader of harness transcripts.
	transcripts *transcriptWatch
	watch       bool
	notifier    string
	history     source.WatchHistory
	held        board.Snapshot
	healthMu    sync.Mutex
	health      *board.NamedResult
	// lifecycleGen is the generation whose lifecycle answer lifecycleHas
	// holds. Quiet watch passes reuse it without loading envelopes again.
	lifecycleGen           uint64
	lifecycleHas           bool
	unrecordedHas          bool
	unrecordedEvidenceRead bool
	unrecordedMemo         unrecordedMemo
	retro                  *retroScheduler
	retroRunner            retroScheduleRunner
	projection             *serveSnapshot
	retroWarning           string
	metricsOmission        string // last omission logged; a repeat is not logged
	planMu                 sync.Mutex
	planRequests           chan planRequest
	planWG                 sync.WaitGroup
	planStopped            bool
	planMode               string // last good dispatch.plan mode ("advise" or "off")
	planModeLoaded         bool
	planModeWarning        string // last refusal logged; a repeat is not logged
}

// sourceOptions bounds a pass by who waits for it. A one-shot sync has a
// person waiting, so its GitHub read and its limits read are short. A watch
// pass has no one waiting: both keep the source deadline, so a slow answer is
// a result and not a failed read every pass.
func (r *syncRun) sourceOptions() sourceOptions {
	if r.watch {
		return sourceOptions{limits: r.limits.run, transcripts: r.transcripts}
	}
	return sourceOptions{githubTimeout: oneShotGitHubTimeout, limits: oneShotLimits}
}

// loadState reuses the verified publication until the committed pair changes.
func (r *syncRun) loadState(ctx context.Context) (board.Snapshot, error) {
	var state board.Snapshot
	var err error
	if r.watch {
		state, err = r.store.ReadWatchState(ctx, r.held)
	} else {
		state, err = r.store.ReadPublication(ctx, r.held)
	}
	if err == nil {
		r.held = state
	}
	return state, err
}

func refreshHistory(ctx context.Context, env board.Env, store board.Store, state board.Snapshot, acquisition board.Acquisition) board.Acquisition {
	history, messages, evidence, answerReceipts := source.ReadHistory(ctx, env, store.BaseRoot, state.Pruned, state.Messages)
	results := make([]board.NamedResult, 0, len(acquisition.Input.Results)+1)
	for _, result := range acquisition.Input.Results {
		if result.Name != "amq-history" {
			results = append(results, result)
		}
	}
	acquisition.Input.Results = append(results, board.NamedResult{Name: "amq-history", Result: history})
	acquisition.Messages, acquisition.Evidence = messages, evidence
	acquisition.AnswerReceipts = answerReceipts
	return acquisition
}

// verifyBeadCommandDatabase proves that the directory used by printed bead
// commands resolves to the acquisition's database. A mismatch keeps the facts
// but degrades their command authority; no private path enters the detail.
func verifyBeadCommandDatabase(ctx context.Context, runner execRunner, baseRoot string, results []board.NamedResult, limit time.Duration) {
	for i := range results {
		result := &results[i].Result
		if results[i].Name != "beads" || result.Status != board.StatusOK || result.Namespace == "" {
			continue
		}
		cause := "database_mismatch"
		if baseRoot == "" || !filepath.IsAbs(baseRoot) {
			cause = "invalid_base_root"
		} else if commandDatabase, err := beadCommandDatabaseAt(ctx, runner, filepath.Dir(baseRoot), limit); err != nil {
			cause = "bd_info_failed"
		} else if commandDatabase == result.Namespace {
			continue
		}
		log.Printf("amq-board: beads command database check: %q", cause)
		result.Status = board.StatusDegraded
		result.ReadFailed = true
		result.Detail = "beads command directory does not resolve to the acquired database"
		result.Coverage.Unresolved++
		result.Coverage.Detail = result.Detail
	}
}

func beadCommandDatabaseAt(ctx context.Context, runner execRunner, dir string, limit time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	raw, err := runner.runWithoutEnv(ctx, dir, []string{"bd", "--readonly", "--sandbox", "info", "--json"}, "BEADS_DIR", "BEADS_DB")
	if err != nil {
		return "", err
	}
	var info map[string]json.RawMessage
	if err := json.Unmarshal(raw, &info); err != nil {
		return "", err
	}
	rawPath, ok := info["database_path"]
	if !ok {
		return "", errors.New("database_path missing")
	}
	databasePath := ""
	if err := json.Unmarshal(rawPath, &databasePath); err != nil {
		return "", err
	}
	if databasePath == "" {
		return "", errors.New("database_path missing")
	}
	path, err := filepath.Abs(databasePath)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(path)
}

// pass acquires and publishes one generation and returns the published state.
func (r *syncRun) pass(ctx context.Context) (board.Snapshot, error) {
	env := r.env
	dir := r.dir
	store := r.store
	var err error
	state, err := r.loadState(ctx)
	if err != nil {
		return board.Snapshot{}, err
	}
	if err = env.Run.(execRunner).amqValidate(ctx); err != nil {
		return board.Snapshot{}, err
	}
	cfg := r.loader.ReloadConfig()
	runner := env.Run.(execRunner)
	opt := r.sourceOptions()
	opt.claudeLists = state.ClaudeLists
	if cfg.SourceGitHub && cfg.TokenOnce {
		runner.ghToken, opt.ghAccount = r.token.get(ctx, newEnv(dir, runner), r.loader.Logf)
	}
	opt.provider = func(e source.External) board.Source {
		memo := r.memos[e.Provider.Name]
		if memo == nil {
			memo = &providerMemo{}
			r.memos[e.Provider.Name] = memo
		}
		return memoProvider{External: e, memo: memo}
	}
	projectID := state.ProjectID
	sourceEnv := store.LabelEnv(newEnv(dir, runner))
	now := r.loader.Now()
	memo := r.unrecordedMemo
	outsideWrite := memo.valid && state.Generation != memo.generation
	slowRead := memo.valid && now.Sub(memo.checkedAt) >= unrecordedRefreshInterval
	needRead := !memo.valid || memo.retry || outsideWrite || slowRead
	if r.lifecycleGen == 0 || r.lifecycleGen != state.Generation || !r.unrecordedEvidenceRead || slowRead {
		r.lifecycleHas = state.HasInstructionLifecycle(ctx)
		r.unrecordedHas, r.unrecordedEvidenceRead = state.HasUnrecordedCapture(ctx)
		r.lifecycleGen = state.Generation
	}
	sourceEnv.HasInstructionLifecycle = r.lifecycleHas
	// A retry reads after the history read, where a degraded source or
	// history skips the command whose result would be discarded.
	sourceEnv.HasUnrecordedCapture = r.unrecordedHas && (!memo.valid || outsideWrite || slowRead)
	machine := board.ReadMachineLoad(now)
	// The other computers are read beside the sources, and into their own store.
	remote := make(chan error, 1)
	go func() { remote <- refreshRemoteUsage(ctx, cfg.Usage, now, r.watch, r.loader.Logf) }()
	acquisition := acquireBoard(ctx, sourceEnv, cfg, opt)
	if err := <-remote; err != nil && ctx.Err() == nil {
		r.loader.Logf("usage of other computers not stored: %v", err)
	}
	acquisition.Machine = machine
	verifyBeadCommandDatabase(ctx, runner, store.BaseRoot, acquisition.Input.Results, board.SourceTimeout)
	acquisition.ProjectID = projectID
	acquisition.NotifierHandle = r.notifier
	acquisition.Input.SelfRefresh = r.watch
	if r.watch {
		h, m, e, receipts, observed := r.history.Read(ctx, env, store.BaseRoot, state.Pruned, state.Generation, state)
		results := acquisition.Input.Results[:0]
		for _, result := range acquisition.Input.Results {
			if result.Name != "amq-history" {
				results = append(results, result)
			}
		}
		acquisition.Input.Results = append(results, board.NamedResult{Name: "amq-history", Result: h})
		acquisition.Messages, acquisition.Evidence, acquisition.AnswerReceipts, acquisition.Observed = m, e, receipts, observed
	} else {
		acquisition = refreshHistory(ctx, env, store, state, acquisition)
	}
	if !sourceEnv.HasInstructionLifecycle && board.HasInstructionLifecycleMessages(acquisition.Messages) {
		sourceEnv.HasInstructionLifecycle = true
		source.RefreshOwnerInstructions(ctx, sourceEnv, store.BaseRoot, acquisition.Input.Results)
	}
	newCapture := board.HasInstructionCaptureMessages(acquisition.Messages, store.BaseRoot)
	unrecordedHas := r.unrecordedHas || board.HasUnrecordedCaptureMessages(acquisition.Messages, store.BaseRoot)
	needRead = needRead || newCapture
	// A source-stage read ran before this history read, so a capture or
	// lifecycle row in this watch delta may postdate it: read again.
	historyArrived := r.watch && newCapture
	readAttempted := sourceEnv.HasUnrecordedCapture && !historyArrived
	if needRead && !readAttempted && historyReadOK(acquisition.Input.Results) &&
		(unrecordedHas || newCapture || outsideWrite || slowRead || memo.retry) {
		sourceEnv.HasUnrecordedCapture = true
		source.RefreshUnrecordedOwnerMessages(ctx, sourceEnv, store.BaseRoot, acquisition.Input.Results)
		readAttempted = true
	}
	switch {
	case readAttempted:
		// The source or refresh result already carries this pass's read state.
	case memo.valid && !needRead:
		setUnrecordedResult(acquisition.Input.Results, memo.read, memo.captures)
	default:
		// No old evidence means no command is needed. The final validator
		// still turns unavailable source, history or evidence into not-read.
		setUnrecordedResult(acquisition.Input.Results, true, nil)
	}
	validateUnrecordedResult(acquisition.Input.Results, r.unrecordedEvidenceRead)
	nextUnrecordedMemo := unrecordedMemo{valid: true, retry: true, checkedAt: memo.checkedAt}
	for _, result := range acquisition.Input.Results {
		if result.Name == "amq" {
			nextUnrecordedMemo.read = result.Result.UnrecordedRead
			nextUnrecordedMemo.retry = !result.Result.UnrecordedRead
			nextUnrecordedMemo.captures = append([]board.OwnerCapture(nil), result.Result.Unrecorded...)
		}
	}
	if readAttempted || !memo.valid || slowRead {
		nextUnrecordedMemo.checkedAt = now
	}
	acquisition.Input.Results = r.withWatcherHealth(acquisition.Input.Results)
	if ctx.Err() != nil {
		return board.Snapshot{}, ctx.Err()
	}
	if err = runner.amqValidate(ctx); err != nil {
		return board.Snapshot{}, err
	}
	if r.watch {
		state, err = store.PublishWatchPass(ctx, acquisition, state, r.loader.Now)
	} else {
		state, err = store.PublishPass(ctx, acquisition, state, r.loader.Now)
	}
	if state.Generation != 0 {
		r.held = state
		r.lifecycleHas, r.lifecycleGen = sourceEnv.HasInstructionLifecycle, state.Generation
		if err != nil {
			return state, err
		}
	}
	if ctx.Err() != nil {
		return board.Snapshot{}, ctx.Err()
	}
	if err != nil {
		return board.Snapshot{}, fmt.Errorf("amq-board sync: %w", err)
	}
	if r.watch && r.projection != nil {
		model := r.projection.load(ctx, cfg, r.loader.Logf, func() {})
		if model.Generation == state.Generation {
			if err := r.store.WriteStoredProjection(ctx, state, model, cfg); err != nil {
				r.loader.Logf("stored projection not written: %v", err)
			}
		}
	}
	if r.retro == nil {
		r.retro = newProductionRetroScheduler(store, r.dir, r.retroRunner)
	}
	if _, _, retroErr := r.retro.Sync(ctx, now, time.Local); retroErr != nil {
		r.loader.Logf("%s", board.PublicCommandDetail("Retro schedule did not run", retroErr))
	}
	if r.watch {
		r.syncPlan(ctx, state, cfg.Board)
	}
	if warning := r.retro.configWarning(); warning != r.retroWarning {
		if warning != "" {
			r.loader.Logf("%s", warning)
		}
		r.retroWarning = warning
	}
	nextUnrecordedMemo.generation = state.Generation
	r.unrecordedMemo = nextUnrecordedMemo
	r.unrecordedHas = unrecordedHas
	if r.metricsOut != "" {
		// Export only after a successful publication. A failed optional export
		// cannot undo the commit or suppress a watcher's floor notifications.
		// Watch passes may keep a bodyless state. Hydrate the publication
		// without asking the source readers to acquire anything.
		view, exportErr := store.ReadHeldView(ctx, state)
		omission := ""
		if exportErr == nil {
			omission, exportErr = exportMetrics(view, cfg.Board, store.Freshness(), r.loader.Now(), metricsOptions{out: r.metricsOut, since: defaultMetricsWindow, format: "prom"})
		}
		if exportErr != nil {
			if !r.watch {
				return state, fmt.Errorf("amq-board sync: published generation %d but metrics export failed: %w", state.Generation, exportErr)
			}
			r.loader.Logf("amq-board sync: metrics export failed: %v", exportErr)
		} else if omission != r.metricsOmission {
			if omission != "" {
				r.loader.Logf("amq-board sync: %s", omission)
			}
			r.metricsOmission = omission
		}
	}
	return state, nil
}

// historyReadOK reports whether this pass read the history that the
// unrecorded gate relies on; without it a zero is not known.
func historyReadOK(results []board.NamedResult) bool {
	for _, result := range results {
		if result.Name == "amq-history" {
			return result.Result.Status == board.StatusOK && !result.Result.ReadFailed
		}
	}
	return false
}

func unrecordedReadOK(results []board.NamedResult, evidenceRead bool) bool {
	amqOK, historyOK := false, false
	for _, result := range results {
		switch result.Name {
		case "amq":
			amqOK = result.Result.Status == board.StatusOK && !result.Result.ReadFailed
		case "amq-history":
			historyOK = result.Result.Status == board.StatusOK && !result.Result.ReadFailed
		}
	}
	return evidenceRead && amqOK && historyOK
}

func validateUnrecordedResult(results []board.NamedResult, evidenceRead bool) {
	if !unrecordedReadOK(results, evidenceRead) {
		setUnrecordedResult(results, false, nil)
	}
}

func setUnrecordedResult(results []board.NamedResult, read bool, captures []board.OwnerCapture) {
	for i := range results {
		if results[i].Name == "amq" {
			results[i].Result.UnrecordedRead = read
			results[i].Result.Unrecorded = append([]board.OwnerCapture(nil), captures...)
		}
	}
}

// watchLoop drives sync passes until the context ends, a failed pass in
// one-shot mode, or board.ErrProjectChanged in watch mode. Every other pass
// failure prints one line and the loop tries again after wait allows it.
// floor runs after every pass when set; its failures never end the loop.
func watchLoop(ctx context.Context, watch bool, pass func(context.Context) (board.Snapshot, error), floor func(context.Context, board.Snapshot, error), wait func(context.Context) bool, log io.Writer) int {
	var lastErr string
	for {
		state, err := pass(ctx)
		if ctx.Err() != nil {
			return 0
		}
		switch {
		case err == nil:
			lastErr = ""
			_, _ = fmt.Fprintf(log, "amq-board: published generation %d, %d tasks\n", state.Generation, state.CurrentTaskCount())
		case !watch || errors.Is(err, board.ErrProjectChanged):
			_, _ = fmt.Fprintln(log, err)
			return exitGeneral
		case err.Error() != lastErr:
			// One line when a failure starts or changes; the loop goes on.
			lastErr = err.Error()
			_, _ = fmt.Fprintf(log, "%v; the next pass tries again\n", err)
		}
		if !watch {
			return 0
		}
		if floor != nil {
			floor(ctx, state, err)
		}
		if !wait(ctx) {
			return 0
		}
	}
}

func runOwner(kind string, args []string) int {
	flags := flag.NewFlagSet("amq-board "+kind, flag.ContinueOnError)
	task := flags.String("task", "", "permanent task ID")
	message := flags.String("message", "", "key the board prints (<ref>#id); an exact private root#id also works")
	scope := flags.String("scope", "", "action for cancel/reopen")
	home := flags.String("home", "", "canonical native home or opaque container reference")
	list := flags.String("list", "", "exact native task list ID or opaque container reference")
	bindingKey := flags.String("binding-key", "", "public or exact stored Claude list binding key for revocation")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsage
	}
	if (kind == "cancel" || kind == "reopen") && *scope == "task" {
		fmt.Fprintln(os.Stderr, "amq-board: task-scope cancel/reopen was removed in this release. Stored task cancellations stay readable; --scope action remains. The CLI exits with code 2.")
		return exitUsage
	}
	if flags.NArg() != 0 {
		return exitUsage
	}
	switch kind {
	case "attach", "detach", "dismiss", "undismiss":
		if *message == "" {
			fmt.Fprintf(os.Stderr, "amq-board %s: --message KEY is required: the key the board prints (<ref>#id); an exact private root#id also works\n", kind)
			return exitUsage
		}
	}
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return exitGeneral
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var store board.Store
	if kind == "catalogue" {
		store, err = resolveStore(ctx, newEnv(dir, execRunner{}))
	} else {
		store, err = resolveOwnerStore(ctx, newEnv(dir, execRunner{}))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return exitcode.GetExitCode(err)
	}
	switch kind {
	case "catalogue":
		readCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		state, readErr := store.ReadView(readCtx)
		if readErr != nil {
			err = readErr
			break
		}
		catalogue := state.Catalogue()
		canonical := ""
		if *task != "" {
			canonical, err = state.ResolveTaskID(*task)
			if err != nil {
				break
			}
			var selected []board.TaskCatalogueEntry
			for _, entry := range catalogue {
				if entry.ID == canonical {
					selected = append(selected, entry)
				}
			}
			catalogue = selected
		}
		for _, entry := range catalogue {
			if err = state.CheckQuotes(entry.ModelAttachments); err != nil {
				break
			}
		}
		if err != nil {
			break
		}
		err = json.NewEncoder(os.Stdout).Encode(struct {
			Generation  uint64                     `json:"generation"`
			Tasks       []board.TaskCatalogueEntry `json:"tasks"`
			RequestedID string                     `json:"requested_id,omitempty"`
			CanonicalID string                     `json:"canonical_id,omitempty"`
			Redirects   map[string]string          `json:"redirects"`
		}{state.Generation, catalogue, *task, canonical, state.Redirects()})
	case "bind-claude-list", "unbind-claude-list":
		var key string
		if kind == "unbind-claude-list" && *bindingKey != "" {
			key = *bindingKey
			key, err = store.UnbindClaudeListKey(ctx, key)
		} else {
			key, err = store.BindClaudeList(ctx, *home, *list, kind == "unbind-claude-list")
		}
		if err == nil {
			fmt.Println(board.PublicClaudeBindingKey(key))
		}
	default:
		var id string
		id, err = store.Apply(ctx, board.OwnerAction{Kind: kind, TaskID: *task, MessageKey: *message, Scope: *scope, AnyKind: kind == "dismiss"})
		if err == nil && id != "" {
			fmt.Println(id)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitGeneral
	}
	return 0
}
