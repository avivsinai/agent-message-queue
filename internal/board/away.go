package board

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

const (
	maxAwayPeriod  = 14 * 24 * time.Hour
	maxAwayPeriods = 64
)

// AwayPeriod is one owner-declared pause. A missing Until is capped at 14 days
// for defensive reads; StartAway always records an explicit end.
type AwayPeriod struct {
	StartedAt time.Time `json:"started_at"`
	Until     time.Time `json:"until,omitzero"`
}

func (p AwayPeriod) end() time.Time {
	if p.Until.IsZero() {
		return p.StartedAt.Add(maxAwayPeriod)
	}
	return p.Until
}

// pausedDeadline adds only away overlap with [created, deadline]. Merging
// overlapping and back-to-back periods prevents double-counting. An already
// expired deadline has no later overlap and is never revived.
func pausedDeadline(created, deadline time.Time, periods []AwayPeriod) time.Time {
	if !created.Before(deadline) || len(periods) == 0 {
		return deadline
	}
	ordered := slices.Clone(periods)
	slices.SortStableFunc(ordered, func(a, b AwayPeriod) int {
		return a.StartedAt.Compare(b.StartedAt)
	})
	var paused time.Duration
	var current AwayPeriod
	haveCurrent := false
	for _, period := range ordered {
		if !haveCurrent {
			current, haveCurrent = period, true
			continue
		}
		if period.StartedAt.After(current.end()) {
			paused += awayOverlap(created, deadline, current)
			current = period
			continue
		}
		if period.end().After(current.Until) {
			current.Until = period.end()
		}
	}
	if haveCurrent {
		paused += awayOverlap(created, deadline, current)
	}
	return deadline.Add(paused)
}

func awayOverlap(created, deadline time.Time, period AwayPeriod) time.Duration {
	start := maxTime(created, period.StartedAt)
	end := minTime(deadline, period.end())
	if !start.Before(end) {
		return 0
	}
	return end.Sub(start)
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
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
	for i, period := range s.AwayPeriods {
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
	if start.IsZero() || until.IsZero() || start.After(now) || !until.After(start) || !now.Before(until) || until.After(now.Add(maxAwayPeriod)) {
		return errors.New("away requires start <= now < until <= now + 14 days")
	}
	return s.update(ctx, func(state *Snapshot) error {
		for _, period := range state.AwayPeriods {
			if start.Before(period.end()) && period.StartedAt.Before(until) {
				return errors.New("away periods cannot overlap")
			}
		}
		state.AwayPeriods = append(state.AwayPeriods, AwayPeriod{StartedAt: start.UTC(), Until: until.UTC()})
		slices.SortStableFunc(state.AwayPeriods, func(a, b AwayPeriod) int {
			return a.StartedAt.Compare(b.StartedAt)
		})
		return nil
	})
}

// ReturnAway ends the active period immediately through the same commit path.
func (s Store) ReturnAway(ctx context.Context) error {
	return s.returnAway(ctx, time.Now().UTC())
}

func (s Store) returnAway(ctx context.Context, now time.Time) error {
	return s.update(ctx, func(state *Snapshot) error {
		for i := range state.AwayPeriods {
			period := &state.AwayPeriods[i]
			if !period.StartedAt.After(now) && now.Before(period.end()) {
				period.Until = now.UTC()
				return nil
			}
		}
		return errors.New("no active away period")
	})
}

// retainAwayPeriods drops only ended periods that cannot affect an open owner
// deadline or a decision still inside its paused overrule window.
func (s *Snapshot) retainAwayPeriods(now time.Time) error {
	if len(s.AwayPeriods) == 0 {
		return nil
	}
	if err := s.validateAwayPeriods(); err != nil {
		return err
	}
	_, asks, _, _, _, _, _ := s.projectAsksAndDoorsAt(DefaultConfig(), time.Time{}, time.Time{})
	var oldestAsk time.Time
	for _, ask := range asks {
		if ask.Human && !ask.ReplyBy.IsZero() && (oldestAsk.IsZero() || ask.ReplyBy.Before(oldestAsk)) {
			oldestAsk = ask.ReplyBy
		}
	}
	window := s.Input.Config.DecidedWindow
	var oldestDecision time.Time
	if window > 0 {
		for key, message := range s.Messages {
			if message.Kind != format.KindDecision || message.From == reservedHuman || !slices.Contains(message.To, reservedHuman) {
				continue
			}
			created, err := time.Parse(time.RFC3339Nano, message.Created)
			if err != nil {
				continue
			}
			decision, ok, _ := s.messageDecision(key)
			if !ok || decision.Decided == "" || decision.IsOneWayDoor() {
				continue
			}
			if pausedDeadline(created, created.Add(window), s.AwayPeriods).Before(now) {
				continue
			}
			if oldestDecision.IsZero() || created.Before(oldestDecision) {
				oldestDecision = created
			}
		}
	}
	kept := s.AwayPeriods[:0]
	for _, period := range s.AwayPeriods {
		end := period.end()
		beforeAsk := oldestAsk.IsZero() || end.Before(oldestAsk)
		beforeDecision := oldestDecision.IsZero() || end.Before(oldestDecision)
		if end.Before(now) && beforeAsk && beforeDecision {
			continue
		}
		kept = append(kept, period)
	}
	s.AwayPeriods = kept
	return nil
}
