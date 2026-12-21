package cli

import (
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/dispatch"
)

func init() {
	boardQueries = boardQueryOps{
		reviewModels:     board.QueryReviewModels,
		reviewerCapacity: board.QueryReviewerCapacity,
		staleSettled:     board.QueryStaleSettled,
	}
}

func dispatchWithTools(args []string, run func([]string) ([]byte, error), syncPR func(dispatch.DispatchPR) error) error {
	readOrigin := func() (string, error) {
		raw, err := run([]string{"git", "remote", "get-url", "origin"})
		return string(raw), err
	}
	return dispatchWithOrigin(args, run, readOrigin, syncPR)
}
