package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"path/filepath"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	teamlayer "github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type ownerActionPlan struct {
	session    string
	root       string
	thread     string
	recipient  string
	argv       []string
	stdin      string
	resume     bool
	teamUsable bool
	coderScope board.OwnerModelChange
}

type ownerActionOutcome struct {
	result   board.AnswerResult
	state    string
	terminal bool
	commit   bool
	payload  json.RawMessage
	// reply reaches only the browser that made this request. The journal and
	// a later replay never hold it.
	reply json.RawMessage
}

// ownerActionSpec defines one allowlisted owner-action kind executed through
// the shared board runner. Every action reuses the same pin, freshness,
// journal, route-validation, and crash-safe execution invariants.
type ownerActionSpec struct {
	validate          func(board.AnswerRequest) string
	checkThread       func(store board.Store, q board.AnswerRequest, saved board.OwnerActionRecord) string
	replay            func(board.AnswerRequest, board.OwnerActionRecord) (board.AnswerResult, bool)
	indeterminateText string
	expiredText       string
	plan              func(store board.Store, q board.AnswerRequest, projection board.Model) (ownerActionPlan, string)
	preReserve        func(ctx context.Context, store board.Store, model board.Model, pinned board.Env, plan ownerActionPlan, q board.AnswerRequest) string
	beforeReserve     func(store board.Store, plan *ownerActionPlan, q board.AnswerRequest) (board.AnswerResult, bool)
	reserve           func(store board.Store, q board.AnswerRequest, plan ownerActionPlan) (board.OwnerActionRecord, bool, error)
	recover           func(store board.Store, q board.AnswerRequest, saved board.OwnerActionRecord, projection board.Model) (ownerActionPlan, bool)
	execute           func(ctx context.Context, pinned board.Env, q board.AnswerRequest, plan ownerActionPlan, execCmd ownerCommandFunc) ownerActionOutcome
	interpret         func(q board.AnswerRequest, plan ownerActionPlan, raw []byte, cmdErr error) ownerActionOutcome
}

type ownerCommandFunc func(ctx context.Context, pinned board.Env, dir string, argv []string, stdin io.Reader) ([]byte, error)

func execPinnedOwnerAMQ(ctx context.Context, pinned board.Env, dir string, argv []string, stdin io.Reader) ([]byte, error) {
	runner := pinned.Run.(execRunner)
	if stdin != nil {
		return runner.WithInput(stdin).Run(ctx, dir, argv)
	}
	return runner.Run(ctx, dir, argv)
}

// allowlistedOwnerArgv verifies that an owner action executes only a fixed,
// non-shell AMQ subcommand. Message actions act as --me user; seat replacement
// uses the checked root and launch generation instead of an actor flag.
func allowlistedOwnerArgv(argv []string) bool {
	if len(argv) == 19 && argv[16] == "--trust-digest" && launch.ValidTrustDigest(argv[17]) {
		argv = slices.Delete(slices.Clone(argv), 16, 18)
	}
	if len(argv) == 17 && argv[0] == "amq" && argv[1] == "launch" && argv[2] == "seat" && argv[3] == "replace" &&
		argv[4] == "--root" && argv[5] != "" && argv[6] == "--handle" && argv[7] != "" &&
		argv[8] == "--model" && argv[9] != "" && argv[10] == "--keep-conversation" && argv[11] == "--stop" &&
		argv[12] == "--wait" && argv[13] == "15s" && argv[14] == "--if-generation" && argv[15] != "" && argv[16] == "--json" {
		return true
	}
	if len(argv) < 4 || argv[0] != "amq" {
		return false
	}
	hasOwnerMe := false
	for i := 1; i+1 < len(argv); i++ {
		if argv[i] == "--me" && argv[i+1] == thread.HumanHandle {
			hasOwnerMe = true
			break
		}
	}
	if !hasOwnerMe {
		return false
	}
	switch argv[1] {
	case "send":
		return true
	case "instruction":
		if len(argv) == 7 && argv[2] == "show" && argv[3] != "" && !strings.HasPrefix(argv[3], "-") &&
			argv[4] == "--me" && argv[5] == thread.HumanHandle && argv[6] == "--json" {
			return true
		}
		if len(argv) == 9 && argv[2] == "accept" && argv[3] != "" && !strings.HasPrefix(argv[3], "-") &&
			argv[4] == "--expected" && argv[5] != "" && !strings.HasPrefix(argv[5], "-") &&
			argv[6] == "--me" && argv[7] == thread.HumanHandle && argv[8] == "--json" {
			return true
		}
		return len(argv) == 11 && argv[2] == "resolve" && argv[3] != "" && !strings.HasPrefix(argv[3], "-") &&
			argv[4] == "--expected" && argv[5] != "" && argv[6] == "--state" &&
			(argv[7] == "done" || argv[7] == "withdrawn") && argv[8] == "--me" && argv[9] == thread.HumanHandle && argv[10] == "--json"
	case "dispatch":
		if len(argv) < 5 {
			return false
		}
		switch argv[2] {
		case "assign", "move", "finish":
			return argv[3] != "" && !strings.HasPrefix(argv[3], "-")
		}
	}
	return false
}

