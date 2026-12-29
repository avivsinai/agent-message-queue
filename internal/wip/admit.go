package wip

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// AdmissionOutcome classifies why Admit allowed or held a work request.
type AdmissionOutcome string

const (
	AdmitOpen      AdmissionOutcome = "admit"
	AdmitDrain     AdmissionOutcome = "drain"
	AdmitUrgent    AdmissionOutcome = "urgent"
	AdmitForced    AdmissionOutcome = "forced"
	AdmitColdStart AdmissionOutcome = "cold_start"
	AdmitHold      AdmissionOutcome = "hold"
)

// AdmissionRequest describes one candidate work start for a seat.
type AdmissionRequest struct {
	Seat           string        `json:"seat"`
	Kind           WorkKind      `json:"kind"`
	Urgent         bool          `json:"urgent,omitempty"`       // P0 urgent work: always admitted
	ForceReason    string        `json:"force_reason,omitempty"` // explicit --force-wip override
	Now            time.Time     `json:"now,omitempty"`
	MaxDecisionAge time.Duration `json:"max_decision_age,omitempty"`
}

// Verdict is the typed admission decision returned by Admit.
type Verdict struct {
	Allowed            bool             `json:"allowed"`
	Outcome            AdmissionOutcome `json:"outcome"`
	EarnsAck           bool             `json:"earns_ack"`
	BlockingScope      string           `json:"blocking_scope,omitempty"` // "board" or "seat:<name>"
	Bottleneck         SignalReading    `json:"bottleneck,omitempty"`
	Active             int              `json:"active,omitempty"`
	Target             int              `json:"target,omitempty"`
	Headroom           int              `json:"headroom,omitempty"`
	CountedTaskIDs     []string         `json:"counted_task_ids,omitempty"`
	SuggestedDrain     string           `json:"suggested_drain,omitempty"`
	SuggestedSeat      string           `json:"suggested_seat,omitempty"`
	SuggestedSeatSlots int              `json:"suggested_seat_slots,omitempty"`
	ForceReason        string           `json:"force_reason,omitempty"`
	Reason             string           `json:"reason,omitempty"`
}

// Admit evaluates whether req may start under decision d.
//
// Invariants:
//   - Drain work (review, merge, rework, unblock) and urgent P0 work are always admitted.
//   - Explicit ForceReason overrides are admitted, audited, and earn no AIMD ack.
//   - Missing or stale decisions fail open with AdmitColdStart (zero-board guarantee).
//   - New build starts require headroom in both the board delivery scope and
//     the requesting seat's execution scope (and non-exhausted seat quota).
func Admit(d Decision, req AdmissionRequest) Verdict {
	if req.Kind.IsDrain() {
		return Verdict{
			Allowed:  true,
			Outcome:  AdmitDrain,
			EarnsAck: false,
			Reason:   fmt.Sprintf("drain work (%s) is never gated by WIP", req.Kind),
		}
	}
	if req.Urgent {
		return Verdict{
			Allowed:  true,
			Outcome:  AdmitUrgent,
			EarnsAck: true,
			Reason:   "urgent P0 work bypasses WIP gate",
		}
	}
	if reason := strings.TrimSpace(req.ForceReason); reason != "" {
		return Verdict{
			Allowed:     true,
			Outcome:     AdmitForced,
			EarnsAck:    false,
			ForceReason: reason,
			Reason:      fmt.Sprintf("forced override (%s); audited and earns no AIMD ack", reason),
		}
	}

	// Zero-board guarantee: missing or stale decision admits via cold start.
	if d.At.IsZero() || (req.MaxDecisionAge > 0 && !req.Now.IsZero() && req.Now.Sub(d.At) > req.MaxDecisionAge) {
		reason := "no WIP decision available; cold-start admit"
		if !d.At.IsZero() && !req.Now.IsZero() {
			reason = fmt.Sprintf("WIP decision is stale (%s old > %s); cold-start admit",
				FormatDuration(req.Now.Sub(d.At)), FormatDuration(req.MaxDecisionAge))
		}
		return Verdict{
			Allowed:  true,
			Outcome:  AdmitColdStart,
			EarnsAck: true,
			Reason:   reason,
		}
	}

	// 1. Check board delivery scope: N < min(floor(W_b), sum_live floor(W_s)).
	if d.Board.Target > 0 && d.Board.Active >= d.Board.Target {
		v := Verdict{
			Allowed:        false,
			Outcome:        AdmitHold,
			EarnsAck:       false,
			BlockingScope:  "board",
			Bottleneck:     d.Board.Bottleneck,
			Active:         d.Board.Active,
			Target:         d.Board.Target,
			CountedTaskIDs: d.Board.CountedTaskIDs,
			SuggestedDrain: suggestBoardDrain(d.Board),
		}
		v.Reason = FormatRefusal(v, d)
		return v
	}

	// 2. Check requesting seat execution scope: n_s < target_s and not quota-exhausted.
	seatScope, hasSeat := d.Seats[req.Seat]
	if hasSeat {
		if seatScope.QuotaExhausted || (seatScope.Target > 0 && seatScope.Active >= seatScope.Target) {
			bestSeat, bestSlots, ok := BestHeadroomSeat(d, req.Seat)
			v := Verdict{
				Allowed:        false,
				Outcome:        AdmitHold,
				EarnsAck:       false,
				BlockingScope:  "seat:" + req.Seat,
				Bottleneck:     seatScope.Bottleneck,
				Active:         seatScope.Active,
				Target:         seatScope.Target,
				CountedTaskIDs: seatScope.CountedTaskIDs,
				SuggestedDrain: suggestSeatDrain(req.Seat, seatScope, d.Board),
			}
			if ok {
				v.SuggestedSeat = bestSeat
				v.SuggestedSeatSlots = bestSlots
			}
			v.Reason = FormatRefusal(v, d)
			return v
		}
	}

	// 3. Admit build start with available headroom.
	headroom := max(1, d.Board.Target-d.Board.Active)
	if hasSeat && seatScope.Target > 0 {
		seatHeadroom := max(0, seatScope.Target-seatScope.Active)
		if seatHeadroom < headroom {
			headroom = seatHeadroom
		}
	}
	return Verdict{
		Allowed:  true,
		Outcome:  AdmitOpen,
		EarnsAck: true,
		Active:   d.Board.Active,
		Target:   d.Board.Target,
		Headroom: headroom,
		Reason:   fmt.Sprintf("admitted (headroom %d)", headroom),
	}
}

