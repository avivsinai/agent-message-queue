//go:build darwin || linux

package cli

import (
	"errors"
	"fmt"
)

func fixStaleWakeLockForDoctor(
	root string,
	agent string,
	inspection *wakeLockInspection,
	lock *opsWakeLock,
) error {
	agentDir, err := openExistingWakeAgentDir(root, agent)
	if err != nil {
		return err
	}
	defer func() { _ = agentDir.Close() }()

	return withWakeMutationScopeInDir(agentDir, wakeGuardWait, func(scope *wakeMutationScope) error {
		dirfd, scopedAgentDir, err := scope.location()
		if err != nil {
			return err
		}
		agentDir = scopedAgentDir
		recheck := inspectWakeLockAt(dirfd, agentDir, root, agent)
		sameGeneration := sameWakeLockGeneration(*inspection, recheck)
		*inspection = recheck
		if !sameGeneration || recheck.Status != wakeLockStale {
			lock.Status = string(recheck.Status)
			lock.Reason = "wake lock changed before fix"
			return nil
		}
		if err := reconcileBoundWakePreparedProjectionAt(scope, recheck); err != nil {
			return err
		}
		if err := validateWakeLockStaleRemovalAt(dirfd, agentDir, recheck); err != nil {
			return err
		}
		prepared, preparedExists, preparedErr := readWakeGenerationFileSnapshotAt(
			dirfd, agentDir, wakePreparedFileName, "wake prepared marker",
		)
		removal := removeWakeLockIfUnchangedGuardedAtOutcome(
			scope,
			recheck,
			wakeLockRemoval{unlink: scope.unlinkWakeLockForCleanup},
		)
		committed, err := removal.Committed, removal.Err
		if committed {
			lock.Removed = true
			if preparedErr != nil {
				err = errors.Join(err, fmt.Errorf("removed the stale wake lock but kept %s: %w", wakePreparedFileName, preparedErr))
			} else if preparedExists {
				err = errors.Join(err, removePreparedMarkerOfStaleWakeAt(scope, recheck, prepared))
			}
			err = errors.Join(err, cleanupGenericWakeRepairFloorAt(
				dirfd,
				agentDir,
				recheck,
				wakeLockAcquireOptions{},
			))
		}
		if err != nil {
			return err
		}
		lock.Status = "fixed"
		return nil
	})
}

// removePreparedMarkerOfStaleWakeAt removes the prepared marker that the wake of
// a removed stale lock wrote. The proof for that lock is the only authority for
// the marker, so a marker of another generation or target stays.
func removePreparedMarkerOfStaleWakeAt(
	scope *wakeMutationScope,
	stale wakeLockInspection,
	prepared wakeGenerationFileSnapshot,
) error {
	if !wakeLockStaleFromProcessExamination(stale) ||
		prepared.Marker.Generation != stale.Lock.Generation ||
		prepared.Marker.TargetDigest != stale.Lock.TargetDigest {
		return nil
	}
	dirfd, agentDir, err := scope.location()
	if err != nil {
		return err
	}
	if inspectWakeLockAt(dirfd, agentDir, stale.Root, stale.Agent).Exists {
		return nil
	}
	if _, err := removeWakeGenerationFileIfSnapshotMatchesAt(
		scope, wakePreparedFileName, "wake prepared marker", prepared,
	); err != nil {
		return fmt.Errorf("remove the prepared marker of the stale wake: %w", err)
	}
	if err := reconcileWakeStateAfterLegacyMutationAt(scope, stale.Root, stale.Agent); err != nil &&
		!continueAfterWakeStateProjectionError(err) {
		return fmt.Errorf("refresh wake state after the stale wake: %w", err)
	}
	return nil
}
