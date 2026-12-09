//go:build linux

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

var (
	linuxPidfdPoll = pollLinuxPidfd

	errWakeTerminationAuthorizationLost = errors.New("wake termination authorization lost")
)

func terminateAndRemoveOrphanedWakeLockInDir(
	agentDir *wakeAgentDir,
	inspection wakeLockInspection,
) (bool, error) {
	return terminateAndRemoveOrphanedWakeLockInDirWithRawConsent(agentDir, inspection, false, nil)
}

func wakeLockMayUseRetainedDirWithoutGuard(inspection wakeLockInspection) bool {
	if wakeLockHasOwnerMarkers(inspection) {
		return false
	}
	switch inspection.Lock.WakeMode {
	case "", wakeInjectModeRaw, wakeInjectModePaste, wakeInjectModeNone:
		return true
	default:
		return false
	}
}

func terminateAndRemoveOrphanedWakeLockInDirWithRawConsent(
	agentDir *wakeAgentDir,
	inspection wakeLockInspection,
	allowRawOrphan bool,
	requestedTarget *wakeTarget,
) (bool, error) {
	return terminateAndRemoveOrphanedWakeLockInDirWithRawConsentContext(
		context.Background(),
		agentDir,
		inspection,
		allowRawOrphan,
		requestedTarget,
	)
}

