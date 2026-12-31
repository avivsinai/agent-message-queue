package team

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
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
			return fmt.Errorf("session %s has a declared team record; close it with %s or launch into a new session", session,
				boardcontract.Quote([]string{"amq", "team", "close", "--root", root.Base(), session}))
		}
		if record.State == "closed" {
			return EndedError(session)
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

func acquireDeclaredSessionLease(root *fsq.DeliveryRoot, session string, outer ...*zapgate.Handle) (*declaredSessionLease, error) {
	child, err := root.OpenDirectChild(session)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("declared team session %s: %w", session, err)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: cannot inspect session %s: %v", ErrLaunchBindingExists, session, err)
	}
	lease, err := launch.AcquireDeclarationLease(child, "", outer...)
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
func lockDeclaredLaunch(root *fsq.DeliveryRoot, session string, outer ...*zapgate.Handle) (*declaredSessionLease, error) {
	locked, err := acquireDeclaredSessionLease(root, session, outer...)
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
	closeCommand := boardcontract.Quote([]string{"amq", "launch", "close", "--root", root.Base()})
	return fmt.Errorf("%w: session %s has a validated launch binding; inside the owning project, run %s before declaring the team", ErrLaunchBindingExists, session, closeCommand)
}

// OpenDeclaredRecord reopens a closed declaration under the records lock. It
// changes only state and closure time and keeps unknown schema-1 fields.
func OpenDeclaredRecord(rootPath, session string) (Record, error) {
	return openRecord(rootPath, session, reopenDeclared)
}

// OpenRestoredRecord reopens the record of a removed session, declared or
// launched. Only the session restore calls it, before it moves the session
// folder back from the archive, so the folder can be absent.
func OpenRestoredRecord(rootPath, session string) (Record, error) {
	return openRecord(rootPath, session, reopenRestored)
}

func openRecord(rootPath, session string, intent recordIntent) (Record, error) {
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
	layer, teams, err := openTeamDirs(root, false)
	if err != nil {
		return Record{}, err
	}
	record := Record{Name: session, Session: session, State: "open"}
	err = withRecordsLock(teams, func() error {
		stored, _, err := readRecordRaw(teams, session+".json")
		if err != nil {
			return err
		}
		if stored.Name != session {
			return fmt.Errorf("%w: file name does not match record name", ErrRecordUnreadable)
		}
		if stored.Origin != OriginDeclared && intent != reopenRestored {
			return launchedOpenError(stored)
		}
		record.Origin = stored.Origin
		return nil
	})
	closeErr := errors.Join(layer.Close(), teams.Close())
	if err != nil {
		return Record{}, errors.Join(err, closeErr)
	}
	if closeErr != nil {
		return Record{}, closeErr
	}
	if err := writeRecordIntent(root, record, intent); err != nil {
		return Record{}, err
	}
	return readNamedRecord(root, session)
}

// CloseDeclaredRecord closes only an unconfirmed declaration. It does not
// touch harnesses or launch state, and never changes its model history.
func CloseDeclaredRecord(rootPath, session string) (Record, error) {
	return closeRecord(rootPath, session, false)
}

// CloseRemovedRecord closes the record of a removed session, declared or
// launched. Only the session removal calls it: the removal refuses while a
// managed layout or launch journal exists, so no launch can resume the team.
func CloseRemovedRecord(rootPath, session string) (Record, error) {
	return closeRecord(rootPath, session, true)
}

func closeRecord(rootPath, session string, removed bool) (Record, error) {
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
	if record.State == "closed" {
		return record, nil
	}
	if record.Origin != OriginDeclared && !removed {
		return Record{}, fmt.Errorf("this team was launched; to end it, run %s", EndSteps(rootPath, session))
	}
	record.State = "closed"
	record.ClosedUTC = modelHistoryClock().UTC().Format(time.RFC3339)
	return record, writeRecord(root, record)
}

// EndedError refuses the name of an ended team. A record keeps its name after
// its team ends, so no later team takes over its history.
func EndedError(name string) error {
	return fmt.Errorf("team %s has ended and its name stays reserved; choose another name", name)
}

func launchedOpenError(record Record) error {
	if record.State == "closed" {
		return EndedError(record.Name)
	}
	return fmt.Errorf("this team was launched; use amq launch --session %s --resume-only", record.Session)
}

// EndSteps names the commands that end the team of a session. A session folder
// that is gone has no layout to close: only the removal is left, and it closes
// the record. Each command names its root, because another project can have a
// session of the same name.
func EndSteps(rootPath, session string) string {
	remove := boardcontract.Quote([]string{"amq", "session", "remove", "--root", rootPath, session})
	if _, err := os.Lstat(filepath.Join(rootPath, session)); errors.Is(err, fs.ErrNotExist) {
		return remove
	}
	return boardcontract.Quote([]string{"amq", "launch", "close", "--root", filepath.Join(rootPath, session), "--stop"}) + " and then " + remove
}

// EndedInProject reports whether name is an ended team of this project: its
// record in this base root is closed and names the project, and its session
// folder is gone. Only then may a new team replace what the ended team
// declared in the project. No record means that a person wrote it.
func EndedInProject(rootPath, name, project string) (bool, error) {
	record, err := ReadRecord(rootPath, name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if record.State != "closed" || !record.InProject(project) {
		return false, nil
	}
	_, err = os.Lstat(filepath.Join(rootPath, record.Session))
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	return false, err
}

// InProject reports whether the record names the project folder.
func (r Record) InProject(project string) bool {
	return SameFolder(r.Repo, project)
}

// SameFolder reports whether two paths name one existing folder.
func SameFolder(a, b string) bool {
	left, err := os.Stat(a)
	if err != nil {
		return false
	}
	right, err := os.Stat(b)
	return err == nil && os.SameFile(left, right)
}
