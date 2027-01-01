package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/route"
	"github.com/avivsinai/agent-message-queue/launchapi"
	"golang.org/x/term"
)

const teamNewCreationTimeout = 10 * time.Minute

type teamNewChoiceList []string

func (choices *teamNewChoiceList) String() string { return strings.Join(*choices, ",") }
func (choices *teamNewChoiceList) Set(value string) error {
	*choices = append(*choices, value)
	return nil
}

type teamNewInput struct {
	reader            *bufio.Reader
	file              *os.File
	trustConfirmation bool
	trustSession      string
}

func newTeamNewInput(reader io.Reader) *teamNewInput {
	file, _ := reader.(*os.File)
	return &teamNewInput{reader: bufio.NewReader(reader), file: file}
}

type teamNewHooks struct {
	confirm func(*teamNewInput, io.Writer) (bool, error)
	tty     func(*teamNewInput, io.Writer) bool
	init    func(context.Context) int
	refresh func(context.Context) int
	submit  func(context.Context, board.Store, board.Env, teamNewPreview, board.AnswerRequest) board.AnswerResult
	protect func() func()
	now     func() time.Time
}

func defaultTeamNewHooks() teamNewHooks {
	return teamNewHooks{confirm: confirmTeamNewTTY, tty: teamNewTerminal,
		init:    func(ctx context.Context) int { return runSyncWithContext(ctx, []string{"--init"}) },
		refresh: func(ctx context.Context) int { return runSyncWithContext(ctx, nil) }, submit: submitTeamNewAction,
		protect: protectTeamNewSignals, now: time.Now}
}

