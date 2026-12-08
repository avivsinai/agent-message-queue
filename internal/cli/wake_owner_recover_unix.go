//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

type wakeOwnerRecoverExpect struct {
	Owner        wakeOwner
	Generation   string
	TargetDigest string
}

type wakeOwnerRecoverResult struct {
	Status       string `json:"status"`
	Agent        string `json:"agent"`
	Root         string `json:"root"`
	Lock         string `json:"lock"`
	Target       string `json:"target,omitempty"`
	PID          int    `json:"pid,omitempty"`
	OwnerPID     int    `json:"owner_pid,omitempty"`
	OwnerSession int    `json:"owner_session,omitempty"`
	Reason       string `json:"reason,omitempty"`
	NextAction   string `json:"next_action,omitempty"`
}

func wakeOwnerRecoveryNextAction(next, root, agent string) string {
	next = strings.TrimSpace(next)
	remedy := wakeCheckRemedy(root, agent).String()
	if next == "" {
		return "inspect with " + remedy
	}
	if strings.Contains(next, "amq ") {
		return next
	}
	return next + "; inspect with " + remedy
}

func runWakeRecoverOwner(args []string) error {
	fs := flag.NewFlagSet("wake recover-owner", flag.ContinueOnError)
	common := addCommonFlags(fs)
	usage := usageWithFlags(
		fs,
		"amq wake recover-owner --me <agent> [options]",
		"Recover one exact owner-bound wake claim.",
		"",
		"Live release requires the exact AMQ_WAKE_OWNER token and the caller's",
		"current OS session to match the persisted owner. There is no force mode.",
	)
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	if err := requireMe(common.Me); err != nil {
		return err
	}
	me, err := normalizeHandle(common.Me)
	if err != nil {
		return UsageError("--me: %v", err)
	}
	root := resolveRoot(common.Root)
	if err := validateKnownHandles(root, common.Strict, me); err != nil {
		return err
	}
	result, recoverErr := recoverOwnerWake(root, me)
	if common.JSON {
		if err := writeJSON(os.Stdout, result); err != nil {
			return err
		}
		return recoverErr
	}
	line := fmt.Sprintf("wake recover-owner: %s agent=%s root=%s", result.Status, result.Agent, result.Root)
	if result.PID != 0 {
		line += fmt.Sprintf(" pid=%d", result.PID)
	}
	if result.OwnerPID != 0 {
		line += fmt.Sprintf(" owner_pid=%d owner_session=%d", result.OwnerPID, result.OwnerSession)
	}
	if result.Reason != "" {
		line += " reason=" + result.Reason
	}
	if result.NextAction != "" {
		line += " next_action=" + result.NextAction
	}
	if err := writeStdoutLine(line); err != nil {
		return err
	}
	return recoverErr
}

func recoverOwnerWake(root, me string) (wakeOwnerRecoverResult, error) {
	return recoverOwnerWakeWithStopPreparer(root, me, prepareAuthoritativeWakeStop)
}

func recoverOwnerWakeIfMatch(
	ctx context.Context,
	root string,
	me string,
	expected wakeOwnerRecoverExpect,
) (wakeOwnerRecoverResult, error) {
	return recoverOwnerWakeWithOptions(ctx, root, me, prepareAuthoritativeWakeStop, &expected)
}

func recoverOwnerWakeWithStopPreparer(
	root string,
	me string,
	prepareStop authoritativeWakeStopPreparer,
) (wakeOwnerRecoverResult, error) {
	return recoverOwnerWakeWithOptions(context.Background(), root, me, prepareStop, nil)
}