func terminateAndRemoveOrphanedWakeLockInDirWithRawConsentContext(
	ctx context.Context,
	agentDir *wakeAgentDir,
	inspection wakeLockInspection,
	allowRawOrphan bool,
	requestedTarget *wakeTarget,
) (bool, error) {
	if ctx != nil && ctx.Err() != nil {
		return false, withWakeDiagnostic(ctx.Err(), inspection.Root, inspection.Agent)
	}
	var locked wakeLockInspection
	pidfd := -1
	provenGone := false
	allowMissingGuard := wakeLockMayUseRetainedDirWithoutGuard(inspection)
	if err := withWakeMutationScopeOrRetainedDirNoWait(agentDir, allowMissingGuard, func(scope *wakeMutationScope) error {
		dirfd, scopedAgentDir, err := scope.location()
		if err != nil {
			return err
		}
		locked = readWakeLockMetadataAt(
			dirfd,
			scopedAgentDir,
			inspection.Root,
			inspection.Agent,
		)
		if !sameWakeLockGeneration(inspection, locked) {
			return nil
		}
		if err := validateWakeLockOwnerlessMutationAtForTermination(dirfd, scopedAgentDir, locked); err != nil {
			return err
		}
		if requestedTarget != nil {
			if err := requireExistingWakeTargetMatchesAt(dirfd, scopedAgentDir, locked, *requestedTarget); err != nil {
				return err
			}
		}
		fd, err := linuxPidfdOpen(locked.PID, 0)
		if err != nil {
			if errors.Is(err, syscall.ESRCH) {
				locked.Process = wakeProcessInfo{PID: locked.PID}
				classifyWakeLock(locked.Root, locked.Agent, &locked)
				var removeErr error
				outcome := removeWakeLockIfUnchangedGuardedAtOutcome(
					scope,
					locked,
					wakeLockRemoval{unlink: scope.unlinkWakeLockForCleanup, durable: true},
				)
				provenGone, removeErr = outcome.Committed, outcome.Err
				return removeErr
			}
			return fmt.Errorf("pidfd_open wake process %d: %w", locked.PID, err)
		}
		pidfd = fd
		locked.Process = inspectWakeProcess(locked.PID)
		classifyWakeLock(locked.Root, locked.Agent, &locked)
		return nil
	}); err != nil {
		if pidfd >= 0 {
			_ = linuxPidfdClose(pidfd)
		}
		return provenGone, withWakeDiagnostic(err, inspection.Root, inspection.Agent)
	}
	if provenGone {
		return true, nil
	}
	if pidfd < 0 || !locked.IdentityConfirmed {
		if pidfd >= 0 {
			_ = linuxPidfdClose(pidfd)
		}
		return false, nil
	}
	defer func() { _ = linuxPidfdClose(pidfd) }()

	if locked.Process.Running && locked.Lock.WakeMode != wakeTargetInjectVia &&
		!wakeLockNeedsReplacement(locked) && !allowRawOrphan {
		return false, withWakeDiagnostic(fmt.Errorf(
			"live raw wake for %s (pid %d, start %s) is not eligible for automatic replacement; retry through amq coop exec to review and consent to takeover, or stop it from its owning session; refusing to signal without consent",
			locked.Agent,
			locked.PID,
			locked.Lock.ProcessStart,
		), inspection.Root, inspection.Agent)
	}
	if allowRawOrphan && locked.Process.Running && locked.Lock.WakeMode != wakeTargetInjectVia &&
		!isLiveRawOrphan(locked) {
		return false, withWakeDiagnostic(
			fmt.Errorf("live raw wake identity changed before consented termination"),
			inspection.Root,
			inspection.Agent,
		)
	}
	attempted, err := terminateWakePidfdWithAuthorizationContext(
		ctx,
		agentDir,
		locked,
		requestedTarget,
		allowMissingGuard,
		pidfd,
	)
	if err != nil {
		if !attempted || errors.Is(err, errWakeTerminationAuthorizationLost) || errors.Is(err, errWakeStopOutcomeIndeterminate) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return false, withWakeDiagnostic(err, inspection.Root, inspection.Agent)
		}
		removed, resolveErr := resolveMissingWakeLockAfterTerminationInDir(agentDir, locked, err)
		return removed, withWakeDiagnostic(resolveErr, inspection.Root, inspection.Agent)
	}

	removed := false
	err = withWakeMutationScopeForRetainedCleanup(agentDir, allowMissingGuard, func(scope wakeRetainedCleanupScope) error {
		dirfd, scopedAgentDir, err := scope.location()
		if err != nil {
			return err
		}
		current := inspectWakeLockAt(
			dirfd,
			scopedAgentDir,
			inspection.Root,
			inspection.Agent,
		)
		if !current.Exists {
			removed = true
			return nil
		}
		if !sameWakeLockGenerationForRetainedTermination(locked, current) {
			return withWakeDiagnostic(newWakeLockResidueError(
				wakeLockResidueReplacement,
				errors.New("wake lock changed after wake process stopped; preserving replacement claim"),
			), inspection.Root, inspection.Agent)
		}
		relation, relationErr := retainedWakeAgentDirRelationAt(scopedAgentDir, dirfd)
		if relationErr != nil {
			return newWakeLockResidueError(
				wakeLockResiduePreservedClaim,
				fmt.Errorf("wake agent directory relation is inconclusive after wake process stopped: %w", relationErr),
			)
		}
		switch relation {
		case wakeAgentDirDetached:
			var removeErr error
			outcome := removeWakeLockIfUnchangedGuardedAtOutcome(
				scope,
				current,
				wakeLockRemoval{unlink: scope.unlinkWakeLockForCleanup, durable: true},
			)
			removed, removeErr = outcome.Committed, outcome.Err
			return removeErr
		case wakeAgentDirCanonical:
		case wakeAgentDirInconclusive:
			return newWakeLockResidueError(
				wakeLockResiduePreservedClaim,
				fmt.Errorf("wake agent directory relation is inconclusive after wake process stopped"),
			)
		default:
			return newWakeLockResidueError(
				wakeLockResiduePreservedClaim,
				fmt.Errorf("unknown wake agent directory relation %d", relation),
			)
		}
		if requestedTarget != nil {
			if err := requireExistingWakeTargetMatchesAt(dirfd, scopedAgentDir, current, *requestedTarget); err != nil {
				return err
			}
		}
		if err := validateWakeLockStaleRemovalAt(dirfd, scopedAgentDir, current); err != nil {
			return withWakeDiagnostic(newWakeLockResidueError(
				wakeLockResiduePreservedClaim,
				fmt.Errorf("wake process stopped but exact wake lock cleanup is unavailable; preserving retained claim: %w", err),
			), inspection.Root, inspection.Agent)
		}
		var removeErr error
		outcome := removeWakeLockIfUnchangedGuardedAtOutcome(
			scope,
			current,
			wakeLockRemoval{unlink: scope.unlinkWakeLockForCleanup, durable: true},
		)
		removed, removeErr = outcome.Committed, outcome.Err
		return removeErr
	})
	if err != nil {
		if len(wakeLockRemovalResiduesFromError(err)) == 0 {
			err = withWakeDiagnostic(newWakeLockResidueError(
				wakeLockResiduePreservedClaim,
				fmt.Errorf("wake process stopped but wake lock cleanup did not complete; preserving exact claim: %w", err),
			), inspection.Root, inspection.Agent)
		}
		return true, withWakeDiagnostic(err, inspection.Root, inspection.Agent)
	}
	if !removed {
		return true, withWakeDiagnostic(newWakeLockResidueError(
			wakeLockResidueCleanup,
			errors.New("wake process stopped but exact wake lock cleanup outcome changed"),
		), inspection.Root, inspection.Agent)
	}
	return true, nil
}

