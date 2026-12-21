package cli

import (
	"errors"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const (
	instructionCoordinatorSourceFlag          = "flag"
	instructionCoordinatorSourcePublishedRole = "published_role"
)

// resolveInstructionCoordinator resolves only routing. The recipient still
// revalidates the canonical owner record, its proof, and its lifecycle.
func resolveInstructionCoordinator(root *fsq.DeliveryRoot, explicit *board.TeamCoordinator) (board.TeamCoordinator, string, error) {
	if explicit != nil {
		return *explicit, instructionCoordinatorSourceFlag, nil
	}
	published, release, err := readDispatchModelSnapshot(root)
	if err != nil {
		return board.TeamCoordinator{}, "", ActionRequiredError("published coordinator route is unavailable: %v; start the board, or pass --to", err)
	}
	defer release()
	coordinator, count, err := board.PublishedCoordinator(published.Snapshot, published.config, time.Now(), "instruction", published.freshness)
	if err == nil {
		err = published.EvidenceError()
	}
	if err == nil && count != 1 {
		err = errors.New("no unique published coordinator")
	}
	if err != nil {
		return board.TeamCoordinator{}, "", ActionRequiredError("published coordinator route is unavailable: %v; start the board, or pass --to", err)
	}
	return coordinator, instructionCoordinatorSourcePublishedRole, nil
}
