package main

import (
	"context"
	"errors"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

const (
	retroScheduleRetryDelay  = time.Hour
	retroScheduleMailTimeout = 30 * time.Second
)

type retroScheduleResult struct {
	Slot   *time.Time     `json:"slot,omitempty"`
	RanAt  time.Time      `json:"ran_at"`
	Manual bool           `json:"manual,omitempty"`
	View   *retroDocument `json:"view,omitempty"`
	Error  string         `json:"error,omitempty"`
}

type retroScheduleCompute func(context.Context, time.Time) (retroDocument, error)

type retroScheduleMailbox interface {
	// HasSlot checks new and current owner mailbox messages and returns when
	// ctx ends.
	HasSlot(context.Context, string) (bool, error)
	// SendRetro sends "Your 2-week retro is ready" with the slot label.
	SendRetro(context.Context, string) error
}

type retroScheduler struct {
	store       retroScheduleStore
	compute     retroScheduleCompute
	mail        retroScheduleMailbox
	mailEnabled func(context.Context) (bool, error)
	config      *retroScheduleConfigState
}

// Sync computes only the latest due scheduled slot. Views call store.Load
// directly; this method is for the sync/serve loop only.
func (s *retroScheduler) Sync(ctx context.Context, now time.Time, zone *time.Location) (retroScheduleState, bool, error) {
	if s.config != nil {
		if _, err := s.config.load(); err != nil {
			return retroScheduleState{}, false, err
		}
	}
	return s.run(ctx, now, zone, false)
}

// RunNow uses the same claim but never sends mail or moves the schedule anchor.
func (s *retroScheduler) RunNow(ctx context.Context, now time.Time, zone *time.Location) (retroScheduleState, bool, error) {
	return s.run(ctx, now, zone, true)
}

func (s *retroScheduler) run(ctx context.Context, now time.Time, zone *time.Location, manual bool) (retroScheduleState, bool, error) {
	if zone == nil {
		zone = time.Local
	}
	if !manual {
		preview, err := s.store.Load()
		if err != nil {
			return retroScheduleState{}, false, err
		}
		throttled := preview.LastFailure != nil && !preview.LastFailure.After(now) && now.Before(preview.LastFailure.Add(retroScheduleRetryDelay))
		if _, due := retroDueSlot(preview.LastSlot, now, zone); !due || throttled {
			return preview, false, nil
		}
	}
	claim, acquired, err := s.store.acquire(now)
	if err != nil || !acquired {
		state, loadErr := s.store.Load()
		return state, false, errors.Join(err, loadErr)
	}
	state, err := s.store.Load()
	if err != nil {
		return state, false, errors.Join(err, s.store.release(claim))
	}
	release := func() (retroScheduleState, bool, error) {
		return state, false, s.store.release(claim)
	}
	var slot time.Time
	if !manual {
		if state.LastFailure != nil && !state.LastFailure.After(now) && now.Before(state.LastFailure.Add(retroScheduleRetryDelay)) {
			return release()
		}
		var due bool
		slot, due = retroDueSlot(state.LastSlot, now, zone)
		if !due {
			return release()
		}
	}
	var result retroScheduleResult
	if !manual {
		utc := slot.UTC()
		result.Slot = &utc
	}
	result.RanAt = now.UTC()
	result.Manual = manual
	if s.compute == nil {
		err = errors.New("retro schedule compute is not configured")
	} else {
		var view retroDocument
		view, err = s.compute(ctx, now)
		if err == nil {
			result.View = &view
		}
	}
	lastSlot := state.LastSlot
	fail := func(runErr error) (retroScheduleState, bool, error) {
		failure := now.UTC()
		state.LastSlot = lastSlot
		if !manual {
			state.LastFailure = &failure
		}
		result.Error = runErr.Error()
		if result.View == nil && state.Result != nil && state.Result.View != nil {
			// View and its run metadata describe the last good result. Error
			// describes this failed attempt.
			result.View = state.Result.View
			result.RanAt = state.Result.RanAt
			result.Manual = state.Result.Manual
			result.Slot = state.Result.Slot
		}
		state.Result = &result
		if completeErr := s.store.complete(claim, state, nil); completeErr != nil {
			return state, true, errors.Join(runErr, completeErr)
		}
		return state, true, runErr
	}
	if err != nil {
		return fail(err)
	}
	if !manual {
		state.LastFailure = nil
		utc := slot.UTC()
		state.LastSlot = &utc
	}
	state.Result = &result
	var mail func() error
	if !manual {
		mail = func() error {
			if s.mailEnabled != nil {
				enabled, err := s.mailEnabled(ctx)
				if err != nil || !enabled {
					return err
				}
			}
			if s.mail == nil {
				return errors.New("retro schedule mailbox is not configured")
			}
			mailCtx, cancel := context.WithTimeout(ctx, retroScheduleMailTimeout)
			defer cancel()
			label := retroScheduleSlotLabel(slot)
			sent, err := s.mail.HasSlot(mailCtx, label)
			if err != nil || sent {
				return err
			}
			return s.mail.SendRetro(mailCtx, label)
		}
	}
	if err := s.store.complete(claim, state, mail); err != nil {
		return fail(err)
	}
	return state, true, nil
}

func retroDueSlot(last *time.Time, now time.Time, zone *time.Location) (time.Time, bool) {
	latest := retroLatestSlot(now, zone)
	if last == nil || last.After(now) && last.Sub(now) > 14*24*time.Hour {
		return latest, true
	}
	lastDate := retroScheduleDate(*last, zone)
	latestDate := retroScheduleDate(latest, zone)
	if latestDate.Sub(lastDate) >= 13*24*time.Hour {
		return latest, true
	}
	return time.Time{}, false
}

func retroLatestSlot(now time.Time, zone *time.Location) time.Time {
	local := now.In(zone)
	daysSinceMonday := (int(local.Weekday()) - int(time.Monday) + 7) % 7
	day := local.AddDate(0, 0, -daysSinceMonday)
	year, month, date := day.Date()
	slot := time.Date(year, month, date, 6, 30, 0, 0, zone)
	if local.Before(slot) {
		slot = slot.AddDate(0, 0, -7)
	}
	return slot.UTC()
}

// retroScheduleDate compares calendar dates, never elapsed 24-hour periods.
func retroScheduleDate(value time.Time, zone *time.Location) time.Time {
	local := value.In(zone)
	year, month, day := local.Date()
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

func retroScheduleSlotLabel(slot time.Time) string {
	return "retro-slot-" + slot.UTC().Format("20060102T150405Z")
}

// retroScheduleView computes the same full 14-day document as amq-board retro.
func retroScheduleView(state board.Snapshot, cfg board.FileConfig, now time.Time) (retroDocument, error) {
	if err := board.CheckFreshnessAt(board.Snapshot{Generation: state.Generation, PublishedAt: state.PublishedAt}, cfg.Board, now, board.Freshness{}); err != nil {
		return retroDocument{}, err
	}
	if err := state.EvidenceError(); err != nil {
		return retroDocument{}, err
	}
	return buildRetroDocument(state, cfg, "14d", false, now)
}