func terminateWakePidfdWithAuthorizationContext(
	ctx context.Context,
	agentDir *wakeAgentDir,
	expected wakeLockInspection,
	requestedTarget *wakeTarget,
	allowMissingGuard bool,
	pidfd int,
) (bool, error) {
	attempted := false
	send := func(signal unix.Signal) error {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		signalName := wakeSignalName(signal)
		return withWakeMutationScopeOrRetainedDirNoWait(agentDir, allowMissingGuard, func(scope *wakeMutationScope) error {
			dirfd, scopedAgentDir, err := scope.location()
			if err != nil {
				return err
			}
			current := inspectWakeLockAt(
				dirfd,
				scopedAgentDir,
				expected.Root,
				expected.Agent,
			)
			if !current.Exists {
				return fmt.Errorf(
					"%w: wake lock is missing before %s; refusing to signal; inspect with %s",
					errWakeTerminationAuthorizationLost,
					signalName,
					wakeCheckRemedy(expected.Root, expected.Agent).String(),
				)
			}
			if !sameWakeLockGeneration(expected, current) {
				return fmt.Errorf(
					"%w: wake lock generation changed before %s; refusing to signal; inspect with %s",
					errWakeTerminationAuthorizationLost,
					signalName,
					wakeCheckRemedy(expected.Root, expected.Agent).String(),
				)
			}
			if err := validateWakeLockOwnerlessMutationAtForTermination(
				dirfd,
				scopedAgentDir,
				current,
			); err != nil {
				return fmt.Errorf("authorize wake before %s: %w", signalName, err)
			}
			if requestedTarget != nil {
				if err := requireExistingWakeTargetMatchesAt(
					dirfd,
					scopedAgentDir,
					current,
					*requestedTarget,
				); err != nil {
					return fmt.Errorf("authorize wake target before %s: %w", signalName, err)
				}
			}
			signalAttempted, err := scope.sendPidfdSignalForTermination(pidfd, signal)
			attempted = attempted || signalAttempted
			return err
		})
	}
	err := terminateWakePidfdWithSignalAuthorizationContext(ctx, pidfd, send)
	return attempted, withWakeDiagnostic(err, expected.Root, expected.Agent)
}

func terminateAuthoritativeWakePidfdWithAuthorizationContext(
	ctx context.Context,
	agentDir *wakeAgentDir,
	expected wakeLockInspection,
	auth wakeOwnerReleaseAuthorization,
	pidfd int,
) error {
	send := func(signal unix.Signal) error {
		guardOpts, err := wakeGuardOptionsForContext(ctx, wakeGuardExistingNoWait)
		if err != nil {
			return err
		}
		signalName := wakeSignalName(signal)
		if expected.Lock.Owner == nil {
			return fmt.Errorf("authoritative wake owner is missing before %s", signalName)
		}
		observation, err := observeAuthoritativeWakeOwner(*expected.Lock.Owner)
		if err != nil {
			return fmt.Errorf("observe authoritative wake owner before %s: %w", signalName, err)
		}
		sendErr := withWakeMutationScopeInDir(
			agentDir,
			guardOpts,
			func(scope *wakeMutationScope) error {
				dirfd, scopedAgentDir, err := scope.location()
				if err != nil {
					return err
				}
				if err := scope.requireCanonical(); err != nil {
					return fmt.Errorf("authorize authoritative wake before %s: %w", signalName, err)
				}
				current := inspectWakeLockAt(
					dirfd,
					scopedAgentDir,
					expected.Root,
					expected.Agent,
				)
				if !sameWakeLockGeneration(expected, current) {
					return withWakeDiagnostic(
						fmt.Errorf("authoritative wake generation changed before %s; refusing to signal", signalName),
						expected.Root,
						expected.Agent,
					)
				}
				if err := validateBoundWakeMutationAt(scope, current); err != nil {
					return fmt.Errorf("authorize authoritative wake before %s: %w", signalName, err)
				}
				if classifyPersistedWakeClaim(current) != wakeClaimAuthoritative {
					return withWakeDiagnostic(
						fmt.Errorf("authoritative wake claim changed before %s; refusing to signal", signalName),
						expected.Root,
						expected.Agent,
					)
				}
				if err := validateAuthoritativeWakeStopAuthorization(current, auth, observation); err != nil {
					return fmt.Errorf("authorize authoritative wake before %s: %w", signalName, err)
				}
				return scope.sendPidfdSignal(pidfd, signal)
			},
		)
		closeErr := observation.Close()
		return errors.Join(sendErr, closeErr)
	}
	return withWakeDiagnostic(
		terminateWakePidfdWithSignalAuthorizationContext(ctx, pidfd, send),
		expected.Root,
		expected.Agent,
	)
}