func ownerValidationRefusal(ctx context.Context, err error) string {
	log.Printf("amq-board: owner validation failed: %q", err)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return "AMQ validation timed out"
	}
	if ctx.Err() != nil {
		return "request ended before dispatch"
	}
	if errors.Is(err, errAMQContextChanged) {
		return "owner mailbox identity changed"
	}
	return "AMQ validation command failed"
}

func ownerDispatchRefusal(ctx context.Context, runner execRunner, versionMatches func(context.Context) bool) string {
	if ctx.Err() != nil && !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "request ended before dispatch"
	}
	if err := runner.amqValidate(ctx); err != nil {
		return ownerValidationRefusal(ctx, err)
	}
	if !versionMatches(ctx) {
		if ctx.Err() != nil {
			return "request ended before dispatch"
		}
		return "owner mailbox identity changed"
	}
	if ctx.Err() != nil {
		return "request ended before dispatch"
	}
	return ""
}

func runOwnerAction(ctx context.Context, store board.Store, env board.Env, state board.Snapshot, q board.AnswerRequest, spec ownerActionSpec, versionMatches func(context.Context) bool) board.AnswerResult {
	// A nil executor selects the production CLI command. An explicit executor
	// keeps the command-interpreter seam used by the other owner-action kinds.
	return runOwnerActionWithExec(ctx, store, env, state, q, spec, nil, versionMatches)
}

