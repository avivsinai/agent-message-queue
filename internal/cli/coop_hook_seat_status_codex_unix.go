//go:build darwin || linux

package cli

import (
	"encoding/json"
	"os"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/presence"
)

func codexSeatStatusFence(thread string) string {
	return seatStatusFence("codex", thread)
}

// codexSeatStatusHostAllowed accepts activity only when the hook shell runs
// under the recorded provider. An ownerless wake lock instead proves the wake
// against the hook command's grandparent (the provider, when the hook runs
// through the provider's shell). The direct no-wake environment is only a
// fallback.
func codexSeatStatusHostAllowed(root, me string) bool {
	host := wakeDialogHookHost(os.Getppid())
	if host == nil {
		return false
	}
	inspection := inspectWakeLock(root, me)
	if inspection.Exists {
		if inspection.Status != wakeLockValid {
			return false
		}
		if owner := inspection.Lock.ResumeOwner; owner != nil {
			expected := launch.LocalHolder(owner.PID, owner.ProcessStart, owner.BootID)
			return launch.ProcessRunsUnder(host.PID, expected)
		}
		ancestors := wakeDialogAncestors()
		if len(ancestors) < 2 || ancestors[0] != *host {
			return false
		}
		return inspection.Lock.PID > 0 && launch.ProcessRunsUnder(inspection.Lock.PID, ancestors[1])
	}
	var owner seatHostOwner
	if json.Unmarshal([]byte(os.Getenv(envSeatHostOwner)), &owner) != nil || owner.Handle != me {
		return false
	}
	canonicalRoot, err := canonicalizeWakeRoot(root)
	if err != nil {
		return false
	}
	ownerRoot, err := canonicalizeWakeRoot(owner.Root)
	return err == nil && ownerRoot == canonicalRoot && launch.ProcessRunsUnder(host.PID, owner.Holder)
}

func writeCodexSeatStatus(root, me, thread, state string) error {
	if os.Getenv("AMQ_SEAT_STATUS") != "1" || !codexSeatStatusHostAllowed(root, me) {
		return nil
	}
	if info, err := os.Stat(fsq.AgentBase(root, me)); err != nil || !info.IsDir() {
		return nil
	}
	background := false
	_, err := presence.SetHookActivity(root, me, state, codexSeatStatusFence(thread), &background, state == "running")
	return err
}