func validateAuthoritativeWakeStopAuthorization(
	inspection wakeLockInspection,
	auth wakeOwnerReleaseAuthorization,
	observation wakeOwnerObservation,
) (retErr error) {
	if auth.Rollback {
		return fmt.Errorf("authoritative wake rollback stop is unsupported on Linux")
	}
	if inspection.Lock.Owner == nil {
		return fmt.Errorf("authoritative wake owner is missing")
	}
	owner := *inspection.Lock.Owner
	switch observation.State {
	case wakeOwnerDead:
		return nil
	case wakeOwnerSame:
		if auth.Token == nil {
			return fmt.Errorf("wake owner token is missing")
		}
		if err := validateAuthoritativeWakeOwner(*auth.Token); err != nil {
			return fmt.Errorf("wake owner token is invalid: %w", err)
		}
		if !sameWakeOwner(auth.Token, &owner) {
			return fmt.Errorf("wake owner token does not match the claim")
		}
		callerSession, err := getWakeProcessSID(os.Getpid())
		if err != nil {
			return fmt.Errorf("wake stop caller OS session unavailable: %w", err)
		}
		if callerSession != owner.SessionID {
			return fmt.Errorf(
				"wake stop caller OS session %d does not match owner session %d",
				callerSession,
				owner.SessionID,
			)
		}
		return nil
	default:
		return fmt.Errorf("wake owner is unknown: %s", observation.Reason)
	}
}

func terminateWakePidfdWithSignalAuthorization(
	pidfd int,
	send func(unix.Signal) error,
) error {
	return terminateWakePidfdWithSignalAuthorizationContext(context.Background(), pidfd, send)
}

func terminateWakePidfdWithSignalAuthorizationContext(
	ctx context.Context,
	pidfd int,
	send func(unix.Signal) error,
) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if err := send(unix.SIGTERM); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return err
	}
	grace, err := wakeContextTimeout(ctx, wakeTerminateGrace)
	if err != nil {
		return fmt.Errorf("%w: %w", errWakeStopOutcomeIndeterminate, err)
	}
	exited, err := linuxPidfdPoll(pidfd, grace)
	if err != nil {
		return fmt.Errorf("%w: poll pidfd after SIGTERM: %w", errWakeStopOutcomeIndeterminate, err)
	}
	if exited {
		return nil
	}
	if _, err := wakeContextTimeout(ctx, wakeTerminateKillConfirm); err != nil {
		return fmt.Errorf("%w: %w", errWakeStopOutcomeIndeterminate, err)
	}
	if err := send(unix.SIGKILL); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return fmt.Errorf("%w: %w", errWakeStopOutcomeIndeterminate, err)
		}
		if errors.Is(err, errWakeTerminationAuthorizationLost) {
			// The lock we authorized against is gone or re-generated AFTER
			// our SIGTERM was delivered. A wake exits SIGTERM cleanly and
			// removes its lock before the process itself is gone, so this is
			// the expected shape of a graceful stop that outlived the grace
			// window, not an unknown actor. The pidfd is the exact process we
			// signaled: if it exits within the graceful-exit confirm window
			// the retire succeeded and nothing else is signaled. Only a process that is
			// still alive with its lock gone is genuinely ambiguous, and that
			// keeps the refusal.
			confirm, confirmErr := wakeContextTimeout(ctx, wakeTerminateGracefulExitConfirm)
			if confirmErr != nil {
				return fmt.Errorf("%w: %w", errWakeStopOutcomeIndeterminate, confirmErr)
			}
			exited, pollErr := linuxPidfdPoll(pidfd, confirm)
			if pollErr != nil {
				return fmt.Errorf("%w: poll pidfd after lost authorization: %w", errWakeStopOutcomeIndeterminate, pollErr)
			}
			if exited {
				return nil
			}
			if ctx != nil && ctx.Err() != nil {
				return fmt.Errorf("%w: %w", errWakeStopOutcomeIndeterminate, ctx.Err())
			}
			return err
		}
		return err
	}
	killConfirm, err := wakeContextTimeout(ctx, wakeTerminateKillConfirm)
	if err != nil {
		return fmt.Errorf("%w: %w", errWakeStopOutcomeIndeterminate, err)
	}
	exited, err = linuxPidfdPoll(pidfd, killConfirm)
	if err != nil {
		return fmt.Errorf("%w: poll pidfd after SIGKILL: %w", errWakeStopOutcomeIndeterminate, err)
	}
	if !exited {
		if ctx != nil && ctx.Err() != nil {
			return fmt.Errorf("%w: %w", errWakeStopOutcomeIndeterminate, ctx.Err())
		}
		return fmt.Errorf("wake process still alive after SIGKILL")
	}
	return nil
}

