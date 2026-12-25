//go:build !darwin && !linux

package cli

import (
	"errors"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func sessionRemoveWakeHolder(inspection wakeLockInspection) (launch.HolderIdentity, bool, error) {
	if inspection.Exists && (wakeLockHasOwnerMarkers(inspection) || inspection.Lock.ResumeOwner != nil) {
		return launch.HolderIdentity{}, false, errors.New("owner-bound wake inspection is unsupported on this platform")
	}
	return launch.HolderIdentity{}, false, nil
}