func recoverOwnerWakeWithOptions(
	ctx context.Context,
	root string,
	me string,
	prepareStop authoritativeWakeStopPreparer,
	expected *wakeOwnerRecoverExpect,
) (wakeOwnerRecoverResult, error) {
	result := wakeOwnerRecoverResult{
		Status: "unknown",
		Agent:  me,
		Root:   canonicalWakeRoot(root),
		Lock:   filepath.Join(fsq.AgentBase(root, me), wakeLockFileName),
		Target: wakeTargetPath(root, me),
	}
	agentDir, err := openExistingWakeAgentDir(root, me)
	if err != nil {
		if GetExitCode(err) == ExitNotFound {
			// An unknown handle is refused with its own exit code; nothing was
			// created.
			result.Status = "refused"
			result.Reason = err.Error()
			return result, err
		}
		result.Status = "error"
		err = withWakeDiagnostic(err, result.Root, result.Agent)
		result.Reason = err.Error()
		return result, err
	}
	defer func() { _ = agentDir.Close() }()

	refuseErr := func(err error, next string) error {
		result.Status = "refused"
		result.Reason = err.Error()
		result.NextAction = wakeOwnerRecoveryNextAction(next, result.Root, result.Agent)
		return err
	}
	refuse := func(reason, next string) error {
		return refuseErr(errors.New(reason), next)
	}

	stoppedOnce := false
	for {
		guardOpts, guardErr := wakeGuardOptionsForContext(ctx, wakeGuardWait)
		if guardErr != nil {
			deadlineErr := fmt.Errorf("stop deadline exceeded before wake recovery: %w", guardErr)
			if stoppedOnce {
				deadlineErr = fmt.Errorf("%w: %w", errWakeStopOutcomeIndeterminate, guardErr)
			}
			err := withWakeDiagnostic(refuseErr(deadlineErr, "retry after inspecting the wake"), result.Root, result.Agent)
			return result, err
		}
		var stopCapability *authoritativeWakeStopCapability
		var stopAuthorization wakeOwnerReleaseAuthorization
		err := withWakeMutationScopeInDir(agentDir, guardOpts, func(scope *wakeMutationScope) (retErr error) {
			if ctx != nil && ctx.Err() != nil {
				deadlineErr := fmt.Errorf("stop deadline exceeded before wake recovery: %w", ctx.Err())
				if stoppedOnce {
					deadlineErr = fmt.Errorf("%w: %w", errWakeStopOutcomeIndeterminate, ctx.Err())
				}
				return refuseErr(deadlineErr, "retry after inspecting the wake")
			}
			dirfd, scopedAgentDir, err := scope.location()
			if err != nil {
				return err
			}
			agentDir = scopedAgentDir
			inspection := inspectWakeLockForOwnerTransitionPlatform(dirfd, agentDir, root, me)
			result.PID = inspection.PID
			switch classifyPersistedWakeClaim(inspection) {
			case wakeClaimAbsent:
				if expected != nil {
					return recoverExpectedAbsentWakeOwnerClaimAt(scope, dirfd, agentDir, root, me, *expected, stoppedOnce, &result, refuse)
				}
				return recoverAbsentWakeOwnerClaimAt(scope, dirfd, agentDir, root, me, &result, refuse)
			case wakeClaimGeneric:
				if expected != nil {
					return refuse("wake claim changed before recovery", "inspect the current wake before retrying")
				}
				return refuse("wake lock is ownerless; recover-owner cannot mutate it", "use wake repair or wake retire")
			case wakeClaimInvalid:
				return refuse("wake owner claim is unverified or corrupt", "inspect the claim and retry without mutating it")
			}

			if expected != nil {
				if inspection.Lock.Generation != expected.Generation || !sameWakeOwner(inspection.Lock.Owner, &expected.Owner) {
					return refuse("wake generation or owner changed before recovery", "inspect the current wake before retrying")
				}
			}

			target, err := authoritativeWakeRecoveryTargetAt(scope, inspection)
			if err != nil {
				return refuse("wake owner claim is unverified: "+err.Error(), "repair the metadata manually only after preserving evidence")
			}
			if expected != nil && expected.TargetDigest != "" {
				digest, digestErr := wakeTargetDigest(*target)
				if digestErr != nil {
					return refuse("wake owner target digest is unverified: "+digestErr.Error(), "inspect the current wake before retrying")
				}
				if digest != expected.TargetDigest {
					return refuse("wake target changed before recovery", "inspect the current wake before retrying")
				}
			}
			owner := *inspection.Lock.Owner
			result.OwnerPID = owner.PID
			result.OwnerSession = owner.SessionID
			observation, err := observeAuthoritativeWakeOwner(owner)
			observationClosed := false
			closeObservation := func() error {
				if observationClosed {
					return nil
				}
				observationClosed = true
				return observation.Close()
			}
			defer func() {
				retErr = errors.Join(retErr, closeObservation())
			}()
			if err != nil {
				return refuse("wake owner is unknown: "+err.Error(), "retry after owner identity inspection is available")
			}

			authenticated := false
			var token *wakeOwner
			if observation.State == wakeOwnerSame {
				if expected != nil {
					return refuse(
						fmt.Sprintf("handle %s is owned by live process pid %d, OS session %d", me, owner.PID, owner.SessionID),
						fmt.Sprintf("exit or stop owner pid %d, then retry", owner.PID),
					)
				}
				token, err = wakeOwnerFromEnv()
				if err != nil {
					return refuse("wake owner token is invalid: "+err.Error(), "run recovery from the owning process session")
				}
				if token == nil {
					return refuse("wake owner token is missing", "run recovery from the owning process session")
				}
				if err := validateAuthoritativeWakeOwner(*token); err != nil {
					return refuse("wake owner token is not authoritative: "+err.Error(), "run recovery from the owning process session")
				}
				if !sameWakeOwner(token, &owner) {
					return refuse("wake owner token does not match the persisted owner", "run recovery from the owning process session")
				}
				callerSession, err := getWakeProcessSID(os.Getpid())
				if err != nil {
					return refuse("recovery caller OS session unavailable: "+err.Error(), "retry from a process with a readable OS session")
				}
				if callerSession != owner.SessionID {
					return refuse(
						fmt.Sprintf("recovery caller OS session %d does not match owner OS session %d", callerSession, owner.SessionID),
						fmt.Sprintf("exit or stop owner pid %d, then rerun %s", owner.PID, wakeRecoverOwnerCommand(result.Root, result.Agent)),
					)
				}
				authenticated = true
			}

			if observation.State == wakeOwnerUnknown {
				return refuse(
					"wake owner is unknown: "+observation.Reason,
					"retry after owner identity inspection is available",
				)
			}
			if err := closeObservation(); err != nil {
				return errors.Join(refuse(
					"wake owner observation failed before recovery mutation: "+err.Error(),
					"preserve the claim and retry after owner monitoring is healthy",
				), err)
			}
			wakeCapability, err := prepareStop(scope, inspection)
			if err != nil {
				return refuse("exact wake inspection is unavailable: "+err.Error(), "preserve the claim and retry")
			}
			keepWakeCapability := false
			defer func() {
				if !keepWakeCapability {
					_ = wakeCapability.Close()
				}
			}()
			classified := wakeCapability.Inspection
			action := decideOwnerLifecycleTransition(wakeOwnerTransitionEvidence{
				Request:            wakeOwnerRequestRecover,
				Claim:              wakeClaimAuthoritative,
				PersistedState:     observation.State,
				Authenticated:      authenticated,
				WakeExactStoppable: classified.Status == wakeLockValid && classified.IdentityConfirmed,
				WakeAbsent:         wakeCapability.Absent,
			})
			switch action {
			case wakeOwnerActionRelease:
				if err := removeAuthoritativeWakeClaimAt(scope, classified, target); err != nil {
					return err
				}
				result.Status = "recovered"
				result.Reason = "exact owner claim released"
				return nil
			case wakeOwnerActionStopAndRelease:
				stopCapability = &wakeCapability
				keepWakeCapability = true
				stopAuthorization = wakeOwnerReleaseAuthorization{Token: token}
				return nil
			default:
				switch observation.State {
				case wakeOwnerUnknown:
					return refuse(
						"wake owner is unknown: "+observation.Reason,
						"retry after owner identity inspection is available",
					)
				case wakeOwnerSame:
					return refuse(
						fmt.Sprintf("handle %s is owned by live process pid %d, OS session %d", me, owner.PID, owner.SessionID),
						fmt.Sprintf("exit or stop that process, then rerun %s", wakeRecoverOwnerCommand(result.Root, result.Agent)),
					)
				default:
					return refuse("wake process identity is not exactly stoppable", "preserve the claim and retry")
				}
			}
		})
		if err != nil {
			if stopCapability != nil {
				_ = stopCapability.Close()
			}
			err = withWakeDiagnostic(err, result.Root, result.Agent)
			if result.Status == "unknown" {
				result.Status = "error"
				result.Reason = err.Error()
			}
			return result, err
		}
		if stopCapability == nil {
			return result, nil
		}
		if ctx != nil && ctx.Err() != nil {
			_ = stopCapability.Close()
			err := withWakeDiagnostic(refuseErr(fmt.Errorf("stop deadline exceeded before stopping wake: %w", ctx.Err()), "retry after inspecting the wake"), result.Root, result.Agent)
			return result, err
		}
		if err := stopRecoveredWakeContext(ctx, stopCapability, stopAuthorization, &result); err != nil {
			return result, err
		}
		stoppedOnce = true
		// Stop waits happen without the guard. Re-enter from a completely fresh
		// persisted and process observation; no authorization decision survives.
	}
}

