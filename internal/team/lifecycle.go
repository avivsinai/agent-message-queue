package team

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

// readNamedRecord reads only the selected team's record. Other record errors
// must not affect this session. Its filename must agree with the record name.
func readNamedRecord(root *fsq.DeliveryRoot, name string) (Record, error) {
	layer, teams, err := openTeamDirs(root, false)
	if err != nil {
		return Record{}, err
	}
	defer func() { _ = layer.Close() }()
	defer func() { _ = teams.Close() }()
	record, err := readRecord(teams, name+".json")
	if err != nil {
		return Record{}, err
	}
	if record.Name != name {
		return Record{}, fmt.Errorf("%w: file name does not match record name", ErrRecordUnreadable)
	}
	return record, nil
}

// ReadRecord reads one named record without creating or repairing files.
func ReadRecord(rootPath, name string) (Record, error) {
	if err := validName(name); err != nil {
		return Record{}, err
	}
	root, err := openBaseRoot(rootPath)
	if err != nil {
		return Record{}, err
	}
	defer func() { _ = root.Close() }()
	if _, err := root.ReadRegularNoFollow("meta/config.json"); err != nil {
		return Record{}, fmt.Errorf("team root is not initialized: %w", err)
	}
	return readNamedRecord(root, name)
}

// CheckLaunchAllowed refuses declared sessions before a launch caller creates
// a worktree, reserves an action, or starts a harness. An intended profile base
// may not exist yet, which is safe because it cannot contain a declared record.
// The caller still owns project/base authorization and session-root routing.
func CheckLaunchAllowed(rootPath, session string) error {
	if err := fsq.ValidateHandle(session); err != nil {
		return err
	}
	// A symlinked session root keeps the real child's record and reservation.
	if real, err := filepath.EvalSymlinks(filepath.Join(rootPath, session)); err == nil && fsq.ValidateHandle(filepath.Base(real)) == nil {
		rootPath, session = filepath.Dir(real), filepath.Base(real)
	}
	root, err := openQueueRoot(rootPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	record, err := readNamedRecord(root, session)
	if err == nil {
		if record.Origin == OriginDeclared {
			// SHORTCUT: this record model has no new launch generation.
			// Add one before reusing even a closed declared session.
			if record.State == "closed" {
				return fmt.Errorf("session %s has a closed declared team record; launch into a new session", session)
			}
			return fmt.Errorf("session %s has a declared team record; close it with amq team close %s or launch into a new session", session, session)
		}
		return launch.CheckDeclaredReservation(root, session)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return launch.CheckDeclaredReservation(root, session)
	}
	return fmt.Errorf("cannot verify the team record for session %s: %w", session, err)
}

type declaredSessionLease struct {
	root  *fsq.DeliveryRoot
	lease *launch.Lease
}

func (l *declaredSessionLease) close() error {
	return errors.Join(l.lease.Release(), l.root.Close())
}

func acquireDeclaredSessionLease(root *fsq.DeliveryRoot, session string) (*declaredSessionLease, error) {
	child, err := root.OpenDirectChild(session)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("declared team session %s: %w", session, err)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: cannot inspect session %s: %v", ErrLaunchBindingExists, session, err)
	}
	lease, err := launch.AcquireDeclarationLease(child, "")
	if err != nil {
		_ = child.Close()
		var held *launch.LeaseHeldError
		if errors.As(err, &held) {
			return nil, fmt.Errorf("%w: a launch is in progress for %s", ErrLaunchBindingExists, session)
		}
		return nil, fmt.Errorf("%w: cannot acquire the launch lease for %s: %v", ErrLaunchBindingExists, session, err)
	}
	return &declaredSessionLease{root: child, lease: lease}, nil
}

// lockDeclaredLaunch serializes declaration with every managed launch writer.
// The lease remains held through recovery validation and record publication.
func lockDeclaredLaunch(root *fsq.DeliveryRoot, session string) (*declaredSessionLease, error) {
	locked, err := acquireDeclaredSessionLease(root, session)
	if err != nil {
		return nil, err
	}
	if err := checkDeclaredLaunchBinding(locked.root, session); err != nil {
		return nil, errors.Join(err, locked.close())
	}
	if err := launch.CheckDeclarationRecovery(locked.root, locked.lease, session); err != nil {
		return nil, errors.Join(fmt.Errorf("%w: %v", ErrLaunchBindingExists, err), locked.close())
	}
	return locked, nil
}

