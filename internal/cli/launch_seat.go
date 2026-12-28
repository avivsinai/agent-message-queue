package cli

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/ownerproof"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

func runLaunchSeat(args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fs := flag.NewFlagSet("launch seat", flag.ContinueOnError)
		usage := usageWithFlags(fs, "amq launch seat <subcommand> [options]",
			"Manage one seat of a running managed launch without restarting surviving sibling seats.",
			"Live seats are refused except for an idle Pi model-only replacement with --keep-conversation and --stop. Other live seats must exit first; --stop also retires a leftover wake on an already-exited seat.")
		usage()
		_ = writeStdout("\nSubcommands:\n  add      Declare and join one managed seat to a running tmux, Rex, or Ghostty layout.\n  replace  Replace one exited seat (tmux, rex, ghostty, or cmux) with a fresh conversation.\n  remove   Remove one exited, undeclared seat (tmux, rex, ghostty, or cmux) from the running layout.\n")
		if len(args) == 0 {
			return UsageError("launch seat requires a subcommand: add, replace, or remove")
		}
		return nil
	}
	switch args[0] {
	case "add":
		return runLaunchSeatAdd(args[1:])
	case "replace":
		return runLaunchSeatReplace(args[1:])
	case "remove":
		return runLaunchSeatRemove(args[1:])
	default:
		return UsageError("unknown launch seat subcommand %q (expected: add, replace, or remove)", args[0])
	}
}

