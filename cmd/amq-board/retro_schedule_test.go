package main

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

type retroScheduleFakeMail struct {
	mu        sync.Mutex
	labels    map[string]bool
	sends     []string
	afterSend func()
}

func (m *retroScheduleFakeMail) HasSlot(_ context.Context, label string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.labels[label], nil
}

func (m *retroScheduleFakeMail) SendRetro(_ context.Context, label string) error {
	m.mu.Lock()
	if m.labels == nil {
		m.labels = map[string]bool{}
	}
	m.labels[label] = true
	m.sends = append(m.sends, label)
	after := m.afterSend
	m.mu.Unlock()
	if after != nil {
		after()
	}
	return nil
}

func (m *retroScheduleFakeMail) sent() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.sends...)
}

func retroScheduleTestScheduler(store retroScheduleStore, mail retroScheduleMailbox, compute retroScheduleCompute) *retroScheduler {
	if compute == nil {
		compute = func(_ context.Context, now time.Time) (board.RetroView, error) {
			return board.RetroView{Since: now.Add(-14 * 24 * time.Hour), Requests: 1, Seats: []board.RetroSeat{}}, nil
		}
	}
	return &retroScheduler{store: store, compute: compute, mail: mail}
}

func retroScheduleLocation(t *testing.T, name string) *time.Location {
	t.Helper()
	zone, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return zone
}

func TestRetroDueSlotUsesLocalDatesAcrossDST(t *testing.T) {
	for _, test := range []struct {
		name   string
		zone   string
		last   [6]int
		before [6]int
		due    [6]int
	}{
		{name: "New York spring", zone: "America/New_York", last: [6]int{2026, 2, 23, 6, 30, 0}, before: [6]int{2026, 3, 8, 6, 30, 0}, due: [6]int{2026, 3, 9, 6, 30, 0}},
		{name: "New York fall", zone: "America/New_York", last: [6]int{2026, 10, 26, 6, 30, 0}, before: [6]int{2026, 11, 8, 6, 30, 0}, due: [6]int{2026, 11, 9, 6, 30, 0}},
		{name: "London spring", zone: "Europe/London", last: [6]int{2026, 3, 16, 6, 30, 0}, before: [6]int{2026, 3, 29, 6, 30, 0}, due: [6]int{2026, 3, 30, 6, 30, 0}},
		{name: "London fall", zone: "Europe/London", last: [6]int{2026, 10, 12, 6, 30, 0}, before: [6]int{2026, 10, 25, 6, 30, 0}, due: [6]int{2026, 10, 26, 6, 30, 0}},
		{name: "midnight DST spring", zone: "America/Santiago", last: [6]int{2026, 8, 24, 6, 30, 0}, before: [6]int{2026, 9, 6, 6, 30, 0}, due: [6]int{2026, 9, 7, 6, 30, 0}},
		{name: "midnight DST fall", zone: "America/Santiago", last: [6]int{2026, 3, 23, 6, 30, 0}, before: [6]int{2026, 4, 5, 6, 30, 0}, due: [6]int{2026, 4, 6, 6, 30, 0}},
	} {
		t.Run(test.name, func(t *testing.T) {
			zone := retroScheduleLocation(t, test.zone)
			at := func(parts [6]int) time.Time {
				return time.Date(parts[0], time.Month(parts[1]), parts[2], parts[3], parts[4], parts[5], 0, zone)
			}
			last := at(test.last).UTC()
			if slot, due := retroDueSlot(&last, at(test.before), zone); due {
				t.Fatalf("ran before the 13-day local-date boundary at %s", slot)
			}
			slot, due := retroDueSlot(&last, at(test.due), zone)
			if !due || !slot.Equal(at(test.due).UTC()) {
				t.Fatalf("due slot = %s, %t; want %s", slot, due, at(test.due).UTC())
			}
		})
	}
}

func TestRetroDueSlotFirstMissedAndFutureCases(t *testing.T) {
	zone := time.UTC
	beforeMonday := time.Date(2026, 12, 7, 6, 29, 0, 0, zone)
	wantPrevious := time.Date(2026, 11, 30, 6, 30, 0, 0, zone)
	if slot, due := retroDueSlot(nil, beforeMonday, zone); !due || !slot.Equal(wantPrevious) {
		t.Fatalf("first slot before Monday 06:30 = %s, %t", slot, due)
	}
	onMonday := beforeMonday.Add(time.Minute)
	wantCurrent := time.Date(2026, 12, 7, 6, 30, 0, 0, zone)
	if slot, due := retroDueSlot(nil, onMonday, zone); !due || !slot.Equal(wantCurrent) {
		t.Fatalf("first slot at Monday 06:30 = %s, %t", slot, due)
	}

	missed := time.Date(2026, 1, 5, 6, 30, 0, 0, zone)
	monthLater := time.Date(2026, 2, 9, 6, 30, 0, 0, zone)
	latest, due := retroDueSlot(&missed, monthLater, zone)
	if !due || !latest.Equal(monthLater) {
		t.Fatalf("missed month due slot = %s, %t", latest, due)
	}
	if _, due := retroDueSlot(&latest, monthLater, zone); due {
		t.Fatal("the latest completed slot ran twice")
	}

	if _, due := retroDueSlot(&wantCurrent, wantCurrent.Add(-90*time.Minute), zone); due {
		t.Fatal("a clock moved back a few hours repeated the stored slot")
	}
	farFuture := wantCurrent.Add(15 * 24 * time.Hour)
	if slot, due := retroDueSlot(&farFuture, wantCurrent, zone); !due || !slot.Equal(wantCurrent) {
		t.Fatalf("far-future anchor was not ignored: %s, %t", slot, due)
	}
	fourteenDays := wantCurrent.Add(14 * 24 * time.Hour)
	if _, due := retroDueSlot(&fourteenDays, wantCurrent, zone); due {
		t.Fatal("an anchor exactly 14 days ahead was ignored")
	}
}