func runOwnerActionWithExec(ctx context.Context, store board.Store, env board.Env, state board.Snapshot, q board.AnswerRequest, spec ownerActionSpec, execCmd ownerCommandFunc, versionMatches func(context.Context) bool) board.AnswerResult {
	result := board.AnswerResult{ActionID: q.ActionID}
	refuse := func(reason string) board.AnswerResult { result.Reason = reason; return result }
	// The browser-start owner is a separate authority from the resolved source
	// mailbox. A valid saved id must not let a seat-pinned board bypass that check.
	if notice := ownerAnswerNotice(env); notice != "" {
		return refuse(notice)
	}
	if reason, refused := boardOwnerWriteRefusal(store); refused {
		result := refuse(reason)
		result.MarkOwnerIdentityRefusal()
		return result
	}
	if why := spec.validate(q); why != "" {
		return refuse(why)
	}
	uncertainAt := func(root, threadID, reason string) board.AnswerResult {
		result.Indeterminate = true
		result.Reason = reason
		if q.Action == board.ActionInstructionAccept {
			result.CheckThread = board.OwnerInstructionShowCommand(root, q.Session, q.Item)
		} else if threadID != "" {
			result.CheckThread = ownerSendThreadCommand(root, q.Session, threadID)
		}
		return result
	}
	defaultRoot := filepath.Join(store.BaseRoot, q.Session)
	defaultThread := ""
	if spec.checkThread != nil {
		defaultThread = spec.checkThread(store, q, board.OwnerActionRecord{})
	}
	// Resolve every saved action before transient guards. A stale view must
	// still replay a committed result, and it must never mint a replacement id.
	saved, found, lookupErr := store.LookupOwnerAction(q)
	recovering := false
	if lookupErr != nil || found {
		if errors.Is(lookupErr, board.ErrOwnerActionConflict) {
			return refuse("action id already names another request")
		}
		if lookupErr == nil {
			if spec.checkThread != nil {
				defaultThread = spec.checkThread(store, q, saved)
			}
			if replay, ok := spec.replay(q, saved); ok {
				return replay
			}
			recovering = saved.State == board.OwnerActionPending && spec.recover != nil
		}
		if !recovering {
			return uncertainAt(defaultRoot, defaultThread, spec.indeterminateText)
		}
	}
	if reason, refused := boardOwnerWriteRefusalWithEnv(store, env); refused {
		result := refuse(reason)
		result.MarkOwnerIdentityRefusal()
		return result
	}
	if board.OwnerActionInFuture(q.ActionID, env.Now()) {
		return refuse("action id is newer than the board clock; check the clock before retrying")
	}
	if board.OwnerActionExpired(q.ActionID, env.Now()) {
		return uncertainAt(defaultRoot, defaultThread, spec.expiredText)
	}
	if err := env.Run.(execRunner).amqValidate(ctx); err != nil {
		if !versionMatches(ctx) {
			return refuse(amqChanged)
		}
		return refuse("serve-start AMQ route changed")
	}
	healthy := map[string]bool{}
	for _, r := range state.Input.Results {
		healthy[r.Name] = r.Result.Status == board.StatusOK && !r.Result.ReadFailed
	}
	if !healthy["amq"] || !healthy["amq-history"] {
		return refuse("published AMQ sources are unavailable or degraded")
	}
	cfg, warnings := loadConfig(env.Dir)
	if len(warnings) > 0 {
		return refuse("board configuration could not be read")
	}
	fresh := store.Freshness()
	if err := board.CheckFreshnessAt(state, cfg.Board, env.Now(), fresh); err != nil {
		return refuse("update first: the published view is stale")
	}
	var projection board.Model
	if board.IsInstructionAction(q.Action) {
		projection = state.ProjectFresh(cfg.Board, env.Now(), version, fresh)
		if _, err := board.SelectView(ctx, "instructions", state, &projection, false); err != nil {
			return refuse("owner instructions are unavailable")
		}
	}
	if q.Action == board.ActionChangeModel || q.Action == board.ActionChangeModelExecute {
		projection = state.ProjectFresh(cfg.Board, env.Now(), version, fresh)
		if !recovering {
			if _, err := board.SelectView(ctx, "coders", state, &projection, false); err != nil {
				return refuse("coder declarations are unavailable")
			}
		}
		if _, err := board.SelectView(ctx, "team", state, &projection, true); err != nil {
			return refuse("the team is closed or its lead changed")
		}
	}
	if q.Action == board.ActionRemoveCoder {
		projection = state.ProjectFresh(cfg.Board, env.Now(), version, fresh)
		if !recovering {
			if _, err := board.SelectView(ctx, "team", state, &projection, true); err != nil {
				return refuse("the team is closed or its lead changed")
			}
		}
	}
	if q.Action == board.ActionInstructionAccept {
		projection = state.ProjectFresh(cfg.Board, env.Now(), version, fresh)
	}
	var plan ownerActionPlan
	if recovering {
		var ok bool
		plan, ok = spec.recover(store, q, saved, projection)
		if !ok {
			return uncertainAt(defaultRoot, defaultThread, spec.indeterminateText)
		}
	} else {
		var why string
		plan, why = spec.plan(store, q, projection)
		if why != "" {
			return refuse(why)
		}
	}
	if plan.root != filepath.Join(store.BaseRoot, plan.session) {
		return refuse("owner mailbox route changed")
	}
	// Published roster membership is not team-send authority. Check the
	// selected session and shared records here; the send pre-dispatch check
	// separately verifies current roles from the live identity records.
	if q.Action == board.ActionSendHandle && plan.session != "" {
		model := state.ProjectFresh(cfg.Board, env.Now(), version, fresh)
		known := slices.ContainsFunc(model.Roster, func(group board.RosterSession) bool { return group.Session == plan.session })
		if !known {
			return refuse("owner mailbox route changed")
		}
		records, recordErr := teamlayer.ReadAll(store.BaseRoot)
		if _, err := board.SelectView(ctx, "team", state, &model, true); err != nil || recordErr != nil || !teamSendRecordOpen(records, plan.session) || !teamSendBinding(&model, plan.session, q.Handle) {
			return refuse("the team is closed or its lead changed")
		}
	}
	if !allowlistedOwnerArgv(plan.argv) {
		return refuse("owner action command is not allowlisted")
	}
	selection := boardSelection{session: plan.session, me: thread.HumanHandle}
	if selection.session == "" {
		selection.root = store.BaseRoot
	}
	target, pinned, err := resolveBoardSelection(ctx, env, selection)
	if err != nil || target.BaseRootID != store.BaseRootID || target.BaseRoot != store.BaseRoot {
		return refuse("owner mailbox identity changed")
	}
	route, err := readBoardContext(ctx, pinned)
	if err != nil || route.Root != plan.root || route.Session != plan.session || route.Me != thread.HumanHandle {
		return refuse("owner mailbox route changed")
	}
	runner := pinned.Run.(execRunner)
	if reason := ownerDispatchRefusal(ctx, runner, versionMatches); reason != "" {
		return refuse(reason)
	}
	if spec.preReserve != nil {
		model := state.ProjectFresh(cfg.Board, env.Now(), version, fresh)
		if why := spec.preReserve(ctx, store, model, pinned, plan, q); why != "" {
			return refuse(why)
		}
	}
	if spec.beforeReserve != nil {
		if existing, handled := spec.beforeReserve(store, &plan, q); handled {
			return existing
		}
	}
	reserve := spec.reserve
	if reserve == nil {
		reserve = func(store board.Store, q board.AnswerRequest, _ ownerActionPlan) (board.OwnerActionRecord, bool, error) {
			return store.ReserveOwnerAction(q, board.OwnerActionPending)
		}
	}
	reserved, found, err := reserve(store, q, plan)
	if errors.Is(err, board.ErrOwnerActionConflict) {
		return refuse("action id already names another request")
	}
	if err != nil {
		return refuse("could not reserve the owner action")
	}
	if found {
		if replay, ok := spec.replay(q, reserved); ok {
			return replay
		}
		return uncertainAt(plan.root, plan.thread, "action is indeterminate; inspect the saved action before retrying")
	}

	// The reservation and every command outcome stay under the action lock
	// even if the browser disconnects. An ambiguous command result never retries.
	sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), answerTimeout)
	defer cancel()
	var stdin io.Reader
	if plan.stdin != "" {
		stdin = strings.NewReader(plan.stdin)
	}
	var outcome ownerActionOutcome
	if spec.execute != nil {
		outcome = spec.execute(sendCtx, pinned, q, plan, execCmd)
	} else {
		if execCmd == nil {
			execCmd = execPinnedOwnerAMQ
		}
		raw, cmdErr := execCmd(sendCtx, pinned, env.Dir, plan.argv, stdin)
		outcome = spec.interpret(q, plan, raw, cmdErr)
	}
	if outcome.commit {
		if err := store.CommitOwnerAction(q, board.OwnerActionPending, outcome.state, outcome.result, outcome.payload, outcome.terminal); err != nil {
			return uncertainAt(plan.root, plan.thread, "action completed but its result could not be saved")
		}
		outcome.result.Payload = outcome.reply
		return outcome.result
	}
	return uncertainAt(plan.root, plan.thread, outcome.result.Reason)
}