func recoverExpectedAbsentWakeOwnerClaimAt(
	scope *wakeMutationScope,
	dirfd int,
	agentDir *wakeAgentDir,
	root string,
	me string,
	expected wakeOwnerRecoverExpect,
	stoppedOnce bool,
	result *wakeOwnerRecoverResult,
	refuse func(reason, next string) error,
) error {
	if !stoppedOnce {
		return refuse("wake claim changed before recovery", "inspect the current wake before retrying")
	}
	target, exists, err := readWakeTargetSnapshotAt(dirfd, agentDir, root, me)
	if err != nil {
		return refuse("orphan wake target is unverified: "+err.Error(), "inspect the target and retry")
	}
	if exists {
		if err := validateAuthoritativeWakeTarget(target.Target, root, me); err != nil {
			return refuse("orphan wake target is not a verified owner-bearing target: "+err.Error(), "inspect the target before retrying")
		}
		if !sameWakeOwner(target.Target.Owner, &expected.Owner) {
			return refuse("wake owner changed before recovery", "inspect the current wake before retrying")
		}
		if expected.TargetDigest == "" {
			return refuse("wake target digest missing before recovery", "inspect the current wake before retrying")
		}
		digest, err := wakeTargetDigest(target.Target)
		if err != nil {
			return refuse("orphan wake target digest is unverified: "+err.Error(), "inspect the target and retry")
		}
		if digest != expected.TargetDigest {
			return refuse("wake target changed before recovery", "inspect the current wake before retrying")
		}
		return recoverAbsentWakeOwnerClaimAt(scope, dirfd, agentDir, root, me, result, refuse)
	}
	result.Status = "recovered"
	result.Reason = "exact owner claim released"
	return nil
}

