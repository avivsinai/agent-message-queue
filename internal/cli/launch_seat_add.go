package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func runLaunchSeatAdd(args []string) error {
	fs := flag.NewFlagSet("amq launch seat add", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var options launchSeatAddOptions
	fs.StringVar(&options.session, "session", "", "Running session")
	fs.StringVar(&options.explicitRoot, "root", "", "Session queue root (advanced; base root when --session is set)")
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
		_, _ = fmt.Fprintf(fs.Output(), "Usage: amq launch seat add --session SESSION --handle NAME (--adapter ADAPTER | --role ROLE) [--model MODEL] [--fresh] [--if-generation TOKEN] [--dry-run] [--json]\n")
		_, _ = fmt.Fprintln(fs.Output(), "Append one managed seat to .amq/launch.json and join it to a running tmux, Rex, or Ghostty layout.")
		_, _ = fmt.Fprintln(fs.Output(), "A changed declaration needs the same terminal trust prompt as amq launch. Scripted adds use the launch API trust_exact_subject decision.")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return UsageError("%v", err)
	}
	if len(fs.Args()) != 0 {
		return UsageError("amq launch seat add takes no positional arguments")
	}
	if options.session == "" && options.explicitRoot == "" {
		return UsageError("amq launch seat add requires --session SESSION or --root")
	}
	if options.session != "" && options.explicitRoot != "" {
		return UsageError("--session and --root are mutually exclusive")
	}
	if options.handle == "" || fsq.ValidateHandle(options.handle) != nil {
		return UsageError("--handle is required and must be a lowercase agent handle")
	}
	if (options.adapter == "") == (options.role == "") {
		return UsageError("use exactly one of --adapter or --role")
	}
	if options.role != "" && options.model != "" {
		return UsageError("--model requires --adapter; role models belong in the role file")
	}
	if flagWasVisited(fs, "if-generation") && strings.TrimSpace(options.generation) == "" {
		return UsageError("--if-generation requires a nonblank token")
	}
	result, err := executeLaunchSeatAdd(options)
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
	readerNote := ""
	if result.MinimumReader != "" {
		readerNote = " Minimum reader: " + result.MinimumReader + "."
	}
	if result.DryRun {
		return writeStdout("Would add %s to %s. Declaration written: no. Digest: %s.%s\n", result.Handle, result.Session, result.DeclarationDigest, readerNote)
	}
	if result.ExitCode != 0 {
		if result.RetryCommand == "" {
			return writeStdout("Declaration written: %t. %s: %s.%s\n", result.DeclarationWritten, result.Reason, result.Remedy, readerNote)
		}
		return writeStdout("Declaration written: %t. %s: %s.%s\nRetry: %s\n", result.DeclarationWritten, result.Reason, result.Remedy, readerNote, result.RetryCommand)
	}
	if result.Outcome == string(launch.OutcomeNoAction) {
		return writeStdout("%s is already declared and launched in %s. Declaration written: no.%s\n", result.Handle, result.Session, readerNote)
	}
	return writeStdout("Added %s to %s. Declaration written: %t. Commit .amq/launch.json if changed.%s\n", result.Handle, result.Session, result.DeclarationWritten, readerNote)
}

func executeLaunchSeatAdd(options launchSeatAddOptions) (launchSeatAddResult, error) {
	if options.explicitRoot != "" && options.session == "" {
		options.session = filepath.Base(filepath.Clean(options.explicitRoot))
	}
	result := newLaunchSeatAddResult(options)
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
	original, err := os.ReadFile(declarationPath)
	if err != nil {
		return result, err
	}
	current, err := launch.ParseProjectConfig(declarationPath, original)
	if err != nil {
		return result, err
	}
	updatedData, updated, alreadyPresent, err := buildSeatAddDeclaration(declarationPath, original, current, options)
	if err != nil {
		result.refuse(ExitActionRequired, "declaration_conflict", err.Error())
		return result, nil
	}
	binding, err := launch.LoadBinding(pinned)
	if err != nil {
		return result, err
	}
	if binding.LaunchNonce == "" {
		return result, NotFoundError("session is not launched")
	}
	result.Backend = binding.Backend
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
	preview, err := launch.Reconcile(request)
	if err != nil {
		return result, err
	}
	result.DeclarationDigest = preview.SemanticDigest
	if options.dry {
		result.Outcome = "preview"
		if preview.AggregateCode != 0 && preview.Reason != "untrusted_config_digest" {
			result.refuse(ExitActionRequired, preview.Reason, preview.Remedy)
		}
		return result, nil
	}
	if preview.AggregateCode != 0 && preview.Reason != "untrusted_config_digest" {
		result.Detail = preview.Detail
		result.Evidence = preview.Evidence
		result.refuse(ExitActionRequired, preview.Reason, preview.Remedy)
		return result, nil
	}
	admission, err := admitZapGate(pinned.Base())
	if err != nil {
		return result, err
	}
	defer func() { admission.Release() }()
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
			if err := request.TrustStore.Replace(launch.TrustRecord{SemanticDigest: preview.SemanticDigest}); err != nil {
				result.refuse(ExitActionRequired, "trust_state_unreadable", err.Error())
				return result, nil
			}
		}
	}

	lease, err := launch.AcquireLease(pinned, "")
	if err != nil {
		return result, err
	}
	defer func() { _ = lease.Release() }()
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
	if latestBinding.LaunchNonce == "" || latestBinding.EffectiveGeneration() != binding.EffectiveGeneration() {
		result.refuse(ExitActionRequired, "generation_mismatch", "inspect the running generation and retry with its token")
		return result, nil
	}
	if !alreadyPresent {
		written, writeErr := setupWriteAtomicIfChanged(projectRoot, setupConfigPath, updatedData, 0o644)
		if writeErr != nil {
			return result, writeErr
		}
		result.DeclarationWritten = written
		result.CommitRequired = written
	}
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
	result.Backend = launched.Backend
	result.Outcome = string(launched.Outcome)
	result.Reason = launched.Reason
	result.Remedy = launched.Remedy
	result.Detail = launched.Detail
	result.Evidence = launched.Evidence
	result.ExitCode = launched.AggregateCode
	result.ActionRequired = launched.AggregateCode == ExitActionRequired
	return result, err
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
