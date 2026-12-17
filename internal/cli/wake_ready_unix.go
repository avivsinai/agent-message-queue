//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const wakeReadySchema = 1

type wakeReady struct {
	Schema       int    `json:"schema"`
	Generation   string `json:"generation"`
	TargetDigest string `json:"target_digest,omitempty"`
}

func writeWakeReadyFileAgainstOwnerInDir(
	agentDir *wakeAgentDir,
	root string,
	me string,
	path string,
	expected wakeLockInspection,
	requestedOwner *wakeOwner,
) error {
	// No readiness path means no supervising parent is waiting on the
	// handshake — a bare `amq wake` rather than a repair child or a
	// `coop exec` launch. Publishing is then a no-op, and this is the one
	// place every caller passes through, so the rule cannot be bypassed by
	// entering with an already-open agent directory capability.
	if path == "" {
		return nil
	}
	if agentDir == nil {
		return fmt.Errorf("wake agent directory capability is missing")
	}
	return withWakeLifecycleGuardInDir(agentDir, wakeGuardWait, func(dirfd int) error {
		current := inspectWakeLockAt(dirfd, agentDir, root, me)
		if !sameWakeLockGeneration(expected, current) {
			return fmt.Errorf("wake lock generation changed before readiness publication")
		}
		ready := wakeReady{
			Schema:       wakeReadySchema,
			Generation:   current.Lock.Generation,
			TargetDigest: current.Lock.TargetDigest,
		}
		if err := validateWakeReadyLockAndTargetForInspectionAt(dirfd, agentDir, root, me, current, ready); err != nil {
			return err
		}
		if err := validateRequestedWakeOwnerForReadiness(current, requestedOwner); err != nil {
			return err
		}
		return writeWakeGenerationFile(path, "wake ready file", ready)
	})
}

func writeWakeGenerationFile(path, label string, marker wakeReady) error {
	data, err := json.Marshal(marker)
	if err != nil {
		return fmt.Errorf("marshal %s: %w", label, err)
	}
	return writeWakeMetadataFile(path, append(data, '\n'), label)
}

type wakeReadyPublication struct {
	dir      *wakeAgentDir
	name     string
	snapshot wakeGenerationFileSnapshot
}

var beforeWakeReadyCleanupUnlink = func() {}
var afterWakeReadyPublicationWrite = func() {}

func publishWakeReadyFile(path string, marker wakeReady) (*wakeReadyPublication, error) {
	parent, err := openWakeDirectory(filepath.Dir(path), "wake ready parent directory")
	if err != nil {
		return nil, err
	}
	name := filepath.Base(path)
	var snapshot wakeGenerationFileSnapshot
	err = parent.withFD(func(dirfd int) error {
		var err error
		snapshot, err = writeWakeReadyGenerationFileAtWithSnapshot(
			dirfd,
			name,
			"wake ready file",
			marker,
		)
		if err != nil {
			return err
		}
		afterWakeReadyPublicationWrite()
		installed, exists, err := readWakeGenerationFileSnapshotAt(
			dirfd,
			parent,
			name,
			"wake ready file",
		)
		if err != nil {
			return fmt.Errorf("validate installed wake ready file: %w", err)
		}
		if !exists {
			return fmt.Errorf("installed wake ready file disappeared during publication")
		}
		if !os.SameFile(snapshot.FileInfo, installed.FileInfo) ||
			!bytes.Equal(snapshot.Raw, installed.Raw) ||
			snapshot.Marker != installed.Marker {
			return fmt.Errorf("installed wake ready file changed during publication; preserving it")
		}
		snapshot = installed
		return nil
	})
	publication := &wakeReadyPublication{
		dir:      parent,
		name:     name,
		snapshot: snapshot,
	}
	if err != nil {
		var cleanupErr error
		if snapshot.FileInfo != nil {
			cleanupErr = publication.removeIfUnchanged()
		}
		closeErr := publication.Close()
		return nil, errors.Join(err, cleanupErr, closeErr)
	}
	return publication, nil
}

