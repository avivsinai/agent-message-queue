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

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// seatAddCrashHook is a named crash-point seam. It is nil in production.
var seatAddCrashHook func(string, *fsq.DeliveryRoot, *launch.Lease, *string)

func seatAddCrashPoint(point string, root *fsq.DeliveryRoot, lease *launch.Lease, digest *string) {
	if seatAddCrashHook != nil {
		seatAddCrashHook(point, root, lease, digest)
	}
}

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
	fs.BoolVar(&options.approvePi, "approve-pi", false, "Allow the new pi seat to use --approve")
	fs.BoolVar(&options.dry, "dry-run", false, "Preview the declaration and launch without writing state")
	fs.BoolVar(&options.json, "json", false, "Emit JSON")
	fs.Usage = func() {
		_, _ = fmt.Fprintf(fs.Output(), "Usage: amq launch seat add (--session SESSION | --root ROOT) --handle NAME (--adapter ADAPTER | --role ROLE) [--model MODEL] [--fresh] [--approve-pi] [--if-generation TOKEN] [--dry-run] [--json]\n")
		_, _ = fmt.Fprintln(fs.Output(), "Append one managed seat to .amq/launch.json and join it to a running tmux, Rex, or Ghostty layout.")
		_, _ = fmt.Fprintln(fs.Output(), "Use --root ROOT in place of --session SESSION to address a session root directly.")
		_, _ = fmt.Fprintln(fs.Output(), "A changed declaration needs the same terminal trust prompt as amq launch. Scripted adds use the launch API trust_exact_subject decision.")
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
	if options.approvePi && options.adapter != launch.PiProvider {
		return finish(UsageError("--approve-pi requires --adapter pi"))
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
		if result.RetryCommand == "" {
			return writeStdout("Declaration written: %s.%s %s: %s.%s\n", written, commitNote, result.Reason, result.Remedy, note)
		}
		return writeStdout("Declaration written: %s.%s %s: %s.%s\nRetry: %s\n", written, commitNote, result.Reason, result.Remedy, note, result.RetryCommand)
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
	if options.approvePi && options.adapter != launch.PiProvider {
		return result, UsageError("--approve-pi requires --adapter pi")
	}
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
	if alreadyPresent {
		for _, resource := range binding.Resources.Resources {
			if resource.Agent == options.handle {
				result.Outcome = string(launch.OutcomeNoAction)
				return result, nil
			}
		}
	}
	if !seatAddBackendSupported(binding.Backend) {
		result.refuse(ExitActionRequired, "backend_join_unsupported", "use tmux, rex, or ghostty; edit the declaration and launch separately on this backend")
		return result, nil
	}
	if binding.Backend != launch.LauncherRex && projectPlacement(updated) != nil {
		result.refuse(ExitActionRequired, "placement_join_unsupported", "remove the declared placement or close and relaunch the layout explicitly")
		return result, nil
	}
	if seatAddUsesPi(updated, options.handle) && !options.approvePi {
		result.refuse(ExitActionRequired, "pi_approval_required", "rerun from a terminal with --approve-pi to approve the new pi seat explicitly")
		return result, nil
	}

	request, err := sessionLaunchRequest(projectRoot, sessionName, pinned, updated)
	if err != nil {
		return result, err
	}
	request.Fresh = options.fresh
	request.ApprovePi = options.approvePi
	request.OnLive = make(map[string]string, len(updated.Agents))
	for _, agent := range updated.Agents {
		request.OnLive[agent.Handle] = launch.OnLiveKeep
	}
	request.DryRun = true
	request.AdmitUntrustedDryRun = true
	preview, err := launch.Reconcile(request)
	if err != nil {
		return result, err
	}
	result.DeclarationDigest = preview.SemanticDigest
	if reason := seatAddPreviewFailure(preview, options.handle); reason != "" {
		result.Detail = preview.Detail
		result.Evidence = preview.Evidence
		result.refuse(ExitActionRequired, reason, seatAddPreviewRemedy(preview, reason))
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
	trustPending := false
	if request.TrustStore != nil {
		_, trusted, loadErr := request.TrustStore.LoadForDigest(preview.SemanticDigest)
		if loadErr != nil {
			result.refuse(ExitActionRequired, "trust_state_unreadable", loadErr.Error())
			return result, nil
		}
		if !trusted {
			if options.json || !launchIsTerminal() {
				result.refuse(ExitActionRequired, "untrusted_config_digest", "a person must approve the changed declaration from a terminal; scripted adds use the launch API trust_exact_subject decision")
				return result, nil
			}
			if preview.Plan == nil {
				return result, errors.New("seat add trust preview has no plan")
			}
			planJSON, marshalErr := json.MarshalIndent(trustPlanWithRoles(*preview.Plan, updated), "", "  ")
			if marshalErr != nil {
				return result, marshalErr
			}
			if err := writeStdout("Launch plan (%s):\n%s\n", preview.SemanticDigest, planJSON); err != nil {
				return result, err
			}
			admission.Release()
			confirmed, confirmErr := setupConfirm(launchInput(), "Trust this declaration and its fresh and resume commands for this session?")
			admission, err = admitZapGate(pinned.Base())
			if err != nil {
				return result, err
			}
			if confirmErr != nil {
				result.refuse(ExitActionRequired, "trust_confirmation_unavailable", "retry from a terminal; scripted adds use the launch API trust_exact_subject decision")
				return result, nil
			}
			if !confirmed {
				result.refuse(ExitActionRequired, "untrusted_config_digest", "a person must approve the changed declaration from a terminal; scripted adds use the launch API")
				return result, nil
			}
			trustPending = true
		}
	}

	lease, err := launch.AcquireLease(pinned, "")
	if err != nil {
		return result, err
	}
	defer func() { _ = lease.Release() }()
	seatAddCrashPoint("after_lease", pinned, lease, nil)
	latest, err := os.ReadFile(declarationPath)
	if err != nil {
		return result, err
	}
	if string(latest) != string(original) {
		result.refuse(ExitActionRequired, "declaration_changed", "re-read .amq/launch.json and preview the add again")
		return result, nil
	}
	latestBinding, err := launch.LoadBinding(pinned)
	if err != nil {
		return result, err
	}
	result.Generation = latestBinding.EffectiveGeneration()
	if latestBinding.LaunchNonce == "" || latestBinding.EffectiveGeneration() != binding.EffectiveGeneration() {
		result.refuse(ExitActionRequired, "generation_mismatch", "inspect the running generation and retry with its token")
		return result, nil
	}
	request.HeldLease = lease
	preview, err = launch.Reconcile(request)
	if err != nil {
		return result, err
	}
	if preview.SemanticDigest != result.DeclarationDigest {
		result.refuse(ExitActionRequired, "declaration_changed", "re-read .amq/launch.json and preview the add again")
		return result, nil
	}
	if reason := seatAddPreviewFailure(preview, options.handle); reason != "" {
		result.Detail = preview.Detail
		result.Evidence = preview.Evidence
		result.refuse(ExitActionRequired, reason, seatAddPreviewRemedy(preview, reason))
		return result, nil
	}
	if trustPending {
		if err := request.TrustStore.Replace(launch.TrustRecord{SemanticDigest: preview.SemanticDigest}); err != nil {
			result.refuse(ExitActionRequired, "trust_state_unreadable", err.Error())
			return result, nil
		}
	}
	if !alreadyPresent {
		written, writeErr := setupWriteAtomicIfChanged(projectRoot, setupConfigPath, updatedData, declarationMode)
		if writeErr != nil {
			return result, writeErr
		}
		result.DeclarationWritten = written
		result.CommitRequired = written
	}
	seatAddCrashPoint("after_write", pinned, lease, &preview.SemanticDigest)
	reloadedData, err := os.ReadFile(declarationPath)
	if err != nil {
		return result, err
	}
	if string(reloadedData) != string(updatedData) {
		result.refuse(ExitActionRequired, "declaration_changed", "re-read .amq/launch.json and preview the add again")
		return result, nil
	}
	reloaded, err := launch.ParseProjectConfig(declarationPath, reloadedData)
	if err != nil {
		return result, err
	}
	request.Config = reloaded
	result.RetryCommand = seatAddRetryCommand(options)
	if err := fsq.EnsureAgentDirs(pinned.Base(), options.handle); err != nil {
		return result, err
	}
	request.DryRun = false
	request.HeldLease = lease
	request.ConfirmTrust = nil
	request.ValidatePlan = func(plan launch.Plan) error {
		digest, err := launch.ReconcileDeclarationTrustDigest(request, plan)
		if err != nil {
			return fmt.Errorf("seat add trust digest: %w", err)
		}
		if digest != preview.SemanticDigest {
			return errors.New("launch plan changed after the declaration write")
		}
		return nil
	}
	request.Preflight = func() error {
		seatAddCrashPoint("before_preflight", pinned, lease, nil)
		if err := guardDeclaredTeamLaunch(filepath.Dir(pinned.Base()), sessionName); err != nil {
			return err
		}
		currentData, err := os.ReadFile(declarationPath)
		if err != nil {
			return err
		}
		if string(currentData) != string(updatedData) {
			return errors.New("declaration changed after the seat add preview")
		}
		return nil
	}
	launched, err := launch.Reconcile(request)
	result.Backend = launched.Backend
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
	result.applyLaunchOutcome(launched)
	return result, err
}

func (result *launchSeatAddResult) applyLaunchOutcome(launched launch.ReconcileResult) {
	result.Backend = launched.Backend
	result.Outcome = string(launched.Outcome)
	result.Reason = launched.Reason
	result.Remedy = launched.Remedy
	result.Detail = launched.Detail
	result.Evidence = launched.Evidence
	if result.Reason == "" {
		for _, agent := range launched.Agents {
			if agent.Code != 0 && agent.Reason != "" {
				result.Reason = agent.Reason
				result.Detail = agent.DebugDetail
				break
			}
		}
	}
	if result.Reason == "" && launched.AggregateCode != 0 {
		result.Reason = "launch_failed"
	}
	if result.Remedy == "" && launched.AggregateCode != 0 {
		result.Remedy = "inspect the per-seat evidence and retry the exact declaration command"
		if result.Reason == "untrusted_config_digest" {
			result.Remedy = "run amq launch from a terminal and confirm the plan, or use the launch API trust_exact_subject decision"
		}
	}
	result.ExitCode = launched.AggregateCode
	result.ActionRequired = launched.AggregateCode == ExitActionRequired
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
	if preview.Plan == nil {
		return "adapter_not_registered"
	}
	for _, agent := range preview.Plan.Agents {
		if agent.Handle == handle {
			return ""
		}
	}
	return "adapter_not_registered"
}

func seatAddPreviewRemedy(preview launch.ReconcileResult, reason string) string {
	if reason == "adapter_not_registered" {
		return "use a supported managed adapter; --adapter takes one executable name without provider arguments"
	}
	return preview.Remedy
}

func seatAddBackendSupported(backend string) bool {
	return backend == launch.LauncherTMux || backend == launch.LauncherRex || backend == launch.LauncherGhostty
}

func seatAddUsesPi(config launch.ProjectConfig, handle string) bool {
	for _, agent := range config.Agents {
		if agent.Handle == handle {
			provider := launch.ProviderForExecutable(agent.Adapter)
			return provider == launch.PiProvider || strings.EqualFold(agent.Adapter, launch.PiProvider)
		}
	}
	return false
}