func runLaunchSeatReplace(args []string) error {
	fs := flag.NewFlagSet("launch seat replace", flag.ContinueOnError)
	session := fs.String("session", "", "Existing session under the current project")
	root := fs.String("root", "", "Existing named session root under the current project")
	handle := fs.String("handle", "", "Bound agent handle to replace")
	dry := fs.Bool("dry-run", false, "Inspect without locking, retiring wakes, or mutating terminals")
	stop := fs.Bool("stop", false, "Retire or recover a leftover wake, or stop an idle Pi seat for a --model --keep-conversation replacement")
	wait := fs.Duration("wait", launch.DefaultCloseStopWait, "Wait deadline for --stop wake retirement, native Pi stop, and recovery (1s..120s)")
	abandonFailed := fs.Bool("abandon-failed", false, "Settle a failed dead replacement for this handle; after its crash, a plain rerun resumes that Abandon journal")
	model := fs.String("model", "", "Change this seat's declared --model value during replacement")
	keepConversation := fs.Bool("keep-conversation", false, "Resume the saved conversation during replacement")
	trustDigest := fs.String("trust-digest", "", "With --json, confirm trust only for the declaration with this digest; owner terminal only")
	nonce := fs.String("if-generation", "", "Require this exact binding generation")
	jsonOut := fs.Bool("json", false, "Emit amq/launch-seat/v1")
	usage := usageWithFlags(fs,
		"amq launch seat replace (--session NAME | --root PATH) --handle HANDLE [--model ID] [--keep-conversation] [--stop] [--wait DURATION] [--abandon-failed] [--dry-run] [--trust-digest DIGEST] [--if-generation TOKEN] [--json]",
		"Replace one exited seat (tmux, rex, ghostty, or cmux) with a fresh conversation. With --model ID, replace the declared model. Add --keep-conversation to resume the saved conversation without touching surviving sibling seats; an ended tmux seat needs no --model for it. For an idle Pi seat on a retained tmux pane, --model ID --keep-conversation --stop performs a model-only live stop and replacement. Run from outside the target session.",
		"Live seats are refused; exit the seat first. The only exception is the Pi model-only stop above. Other replacements, including one that creates a terminal tab, do not stop a live holder. --stop also retires a leftover wake on an already-exited seat.",
		"Trust confirmation is scoped to the selected session: unchanged declarations keep other sessions trusted; after editing .amq/launch.json, each session of the project confirms the edited declaration once when it next launches or replaces a seat.",
		"With --json, a replacement that needs this confirmation refuses with trust_digest and trust_plan, the text the terminal shows before its question. After the owner reads trust_plan, --trust-digest DIGEST confirms that declaration. Any other declaration still refuses before a stop. An agent session cannot use --trust-digest.")

	handled, err := parseFlags(fs, args, func() {})
	if handled {
		usage()
		return err
	}
	if err == nil && *keepConversation && *abandonFailed {
		err = UsageError("--keep-conversation cannot be combined with --abandon-failed")
	}
	if err == nil && flagWasVisited(fs, "trust-digest") {
		if !*jsonOut || *dry {
			err = UsageError("--trust-digest requires --json and cannot be combined with --dry-run")
		} else if !launch.ValidTrustDigest(*trustDigest) {
			err = UsageError("--trust-digest must be sha256: and 64 lowercase hex digits")
		}
	}
	if err == nil && fs.NArg() != 0 {
		err = UsageError("launch seat replace takes no positional arguments")
	}
	if err == nil && (flagWasVisited(fs, "root") == flagWasVisited(fs, "session") || flagWasVisited(fs, "if-generation") && strings.TrimSpace(*nonce) == "") {
		err = UsageError("select exactly one of --session or --root and supply a nonblank value for --if-generation when used")
	}
	if err == nil && flagWasVisited(fs, "wait") && !*stop {
		err = UsageError("--wait requires --stop")
	}
	if err == nil && *stop && (*wait < launch.MinCloseStopWait || *wait > launch.MaxCloseStopWait) {
		err = UsageError("--wait must be between 1s and 120s")
	}
	if err == nil {
		if hErr := fsq.ValidateHandle(strings.TrimSpace(*handle)); hErr != nil {
			err = UsageError("invalid --handle: %v", hErr)
		}
	}
	if *root != "" {
		*session = filepath.Base(filepath.Clean(*root))
	}
	if err == nil {
		if nameErr := validateSessionName(*session); nameErr != nil {
			err = UsageError("invalid session: %v", nameErr)
		}
	}

	result := launch.SeatReplaceResult{
		Schema:            launch.SeatSchema,
		Operation:         launch.SeatOpReplace,
		Session:           *session,
		Handle:            strings.TrimSpace(*handle),
		DryRun:            *dry,
		Binding:           "retained",
		SiblingsUntouched: []string{},
		Target: launch.SeatReplaceTarget{
			Handle:  strings.TrimSpace(*handle),
			Mailbox: "preserved",
		},
	}
	if *stop {
		result.Stop = true
		result.WaitSeconds = wait.Seconds()
	}

	emitJSON := *jsonOut || err != nil && !flagWasVisited(fs, "json") && (slices.Contains(args, "--json") || slices.Contains(args, "--json=true"))
	if err == nil {
		var res launch.SeatReplaceResult
		res, err = executeLaunchSeatReplace(*session, *root, strings.TrimSpace(*handle), *nonce, flagWasVisited(fs, "model"), *model, *dry, *stop, *wait, *abandonFailed, *keepConversation, emitJSON, *trustDigest)
		if err == nil {
			result = res
		}
	}
	if err != nil {
		code := GetExitCode(err)
		result.ExitCode, result.Outcome = code, "error"
		result.ActionRequired = code == ExitActionRequired
		result.Reason = map[int]string{
			ExitUsage:           "invalid_invocation",
			ExitNotFound:        "session_not_found",
			ExitContextMismatch: "context_mismatch",
			ExitActionRequired:  "action_required",
			ExitError:           "local_error",
		}[code]
		if result.Reason == "" {
			result.Reason = "local_error"
		}
		why := err.Error()
		result.Remedy = &why
	}

	if emitJSON {
		if wErr := writeJSON(os.Stdout, result); wErr != nil {
			return wErr
		}
	} else if result.ExitCode == ExitSuccess {
		if result.Warning != "" {
			if err := writeStdout("  %s: %s\n", result.Handle, sanitizeForTTY(result.Warning)); err != nil {
				return err
			}
		}
		return writeStdoutLine(result.Outcome)
	}
	if result.ExitCode != ExitSuccess {
		why := result.Reason
		if result.Remedy != nil {
			why += ": " + *result.Remedy
		}
		return WithExitCode(result.ExitCode, errors.New(why))
	}
	return nil
}

func executeLaunchSeatReplace(session, explicitRoot, handle, generation string, modelSet bool, model string, dry, stop bool, wait time.Duration, abandonFailed, keepConversation, jsonMode bool, trustDigest string) (launch.SeatReplaceResult, error) {
	return executeLaunchSeatReplaceWith(session, explicitRoot, handle, generation, modelSet, model, dry, stop, wait, abandonFailed, keepConversation, jsonMode, trustDigest, launch.ReplaceSeat)
}

