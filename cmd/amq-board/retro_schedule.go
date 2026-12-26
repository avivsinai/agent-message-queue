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

// retroScheduleResult records one run. It keeps no retro document: no page
// reads one, and amq-board retro computes its own. Older state files that
// still hold a "view" load, and the view is ignored.
type retroScheduleResult struct {
	Slot  *time.Time `json:"slot,omitempty"`
	RanAt time.Time  `json:"ran_at"`
	Error string     `json:"error,omitempty"`
}

type retroScheduleCompute func(context.Context, time.Time) (retroDocument, error)

type retroScheduleMailbox interface {
	// HasSlot checks new and current owner mailbox messages and returns when
	// ctx ends.
	HasSlot(context.Context, string) (bool, error)
	// SendRetro sends "Your weekly retro is ready" with the slot label.
	SendRetro(context.Context, string) error
}

type retroScheduler struct {
	store   retroScheduleStore
	compute retroScheduleCompute
	mail    retroScheduleMailbox
	config  *retroScheduleConfigState
}

// retroScheduleDue is the latest scheduled slot to run now: one is due and
// the last failure is older than the retry delay.
func retroScheduleDue(state retroScheduleState, now time.Time, zone *time.Location) (time.Time, bool) {
	if state.LastFailure != nil && !state.LastFailure.After(now) && now.Before(state.LastFailure.Add(retroScheduleRetryDelay)) {
		return time.Time{}, false
	}
	return retroDueSlot(state.LastSlot, now, zone)
}

// Sync computes only the latest due scheduled slot. Views call store.Load
// directly; this method is for the sync/serve loop only.
func (s *retroScheduler) Sync(ctx context.Context, now time.Time, zone *time.Location) (retroScheduleState, bool, error) {
	s.config.load()
	if zone == nil {
		zone = time.Local
	}
	preview, err := s.store.Load()
	if err != nil {
		return retroScheduleState{}, false, err
	}
	if _, due := retroScheduleDue(preview, now, zone); !due {
		return preview, false, nil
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
	// Another process may have run the slot while this one waited for the claim.
	slot, due := retroScheduleDue(state, now, zone)
	if !due {
		return release()
	}
	utc := slot.UTC()
	result := retroScheduleResult{Slot: &utc, RanAt: now.UTC()}
	if s.compute == nil {
		err = errors.New("retro schedule compute is not configured")
	} else {
		// The run computes the retro once, so a retro that cannot be built
		// fails the slot and retries instead of mailing.
		_, err = s.compute(ctx, now)
	}
	lastSlot := state.LastSlot
	fail := func(runErr error) (retroScheduleState, bool, error) {
		failure := now.UTC()
		state.LastSlot = lastSlot
		state.LastFailure = &failure
		result.Error = runErr.Error()
		state.Result = &result
		if completeErr := s.store.complete(claim, state, nil); completeErr != nil {
			return state, true, errors.Join(runErr, completeErr)
		}
		return state, true, runErr
	}
	if err != nil {
		return fail(err)
	}
	state.LastFailure = nil
	state.LastSlot = &utc
	state.Result = &result
	mail := func() error {
		if !s.config.retroMail {
			return nil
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
	if err := s.store.complete(claim, state, mail); err != nil {
		return fail(err)
	}
	return state, true, nil
}

func retroDueSlot(last *time.Time, now time.Time, zone *time.Location) (time.Time, bool) {
	latest := retroLatestSlot(now, zone)
	if last == nil || last.After(now) && last.Sub(now) > 7*24*time.Hour {
		return latest, true
	}
	lastDate := retroScheduleDate(*last, zone)
	latestDate := retroScheduleDate(latest, zone)
	if latestDate.Sub(lastDate) >= 6*24*time.Hour {
		return latest, true
	}
	return time.Time{}, false
}

func retroLatestSlot(now time.Time, zone *time.Location) time.Time {
	local := now.In(zone)
	year, month, date := local.Date()
	slot := time.Date(year, month, date-int(local.Weekday()), 6, 30, 0, 0, zone)
	if local.Before(slot) {
		slot = time.Date(year, month, date-int(local.Weekday())-7, 6, 30, 0, 0, zone)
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

// retroScheduleView computes the same full seven-day document as amq-board retro --since 7d.
func retroScheduleView(state board.Snapshot, cfg board.FileConfig, now time.Time) (retroDocument, error) {
	if err := board.CheckFreshnessAt(board.Snapshot{Generation: state.Generation, PublishedAt: state.PublishedAt}, cfg.Board, now, board.Freshness{}); err != nil {
		return retroDocument{}, err
	}
	if err := state.EvidenceError(); err != nil {
		return retroDocument{}, err
	}
	return buildRetroDocument(state, cfg, "7d", false, now)
}
