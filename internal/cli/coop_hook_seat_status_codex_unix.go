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

// codexSeatStatusHostAllowed accepts activity only for the exact provider
// chain. The direct no-wake environment is only a fallback.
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
		if recorded := inspection.Lock.ResumeOwner; recorded != nil {
			expected := launch.LocalHolder(recorded.PID, recorded.ProcessStart, recorded.BootID)
			_, allowed := codexSeatStatusHookOwner(host, &expected)
			return allowed
		}
		owner, allowed := codexSeatStatusHookOwner(host, nil)
		return allowed && inspection.Lock.PID > 0 && launch.ProcessRunsUnder(inspection.Lock.PID, owner)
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
	_, allowed := codexSeatStatusHookOwner(host, &owner.Holder)
	return err == nil && ownerRoot == canonicalRoot && allowed
}

func codexSeatStatusHookOwner(host *launch.HolderIdentity, expected *launch.HolderIdentity) (launch.HolderIdentity, bool) {
	ancestors := wakeDialogAncestors()
	if len(ancestors) < 2 || ancestors[0] != *host {
		return launch.HolderIdentity{}, false
	}
	if expected != nil && ancestors[1] != *expected {
		return launch.HolderIdentity{}, false
	}
	return ancestors[1], true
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
