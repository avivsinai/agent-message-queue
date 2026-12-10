package team

import (
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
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

// CheckLaunchAllowed refuses declared sessions before a launch caller creates
// a worktree, reserves an action, or starts a harness. An intended profile base
// may not exist yet, which is safe because it cannot contain a declared record.
// The caller still owns project/base authorization and session-root routing.
func CheckLaunchAllowed(rootPath, session string) error {
	if err := fsq.ValidateHandle(session); err != nil {
		return err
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
			return fmt.Errorf("session %s has a declared team record; close it with amq team close %s or launch into a new session", session, session)
		}
		return nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return fmt.Errorf("cannot verify the team record for session %s: %w", session, err)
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
