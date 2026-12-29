// Command amq-board shows a fleet of coding agents on one board: what waits
// on the owner, what is in flight, what is blocked, and what nobody holds,
// with each agent's liveness and unread mail. It reads AMQ through the amq
// CLI and beads through `bd --readonly --sandbox`; it never writes to any
// source and never runs the commands it prints.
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
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/route"
	"github.com/avivsinai/agent-message-queue/internal/zapfence"
	usagefacts "github.com/avivsinai/agent-message-queue/usage"
)

func init() {
	zapfence.Register()
}

var version = "dev"

const oneShotGitHubTimeout = 2 * time.Second

const (
	exitGeneral = 1
	exitUsage   = 2
)

var usage = `Usage: amq-board [--json | --pane-json | --html [--out FILE]]
       amq-board (--view NAME | --task ID) [--json]
       amq-board sync [--metrics-out FILE] [--init] [--watch] [--session NAME] [--as OBSERVER [--notify HANDLES]]
       amq-board passkey add|list|remove|status
       amq-board serve
       amq-board check [--json]
       amq-board recover [--yes] [--json]
       amq-board service install [--metrics-out FILE] [--session NAME] [--as OBSERVER [--notify HANDLES]] [--serve[=<bool>] [--port N] [--proxy-origin ORIGIN]] [--json]
       amq-board service status [--json]
       amq-board service restart [--json]
       amq-board service uninstall [--json]
       amq-board team new [PATH | --repo NAME|PATH] [--lead [harness:]model] [--coders N] [--harness HARNESS] [--coder-model MODEL] [--consultant harness:model] [--launcher LAUNCHER] [--name NAME] [--mission TEXT] [--dry-run|--plan] [--yes --trust TRUST_TOKEN] [--action-id ID --choice ITEM=OPTION]
       amq-board team defaults --lead [harness:]model --coders N:harness:model [--consultant harness:model] --launcher LAUNCHER
       amq-board team defaults --reset
       amq-board retro [--since DUR] [--compare] [--reviews] [--json]
       amq-board metrics [--since DUR] [--format prom|json] [--out FILE]
       amq-board tasks [--since DUR] [--limit N] [--out FILE] [--json] [--metrics-out FILE]
       amq-board models [--since DUR] [--tasks --sample N --auditor MODEL] [--gate tuner|audit] [--json]
       amq-board team roots add <path> --name NAME --harness PROVIDER [--harness PROVIDER ...] --launcher LAUNCHER --model ALIAS=MODEL [--model HARNESS:ALIAS=MODEL ...] [--default-coder ALIAS] [--base REF]
       (the first provider is the legacy primary; later providers use harness_models)
       amq-board retro --gate owner-audit --json
       amq-board retro --owner-audit-batch --json
       amq-board statusline
       amq-board attach|detach --task ID --message KEY
       amq-board dismiss --message KEY
       amq-board cancel|reopen --scope action --message KEY
       amq-board bind-claude-list|unbind-claude-list --home HOME --list LIST
       amq-board unbind-claude-list --binding-key KEY
       amq-board catalogue [--task ID]
       amq-board query <` + boardQueryUsageList() + `> --root DIR [options]

Board views: ` + viewList + `.
Views read the published project snapshot. Only sync reads sources.
The board check command prints one line per floor problem from the published
snapshot and exits 6 when there is one; it refuses a snapshot older than the
liveness window.
retro prints, per seat, the measured history of requests since DUR (default 14d):
time to first reply, time to done, follow-up notices and rework rounds.
--reviews adds typed review-verdict totals without scanning message prose.
First initialization is explicit; an existing or interrupted store needs
recovery and is never replaced. Native Beads and admitted AMQ outcomes
have permanent task IDs. The configured trackers carry task facts.
Owner commands make scoped local corrections; they never write sources.
statusline reads Claude Code's documented status-line JSON from stdin and
silently records plan-limit readings; the owner wires it in their own script.
`

func main() {
	os.Exit(runWithIO(os.Args[1:], os.Stdin, os.Stdout))
}

func run(args []string) int {
	return runWithIO(args, nil, io.Discard)
}

