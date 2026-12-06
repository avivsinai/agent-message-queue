package board

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// Regression (agent-message-queue-szmf): audit finding "Mixed alert turn
// hides unpriced tokens" — a turn with both priced and unpriced responses
// reported only the priced cost and the face claimed "all" share covered
// it. SeatTurns now carries the class's unpriced token count so faces can
// show "at least $" and withhold the share claim.
func TestSeatTurnsViewCarriesClassUnpriced(t *testing.T) {
	from := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	key := usage.RosterKey{Session: "sess-1", Handle: "amit2"}
	doorCost := 0.02
	turns := map[usage.RosterKey]*usage.Turns{
		key: {
			From: from,
			Doorbell: usage.TurnClass{
				Turns:  3,
				Counts: usage.Counts{Cost: &doorCost, Unpriced: 1200, Out: 900},
			},
			Owner: usage.TurnClass{
				Turns:  1,
				Counts: usage.Counts{Unpriced: 500, Out: 300},
			},
		},
	}
	got := seatTurnsView(turns, nil, nil)
	if len(got) != 1 {
		t.Fatalf("got %d entries, want 1", len(got))
	}
	st := got[0]
	if st.DoorbellUnpriced != 1200 {
		t.Errorf("DoorbellUnpriced = %d, want 1200", st.DoorbellUnpriced)
	}
	if st.OwnerUnpriced != 500 {
		t.Errorf("OwnerUnpriced = %d, want 500", st.OwnerUnpriced)
	}
	if st.DoorbellCost == nil || *st.DoorbellCost != 0.02 {
		t.Errorf("DoorbellCost = %v, want 0.02", st.DoorbellCost)
	}
	if st.OwnerCost != nil {
		t.Errorf("OwnerCost = %v, want nil (no priced owner turn)", st.OwnerCost)
	}
}