func executeLaunchSeatReplaceWith(session, explicitRoot, handle, generation string, modelSet bool, model string, dry, stop bool, wait time.Duration, abandonFailed, keepConversation, jsonMode bool, trustDigest string, replace func(launch.SeatReplaceRequest) launch.SeatReplaceResult) (launch.SeatReplaceResult, error) {
	pinned, err := openLaunchCloseSession(session, explicitRoot)
	if err != nil {
		return launch.SeatReplaceResult{}, err
	}
	defer func() { _ = pinned.Close() }()
	// Trust is the owner's decision, so the owner check precedes every other step.
	if trustDigest != "" {
		if err := ownerproof.GuardWrite(pinned.Base(), thread.HumanHandle); err != nil {
			return launch.SeatReplaceResult{}, err
		}
	}
	var admission *zapgate.Handle
	if !dry {
		admission, err = admitZapGate(pinned.Base())
		if err != nil {
			return launch.SeatReplaceResult{}, err
		}
		defer func() { admission.Release() }()
	}

	// Independent caller check: refuse if caller is inside the target session.
	if callerInTargetSession(session, pinned.Base()) {
		r := launch.SeatReplaceResult{
			Schema:            launch.SeatSchema,
			Operation:         launch.SeatOpReplace,
			Session:           session,
			Handle:            handle,
			DryRun:            dry,
			Outcome:           "action_required",
			Reason:            "caller_in_target_session",
			ExitCode:          ExitActionRequired,
			ActionRequired:    true,
			Binding:           "retained",
			SiblingsUntouched: []string{},
			Target:            launch.SeatReplaceTarget{Handle: handle, Mailbox: "preserved"},
		}
		remedy := "run amq launch seat replace from outside the target session"
		r.Remedy = &remedy
		return r, nil
	}

	if err := guardDeclaredTeamLaunch(filepath.Dir(pinned.Base()), session); err != nil {
		return launch.SeatReplaceResult{}, err
	}
	declPath, present, err := findProjectLaunchJSONPath()
	if err != nil {
		return launch.SeatReplaceResult{}, err
	}
	var projectRoot string
	var cfg launch.ProjectConfig
	var adapters map[string]launch.HarnessAdapter
	var originalEdit *launch.ModelDeclarationEdit
	if present {
		projectRoot = filepath.Dir(filepath.Dir(declPath))
		data, readErr := os.ReadFile(declPath)
		if readErr != nil {
			if !abandonFailed {
				return launch.SeatReplaceResult{}, fmt.Errorf("read %s: %w", declPath, readErr)
			}
		} else {
			cfg, err = launch.ParseProjectConfig(declPath, data)
			if err != nil && !abandonFailed {
				return launch.SeatReplaceResult{}, fmt.Errorf("parse %s: %w", declPath, err)
			}
			if err == nil && modelSet {
				edit, updated, planErr := launch.PlanModelDeclaration(declPath, handle, model, cfg, true)
				if planErr != nil {
					return launch.SeatReplaceResult{}, WithExitCode(ExitActionRequired, planErr)
				}
				originalEdit = &edit
				cfg = updated
			}
			if err == nil {
				adapters, err = launchAdapters(cfg)
				if err != nil {
					return launch.SeatReplaceResult{}, WithExitCode(ExitUsage, err)
				}
			}
		}
	} else {
		if !abandonFailed {
			return launch.SeatReplaceResult{}, NotFoundError("launch declaration .amq/launch.json not found")
		}
		if wd, wdErr := os.Getwd(); wdErr == nil {
			projectRoot = wd
		}
	}
	stateDir, err := launchStateDir()
	if err != nil {
		return launch.SeatReplaceResult{}, err
	}
	trust, err := launch.OpenSessionTrustStore(stateDir, projectRoot, "", pinned.Base())
	if err != nil {
		return launch.SeatReplaceResult{}, ActionRequiredError("open launch trust store: %v", err)
	}
	host, _ := launchHostname()

	req := launch.SeatReplaceRequest{
		ProjectRoot:     projectRoot,
		Session:         session,
		Handle:          handle,
		AMQPath:         launchAMQPath(),
		Root:            pinned,
		Admission:       admission,
		AdmissionSource: func() *zapgate.Handle { return admission },
		Config:          cfg,
		ReloadConfig: func() (launch.ProjectConfig, error) {
			if !present {
				return launch.ProjectConfig{}, NotFoundError("launch declaration .amq/launch.json not found")
			}
			data, rErr := os.ReadFile(declPath)
			if rErr != nil {
				return launch.ProjectConfig{}, rErr
			}
			return launch.ParseProjectConfig(declPath, data)
		},
		Adapters:         adapters,
		Backends:         launchBackends(),
		TrustStore:       trust,
		HostIdentity:     launchHostIdentity(host),
		Generation:       generation,
		DryRun:           dry,
		Stop:             stop,
		Wait:             wait,
		AbandonFailed:    abandonFailed,
		DeclarationPath:  declPath,
		KeepConversation: keepConversation,
		Model:            model,
		ModelEdit:        originalEdit,
		Preflight: func() error {
			return guardDeclaredTeamLaunch(filepath.Dir(pinned.Base()), session)
		},
		CheckCaller:       checkSeatReplaceCaller,
		CheckTargetVacant: checkSeatReplaceTargetVacant,
		PlanStopSeats:     planStopCloseSeats,
		CheckSeatRuntime: func(ticket launch.ExecutionTicket, state launch.SeatRuntimeState) (string, error) {
			if !keepConversation {
				return checkFreshSeatRuntime(ticket, state, pinned.Base())
			}
			return checkManagedSeatRuntime(ticket, state, pinned.Base())
		},
		GateWarningOutput: os.Stderr,
	}
	var ownerErr error
	if !dry && !jsonMode && launchIsTerminal() {
		reader := launchInput()
		req.ConfirmTrust = func(plan launch.Plan, digest string) (bool, error) {
			// Only the owner answers the trust question.
			if ownerErr = ownerproof.GuardWrite(pinned.Base(), thread.HumanHandle); ownerErr != nil {
				return false, ownerErr
			}
			text, err := launch.SeatReplaceTrustText(req, plan, digest)
			if err != nil {
				return false, err
			}
			if wErr := writeStdout("%s", text); wErr != nil {
				return false, wErr
			}
			admission.Release()
			ok, err := setupConfirm(reader, "Trust this declaration and its fresh and resume commands for this session?")
			if err != nil {
				return false, err
			}
			admission, err = admitZapGate(pinned.Base())
			return ok, err
		}
	}
	if trustDigest != "" {
		req.ConfirmTrust = func(_ launch.Plan, digest string) (bool, error) { return digest == trustDigest, nil }
	}
	result := replace(req)
	return result, ownerErr
}