func pollLinuxPidfd(pidfd int, timeout time.Duration) (bool, error) {
	deadline := time.Now().Add(timeout)
	for {
		remaining := time.Until(deadline)
		if remaining < 0 {
			remaining = 0
		}
		timeoutMillis := int((remaining + time.Millisecond - 1) / time.Millisecond)
		fds := []unix.PollFd{{Fd: int32(pidfd), Events: unix.POLLIN}}
		ready, err := unix.Poll(fds, timeoutMillis)
		if errors.Is(err, syscall.EINTR) {
			if time.Now().Before(deadline) {
				continue
			}
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if ready == 0 {
			return false, nil
		}
		revents := fds[0].Revents
		if revents&unix.POLLNVAL != 0 {
			return false, fmt.Errorf("pidfd became invalid")
		}
		if revents&(unix.POLLIN|unix.POLLHUP) != 0 {
			return true, nil
		}
		if revents&unix.POLLERR != 0 {
			return false, fmt.Errorf("pidfd poll reported an error")
		}
	}
}

func resolveMissingWakeLockAfterTerminationInDir(
	agentDir *wakeAgentDir,
	inspection wakeLockInspection,
	terminationErr error,
) (resolved bool, retErr error) {
	defer func() { retErr = withWakeDiagnostic(retErr, inspection.Root, inspection.Agent) }()
	var current wakeLockInspection
	if err := agentDir.withFD(func(dirfd int) error {
		if err := validateWakeStateAgentDirAt(dirfd, agentDir); err != nil {
			return err
		}
		current = inspectWakeLockAt(dirfd, agentDir, inspection.Root, inspection.Agent)
		return validateWakeStateAgentDirAt(dirfd, agentDir)
	}); err != nil {
		relation, relationErr := retainedWakeAgentDirRelation(agentDir)
		if relationErr != nil {
			return false, errors.Join(err, relationErr)
		}
		switch relation {
		case wakeAgentDirDetached:
			return false, nil
		case wakeAgentDirCanonical:
			return false, err
		case wakeAgentDirInconclusive:
			return false, errors.Join(err, fmt.Errorf("wake agent directory relation is inconclusive after termination"))
		default:
			return false, errors.Join(err, fmt.Errorf("unknown wake agent directory relation %d", relation))
		}
	}
	return resolveMissingWakeLockAfterTerminationFromInspection(inspection, current, terminationErr)
}

func resolveMissingWakeLockAfterTerminationFromInspection(
	inspection wakeLockInspection,
	current wakeLockInspection,
	terminationErr error,
) (resolved bool, retErr error) {
	defer func() { retErr = withWakeDiagnostic(retErr, inspection.Root, inspection.Agent) }()
	if current.Exists && !sameWakeLockGeneration(inspection, current) {
		return false, nil
	}
	if current.Exists {
		return false, terminationErr
	}
	// This PID-based inspection only decides whether to print the warning. Both
	// outcomes proceed identically, so PID reuse cannot authorize an action.
	if inspectWakeIdentity(inspection) != wakeIdentityGoneOrDifferent {
		_ = writeStderr(
			"warning: superseded wake helper for %s (pid %d on %s) after its lock disappeared during termination without a confirmed exit; fresh wake is starting, but duplicate notifications may continue until the old helper exits; stop that helper if duplicates persist\n",
			inspection.Agent,
			inspection.PID,
			coopWakeTTYDisplay(inspection),
		)
	}
	return true, nil
}
