package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

var seatAddPrepare = launchapi.Prepare
var seatAddApply = launchapi.ApplyWithPreflight
var seatAddWakeWait = WaitSeatWakeReady

const seatAddWakeTimeout = 2 * time.Minute

func runLaunchSeatAdd(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("amq launch seat add", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stdout, "Usage: amq launch seat add (--session NAME | --root PATH) --model ID [--program PROVIDER] [--expect-n N] [--dry-run] [--json]")
		_, _ = fmt.Fprintln(stdout, "Add a coder to a running positional team. Supported launchers: tmux and Ghostty only.")
		fs.PrintDefaults()
	}
	var session, explicitRoot, model, program string
	var expectN int
	var dryRun, jsonOut bool
	fs.StringVar(&session, "session", "", "Session name")
	fs.StringVar(&explicitRoot, "root", "", "Initialized session root")
	fs.StringVar(&model, "model", "", "Model id (required)")
	fs.StringVar(&program, "program", "", "Managed provider when no coder declaration exists")
	fs.IntVar(&expectN, "expect-n", 0, "Refuse unless the selected positional number is N")
	fs.BoolVar(&dryRun, "dry-run", false, "Prepare without writing")
	fs.BoolVar(&jsonOut, "json", false, "Print JSON result")
	handled, err := parseFlags(fs, args, fs.Usage)
	if handled {
		return err
	}
	if flagWasVisited(fs, "root") == flagWasVisited(fs, "session") {
		return UsageError("select exactly one of --session or --root")
	}
	if explicitRoot != "" {
		session = filepath.Base(filepath.Clean(explicitRoot))
	}
	if err := validateSessionName(session); err != nil {
		return UsageError("invalid session: %v", err)
	}
	result, err := executeLaunchSeatAdd(session, explicitRoot, model, program, expectN, dryRun, stdout)
	if jsonOut {
		if err != nil {
			result.ExitCode = exitcode.GetExitCode(err)
			if result.Reason == "" {
				result.Reason = seatAddErrorReason(err, result.ExitCode)
			}
			why := err.Error()
			result.Remedy = &why
			result.Outcome = "error"
			result.ActionRequired = result.ExitCode == ExitActionRequired
		}
		_ = writeJSON(stdout, result)
	} else if result.Outcome == "wake_check_planned" {
		if _, writeErr := fmt.Fprintf(stdout, "Wake check planned: %s model=%s\nNothing was written.\n", result.Target.Handle, result.Model); writeErr != nil {
			return writeErr
		}
	} else if result.Outcome == "planned" {
		if _, writeErr := fmt.Fprintf(stdout, "Coder add planned: %s model=%s\nNothing was written.\n", result.Target.Handle, result.Model); writeErr != nil {
			return writeErr
		}
	} else if err == nil && result.Outcome == "wake_ready" {
		_, writeErr := fmt.Fprintf(stdout, "Coder wake ready: %s model=%s wake=running\nworktree: %s\n", result.Target.Handle, result.Model, result.Worktree)
		return writeErr
	} else if err == nil {
		resourceLabel, resource := "window", result.Session+"-"+strings.TrimPrefix(result.Target.Handle, result.Session+"-")
		if result.Backend != nil && *result.Backend == launch.LauncherGhostty {
			resourceLabel, resource = "split", result.Target.Resource
		}
		if _, writeErr := fmt.Fprintf(stdout, "Coder added: %s model=%s mailbox=created wake=%s\nworktree: %s\n%s: %s\n", result.Target.Handle, result.Model, result.Target.WakeState, result.Worktree, resourceLabel, resource); writeErr != nil {
			return writeErr
		}
	}
	return err
}

func seatAddErrorReason(err error, code int) string {
	if code != ExitActionRequired {
		reason := map[int]string{ExitUsage: "invalid_invocation", ExitNotFound: "session_not_found", ExitContextMismatch: "context_mismatch"}[code]
		if reason == "" {
			return "local_error"
		}
		return reason
	}
	message := err.Error()
	switch {
	case strings.Contains(message, "seat_add_layout_not_live"), strings.Contains(message, "run amq launch first"):
		return "seat_add_layout_not_live"
	case strings.Contains(message, "seat add supports tmux and Ghostty"), strings.Contains(message, "coder add Prepare"):
		return "placement_unsupported"
	case strings.Contains(message, "DefaultSession"):
		return "session_mismatch"
	case strings.Contains(message, "trust confirmation"):
		return "untrusted_config_digest"
	case strings.Contains(message, "readable live binding"):
		return "binding_unavailable"
	default:
		return "action_required"
	}
}

func executeLaunchSeatAdd(session, explicitRoot, model, program string, expectN int, dryRun bool, stdout io.Writer) (launch.SeatReplaceResult, error) {
	return executeLaunchSeatAddContext(context.Background(), session, explicitRoot, model, program, expectN, dryRun, stdout)
}

