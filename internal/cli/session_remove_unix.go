//go:build darwin || linux

package cli

import (
	"errors"

	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/wakelock"
)

func sessionRemoveWakeHolder(inspection wakeLockInspection) (launch.HolderIdentity, bool, error) {
	if !inspection.Exists || !wakeLockHasOwnerMarkers(inspection) {
		return launch.HolderIdentity{}, false, nil
	}
	if classifyPersistedWakeClaim(inspection) != wakeClaimAuthoritative {
		return launch.HolderIdentity{}, false, errors.New("owner-bound wake is not authoritative")
	}
	owner := inspection.Lock.Owner
	if owner == nil && inspection.Lock.ResumeSchema == wakelock.ResumeSchemaV2 {
		owner = inspection.Lock.ResumeOwner
	}
	if owner == nil {
		return launch.HolderIdentity{}, false, errors.New("owner-bound wake has no process owner")
	}
	if err := wakelock.ValidateAuthoritativeOwner(*owner); err != nil {
		return launch.HolderIdentity{}, false, err
	}
	return launch.LocalHolder(owner.PID, owner.ProcessStart, owner.BootID), true, nil
}