type dispatchCommandResult struct {
	Item         string `json:"task_ref"`
	Thread       string `json:"thread"`
	Tracker      string `json:"tracker"`
	Opener       string `json:"opener_id"`
	Settlement   string `json:"settle_id"`
	Notice       string `json:"notice_id"`
	BusClosed    bool   `json:"bus_closed"`
	BusCommitted bool   `json:"bus_committed"`
	FailedLeg    string `json:"failed_leg"`
	Error        string `json:"error"`
	TrackerError string `json:"tracker_error"`
	Assignee     string `json:"assignee"`
}

func teamSendRecordOpen(records teamlayer.ListResult, session string) bool {
	// The typed team record is independent closure authority. A Team view
	// projection must not reopen a closed or unreadable record.
	for _, record := range records.Teams {
		if record.Session == session && record.State != "open" {
			return false
		}
	}
	for _, skipped := range records.Skipped {
		if skipped.Name == session+".json" {
			return false
		}
	}
	return true
}

func teamSendBinding(model *board.Model, session, handle string) bool {
	for _, team := range model.TeamPage.Sessions {
		if team.Session == session && team.OwnerSendHandle == handle {
			return true
		}
	}
	return false
}

func submitOwnerDispatch(ctx context.Context, store board.Store, env board.Env, state board.Snapshot, q board.AnswerRequest, versionMatches func(context.Context) bool) board.AnswerResult {
	return runOwnerAction(ctx, store, env, state, q, ownerDispatchSpec(), versionMatches)
}