func executeLaunchSeatAddContext(ctx context.Context, session, explicitRoot, model, program string, expectN int, dryRun bool, stdout io.Writer) (launch.SeatReplaceResult, error) {
	result := launch.SeatReplaceResult{Schema: launch.SeatSchema, Operation: "add", Session: session, ExitCode: ExitSuccess}
	if session == "" || model == "" || expectN < 0 {
		return result, UsageError("--session, --model, and a non-negative --expect-n are required")
	}
	pinned, err := openLaunchCloseSession(session, explicitRoot)
	if err != nil {
		return result, err
	}
	defer func() { _ = pinned.Close() }()
	if err := guardDeclaredTeamLaunch(filepath.Dir(pinned.Base()), session); err != nil {
		return result, err
	}
	declarationPath, present, err := findProjectLaunchJSONPath()
	if err != nil || !present {
		return result, NotFoundError("launch declaration not found")
	}
	declarationData, err := os.ReadFile(declarationPath)
	if err != nil {
		return result, err
	}
	cfg, err := launch.ParseProjectConfig(declarationPath, declarationData)
	if err != nil {
		return result, err
	}
	if cfg.DefaultSession != session {
		return result, ActionRequiredError("DefaultSession %s differs from selected session %s", cfg.DefaultSession, session)
	}
	binding, err := launch.LoadBinding(pinned)
	if err != nil {
		return result, ActionRequiredError("coder add requires a readable live binding: %v; run amq launch first", err)
	}
	result.Backend = new(string)
	*result.Backend = binding.Backend
	projectRoot := filepath.Dir(filepath.Dir(declarationPath))
	request := launch.SeatAddRequest{ProjectRoot: projectRoot, Session: session, Program: program, Model: model, Config: cfg, Binding: binding, ExpectN: expectN}
	expectedRecord, err := collectSeatAddEvidence(pinned, &request)
	if err != nil {
		return result, err
	}
	plan, err := launch.PlanSeatAdd(request)
	if err != nil {
		return result, ActionRequiredError("%v", err)
	}
	if err := validateSeatAddLiveLayout(pinned, binding); err != nil {
		return result, err
	}
	plan, err = launch.PrepareSeatAddDeclaration(declarationPath, plan)
	if err != nil {
		return result, err
	}
	result.Target.Handle = plan.Agent.Handle
	result.Model = plan.Model
	result.DeclarationPath = declarationPath
	result.Target.WakeState = "not-checked"
	if plan.Agent.Worktree != nil {
		result.Worktree = plan.Agent.Worktree.Path
		if !filepath.IsAbs(result.Worktree) {
			result.Worktree = filepath.Join(projectRoot, result.Worktree)
		}
	} else {
		result.Worktree = projectRoot
	}
	applyRequest, err := prepareLaunchSeatAdd(pinned, plan, binding, dryRun, stdout)
	if err != nil {
		return result, err
	}
	if dryRun {
		result.Outcome = "planned"
		if plan.WakeOnly {
			result.Outcome = "wake_check_planned"
		}
		result.TrustDigest = applyRequest.SubjectDigest
		return result, nil
	}
	zap, err := admitZapGate(pinned.Base())
	if err != nil {
		return result, err
	}
	defer zap.Release()
	apply := launchapi.ApplyResultV1{Outcome: launch.ApplyOutcomeApplied, SubjectDigest: applyRequest.SubjectDigest}
	_, ticketErr := launch.LoadExecutionTicket(pinned, plan.Agent.Handle)
	seatApplied := seatResource(pinned, plan.Agent.Handle) != "" && ticketErr == nil
	coderRecorded := false
	for _, coder := range expectedRecord.Coders {
		coderRecorded = coderRecorded || coder.Handle == plan.Agent.Handle
	}
	_, journalErr := launch.LoadJournal(pinned)
	journalPresent := journalErr == nil
	if journalErr != nil && !errors.Is(journalErr, os.ErrNotExist) {
		return result, journalErr
	}
	if !seatApplied || journalPresent {
		apply, err = seatAddApply(ctx, applyRequest, func() error {
			return plan.WriteDeclarationLocked()
		})
		if err != nil || apply.Outcome == launch.ApplyOutcomeActionRequired {
			if err != nil {
				return result, err
			}
			if apply.Disposition == launchapi.MutationDispositionCommittedV1 {
				return result, ActionRequiredError("coder add committed with %s; rerun the same coder add to finish %s", apply.ReasonCode, plan.Agent.Handle)
			}
			return result, ActionRequiredError("coder add was not applied: %s; rerun the same coder add to finish %s, or remove that declaration before ordinary launch or recovery", apply.ReasonCode, plan.Agent.Handle)
		}
	}
	if request.HasTeamRecord && !coderRecorded {
		worktree := ""
		if plan.Agent.Worktree != nil {
			worktree = plan.Agent.Worktree.Path
		}
		if worktree != "" && !filepath.IsAbs(worktree) {
			worktree = filepath.Join(request.ProjectRoot, worktree)
		}
		coder := team.Seat{Handle: plan.Agent.Handle, Program: plan.Agent.Adapter, Worktree: worktree, Model: plan.Model}
		if _, err := team.AddCoder(filepath.Dir(pinned.Base()), expectedRecord, coder, apply.SubjectDigest, time.Now().UTC()); err != nil {
			return result, ActionRequiredError("coder exists but its team record was not updated: %v", err)
		}
	}
	wakeCtx, cancelWake := context.WithTimeout(ctx, seatAddWakeTimeout)
	defer cancelWake()
	ready, reason := seatAddWakeWait(wakeCtx, pinned.Base(), plan.Agent.Handle, time.Now().Add(seatAddWakeTimeout))
	if !ready {
		result.Outcome, result.Reason = "action_required", "wake_not_ready"
		result.ExitCode, result.ActionRequired = 6, true
		retryTarget := "--session " + session
		if explicitRoot != "" {
			retryTarget = "--root " + explicitRoot
		}
		return result, ActionRequiredError("coder %s exists but its wake is not ready: %s; rerun: amq launch seat add %s --model %s --expect-n %d", plan.Agent.Handle, reason, retryTarget, plan.Model, plan.PositionalN)
	}
	result.Outcome = "added"
	if plan.WakeOnly {
		result.Outcome = "wake_ready"
	}
	result.Binding = "updated"
	result.TrustDigest = apply.SubjectDigest
	result.Handle = plan.Agent.Handle
	result.Target = launch.SeatReplaceTarget{Handle: plan.Agent.Handle, Mailbox: "created", WakeState: "running", Resource: seatResource(pinned, plan.Agent.Handle)}
	for _, agent := range request.Config.Agents {
		if agent.Handle != plan.Agent.Handle {
			result.SiblingsUntouched = append(result.SiblingsUntouched, agent.Handle)
		}
	}
	return result, nil
}