func TestRetroDueSlotLargeMoveEastRunsOnce(t *testing.T) {
	losAngeles := retroScheduleLocation(t, "America/Los_Angeles")
	last := time.Date(2026, 12, 7, 6, 30, 0, 0, losAngeles).UTC()
	kiritimati := retroScheduleLocation(t, "Pacific/Kiritimati")
	before := time.Date(2026, 12, 20, 6, 30, 0, 0, kiritimati)
	if _, due := retroDueSlot(&last, before, kiritimati); due {
		t.Fatal("the moved zone ran before local day 13")
	}
	now := time.Date(2026, 12, 21, 6, 30, 0, 0, kiritimati)
	slot, due := retroDueSlot(&last, now, kiritimati)
	if !due || !slot.Equal(now.UTC()) {
		t.Fatalf("large eastward move skipped the local slot: %s, %t", slot, due)
	}
	if _, due := retroDueSlot(&slot, now, kiritimati); due {
		t.Fatal("the zone change ran the same local slot twice")
	}
}

func TestRetroSchedulerConcurrentRunsComputeOnce(t *testing.T) {
	store := newRetroScheduleStore(t.TempDir())
	mail := &retroScheduleFakeMail{}
	started := make(chan struct{})
	release := make(chan struct{})
	calls := 0
	scheduler := retroScheduleTestScheduler(store, mail, func(_ context.Context, now time.Time) (board.RetroView, error) {
		calls++
		close(started)
		<-release
		return board.RetroView{Since: now.Add(-14 * 24 * time.Hour), Seats: []board.RetroSeat{}}, nil
	})
	now := time.Date(2026, 12, 7, 6, 30, 0, 0, time.UTC)
	type outcome struct {
		attempted bool
		err       error
	}
	first := make(chan outcome, 1)
	go func() {
		_, attempted, err := scheduler.Sync(context.Background(), now, time.UTC)
		first <- outcome{attempted: attempted, err: err}
	}()
	<-started
	_, attempted, err := scheduler.Sync(context.Background(), now, time.UTC)
	if err != nil || attempted {
		t.Fatalf("concurrent Sync = attempted %t, err %v", attempted, err)
	}
	close(release)
	if got := <-first; got.err != nil || !got.attempted {
		t.Fatalf("first Sync = %+v", got)
	}
	final, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || len(mail.sent()) != 1 || final.LastSlot == nil {
		t.Fatalf("compute calls = %d, mail = %v, state = %+v", calls, mail.sent(), final)
	}
}

func TestRetroSchedulerStaleClaimCannotWriteOrMail(t *testing.T) {
	store := newRetroScheduleStore(t.TempDir())
	now := time.Date(2026, 12, 7, 6, 30, 0, 0, time.UTC)
	old, acquired, err := store.acquire(now.Add(-11 * time.Minute))
	if err != nil || !acquired {
		t.Fatalf("old claim = %+v, %t, %v", old, acquired, err)
	}
	current, acquired, err := store.acquire(now)
	if err != nil || !acquired || current.Token == old.Token {
		t.Fatalf("takeover = %+v, %t, %v", current, acquired, err)
	}
	mail := &retroScheduleFakeMail{}
	state := retroScheduleState{Schema: retroScheduleSchema}
	if err := store.complete(old, state, func() error { return mail.SendRetro(context.Background(), "retro-slot-stale") }); err == nil {
		t.Fatal("expired claim completed")
	}
	if len(mail.sent()) != 0 {
		t.Fatalf("expired claim sent mail: %v", mail.sent())
	}
	if _, err := os.Stat(store.statePath()); !os.IsNotExist(err) {
		t.Fatalf("expired claim wrote state: %v", err)
	}
}