func runWithIO(args []string, stdin io.Reader, stdout io.Writer) int {
	if len(args) > 0 {
		if code, ok := dispatchBoardCommand(args[0], args[1:], stdin, stdout); ok {
			return code
		}
	}
	flags := flag.NewFlagSet("amq-board", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	flags.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	var view, task string
	flags.Func("view", "read one published board view", func(name string) error {
		if !slices.Contains(viewNames, name) {
			return fmt.Errorf("unknown view %q (choose %s)", name, viewList)
		}
		view = name
		return nil
	})
	flags.Func("task", "read one task by exact ID or alias", func(id string) error {
		if id == "" {
			return errors.New("a task ID or alias is required")
		}
		task = id
		return nil
	})
	asPaneJSON := flags.Bool("pane-json", false, "print the bounded native-pane projection as JSON")
	asJSON := flags.Bool("json", false, "print the board model as JSON")
	showVersion := flags.Bool("version", false, "print the version")
	asHTML := flags.Bool("html", false, "print the board as one static HTML page")
	out := flags.String("out", "", "with --html, write the page to this file")
	flags.BoolFunc("refresh", "retired; use amq-board sync to acquire sources", func(string) error {
		return errors.New("--refresh was removed in this release; use amq-board sync to acquire sources")
	})
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsage
	}
	if flags.NArg() != 0 {
		fmt.Fprintf(os.Stderr, "amq-board: unexpected arguments: %s\n", strings.Join(flags.Args(), " "))
		return exitUsage
	}
	if (view != "" && task != "") || ((view != "" || task != "") && (*asHTML || *asPaneJSON)) {
		fmt.Fprintln(os.Stderr, "amq-board: --view and --task each select one text or JSON result and cannot be combined with each other, --html or --pane-json")
		return exitUsage
	}
	if (*asJSON && *asHTML) || (*asPaneJSON && (*asJSON || *asHTML)) {
		fmt.Fprintln(os.Stderr, "amq-board: --json, --pane-json and --html are exclusive")
		return exitUsage
	}
	if *out != "" && !*asHTML {
		fmt.Fprintln(os.Stderr, "amq-board: --out needs --html")
		return exitUsage
	}
	if *showVersion {
		fmt.Println(version)
		return 0
	}

	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitGeneral
	}
	cfg, warnings := loadConfig(dir)
	for _, w := range warnings {
		fmt.Fprintln(os.Stderr, "amq-board: config:", w)
	}
	printDeprecations(cfg)
	store, err := resolveStore(context.Background(), newEnv(dir, execRunner{}))
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitcode.GetExitCode(err)
	}
	if cfg.Board.WIPLimit, err = projectWIPLimit(store.BaseRoot); err != nil {
		fmt.Fprintln(os.Stderr, "amq-board: config:", err)
	}
	readCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	state, err := store.ReadView(readCtx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitGeneral
	}
	project := state.ProjectSummary
	if *asJSON && view == "" && task == "" {
		project = state.ProjectFresh
	}
	publisher := state.Input.Version
	model := project(cfg.Board, time.Now(), version, store.Freshness())
	if err := gateApprovals(readCtx, &model, model.GeneratedAt); err != nil && !*asJSON && !*asPaneJSON {
		// Every face carries the failure in tool_approvals_unavailable. Error
		// details can hold private paths and must not enter public output.
		fmt.Fprintln(os.Stderr, "amq-board: tool approval state is unavailable")
	}
	if err := state.EvidenceError(); err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitGeneral
	}
	if NeedsRequest(model, model.GeneratedAt) {
		if err := requestRefresh(&store, model.Generation, model.GeneratedAt); err != nil {
			fmt.Fprintln(os.Stderr, "amq-board: requesting a source pass:", err)
		}
	}
	switch {
	case view != "" || task != "":
		if view == "cost" {
			model = withSavedHistory(model)
		}
		if err := writeSelection(readCtx, os.Stdout, state, model, view, task, *asJSON); err != nil {
			fmt.Fprintln(os.Stderr, "amq-board:", err)
			return exitcode.GetExitCode(err)
		}
	case *asPaneJSON:
		var data []byte
		data, err = board.PaneJSON(model)
		if err == nil {
			_, err = os.Stdout.Write(data)
		}
	case *asJSON:
		if err := state.FillModel(readCtx, &model, true); err != nil {
			fmt.Fprintln(os.Stderr, "amq-board:", err)
			return exitGeneral
		}
		model = withSavedHistory(model)
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		err = enc.Encode(model)
	case *asHTML:
		if err = state.FillModel(readCtx, &model, false); err == nil {
			err = writePage(model, *out)
		}
	default:
		// The snapshot writer may precede this reader's build. This is
		// text-only, so the JSON selection and other views do not add it.
		state.AttachRemovableWorktrees(readCtx, &model)
		notice := OlderPublisherNoticeWithCapability(publisher, version, state.Input.SelfRefresh)
		err = board.WriteTextWithNotice(os.Stdout, model, notice)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board:", err)
		return exitGeneral
	}
	return 0
}