func ownerDispatchSpec() ownerActionSpec {
	return ownerActionSpec{
		validate: func(q board.AnswerRequest) string {
			if !board.ValidateDispatchRequest(q) {
				return "invalid owner dispatch request"
			}
			if q.Handle == thread.HumanHandle {
				return "the reserved user handle cannot be a dispatch assignee"
			}
			return ""
		},
		checkThread: func(_ board.Store, q board.AnswerRequest, _ board.OwnerActionRecord) string {
			return board.DispatchThreadID(q.Item)
		},
		replay: func(_ board.AnswerRequest, record board.OwnerActionRecord) (board.AnswerResult, bool) {
			switch record.State {
			case board.OwnerActionDone:
				if !record.Terminal || !record.Result.OK || record.Result.Item == "" {
					return board.AnswerResult{}, false
				}
				res := record.Result
				res.Replayed = true
				return res, true
			case board.OwnerActionRefused:
				if !record.Terminal || record.Result.OK || record.Result.Reason == "" {
					return board.AnswerResult{}, false
				}
				res := record.Result
				res.Replayed = true
				return res, true
			default:
				return board.AnswerResult{}, false
			}
		},
		indeterminateText: "dispatch state is indeterminate; inspect the thread before retrying",
		expiredText:       "action id is older than the retention window; inspect the thread before retrying",
		plan: func(store board.Store, q board.AnswerRequest, _ board.Model) (ownerActionPlan, string) {
			// Legacy requests can replay a saved result. A new mutation must name its opener.
			if (q.Action == board.ActionDispatchMove || q.Action == board.ActionDispatchFinish) && q.Expect == "" {
				return ownerActionPlan{}, "refresh the board to select the current assignment"
			}
			plan := ownerActionPlan{
				session: q.Session,
				root:    filepath.Join(store.BaseRoot, q.Session),
				thread:  board.DispatchThreadID(q.Item),
			}
			switch q.Action {
			case board.ActionDispatchAssign, board.ActionDispatchReopen:
				plan.argv = []string{"amq", "dispatch", "assign", q.Item, "--me", thread.HumanHandle, "--to", q.Handle}
				if q.Action == board.ActionDispatchReopen {
					plan.argv = append(plan.argv, "--reopen")
				}
				if q.Text != "" {
					plan.argv = append(plan.argv, "--body", "-")
					plan.stdin = q.Text
				}
				plan.argv = append(plan.argv, "--json")
			case board.ActionDispatchMove:
				plan.argv = []string{"amq", "dispatch", "move", q.Item, "--me", thread.HumanHandle, "--to", q.Handle, "--reason", q.Reason, "--expect", q.Expect, "--json"}
			case board.ActionDispatchFinish:
				plan.argv = []string{"amq", "dispatch", "finish", q.Item, "--me", thread.HumanHandle, "--expect", q.Expect}
				if q.PR != "" {
					plan.argv = append(plan.argv, "--pr", q.PR)
				} else if q.Disposition != "" {
					plan.argv = append(plan.argv, "--disposition", q.Disposition, "--reason", q.Reason)
				}
				plan.argv = append(plan.argv, "--json")
			default:
				return ownerActionPlan{}, "unknown dispatch action"
			}
			return plan, ""
		},
		interpret: interpretDispatchOutcome,
	}
}

