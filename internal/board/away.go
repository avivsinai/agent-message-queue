package board

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
)

const (
	maxAwayPeriod  = 14 * 24 * time.Hour
	maxAwayPeriods = 64
)

var ErrAwayPeriodCap = errors.New("away history is full: all 64 periods still pause open owner questions or overrule windows; answer older owner questions, then try again")

// AwayPeriod is one owner-declared pause with a required end.
type AwayPeriod struct {
	ID        string    `json:"id,omitzero"`
	StartedAt time.Time `json:"started_at"`
	Until     time.Time `json:"until,omitzero"`
}

func (p AwayPeriod) end() time.Time { return p.Until }

// pausedDeadline moves a deadline forward by each away overlap. The time
// left when away starts resumes at its end. A period that starts after the
// original deadline cannot revive an already-overdue row.

// awayPausedDecision reports whether an away period extends an answered
// two-way decision's overrule deadline beyond now. Pruning and away retention
// use this same predicate so neither can discard the other's live clock.
func (s Snapshot) awayPausedDecision(m Message, now time.Time) bool {
	if m.Kind != format.KindDecision || m.From == reservedHuman || !slices.Contains(m.To, reservedHuman) {
		return false
	}
	d, ok, _ := readDecision(m)
	if !ok || d.Decided == "" || d.IsOneWayDoor() {
		return false
	}
	created, err := time.Parse(time.RFC3339Nano, m.Created)
	if err != nil {
		return false
	}
	deadline := created.Add(decidedWindow(s.Input.Config))
	paused := pausedDeadline(created, deadline, s.AwayPeriods)
	return paused.After(deadline) && paused.After(now)
}