func (publication *wakeReadyPublication) Close() error {
	if publication == nil || publication.dir == nil {
		return nil
	}
	err := publication.dir.Close()
	publication.dir = nil
	return err
}

func (publication *wakeReadyPublication) removeIfUnchanged() error {
	if publication == nil || publication.dir == nil {
		return nil
	}
	beforeWakeReadyCleanupUnlink()
	return publication.dir.withFD(func(dirfd int) error {
		_, err := removeWakeReadyGenerationFileIfSnapshotMatchesAt(
			dirfd,
			publication.dir,
			publication.name,
			"wake ready file",
			publication.snapshot,
		)
		return err
	})
}

func readWakeReadyFile(path string) (wakeReady, bool, error) {
	return readWakeGenerationFile(path, "wake ready file")
}

func readWakeGenerationFile(path, label string) (wakeReady, bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return wakeReady{}, false, nil
		}
		return wakeReady{}, false, fmt.Errorf("stat %s: %w", label, err)
	}
	if err := validateWakeGenerationFile(path, label, info); err != nil {
		return wakeReady{}, true, err
	}
	file, err := openWakeMetadataFile(path)
	if err != nil {
		return wakeReady{}, true, fmt.Errorf("open %s: %w", label, err)
	}
	defer func() { _ = file.Close() }()
	openedInfo, err := file.Stat()
	if err != nil {
		return wakeReady{}, true, fmt.Errorf("stat opened %s: %w", label, err)
	}
	if err := validateWakeGenerationFile(path, label, openedInfo); err != nil {
		return wakeReady{}, true, err
	}
	if !os.SameFile(info, openedInfo) {
		return wakeReady{}, true, newWakeSnapshotReadChangedError(
			fmt.Errorf("%s %s changed while opening", label, path),
		)
	}
	data, err := readWakeMetadata(file, label, path)
	if err != nil {
		return wakeReady{}, true, err
	}
	var ready wakeReady
	if err := json.Unmarshal(data, &ready); err != nil {
		return wakeReady{}, true, fmt.Errorf("legacy %s refused", label)
	}
	if ready.Schema != wakeReadySchema || ready.Generation == "" {
		return wakeReady{}, true, fmt.Errorf("legacy %s refused", label)
	}
	return ready, true, nil
}

func validateWakeGenerationFile(path, label string, info os.FileInfo) error {
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s %s must not be a symlink", label, path)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s %s must be a regular file", label, path)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		return fmt.Errorf("%s %s mode is %o, want 0600", label, path, got)
	}
	return validateWakeTargetPathOwnership(label, path, info)
}

func validateWakeReadyLockAndSelectedTarget(
	current wakeLockInspection,
	ready wakeReady,
	target wakeTarget,
	targetExists bool,
) error {
	if err := validateWakeReadyAgainstLock(current, ready); err != nil {
		return err
	}
	if current.Lock.TargetDigest == "" {
		if targetExists {
			return fmt.Errorf("wake readiness target does not match current wake lock")
		}
		return nil
	}
	if !targetExists {
		return fmt.Errorf("wake readiness target is missing")
	}
	return validateWakeReadyTargetAndOwner(current, target)
}

func validateWakeReadyLockAndTargetForInspectionAt(
	dirfd int,
	agentDir *wakeAgentDir,
	root string,
	me string,
	current wakeLockInspection,
	ready wakeReady,
) error {
	selection, err := readWakeStateSelectionForInspectionAt(dirfd, agentDir, root, me, current)
	if err != nil {
		return err
	}
	return validateWakeReadyLockAndSelectedTarget(
		current,
		ready,
		selection.Target,
		selection.TargetPresent,
	)
}

