package board

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// PublishedGeneration reports the effective generation from one committed
// published pair, without a full decode or evidence walk. It is not an
// identity shortcut: the base root, host and pinned project must prove this
// is the same publication before its generation can validate retained bytes.
func (s Store) PublishedGeneration(ctx context.Context) (uint64, error) {
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	if err := s.validateIdentity(ctx); err != nil {
		return 0, err
	}
	if err := s.safeDirectory(); err != nil {
		return 0, err
	}
	var generation uint64
	err := lock.WithSharedFileLockUntil(filepath.Join(s.Dir, "writer.lock"), func() bool { return ctx.Err() != nil }, func() error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := s.validateIdentity(ctx); err != nil {
			return err
		}
		doc, err := s.readPendingDocument()
		if err != nil {
			return err
		}
		// Identity belongs to the committed pair's base, not just the latest
		// journal record. It must be checked even when the generation number
		// is unchanged.
		base, err := readBounded(filepath.Join(s.Dir, "snapshot.json"), snapshotLimit)
		if err != nil {
			return err
		}
		var baseHead struct {
			BaseRoot   string `json:"base_root"`
			BaseRootID string `json:"base_root_id"`
			ProjectID  string `json:"project_id"`
			HostID     string `json:"host_id"`
		}
		if err := json.Unmarshal(base, &baseHead); err != nil {
			return fmt.Errorf("board snapshot recovery required: %w", err)
		}
		if baseHead.BaseRoot != s.BaseRoot || !fsq.SamePersistedTreeIdentity(baseHead.BaseRootID, s.BaseRootID) || baseHead.HostID != s.HostID {
			return errors.New("board identity or state invalid; recovery required")
		}
		if s.ProjectID != "" && baseHead.ProjectID != s.ProjectID {
			return ErrProjectChanged
		}
		generation = doc.generation
		return nil
	})
	return generation, err
}