// newEnv is what the sources of one refresh may use.
func newEnv(dir string, run board.Runner) board.Env {
	return board.Env{
		Dir:      dir,
		Now:      time.Now,
		Run:      run,
		LookPath: exec.LookPath,
		IsDir: func(p string) bool {
			info, err := os.Stat(p)
			return err == nil && info.IsDir()
		},
	}
}

// printDeprecations emits each retired-section notice once per process.
// Live serve streams log theirs through Live.logDeprecations instead.
func printDeprecations(cfg board.FileConfig) {
	for _, d := range cfg.Deprecations {
		fmt.Fprintln(os.Stderr, "amq-board: config: deprecated:", d)
	}
}

// loadConfig reads ~/.amq/board.json and the project's .amq/board.json.
func loadConfig(dir string) (board.FileConfig, []string) {
	home, _ := os.UserHomeDir()
	return loadConfigFiles(dir, home)
}

// loadProjectConfig is loadConfig with the dispatch.wip_limit of the project
// that owns the queue at baseRoot. A refused limit is a warning, so a live
// loader keeps the last good one.
func loadProjectConfig(dir, baseRoot string) (board.FileConfig, []string) {
	cfg, warnings := loadConfig(dir)
	limit, err := projectWIPLimit(baseRoot)
	if err != nil {
		warnings = append(warnings, err.Error())
	}
	cfg.Board.WIPLimit = limit
	return cfg, warnings
}

