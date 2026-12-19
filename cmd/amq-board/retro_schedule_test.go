package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/format"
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
		compute = func(_ context.Context, now time.Time) (retroDocument, error) {
			return retroDocument{RetroView: board.RetroView{Since: now.Add(-14 * 24 * time.Hour), Requests: 1, Seats: []board.RetroSeat{}}}, nil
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

func TestRetroDueSlot(t *testing.T) {
	for _, test := range []struct {
		name string
		run  func(*testing.T)
	}{
		{name: "local dates across DST", run: retroDueSlotUsesLocalDatesAcrossDST},
		{name: "first missed and future cases", run: retroDueSlotFirstMissedAndFutureCases},
		{name: "large move east runs once", run: retroDueSlotLargeMoveEastRunsOnce},
	} {
		t.Run(test.name, test.run)
	}
}

func TestRetroSchedulerClaims(t *testing.T) {
	for _, test := range []struct {
		name string
		run  func(*testing.T)
	}{
		{name: "concurrent runs compute once", run: retroSchedulerConcurrentRunsComputeOnce},
		{name: "stale claim cannot write or mail", run: retroSchedulerStaleClaimCannotWriteOrMail},
		{name: "crash after mail recovers without duplicate", run: retroSchedulerCrashAfterMailRecoversWithoutDuplicate},
		{name: "future claim is stale", run: retroSchedulerFutureClaimIsStale},
		{name: "idle sync writes no claim", run: retroSchedulerIdleSyncWritesNoClaim},
	} {
		t.Run(test.name, test.run)
	}
}

func TestRetroSchedulerFailuresAndMail(t *testing.T) {
	for _, test := range []struct {
		name string
		run  func(*testing.T)
	}{
		{name: "failure retries after one hour", run: retroSchedulerFailureRetriesAfterOneHour},
		{name: "future failure time", run: retroSchedulerIgnoresFutureFailureTime},
		{name: "mail deadline releases claim", run: retroSchedulerMailHasDeadlineAndReleasesClaim},
		{name: "claim wait reloads state", run: retroSchedulerReloadsStateAfterClaimWait},
	} {
		t.Run(test.name, test.run)
	}
}

func TestRetroSchedulerRunNow(t *testing.T) {
	for _, test := range []struct {
		name string
		run  func(*testing.T)
	}{
		{name: "anchor and mail", run: retroSchedulerRunNowLeavesAnchorAndSendsNoMail},
		{name: "scheduled failure", run: retroSchedulerRunNowPreservesScheduledFailure},
	} {
		t.Run(test.name, test.run)
	}
}

func TestRetroScheduleOutputCompatibility(t *testing.T) {
	for _, test := range []struct {
		name string
		run  func(*testing.T)
	}{
		{name: "text precedes review error", run: retroTextWritesHistoryBeforeReviewError},
		{name: "newer fields after downgrade", run: retroScheduleLoadAllowsNewerRetroFields},
		{name: "fourteen day document", run: retroScheduleViewMatchesFourteenDayWindow},
	} {
		t.Run(test.name, test.run)
	}
}

func retroDueSlotUsesLocalDatesAcrossDST(t *testing.T) {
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

func retroDueSlotFirstMissedAndFutureCases(t *testing.T) {
	zone := time.UTC
	current := time.Date(2026, 12, 7, 6, 30, 0, 0, zone)
	monthLater := time.Date(2026, 2, 9, 6, 30, 0, 0, zone)
	for _, test := range []struct {
		name    string
		last    time.Time
		hasLast bool
		now     time.Time
		want    time.Time
		due     bool
	}{
		{name: "first slot before Monday", now: current.Add(-time.Minute), want: time.Date(2026, 11, 30, 6, 30, 0, 0, zone), due: true},
		{name: "first slot on Monday", now: current, want: current, due: true},
		{name: "missed month", last: time.Date(2026, 1, 5, 6, 30, 0, 0, zone), hasLast: true, now: monthLater, want: monthLater, due: true},
		{name: "completed slot", last: monthLater, hasLast: true, now: monthLater},
		{name: "small clock rollback", last: current, hasLast: true, now: current.Add(-90 * time.Minute)},
		{name: "far future anchor", last: current.Add(15 * 24 * time.Hour), hasLast: true, now: current, want: current, due: true},
		{name: "fourteen day future anchor", last: current.Add(14 * 24 * time.Hour), hasLast: true, now: current},
	} {
		t.Run(test.name, func(t *testing.T) {
			var last *time.Time
			if test.hasLast {
				last = &test.last
			}
			slot, due := retroDueSlot(last, test.now, zone)
			if due != test.due || due && !slot.Equal(test.want) {
				t.Fatalf("retroDueSlot = %s, %t; want %s, %t", slot, due, test.want, test.due)
			}
		})
	}
}

// A large eastward zone move skipped a due local-date slot.
func retroDueSlotLargeMoveEastRunsOnce(t *testing.T) {
	west := retroScheduleLocation(t, "Etc/GMT+12")
	last := time.Date(2026, 12, 7, 6, 30, 0, 0, west).UTC()
	kiritimati := retroScheduleLocation(t, "Pacific/Kiritimati")
	now := time.Date(2026, 12, 21, 6, 30, 0, 0, kiritimati)
	if elapsed := now.UTC().Sub(last); elapsed != 12*24*time.Hour+22*time.Hour {
		t.Fatalf("test slot interval = %s, want 12 days 22 hours", elapsed)
	}
	slot, due := retroDueSlot(&last, now, kiritimati)
	if !due || !slot.Equal(now.UTC()) {
		t.Fatalf("large eastward move skipped the local slot: %s, %t", slot, due)
	}
	if _, due := retroDueSlot(&slot, now, kiritimati); due {
		t.Fatal("the zone change ran the same local slot twice")
	}
}

func retroSchedulerConcurrentRunsComputeOnce(t *testing.T) {
	store := newRetroScheduleStore(t.TempDir())
	mail := &retroScheduleFakeMail{}
	started := make(chan struct{})
	release := make(chan struct{})
	calls := 0
	scheduler := retroScheduleTestScheduler(store, mail, func(_ context.Context, now time.Time) (retroDocument, error) {
		calls++
		close(started)
		<-release
		return retroDocument{RetroView: board.RetroView{Since: now.Add(-14 * 24 * time.Hour), Seats: []board.RetroSeat{}}}, nil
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

func retroSchedulerStaleClaimCannotWriteOrMail(t *testing.T) {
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

func retroSchedulerCrashAfterMailRecoversWithoutDuplicate(t *testing.T) {
	dir := t.TempDir()
	store := newRetroScheduleStore(dir)
	mail := &retroScheduleFakeMail{}
	mail.afterSend = func() { _ = os.Chmod(dir, 0o500) }
	calls := 0
	scheduler := retroScheduleTestScheduler(store, mail, func(_ context.Context, now time.Time) (retroDocument, error) {
		calls++
		return retroDocument{RetroView: board.RetroView{Since: now.Add(-14 * 24 * time.Hour), Seats: []board.RetroSeat{}}}, nil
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

func retroSchedulerFailureRetriesAfterOneHour(t *testing.T) {
	store := newRetroScheduleStore(t.TempDir())
	mail := &retroScheduleFakeMail{}
	calls := 0
	scheduler := retroScheduleTestScheduler(store, mail, func(_ context.Context, now time.Time) (retroDocument, error) {
		calls++
		if calls == 1 {
			return retroDocument{}, errors.New("compute failed")
		}
		return retroDocument{RetroView: board.RetroView{Since: now.Add(-14 * 24 * time.Hour), Seats: []board.RetroSeat{}}}, nil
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

func retroSchedulerIgnoresFutureFailureTime(t *testing.T) {
	store := newRetroScheduleStore(t.TempDir())
	now := time.Date(2026, 12, 7, 6, 30, 0, 0, time.UTC)
	future := now.Add(2 * time.Hour)
	if err := writeRetroScheduleJSON(store.statePath(), retroScheduleState{Schema: retroScheduleSchema, LastFailure: &future}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	scheduler := retroScheduleTestScheduler(store, &retroScheduleFakeMail{}, func(_ context.Context, now time.Time) (retroDocument, error) {
		calls++
		return retroDocument{RetroView: board.RetroView{Since: now.Add(-14 * 24 * time.Hour), Seats: []board.RetroSeat{}}}, nil
	})
	if _, attempted, err := scheduler.Sync(context.Background(), now, time.UTC); err != nil || !attempted || calls != 1 {
		t.Fatalf("future failure throttled the run: attempted %t, err %v, calls %d", attempted, err, calls)
	}
}

func retroSchedulerRunNowLeavesAnchorAndSendsNoMail(t *testing.T) {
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

type retroScheduleBlockingMail struct {
	started   chan struct{}
	release   chan struct{}
	startOnce sync.Once
	mu        sync.Mutex
	sends     int
}

func (m *retroScheduleBlockingMail) HasSlot(context.Context, string) (bool, error) {
	return false, nil
}

func (m *retroScheduleBlockingMail) SendRetro(ctx context.Context, _ string) error {
	m.startOnce.Do(func() { close(m.started) })
	select {
	case <-m.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	m.mu.Lock()
	m.sends++
	m.mu.Unlock()
	return nil
}

type retroScheduleRunResult struct {
	state     retroScheduleState
	attempted bool
	err       error
}

func retroScheduleAwaitRun(t *testing.T, result <-chan retroScheduleRunResult) retroScheduleRunResult {
	t.Helper()
	select {
	case got := <-result:
		return got
	case <-time.After(2 * time.Second):
		t.Fatal("retro schedule run did not finish")
		return retroScheduleRunResult{}
	}
}

// A run waiting for mail used pre-claim state and restored an old anchor.
func retroSchedulerReloadsStateAfterClaimWait(t *testing.T) {
	for _, second := range []string{"scheduled", "manual"} {
		t.Run(second, func(t *testing.T) {
			store := newRetroScheduleStore(t.TempDir())
			mail := &retroScheduleBlockingMail{started: make(chan struct{}), release: make(chan struct{})}
			var mu sync.Mutex
			calls := 0
			scheduler := retroScheduleTestScheduler(store, mail, func(_ context.Context, now time.Time) (retroDocument, error) {
				mu.Lock()
				calls++
				mu.Unlock()
				return retroDocument{RetroView: board.RetroView{Since: now.Add(-14 * 24 * time.Hour), Seats: []board.RetroSeat{}}}, nil
			})
			now := time.Date(2026, 12, 21, 6, 30, 0, 0, time.UTC)
			firstResult := make(chan retroScheduleRunResult, 1)
			go func() {
				state, attempted, err := scheduler.Sync(context.Background(), now, time.UTC)
				firstResult <- retroScheduleRunResult{state: state, attempted: attempted, err: err}
			}()
			select {
			case <-mail.started:
			case <-time.After(2 * time.Second):
				t.Fatal("first run did not reach mail")
			}

			enteredAcquire := make(chan struct{})
			continueAcquire := make(chan struct{})
			scheduler.store.beforeAcquire = func() {
				close(enteredAcquire)
				<-continueAcquire
			}
			secondResult := make(chan retroScheduleRunResult, 1)
			go func() {
				var state retroScheduleState
				var attempted bool
				var err error
				if second == "manual" {
					state, attempted, err = scheduler.RunNow(context.Background(), now, time.UTC)
				} else {
					state, attempted, err = scheduler.Sync(context.Background(), now, time.UTC)
				}
				secondResult <- retroScheduleRunResult{state: state, attempted: attempted, err: err}
			}()
			select {
			case <-enteredAcquire:
			case <-time.After(2 * time.Second):
				t.Fatal("second run did not reach the claim boundary")
			}
			close(continueAcquire)
			close(mail.release)
			first := retroScheduleAwaitRun(t, firstResult)
			secondRun := retroScheduleAwaitRun(t, secondResult)
			if first.err != nil || !first.attempted || secondRun.err != nil {
				t.Fatalf("first = %+v, second = %+v", first, secondRun)
			}
			wantCalls, wantAttempted := 1, false
			if second == "manual" {
				wantCalls, wantAttempted = 2, true
			}
			mu.Lock()
			gotCalls := calls
			mu.Unlock()
			if gotCalls != wantCalls || secondRun.attempted != wantAttempted {
				t.Fatalf("second run calls = %d, attempted %t; want %d, %t", gotCalls, secondRun.attempted, wantCalls, wantAttempted)
			}
			stored, err := store.Load()
			if err != nil || stored.LastSlot == nil || !stored.LastSlot.Equal(now) {
				t.Fatalf("stored anchor = %+v, err %v; want %s", stored.LastSlot, err, now)
			}
			mail.mu.Lock()
			sends := mail.sends
			mail.mu.Unlock()
			if sends != 1 {
				t.Fatalf("mail sends = %d, want 1", sends)
			}
		})
	}
}

type retroScheduleDeadlineMail struct{}

func (retroScheduleDeadlineMail) HasSlot(ctx context.Context, _ string) (bool, error) {
	if _, ok := ctx.Deadline(); !ok {
		return false, errors.New("mail context has no deadline")
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return false, errors.New("mail context was not canceled")
}

func (retroScheduleDeadlineMail) SendRetro(context.Context, string) error {
	return errors.New("canceled mail called SendRetro")
}

// Cancelled mail left the repository lock and claim held.
func retroSchedulerMailHasDeadlineAndReleasesClaim(t *testing.T) {
	store := newRetroScheduleStore(t.TempDir())
	scheduler := retroScheduleTestScheduler(store, retroScheduleDeadlineMail{}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	now := time.Date(2026, 12, 21, 6, 30, 0, 0, time.UTC)
	if _, attempted, err := scheduler.Sync(ctx, now, time.UTC); !attempted || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled mail attempted %t, err %v", attempted, err)
	}
	if _, attempted, err := scheduler.RunNow(context.Background(), now.Add(time.Minute), time.UTC); !attempted || err != nil {
		t.Fatalf("run after canceled mail attempted %t, err %v", attempted, err)
	}
}

// Manual results moved or cleared scheduled back-off.
func retroSchedulerRunNowPreservesScheduledFailure(t *testing.T) {
	for _, computeFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("compute_fails_%t", computeFails), func(t *testing.T) {
			store := newRetroScheduleStore(t.TempDir())
			now := time.Date(2026, 12, 21, 6, 30, 0, 0, time.UTC)
			anchor := now.AddDate(0, 0, -14)
			failure := now.Add(-30 * time.Minute)
			if err := writeRetroScheduleJSON(store.statePath(), retroScheduleState{Schema: retroScheduleSchema, LastSlot: &anchor, LastFailure: &failure}); err != nil {
				t.Fatal(err)
			}
			calls := 0
			scheduler := retroScheduleTestScheduler(store, &retroScheduleFakeMail{}, func(_ context.Context, now time.Time) (retroDocument, error) {
				calls++
				if computeFails {
					return retroDocument{}, errors.New("manual compute failed")
				}
				return retroDocument{RetroView: board.RetroView{Since: now.Add(-14 * 24 * time.Hour), Seats: []board.RetroSeat{}}}, nil
			})
			_, attempted, err := scheduler.RunNow(context.Background(), now, time.UTC)
			if !attempted || (err != nil) != computeFails {
				t.Fatalf("RunNow attempted %t, err %v", attempted, err)
			}
			stored, loadErr := store.Load()
			if loadErr != nil || stored.LastFailure == nil || !stored.LastFailure.Equal(failure) {
				t.Fatalf("scheduled failure = %v, err %v; want %s", stored.LastFailure, loadErr, failure)
			}
			if _, attempted, err := scheduler.Sync(context.Background(), now.Add(10*time.Minute), time.UTC); attempted || err != nil || calls != 1 {
				t.Fatalf("scheduled retry attempted %t, calls %d, err %v", attempted, calls, err)
			}
		})
	}
}

// A future claim blocked recovery after the clock moved back.
func retroSchedulerFutureClaimIsStale(t *testing.T) {
	store := newRetroScheduleStore(t.TempDir())
	now := time.Date(2026, 12, 21, 6, 30, 0, 0, time.UTC)
	claim := retroScheduleClaim{Schema: retroScheduleClaimSchema, Token: "future", ClaimedAt: now.Add(24 * time.Hour)}
	if err := writeRetroScheduleJSON(store.claimPath(), claim); err != nil {
		t.Fatal(err)
	}
	got, acquired, err := store.acquire(now)
	if err != nil || !acquired || got.Token == claim.Token || !got.ClaimedAt.Equal(now) {
		t.Fatalf("future claim acquire = %+v, %t, %v", got, acquired, err)
	}
}

func retroSchedulerIdleSyncWritesNoClaim(t *testing.T) {
	store := newRetroScheduleStore(t.TempDir())
	now := time.Date(2026, 12, 21, 7, 30, 0, 0, time.UTC)
	anchor := time.Date(2026, 12, 21, 6, 30, 0, 0, time.UTC)
	if err := writeRetroScheduleJSON(store.statePath(), retroScheduleState{Schema: retroScheduleSchema, LastSlot: &anchor}); err != nil {
		t.Fatal(err)
	}
	store.beforeAcquire = func() { t.Fatal("idle Sync acquired a claim") }
	scheduler := retroScheduleTestScheduler(store, &retroScheduleFakeMail{}, nil)
	if _, attempted, err := scheduler.Sync(context.Background(), now, time.UTC); attempted || err != nil {
		t.Fatalf("idle Sync attempted %t, err %v", attempted, err)
	}
	if _, err := os.Stat(store.claimPath()); !os.IsNotExist(err) {
		t.Fatalf("idle Sync left a claim file: %v", err)
	}
}

// Text output disappeared when review failed after history was written.
func retroTextWritesHistoryBeforeReviewError(t *testing.T) {
	state := retroCommandFixture()
	now := state.PublishedAt
	cfg := board.FileConfig{Board: state.Input.Config}
	wantCode := 0
	wantOut, wantErr := captureTestOutput(t, func() {
		wantCode = retroPublishedAtReviews(state, cfg, "0d", false, false, false, board.Freshness{}, now)
	})
	if wantCode != 0 || wantOut == "" || wantErr != "" {
		t.Fatalf("text fixture code %d, stdout %q, stderr %q", wantCode, wantOut, wantErr)
	}
	code := 0
	gotOut, gotErr := captureTestOutput(t, func() {
		code = retroPublishedAtReviews(state, cfg, "0d", false, false, true, board.Freshness{}, now)
	})
	if code != exitGeneral || gotOut != wantOut || !strings.Contains(gotErr, "model history requires since < until") {
		t.Fatalf("review error code %d, stdout %q, stderr %q", code, gotOut, gotErr)
	}
}

// A downgrade rejected newer nested Retro fields.
func retroScheduleLoadAllowsNewerRetroFields(t *testing.T) {
	store := newRetroScheduleStore(t.TempDir())
	raw := []byte(`{"schema":"amq/board-retro-schedule/v1","result":{"ran_at":"2026-12-21T06:30:00Z","view":{"since":"2026-12-07T06:30:00Z","requests":7,"future_retro_field":{"value":1}}}}`)
	if err := os.WriteFile(store.statePath(), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	state, err := store.Load()
	if err != nil || state.Result == nil || state.Result.View == nil || state.Result.View.Requests != 7 {
		t.Fatalf("forward-compatible state = %+v, err %v", state, err)
	}
}

// Stored results diverged from the full CLI JSON document.
func retroScheduleViewMatchesFourteenDayWindow(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AMQ_GLOBAL_ROOT", t.TempDir())
	t.Setenv("AM_ROOT", t.TempDir())
	now := ownerAuditCommandNow
	state := ownerAuditCommandState()
	ownerAuditCommandReview(&state, "2026-01-02T03-04-05.006Z_pid123_abcd1234", 1)
	ownerAuditCommandMessage(&state, "batch", "audit", format.KindQuestion, now.Add(-time.Hour), []string{board.OwnerAuditLabel})
	ownerAuditCommandMessage(&state, "answer", "audit", format.KindDecision, now.Add(-30*time.Minute), []string{"done"}, "batch")
	cfg := board.DefaultFileConfig()
	view, err := retroScheduleView(state, cfg, now)
	if err != nil {
		t.Fatal(err)
	}
	if !view.Since.Equal(now.Add(-14*24*time.Hour)) || len(view.OwnerAudits) == 0 {
		t.Fatalf("retro since = %s, owner audits = %d", view.Since, len(view.OwnerAudits))
	}
	code := 0
	output := captureTestStdout(t, func() {
		code = retroPublishedAtReviews(state, cfg, "14d", true, false, false, board.Freshness{}, now)
	})
	var command struct {
		retroDocument
	}
	if code != 0 || json.Unmarshal([]byte(output), &command) != nil {
		t.Fatalf("retro JSON exit = %d, output = %s", code, output)
	}
	encoded, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	var stored retroDocument
	if err := json.Unmarshal(encoded, &stored); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stored, command.retroDocument) {
		t.Fatalf("scheduled document = %#v, command document = %#v", stored, command.retroDocument)
	}
}
