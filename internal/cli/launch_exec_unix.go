//go:build darwin || linux

package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"syscall"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/codexlaunch"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

var launchExecProcess = syscall.Exec

func runLaunchExec(args []string) error {
	amqArgs, targetArgv := splitDashDash(args)
	fs := flag.NewFlagSet("__launch-exec", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	rootFlag := fs.String("root", "", "")
	handleFlag := fs.String("handle", "", "")
	nonceFlag := fs.String("nonce", "", "")
	targetFlag := fs.String("target", "", "")
	executionOptionsFlag := fs.String(managedExecutionOptionsFlag, "", "")
	if err := fs.Parse(amqArgs); err != nil || len(fs.Args()) != 0 || *rootFlag == "" || *handleFlag == "" || *nonceFlag == "" || *targetFlag == "" || len(targetArgv) == 0 {
		return ActionRequiredError("refusing incomplete private launch wrapper invocation")
	}
	startupHold, holdErr := adoptLaunchStartupHold()
	if holdErr != nil {
		return ActionRequiredError("adopt managed startup hold: %v", holdErr)
	}
	if startupHold != nil {
		defer func() {
			if startupHold != nil {
				_ = startupHold.Close()
			}
		}()
	}
	var executionOptions *launch.PrepareExecutionOptions
	if *executionOptionsFlag != "" {
		decoded, err := decodeManagedExecutionOptions(*executionOptionsFlag)
		if err != nil {
			return ActionRequiredError("refusing invalid managed execution options: %v", err)
		}
		executionOptions = &decoded
	}
	identity, err := fsq.SnapshotDeliveryRoot(*rootFlag)
	if err != nil {
		return ActionRequiredError("validate launch session root: %v", err)
	}
	root, err := fsq.OpenDeliveryRoot(*rootFlag, identity)
	if err != nil {
		return ActionRequiredError("open launch session root: %v", err)
	}
	defer func() { _ = root.Close() }()
	cwd, err := os.Getwd()
	if err != nil {
		return ActionRequiredError("resolve launch working directory: %v", err)
	}
	amqExecutable, err := os.Executable()
	if err != nil {
		return ActionRequiredError("resolve launch wrapper executable: %v", err)
	}
	environment := os.Environ()
	executionLock, err := launch.AcquireExecutionLock(root, *handleFlag)
	if err != nil {
		return ActionRequiredError("acquire managed execution lock: %v", err)
	}
	defer func() { _ = executionLock.Close() }()
	envelope := launch.ExecutionEnvelope{
		Cwd: cwd, AMQExecutable: amqExecutable, ProviderExecutable: *targetFlag,
		TargetArgv: targetArgv, Environment: environment, Execution: executionOptions, ExecutionLock: executionLock,
		ProviderCallbacks: func(ticket launch.ExecutionTicket) (func(launch.ExecutionTicket) (launch.CaptureEvidence, error), func(launch.ExecutionTicket) error) {
			if ticket.Provider == launch.CodexProvider && ticket.PreSpawnAcquire {
				return func(t launch.ExecutionTicket) (launch.CaptureEvidence, error) {
						return codexlaunch.Acquire(root, t)
					}, func(acquired launch.ExecutionTicket) error {
						return codexlaunch.RecordIdentity(root, acquired, environment)
					}
			}
			return nil, nil
		},
	}
	prepared, err := launch.PrepareExecutionOnTerminal(root, *handleFlag, *nonceFlag, envelope, os.Stderr)
	if err != nil {
		if launch.IsArgvResolutionError(err) {
			if failed, loadErr := launch.LoadExecutionTicket(root, *handleFlag); loadErr != nil || !launch.FailedSeatTicketAbandonable(failed, *nonceFlag) {
				return ActionRequiredError("recover managed launch spawn failure: %v", errors.Join(err, loadErr))
			}
			return WithExitCode(ExitError, err)
		}
		return ActionRequiredError("refusing managed launch execution: %v", err)
	}
	if prepared.PiAlias() != "" {
		_ = writeStderr("%s requested Pi session %s. Resuming this ID requires confirmation from the seat's wake and Pi bridge.\n", prepared.Handle, prepared.ConversationID)
	}
	if prepared.Provider == launch.CodexProvider {
		if prepared.PreSpawnAcquire {
			environment = codexDaemonSeatEnv(prepared.ProviderExecutable, environment, true)
		} else if prepared.TerminalOnlyReason != "" {
			_ = writeStderr("Buzz approvals: terminal only: %s\n", prepared.TerminalOnlyReason)
		}
	}
	startManagedCodexNaming(prepared, *rootFlag, time.Now())
	startupMarker, startupHeld, markerErr := currentStartupDialogMarker(*rootFlag, *handleFlag)
	if markerErr != nil {
		revertErr := launch.RevertExecution(root, *handleFlag, *nonceFlag)
		return errors.Join(ActionRequiredError("refusing unreadable managed Startup evidence: %v", markerErr), revertErr)
	}
	providerArgs := prepared.TargetArgv
	if len(providerArgs) > 0 {
		providerArgs = providerArgs[1:]
	}
	missingIdentity := prepared.Provider == launch.PiProvider && prepared.ConversationID == ""
	evidenceUnavailable := prepared.Provider == launch.PiProvider && !startupEvidenceAvailable(prepared.ProviderExecutable, providerArgs, true)
	if startupHeld && (prepared.PreSpawnAcquire || missingIdentity || evidenceUnavailable) {
		if err := syncStartupDialogMarkerState(*rootFlag, *handleFlag, wakeDialogMarker{}, false); err != nil {
			revertErr := launch.RevertExecution(root, *handleFlag, *nonceFlag)
			return errors.Join(ActionRequiredError("refusing unavailable managed Startup evidence: %v", err), revertErr)
		}
		startupHeld = false
	}
	var signalPaths []string
	startupSlotsDropped := false
	defer func() { removeStartupSignalFiles(signalPaths) }()
	startupSignalErr := markerErr
	if startupHeld && startupSignalErr == nil && prepared.ConversationID != "" {
		startupMarker, startupSignalErr = bindStartupConversation(*rootFlag, *handleFlag, startupMarker, prepared.ConversationID, prepared.LaunchNonce)
	}
	if startupHeld && startupSignalErr == nil {
		signalPaths, startupSignalErr = writeStartupSignalFiles(prepared, *rootFlag, *handleFlag, startupMarker)
	}
	if startupSignalErr != nil {
		_ = writeStderr("startup signal unavailable for %s (%v); starting without a Startup hold\n", *handleFlag, startupSignalErr)
		if startupHeld {
			if err := syncStartupDialogMarkerState(*rootFlag, *handleFlag, wakeDialogMarker{}, false); err != nil {
				revertErr := launch.RevertExecution(root, *handleFlag, *nonceFlag)
				return errors.Join(ActionRequiredError("refusing unavailable Startup signal setup: %v", err), revertErr)
			}
			startupHeld = false
		}
		startupSlotsDropped = true
	}
	if !startupHeld {
		startupSlotsDropped = true
	}
	// A dropped Startup hold also drops its arguments. Never inspect a
	// launch-local signal path that this launch did not create.
	if startupSlotsDropped {
		prepared = dropStartupSignalSlots(prepared)
	}
	resolvedArgv, err := launch.ResolveExecutionArgv(prepared, environment)
	if err != nil {
		failureErr := launch.FailExecutionArgv(root, *handleFlag, *nonceFlag, err)
		if failureErr != nil {
			return errors.Join(ActionRequiredError("record managed launch spawn failure: %v", failureErr), err)
		}
		return WithExitCode(ExitError, fmt.Errorf("spawn_failed: %w", err))
	}
	if startupHold != nil {
		if err := startupHold.Close(); err != nil {
			revertErr := launch.RevertExecution(root, *handleFlag, *nonceFlag)
			return errors.Join(ActionRequiredError("release managed startup hold: %v", err), revertErr)
		}
		startupHold = nil
	}
	if startupHeld {
		if flushErr := flushStartupTerminalInput(); flushErr != nil {
			_ = writeStderr("warning: cannot flush pending startup input (%v); starting provider\n", flushErr)
		}
	}
	if err := executionLock.AllowExec(); err != nil {
		revertErr := launch.RevertExecution(root, *handleFlag, *nonceFlag)
		return errors.Join(ActionRequiredError("prepare execution lock inheritance: %v", err), revertErr)
	}
	execErr := launchExecProcess(*targetFlag, resolvedArgv, environment)
	if execErr == nil {
		execErr = fmt.Errorf("provider exec returned without replacing process")
	}
	revertErr := launch.RevertExecution(root, *handleFlag, *nonceFlag)
	return errors.Join(execErr, revertErr)
}

// startManagedCodexNaming gives a managed codex TUI the same conversation
// name a managed Claude launch gets through --name. It reuses the coop naming
// sidecar, which sets the name only when the conversation has none and never
// blocks the launch. Daemon seats name their thread through the daemon.
func startManagedCodexNaming(ticket launch.ExecutionTicket, root string, execStart time.Time) {
	if ticket.Provider != launch.CodexProvider || ticket.PreSpawnAcquire ||
		ticket.Execution == nil || !ticket.Execution.Named {
		return
	}
	name := ticket.Handle
	if session := os.Getenv(envSession); session != "" {
		name = session + "/" + ticket.Handle
	}
	// The sidecar resolves and stats the provider executable, so pass the
	// trusted absolute ticket path, not a basename resolved against cwd.
	binary := ticket.ProviderExecutable
	if binary == "" {
		binary = "codex"
	}
	if err := startCoopNamedTUIInjector(name, binary, harness.Codex, root, ticket.Handle, execStart, ""); err != nil {
		_ = writeStderr("%s\n", coopNamedTUIManualReminder(name, binary, err.Error()))
	}
}
