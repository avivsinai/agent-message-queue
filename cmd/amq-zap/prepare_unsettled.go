package main

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// refuseUnsettledParked refuses when any parked mailbox has a non-empty
// inbox/tmp or receipts-pending leaf. Those hold in-flight state the seal did
// not capture; installing over them would silently drop it.
func refuseUnsettledParked(b *fsq.DeliveryRoot) error {
	return walkSlot(b, "", func(rel string, dir bool) error {
		if dir {
			return nil
		}
		clean := filepath.ToSlash(rel)
		if strings.Contains(clean, "/inbox/tmp/") || strings.Contains(clean, "/receipts-pending/") {
			return fmt.Errorf("UNSETTLED_STATE: parked %q holds in-flight state; settle it before transfer", clean)
		}
		return nil
	})
}
