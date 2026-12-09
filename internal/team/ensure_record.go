package team

import (
	"errors"
	"fmt"
)

// EnsureRecord persists a committed open team without running Git or launching
// a harness. An identical existing record is already complete. A different or
// unreadable record is preserved for explicit recovery.
func EnsureRecord(rootPath string, record Record) error {
	if record.State != "open" {
		return errors.New("only committed open teams can be recorded")
	}
	if record.Coders == nil {
		// Keep the v1 representation stable, including a team with no coders.
		record.Coders = []Seat{}
	}
	if err := record.validate(); err != nil {
		return fmt.Errorf("invalid team record: %w", err)
	}
	root, err := openBaseRoot(rootPath)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if _, err := root.ReadRegularNoFollow("meta/config.json"); err != nil {
		return fmt.Errorf("team root is not initialized: %w", err)
	}
	return writeNewRecord(root, record)
}