// teamNewResolve checks the amq sibling, then finds the queue root and reads
// the board through it.
func teamNewResolve(cwd string, resolve func(context.Context, string, string) (board.Store, board.Env, board.Snapshot, error)) (board.Store, board.Env, board.Snapshot, error) {
	amqExecutable, err := teamNewSiblingExecutable("amq")
	if err != nil {
		return board.Store{}, board.Env{}, board.Snapshot{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := validateTeamNewSiblingVersion(ctx, amqExecutable); err != nil {
		return board.Store{}, board.Env{}, board.Snapshot{}, err
	}
	return resolve(ctx, cwd, amqExecutable)
}

func runTeamNewWithHooks(options teamNewOptions, stdin io.Reader, stdout io.Writer,
	resolve func(context.Context, string, string) (board.Store, board.Env, board.Snapshot, error), hooks teamNewHooks) error {
	if options.dryRun && options.yes || options.plan && options.yes {
		return exitcode.UsageError("--yes cannot be combined with --dry-run or --plan")
	}
	if options.request && (options.dryRun || options.plan || options.yes || options.trust != "" || options.actionID != "" || options.withdraw != "" || len(options.choices) != 0) {
		return exitcode.UsageError("--request cannot be combined with --dry-run, --plan, --yes, --trust, --action-id or --choice")
	}
	if options.trust != "" && !options.yes {
		return exitcode.UsageError("--trust requires --yes")
	}
	if options.yes && options.trust == "" {
		return exitcode.UsageError("--yes requires --trust sha256:<TrustToken>")
	}
	if len(options.choices) > 1 || len(options.choices) == 1 && options.actionID == "" {
		return exitcode.UsageError("one --choice ITEM=OPTION requires --action-id")
	}
	choiceItem, choiceOption := "", ""
	if len(options.choices) == 1 {
		item, option, found := strings.Cut(options.choices[0], "=")
		if !found || item == "" || option == "" {
			return exitcode.UsageError("--choice must be ITEM=OPTION")
		}
		choiceItem, choiceOption = item, option
	}
	if options.mission == "-" && !options.yes {
		return exitcode.UsageError("--mission - requires --yes --trust because Enter owns stdin")
	}
	if options.actionID != "" {
		for _, name := range []string{"name", "repo", "lead", "coders", "coder", "harness", "coder-model", "consultant", "launcher"} {
			if options.explicit[name] {
				return exitcode.UsageError("--action-id uses the saved request; do not change %s", name)
			}
		}
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	if options.withdraw != "" {
		for name := range options.explicit {
			if name != "withdraw" {
				return exitcode.UsageError("--withdraw cannot be combined with other team new flags or a repository path")
			}
		}
		store, _, _, err := teamNewResolve(cwd, resolve)
		if err != nil {
			return err
		}
		return withdrawTeamNew(store, options.withdraw, hooks.now(), stdout)
	}
	cfg, warnings := loadConfig(cwd)
	// An ignored team.roots entry can leave the repository unlisted, so the
	// run shows why.
	for _, warning := range warnings {
		if strings.Contains(warning, "team.roots") {
			fmt.Fprintln(os.Stderr, "amq-board: config:", warning)
		}
	}
	if slices.Contains(cfg.RejectedKeys, "team") {
		return exitcode.ActionRequiredError("board team configuration is invalid; fix team.roots before team new")
	}
	if cfg.ReadFailed {
		return exitcode.ActionRequiredError("board configuration could not be read: %s", strings.Join(warnings, "; "))
	}
	var repository board.TeamRepository
	listed := true
	if options.actionID == "" {
		if repository, listed, err = teamNewRepository(cwd, options.repo, cfg.Board.TeamRoots); err != nil {
			return err
		}
	}
	input := newTeamNewInput(stdin)
	if options.mission == "-" {
		mission, err := io.ReadAll(io.LimitReader(input.reader, 1<<20))
		if err != nil {
			return err
		}
		options.mission = string(mission)
	}
	var request board.TeamCreateRequest
	if options.actionID == "" {
		defaultsPath, err := teamDefaultsPath()
		if err != nil {
			return err
		}
		defaults, haveDefaults, err := readTeamDefaults(defaultsPath)
		if err != nil {
			return err
		}
		options.leadModel = board.MergedNewTeamLeadModel(cfg.Board.TeamRoots, repository)
		options.unlisted = !listed
		// The hub folder gives the launcher only when no flag and no saved
		// default does, so its file is read only then.
		if !listed && options.launcher == "" && !haveDefaults {
			if repository.LauncherPreference, err = teamNewHubLaunchers(cwd); err != nil {
				return err
			}
		}
		if request, err = teamNewRequest(options, defaults, haveDefaults, repository); err != nil {
			return err
		}
		if !listed {
			repository = teamNewUnlistedCatalog(repository, request)
		}
	}
	store, env, state, err := teamNewResolve(cwd, resolve)
	if errors.Is(err, errBoardHostIDMissing) {
		err = teamNewHostIDMissing(env)
	}
	// An owner run refreshes the board before the preview reads it, or makes
	// a missing board after a question. A request from an agent session
	// refreshes a board that exists, so the saved plan holds the coordinator
	// route that the approval checks, and it never makes one. A preview
	// writes nothing.
	refresh := err == nil && (options.agentNotice == "" || options.request)
	missing := options.agentNotice == "" && (errors.Is(err, board.ErrBoardDirectoryMissing) || errors.Is(err, errBoardHostIDMissing))
	if options.actionID == "" && !options.dryRun && !options.plan && (refresh || missing) {
		if err = teamNewUpdateBoard(env, err, !options.yes, input, hooks, stdout); err == nil {
			store, env, state, err = teamNewResolve(cwd, resolve)
		}
	}
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var preview teamNewPreview
	if options.actionID == "" {
		actionID, err := newBoardActionID(env.Now())
		if err != nil {
			return err
		}
		preview, err = previewTeamCreate(ctx, store, env, state, cfg, request, repository, actionID, launchapi.PrepareDetailed)
		if err != nil {
			return err
		}
		preview.Unlisted = !listed
	} else {
		preview, err = previewSavedTeamCreate(ctx, store, env, options.actionID, options.mission, launchapi.PrepareDetailed)
		if err != nil {
			return err
		}
	}
	payload, err := json.Marshal(preview.Request)
	if err != nil {
		return err
	}
	q := board.AnswerRequest{Action: board.ActionTeamCreate, ActionID: preview.ActionID, Payload: string(payload), Item: choiceItem, Option: choiceOption}
	if options.actionID != "" {
		if _, _, err := store.LookupOwnerAction(q); errors.Is(err, board.ErrOwnerActionConflict) {
			return exitcode.ActionRequiredError("the saved action needs its original mission; rerun with the same --mission text")
		} else if err != nil {
			return exitcode.ActionRequiredError("saved team action could not be validated: %v", err)
		}
	}
	// Keep the private token for a request journal, but never expose it in
	// the agent-facing preview or plan output.
	requestPreview := preview
	if options.agentNotice != "" {
		preview.TrustToken, preview.PreviewContext, preview.agentNotice = "", "agent_session", options.agentNotice
		if options.plan {
			fmt.Fprintln(os.Stderr, options.agentNotice)
		}
	}
	requested := false
	var teamRequest *board.TeamRequest
	if options.request {
		record, created, err := requestTeamNew(store, requestPreview, hooks.now())
		if err != nil {
			return err
		}
		preview.ActionID, preview.PlanDigest = record.ActionID, record.TeamRequest.PlanDigest
		requested, teamRequest = created, record.TeamRequest
	}
	if options.plan {
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(preview)
	}
	if err := printTeamNewPreview(stdout, preview); err != nil {
		return err
	}
	if options.request {
		state := "saved"
		if !requested {
			state = "already open"
		}
		_, err = fmt.Fprintf(stdout, "Team request %s %s; expires %s. No team was created.\n", preview.ActionID, state, teamRequest.ExpiresAt.UTC().Format(time.RFC3339))
		return err
	}
	if options.dryRun {
		_, err = fmt.Fprintln(stdout, "Dry run: no team action was reserved and no project files were changed.")
		if err == nil && options.agentNotice != "" {
			_, err = fmt.Fprintln(stdout, "Agent session: launcher detection and trust state come from this session; the owner's own preview decides.")
		}
		return err
	}
	preview.confirmedTrust = preview.trustConfirmation && options.yes && options.trust == preview.TrustToken
	if options.yes {
		if options.trust == preview.PlanDigest {
			return exitcode.ActionRequiredError("PlanDigest is not the trust token; copy the Trust token value printed by team new")
		}
		if options.trust != preview.TrustToken {
			return exitcode.ActionRequiredError("plan or trust facts changed; copy the Trust token value from a fresh team new preview")
		}
	} else {
		input.trustConfirmation = preview.trustConfirmation
		input.trustSession = preview.Request.Name
		confirmed, err := hooks.confirm(input, stdout)
		if err != nil {
			return err
		}
		if !confirmed {
			_, err = fmt.Fprintln(stdout, "Declined: no team action was reserved and no project files were changed.")
			return err
		}
		preview.confirmedTrust = preview.trustConfirmation
	}
	deadline := hooks.now().Add(teamNewCreationTimeout)
	unprotect := func() {}
	defer func() { unprotect() }()
	protected := false
	protect := func(operation string) {
		if protected {
			return
		}
		protected = true
		unprotect = hooks.protect()
		_, _ = fmt.Fprintf(stdout, "Launch committed. Ctrl-C and SIGHUP are ignored until %s while %s finishes.\n", deadline.UTC().Format(time.RFC3339), operation)
	}
	preview.afterCommit = func() { protect("Mission delivery") }
	preview.afterUndo = func() { protect("undo") }
	submitCtx, submitCancel := context.WithDeadline(context.Background(), deadline)
	defer submitCancel()
	log.Printf("team-new action=%s plan_digest=%s", preview.ActionID, preview.PlanDigest)
	if code := hooks.refresh(submitCtx); code != 0 {
		return exitcode.ActionRequiredError("board sync failed; update the board before team new")
	}
	result := hooks.submit(submitCtx, store, env, preview, q)
	if result.LogStep != "" {
		log.Printf("team-new action=%s team=%s step=%s cause=%s", preview.ActionID, result.Session, result.LogStep, result.LogCause)
	}
	return printTeamNewResult(stdout, result)
}

// teamNewHostIDMissing names the way out on a computer with no board host
// identity. sync --init makes a board for a queue with no board folder, and
// it refuses a board folder from another computer or another AMQ home. The
// first board of a computer is the owner's step, so the error names the
// folder and the command for the owner.
func teamNewHostIDMissing(env board.Env) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	queue, err := readBoardContext(ctx, env)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(boardStoreStateDir(queue.BaseRoot)); errors.Is(err, os.ErrNotExist) {
		folder := filepath.Dir(queue.BaseRoot)
		if rc, err := (route.Walker{}).FindAmqrcForRoot(queue.BaseRoot); err == nil && rc.Dir != "" {
			folder = rc.Dir
		}
		if err := checkTeamNewOwnerText("the hub folder", folder); err != nil {
			return err
		}
		return fmt.Errorf("%w in %s, in a terminal that runs no agent; then run team new again", errBoardHostIDMissing, quoteTeamNewFolder(folder))
	} else if err != nil {
		return err
	}
	home, err := amqhome.Dir()
	if err != nil {
		return err
	}
	return exitcode.ActionRequiredError("board host identity is unavailable; this board was made on another computer or with another AMQ home: use it there, or restore %s", filepath.Join(home, "board-host-id"))
}

// teamNewUpdateBoard brings the board of an owner run up to date before the
// preview reads it. missing is the error of a missing board or host identity,
// else nil. No record shows that a queue never had a board, so a missing board
// is made only when ask is set, stdin and stdout are terminals, and the owner
// presses Enter on the question.
func teamNewUpdateBoard(env board.Env, missing error, ask bool, input *teamNewInput, hooks teamNewHooks, stdout io.Writer) error {
	if missing == nil {
		ctx, cancel := context.WithTimeout(context.Background(), teamNewCreationTimeout)
		defer cancel()
		if hooks.refresh(ctx) != 0 {
			return exitcode.ActionRequiredError("board sync failed; update the board before team new")
		}
		return nil
	}
	if !ask || !hooks.tty(input, stdout) {
		return missing
	}
	readCtx, cancelRead := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancelRead()
	queue, err := readBoardContext(readCtx, env)
	if err != nil {
		return err
	}
	baseRoot := board.Clean(queue.BaseRoot)
	if _, err := fmt.Fprintf(stdout, "No board in %s. If this queue had a board, stop and restore %s. Press Enter to make a new board. ", baseRoot, board.Clean(boardStoreStateDir(queue.BaseRoot))); err != nil {
		return err
	}
	if yes, err := readTeamNewEnter(input); err != nil && !errors.Is(err, io.EOF) {
		return err
	} else if !yes {
		return missing
	}
	// The time limit of the board creation starts after the answer, so the
	// owner can take any time to look for a backup first.
	ctx, cancel := context.WithTimeout(context.Background(), teamNewCreationTimeout)
	defer cancel()
	if hooks.init(ctx) != 0 {
		return exitcode.ActionRequiredError("board creation failed; fix the amq-board sync --init error above, then run team new again")
	}
	_, err = fmt.Fprintf(stdout, "Board: created for %s\n", baseRoot)
	return err
}

const teamNewOlderSetupRefusal = "This setup was started by an older board. Start it again with amq team new."

func previewSavedTeamCreate(ctx context.Context, store board.Store, env board.Env, actionID, mission string,
	prepare teamNewDetailedPrepareFunc) (teamNewPreview, error) {
	record, found, err := store.ReadOwnerAction(actionID)
	if err != nil || !found {
		return teamNewPreview{}, exitcode.ActionRequiredError("saved team action %s is unavailable", actionID)
	}
	if record.Terminal {
		return teamNewPreview{}, exitcode.ActionRequiredError("saved team action %s is already terminal", actionID)
	}
	if len(record.Payload) == 0 {
		return teamNewPreview{}, exitcode.ActionRequiredError("saved team action %s has no launch plan", actionID)
	}
	var decoded teamCreatePlan
	decoder := json.NewDecoder(bytes.NewReader(record.Payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&decoded); err != nil || decoder.Decode(new(any)) != io.EOF {
		return teamNewPreview{}, errors.New("invalid saved team launch plan")
	}
	// Boards before per-seat setups saved schema-1 plans, which only their web
	// page could continue; the terminal flow starts such a setup again.
	if decoded.Request.SchemaVersion == 1 {
		return teamNewPreview{}, exitcode.ActionRequiredError("%s", teamNewOlderSetupRefusal)
	}
	plan, err := decodeTeamCreatePlan(record.Payload, decoded.Request, store)
	if err != nil {
		return teamNewPreview{}, err
	}
	pinned, err := teamBaseEnvironmentWithResolver(ctx, store, env, func(ctx context.Context, env board.Env, selection boardSelection) (board.Store, board.Env, error) {
		return resolveBoardSelectionGuardedWithHost(ctx, env, selection, false, boardHostIDReadOnly)
	})
	if err != nil {
		return teamNewPreview{}, err
	}
	if err := pinned.Run.(execRunner).amqValidate(ctx); err != nil {
		return teamNewPreview{}, err
	}
	prepareRequest, err := teamPrepareRequest(plan, store, pinned)
	if err != nil {
		return teamNewPreview{}, err
	}
	preview, err := prepareTeamNewPreview(ctx, plan, plan.Repository, actionID, prepareRequest, prepare)
	preview.Request.Mission = mission
	return preview, err
}

func submitTeamNewAction(ctx context.Context, store board.Store, env board.Env, preview teamNewPreview, q board.AnswerRequest) board.AnswerResult {
	return submitTeamNewActionWithApply(ctx, store, env, preview, q, launchapi.Apply)
}

func submitTeamNewActionWithApply(ctx context.Context, store board.Store, env board.Env, preview teamNewPreview, q board.AnswerRequest,
	apply func(context.Context, launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error)) board.AnswerResult {
	if result, done := ownerAnswerPreflight(store, env, q); done {
		return result
	}
	_, _, lookupErr := store.LookupOwnerAction(q)
	if errors.Is(lookupErr, board.ErrOwnerActionConflict) {
		return board.AnswerResult{ActionID: q.ActionID, Reason: "action id already names another request"}
	}
	if lookupErr != nil {
		return board.AnswerResult{ActionID: q.ActionID, Reason: "the saved team action is unavailable"}
	}
	prepareDetailed := preview.prepareDetailed
	if prepareDetailed == nil {
		prepareDetailed = launchapi.PrepareDetailed
	}
	prepare := func(ctx context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, error) {
		result, _, err := prepareDetailed(ctx, request)
		return result, err
	}
	confirmedTrust := preview.confirmedTrust || q.Item != "" && q.Option != "" && slices.ContainsFunc(preview.Prepared.RequiredActions, func(action launchapi.RequiredActionV1) bool {
		if action.Kind != launchapi.RequiredActionTrustConfirmation || action.ActionID != q.Item {
			return false
		}
		// Every allowed choice passes: Deny must not be harder than Trust.
		return slices.Contains(action.AllowedDecisions, launchapi.DecisionChoiceV1(q.Option))
	})
	operations := teamCreateOperations{prepare: prepare, prepareDetailed: prepareDetailed, apply: apply, expectedTrust: &preview.Expected,
		repository: preview.repository, confirmedTrust: confirmedTrust, afterLaunchCommit: preview.afterCommit, afterUndo: preview.afterUndo}
	versionMatches := func(ctx context.Context) bool {
		return validateTeamNewSiblingVersion(ctx, env.Run.(execRunner).amqExe) == nil
	}
	var result board.AnswerResult
	err := store.WithAnswerSnapshot(ctx, func(state board.Snapshot) {
		result = submitTeamCreate(ctx, store, env, state, q, operations, versionMatches)
	})
	if err != nil {
		return board.AnswerResult{Reason: "the published board or action lock is unavailable"}
	}
	return result
}

func printTeamNewResult(writer io.Writer, result board.AnswerResult) error {
	for _, choice := range result.Choices {
		if _, err := fmt.Fprintf(writer, "Launch choice %s (%s): %s\n  options: %s\n", choice.ActionID, choice.Kind,
			choice.ReasonCode, strings.Join(choice.AllowedDecisions, ",")); err != nil {
			return err
		}
	}
	if len(result.Choices) != 0 {
		return exitcode.ActionRequiredError("team action %s needs a launch choice; rerun with --action-id and --choice", result.ActionID)
	}
	if result.Reason != "" {
		return exitcode.ActionRequiredError("team creation did not complete: %s", result.Reason)
	}
	if result.Indeterminate {
		return exitcode.ActionRequiredError("team action %s needs inspection before retry", result.ActionID)
	}
	if _, err := fmt.Fprintf(writer, "Team %s launched. Lead: %s Thread: %s\n", result.Session, result.Recipient, result.Thread); err != nil {
		return err
	}
	for _, notice := range result.DialogHooks {
		if _, err := fmt.Fprintln(writer, notice.Message); err != nil {
			return err
		}
	}
	return nil
}

// teamNewTerminal reports whether stdin and stdout are both terminals.
func teamNewTerminal(input *teamNewInput, stdout io.Writer) bool {
	output, ok := stdout.(interface{ Fd() uintptr })
	return input.file != nil && ok && term.IsTerminal(int(input.file.Fd())) && term.IsTerminal(int(output.Fd()))
}

func confirmTeamNewTTY(input *teamNewInput, stdout io.Writer) (bool, error) {
	if !teamNewTerminal(input, stdout) {
		return false, exitcode.UsageError("Enter requires a real TTY on stdin and stdout; use --yes --trust with the exact trust token")
	}
	if _, err := fmt.Fprint(stdout, teamNewConfirmationPrompt(input)); err != nil {
		return false, err
	}
	return readTeamNewEnter(input)
}

// readTeamNewEnter drops the input typed before the question, then reads one
// line. Only Enter answers yes.
func readTeamNewEnter(input *teamNewInput) (bool, error) {
	if input.reader.Buffered() != 0 {
		if _, err := input.reader.Discard(input.reader.Buffered()); err != nil {
			return false, err
		}
	}
	if input.file != nil && term.IsTerminal(int(input.file.Fd())) {
		if err := flushTeamNewTerminalInput(int(input.file.Fd())); err != nil {
			return false, err
		}
	}
	line, err := input.reader.ReadString('\n')
	if err != nil {
		return false, err
	}
	return strings.TrimRight(line, "\r\n") == "", nil
}

func teamNewConfirmationPrompt(input *teamNewInput) string {
	if input.trustConfirmation {
		return "Press Enter to grant trust for " + input.trustSession + " and create this team; any other input cancels: "
	}
	return "Press Enter to create this team; any other input cancels: "
}
