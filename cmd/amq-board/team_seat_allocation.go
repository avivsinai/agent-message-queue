package main

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

// teamCreateSeatAllocation keeps request order separate from normalized fleet
// order. Consultants occupy the fleet positions immediately after the lead.
type teamCreateSeatAllocation struct {
	Seat         board.TeamCreateSeat
	RequestIndex int
	FleetIndex   int
	Handle       string
	WorktreePath string
	ConsultantN  int
}

func allocateTeamCreateSeats(request board.TeamCreateRequest) ([]teamCreateSeatAllocation, error) {
	if request.SchemaVersion != 2 || len(request.Seats) == 0 || len(request.Seats) > 7 || request.Seats[0].Type != "lead" {
		return nil, errors.New("invalid schema-2 seat allocation")
	}
	allocations := make([]teamCreateSeatAllocation, 0, len(request.Seats))
	consultants := 0
	coders := 0
	for i, seat := range request.Seats {
		allocation := teamCreateSeatAllocation{Seat: seat, RequestIndex: i}
		switch {
		case i == 0 && seat.Type == "lead":
			allocation.Handle = request.Name + "-lead"
		case i > 0 && seat.Type == "consultant":
			consultants++
			allocation.ConsultantN = consultants
			allocation.Handle = fmt.Sprintf("%s-consultant-%d", request.Name, consultants)
			allocation.FleetIndex = consultants
		case i > 0 && seat.Type == "coder":
			coders++
			allocation.Handle = fmt.Sprintf("%s-%d", request.Name, coders)
			allocation.WorktreePath = filepath.ToSlash(filepath.Join(".worktrees", fmt.Sprintf("%s-coder-%d", request.Name, coders)))
		default:
			return nil, errors.New("invalid schema-2 seat allocation")
		}
		allocations = append(allocations, allocation)
	}
	coderIndex := 0
	for i := range allocations {
		if allocations[i].Seat.Type == "coder" {
			coderIndex++
			allocations[i].FleetIndex = consultants + coderIndex
		}
	}
	return allocations, nil
}

func teamCreateWriterRequired(request board.TeamCreateRequest) error {
	for _, seat := range request.Seats {
		if seat.Type == "consultant" {
			return exitcode.ActionRequiredError("seat-type writer required")
		}
	}
	return nil
}
