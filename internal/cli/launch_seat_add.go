package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// seatAddCrashHook is a named crash-point seam. It is nil in production.
var seatAddCrashHook func(string, *fsq.DeliveryRoot, *launch.Lease)
var seatAddReconcileCrashHook func(string) error

func seatAddCrashPoint(point string, root *fsq.DeliveryRoot, lease *launch.Lease) {
	if seatAddCrashHook != nil {
		seatAddCrashHook(point, root, lease)
	}
}

var (
	errSeatAddDeclarationChanged = errors.New("declaration changed after preview")
	errSeatAddGenerationMismatch = errors.New("launch generation changed after preview")
)

func runLaunchSeatAdd(args []string) error {
	fs := flag.NewFlagSet("amq launch seat add", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var options launchSeatAddOptions
	fs.StringVar(&options.session, "session", "", "Running session")
	fs.StringVar(&options.explicitRoot, "root", "", "Existing session queue root")
	fs.StringVar(&options.handle, "handle", "", "Managed seat handle")
	fs.StringVar(&options.adapter, "adapter", "", "Provider adapter")
	fs.StringVar(&options.role, "role", "", "Declared role name")
	fs.StringVar(&options.model, "model", "", "Provider model for a direct adapter")
	fs.StringVar(&options.generation, "if-generation", "", "Required launch generation")
	fs.BoolVar(&options.fresh, "fresh", false, "Start a fresh conversation")
	fs.BoolVar(&options.dry, "dry-run", false, "Preview the declaration and launch without writing state")
	fs.BoolVar(&options.json, "json", false, "Emit JSON")
	fs.Usage = func() {
		_, _ = fmt.Fprintf(fs.Output(), "Usage: amq launch seat add (--session SESSION | --root ROOT) --handle NAME (--adapter ADAPTER | --role ROLE) [--model MODEL] [--fresh] [--if-generation TOKEN] [--dry-run] [--json]\n")
		_, _ = fmt.Fprintln(fs.Output(), "Append one managed seat to .amq/launch.json and join it to a running tmux, Rex, or Ghostty layout.")
		_, _ = fmt.Fprintln(fs.Output(), "Use --root ROOT in place of --session SESSION to address a session root directly.")
		_, _ = fmt.Fprintln(fs.Output(), "A changed declaration needs the same terminal trust prompt as amq launch, answered by the owner outside an agent session. Scripted adds use the launch API trust_exact_subject decision from an owner terminal.")
		fs.PrintDefaults()
	}
	parseErr := fs.Parse(args)
	options.json = options.json || slices.Contains(args, "--json") || slices.Contains(args, "--json=true")
	result := newLaunchSeatAddResult(options)
	finish := func(err error) error { return finishLaunchSeatAddResult(options, result, err) }
	if parseErr != nil {
		if errors.Is(parseErr, flag.ErrHelp) {
			return nil
		}
		return finish(UsageError("%v", parseErr))
	}
	if len(fs.Args()) != 0 {
		return finish(UsageError("amq launch seat add takes no positional arguments"))
	}
	if options.session == "" && options.explicitRoot == "" {
		return finish(UsageError("amq launch seat add requires --session SESSION or --root"))
	}
	if options.session != "" && options.explicitRoot != "" {
		return finish(UsageError("--session and --root are mutually exclusive"))
	}
	if options.session != "" {
		if err := validateSessionName(options.session); err != nil {
			return finish(UsageError("%v", err))
		}
	}
	if options.handle == "" || fsq.ValidateHandle(options.handle) != nil {
		return finish(UsageError("--handle is required and must be a lowercase agent handle"))
	}
	if (options.adapter == "") == (options.role == "") {
		return finish(UsageError("use exactly one of --adapter or --role"))
	}
	if flagWasVisited(fs, "model") && (options.model == "" || strings.TrimSpace(options.model) != options.model) {
		return finish(UsageError("--model requires one non-empty value without surrounding whitespace"))
	}
	if options.role != "" && options.model != "" {
		return finish(UsageError("--model requires --adapter; role models belong in the role file"))
	}
	if flagWasVisited(fs, "if-generation") && strings.TrimSpace(options.generation) == "" {
		return finish(UsageError("--if-generation requires a nonblank token"))
	}
	result, err := executeLaunchSeatAdd(options)
	return finishLaunchSeatAddResult(options, result, err)
}

func finishLaunchSeatAddResult(options launchSeatAddOptions, result launchSeatAddResult, err error) error {
	if err != nil {
		result.Outcome = "error"
		result.ExitCode = GetExitCode(err)
		if result.ExitCode == 0 {
			result.ExitCode = ExitError
		}
		result.ActionRequired = result.ExitCode == ExitActionRequired
		if result.Reason == "" {
			switch result.ExitCode {
			case ExitUsage:
				result.Reason = "invalid_invocation"
			case ExitNotFound:
				result.Reason = "session_not_found"
			case ExitContextMismatch:
				result.Reason = "context_mismatch"
			case ExitActionRequired:
				result.Reason = "action_required"
			default:
				result.Reason = "local_error"
			}
		}
		if result.Remedy == "" {
			result.Remedy = err.Error()
		}
	}
	if options.json {
		if writeErr := writeJSON(os.Stdout, result); writeErr != nil {
			return writeErr
		}
	} else if textErr := writeLaunchSeatAddText(result); textErr != nil {
		return textErr
	}
	if err != nil {
		return err
	}
	switch result.ExitCode {
	case 0:
		return nil
	case exitcode.ExitNotFound:
		return NotFoundError("%s", result.Reason)
	case exitcode.ExitActionRequired:
		return ActionRequiredError("%s: %s", result.Reason, result.Remedy)
	default:
		return WithExitCode(result.ExitCode, errors.New(result.Reason))
	}
}

func writeLaunchSeatAddText(result launchSeatAddResult) error {
	written := "no"
	if result.DeclarationWritten {
		written = "yes"
	}
	note := ""
	if result.MinimumReader != "" {
		note = " Minimum reader: " + result.MinimumReader + "."
	}
	if result.Generation != "" {
		note += " Generation: " + result.Generation + "."
	}
	if result.ExitCode != 0 {
		commitNote := ""
		if result.DeclarationWritten {
			commitNote = " Commit .amq/launch.json before retrying."
		}
		remedy := result.Remedy
		if !strings.HasSuffix(remedy, ".") {
			remedy += "."
		}
		text := fmt.Sprintf("Declaration written: %s.%s %s: %s%s\n", written, commitNote, result.Reason, remedy, note)
		if result.Evidence != "" {
			text += "Observed: " + sanitizeForTTY(result.Evidence) + "\n"
		}
		if result.Detail != "" {
			text += "Detail: " + sanitizeForTTY(result.Detail) + "\n"
		}
		if result.RetryCommand != "" {
			text += "Retry: " + result.RetryCommand + "\n"
		}
		return writeStdout("%s", text)
	}
	if result.DryRun {
		return writeStdout("Would add %s to %s. Declaration written: no. Digest: %s.%s\n", result.Handle, result.Session, result.DeclarationDigest, note)
	}
	if result.Outcome == string(launch.OutcomeNoAction) {
		return writeStdout("%s is already declared and launched in %s. Declaration written: no.%s\n", result.Handle, result.Session, note)
	}
	return writeStdout("Added %s to %s. Declaration written: %s. Commit .amq/launch.json if changed.%s\n", result.Handle, result.Session, written, note)
}

func executeLaunchSeatAdd(options launchSeatAddOptions) (launchSeatAddResult, error) {
	if options.explicitRoot != "" && options.session == "" {
		options.session = filepath.Base(filepath.Clean(options.explicitRoot))
	}
	result := newLaunchSeatAddResult(options)
	if options.session != "" {
		if err := validateSessionName(options.session); err != nil {
			return result, UsageError("%v", err)
		}
	}
	pinned, err := openLaunchCloseSession(options.session, options.explicitRoot)
	if err != nil {
		return result, err
	}
	defer func() { _ = pinned.Close() }()
	sessionName := options.session
	if sessionName == "" {
		sessionName = resolveSessionName(pinned.Base())
		result.Session = sessionName
	}
	if callerInTargetSession(sessionName, pinned.Base()) {
		result.refuse(ExitActionRequired, "caller_in_target_session", "run amq launch seat add from outside the target session")
		return result, nil
	}
	if err := guardDeclaredTeamLaunch(filepath.Dir(pinned.Base()), sessionName); err != nil {
		return result, err
	}
	declarationPath, present, err := findProjectLaunchJSONPath()
	if err != nil {
		return result, err
	}
	if !present {
		return result, NotFoundError("launch declaration .amq/launch.json not found")
	}
	projectRoot := filepath.Dir(filepath.Dir(declarationPath))
	declarationInfo, err := os.Lstat(declarationPath)
	if err != nil {
		return result, err
	}
	if !declarationInfo.Mode().IsRegular() {
		return result, UsageError("launch declaration must be a regular file, not a symlink or directory")
	}
	declarationMode := declarationInfo.Mode().Perm()
	original, err := os.ReadFile(declarationPath)
	if err != nil {
		return result, err
	}
	current, err := launch.ParseProjectConfig(declarationPath, original)
	if err != nil {
		return result, err
	}
	updatedData, updated, alreadyPresent, err := buildSeatAddDeclaration(declarationPath, original, current, options)
	if errors.Is(err, errSeatAddDeclarationConflict) {
		result.refuse(ExitActionRequired, "declaration_conflict", err.Error())
		return result, nil
	}
	if err != nil {
		return result, UsageError("%v", err)
	}
	binding, err := launch.LoadBinding(pinned)
	if errors.Is(err, os.ErrNotExist) {
		return result, NotFoundError("session is not launched")
	}
	if err != nil {
		return result, err
	}
	if binding.LaunchNonce == "" {
		return result, NotFoundError("session is not launched")
	}
	result.Backend = binding.Backend
	result.Generation = binding.EffectiveGeneration()
	if options.generation != "" && options.generation != binding.EffectiveGeneration() {
		result.refuse(ExitActionRequired, "generation_mismatch", "inspect the running generation and retry with its token")
		return result, nil
	}
	if !seatAddBackendSupported(binding.Backend) {
		result.refuse(ExitActionRequired, "backend_join_unsupported", "use tmux, rex, or ghostty; edit the declaration and launch separately on this backend")
		return result, nil
	}
	if binding.Backend != launch.LauncherRex && projectPlacement(updated) != nil {
		result.refuse(ExitActionRequired, "placement_join_unsupported", "remove the declared placement or close and relaunch the layout explicitly")
		return result, nil
	}

	request, err := sessionLaunchRequest(projectRoot, sessionName, pinned, updated)
	if err != nil {
		return result, err
	}
	request.Fresh = options.fresh
	request.OnLive = make(map[string]string, len(updated.Agents))
	for _, agent := range updated.Agents {
		request.OnLive[agent.Handle] = launch.OnLiveKeep
	}
	request.DryRun = true
	preview, err := launch.Reconcile(request)
	if err != nil {
		return result, err
	}
	result.DeclarationDigest = preview.SemanticDigest
	reason := seatAddPreviewFailure(preview, options.handle)
	bound := slices.ContainsFunc(binding.Resources.Resources, func(resource launch.ResourceIdentity) bool { return resource.Agent == options.handle })
	if !bound && preview.Outcome == launch.OutcomeWouldCreate && seatAddOtherSeatEnded(preview, options.handle) {
		// The end of another seat in a kept pane does not stop this add.
		reason = ""
	}
	unavailable := false
	if reason == "" && !bound {
		reason = seatAddUnavailable(preview, options.handle)
		unavailable = reason != ""
	}
	if alreadyPresent && bound && seatAddOtherSeatEnded(preview, options.handle) {
		result.Outcome = string(launch.OutcomeNoAction)
		if options.dry {
			result.Outcome = "preview"
		}
		return result, nil
	}
	if reason != "" {
		result.Detail = preview.Detail
		result.Evidence = preview.Evidence
		result.refuse(ExitActionRequired, reason, seatAddPreviewRemedy(preview, reason, unavailable))
		if preview.Restart != nil {
			result.restart(preview.Restart)
		}
		return result, nil
	}
	if options.dry {
		result.Outcome = "preview"
		return result, nil
	}
	admission, err := admitZapGate(pinned.Base())
	if err != nil {
		return result, err
	}
	defer func() { admission.Release() }()
	request.Admission = admission
	request.AdmissionSource = func() *zapgate.Handle { return admission }
	interactive := !options.json && launchIsTerminal()
	request.Interactive = interactive
	var ownerErr error
	if interactive {
		reader := launchInput()
		request.ConfirmTrust = func(plan launch.Plan, digest string) (bool, error) {
			// Only the owner answers the trust question.
			if ownerErr = guardLaunchTrustOwner(pinned.Base()); ownerErr != nil {
				return false, ownerErr
			}
			planJSON, marshalErr := json.MarshalIndent(trustPlanWithRoles(plan, updated), "", "  ")
			if marshalErr != nil {
				return false, marshalErr
			}
			if err := writeStdout("Launch plan (%s):\n%s\n", digest, planJSON); err != nil {
				return false, err
			}
			admission.Release()
			confirmed, confirmErr := setupConfirm(reader, "Trust this declaration and its fresh and resume commands for this session?")
			admission, err = admitZapGate(pinned.Base())
			if confirmErr != nil {
				return false, confirmErr
			}
			return confirmed, err
		}
	}

	request.DryRun = false
	request.CrashHook = seatAddReconcileCrashHook
	request.AfterAdmission = func(lease *launch.Lease) error {
		seatAddCrashPoint("after_admission", pinned, lease)
		latestBinding, err := launch.LoadBinding(pinned)
		if err != nil {
			return err
		}
		result.Generation = latestBinding.EffectiveGeneration()
		if latestBinding.LaunchNonce == "" || latestBinding.EffectiveGeneration() != binding.EffectiveGeneration() {
			return errSeatAddGenerationMismatch
		}
		seatAddCrashPoint("before_declaration_write", pinned, lease)
		latest, err := os.ReadFile(declarationPath)
		if err != nil {
			return err
		}
		if string(latest) != string(original) {
			return errSeatAddDeclarationChanged
		}
		if !alreadyPresent {
			written, writeErr := setupWriteAtomicIfChanged(projectRoot, setupConfigPath, updatedData, declarationMode)
			if writeErr != nil {
				return writeErr
			}
			result.DeclarationWritten = written
			result.CommitRequired = written
		}
		seatAddCrashPoint("after_write", pinned, lease)
		reloadedData, err := os.ReadFile(declarationPath)
		if err != nil {
			return err
		}
		if string(reloadedData) != string(updatedData) {
			return errSeatAddDeclarationChanged
		}
		reloaded, err := launch.ParseProjectConfig(declarationPath, reloadedData)
		if err != nil {
			return err
		}
		request.Config = reloaded
		if result.DeclarationWritten {
			result.RetryCommand = seatAddRetryCommand(options)
		}
		rosterRoot := pinned.Base()
		if _, statErr := pinned.Stat("meta/config.json"); errors.Is(statErr, os.ErrNotExist) {
			rosterRoot = filepath.Dir(rosterRoot)
		} else if statErr != nil {
			return statErr
		}
		_, err = config.AddAgents(rosterRoot, []string{options.handle}, func(_ *fsq.DeliveryRoot, _ func(string) bool) error {
			return fsq.EnsureAgentDirs(pinned.Base(), options.handle)
		})
		return err
	}
	launched, err := launch.Reconcile(request)
	if ownerErr != nil {
		return result, ownerErr
	}
	if errors.Is(err, errSeatAddDeclarationChanged) {
		result.refuse(ExitActionRequired, "declaration_changed", "re-read .amq/launch.json and preview the add again")
		return result, nil
	}
	if errors.Is(err, errSeatAddGenerationMismatch) {
		result.refuse(ExitActionRequired, "generation_mismatch", "inspect the running generation and retry with its token")
		return result, nil
	}
	result.Backend = launched.Backend
	if err == nil && launched.AggregateCode == 0 {
		current, loadErr := launch.LoadBinding(pinned)
		if loadErr != nil {
			err = loadErr
		} else {
			result.Generation = current.EffectiveGeneration()
		}
	}
	if err != nil {
		result.ExitCode = GetExitCode(err)
		if result.ExitCode == 0 {
			result.ExitCode = ExitError
		}
		result.Outcome = "error"
		result.Reason = "launch_error"
		result.Remedy = err.Error()
		result.ActionRequired = result.ExitCode == ExitActionRequired
		return result, err
	}
	admission.Release()
	launch.ReportExecutionOutcomes(request.Context, pinned, &launched, launch.ExecutionOutcomeDeadline)
	result.applyLaunchOutcome(launched)
	if alreadyPresent && result.ExitCode == 0 && launched.Outcome == launch.OutcomeAttached {
		result.Outcome = string(launch.OutcomeNoAction)
	}
	if result.Reason == "untrusted_config_digest" {
		result.Remedy = "the owner must approve the changed declaration from a terminal outside an agent session; scripted adds use the launch API trust_exact_subject decision from that terminal"
	}
	return result, err
}

func (result *launchSeatAddResult) applyLaunchOutcome(launched launch.ReconcileResult) {
	if launched.Outcome == launch.OutcomeCreated && seatAddOtherSeatEnded(launched, result.Handle) {
		// The end of another seat does not count for the seat that was added.
		launched.Restart = nil
		if !slices.ContainsFunc(launched.Agents, func(agent launch.AgentReconcileResult) bool {
			return agent.Handle == result.Handle && agent.Code != 0
		}) {
			launched.Agents, launched.AggregateCode, launched.Reason, launched.Remedy, launched.Detail = nil, 0, "", "", ""
		}
	}
	result.Backend = launched.Backend
	result.Outcome = string(launched.Outcome)
	result.Reason = launched.Reason
	result.Remedy = launched.Remedy
	result.Detail = launched.Detail
	result.Evidence = launched.Evidence
	for _, agent := range launched.Agents {
		if agent.Code != 0 && agent.Reason != "" && (result.Reason == "" || result.Reason == agent.Reason && result.Detail == "") {
			result.Reason, result.Detail = agent.Reason, agent.DebugDetail
			break
		}
	}
	if result.Reason == "" && launched.AggregateCode != 0 {
		result.Reason = "launch_failed"
	}
	if result.Remedy == "" && launched.AggregateCode != 0 {
		result.Remedy = "inspect the per-seat evidence and retry the exact declaration command"
		if result.Reason == "untrusted_config_digest" {
			result.Remedy = "the owner runs amq launch from a terminal outside an agent session and confirms the plan, or uses the launch API trust_exact_subject decision from that terminal"
		}
	}
	result.ExitCode = launched.AggregateCode
	result.ActionRequired = launched.AggregateCode == ExitActionRequired
	if result.ExitCode == 0 || launched.Outcome != launch.OutcomeCreated && launched.Restart == nil {
		return
	}
	// The seat has a pane, but its program is not known to run.
	result.Outcome = "error"
	if result.ActionRequired {
		result.Outcome = "action_required"
	}
	if launched.Restart != nil {
		result.restart(launched.Restart)
		return
	}
	// No command is certain while the program can still run.
	result.RetryCommand = ""
	result.Remedy = result.staysDeclared() + "inspect its terminal"
}

func (result *launchSeatAddResult) staysDeclared() string {
	return result.Handle + " stays declared in " + setupConfigPath + " and keeps its mailbox; "
}

func (result *launchSeatAddResult) restart(restart *launch.SeatRestart) {
	result.RetryCommand = restart.Command
	if seatAddOtherSeatEnded(launch.ReconcileResult{Restart: restart}, result.Handle) {
		result.Remedy = "another seat ended; " + restart.Advice + " run the retry command and add " + result.Handle + " again"
		return
	}
	result.Remedy = result.staysDeclared() + restart.Advice + " run the retry command"
}

// seatAddUnavailable says why this machine cannot start handle. A launch leaves
// such a seat out, but seat add is asked for exactly this one.
func seatAddUnavailable(preview launch.ReconcileResult, handle string) string {
	for _, agent := range preview.Agents {
		if agent.Handle == handle && agent.ConversationDisposition == launch.DispositionUnsupported {
			return agent.Reason
		}
	}
	return ""
}

func seatAddPreviewFailure(preview launch.ReconcileResult, handle string) string {
	if preview.AggregateCode != 0 && preview.Reason != "untrusted_config_digest" {
		return preview.Reason
	}
	for _, agent := range preview.Agents {
		if agent.Handle == handle && agent.Code != 0 && agent.Reason != "untrusted_config_digest" {
			return agent.Reason
		}
	}
	return ""
}

// seatAddOtherSeatEnded reports that the only refusal is the end of other seats.
// It is not a reason to refuse a seat that runs.
func seatAddOtherSeatEnded(preview launch.ReconcileResult, handle string) bool {
	return preview.Restart != nil && !slices.Contains(preview.Restart.Handles, handle)
}

func seatAddPreviewRemedy(preview launch.ReconcileResult, reason string, unavailable bool) string {
	if reason == "adapter_not_registered" {
		return "use a supported managed adapter; --adapter takes one executable name without provider arguments"
	}
	if unavailable {
		return "this machine cannot start the provider; correct the cause, then add the seat again"
	}
	return preview.Remedy
}

func seatAddBackendSupported(backend string) bool {
	return backend == launch.LauncherTMux || backend == launch.LauncherRex || backend == launch.LauncherGhostty
}