func seatResource(root *fsq.DeliveryRoot, handle string) string {
	binding, err := launch.LoadBinding(root)
	if err != nil {
		return ""
	}
	for _, resource := range binding.Resources.Resources {
		if resource.Agent == handle {
			return resource.OpaqueID
		}
	}
	return ""
}

func prepareLaunchSeatAdd(root *fsq.DeliveryRoot, plan launch.SeatAddPlan, binding launch.BindingRecord, dryRun bool, stdout io.Writer) (launchapi.ApplyRequestV1, error) {
	prepare := seatAddPrepareRequest(root, plan, binding)
	request := launchapi.ApplyRequestV1{RequestVersion: launchapi.RequestVersionV1, Prepare: prepare}
	prepared, err := seatAddPrepare(context.Background(), prepare)
	if err != nil {
		return request, err
	}
	request.SubjectDigest = prepared.SubjectDigest
	request.SubjectSchema = prepared.SubjectSchema
	if prepared.Reason == launch.ReasonSeatAddLayoutNotLive {
		return request, ActionRequiredError("coder add requires a live layout; run amq launch first")
	}
	if prepared.Outcome != launchapi.PrepareOutcomeReady && prepared.Outcome != launchapi.PrepareOutcomeActionRequired {
		return request, ActionRequiredError("coder add Prepare refused: %s %s", prepared.Outcome, prepared.Reason)
	}
	if prepared.Outcome == launchapi.PrepareOutcomeActionRequired && len(prepared.RequiredActions) == 0 {
		return request, ActionRequiredError("coder add Prepare refused: %s", prepared.Reason)
	}
	for _, action := range prepared.RequiredActions {
		if action.Kind != launchapi.RequiredActionTrustConfirmation {
			return request, ActionRequiredError("coder add Prepare requires %s: %s", action.Kind, prepared.Reason)
		}
	}
	if err := validateSeatAddPrepare(plan, binding, prepared); err != nil {
		return request, ActionRequiredError("%v", err)
	}
	if len(prepared.RequiredActions) == 0 {
		return request, nil
	}
	if dryRun {
		return request, nil
	}
	if !launchIsTerminal() {
		return request, ActionRequiredError("the coder add requires local trust confirmation in a terminal")
	}
	data, _ := json.MarshalIndent(plan.Config, "", "  ")
	if _, err := fmt.Fprintln(os.Stderr, string(data)); err != nil {
		return request, err
	}
	confirmed, err := setupConfirm(launchInput(), "Trust this exact coder-add declaration and its commands?")
	if err != nil {
		return request, err
	}
	if !confirmed {
		return request, ActionRequiredError("coder add trust was not confirmed; nothing was written")
	}
	for _, action := range prepared.RequiredActions {
		trusted := false
		for _, choice := range action.AllowedDecisions {
			trusted = trusted || choice == launchapi.DecisionTrustExactSubject
		}
		if !trusted {
			return request, ActionRequiredError("unsupported coder-add decision %s", action.Kind)
		}
		request.Decisions = append(request.Decisions, launchapi.DecisionV1{ActionID: action.ActionID, Choice: launchapi.DecisionTrustExactSubject})
	}
	return request, nil
}