// recoverAbsentWakeOwnerClaimAt recovers a handle with no persisted wake claim:
// it removes a dead owner's orphan target and the wake state the target no
// longer covers. The caller holds the mutation scope.
func recoverAbsentWakeOwnerClaimAt(
	scope *wakeMutationScope,
	dirfd int,
	agentDir *wakeAgentDir,
	root string,
	me string,
	result *wakeOwnerRecoverResult,
	refuse func(reason, next string) error,
) error {
	target, exists, err := readWakeTargetSnapshotAt(dirfd, agentDir, root, me)
	if err != nil {
		return refuse("orphan wake target is unverified: "+err.Error(), "inspect the target and retry")
	}
	if exists {
		if err := validateAuthoritativeWakeTarget(target.Target, root, me); err != nil {
			return refuse(
				"orphan wake target is not a verified owner-bearing target: "+err.Error(),
				"inspect the target; automatic owner recovery is unavailable",
			)
		}
		owner := *target.Target.Owner
		result.OwnerPID = owner.PID
		result.OwnerSession = owner.SessionID
		observation, err := observeAuthoritativeWakeOwner(owner)
		if err != nil {
			return errors.Join(
				refuse("orphan target owner is unknown: "+err.Error(), "retry after owner identity inspection is available"),
				observation.Close(),
			)
		}
		if observation.State == wakeOwnerUnknown {
			closeErr := observation.Close()
			return errors.Join(refuse(
				"orphan target owner is unknown: "+observation.Reason,
				"retry after owner identity inspection is available",
			), closeErr)
		}
		if observation.State == wakeOwnerSame {
			closeErr := observation.Close()
			return errors.Join(refuse(
				"orphan target owner is still live",
				fmt.Sprintf("exit or stop owner pid %d, then rerun %s", owner.PID, wakeRecoverOwnerCommand(result.Root, result.Agent)),
			), closeErr)
		}
		if err := observation.Close(); err != nil {
			return errors.Join(refuse(
				"orphan target owner observation failed before recovery mutation: "+err.Error(),
				"preserve the target and retry after owner monitoring is healthy",
			), err)
		}
		stateSnapshot, stateExists, stateErr := readWakeStateRawSnapshotAt(dirfd, agentDir)
		if stateErr != nil {
			continueAfterWakeStateProjectionError(newWakeStateProjectionError(stateErr))
			stateExists = false
		}
		removed, err := removeWakeTargetIfSnapshotMatchesAt(scope, root, me, target)
		if err != nil {
			return err
		}
		if !removed {
			return fmt.Errorf("owner-bearing orphan target disappeared before recovery")
		}
		if err := syncWakeOwnerDirFD(dirfd); err != nil {
			return fmt.Errorf("sync owner-bearing orphan target recovery: %w", err)
		}
		_, err = removeWakeStateIfTargetAbsentAt(
			scope,
			stateSnapshot,
			stateExists,
		)
		if err != nil && !continueAfterWakeStateProjectionError(err) {
			return fmt.Errorf("remove orphan wake state: %w", err)
		}
		result.Status = "recovered"
		result.Reason = "dead owner-bearing orphan target removed"
		return nil
	}
	stateSnapshot, stateExists, stateErr := readWakeStateRawSnapshotAt(dirfd, agentDir)
	if stateErr != nil {
		continueAfterWakeStateProjectionError(newWakeStateProjectionError(stateErr))
		stateExists = false
	}
	if _, err := removeWakeStateIfTargetAbsentAt(
		scope,
		stateSnapshot,
		stateExists,
	); err != nil {
		if !continueAfterWakeStateProjectionError(err) {
			return fmt.Errorf("remove orphan wake state: %w", err)
		}
	}
	result.Status = "recovered"
	result.Reason = "owner claim is absent"
	return nil
}

// stopRecoveredWakeContext stops the exact wake a recovery decided to stop and
// releases the stop capability, recording a failure in result.
func stopRecoveredWakeContext(
	ctx context.Context,
	stopCapability *authoritativeWakeStopCapability,
	stopAuthorization wakeOwnerReleaseAuthorization,
	result *wakeOwnerRecoverResult,
) error {
	stopErr := stopCapability.StopContext(ctx, stopAuthorization)
	closeErr := stopCapability.Close()
	if stopErr != nil {
		result.Status = "error"
		stopErr = withWakeDiagnostic(stopErr, result.Root, result.Agent)
		result.Reason = stopErr.Error()
		return stopErr
	}
	if closeErr != nil {
		result.Status = "error"
		closeErr = withWakeDiagnostic(closeErr, result.Root, result.Agent)
		result.Reason = closeErr.Error()
		return closeErr
	}
	return nil
}