func interpretDispatchOutcome(q board.AnswerRequest, plan ownerActionPlan, raw []byte, cmdErr error) ownerActionOutcome {
	var report dispatchCommandResult
	decodeErr := json.Unmarshal(raw, &report)
	validReport := decodeErr == nil && report.Item == q.Item && report.Thread == plan.thread

	if cmdErr == nil && validReport && report.Error == "" && report.FailedLeg == "" && dispatchSuccessMatches(q, report) {
		id := report.Opener
		if q.Action == board.ActionDispatchFinish && report.Settlement != "" {
			id = report.Settlement
		}
		return ownerActionOutcome{
			result: board.AnswerResult{
				ActionID:  q.ActionID,
				OK:        true,
				ID:        id,
				Item:      report.Item,
				Thread:    report.Thread,
				Assignee:  report.Assignee,
				Recipient: report.Assignee,
				Tracker:   report.Tracker,
				BusClosed: report.BusClosed,
			},
			state:    board.OwnerActionDone,
			terminal: true,
			commit:   true,
		}
	}

	verbatim := dispatchErrorMessage(report, validReport, cmdErr)
	if cmdErr != nil && dispatchProvenPreCommitRefusal(report, validReport, raw, cmdErr) {
		if verbatim == "" {
			verbatim = "dispatch refused"
		}
		return ownerActionOutcome{
			result: board.AnswerResult{
				ActionID: q.ActionID,
				Item:     q.Item,
				Thread:   plan.thread,
				Reason:   verbatim,
			},
			state:    board.OwnerActionRefused,
			terminal: true,
			commit:   true,
		}
	}

	reason := "dispatch state is indeterminate; inspect the thread before retrying"
	if verbatim != "" {
		reason = verbatim
	}
	return ownerActionOutcome{
		result: board.AnswerResult{
			ActionID:      q.ActionID,
			Item:          q.Item,
			Thread:        plan.thread,
			Reason:        reason,
			Indeterminate: true,
		},
	}
}

func dispatchSuccessMatches(q board.AnswerRequest, report dispatchCommandResult) bool {
	switch q.Action {
	case board.ActionDispatchAssign, board.ActionDispatchReopen:
		return report.Assignee == q.Handle && report.Opener != ""
	case board.ActionDispatchMove:
		return report.Assignee == q.Handle && report.Opener != "" && report.Settlement != ""
	case board.ActionDispatchFinish:
		return report.BusClosed || report.Notice != ""
	default:
		return false
	}
}

func dispatchProvenPreCommitRefusal(report dispatchCommandResult, validReport bool, raw []byte, cmdErr error) bool {
	if validReport {
		return !report.BusCommitted && report.Opener == "" && report.Settlement == "" && report.Notice == "" && report.FailedLeg == ""
	}
	if len(bytes.TrimSpace(raw)) != 0 {
		return false
	}
	code := exitcode.GetExitCode(cmdErr)
	return slices.Contains([]int{exitcode.ExitUsage, exitcode.ExitNotFound, exitcode.ExitContextMismatch}, code)
}

func dispatchErrorMessage(report dispatchCommandResult, validReport bool, cmdErr error) string {
	if validReport && strings.TrimSpace(report.Error) != "" {
		return strings.TrimSpace(report.Error)
	}
	if cmdErr != nil {
		return strings.TrimSpace(strings.TrimPrefix(cmdErr.Error(), "amq: "))
	}
	return ""
}