func projectWIPLimit(baseRoot string) (int, error) {
	if baseRoot == "" {
		return 0, nil
	}
	rc, err := (route.Walker{}).FindAmqrcForRoot(baseRoot)
	if errors.Is(err, route.ErrAmqrcNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return rc.DispatchWIPLimit()
}

// loadConfigFiles reads the board configuration under home and dir, with
// the user file's "usage" key. A refused usage key is a warning and turns
// usage off, so a mistyped "enabled": false never reads the homes it meant
// to keep closed.
func loadConfigFiles(dir, home string) (board.FileConfig, []string) {
	userPath := ""
	if home != "" {
		userPath = filepath.Join(amqhome.Under(home), board.ConfigFile)
	}
	cfg, warnings := board.LoadConfig(userPath, filepath.Join(dir, ".amq", board.ConfigFile))
	if home == "" {
		return cfg, append(warnings, "no home directory: usage not read")
	}
	st, err := boardusage.LoadSettings(userPath, home)
	if err == nil {
		var deprecations []string
		deprecations, err = board.RetireLegacyAccountHomeAliases(userPath, &st)
		cfg.Deprecations = append(cfg.Deprecations, deprecations...)
	}
	warnings = append(warnings, st.Warnings...)
	if err != nil {
		warnings = append(warnings, "usage not read: "+err.Error())
		st.Enabled = false
	}
	cfg.Usage = st
	return cfg, warnings
}

// sourceOptions are what differ between a one-shot sync and sync --watch.
type sourceOptions struct {
	githubTimeout time.Duration // zero keeps the source parent deadline
	ghAccount     string        // the viewer a token read once belongs to; empty: the configured login
	// provider wraps each enabled external provider; nil reads it on every
	// refresh.
	provider func(source.External) board.Source
	// limits returns the Codex plan limit facts; nil reads none.
	limits      limitsFunc
	claudeLists map[string]board.ClaudeListBinding
	// transcripts is the watch's usage source; nil reads the transcripts in
	// this process.
	transcripts *transcriptWatch
}

// acquireBoard reads every source cfg enables, under its own deadline, and
// builds the board model with the usage of each harness account.
func acquireBoard(ctx context.Context, env board.Env, cfg board.FileConfig, opt sourceOptions) board.Acquisition {
	gh := source.GitHub{
		Repos:                    cfg.GitHubRepos,
		ReposRefused:             cfg.ReadFailed || slices.Contains(cfg.RejectedKeys, "forges"),
		Humans:                   cfg.GitHubLogins,
		Identities:               cfg.GitHubIdentities,
		ReadyToMergeWaitsOnHuman: cfg.ReadyToMergeWaitsH,
		ShippedWindow:            cfg.Board.ShippedWindow,
		TTL:                      cfg.GitHubTTL,
		Timeout:                  opt.githubTimeout,
		Account:                  opt.ghAccount,
	}
	sources := []board.Source{source.AMQ{
		MaxAge: cfg.Board.ObligationMaxAge,
		SessionEnv: func(ctx context.Context, env board.Env, session string) (board.Env, error) {
			_, pinned, err := resolveBoardSession(ctx, env, session)
			return pinned, err
		},
	}}
	if cfg.SourceBeads {
		beads := source.Beads{Humans: cfg.BeadsAssignees}
		// A bead's external_ref gh-<n> names a PR only when exactly one
		// GitHub repository is in scope.
		if repos := gh.RepoSet(ctx, env); len(repos) == 1 {
			beads.GitHubRepo = repos[0]
		}
		sources = append(sources, beads)
	} else {
		sources = append(sources, board.Disabled{SourceName: "beads"})
	}
	sources = append(sources, source.CodexGoals{}, source.ClaudeTasks{Bindings: opt.claudeLists})
	if cfg.SourceGitHub {
		if home, err := amqhome.EnsureDir(); err == nil {
			gh.Cache = source.DirCache{Dir: filepath.Join(home, "board", "cache")}
		} else {
			fmt.Fprintln(os.Stderr, "amq-board: GitHub cache off:", err)
		}
		sources = append(sources, gh)
	} else {
		sources = append(sources, board.Disabled{SourceName: "github"})
	}
	for _, p := range cfg.Providers {
		ext := source.External{Provider: p}
		switch {
		case !p.Enabled:
			sources = append(sources, board.Disabled{SourceName: ext.Name()})
		case opt.provider != nil:
			sources = append(sources, opt.provider(ext))
		default:
			sources = append(sources, ext)
		}
	}
	// Plan limits are read beside the sources, so a due app-server run
	// overlaps them instead of adding to the board's time.
	var limits <-chan usagefacts.Result
	if cfg.Usage.Enabled && opt.limits != nil {
		ch := make(chan usagefacts.Result, 1)
		go func() { ch <- opt.limits(ctx, cfg.Usage.Config) }()
		limits = ch
	}
	input := board.Acquire(ctx, env, sources, cfg.Board, version)
	m := board.Build(input)
	var state string
	if !cfg.Usage.Enabled {
		state = board.UsageOff
	} else {
		m = withUsage(ctx, m, env, cfg.Usage, limits, opt.transcripts)
	}
	return board.Acquisition{Input: input, Usage: m.Usage,
		ModelObservations: m.Usage.ModelObservations(), UsageState: state}
}

// writePage writes the static page to stdout, or to out through a temporary
// file renamed into place, so a browser never reads a half-written page.
func writePage(m board.Model, out string) error {
	regenerate := []string{"amq-board", "--html"}
	if out == "" {
		return board.WriteHTML(os.Stdout, m, board.Quote(regenerate))
	}
	abs, err := filepath.Abs(out)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(abs), "."+filepath.Base(abs)+".*")
	if err != nil {
		return err
	}
	// After the rename the temporary name is gone and Remove fails harmlessly.
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := board.WriteHTML(tmp, m, board.Quote(append(regenerate, "--out", abs))); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), abs)
}

