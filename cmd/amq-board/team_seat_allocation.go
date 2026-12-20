package main

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

// teamCreateSeatAllocation binds one canonical request row to its declaration.
type teamCreateSeatAllocation struct {
	Seat         board.TeamCreateSeat
	Handle       string
	WorktreePath string
	ConsultantN  int
}

func allocateTeamCreateSeats(request board.TeamCreateRequest) ([]teamCreateSeatAllocation, error) {
	if request.SchemaVersion != 2 || len(request.Seats) == 0 || request.Seats[0].Type != "lead" {
		return nil, errors.New("invalid schema-2 seat allocation")
	}
	if len(request.Seats) > board.TeamCreateMaxFollowers+1 {
		return nil, fmt.Errorf("schema-2 team allows at most %d followers, including consultants", board.TeamCreateMaxFollowers)
	}
	allocations := make([]teamCreateSeatAllocation, 0, len(request.Seats))
	consultants := 0
	coders := 0
	for i, seat := range request.Seats {
		allocation := teamCreateSeatAllocation{Seat: seat}
		switch {
		case i == 0 && seat.Type == "lead":
			allocation.Handle = request.Name + "-lead"
		case i > 0 && seat.Type == "consultant" && coders == 0:
			consultants++
			allocation.ConsultantN = consultants
			allocation.Handle = fmt.Sprintf("%s-consultant-%d", request.Name, consultants)
		case i > 0 && seat.Type == "coder":
			coders++
			allocation.Handle = fmt.Sprintf("%s-%d", request.Name, coders)
			allocation.WorktreePath = filepath.ToSlash(filepath.Join(".worktrees", fmt.Sprintf("%s-coder-%d", request.Name, coders)))
		case i > 0 && seat.Type == "consultant":
			return nil, errors.New("schema-2 seats must be ordered lead, consultants, then coders")
		default:
			return nil, errors.New("invalid schema-2 seat allocation")
		}
		allocations = append(allocations, allocation)
	}
	return allocations, nil
}
