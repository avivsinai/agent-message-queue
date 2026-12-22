package fsq

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// Owner lock and generation file names live under agents/user/ and are
// shared between their writers and the zap scanner.
const (
	OwnerEvidenceCaptureLock        = ".instruction-capture.lock"
	OwnerEvidenceCleanupLock        = ".instruction-cleanup.lock"
	OwnerEvidenceGenerationFile     = ".instruction-capture-generation"
	StandingOrderNoticeDeliveryLock = ".standing-order-notice-delivery.lock"
)

// withOwnerEvidenceRetryLock keeps the FSQ retry primitive safe for direct
// callers. Retries are rare, so any ref conservatively joins the evidence plan
// domain; the bus layer cannot resolve instruction evidence without a cycle.
func withOwnerEvidenceRetryLock(root *DeliveryRoot, write func() error) error {
	file, err := root.OpenLockFile("agents/user", OwnerEvidenceCaptureLock, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	deadline := time.Now().Add(750 * time.Millisecond)
	for {
		held, err := lock.TryLock(file)
		if err != nil {
			return err
		}
		if held {
			break
		}
		if !time.Now().Before(deadline) {
			return errors.New("owner-evidence lock is busy")
		}
		time.Sleep(20 * time.Millisecond)
	}
	defer func() { _ = lock.Unlock(file) }()
	if err := advanceOwnerEvidenceRetryGeneration(root); err != nil {
		return err
	}
	return write()
}

func advanceOwnerEvidenceRetryGeneration(root *DeliveryRoot) error {
	const path = "agents/user/" + OwnerEvidenceGenerationFile
	var writes, plan uint64
	data, err := root.ReadRegularNoFollow(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	fields := strings.Fields(string(data))
	switch len(fields) {
	case 0:
	case 1:
		writes, err = strconv.ParseUint(fields[0], 10, 64)
		plan = writes
	case 2:
		writes, err = strconv.ParseUint(fields[0], 10, 64)
		if err == nil {
			plan, err = strconv.ParseUint(fields[1], 10, 64)
		}
	default:
		return errors.New("owner-evidence generation is malformed")
	}
	if err != nil {
		return err
	}
	if writes == ^uint64(0) || plan == ^uint64(0) {
		return errors.New("owner-evidence generation is exhausted")
	}
	next := []byte(fmt.Sprintf("%d %d\n", writes+1, plan+1))
	return root.WriteHeartbeatFile("agents/user", OwnerEvidenceGenerationFile, next, 0o600)
}
