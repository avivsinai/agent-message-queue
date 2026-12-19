package instruction

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// CaptureThread names the owner-evidence thread shared by linked records.
// It does not imply classification, approval, or permission to execute.
const CaptureThread = "owner-instructions"

var errOwnerEvidenceLockBusy = errors.New("owner-evidence lock is busy")

// WithOwnerEvidenceLock serializes commits that can create or destroy owner
// evidence. Lifecycle references protecting raw evidence must be committed
// under this same lock. It grants no capture, promotion, or execution authority.
// Lock acquisition has a bounded wait; the callback runs only after acquisition.
func WithOwnerEvidenceLock(root *fsq.DeliveryRoot, commit func() error) error {
	return withOwnerEvidenceLock(root, 750*time.Millisecond, commit)
}

// withOwnerEvidenceImportLock shares the native evidence lock without
// ingesting staged terminal captures. Import advances reader generations but
// must not turn unrelated staged input into a native owner record.
func withOwnerEvidenceImportLock(root *fsq.DeliveryRoot, commit func() error) error {
	return withOwnerEvidenceLockMode(root, 750*time.Millisecond, ownerEvidenceImport, func() error {
		if err := advanceOwnerEvidenceGeneration(root); err != nil {
			return err
		}
		return commit()
	})
}

type ownerEvidenceGenerationState struct {
	Writes uint64
	Plan   uint64
}

func readOwnerEvidenceGenerations(root *fsq.DeliveryRoot) (ownerEvidenceGenerationState, error) {
	data, err := root.ReadRegularNoFollow("agents/" + thread.HumanHandle + "/" + fsq.OwnerEvidenceGenerationFile)
	if errors.Is(err, os.ErrNotExist) {
		return ownerEvidenceGenerationState{}, nil
	}
	if err != nil {
		return ownerEvidenceGenerationState{}, err
	}
	fields := strings.Fields(string(data))
	if len(fields) == 1 {
		legacy, err := strconv.ParseUint(fields[0], 10, 64)
		return ownerEvidenceGenerationState{Writes: legacy, Plan: legacy}, err
	}
	if len(fields) != 2 {
		return ownerEvidenceGenerationState{}, errors.New("owner-evidence generation is malformed")
	}
	writes, err := strconv.ParseUint(fields[0], 10, 64)
	if err != nil {
		return ownerEvidenceGenerationState{}, err
	}
	plan, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		return ownerEvidenceGenerationState{}, err
	}
	return ownerEvidenceGenerationState{Writes: writes, Plan: plan}, nil
}

func ownerEvidencePlanGeneration(root *fsq.DeliveryRoot) (uint64, error) {
	state, err := readOwnerEvidenceGenerations(root)
	return state.Plan, err
}

func advanceOwnerEvidenceGenerations(root *fsq.DeliveryRoot, plan bool) error {
	state, err := readOwnerEvidenceGenerations(root)
	if err != nil {
		return err
	}
	if state.Writes == ^uint64(0) || plan && state.Plan == ^uint64(0) {
		return errors.New("owner-evidence generation is exhausted")
	}
	state.Writes++
	if plan {
		state.Plan++
	}
	data := []byte(fmt.Sprintf("%d %d\n", state.Writes, state.Plan))
	// No prune plan survives a process crash, so this live coordination value
	// needs atomic replacement but not the fsync cost of an evidence decision.
	return root.WriteHeartbeatFile("agents/"+thread.HumanHandle, fsq.OwnerEvidenceGenerationFile, data, 0o600)
}

func advanceCaptureGeneration(root *fsq.DeliveryRoot) error {
	return advanceOwnerEvidenceGenerations(root, false)
}

func advanceOwnerEvidenceGeneration(root *fsq.DeliveryRoot) error {
	return advanceOwnerEvidenceGenerations(root, true)
}

type ownerEvidenceLockMode int

const (
	ownerEvidenceRead ownerEvidenceLockMode = iota
	ownerEvidenceCapture
	ownerEvidenceWrite
	ownerEvidenceCleanup
	ownerEvidenceImport
)

func withOwnerEvidenceLock(root *fsq.DeliveryRoot, wait time.Duration, commit func() error) error {
	return withOwnerEvidenceLockMode(root, wait, ownerEvidenceWrite, commit)
}

func withOwnerEvidenceCaptureLock(root *fsq.DeliveryRoot, wait time.Duration, commit func() error) error {
	return withOwnerEvidenceLockMode(root, wait, ownerEvidenceCapture, commit)
}

func withOwnerEvidenceReadLock(root *fsq.DeliveryRoot, wait time.Duration, commit func() error) error {
	return withOwnerEvidenceLockMode(root, wait, ownerEvidenceRead, commit)
}

func withOwnerEvidenceCleanupLock(root *fsq.DeliveryRoot, commit func() error) error {
	return withOwnerEvidenceLockMode(root, captureLockWait, ownerEvidenceCleanup, commit)
}

func withOwnerEvidenceLockMode(root *fsq.DeliveryRoot, wait time.Duration, mode ownerEvidenceLockMode, commit func() error) error {
	if err := root.EnsureAgentDirs(thread.HumanHandle); err != nil {
		return err
	}
	lockName := fsq.OwnerEvidenceCaptureLock
	if mode == ownerEvidenceCleanup {
		lockName = fsq.OwnerEvidenceCleanupLock
	}
	f, err := root.OpenLockFile("agents/"+thread.HumanHandle, lockName, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	deadline := time.Now().Add(wait)
	for {
		locked, err := lock.TryLock(f)
		if err != nil {
			return err
		}
		if locked {
			break
		}
		if !time.Now().Before(deadline) {
			return errOwnerEvidenceLockBusy
		}
		time.Sleep(20 * time.Millisecond)
	}
	defer func() { _ = lock.Unlock(f) }()
	switch mode {
	case ownerEvidenceWrite:
		if err := advanceOwnerEvidenceGeneration(root); err != nil {
			return err
		}
	case ownerEvidenceCapture:
		if err := advanceCaptureGeneration(root); err != nil {
			return err
		}
	}
	if mode == ownerEvidenceCapture || mode == ownerEvidenceWrite {
		ingestStagedCaptures(root)
	}
	return commit()
}

func ownerEvidenceCleanupActive(root *fsq.DeliveryRoot) (bool, error) {
	f, err := root.OpenLockFile("agents/"+thread.HumanHandle, fsq.OwnerEvidenceCleanupLock, 0o600)
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	locked, err := lock.TryLock(f)
	if err != nil || !locked {
		return !locked, err
	}
	if err := lock.Unlock(f); err != nil {
		return false, err
	}
	return false, nil
}
