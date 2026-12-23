package launch

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// InspectClosedResidue checks the host-local records left after the last
// managed seat closed. It proves only that those records are settled; callers
// must separately check for live queue writers. Active launch state never
// qualifies, including state whose recorded process has since exited.
func InspectClosedResidue(root *fsq.DeliveryRoot) error {
	if root == nil {
		return errors.New("missing pinned session root")
	}
	for _, name := range []string{bindingFilename, journalFilename} {
		if _, err := root.Lstat(filepath.Join(bindingDirectory, name)); err == nil {
			return fmt.Errorf("meta/launch/%s is still present; run amq launch close", name)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	inspection, err := inspectLeaseLocked(root)
	if err != nil {
		return err
	}
	if inspection.State != LeaseMissing && inspection.State != LeaseStale {
		return fmt.Errorf("launch lease is not settled: %s", inspection.Evidence)
	}
	closeDir, err := closeStateDir(root)
	if errors.Is(err, os.ErrNotExist) {
		closeDir = nil
	} else if err != nil {
		return err
	}
	if closeDir != nil {
		if _, err := readLastClose(closeDir); err != nil && !errors.Is(err, os.ErrNotExist) {
			_ = closeDir.Close()
			return fmt.Errorf("meta/launch/last-close.json: %w", err)
		}
		if err := closeDir.Close(); err != nil {
			return err
		}
	}
	for _, dir := range []string{conversationDir, executionDirectory, filepath.Join(bindingDirectory, handleLockDir)} {
		entries, err := root.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if entry.IsDir() {
				return fmt.Errorf("unexpected directory in %s: %s", dir, entry.Name())
			}
			handle, ok := strings.CutSuffix(entry.Name(), ".json")
			lock := false
			if !ok {
				handle, lock = strings.CutSuffix(entry.Name(), ".lock")
			}
			if !ok && !lock || fsq.ValidateHandle(handle) != nil || dir != filepath.Join(bindingDirectory, handleLockDir) && lock || dir == filepath.Join(bindingDirectory, handleLockDir) && !lock {
				return fmt.Errorf("unexpected launch residue %s/%s", dir, entry.Name())
			}
			if lock {
				file, info, err := root.OpenRegularNoFollow(filepath.Join(dir, entry.Name()))
				if err != nil {
					return err
				}
				if info.Size() != 0 {
					_ = file.Close()
					return fmt.Errorf("launch handle lock %s is not empty", handle)
				}
				if err := file.Close(); err != nil {
					return err
				}
				continue
			}
			if dir == conversationDir {
				if _, err := LoadConversation(root, handle); err != nil {
					return fmt.Errorf("%s/%s: %w", dir, entry.Name(), err)
				}
				continue
			}
			ticket, err := LoadExecutionTicket(root, handle)
			if err != nil {
				return fmt.Errorf("%s/%s: %w", dir, entry.Name(), err)
			}
			if ticket.RecoveryAttempt != nil || ticket.RecoveryIssue != nil {
				return fmt.Errorf("execution ticket for %s retains unfinished recovery", handle)
			}
			state, why := ticket.SeatProcessState()
			if state != LeaseMissing && state != LeaseStale {
				return fmt.Errorf("execution ticket for %s is not settled: %s", handle, why)
			}
		}
	}
	return nil
}