func runLaunchSeatRemove(args []string) error {
	fs := flag.NewFlagSet("launch seat remove", flag.ContinueOnError)
	session := fs.String("session", "", "Existing session under the current project")
	root := fs.String("root", "", "Existing named session root under the current project")
	handle := fs.String("handle", "", "Bound agent handle to remove")
	dry := fs.Bool("dry-run", false, "Inspect without locking, retiring wakes, or mutating terminals")
	stop := fs.Bool("stop", false, "Retire or recover a leftover wake on an already-exited seat before removing")
	wait := fs.Duration("wait", launch.DefaultCloseStopWait, "Wait deadline for --stop wake retirement and recovery (1s..120s)")
	nonce := fs.String("if-generation", "", "Require this exact binding generation")
	jsonOut := fs.Bool("json", false, "Emit amq/launch-seat/v1")
	usage := usageWithFlags(fs,
		"amq launch seat remove (--session NAME | --root PATH) --handle HANDLE [--stop] [--wait DURATION] [--dry-run] [--if-generation TOKEN] [--json]",
		"Remove one exited seat (tmux, rex, ghostty, or cmux) from a running managed launch without touching surviving sibling seats, conversations, or mailboxes. Run from outside the target session.",
		"Remove the handle from .amq/launch.json first; seat remove refuses while it is still declared.",
		"Live seats are refused; exit the seat first (use --stop to retire a leftover wake on an already-exited seat).")

	handled, err := parseFlags(fs, args, func() {})
	if handled {
		usage()
		return err
	}
	if err == nil && fs.NArg() != 0 {
		err = UsageError("launch seat remove takes no positional arguments")
	}
	if err == nil && (flagWasVisited(fs, "root") == flagWasVisited(fs, "session") || flagWasVisited(fs, "if-generation") && strings.TrimSpace(*nonce) == "") {
		err = UsageError("select exactly one of --session or --root and supply a nonblank value for --if-generation when used")
	}
	if err == nil && flagWasVisited(fs, "wait") && !*stop {
		err = UsageError("--wait requires --stop")
	}
	if err == nil && *stop && (*wait < launch.MinCloseStopWait || *wait > launch.MaxCloseStopWait) {
		err = UsageError("--wait must be between 1s and 120s")
	}
	if err == nil {
		if hErr := fsq.ValidateHandle(strings.TrimSpace(*handle)); hErr != nil {
			err = UsageError("invalid --handle: %v", hErr)
		}
	}
	if *root != "" {
		*session = filepath.Base(filepath.Clean(*root))
	}
	if err == nil {
		if nameErr := validateSessionName(*session); nameErr != nil {
			err = UsageError("invalid session: %v", nameErr)
		}
	}

	result := launch.SeatReplaceResult{
		Schema:            launch.SeatSchema,
		Operation:         launch.SeatOpRemove,
		Session:           *session,
		Handle:            strings.TrimSpace(*handle),
		DryRun:            *dry,
		Binding:           "retained",
		SiblingsUntouched: []string{},
		Target: launch.SeatReplaceTarget{
			Handle:       strings.TrimSpace(*handle),
			Conversation: "preserved",
			Mailbox:      "preserved",
		},
	}
	if *stop {
		result.Stop = true
		result.WaitSeconds = wait.Seconds()
	}

	emitJSON := *jsonOut || err != nil && !flagWasVisited(fs, "json") && (slices.Contains(args, "--json") || slices.Contains(args, "--json=true"))
	if err == nil {
		var res launch.SeatReplaceResult
		res, err = executeLaunchSeatRemove(*session, *root, strings.TrimSpace(*handle), *nonce, *dry, *stop, *wait)
		if err == nil {
			result = res
		}
	}
	if err != nil {
		code := GetExitCode(err)
		result.ExitCode, result.Outcome = code, "error"
		result.ActionRequired = code == ExitActionRequired
		result.Reason = map[int]string{
			ExitUsage:           "invalid_invocation",
			ExitNotFound:        "session_not_found",
			ExitContextMismatch: "context_mismatch",
			ExitActionRequired:  "action_required",
			ExitError:           "local_error",
		}[code]
		if result.Reason == "" {
			result.Reason = "local_error"
		}
		why := err.Error()
		result.Remedy = &why
	}

	if emitJSON {
		if wErr := writeJSON(os.Stdout, result); wErr != nil {
			return wErr
		}
	} else if result.ExitCode == ExitSuccess {
		return writeStdoutLine(result.Outcome)
	}
	if result.ExitCode != ExitSuccess {
		why := result.Reason
		if result.Remedy != nil {
			why += ": " + *result.Remedy
		}
		return WithExitCode(result.ExitCode, errors.New(why))
	}
	return nil
}