func validateWakeReadyAgainstLock(current wakeLockInspection, ready wakeReady) error {
	confirmed := current.Status == wakeLockValid && current.IdentityConfirmed
	if !confirmed && !currentWakeLockMatches(current.Lock) {
		if current.Reason != "" {
			return fmt.Errorf("wake lock is not a confirmed valid wake during readiness validation: %s", current.Reason)
		}
		return fmt.Errorf("wake lock is not a confirmed valid wake during readiness validation")
	}
	if current.Lock.Generation == "" || ready.Generation != current.Lock.Generation {
		return fmt.Errorf("wake readiness generation does not match current wake lock")
	}
	if ready.TargetDigest != current.Lock.TargetDigest {
		return fmt.Errorf("wake readiness target does not match current wake lock")
	}
	return nil
}

func validateWakeReadyTargetAndOwner(current wakeLockInspection, target wakeTarget) error {
	if err := validateWakeTargetMatchesLock(current.Lock, target); err != nil {
		return err
	}
	if current.Lock.WakeMode == wakeOwnerWakeMode {
		observation, err := observeLiveWakeOwner(
			*current.Lock.Owner,
			"inspect persisted wake owner during readiness validation",
		)
		if err != nil {
			return err
		}
		if closeErr := observation.Close(); closeErr != nil {
			return fmt.Errorf("close persisted wake owner readiness observation: %w", closeErr)
		}
	}
	return nil
}

func validateRequestedWakeOwnerForReadiness(
	current wakeLockInspection,
	requestedOwner *wakeOwner,
) error {
	if requestedOwner == nil {
		return nil
	}
	if current.Lock.WakeMode == wakeOwnerWakeMode &&
		!sameWakeOwner(current.Lock.Owner, requestedOwner) {
		return fmt.Errorf("wake readiness owner does not match the requested owner")
	}
	observation, err := observeLiveWakeOwner(
		*requestedOwner,
		"inspect requested wake owner immediately before readiness",
	)
	if err != nil {
		return err
	}
	if closeErr := observation.Close(); closeErr != nil {
		return fmt.Errorf("close requested wake owner readiness observation: %w", closeErr)
	}
	return nil
}

func validateWakeReadyFileAgainstOwner(
	root string,
	me string,
	path string,
	requestedOwner *wakeOwner,
) (bool, error) {
	// A wake can still die immediately after this guarded validation; the local
	// process notifier has no durable liveness lease beyond the lock generation.
	agentDir, err := openExistingWakeAgentDir(root, me)
	if err != nil {
		return false, err
	}
	defer func() { _ = agentDir.Close() }()
	return validateWakeReadyFileAgainstOwnerInDir(
		agentDir,
		root,
		me,
		path,
		requestedOwner,
	)
}

func validateWakeReadyFileAgainstOwnerInDir(
	agentDir *wakeAgentDir,
	root string,
	me string,
	path string,
	requestedOwner *wakeOwner,
) (bool, error) {
	if agentDir == nil {
		return false, fmt.Errorf("wake agent directory capability is missing")
	}
	ready := false
	err := withWakeLifecycleGuardInDir(agentDir, wakeGuardWait, func(dirfd int) error {
		published, exists, err := readWakeReadyFile(path)
		if err != nil || !exists {
			return err
		}
		current := inspectWakeLockAt(dirfd, agentDir, root, me)
		if err := validateWakeReadyLockAndTargetForInspectionAt(dirfd, agentDir, root, me, current, published); err != nil {
			return err
		}
		if err := validateRequestedWakeOwnerForReadiness(current, requestedOwner); err != nil {
			return err
		}
		ready = true
		return nil
	})
	return ready, err
}

func wakeLive(ctx context.Context, root, handle string) (bool, string) {
	decision := inspectWakeCheckDecisionContext(ctx, root, handle)
	if decision.Wake.Live {
		if decision.Health.Status == wakeHealthUnresponsive {
			return false, "wake is unresponsive (" + decision.Health.Detail + ")"
		}
		return true, ""
	}
	if decision.Wake.Status != "" {
		return false, "wake is not live (" + decision.Wake.Status + ")"
	}
	return false, "wake is not live"
}
