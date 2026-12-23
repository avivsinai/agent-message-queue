package team

import (
	"errors"
	"fmt"

	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// Declaration is the open-record input to NewRecord. Model history belongs to
// EnsureRecord, not to caller-supplied declarations.
type Declaration = Record

// NewRecord validates a declaration without writing it. An omitted origin is
// launched for compatibility with managed records; declare selects declared.
func NewRecord(declaration Declaration) (Record, error) {
	declaration.Origin = declaration.origin()
	if declaration.Coders == nil {
		declaration.Coders = []Seat{}
	}
	for _, seat := range declaration.seats() {
		if len(seat.Models) != 0 {
			return Record{}, errors.New("invalid team declaration: model history is owned by internal/team")
		}
	}
	if err := declaration.validate(); err != nil {
		return Record{}, fmt.Errorf("invalid team declaration: %w", err)
	}
	return declaration, nil
}

// EnsureRecord persists a committed open team without running Git or launching
// a harness. Existing records admit only current-model changes, which append
// history. Every other difference and unreadable record is preserved.
func EnsureRecord(rootPath string, record Record, outer ...*zapgate.Handle) error {
	record.Origin = record.origin()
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
	return writeRecord(root, record, outer...)
}