func executeLaunchSeatRemove(session, explicitRoot, handle, generation string, dry, stop bool, wait time.Duration) (launch.SeatReplaceResult, error) {
	pinned, err := openLaunchCloseSession(session, explicitRoot)
	if err != nil {
		return launch.SeatReplaceResult{}, err
	}
	defer func() { _ = pinned.Close() }()
	var admission *zapgate.Handle
	if !dry {
		admission, err = admitZapGate(pinned.Base())
		if err != nil {
			return launch.SeatReplaceResult{}, err
		}
		defer func() { admission.Release() }()
	}

	if callerInTargetSession(session, pinned.Base()) {
		r := launch.SeatReplaceResult{
			Schema:            launch.SeatSchema,
			Operation:         launch.SeatOpRemove,
			Session:           session,
			Handle:            handle,
			DryRun:            dry,
			Outcome:           "action_required",
			Reason:            "caller_in_target_session",
			ExitCode:          ExitActionRequired,
			ActionRequired:    true,
			Binding:           "retained",
			SiblingsUntouched: []string{},
			Target: launch.SeatReplaceTarget{
				Handle:       handle,
				Conversation: "preserved",
				Mailbox:      "preserved",
			},
		}
		remedy := "run amq launch seat remove from outside the target session"
		r.Remedy = &remedy
		return r, nil
	}

	declPath, present, err := findProjectLaunchJSONPath()
	if err != nil {
		return launch.SeatReplaceResult{}, err
	}
	var projectRoot string
	if present {
		projectRoot = filepath.Dir(filepath.Dir(declPath))
	} else if wd, wdErr := os.Getwd(); wdErr == nil {
		projectRoot = wd
	}
	host, _ := launchHostname()

	req := launch.SeatRemoveRequest{
		ProjectRoot: projectRoot,
		Session:     session,
		Handle:      handle,
		Root:        pinned,
		Admission:   admission,
		LoadConfig: func() (launch.ProjectConfig, error) {
			if !present {
				return launch.ProjectConfig{}, errors.New("launch declaration .amq/launch.json not found")
			}
			data, rErr := os.ReadFile(declPath)
			if rErr != nil {
				return launch.ProjectConfig{}, rErr
			}
			return launch.ParseProjectConfig(declPath, data)
		},
		Backends:          launchBackends(),
		HostIdentity:      launchHostIdentity(host),
		Generation:        generation,
		DryRun:            dry,
		Stop:              stop,
		Wait:              wait,
		CheckCaller:       checkSeatReplaceCaller,
		CheckTargetVacant: checkSeatReplaceTargetVacant,
		PlanStopSeats:     planStopCloseSeats,
		CheckSeatRuntime: func(ticket launch.ExecutionTicket, state launch.SeatRuntimeState) (string, error) {
			return checkFreshSeatRuntime(ticket, state, pinned.Base())
		},
	}
	return launch.RemoveSeat(req), nil
}

