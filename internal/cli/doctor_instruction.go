package cli

import (
	"fmt"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
)

func checkInstructionStagedCaptures(root string) doctorCheck {
	check := doctorCheck{Name: "Owner evidence staging"}
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		check.Status = "error"
		check.Message = fmt.Sprintf("inspect staged captures: %v", err)
		return check
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		check.Status = "error"
		check.Message = fmt.Sprintf("inspect staged captures: %v", err)
		return check
	}
	defer func() { _ = deliveryRoot.Close() }()
	count, err := instruction.CountStaleStagedCaptures(deliveryRoot, time.Now())
	if err != nil {
		check.Status = "error"
		check.Message = fmt.Sprintf("count staged captures: %v", err)
		return check
	}
	if count > 0 {
		check.Status = "warn"
		check.Message = fmt.Sprintf("%d staged owner message(s) wait to be taken in; AMQ does this when it records the next owner message; if the count stays, the original recording binding may no longer match or the file may be unreadable; the file is kept", count)
		return check
	}
	check.Status = "ok"
	check.Message = "no stale staged captures"
	return check
}

func checkInstructionPruneConflicts(root string) doctorCheck {
	check := doctorCheck{Name: "Owner evidence recovery"}
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		check.Status = "error"
		check.Message = fmt.Sprintf("inspect prune conflicts: %v", err)
		return check
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		check.Status = "error"
		check.Message = fmt.Sprintf("inspect prune conflicts: %v", err)
		return check
	}
	defer func() { _ = deliveryRoot.Close() }()
	count, err := instruction.CountPruneConflicts(deliveryRoot)
	if err != nil {
		check.Status = "error"
		check.Message = fmt.Sprintf("count prune conflicts: %v", err)
		return check
	}
	if count > 0 {
		check.Status = "warn"
		check.Message = fmt.Sprintf("%d retained owner-message conflict(s); see docs/owner-instructions.md#observe-an-owner-terminal", count)
		return check
	}
	check.Status = "ok"
	check.Message = "no retained prune conflicts"
	return check
}
