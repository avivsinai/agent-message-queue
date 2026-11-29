package board

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// PublishedGeneration reports the effective generation from one committed
// published pair, without a full decode or evidence walk.
func (s Store) PublishedGeneration(ctx context.Context) (uint64, error) {
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	if err := s.safeDirectory(); err != nil {
		return 0, err
	}
	var generation uint64
	err := lock.WithSharedFileLockUntil(filepath.Join(s.Dir, "writer.lock"), func() bool { return ctx.Err() != nil }, func() error {
		doc, err := s.readPendingDocument()
		if err != nil {
			return err
		}
		var head struct {
			Generation uint64 `json:"generation"`
		}
		if err := json.Unmarshal(doc.data, &head); err != nil {
			return fmt.Errorf("board snapshot recovery required: %w", err)
		}
		generation = doc.generation
		return nil
	})
	return generation, err
}