func callerInTargetSession(session, pinnedSessionRoot string) bool {
	if strings.TrimSpace(os.Getenv(envSession)) == session {
		return true
	}
	if pin, err := loadSessionPin(); err == nil && pin.Present && pin.Session == session {
		return true
	}
	if strings.TrimSpace(os.Getenv(envMe)) != "" {
		if ambient := strings.TrimSpace(os.Getenv(envRoot)); ambient != "" {
			if absPath(resolveRoot(ambient)) == absPath(resolveRoot(pinnedSessionRoot)) {
				return true
			}
		}
	}
	return false
}

func checkSeatReplaceCaller(root *fsq.DeliveryRoot, _ []string) (string, error) {
	entries, err := harnessidentity.ExecList()
	if err != nil {
		return "runtime_unverified", err
	}
	rootID := deliveryRootIdentityToken(root)
	if rootID == "" {
		return "runtime_unverified", errors.New("session identity is unavailable")
	}
	for _, entry := range entries {
		record := entry.Record
		if !fsq.SamePersistedTreeIdentity(rootID, record.RootID) {
			continue
		}
		if launch.RunsUnderProcess(record.Holder) {
			return "caller_in_target_session", fmt.Errorf("run amq launch seat from outside the target session (caller is inside seat %s)", record.Me)
		}
	}
	return "", nil
}

func checkSeatReplaceTargetVacant(root *fsq.DeliveryRoot, targetHandle string) (string, error) {
	wake := inspectWakeLock(root.Base(), targetHandle)
	if (wake.Exists || wake.Status != wakeLockMissing) && !wakeLockStaleFromProcessExamination(wake) {
		return "wake_active_or_unverified", fmt.Errorf("wake is %s; pass --stop to retire a leftover wake, or inspect %s", wake.Status, wakeInspectRemedy(root.Base(), targetHandle))
	}
	entries, err := harnessidentity.ExecList()
	if err != nil {
		return "runtime_unverified", err
	}
	rootID := deliveryRootIdentityToken(root)
	if rootID == "" {
		return "runtime_unverified", errors.New("session identity is unavailable")
	}
	for _, entry := range entries {
		record := entry.Record
		if record.Me != targetHandle || !fsq.SamePersistedTreeIdentity(rootID, record.RootID) {
			continue
		}
		state, why := launch.InspectHolder(record.Holder)
		if state == launch.LeaseStale {
			continue
		}
		if launch.HolderFromOtherNamespace(record.Holder) {
			return "seat_live_or_unverified", launch.SeatExitRefusal(targetHandle, record.Holder, why)
		}
		if state == launch.LeaseValid {
			return "seat_live_or_unverified", fmt.Errorf("exit the harness for %s before continuing: %s", targetHandle, why)
		}
		return "seat_ownership_unverified", fmt.Errorf("process state for %s could not be verified: %s", targetHandle, why)
	}
	return "", nil
}