// withUsage adds what each harness account spent in this project and the
// limits it reports, as the "usage" key of ~/.amq/board.json configures:
// off, extra homes, and the run's budget. A session counts for the project
// when its recorded working directory is in one of the project's Git
// worktrees (the directory itself outside Git); the worktree list is read
// under ctx within worktreeTimeout. Spend goes to the worker an AMQ conversation record ties
// the harness session to; the rest shows under the account's other
// sessions. A non-nil limits delivers the harness plan facts, which
// replace the applicable limits for the homes they cover. A non-nil watch
// supplies the figures of its last short-lived read instead of reading here.
func withUsage(ctx context.Context, m board.Model, env board.Env, st boardusage.Settings, limits <-chan usagefacts.Result, watch *transcriptWatch) board.Model {
	if !st.Enabled {
		return m
	}
	cfg := st.Config
	cfg.SessionFiles = board.UsageSessionFiles(m.Conversations)
	read := transcriptRequest{Roots: projectRoots(ctx, env), Conversations: m.Conversations, Config: cfg, LabelKey: env.LabelKey}
	read.Now = env.Now()
	var report boardusage.Report
	if watch == nil {
		report = read.report()
	}
	if limits != nil {
		facts := <-limits
		// The facts can be newer than the start of the read.
		read.Limits, read.Now = &facts, env.Now()
	}
	if watch != nil {
		m.Usage = watch.usage(read)
	} else {
		m.Usage = read.view(report)
	}
	return m
}

// projectRoots are the working directories whose sessions belong to the
// project: its Git worktrees, or the directory itself outside Git.
func projectRoots(ctx context.Context, env board.Env) []string {
	wctx, cancel := context.WithTimeout(ctx, worktreeTimeout)
	defer cancel()
	out, err := env.Run.Run(wctx, env.Dir, []string{"git", "worktree", "list", "--porcelain"})
	if err == nil {
		if roots := boardusage.Worktrees(out); len(roots) > 0 {
			return roots
		}
	}
	return []string{env.Dir}
}

// worktreeTimeout bounds the one command usage runs, well inside a source's
// deadline.
const worktreeTimeout = 10 * time.Second

// maxToolOutput bounds the stdout of any one source command. Forge responses
// are not truncated on the server, so the bound is generous; providers get
// their own, smaller bound through RunLimited.
const maxToolOutput = 64 << 20

// stderrTail is how much of a command's stderr is kept: the cause is on the
// last line.
const stderrTail = 4 << 10

// execRunner runs argv directly (no shell) with nil stdin by default and
// returns stdout. WithInput shares the pinned environment for a real send.
// A failed command's error carries its stderr. A non-empty ghToken is passed
// as GH_TOKEN to gh commands only, never to another tool or a provider. Git
// runs in the C locale, so its error text is English whatever the user's
// language.
type execRunner struct {
	amqExe  string // absolute amq selected on the login service PATH during preflight
	ghToken string
	amqEnv  []string
	// initialActor stays at the first resolved identity when answer dispatch
	// pins the same runner to user.
	initialActor  string
	actorCaptured bool
	amqValidate   func(context.Context) error
	stdin         io.Reader
	unsetEnv      []string
}

// WithInput retains the pinned command identity and bounds while supplying
// a fresh reader to one actual send. Ordinary reads leave stdin nil (EOF).
func (r execRunner) WithInput(in io.Reader) board.Runner {
	r.stdin = in
	return r
}

func (r execRunner) Run(ctx context.Context, dir string, argv []string) ([]byte, error) {
	return r.RunLimited(ctx, dir, argv, maxToolOutput)
}

func (r execRunner) runWithoutEnv(ctx context.Context, dir string, argv []string, keys ...string) ([]byte, error) {
	r.unsetEnv = keys
	return r.Run(ctx, dir, argv)
}

// pipeCloseDelay bounds how long a failed or cancelled command may keep
// its output pipes open through a descendant that outlived the kill.
const pipeCloseDelay = 200 * time.Millisecond

// successOutputGrace is far above scheduler delays, while still bounding a
// board call whose command leaves a descendant holding its output open.
const successOutputGrace = 5 * time.Second

