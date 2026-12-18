//go:build darwin || linux

package cli

import (
	"errors"
	"fmt"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// cleanupClosedStartupSignals runs only after CloseLayout proves every seat
// vacant. A failed cleanup is reported without reversing the completed close.
func cleanupClosedStartupSignals(root string, targets []launch.LayoutCloseTarget) error {
	var errs []error
	for _, target := range targets {
		marker, held, err := currentStartupDialogMarker(root, target.Handle)
		if err != nil {
			errs = append(errs, fmt.Errorf("read %s Startup marker: %w", target.Handle, err))
			continue
		}
		if !held {
			continue
		}
		if err := removeStartupSignalFilesForMarker(target.Handle, marker); err != nil {
			errs = append(errs, fmt.Errorf("remove %s startup signals: %w", target.Handle, err))
		}
		if err := syncStartupDialogMarkerState(root, target.Handle, wakeDialogMarker{}, false); err != nil {
			errs = append(errs, fmt.Errorf("remove %s Startup marker: %w", target.Handle, err))
		}
	}
	return errors.Join(errs...)
}