// checkDeclaredLaunchBinding refuses to declare over managed launch state.
// Only a validated binding gets a close remedy; other state has no proven exit.
func checkDeclaredLaunchBinding(root *fsq.DeliveryRoot, session string) error {
	binding, err := launch.LoadBinding(root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("%w: session %s has launch binding state that no close command can resolve; declare the fleet in a new session", ErrLaunchBindingExists, session)
	}
	if !binding.Closable() {
		return fmt.Errorf("%w: session %s has a launch binding that amq launch close cannot retire; declare the fleet in a new session", ErrLaunchBindingExists, session)
	}
	return fmt.Errorf("%w: session %s has a validated launch binding; run amq launch close --session %s before declaring the team", ErrLaunchBindingExists, session, session)
}

// ErrRecordConflict preserves a record whose lifecycle identity changed.
var ErrRecordConflict = errors.New("team record lifecycle conflict")

// Transition changes only lifecycle fields under the records lock. Unknown
// schema-1 fields survive so newer producers do not lose data on a rewrite.
func Transition(rootPath, name, want, subjectDigest string, now time.Time) (Record, error) {
	if err := validName(name); err != nil {
		return Record{}, err
	}
	if want != "open" && want != "closed" {
		return Record{}, fmt.Errorf("%w: invalid transition to %s", ErrRecordConflict, want)
	}
	if now.IsZero() {
		return Record{}, errors.New("team lifecycle time is required")
	}
	root, err := openBaseRoot(rootPath)
	if err != nil {
		return Record{}, err
	}
	defer func() { _ = root.Close() }()
	if _, err := root.ReadRegularNoFollow("meta/config.json"); err != nil {
		return Record{}, fmt.Errorf("team root is not initialized: %w", err)
	}
	layer, teams, err := openTeamDirs(root, false)
	if err != nil {
		return Record{}, err
	}
	defer func() { _ = layer.Close() }()
	defer func() { _ = teams.Close() }()
	var updated Record
	err = withRecordsLock(teams, func() error {
		stored, raw, err := readRecordRaw(teams, name+".json")
		if err != nil {
			return err
		}
		if stored.Origin == OriginLaunched {
			if err := launchapi.ValidateDigest(subjectDigest); err != nil {
				return fmt.Errorf("%w: invalid launch subject", ErrRecordConflict)
			}
		}
		if stored.Name != name || stored.SubjectDigest != subjectDigest {
			return fmt.Errorf("%w: team %s identity changed", ErrRecordConflict, name)
		}
		if stored.State == want {
			updated = stored
			return nil
		}
		updated = stored
		updated.State = want
		var document map[string]json.RawMessage
		if err := json.Unmarshal(raw, &document); err != nil {
			return err
		}
		document["state"], _ = json.Marshal(want)
		if want == "closed" {
			updated.ClosedUTC = now.UTC().Truncate(time.Second).Format(time.RFC3339)
			document["closed_utc"], _ = json.Marshal(updated.ClosedUTC)
		} else {
			updated.ClosedUTC = ""
			delete(document, "closed_utc")
		}
		if err := updated.validate(); err != nil {
			return fmt.Errorf("invalid team record: %w", err)
		}
		if err := updated.validateCurrentModels(); err != nil {
			return fmt.Errorf("invalid team record: %w", err)
		}
		data, err := json.MarshalIndent(document, "", "  ")
		if err != nil {
			return err
		}
		if len(data)+1 > maxRecordBytes {
			return errors.New("team record exceeds 256 KiB")
		}
		_, err = teams.WriteFileAtomic(".", name+".json", append(data, '\n'), 0o600)
		return err
	})
	if err != nil {
		return Record{}, err
	}
	return updated, nil
}

// CloseDeclaredRecord closes only an unconfirmed declaration. It does not
// touch harnesses or launch state, and never changes its model history.
func CloseDeclaredRecord(rootPath, session string) (Record, error) {
	if err := validName(session); err != nil {
		return Record{}, err
	}
	root, err := openBaseRoot(rootPath)
	if err != nil {
		return Record{}, err
	}
	defer func() { _ = root.Close() }()
	if _, err := root.ReadRegularNoFollow("meta/config.json"); err != nil {
		return Record{}, fmt.Errorf("team root is not initialized: %w", err)
	}
	record, err := readNamedRecord(root, session)
	if err != nil {
		return Record{}, err
	}
	if record.Origin != OriginDeclared {
		return Record{}, fmt.Errorf("this team was launched; use amq launch close --session %s", session)
	}
	if record.State == "closed" {
		return record, nil
	}
	record.State = "closed"
	record.ClosedUTC = modelHistoryClock().UTC().Format(time.RFC3339)
	return record, writeRecord(root, record)
}
