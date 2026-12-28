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
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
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
	confirm      func(*teamNewInput, io.Writer) (bool, error)
	questions    func(*teamNewInput, io.Writer, []board.TeamRepository, board.TeamRepository) (teamDefaults, error)
	refresh      func(context.Context) int
	submit       func(context.Context, board.Store, board.Env, teamNewPreview, board.AnswerRequest) board.AnswerResult
	protect      func() func()
	now          func() time.Time
	saveDefaults func(string, teamDefaults) error
}

func defaultTeamNewHooks() teamNewHooks {
	return teamNewHooks{confirm: confirmTeamNewTTY, questions: askTeamNewDefaults,
		refresh: func(ctx context.Context) int { return runSyncWithContext(ctx, nil) }, submit: submitTeamNewAction,
		protect: protectTeamNewSignals, now: time.Now, saveDefaults: writeTeamDefaults}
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
		for _, name := range []string{"name", "repo", "lead", "coders", "harness", "coder-model", "consultant", "launcher"} {
			if options.explicit[name] {
				return exitcode.UsageError("--action-id uses the saved request; do not change %s", name)
			}
		}
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	if options.agentNotice != "" {
		// The notice names this folder for the owner.
		if err := checkTeamNewOwnerText("the current folder", cwd); err != nil {
			return err
		}
	}
	cfg, warnings := loadConfig(cwd)
	if slices.Contains(cfg.RejectedKeys, "team") {
		return exitcode.ActionRequiredError("board team configuration is invalid; fix team.roots before team new")
	}
	if cfg.ReadFailed {
		return exitcode.ActionRequiredError("board configuration could not be read: %s", strings.Join(warnings, "; "))
	}
	// Missing setup steps do not stop the run: it lists every step that the
	// checks before the preview find. Any other error stops after them.
	var setup teamNewSetup
	var stop error
	var repository board.TeamRepository
	if options.actionID == "" {
		repository, err = teamNewRepository(cwd, options.repo, cfg.Board.TeamRoots)
		if err != nil && !errors.As(err, &setup) {
			return err
		}
	}
	input := newTeamNewInput(stdin)
	if options.mission == "-" {
		mission, err := io.ReadAll(io.LimitReader(input.reader, 1<<20))
		if err != nil {
			return setup.with(err)
		}
		options.mission = string(mission)
	}
	// The queue root and the board need only cwd. They are checked before the
	// defaults questions, so a refusal never throws away the answers.
	store, env, state, resolveErr := teamNewResolve(cwd, resolve)
	var request board.TeamCreateRequest
	var defaults teamDefaults
	var defaultsPath string
	saveDefaults := false
	if options.actionID == "" {
		defaultsPath, err = teamDefaultsPath()
		if err != nil {
			return setup.with(err)
		}
		var haveDefaults bool
		defaults, haveDefaults, err = readTeamDefaults(defaultsPath)
		if err != nil {
			return setup.with(err)
		}
		// The questions run only when no step was found: else the run would
		// refuse after them.
		if !haveDefaults && options.lead == "" && !options.yes && !options.dryRun && !options.plan && len(setup.steps) == 0 && resolveErr == nil {
			defaults, err = hooks.questions(input, stdout, cfg.Board.TeamRoots, repository)
			if err != nil {
				return err
			}
			haveDefaults, saveDefaults = true, true
			// The answers can take a while: read the board again for the preview.
			store, env, state, resolveErr = teamNewResolve(cwd, resolve)
		}
		request, err = teamNewRequest(options, defaults, haveDefaults, repository)
		var missing teamNewSetup
		if errors.As(err, &missing) {
			setup.steps, stop = append(setup.steps, missing.steps...), missing.stop
		} else if err != nil && len(setup.steps) == 0 {
			// Only the repository step comes before this one. Other request
			// errors can come from its stand-in; they show once it is fixed.
			return err
		}
	}
	// A missing board is a setup step after the request steps, in the order
	// in which a run used to stop. A request error or another root or board
	// error stops the run after the steps.
	if errors.Is(resolveErr, board.ErrBoardDirectoryMissing) {
		setup.steps = append(setup.steps, resolveErr)
	} else if stop == nil {
		stop = resolveErr
	}
	if stop != nil {
		return setup.with(stop)
	}
	if len(setup.steps) != 0 {
		return setup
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
	if options.agentNotice != "" {
		// The resolved repository and the folder make the command the same
		// for the owner as for this preview.
		notice := options.agentNotice + "; the owner runs in " + board.Quote([]string{cwd}) + ": " +
			board.Quote(append(slices.Clone(options.ownerWords), "--repo="+preview.Request.Repository))
		preview.TrustToken, preview.PreviewContext, preview.agentNotice = "", "agent_session", notice
		if options.plan {
			fmt.Fprintln(os.Stderr, notice)
		}
	}
	if options.plan {
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(preview)
	}
	if err := printTeamNewPreview(stdout, preview); err != nil {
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
	if saveDefaults {
		if err := hooks.saveDefaults(defaultsPath, defaults); err != nil {
			return err
		}
	}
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
	operations := teamCreateOperations{prepare: prepare, prepareDetailed: prepareDetailed,
		apply: apply, expectedTrust: &preview.Expected, confirmedTrust: confirmedTrust, afterLaunchCommit: preview.afterCommit, afterUndo: preview.afterUndo}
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
	_, err := fmt.Fprintf(writer, "Team %s launched. Lead: %s Thread: %s\n", result.Session, result.Recipient, result.Thread)
	return err
}

func confirmTeamNewTTY(input *teamNewInput, stdout io.Writer) (bool, error) {
	output, ok := stdout.(interface{ Fd() uintptr })
	if input.file == nil || !ok || !term.IsTerminal(int(input.file.Fd())) || !term.IsTerminal(int(output.Fd())) {
		return false, exitcode.UsageError("Enter requires a real TTY on stdin and stdout; use --yes --trust with the exact trust token")
	}
	if _, err := fmt.Fprint(stdout, teamNewConfirmationPrompt(input)); err != nil {
		return false, err
	}
	if input.reader.Buffered() != 0 {
		if _, err := input.reader.Discard(input.reader.Buffered()); err != nil {
			return false, err
		}
	}
	if err := flushTeamNewTerminalInput(int(input.file.Fd())); err != nil {
		return false, err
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

func askTeamNewDefaults(input *teamNewInput, stdout io.Writer, configured []board.TeamRepository, repository board.TeamRepository) (teamDefaults, error) {
	leadModel := board.MergedNewTeamLeadModel(configured, repository)
	if leadModel == "" {
		leadModel = repository.LeadModel()
	}
	lead := repository.Harness + ":" + leadModel
	coderModel := leadModel
	if len(repository.DefaultCoders) != 0 {
		coderModel = repository.Models[repository.DefaultCoders[0]]
	}
	coders := "1:" + repository.Harness + ":" + coderModel
	launcher := ""
	for _, candidate := range repository.LauncherPreference {
		if candidate != "commands" {
			launcher = candidate
			break
		}
	}
	answers := make([]string, 3)
	for i, question := range []struct{ label, fallback string }{{"Lead", lead}, {"Coders", coders}, {"Launcher", launcher}} {
		if question.fallback == "" || strings.HasSuffix(question.fallback, ":") {
			return teamDefaults{}, errors.New("repository defaults are incomplete; run amq team defaults explicitly")
		}
		if _, err := fmt.Fprintf(stdout, "%s [%s]: ", question.label, question.fallback); err != nil {
			return teamDefaults{}, err
		}
		answer, err := input.reader.ReadString('\n')
		if err != nil {
			return teamDefaults{}, err
		}
		answer = strings.TrimSpace(answer)
		if answer == "" {
			answer = question.fallback
		}
		answers[i] = answer
	}
	leadHarness, leadModel, err := parseTeamHarnessModel(answers[0], "claude")
	if err != nil {
		return teamDefaults{}, exitcode.UsageError("invalid lead: %v", err)
	}
	coderSeats, err := parseTeamDefaultCoders(answers[1])
	if err != nil {
		return teamDefaults{}, exitcode.UsageError("invalid coders: %v", err)
	}
	defaults := teamDefaults{Launcher: answers[2], Seats: []board.TeamCreateSeat{{Type: "lead", Harness: leadHarness, Model: leadModel}}}
	defaults.Seats = append(defaults.Seats, coderSeats...)
	if err := validateTeamDefaults(defaults); err != nil {
		return teamDefaults{}, exitcode.UsageError("invalid team defaults: %v", err)
	}
	return defaults, nil
}