// BestHeadroomSeat selects the live, non-exhausted seat (excluding excludeSeat)
// with the highest score (target_s - active_s) * max(0.01, -x_s).
func BestHeadroomSeat(d Decision, excludeSeat string) (string, int, bool) {
	names := make([]string, 0, len(d.Seats))
	for name := range d.Seats {
		names = append(names, name)
	}
	sort.Strings(names)

	bestSeat := ""
	bestSlots := 0
	bestScore := -1.0
	for _, name := range names {
		if name == excludeSeat {
			continue
		}
		sc := d.Seats[name]
		if !sc.Live || sc.QuotaExhausted || sc.X > 0 {
			continue
		}
		slots := sc.Target - sc.Active
		if slots <= 0 {
			continue
		}
		score := float64(slots) * math.Max(0.01, -sc.X)
		if score > bestScore {
			bestScore = score
			bestSeat = name
			bestSlots = slots
		}
	}
	if bestSeat == "" {
		return "", 0, false
	}
	return bestSeat, bestSlots, true
}

func suggestBoardDrain(b Scope) string {
	switch b.Bottleneck.Signal {
	case SignalReviewWait:
		if b.OldestWaitID != "" {
			return fmt.Sprintf("drain review queue first (oldest waiting: %s, %s)", b.OldestWaitID, FormatDuration(b.OldestWaitAge))
		}
		return "drain review queue first"
	case SignalMergeWait:
		if b.OldestWaitID != "" {
			return fmt.Sprintf("land green PRs first (oldest waiting: %s, %s)", b.OldestWaitID, FormatDuration(b.OldestWaitAge))
		}
		return "land green PRs first"
	case SignalExternal:
		if b.OldestWaitID != "" {
			return fmt.Sprintf("wait for external compute pressure to ease or drain %s (%s, %s)", b.OldestWaitKind, b.OldestWaitID, FormatDuration(b.OldestWaitAge))
		}
		return "wait for external compute pressure to ease before starting new work"
	default:
		if b.OldestWaitID != "" {
			return fmt.Sprintf("drain waiting work (%s: %s, %s)", b.OldestWaitKind, b.OldestWaitID, FormatDuration(b.OldestWaitAge))
		}
		return "drain pending reviews, merges, or rework before starting new work"
	}
}

func suggestSeatDrain(seat string, sc Scope, board Scope) string {
	switch sc.Bottleneck.Signal {
	case SignalStaleWork:
		return fmt.Sprintf("touch or release stale cards on %s", seat)
	case SignalQuota:
		return fmt.Sprintf("wait for %s quota reset or route new work to another seat", seat)
	case SignalRework:
		return fmt.Sprintf("fix bounced PRs on %s before starting new work", seat)
	case SignalWakeWait:
		return fmt.Sprintf("drain queued turns on %s", seat)
	default:
		if board.OldestWaitID != "" {
			return fmt.Sprintf("drain %s (%s, %s) or finish an active card on %s",
				board.OldestWaitKind, board.OldestWaitID, FormatDuration(board.OldestWaitAge), seat)
		}
		return fmt.Sprintf("finish or drain existing work on %s", seat)
	}
}