// RunLimited holds at most maxOut bytes of stdout; past maxOut it kills the
// command instead of buffering more. On cancellation or overflow the whole
// process group is killed and the pipes close within pipeCloseDelay, so a
// descendant that holds stdout cannot carry the call past its deadline.
func (r execRunner) RunLimited(ctx context.Context, dir string, argv []string, maxOut int) ([]byte, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	program := argv[0]
	if program == "amq" && r.amqExe != "" {
		program = r.amqExe
	} else if program == "amq-remote" && r.amqExe != "" {
		sibling := filepath.Join(filepath.Dir(r.amqExe), "amq-remote"+filepath.Ext(r.amqExe))
		if info, err := os.Stat(sibling); err == nil && info.Mode().IsRegular() {
			program = sibling
		}
	}
	cmd := exec.CommandContext(ctx, program, argv[1:]...)
	cmd.Dir = dir
	cmd.Stdin = r.stdin
	if argv[0] == "amq" && r.amqEnv != nil {
		cmd.Env = append([]string(nil), r.amqEnv...)
	}
	if r.ghToken != "" && argv[0] == "gh" {
		cmd.Env = append(os.Environ(), "GH_TOKEN="+r.ghToken)
	}
	if argv[0] == "git" {
		cmd.Env = append(os.Environ(), "LC_ALL=C")
	}
	if len(r.unsetEnv) > 0 {
		if cmd.Env == nil {
			cmd.Env = os.Environ()
		}
		cmd.Env = slices.DeleteFunc(cmd.Env, func(entry string) bool {
			key, _, _ := strings.Cut(entry, "=")
			return slices.Contains(r.unsetEnv, key)
		})
	}
	stdout := &limitBuffer{max: maxOut, overflow: cancel}
	var stderr tailBuffer
	stdoutReader, stdoutWriter, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer func() { _ = stdoutReader.Close() }()
	defer func() { _ = stdoutWriter.Close() }()
	stderrReader, stderrWriter, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer func() { _ = stderrReader.Close() }()
	defer func() { _ = stderrWriter.Close() }()
	commandIn, err := prepareCommandStdin(cmd, r.stdin)
	if err != nil {
		return nil, err
	}
	defer commandIn.close()
	cmd.Stdout, cmd.Stderr = stdoutWriter, stderrWriter
	killProcessGroupOnCancel(cmd)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	// Only the children retain the write sides. A successful exit reads until
	// EOF, however long the scheduler delays the copies or a descendant holds
	// output open. Cancellation and failed exits retain the bounded close.
	_ = stdoutWriter.Close()
	_ = stderrWriter.Close()
	commandIn.start()
	closeInput := commandIn.close
	closeReaders := func() {
		closeInput()
		_ = stdoutReader.Close()
		_ = stderrReader.Close()
	}
	stopPipeClose := context.AfterFunc(ctx, func() {
		time.AfterFunc(pipeCloseDelay, closeReaders)
	})
	defer stopPipeClose()
	copyResults := make(chan error, 2)
	var copyGroup sync.WaitGroup
	copyGroup.Add(2)
	go func() {
		defer copyGroup.Done()
		_, err := io.Copy(stdout, stdoutReader)
		if err != nil {
			err = fmt.Errorf("stdout: %w", err)
		}
		copyResults <- err
	}()
	go func() {
		defer copyGroup.Done()
		_, err := io.Copy(&stderr, stderrReader)
		if err != nil {
			err = fmt.Errorf("stderr: %w", err)
		}
		copyResults <- err
	}()
	copied := make(chan struct{})
	go func() {
		copyGroup.Wait()
		close(copied)
	}()
	err = cmd.Wait()
	if err != nil {
		time.AfterFunc(pipeCloseDelay, closeReaders)
		<-copied
	} else {
		grace := time.NewTimer(successOutputGrace)
		select {
		case <-copied:
			_ = grace.Stop()
		case <-grace.C:
			select {
			case <-copied:
			default:
				closeReaders()
				<-copied
				log.Printf("amq-board: %s command output held open by a descendant after exit; closed after %s", argv[0], successOutputGrace)
			}
		}
	}
	inputErr := commandIn.finish()
	preserveError := false
	outputErr := errors.Join(<-copyResults, <-copyResults)
	if err == nil && outputErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			err = ctxErr
		} else {
			err = fmt.Errorf("%s: incomplete output: %w", argv[0], outputErr)
			preserveError = true
		}
	}
	if err == nil {
		if inputErr != nil {
			err = fmt.Errorf("%s: stdin: %w", argv[0], inputErr)
			preserveError = true
		}
	}
	if stdout.over {
		err := &board.OutputLimitError{Program: argv[0], Max: maxOut}
		logPrivateCommandError(argv, err)
		return nil, err
	}
	// A valid launch-close action-required report is the launch state, not an
	// acquisition error. Its caller preserves the report and handles the exit.
	if parsedLaunchCloseActionRequired(argv, stdout.buf, cmd.ProcessState, err) {
		return stdout.buf, exitcode.WithExitCode(exitcode.ExitActionRequired, err)
	}
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			err := fmt.Errorf("%s: %w", argv[0], ctxErr)
			logPrivateCommandError(argv, err)
			return nil, err
		}
		if preserveError {
			logPrivateCommandError(argv, err)
			return stdout.buf, err
		}
		// Structured JSON errors such as bd's no_beads_directory belong to
		// stdout and may be the only stdout even when the command fails.
		// Timeouts and bounded-output failures have already been excluded.
		if len(stderr.buf) == 0 {
			return stdout.buf, err
		}
		// Tools print warnings before the error; the last line is the cause.
		lines := strings.Split(strings.TrimSpace(string(stderr.buf)), "\n")
		if msg := strings.TrimSpace(lines[len(lines)-1]); msg != "" {
			message := fmt.Errorf("%s: %s", argv[0], strings.TrimPrefix(msg, argv[0]+": "))
			logPrivateCommandError(argv, message)
			if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() > 0 {
				return stdout.buf, exitcode.WithExitCode(cmd.ProcessState.ExitCode(), message)
			}
			return stdout.buf, message
		}
		logPrivateCommandError(argv, err)
		return stdout.buf, fmt.Errorf("%s: %w", argv[0], err)
	}
	return stdout.buf, nil
}

