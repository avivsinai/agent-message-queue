package launch

import (
	"errors"
	"fmt"
	"io"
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
	for _, dir := range []string{conversationDir, executionDirectory, filepath.Join(bindingDirectory, handleLockDir), evidenceDirectory} {
		entries, err := root.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if entry.Type()&os.ModeSymlink != 0 {
				return fmt.Errorf("launch residue must not be a symlink: %s/%s", dir, entry.Name())
			}
			if entry.IsDir() {
				if dir == evidenceDirectory && entry.Name() == "by-handle" {
					if err := inspectClosedEvidenceHandles(root); err != nil {
						return err
					}
					continue
				}
				return fmt.Errorf("unexpected directory in %s: %s", dir, entry.Name())
			}
			if dir == evidenceDirectory {
				id, ok := strings.CutSuffix(entry.Name(), ".json")
				if !ok {
					return fmt.Errorf("unexpected evidence record %s", entry.Name())
				}
				if _, _, err := ReadEvidence(root, "sha256:"+id); err != nil {
					return fmt.Errorf("%s/%s: %w", dir, entry.Name(), err)
				}
				continue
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
			if ticket.RecoveryAttempt != nil {
				return fmt.Errorf("execution ticket for %s retains unfinished recovery", handle)
			}
			state, why := ticket.SeatProcessState()
			if state != LeaseMissing && state != LeaseStale {
				return fmt.Errorf("execution ticket for %s is not settled: %s", handle, why)
			}
		}
	}
	return inspectClosedLaunchFiles(root)
}

func inspectClosedEvidenceHandles(root *fsq.DeliveryRoot) error {
	dir := filepath.Join(evidenceDirectory, "by-handle")
	entries, err := root.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || fsq.ValidateHandle(entry.Name()) != nil {
			return fmt.Errorf("unexpected evidence index %s/%s", dir, entry.Name())
		}
		names, err := root.ReadDir(filepath.Join(dir, entry.Name()))
		if err != nil {
			return err
		}
		for _, name := range names {
			if name.IsDir() || name.Type()&os.ModeSymlink != 0 {
				return fmt.Errorf("unexpected evidence index %s/%s/%s", dir, entry.Name(), name.Name())
			}
			if name.Name() != ".complete" && !validDigest("sha256:"+name.Name()) {
				return fmt.Errorf("unexpected evidence index %s/%s/%s", dir, entry.Name(), name.Name())
			}
			file, info, err := root.OpenRegularNoFollow(filepath.Join(dir, entry.Name(), name.Name()))
			if err != nil {
				return err
			}
			if info.Size() != 0 || info.Mode().Perm() != 0o600 || !fsq.SingleLink(info) {
				_ = file.Close()
				return fmt.Errorf("evidence index %s/%s is not an empty 0600 file", entry.Name(), name.Name())
			}
			if err := file.Close(); err != nil {
				return err
			}
		}
	}
	return nil
}

func inspectClosedLaunchFiles(root *fsq.DeliveryRoot) error {
	entries, err := root.ReadDir(bindingDirectory)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("unexpected launch residue %s/%s", bindingDirectory, name)
		}
		if entry.IsDir() {
			switch name {
			case filepath.Base(conversationDir), filepath.Base(executionDirectory), handleLockDir, "evidence":
			default:
				return fmt.Errorf("unexpected launch directory %s/%s", bindingDirectory, name)
			}
			continue
		}
		switch name {
		case lastCloseFilename, leaseFilename, "lease.lock", "native-adoption.lock":
		case declaredFactFilename:
			if err := checkDeclaredFact(root); err != nil {
				return err
			}
		default:
			if session, ok := strings.CutSuffix(strings.TrimPrefix(name, "declared-"), ".json"); ok && len(session) == 24 && strings.Trim(session, "0123456789abcdef") == "" {
				data, err := readRecordLimit(root, filepath.Join(bindingDirectory, name), maxDeclaredFactBytes)
				if err != nil {
					return err
				}
				var fact declaredFact
				if err := decodeStrict(data, &fact); err != nil {
					return err
				}
				if fact.Version != declaredFactVersion || fsq.ValidateHandle(fact.Team) != nil {
					return fmt.Errorf("declared team reservation %s is invalid", session)
				}
				if DeclaredReservationPath(fact.Team) != filepath.Join(bindingDirectory, name) {
					return fmt.Errorf("declared team reservation %s does not match its team", name)
				}
				if err := CheckDeclaredReservation(root, fact.Team); err != nil {
					return err
				}
				continue
			}
			hash, ok := strings.CutSuffix(strings.TrimPrefix(name, "create-"), ".lock")
			if !ok || len(hash) != 24 || strings.Trim(hash, "0123456789abcdef") != "" {
				return fmt.Errorf("unexpected launch residue %s/%s", bindingDirectory, name)
			}
			if err := emptyRetainedFile(root, filepath.Join(bindingDirectory, name)); err != nil {
				return fmt.Errorf("session creation lock %s: %w", name, err)
			}
			continue
		}
		if _, err := root.Lstat(filepath.Join(bindingDirectory, name)); err != nil {
			return err
		}
	}
	return nil
}

func readRecordLimit(root *fsq.DeliveryRoot, path string, limit int64) ([]byte, error) {
	file, info, err := root.OpenRegularNoFollow(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	if info.Mode().Perm() != 0o600 || info.Size() > limit || !fsq.SingleLink(info) {
		return nil, errors.New("invalid retained record size, links or permissions")
	}
	return io.ReadAll(io.LimitReader(file, limit+1))
}

func emptyRetainedFile(root *fsq.DeliveryRoot, path string) error {
	file, info, err := root.OpenRegularNoFollow(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	if info.Size() != 0 || !fsq.SingleLink(info) {
		return errors.New("retained lock is not an empty single-link regular file")
	}
	return nil
}