func pausedDeadline(created, deadline time.Time, periods []AwayPeriod) time.Time {
	if !created.Before(deadline) || len(periods) == 0 {
		return deadline
	}
	ordered := slices.Clone(periods)
	slices.SortStableFunc(ordered, func(a, b AwayPeriod) int {
		return a.StartedAt.Compare(b.StartedAt)
	})
	covered := created
	for _, period := range ordered {
		start := maxTime(period.StartedAt, covered)
		if !start.Before(deadline) {
			break
		}
		if start.Before(period.end()) {
			deadline = deadline.Add(period.end().Sub(start))
			covered = period.end()
		}
	}
	return deadline
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func activeAwayPeriod(periods []AwayPeriod, now time.Time) (AwayPeriod, bool) {
	for _, period := range periods {
		if !period.StartedAt.After(now) && now.Before(period.end()) {
			period.Until = period.end()
			return period, true
		}
	}
	return AwayPeriod{}, false
}

func decisionDuringAway(created time.Time, periods []AwayPeriod) bool {
	for _, period := range periods {
		if !created.Before(period.StartedAt) && created.Before(period.end()) {
			return true
		}
	}
	return false
}

func (s Snapshot) validateAwayPeriods() error {
	if len(s.AwayPeriods) > maxAwayPeriods {
		return fmt.Errorf("away period history exceeds %d records; recovery required", maxAwayPeriods)
	}
	ids := make(map[string]bool, len(s.AwayPeriods))
	for i, period := range s.AwayPeriods {
		if period.ID != "" {
			if ids[period.ID] {
				return errors.New("away period identifiers are not unique; recovery required")
			}
			ids[period.ID] = true
		}
		if period.StartedAt.IsZero() || period.Until.Before(period.StartedAt) || period.end().Sub(period.StartedAt) > maxAwayPeriod {
			return errors.New("away period timestamps invalid; recovery required")
		}
		if i > 0 {
			previous := s.AwayPeriods[i-1]
			if period.StartedAt.Before(previous.StartedAt) {
				return errors.New("away periods are not ordered; recovery required")
			}
			if period.StartedAt.Before(previous.end()) {
				return errors.New("away periods overlap; recovery required")
			}
		}
	}
	return nil
}

// StartAway records one active owner pause through the snapshot commit lock.
func (s Store) StartAway(ctx context.Context, start, until time.Time) error {
	return s.startAway(ctx, start, until, time.Now().UTC())
}

func (s Store) startAway(ctx context.Context, start, until, now time.Time) error {
	if start.IsZero() || until.IsZero() || start.After(now) || !until.After(start) || !now.Before(until) || until.Sub(start) > maxAwayPeriod || until.After(now.Add(maxAwayPeriod)) {
		return errors.New("away requires start <= now < until <= now + 14 days and until - start <= 14 days")
	}
	return s.update(ctx, func(state *Snapshot) error {
		if err := state.retainAwayPeriods(ctx, time.Now().UTC()); err != nil {
			return err
		}
		for _, period := range state.AwayPeriods {
			if start.Before(period.end()) && period.StartedAt.Before(until) {
				return errors.New("away periods cannot overlap")
			}
		}
		if len(state.AwayPeriods) >= maxAwayPeriods {
			return ErrAwayPeriodCap
		}
		id, err := format.NewMessageID(time.Now().UTC())
		if err != nil {
			return err
		}
		state.AwayPeriods = append(state.AwayPeriods, AwayPeriod{ID: id, StartedAt: start.UTC(), Until: until.UTC()})
		slices.SortStableFunc(state.AwayPeriods, func(a, b AwayPeriod) int {
			return a.StartedAt.Compare(b.StartedAt)
		})
		return nil
	})
}

// ReturnAway ends only the server-identified active period rendered by the owner.
func (s Store) ReturnAway(ctx context.Context, expectedID string) error {
	return s.returnAway(ctx, expectedID, time.Now().UTC())
}

func (s Store) returnAway(ctx context.Context, expectedID string, now time.Time) error {
	return s.update(ctx, func(state *Snapshot) error {
		for i := range state.AwayPeriods {
			period := &state.AwayPeriods[i]
			if !period.StartedAt.After(now) && now.Before(period.end()) {
				if expectedID == "" || period.ID != expectedID {
					return errors.New("active away period changed; reload before returning")
				}
				period.Until = now.UTC()
				return nil
			}
		}
		return errors.New("no active away period")
	})
}

func (s *Snapshot) ensureAwayPeriodIDs() error {
	for i := range s.AwayPeriods {
		if s.AwayPeriods[i].ID != "" {
			continue
		}
		id, err := format.NewMessageID(time.Now().UTC())
		if err != nil {
			return err
		}
		s.AwayPeriods[i].ID = id
	}
	return nil
}

// retainAwayPeriods drops only ended periods that cannot affect an open owner
// deadline or a decision still inside its paused overrule window.
func (s *Snapshot) retainAwayPeriods(ctx context.Context, now time.Time) error {
	if len(s.AwayPeriods) == 0 {
		return nil
	}
	if err := s.validateAwayPeriods(); err != nil {
		return err
	}
	// Incremental Watch commits carry only changed messages. They add no away
	// periods, so keep all periods until the next full-snapshot write.
	if s.watch != nil {
		return nil
	}
	if err := s.ensureAwayPeriodIDs(); err != nil {
		return err
	}
	type clock struct {
		created time.Time
		paused  time.Time
	}
	var clocks []clock
	// Dismissal hides a row, but does not close its obligation. Retain every
	// still-open non-ruling owner-question clock before that presentation filter.
	for key, obligation := range s.allObligations(time.Time{}) {
		if !obligation.Open() || obligation.Owner.Handle != reservedHuman {
			continue
		}
		message := s.messageEnvelope(key)
		if message.Kind != format.KindQuestion || slices.Contains(message.Labels, "ruling") {
			continue
		}
		created := obligation.Opener.RawTime.UTC()
		replyBy := replyTime(message)
		if replyBy.IsZero() && s.Input.Config.OwnerQuestionReminder > 0 && !permlearn.IsQuestion(message.Labels) {
			replyBy = created.Add(s.Input.Config.OwnerQuestionReminder)
		}
		if replyBy.IsZero() {
			continue
		}
		clocks = append(clocks, clock{created: created, paused: pausedDeadline(created, replyBy, s.AwayPeriods)})
	}
	window := decidedWindow(s.Input.Config)
	var historyErr error
	s.HistoryRange(func(meta Message) bool {
		if meta.Kind != format.KindDecision || meta.From == reservedHuman {
			return true
		}
		// The paused window needs only indexed metadata. Read evidence only
		// for a decision whose window is still open.
		created, err := time.Parse(time.RFC3339Nano, meta.Created)
		if err != nil {
			return true
		}
		paused := pausedDeadline(created, created.Add(window), s.AwayPeriods)
		if paused.Before(now) {
			return true
		}
		message, err := s.HistoryEnvelope(ctx, meta.Key)
		if err != nil {
			historyErr = err
			return false
		}
		if !slices.Contains(message.To, reservedHuman) {
			return true
		}
		decision, ok, _ := readDecision(message)
		if !ok || decision.Decided == "" || decision.IsOneWayDoor() {
			return true
		}
		clocks = append(clocks, clock{created: created, paused: paused})
		return true
	})
	if historyErr != nil {
		return fmt.Errorf("read away decision history: %w", historyErr)
	}
	kept := make([]AwayPeriod, 0, len(s.AwayPeriods))
	for _, period := range s.AwayPeriods {
		keep := !period.Until.Before(now)
		for _, clock := range clocks {
			if keep {
				break
			}
			keep = period.Until.After(clock.created) && period.StartedAt.Before(clock.paused)
		}
		if keep {
			kept = append(kept, period)
		}
	}
	s.AwayPeriods = kept
	return nil
}