func parsedLaunchCloseActionRequired(argv []string, stdout []byte, state *os.ProcessState, err error) bool {
	if len(argv) < 5 || argv[0] != "amq" || argv[1] != "launch" || argv[2] != "close" || argv[len(argv)-1] != "--json" || err == nil || state == nil || state.ExitCode() != exitcode.ExitActionRequired {
		return false
	}
	var report ownerLaunchCloseReport
	return json.Unmarshal(stdout, &report) == nil && report.Schema == "amq/launch-close/v1" && report.Outcome == "action_required" && report.ExitCode == exitcode.ExitActionRequired
}

var noGitRepositoryNotice sync.Once

// logPrivateCommandError writes to the sync or serve process's private log.
// Public source details use board.PublicCommandDetail instead.
func logPrivateCommandError(argv []string, err error) {
	if argv[0] == "git" && source.OutsideGit(err) {
		noGitRepositoryNotice.Do(func() {
			log.Print("amq-board: no git repository here; branch and PR facts are off")
		})
		return
	}
	log.Printf("amq-board: %s failed: %q", argv[0], err.Error())
}

// RunStream streams stdout of one command up to maxOut bytes into consume
// without buffering the full output in memory. On overflow or cancellation the
// whole process group is killed, matching RunLimited. Stdout is read until
// EOF; WaitDelay bounds only a stderr pipe that a descendant holds open.
func (r execRunner) RunStream(ctx context.Context, dir string, argv []string, maxOut int, consume func(io.Reader) error) error {
	parentCtx := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	program := argv[0]
	if program == "amq" && r.amqExe != "" {
		program = r.amqExe
	} else if program == "amq-remote" && r.amqExe != "" {
		sibling := filepath.Join(filepath.Dir(r.amqExe), "amq-remote"+filepath.Ext(r.amqExe))
		if info, err := os.Stat(sibling); err == nil && info.Mode().IsRegular() {
			program = sibling
		}
	}
	cmd := exec.CommandContext(ctx, program, argv[1:]...)
	cmd.Dir = dir
	cmd.Stdin = r.stdin
	if argv[0] == "amq" && r.amqEnv != nil {
		cmd.Env = append([]string(nil), r.amqEnv...)
	}
	if r.ghToken != "" && argv[0] == "gh" {
		cmd.Env = append(os.Environ(), "GH_TOKEN="+r.ghToken)
	}
	if argv[0] == "git" {
		cmd.Env = append(os.Environ(), "LC_ALL=C")
	}
	commandIn, err := prepareCommandStdin(cmd, r.stdin)
	if err != nil {
		return err
	}
	defer commandIn.close()
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr tailBuffer
	cmd.Stderr = &stderr
	killProcessGroupOnCancel(cmd)
	cmd.WaitDelay = pipeCloseDelay
	if err := cmd.Start(); err != nil {
		return err
	}
	commandIn.start()
	stopInputClose := context.AfterFunc(ctx, func() {
		time.AfterFunc(pipeCloseDelay, commandIn.close)
	})
	defer stopInputClose()
	lr := &limitReader{r: pipe, max: maxOut, overflow: cancel}
	consumeErr := consume(lr)
	cancelledByConsume := false
	if consumeErr != nil {
		cancelledByConsume = true
		cancel()
	} else {
		_, _ = io.Copy(io.Discard, lr)
	}
	waitErr := cmd.Wait()
	inputErr := commandIn.finish()
	preserveWaitErr := false
	if errors.Is(waitErr, exec.ErrWaitDelay) {
		waitErr = fmt.Errorf("%s: incomplete output: %w", argv[0], waitErr)
		preserveWaitErr = true
	}
	if waitErr == nil {
		if inputErr != nil {
			waitErr = fmt.Errorf("%s: stdin: %w", argv[0], inputErr)
			preserveWaitErr = true
		}
	}
	if lr.over {
		return fmt.Errorf("%s: output over %d bytes", argv[0], maxOut)
	}
	if waitErr != nil {
		if ctxErr := parentCtx.Err(); ctxErr != nil {
			return fmt.Errorf("%s: %w", argv[0], ctxErr)
		}
		if preserveWaitErr {
			return waitErr
		}
		if !cancelledByConsume || (cmd.ProcessState != nil && cmd.ProcessState.ExitCode() > 0) {
			if len(stderr.buf) == 0 {
				return waitErr
			}
			lines := strings.Split(strings.TrimSpace(string(stderr.buf)), "\n")
			if msg := strings.TrimSpace(lines[len(lines)-1]); msg != "" {
				message := fmt.Errorf("%s: %s", argv[0], strings.TrimPrefix(msg, argv[0]+": "))
				if argv[0] == "amq" && cmd.ProcessState != nil && cmd.ProcessState.ExitCode() > 0 {
					return exitcode.WithExitCode(cmd.ProcessState.ExitCode(), message)
				}
				return message
			}
			return fmt.Errorf("%s: %w", argv[0], waitErr)
		}
		return consumeErr
	}
	return consumeErr
}

