//go:build darwin || linux

package cli

import (
	"encoding/json"
	"os"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// claudeSeatStatusHostAllowed binds a hook to the process that owns this
// seat. The wake lock is authoritative whenever it exists; the direct
// no-wake environment is only a fallback, never an override.
func claudeSeatStatusHostAllowed(root, me string, hostPID int) bool {
	host := wakeDialogHookHost(hostPID)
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
			return *host == expected
		}
		return inspection.Lock.PID > 0 && launch.ProcessRunsUnder(inspection.Lock.PID, *host)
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
	return err == nil && ownerRoot == canonicalRoot && *host == owner.Holder
}
