package cli

import (
	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const (
	instructionCoordinatorSourceFlag          = "flag"
	instructionCoordinatorSourcePublishedRole = "published_role"
)

// resolveInstructionCoordinator resolves only routing. The recipient still
// revalidates the canonical owner record, its proof, and its lifecycle.
func resolveInstructionCoordinator(root *fsq.DeliveryRoot, explicit *boardcontract.TeamCoordinator) (boardcontract.TeamCoordinator, string, error) {
	if explicit != nil {
		return *explicit, instructionCoordinatorSourceFlag, nil
	}
	identity, err := fsq.StableTreeIdentityInfo(root.FileInfo())
	if err == nil {
		var published boardcontract.CoordinatorResponse
		published, err = execQueryCoordinator(root.Base(), identity)
		if err == nil {
			err = root.VerifyBase()
		}
		if err == nil {
			return published.Coordinator, instructionCoordinatorSourcePublishedRole, nil
		}
	}
	return boardcontract.TeamCoordinator{}, "", ActionRequiredError("published coordinator route is unavailable: %v; start the board, or pass --to", err)
}