var errStreamOverflow = errors.New("stream output overflow")

type limitReader struct {
	r        io.Reader
	max      int
	read     int
	over     bool
	overflow func()
}

func (l *limitReader) Read(p []byte) (int, error) {
	if l.over {
		return 0, errStreamOverflow
	}
	n, err := l.r.Read(p)
	if n > 0 {
		l.read += n
		if l.read > l.max {
			l.over = true
			l.overflow()
			return 0, errStreamOverflow
		}
	}
	return n, err
}

// limitBuffer keeps up to max bytes. The first write past max marks it over
// and calls overflow; later writes are discarded so the writer never blocks.
type limitBuffer struct {
	buf      []byte
	max      int
	over     bool
	overflow func()
}

func (l *limitBuffer) Write(p []byte) (int, error) {
	if !l.over && len(l.buf)+len(p) > l.max {
		l.over = true
		l.buf = nil
		l.overflow()
	}
	if !l.over {
		l.buf = append(l.buf, p...)
	}
	return len(p), nil
}

// tailBuffer keeps the last stderrTail bytes written to it and never fails a
// write, so a noisy command neither grows memory nor blocks.
type tailBuffer struct {
	buf []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if len(p) > stderrTail {
		p = p[len(p)-stderrTail:]
	}
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - stderrTail; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
	}
	return n, nil
}