func TestRetroSchedulerCrashAfterMailRecoversWithoutDuplicate(t *testing.T) {
	dir := t.TempDir()
	store := newRetroScheduleStore(dir)
	mail := &retroScheduleFakeMail{}
	mail.afterSend = func() { _ = os.Chmod(dir, 0o500) }
	calls := 0
	scheduler := retroScheduleTestScheduler(store, mail, func(_ context.Context, now time.Time) (board.RetroView, error) {
		calls++
		return board.RetroView{Since: now.Add(-14 * 24 * time.Hour), Seats: []board.RetroSeat{}}, nil
	})
	now := time.Date(2026, 12, 7, 6, 30, 0, 0, time.UTC)
	if _, attempted, err := scheduler.Sync(context.Background(), now, time.UTC); !attempted || err == nil {
		t.Fatalf("crashed Sync = attempted %t, err %v", attempted, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	mail.afterSend = nil
	state, attempted, err := scheduler.Sync(context.Background(), now.Add(11*time.Minute), time.UTC)
	if err != nil || !attempted {
		t.Fatalf("recovery Sync = attempted %t, err %v", attempted, err)
	}
	if calls != 2 || len(mail.sent()) != 1 || state.LastSlot == nil {
		t.Fatalf("calls = %d, sends = %v, state = %+v", calls, mail.sent(), state)
	}
}

func TestRetroSchedulerFailureRetriesAfterOneHour(t *testing.T) {
	store := newRetroScheduleStore(t.TempDir())
	mail := &retroScheduleFakeMail{}
	calls := 0
	scheduler := retroScheduleTestScheduler(store, mail, func(_ context.Context, now time.Time) (board.RetroView, error) {
		calls++
		if calls == 1 {
			return board.RetroView{}, errors.New("compute failed")
		}
		return board.RetroView{Since: now.Add(-14 * 24 * time.Hour), Seats: []board.RetroSeat{}}, nil
	})
	now := time.Date(2026, 12, 7, 6, 30, 0, 0, time.UTC)
	state, attempted, err := scheduler.Sync(context.Background(), now, time.UTC)
	if !attempted || err == nil || state.LastSlot != nil || state.LastFailure == nil || state.Result == nil || state.Result.Error != "compute failed" {
		t.Fatalf("failed Sync = %+v, attempted %t, err %v", state, attempted, err)
	}
	if _, attempted, err := scheduler.Sync(context.Background(), now.Add(59*time.Minute), time.UTC); err != nil || attempted {
		t.Fatalf("early retry = attempted %t, err %v", attempted, err)
	}
	state, attempted, err = scheduler.Sync(context.Background(), now.Add(61*time.Minute), time.UTC)
	if err != nil || !attempted || calls != 2 || state.LastSlot == nil || state.LastFailure != nil {
		t.Fatalf("hourly retry = %+v, attempted %t, err %v, calls %d", state, attempted, err, calls)
	}
}

func TestRetroSchedulerIgnoresFutureFailureTime(t *testing.T) {
	store := newRetroScheduleStore(t.TempDir())
	now := time.Date(2026, 12, 7, 6, 30, 0, 0, time.UTC)
	future := now.Add(2 * time.Hour)
	if err := writeRetroScheduleJSON(store.statePath(), retroScheduleState{Schema: retroScheduleSchema, LastFailure: &future}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	scheduler := retroScheduleTestScheduler(store, &retroScheduleFakeMail{}, func(_ context.Context, now time.Time) (board.RetroView, error) {
		calls++
		return board.RetroView{Since: now.Add(-14 * 24 * time.Hour), Seats: []board.RetroSeat{}}, nil
	})
	if _, attempted, err := scheduler.Sync(context.Background(), now, time.UTC); err != nil || !attempted || calls != 1 {
		t.Fatalf("future failure throttled the run: attempted %t, err %v, calls %d", attempted, err, calls)
	}
}

func TestRetroSchedulerRunNowLeavesAnchorAndSendsNoMail(t *testing.T) {
	store := newRetroScheduleStore(t.TempDir())
	anchor := time.Date(2026, 12, 7, 6, 30, 0, 0, time.UTC)
	if err := writeRetroScheduleJSON(store.statePath(), retroScheduleState{Schema: retroScheduleSchema, LastSlot: &anchor}); err != nil {
		t.Fatal(err)
	}
	mail := &retroScheduleFakeMail{}
	scheduler := retroScheduleTestScheduler(store, mail, nil)
	now := anchor.Add(24 * time.Hour)
	state, attempted, err := scheduler.RunNow(context.Background(), now, time.UTC)
	if err != nil || !attempted || state.LastSlot == nil || !state.LastSlot.Equal(anchor) {
		t.Fatalf("RunNow = %+v, attempted %t, err %v", state, attempted, err)
	}
	if len(mail.sent()) != 0 || state.Result == nil || !state.Result.Manual || !state.Result.RanAt.Equal(now) {
		t.Fatalf("RunNow mail = %v, result = %+v", mail.sent(), state.Result)
	}
}

func TestRetroScheduleViewMatchesFourteenDayWindow(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	state := board.Snapshot{Generation: 1, PublishedAt: now, Input: board.Input{Config: board.DefaultConfig()}}
	view, err := retroScheduleView(state, board.FileConfig{Board: board.DefaultConfig()}, now)
	if err != nil {
		t.Fatal(err)
	}
	if !view.Since.Equal(now.Add(-14 * 24 * time.Hour)) {
		t.Fatalf("retro since = %s", view.Since)
	}
}
