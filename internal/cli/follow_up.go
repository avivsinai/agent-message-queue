package cli

import (
	"os"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/followup"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
)

// promoteFollowUps delivers me's due follow-up notices before a command
// reads the inbox. A failure is a warning and never changes the command's
// outcome; the timers stay for the next pass.
func promoteFollowUps(root *fsq.DeliveryRoot, me string) {
	if err := promoteFollowUpsInRoot(root, me, time.Now()); err != nil {
		_ = writeStderr("warning: %v\n", err)
	}
}

// promoteFollowUpsAtPath is promoteFollowUps for a process that holds only
// the root path. A mailbox with no follow-ups directory costs one lstat.
// A closed zap gate skips the pass: the durable timer keeps the work pending.
func promoteFollowUpsAtPath(root, me string, now time.Time) error {
	if _, err := os.Lstat(fsq.AgentFollowUps(root, me)); os.IsNotExist(err) {
		return nil
	}
	admission, err := admitZapGate(root)
	if err != nil {
		// A closed gate skips the pass; the process keeps running.
		return nil
	}
	defer admission.Release()
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		return err
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		return err
	}
	defer func() { _ = deliveryRoot.Close() }()
	return promoteFollowUpsInRoot(deliveryRoot, me, now)
}

func promoteFollowUpsInRoot(root *fsq.DeliveryRoot, me string, now time.Time) error {
	return followup.PromoteWithDelivery(root, me, now, func(timer followup.Timer) (string, string) {
		if timer.TargetProject != "" || strings.Contains(timer.To, "/") || (timer.TargetSession != "" && timer.TargetSession != resolveSessionName(root.Base())) {
			return "", ""
		}
		return inspectWakeHolds(root.Base(), timer.To, now, senderHoldView).senderText(timer.To)
	}, instruction.DeliverToInbox)
}
