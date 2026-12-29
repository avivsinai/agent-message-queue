package wip

import (
	"bytes"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"runtime"
	"slices"
	"sort"
	"sync"
	"testing"
	"time"
)

// simSeatConfig defines one simulated seat's true physical capacity and behavior.
type simSeatConfig struct {
	Name                   string
	TrueCapacity           int
	ConfirmedWorkers       int
	Live                   bool
	PullOnlyWhenWorkerFree bool // true when seat only pulls when a worker is physically idle
	BuildDuration          func(rng *rand.Rand) time.Duration
	FirstEvidenceLag       time.Duration
	QuotaFn                func(now time.Time) *QuotaObservation
	ReworkBounceProb       float64 // probability a reviewed PR bounces back for rework
	EmitRework             bool    // emit ReworkEvent on every review completion
	EmitFirstEvidence      bool
}

// simConfig parameterizes a fast, deterministic discrete-event fleet simulation.
type simConfig struct {
	Seed            uint64
	Profile         Profile
	Tick            time.Duration // snapshot cadence
	Warmup          time.Duration
	Measure         time.Duration
	Seats           []simSeatConfig
	ReviewerCount   int
	ReviewDuration  time.Duration
	MergerCount     int
	MergeDuration   time.Duration
	WorkUnitsPerJob float64 // 1.0 normally, 0.1 for 10x bead splitting
	ReadyQueueEmpty bool
	ExtraItems      []ItemObservation
	ExternalBoardFn func(now time.Time) *ExternalPressure
	OnTick          func(now time.Time, cfg *simRuntime)
}

type simJob struct {
	ID             string
	Seat           string
	WorkUnits      float64
	CreatedAt      time.Time
	StartedAt      time.Time
	FirstEvidAt    time.Time
	FirstEvidSent  bool
	BuildDur       time.Duration
	BuildDoneAt    time.Time
	ReviewQueuedAt time.Time
	ReviewStartAt  time.Time
	ReviewDoneAt   time.Time
	MergeQueuedAt  time.Time
	MergeStartAt   time.Time
	MergeDoneAt    time.Time
	Forced         bool
}

type simRuntime struct {
	cfg             simConfig
	rng             *rand.Rand
	state           State
	decision        Decision
	seats           map[string]*simSeatConfig
	seatOrder       []string
	reviewerCount   int
	reviewDuration  time.Duration
	mergerCount     int
	mergeDuration   time.Duration
	readyQueueEmpty bool

	nextJobID     int
	rrCursor      int
	seatQueued    map[string][]*simJob
	seatRunning   map[string][]*simJob
	reviewQueue   []*simJob
	reviewRunning []*simJob
	mergeQueue    []*simJob
	mergeRunning  []*simJob

	// Measurement window metrics (collected for t >= start + Warmup).
	measureStart       time.Time
	deliveries         int
	deliveredWork      float64
	reviewWaits        []time.Duration
	boardCuts          int
	boardTargetDrops   int
	seatCuts           map[string]int
	drainRefusals      int
	admittedBySeat     map[string]int
	maxBuildDurSampled time.Duration
	idleSlotsSeen      int
}

func newSimRuntime(cfg simConfig) *simRuntime {
	if cfg.Tick <= 0 {
		cfg.Tick = time.Minute
	}
	if cfg.WorkUnitsPerJob <= 0 {
		cfg.WorkUnitsPerJob = 1.0
	}
	if cfg.MergerCount <= 0 {
		cfg.MergerCount = 2
	}
	if cfg.MergeDuration <= 0 {
		cfg.MergeDuration = 3 * time.Minute
	}
	rt := &simRuntime{
		cfg:             cfg,
		rng:             rand.New(rand.NewPCG(cfg.Seed, cfg.Seed^0x9e3779b97f4a7c15)),
		state:           NewState(),
		seats:           make(map[string]*simSeatConfig, len(cfg.Seats)),
		seatOrder:       make([]string, 0, len(cfg.Seats)),
		reviewerCount:   cfg.ReviewerCount,
		reviewDuration:  cfg.ReviewDuration,
		mergerCount:     cfg.MergerCount,
		mergeDuration:   cfg.MergeDuration,
		readyQueueEmpty: cfg.ReadyQueueEmpty,
		seatQueued:      make(map[string][]*simJob),
		seatRunning:     make(map[string][]*simJob),
		seatCuts:        make(map[string]int),
		admittedBySeat:  make(map[string]int),
	}
	for i := range cfg.Seats {
		sc := cfg.Seats[i]
		if sc.FirstEvidenceLag <= 0 {
			sc.FirstEvidenceLag = 2 * time.Minute
		}
		rt.seats[sc.Name] = &sc
		rt.seatOrder = append(rt.seatOrder, sc.Name)
	}
	sort.Strings(rt.seatOrder)
	return rt
}

func (rt *simRuntime) run(start time.Time) {
	rt.measureStart = start.Add(rt.cfg.Warmup)
	end := rt.measureStart.Add(rt.cfg.Measure)

	for now := start; !now.After(end); now = now.Add(rt.cfg.Tick) {
		if rt.cfg.OnTick != nil {
			rt.cfg.OnTick(now, rt)
		}

		var acks []AckEvent
		var waitComps []WaitCompletion
		var reworkEvents []ReworkEvent

		// 1. Progress builders: first-evidence touches, completions, and internal wake pickup.
		for _, name := range rt.seatOrder {
			sc := rt.seats[name]
			if !sc.Live {
				continue
			}

			var stillRunning []*simJob
			for _, job := range rt.seatRunning[name] {
				if sc.EmitFirstEvidence && !job.FirstEvidSent && !job.FirstEvidAt.After(now) {
					job.FirstEvidSent = true
					acks = append(acks, AckEvent{
						ID:     "evid-" + job.ID,
						TaskID: job.ID,
						Seat:   name,
						Kind:   AckFirstEvidence,
						Forced: job.Forced,
						At:     now,
					})
				}
				if !job.BuildDoneAt.After(now) {
					acks = append(acks, AckEvent{
						ID:         "seat-done-" + job.ID,
						TaskID:     job.ID,
						Seat:       name,
						Kind:       AckCompletion,
						ActiveTime: job.BuildDur,
						Forced:     job.Forced,
						At:         now,
					})
					if rt.reviewerCount > 0 {
						job.ReviewQueuedAt = now
						rt.reviewQueue = append(rt.reviewQueue, job)
					} else {
						// No reviewer bottleneck modeled (seat-only capacity test).
						if !now.Before(rt.measureStart) {
							rt.deliveries++
							rt.deliveredWork += job.WorkUnits
						}
					}
				} else {
					stillRunning = append(stillRunning, job)
				}
			}
			rt.seatRunning[name] = stillRunning

			// Promote internally queued jobs on seat s into freed execution workers.
			for len(rt.seatRunning[name]) < sc.TrueCapacity && len(rt.seatQueued[name]) > 0 {
				job := rt.seatQueued[name][0]
				rt.seatQueued[name] = rt.seatQueued[name][1:]
				job.StartedAt = now
				job.FirstEvidAt = now.Add(sc.FirstEvidenceLag)
				job.BuildDoneAt = now.Add(job.BuildDur)
				waitComps = append(waitComps, WaitCompletion{
					ID:   "wake-" + job.ID,
					Kind: WaitWake,
					Seat: name,
					Wait: now.Sub(job.CreatedAt) + rt.cfg.Tick,
					At:   now,
				})
				rt.seatRunning[name] = append(rt.seatRunning[name], job)
			}
		}

		// 2. Complete reviews and start queued reviews (drain work: verify Admit never refuses).
		var stillReviewing []*simJob
		for _, job := range rt.reviewRunning {
			if !job.ReviewDoneAt.After(now) {
				waitDur := job.ReviewDoneAt.Sub(job.ReviewQueuedAt)
				waitComps = append(waitComps, WaitCompletion{
					ID:   "rev-" + job.ID,
					Kind: WaitReview,
					Wait: waitDur,
					At:   now,
				})
				if !now.Before(rt.measureStart) {
					rt.reviewWaits = append(rt.reviewWaits, waitDur)
				}
				if sc := rt.seats[job.Seat]; sc != nil && (sc.EmitRework || sc.ReworkBounceProb > 0) {
					bounced := sc.ReworkBounceProb > 0 && rt.rng.Float64() < sc.ReworkBounceProb
					reworkEvents = append(reworkEvents, ReworkEvent{
						ID:      "rw-" + job.ID,
						Seat:    job.Seat,
						Bounced: bounced,
						At:      now,
					})
				}
				job.MergeQueuedAt = now
				rt.mergeQueue = append(rt.mergeQueue, job)
			} else {
				stillReviewing = append(stillReviewing, job)
			}
		}
		rt.reviewRunning = stillReviewing

		for len(rt.reviewRunning) < rt.reviewerCount && len(rt.reviewQueue) > 0 {
			v := Admit(rt.decision, AdmissionRequest{Seat: rt.seatOrder[0], Kind: WorkReview, Now: now})
			if !v.Allowed {
				rt.drainRefusals++
			}
			job := rt.reviewQueue[0]
			rt.reviewQueue = rt.reviewQueue[1:]
			job.ReviewStartAt = now
			job.ReviewDoneAt = now.Add(rt.reviewDuration)
			rt.reviewRunning = append(rt.reviewRunning, job)
		}

		// 3. Complete merges and start queued merges (drain work: verify Admit never refuses).
		var stillMerging []*simJob
		for _, job := range rt.mergeRunning {
			if !job.MergeDoneAt.After(now) {
				waitComps = append(waitComps, WaitCompletion{
					ID:   "merge-" + job.ID,
					Kind: WaitMerge,
					Wait: job.MergeDoneAt.Sub(job.MergeQueuedAt),
					At:   now,
				})
				acks = append(acks, AckEvent{
					ID:         "board-done-" + job.ID,
					TaskID:     job.ID,
					Board:      true,
					Kind:       AckCompletion,
					ActiveTime: job.BuildDur,
					Forced:     job.Forced,
					At:         now,
				})
				if !now.Before(rt.measureStart) {
					rt.deliveries++
					rt.deliveredWork += job.WorkUnits
				}
			} else {
				stillMerging = append(stillMerging, job)
			}
		}
		rt.mergeRunning = stillMerging

		for len(rt.mergeRunning) < rt.mergerCount && len(rt.mergeQueue) > 0 {
			v := Admit(rt.decision, AdmissionRequest{Seat: rt.seatOrder[0], Kind: WorkMerge, Now: now})
			if !v.Allowed {
				rt.drainRefusals++
			}
			job := rt.mergeQueue[0]
			rt.mergeQueue = rt.mergeQueue[1:]
			job.MergeStartAt = now
			job.MergeDoneAt = now.Add(rt.mergeDuration)
			rt.mergeRunning = append(rt.mergeRunning, job)
		}

		// 6. Build Observation and advance the WIP controller.
		obs := rt.buildObservation(now, acks, waitComps, reworkEvents)
		rt.state, rt.decision = Step(rt.state, obs, rt.cfg.Profile)

		if !now.Before(rt.measureStart) {
			for _, lc := range rt.decision.LimitChanges {
				if lc.Direction == "down" {
					if lc.Scope == "board" {
						rt.boardCuts++
						if int(math.Floor(lc.NewW)) < int(math.Floor(lc.OldW)) {
							rt.boardTargetDrops++
						}
					} else {
						rt.seatCuts[lc.Scope]++
					}
				}
			}
			if rt.decision.IdleSlots > 0 {
				rt.idleSlotsSeen += rt.decision.IdleSlots
			}
		}

		// 7. Admit new build starts using the fresh decision (respecting both scopes).
		if !rt.readyQueueEmpty {
			rt.admitNewBuilds(now)
		}
	}
}

func (rt *simRuntime) buildObservation(now time.Time, acks []AckEvent, waitComps []WaitCompletion, rework []ReworkEvent) Observation {
	seatObs := make(map[string]SeatObservation, len(rt.seatOrder))
	var activeWaits []ActiveWait
	var items []ItemObservation

	for _, name := range rt.seatOrder {
		sc := rt.seats[name]
		so := SeatObservation{
			Live:             sc.Live,
			ConfirmedWorkers: sc.ConfirmedWorkers,
		}
		if sc.QuotaFn != nil {
			so.Quota = sc.QuotaFn(now)
		}
		if len(rt.cfg.ExtraItems) == 0 {
			so.Active = len(rt.seatRunning[name]) + len(rt.seatQueued[name])
		} else {
			for _, job := range rt.seatRunning[name] {
				items = append(items, ItemObservation{
					ID:              job.ID,
					Owner:           name,
					EvidenceAgeBusy: min(time.Minute, now.Sub(job.StartedAt)),
				})
			}
			for _, job := range rt.seatQueued[name] {
				items = append(items, ItemObservation{
					ID:              job.ID,
					Owner:           name,
					EvidenceAgeBusy: min(time.Minute, now.Sub(job.CreatedAt)),
				})
			}
		}
		for _, job := range rt.seatQueued[name] {
			activeWaits = append(activeWaits, ActiveWait{
				ID:   job.ID,
				Kind: WaitWake,
				Seat: name,
				Age:  now.Sub(job.CreatedAt) + rt.cfg.Tick,
			})
		}
		seatObs[name] = so
	}

	boardWaiting := len(rt.reviewQueue) + len(rt.reviewRunning) + len(rt.mergeQueue) + len(rt.mergeRunning)
	for _, job := range rt.reviewQueue {
		activeWaits = append(activeWaits, ActiveWait{
			ID:   job.ID,
			Kind: WaitReview,
			Age:  now.Sub(job.ReviewQueuedAt),
		})
		if len(rt.cfg.ExtraItems) > 0 {
			items = append(items, ItemObservation{ID: job.ID, Owner: job.Seat, IsWaiting: true})
		}
	}
	for _, job := range rt.reviewRunning {
		activeWaits = append(activeWaits, ActiveWait{
			ID:   job.ID,
			Kind: WaitReview,
			Age:  now.Sub(job.ReviewQueuedAt),
		})
		if len(rt.cfg.ExtraItems) > 0 {
			items = append(items, ItemObservation{ID: job.ID, Owner: job.Seat, IsWaiting: true})
		}
	}
	for _, job := range rt.mergeQueue {
		activeWaits = append(activeWaits, ActiveWait{
			ID:   job.ID,
			Kind: WaitMerge,
			Age:  now.Sub(job.MergeQueuedAt),
		})
		if len(rt.cfg.ExtraItems) > 0 {
			items = append(items, ItemObservation{ID: job.ID, Owner: job.Seat, IsWaiting: true})
		}
	}
	for _, job := range rt.mergeRunning {
		activeWaits = append(activeWaits, ActiveWait{
			ID:   job.ID,
			Kind: WaitMerge,
			Age:  now.Sub(job.MergeQueuedAt),
		})
		if len(rt.cfg.ExtraItems) > 0 {
			items = append(items, ItemObservation{ID: job.ID, Owner: job.Seat, IsWaiting: true})
		}
	}
	if len(rt.cfg.ExtraItems) > 0 {
		items = append(items, rt.cfg.ExtraItems...)
	}

	var extBoard *ExternalPressure
	if rt.cfg.ExternalBoardFn != nil {
		extBoard = rt.cfg.ExternalBoardFn(now)
	}
	obs := Observation{
		At:              now,
		Cadence:         rt.cfg.Tick,
		Seats:           seatObs,
		Items:           items,
		BoardWaiting:    boardWaiting,
		WaitCompletions: waitComps,
		ActiveWaits:     activeWaits,
		Acks:            acks,
		Rework:          rework,
		ExternalBoard:   extBoard,
		ReadyQueueKnown: true,
	}
	if rt.readyQueueEmpty {
		obs.ReadyQueueLen = 0
	} else {
		obs.ReadyQueueLen = 100
	}
	return obs
}

func (rt *simRuntime) admitNewBuilds(now time.Time) {
	// Make a mutable working copy of decision counts so multiple starts within
	// one tick decrement remaining seat and board headroom cleanly.
	cur := rt.decision
	curSeats := make(map[string]Scope, len(rt.decision.Seats))
	for k, v := range rt.decision.Seats {
		curSeats[k] = v
	}
	cur.Seats = curSeats

	// Fair round-robin across seats until no live seat can admit another build.
	nSeats := len(rt.seatOrder)
	progress := true
	for progress {
		progress = false
		start := rt.rrCursor
		for i := range nSeats {
			idx := (start + i) % nSeats
			name := rt.seatOrder[idx]
			sc := rt.seats[name]
			if !sc.Live {
				continue
			}
			if sc.PullOnlyWhenWorkerFree && len(rt.seatRunning[name]) >= sc.TrueCapacity {
				continue
			}
			v := Admit(cur, AdmissionRequest{Seat: name, Kind: WorkBuild, Now: now})
			if !v.Allowed {
				continue
			}
			rt.nextJobID++
			dur := sc.BuildDuration(rt.rng)
			if dur > rt.maxBuildDurSampled {
				rt.maxBuildDurSampled = dur
			}
			job := &simJob{
				ID:        fmt.Sprintf("job-%d", rt.nextJobID),
				Seat:      name,
				WorkUnits: rt.cfg.WorkUnitsPerJob,
				CreatedAt: now,
				BuildDur:  dur,
			}
			if len(rt.seatRunning[name]) < sc.TrueCapacity {
				job.StartedAt = now
				job.FirstEvidAt = now.Add(sc.FirstEvidenceLag)
				job.BuildDoneAt = now.Add(dur)
				rt.seatRunning[name] = append(rt.seatRunning[name], job)
			} else {
				// Overcommitted beyond seat's true worker capacity: sits in seat's internal wake queue.
				rt.seatQueued[name] = append(rt.seatQueued[name], job)
			}
			if !now.Before(rt.measureStart) {
				rt.admittedBySeat[name]++
			}
			cur.Board.Active++
			ss := cur.Seats[name]
			ss.Active++
			cur.Seats[name] = ss
			rt.rrCursor = (idx + 1) % nSeats
			progress = true
			break
		}
	}
}

func (rt *simRuntime) p95ReviewWait() time.Duration {
	if len(rt.reviewWaits) == 0 {
		return 0
	}
	q, _ := Quantile(rt.reviewWaits, 0.95)
	return q
}

func constDur(d time.Duration) func(*rand.Rand) time.Duration {
	return func(*rand.Rand) time.Duration { return d }
}

func heteroBuildDur(rng *rand.Rand) time.Duration {
	// Mixture of quick 2m-15m fixes (60%), medium 30m-90m tasks (30%), and long 2h-3h tasks (10%).
	u := rng.Float64()
	switch {
	case u < 0.60:
		return time.Duration(2+rng.IntN(14)) * time.Minute
	case u < 0.90:
		return time.Duration(30+rng.IntN(61)) * time.Minute
	default:
		return time.Duration(120+rng.IntN(61)) * time.Minute
	}
}

// Scenario 1: Cold start scaling across heterogeneous seats (1, 2, 6, 8) with zero history.
func TestSimColdStartScaling(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	caps := map[string]int{"s1": 1, "s2": 2, "s6": 6, "s8": 8}
	var seats []simSeatConfig
	for name, c := range caps {
		seats = append(seats, simSeatConfig{
			Name:              name,
			TrueCapacity:      c,
			ConfirmedWorkers:  0, // zero history: starts at W=1
			Live:              true,
			BuildDuration:     constDur(40 * time.Minute),
			FirstEvidenceLag:  2 * time.Minute,
			EmitFirstEvidence: true,
		})
	}
	rt := newSimRuntime(simConfig{
		Seed:    1,
		Profile: ProfileAggressive,
		Tick:    time.Minute,
		// ⌈log2(8)⌉ + 2 = 5 rounds of 2m evidence = 10m; run 30m to verify convergence.
		Measure: 30 * time.Minute,
		Seats:   seats,
	})
	rt.run(t0)

	for _, name := range []string{"s2", "s6", "s8"} {
		want := caps[name]
		got := rt.state.Seats[name].Limiter.Target()
		if got < want {
			t.Errorf("cold start seat %s target=%d (W=%.2f), want >= %d within slow-start rounds",
				name, got, rt.state.Seats[name].Limiter.W, want)
		}
	}
	// Seat s1 has true capacity 1; once it tries 2, wake_wait cuts it back to 1.
	if got := rt.state.Seats["s1"].Limiter.Target(); got > 2 {
		t.Errorf("cold start seat s1 target=%d, expected bounded near 1", got)
	}
}

// Scenario 2: Unannounced 2x capacity doubling (4 -> 8) in cruise mode.
func TestSimCapacityDoubling(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	rt := newSimRuntime(simConfig{
		Seed:    2,
		Profile: ProfileAggressive,
		Tick:    time.Minute,
		Measure: 6 * time.Hour,
		Seats: []simSeatConfig{
			{
				Name:             "builder",
				TrueCapacity:     8,
				ConfirmedWorkers: 4,
				Live:             true,
				BuildDuration:    constDur(30 * time.Minute),
			},
		},
	})
	// Force seat into cruise mode at W=4, ssthresh=4 (already past slow start).
	rt.state.Seats["builder"] = SeatState{
		WasLive: true,
		Limiter: Limiter{W: 4, Ssthresh: 4, Bound: true, HasCut: true},
	}
	rt.state.WasAnyLive = true
	rt.state.LastAt = t0.Add(-time.Minute)
	rt.run(t0)

	got := rt.state.Seats["builder"].Limiter.Target()
	if got < 7 {
		t.Fatalf("after 4->8 capacity doubling in cruise, W_s target=%d (W=%.2f), want >= 7",
			got, rt.state.Seats["builder"].Limiter.W)
	}
}

// Scenario 3: Review collapse (rate drops 4x) & recovery with zero drain refusals.
func TestSimReviewCollapseAndRecovery(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	var seats []simSeatConfig
	for i := range 4 {
		seats = append(seats, simSeatConfig{
			Name:                   fmt.Sprintf("b%d", i+1),
			TrueCapacity:           2,
			ConfirmedWorkers:       2,
			Live:                   true,
			PullOnlyWhenWorkerFree: true,
			// 8 builders × 60m = 8 PRs/hr < 10 PRs/hr (2 reviewers × 12m) before collapse.
			BuildDuration: func(rng *rand.Rand) time.Duration {
				return time.Duration(45+rng.IntN(31)) * time.Minute
			},
		})
	}

	collapseAt := t0.Add(12 * time.Hour)
	recoverAt := t0.Add(48 * time.Hour)
	cutDuringCollapse := false
	targetBeforeCollapse := 0
	targetDuringCollapse := 0
	targetAfterRecovery := 0

	rt := newSimRuntime(simConfig{
		Seed:           3,
		Profile:        ProfileAggressive,
		Tick:           4 * time.Minute,
		Warmup:         6 * time.Hour,
		Measure:        72 * time.Hour,
		Seats:          seats,
		ReviewerCount:  2,
		ReviewDuration: 12 * time.Minute,
		MergerCount:    2,
		MergeDuration:  4 * time.Minute,
		OnTick: func(now time.Time, r *simRuntime) {
			if now.Equal(collapseAt) {
				targetBeforeCollapse = r.decision.Board.Target
				r.reviewerCount = 1
				r.reviewDuration = 24 * time.Minute // 2.5 PRs/hr << 8 PRs/hr
			}
			if now.After(collapseAt) && now.Before(recoverAt) {
				if r.boardCuts > 0 {
					cutDuringCollapse = true
				}
				if now.Equal(recoverAt.Add(-4 * time.Minute)) {
					targetDuringCollapse = r.decision.Board.Target
				}
			}
			if now.Equal(recoverAt) {
				r.reviewerCount = 2
				r.reviewDuration = 12 * time.Minute
			}
		},
	})
	rt.run(t0)
	targetAfterRecovery = rt.decision.Board.Target

	if rt.drainRefusals != 0 {
		t.Fatalf("expected 0 drain refusals during review collapse, got %d", rt.drainRefusals)
	}
	if !cutDuringCollapse {
		t.Fatal("expected board WIP cut during review collapse")
	}
	if targetDuringCollapse >= targetBeforeCollapse {
		t.Fatalf("expected board target to fall during collapse: before=%d, during=%d",
			targetBeforeCollapse, targetDuringCollapse)
	}
	if targetAfterRecovery <= targetDuringCollapse {
		t.Fatalf("expected board target to recover after reviewer returned: during=%d, after=%d",
			targetDuringCollapse, targetAfterRecovery)
	}
}

// Scenario 4: Single-seat quota cap shrinks only that seat and shifts board slots to peers.
func TestSimSingleSeatQuotaShift(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	quotaStart := t0.Add(6 * time.Hour)

	makeSeats := func(throttleCodex bool) []simSeatConfig {
		var qFn func(time.Time) *QuotaObservation
		if throttleCodex {
			qFn = func(now time.Time) *QuotaObservation {
				if now.Before(quotaStart) {
					return &QuotaObservation{Used: 20, Cap: 200, BurnPerSec: 0.002, ResetIn: 4 * time.Hour, WindowName: "5h"}
				}
				// d = burn * reset / remaining = 0.02 * 10800 / 108 = 2.0 -> x_quota = +1.0!
				return &QuotaObservation{Used: 92, Cap: 200, BurnPerSec: 0.02, ResetIn: 3 * time.Hour, WindowName: "5h"}
			}
		}
		buildDur := func(rng *rand.Rand) time.Duration {
			return time.Duration(25+rng.IntN(11)) * time.Minute
		}
		return []simSeatConfig{
			{Name: "codex", TrueCapacity: 4, ConfirmedWorkers: 4, Live: true, PullOnlyWhenWorkerFree: true, BuildDuration: buildDur, QuotaFn: qFn},
			{Name: "claude", TrueCapacity: 4, ConfirmedWorkers: 4, Live: true, PullOnlyWhenWorkerFree: true, BuildDuration: buildDur},
			{Name: "agy", TrueCapacity: 4, ConfirmedWorkers: 4, Live: true, PullOnlyWhenWorkerFree: true, BuildDuration: buildDur},
		}
	}

	// Run under a shared board bottleneck (2 reviewers) so each seat holds 2-3
	// concurrent slots in control, and shrinking codex to W=1 shifts those board
	// slots to claude and agy.
	runOnce := func(throttle bool) *simRuntime {
		rt := newSimRuntime(simConfig{
			Seed:           4,
			Profile:        ProfileAggressive,
			Tick:           4 * time.Minute,
			Warmup:         6 * time.Hour,
			Measure:        18 * time.Hour,
			Seats:          makeSeats(throttle),
			ReviewerCount:  2,
			ReviewDuration: 10 * time.Minute,
		})
		rt.run(t0)
		return rt
	}

	ctrl := runOnce(false)
	throttled := runOnce(true)

	if throttled.state.Seats["codex"].Limiter.Target() >= ctrl.state.Seats["codex"].Limiter.Target() {
		t.Fatalf("expected codex W_s to shrink under quota d=2: throttled=%d vs ctrl=%d",
			throttled.state.Seats["codex"].Limiter.Target(), ctrl.state.Seats["codex"].Limiter.Target())
	}
	if throttled.seatCuts["seat:claude"] != 0 || throttled.seatCuts["seat:agy"] != 0 {
		t.Fatalf("peer seats should not suffer seat-level cuts from codex quota: cuts=%v", throttled.seatCuts)
	}
	ctrlPeers := ctrl.admittedBySeat["claude"] + ctrl.admittedBySeat["agy"]
	throttledPeers := throttled.admittedBySeat["claude"] + throttled.admittedBySeat["agy"]
	if throttledPeers <= ctrlPeers {
		t.Fatalf("expected peer starts to rise when codex throttles: throttled=%d <= ctrl=%d (codex=%d vs %d)",
			throttledPeers, ctrlPeers, throttled.admittedBySeat["codex"], ctrl.admittedBySeat["codex"])
	}
}

// Scenario 5: 57+ zombie / merged-open / paused cards produce zero WIP distortion.
func TestSimZombieImmunity57Cards(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)

	// Seed a learned horizon of 20m on every seat.
	seedGaps := make([]time.Duration, 16)
	for i := range seedGaps {
		seedGaps[i] = 20 * time.Minute
	}

	baseItems := []ItemObservation{
		{ID: "act-1", Owner: "claude", EvidenceAgeBusy: 5 * time.Minute},
		{ID: "act-2", Owner: "claude", EvidenceAgeBusy: 8 * time.Minute},
		{ID: "act-3", Owner: "codex", EvidenceAgeBusy: 4 * time.Minute},
		{ID: "act-4", Owner: "agy", EvidenceAgeBusy: 6 * time.Minute},
		{ID: "act-5", Owner: "agy", EvidenceAgeBusy: 7 * time.Minute},
		{ID: "act-6", Owner: "agy", EvidenceAgeBusy: 3 * time.Minute},
		{ID: "wait-1", Owner: "claude", IsWaiting: true},
		{ID: "wait-2", Owner: "claude", IsWaiting: true},
		{ID: "wait-3", Owner: "codex", IsWaiting: true},
		{ID: "wait-4", Owner: "agy", IsWaiting: true},
		{ID: "wait-5", Owner: "agy", IsWaiting: true},
		{ID: "blk-1", Owner: "claude", IsBlocked: true},
		{ID: "blk-2", Owner: "codex", IsBlocked: true},
		{ID: "blk-3", Owner: "agy", IsBlocked: true},
		{ID: "blk-4", Owner: "agy", IsBlocked: true},
	}

	zombieItems := slices.Clone(baseItems)
	for i := range 50 {
		// Untouched for > 2*H_s (40m) -> zombie (0 WIP, 0 overcommit).
		zombieItems = append(zombieItems, ItemObservation{
			ID:              fmt.Sprintf("z-untouched-%d", i),
			Owner:           "claude",
			EvidenceAgeBusy: 3 * time.Hour,
		})
	}
	for i := range 20 {
		zombieItems = append(zombieItems, ItemObservation{
			ID:               fmt.Sprintf("z-merged-%d", i),
			Owner:            "codex",
			MergedPROpenBead: true,
		})
	}
	for i := range 5 {
		zombieItems = append(zombieItems, ItemObservation{
			ID:              fmt.Sprintf("paused-%d", i),
			Owner:           "offline-seat",
			EvidenceAgeBusy: 12 * time.Hour,
		})
	}

	runStep := func(items []ItemObservation) (State, Decision) {
		st := NewState()
		seats := map[string]SeatObservation{
			"claude":       {Live: true, ConfirmedWorkers: 4, EvidenceGaps: seedGaps},
			"codex":        {Live: true, ConfirmedWorkers: 3, EvidenceGaps: seedGaps},
			"agy":          {Live: true, ConfirmedWorkers: 4, EvidenceGaps: seedGaps},
			"offline-seat": {Live: false, ConfirmedWorkers: 2},
		}
		st, _ = Step(st, Observation{At: t0, Seats: seats}, ProfileAggressive)
		return Step(st, Observation{At: t0.Add(time.Minute), Seats: seats, Items: items}, ProfileAggressive)
	}

	_, ctrlDec := runStep(baseItems)
	_, zombDec := runStep(zombieItems)

	if zombDec.Board.Active != ctrlDec.Board.Active || zombDec.Board.Target != ctrlDec.Board.Target {
		t.Fatalf("zombie cards distorted board WIP: got %d/%d, ctrl %d/%d",
			zombDec.Board.Active, zombDec.Board.Target, ctrlDec.Board.Active, ctrlDec.Board.Target)
	}
	if zombDec.Board.Active != 11 { // 6 active + 5 waiting
		t.Fatalf("expected N=11 (6 active + 5 waiting), got %d", zombDec.Board.Active)
	}
	for _, seat := range []string{"claude", "codex", "agy"} {
		if zombDec.Seats[seat].Active != ctrlDec.Seats[seat].Active || zombDec.Seats[seat].Target != ctrlDec.Seats[seat].Target {
			t.Fatalf("zombie cards distorted seat %s: got %d/%d, ctrl %d/%d",
				seat, zombDec.Seats[seat].Active, zombDec.Seats[seat].Target, ctrlDec.Seats[seat].Active, ctrlDec.Seats[seat].Target)
		}
		vCtrl := Admit(ctrlDec, AdmissionRequest{Seat: seat, Kind: WorkBuild, Now: t0.Add(time.Minute)})
		vZomb := Admit(zombDec, AdmissionRequest{Seat: seat, Kind: WorkBuild, Now: t0.Add(time.Minute)})
		if vCtrl.Allowed != vZomb.Allowed || vCtrl.Outcome != vZomb.Outcome {
			t.Fatalf("admission mismatch on seat %s: zombie=%+v vs ctrl=%+v", seat, vZomb, vCtrl)
		}
	}
	if zombDec.Uncounted["zombie"] != 70 || zombDec.Uncounted["paused"] != 5 || zombDec.Uncounted["parked"] != 4 {
		t.Fatalf("unexpected uncounted breakdown: %+v", zombDec.Uncounted)
	}
}

// Scenario 6: Pareto(1.2) heavy-tail task durations (2m to >200h) cause ZERO false cuts.
func TestSimParetoHeavyTailZeroFalseCuts(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	injectedExtreme := false
	paretoDur := func(rng *rand.Rand) time.Duration {
		if !injectedExtreme {
			injectedExtreme = true
			return 205 * time.Hour // guaranteed 200h+ extreme tail sample
		}
		// Pareto(alpha=1.2) with x_min = 2m, capped at 250h for finite simulation.
		u := math.Max(1e-6, 1.0-rng.Float64())
		mins := 2.0 * math.Pow(u, -1.0/1.2)
		if mins > 250*60 {
			mins = 250 * 60
		}
		return time.Duration(mins) * time.Minute
	}

	var seats []simSeatConfig
	for i := range 8 {
		seats = append(seats, simSeatConfig{
			Name:                   fmt.Sprintf("b%d", i+1),
			TrueCapacity:           2,
			ConfirmedWorkers:       2,
			Live:                   true,
			PullOnlyWhenWorkerFree: true, // no-queueing heavy-tail world
			BuildDuration:          paretoDur,
		})
	}
	rt := newSimRuntime(simConfig{
		Seed:           6,
		Profile:        ProfileAggressive,
		Tick:           10 * time.Minute,
		Warmup:         4 * time.Hour,
		Measure:        48 * time.Hour,
		Seats:          seats,
		ReviewerCount:  16, // uncontended review capacity -> zero queueing
		ReviewDuration: 5 * time.Minute,
		MergerCount:    16,
		MergeDuration:  2 * time.Minute,
	})
	rt.run(t0)

	if rt.maxBuildDurSampled < 200*time.Hour {
		t.Fatalf("expected extreme tail sample >= 200h, got %v", rt.maxBuildDurSampled)
	}
	if rt.boardCuts != 0 {
		t.Fatalf("Pareto heavy-tail caused %d false board cuts, want 0", rt.boardCuts)
	}
	for seat, cuts := range rt.seatCuts {
		if cuts != 0 {
			t.Fatalf("Pareto heavy-tail caused %d false seat cuts on %s, want 0", cuts, seat)
		}
	}
}

// Scenario 7: 60-hour idle weekend preserves learned state identically and admits up to W on Monday.
func TestSimIdleWeekendPreservation(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC) // Friday
	fridayEnd := t0.Add(8 * time.Hour)
	mondayStart := fridayEnd.Add(60 * time.Hour)

	st := NewState()
	var waits []WaitCompletion
	for i := range 16 {
		waits = append(waits, WaitCompletion{ID: fmt.Sprintf("w%d", i), Kind: WaitReview, Wait: 10 * time.Minute, At: t0})
	}
	// Run a live workday so busy clocks, limits, and baselines are non-zero.
	st, _ = Step(st, Observation{
		At: t0,
		Seats: map[string]SeatObservation{
			"claude": {Live: true, ConfirmedWorkers: 4, Active: 4},
			"codex":  {Live: true, ConfirmedWorkers: 3, Active: 3},
		},
		WaitCompletions: waits,
	}, ProfileAggressive)
	st, _ = Step(st, Observation{
		At: fridayEnd,
		Seats: map[string]SeatObservation{
			"claude": {Live: true, Active: 4},
			"codex":  {Live: true, Active: 3},
		},
	}, ProfileAggressive)

	beforeBusy := st.Busy
	beforeClaudeBusy := st.Seats["claude"].Busy
	beforeClaudeW := st.Seats["claude"].Limiter.W
	beforeCodexW := st.Seats["codex"].Limiter.W
	beforeBoardW := st.Board.W
	beforeBase, _ := st.ReviewBaseline.Value()

	// 60 hours dark (periodic hourly dark snapshots + a 12h snapshot gap).
	for h := 1; h <= 48; h++ {
		st, _ = Step(st, Observation{
			At: fridayEnd.Add(time.Duration(h) * time.Hour),
			Seats: map[string]SeatObservation{
				"claude": {Live: false},
				"codex":  {Live: false},
			},
		}, ProfileAggressive)
	}
	// Monday 08:00: seats come back live after the 12h gap (total 60h dark).
	st, mondayDec := Step(st, Observation{
		At: mondayStart,
		Seats: map[string]SeatObservation{
			"claude": {Live: true, Active: 0},
			"codex":  {Live: true, Active: 0},
		},
	}, ProfileAggressive)

	if st.Busy != beforeBusy || st.Seats["claude"].Busy != beforeClaudeBusy {
		t.Fatalf("busy clocks drifted during 60h dark weekend: board %v->%v, claude %v->%v",
			beforeBusy, st.Busy, beforeClaudeBusy, st.Seats["claude"].Busy)
	}
	if st.Seats["claude"].Limiter.W != beforeClaudeW || st.Seats["codex"].Limiter.W != beforeCodexW || st.Board.W != beforeBoardW {
		t.Fatalf("learned W drifted over idle weekend")
	}
	afterBase, _ := st.ReviewBaseline.Value()
	if afterBase != beforeBase {
		t.Fatalf("baseline drifted over idle weekend: %v -> %v", beforeBase, afterBase)
	}
	// First hour Monday admits up to full W (4 for claude, 3 for codex).
	v := Admit(mondayDec, AdmissionRequest{Seat: "claude", Kind: WorkBuild, Now: mondayStart})
	if !v.Allowed || v.Headroom < 4 {
		t.Fatalf("expected Monday morning full headroom >= 4 for claude, got: %+v", v)
	}
}

// Scenario 8: Demand-limited day (empty ready queue) leaves W unchanged and reports IdleSlots > 0.
func TestSimDemandLimitedPreservation(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	rt := newSimRuntime(simConfig{
		Seed:            8,
		Profile:         ProfileAggressive,
		Tick:            5 * time.Minute,
		Measure:         24 * time.Hour,
		ReadyQueueEmpty: true,
		Seats: []simSeatConfig{
			{Name: "claude", TrueCapacity: 4, ConfirmedWorkers: 4, Live: true, BuildDuration: constDur(30 * time.Minute)},
			{Name: "codex", TrueCapacity: 2, ConfirmedWorkers: 2, Live: true, BuildDuration: constDur(30 * time.Minute)},
		},
	})
	rt.run(t0)

	if rt.state.Seats["claude"].Limiter.W != 4.0 || rt.state.Seats["codex"].Limiter.W != 2.0 {
		t.Fatalf("demand-limited day mutated W: claude=%.2f codex=%.2f, want 4.00 and 2.00",
			rt.state.Seats["claude"].Limiter.W, rt.state.Seats["codex"].Limiter.W)
	}
	if rt.idleSlotsSeen <= 0 || rt.decision.IdleSlots != 6 {
		t.Fatalf("expected IdleSlots=6 during empty ready queue, got last=%d totalSeen=%d",
			rt.decision.IdleSlots, rt.idleSlotsSeen)
	}
}

// Scenario 9: 10x bead-splitting Goodhart resistance (delivery-root dedup, active-time weighting,
// throughput invariance, and forced-override zero-ack enforcement).
func TestSimBeadSplittingGoodhartResistance(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)

	// Part A: Delivery-root deduplication counts 10 split child beads under one root as N=1.
	splitItems := make([]ItemObservation, 10)
	for i := range splitItems {
		splitItems[i] = ItemObservation{
			ID:           fmt.Sprintf("child-%d", i),
			DeliveryRoot: "root-epic-feature",
			Owner:        "claude",
			IsWaiting:    i > 0,
		}
	}
	_, dedupDec := Step(NewState(), Observation{
		At:    t0,
		Seats: map[string]SeatObservation{"claude": {Live: true, ConfirmedWorkers: 2}},
		Items: splitItems,
	}, ProfileAggressive)
	if dedupDec.Board.Active != 1 {
		t.Fatalf("10 split beads sharing one DeliveryRoot counted as N=%d, want 1", dedupDec.Board.Active)
	}

	// Part B: Mixing 10x micro-beads (6m) into a cruise seat with 60m median active time
	// scales ack weight by 6/60 = 0.10, matching 1 real task (no artificial W inflation).
	seedCruise := func() State {
		st := NewState()
		ss := SeatState{
			WasLive: true,
			Limiter: Limiter{W: 4, Ssthresh: 4, Bound: true, HasCut: true},
		}
		for range 16 {
			ss.ActiveTimes.Push(60*time.Minute, ActiveTimeRingCap)
		}
		st.Seats["claude"] = ss
		st.WasAnyLive = true
		st.LastAt = t0.Add(-time.Minute)
		return st
	}
	stReal, _ := Step(seedCruise(), Observation{
		At:    t0,
		Seats: map[string]SeatObservation{"claude": {Live: true, Active: 4}},
		Acks:  []AckEvent{{ID: "real-1", Seat: "claude", Kind: AckCompletion, ActiveTime: 60 * time.Minute, At: t0}},
	}, ProfileAggressive)

	microAcks := make([]AckEvent, 10)
	for i := range microAcks {
		microAcks[i] = AckEvent{ID: fmt.Sprintf("micro-%d", i), Seat: "claude", Kind: AckCompletion, ActiveTime: 6 * time.Minute, At: t0}
	}
	stMicro, _ := Step(seedCruise(), Observation{
		At:    t0,
		Seats: map[string]SeatObservation{"claude": {Live: true, Active: 4}},
		Acks:  microAcks,
	}, ProfileAggressive)
	if stMicro.Seats["claude"].Limiter.W > stReal.Seats["claude"].Limiter.W+0.05 {
		t.Fatalf("10x micro-beads inflated W beyond 1 real task: micro=%.4f vs real=%.4f",
			stMicro.Seats["claude"].Limiter.W, stReal.Seats["claude"].Limiter.W)
	}

	// Forced overrides earn ZERO acks.
	stForced, _ := Step(seedCruise(), Observation{
		At:    t0,
		Seats: map[string]SeatObservation{"claude": {Live: true, Active: 4}},
		Acks:  []AckEvent{{ID: "forced-1", Seat: "claude", Kind: AckCompletion, ActiveTime: 60 * time.Minute, Forced: true, At: t0}},
	}, ProfileAggressive)
	if stForced.Seats["claude"].Limiter.W != 4.0 {
		t.Fatalf("forced override earned ack: W=%.4f, want 4.0", stForced.Seats["claude"].Limiter.W)
	}

	// Part C: Cutting every task into 10 independent cards keeps delivered work/hour within 10% of control.
	runWorkSim := func(splitFactor int) float64 {
		dur := (60 * time.Minute) / time.Duration(splitFactor)
		var seats []simSeatConfig
		for i := range 4 {
			seats = append(seats, simSeatConfig{
				Name:                   fmt.Sprintf("b%d", i+1),
				TrueCapacity:           2,
				ConfirmedWorkers:       2,
				Live:                   true,
				PullOnlyWhenWorkerFree: true,
				BuildDuration:          constDur(dur),
			})
		}
		rt := newSimRuntime(simConfig{
			Seed:            9,
			Profile:         ProfileAggressive,
			Tick:            30 * time.Second,
			Warmup:          time.Hour,
			Measure:         4 * time.Hour,
			Seats:           seats,
			ReviewerCount:   8,
			ReviewDuration:  (10 * time.Minute) / time.Duration(splitFactor),
			MergerCount:     8,
			MergeDuration:   (2 * time.Minute) / time.Duration(splitFactor),
			WorkUnitsPerJob: 1.0 / float64(splitFactor),
		})
		rt.run(t0)
		return rt.deliveredWork / 4.0
	}
	ctrlRate := runWorkSim(1)
	splitRate := runWorkSim(10)
	relDiff := math.Abs(splitRate-ctrlRate) / ctrlRate
	if relDiff > 0.10 {
		t.Fatalf("10x bead-splitting changed delivered work/hr by %.1f%% (ctrl=%.2f, split=%.2f), want <= 10%%",
			relDiff*100, ctrlRate, splitRate)
	}
}

func runParetoProfileWorld(seed uint64, profile Profile, warmup, measure time.Duration) (deliveries int, p95Wait time.Duration, cuts int, targetDrops int) {
	t0 := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	var seats []simSeatConfig
	for i := range 8 {
		seats = append(seats, simSeatConfig{
			Name:                   fmt.Sprintf("b%d", i+1),
			TrueCapacity:           2,
			ConfirmedWorkers:       1, // cold-start ramp establishes true uncontended review baseline
			Live:                   true,
			PullOnlyWhenWorkerFree: true,
			BuildDuration:          heteroBuildDur,
			EmitFirstEvidence:      true,
		})
	}
	rt := newSimRuntime(simConfig{
		Seed:           seed,
		Profile:        profile,
		Tick:           5 * time.Minute,
		Warmup:         warmup,
		Measure:        measure,
		Seats:          seats,
		ReviewerCount:  1,
		ReviewDuration: 15 * time.Minute, // 72h / 15m = 288 theoretical ceiling
		MergerCount:    2,
		MergeDuration:  3 * time.Minute,
	})
	rt.run(t0)
	return rt.deliveries, rt.p95ReviewWait(), rt.boardCuts, rt.boardTargetDrops
}

type seedResult struct {
	deliveries  int
	p95Wait     time.Duration
	cuts        int
	targetDrops int
}

func runProfileSweep(profile Profile, seedBase uint64, numSeeds int, warmup, measure time.Duration) []seedResult {
	out := make([]seedResult, numSeeds)
	workers := min(numSeeds, max(1, runtime.GOMAXPROCS(0)))
	jobs := make(chan int, numSeeds)
	for i := range numSeeds {
		jobs <- i
	}
	close(jobs)

	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				d, w, c, td := runParetoProfileWorld(seedBase+uint64(i+1), profile, warmup, measure)
				out[i] = seedResult{deliveries: d, p95Wait: w, cuts: c, targetDrops: td}
			}
		}()
	}
	wg.Wait()
	return out
}

// Scenario 10: steady < aggressive < max monotonicity on throughput and tail wait,
// with multiplicative cuts still firing at max.
func TestSimLeverMonotonicityAndMaxCuts(t *testing.T) {
	t.Parallel()
	profiles := []Profile{ProfileSteady, ProfileAggressive, ProfileMax}
	medDeliv := make(map[Profile]float64)
	medP95 := make(map[Profile]time.Duration)
	totalCuts := make(map[Profile]int)

	const numSeeds = 3
	resultsByProfile := make([][]seedResult, len(profiles))
	var wg sync.WaitGroup
	for idx, p := range profiles {
		wg.Add(1)
		go func(i int, prof Profile) {
			defer wg.Done()
			resultsByProfile[i] = runProfileSweep(prof, 100, numSeeds, 12*time.Hour, 36*time.Hour)
		}(idx, p)
	}
	wg.Wait()

	for idx, p := range profiles {
		res := resultsByProfile[idx]
		delivs := make([]float64, numSeeds)
		waits := make([]time.Duration, numSeeds)
		for i, r := range res {
			delivs[i] = float64(r.deliveries)
			waits[i] = r.p95Wait
			totalCuts[p] += r.cuts
		}
		sort.Float64s(delivs)
		medDeliv[p] = delivs[numSeeds/2]
		medP95[p], _ = Quantile(waits, 0.5)
	}

	if medDeliv[ProfileSteady] > medDeliv[ProfileAggressive] || medDeliv[ProfileAggressive] > medDeliv[ProfileMax] || medDeliv[ProfileSteady] >= medDeliv[ProfileMax] {
		t.Fatalf("expected monotone deliveries steady <= aggressive <= max (strict steady < max): deliv=%+v p95=%+v cuts=%+v", medDeliv, medP95, totalCuts)
	}
	if medP95[ProfileSteady] > medP95[ProfileAggressive] || medP95[ProfileAggressive] > medP95[ProfileMax] {
		t.Fatalf("expected monotone p95 wait steady <= aggressive <= max: %+v", medP95)
	}
	if totalCuts[ProfileMax] == 0 {
		t.Fatalf("expected multiplicative congestion cuts to still fire at max profile, got 0 cuts (deliv=%+v p95=%+v)", medDeliv, medP95)
	}
}

// Determinism check: identical seed produces byte-identical marshaled State.
func TestSimDeterminismByteParity(t *testing.T) {
	t.Parallel()
	run := func() []byte {
		t0 := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
		var seats []simSeatConfig
		for i := range 4 {
			seats = append(seats, simSeatConfig{
				Name:             fmt.Sprintf("b%d", i+1),
				TrueCapacity:     2,
				ConfirmedWorkers: 2,
				Live:             true,
				BuildDuration:    heteroBuildDur,
			})
		}
		rt := newSimRuntime(simConfig{
			Seed:           42,
			Profile:        ProfileAggressive,
			Tick:           5 * time.Minute,
			Warmup:         4 * time.Hour,
			Measure:        16 * time.Hour,
			Seats:          seats,
			ReviewerCount:  1,
			ReviewDuration: 15 * time.Minute,
			MergerCount:    2,
			MergeDuration:  3 * time.Minute,
		})
		rt.run(t0)
		b, err := MarshalState(rt.state)
		if err != nil {
			t.Fatalf("MarshalState: %v", err)
		}
		return b
	}

	b1 := run()
	b2 := run()
	if !bytes.Equal(b1, b2) {
		t.Fatalf("determinism violation: same seed produced different state JSON:\n%s\nvs\n%s", b1, b2)
	}
}

// TestSweep64Seeds runs the full 64-seed Pareto benchmark across all three
// aggressiveness profiles. Opt-in via AMQ_WIP_SWEEP=1 so routine `go test -race`
// runs finish in <2 seconds.
func TestSweep64Seeds(t *testing.T) {
	if os.Getenv("AMQ_WIP_SWEEP") != "1" {
		t.Skip("set AMQ_WIP_SWEEP=1 to run the 64-seed Pareto sweep")
	}
	const seeds = 64
	profiles := []Profile{ProfileSteady, ProfileAggressive, ProfileMax}

	type summary struct {
		medDeliv float64
		medP95   time.Duration
		medCuts  float64
		totalCut int
	}
	results := make(map[Profile]summary, len(profiles))

	for _, p := range profiles {
		res := runProfileSweep(p, 1000, seeds, 24*time.Hour, 72*time.Hour)
		delivs := make([]float64, seeds)
		waits := make([]time.Duration, seeds)
		cuts := make([]float64, seeds)
		drops := make([]float64, seeds)
		totalCuts := 0
		totalDrops := 0
		for i, r := range res {
			delivs[i] = float64(r.deliveries)
			waits[i] = r.p95Wait
			cuts[i] = float64(r.cuts)
			drops[i] = float64(r.targetDrops)
			totalCuts += r.cuts
			totalDrops += r.targetDrops
		}
		sort.Float64s(delivs)
		sort.Float64s(cuts)
		sort.Float64s(drops)
		medD := (delivs[seeds/2-1] + delivs[seeds/2]) / 2
		medC := (cuts[seeds/2-1] + cuts[seeds/2]) / 2
		medDrops := (drops[seeds/2-1] + drops[seeds/2]) / 2
		medW, _ := Quantile(waits, 0.5)
		results[p] = summary{medDeliv: medD, medP95: medW, medCuts: medC, totalCut: totalCuts}
		t.Logf("profile=%-10s alpha=%.2f | median_deliveries=%.1f / 288 | median_p95_wait=%s | median_target_drops=%.1f (total=%d) | median_aimd_cuts=%.1f (total=%d)",
			p, p.Alpha(), medD, FormatDuration(medW), medDrops, totalDrops, medC, totalCuts)
	}

	if results[ProfileSteady].medDeliv > results[ProfileAggressive].medDeliv ||
		results[ProfileAggressive].medDeliv > results[ProfileMax].medDeliv ||
		results[ProfileSteady].medDeliv >= results[ProfileMax].medDeliv {
		t.Fatalf("64-seed deliveries not monotone: %+v", results)
	}
	if results[ProfileSteady].medP95 > results[ProfileAggressive].medP95 ||
		results[ProfileAggressive].medP95 > results[ProfileMax].medP95 {
		t.Fatalf("64-seed p95 waits not monotone: %+v", results)
	}
	if results[ProfileMax].totalCut == 0 {
		t.Fatalf("expected cuts to still fire at max across 64 seeds")
	}
}

// Scenario 11 (PR 3 motivating case): Rework spiral prevention.
// A seat producing high-bounce diffs (75% rework) gets cut by 80% Wilson lower
// bound (bottleneck=rework) before flooding review, while clean peers stay at
// full capacity with 0 seat cuts.
func TestSimReworkSpiralPrevention(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	spiralAt := t0.Add(4 * time.Hour)
	buildDur := func(rng *rand.Rand) time.Duration {
		return time.Duration(25+rng.IntN(11)) * time.Minute
	}

	reworkBottleneckSeen := false
	rt := newSimRuntime(simConfig{
		Seed:           11,
		Profile:        ProfileAggressive,
		Tick:           5 * time.Minute,
		Warmup:         4 * time.Hour,
		Measure:        20 * time.Hour,
		ReviewerCount:  6,
		ReviewDuration: 5 * time.Minute,
		Seats: []simSeatConfig{
			{Name: "noisy", TrueCapacity: 4, ConfirmedWorkers: 4, Live: true, PullOnlyWhenWorkerFree: true, BuildDuration: buildDur, ReworkBounceProb: 0.05, EmitRework: true},
			{Name: "clean-a", TrueCapacity: 4, ConfirmedWorkers: 4, Live: true, PullOnlyWhenWorkerFree: true, BuildDuration: buildDur, ReworkBounceProb: 0.05, EmitRework: true},
			{Name: "clean-b", TrueCapacity: 4, ConfirmedWorkers: 4, Live: true, PullOnlyWhenWorkerFree: true, BuildDuration: buildDur, ReworkBounceProb: 0.05, EmitRework: true},
		},
		OnTick: func(now time.Time, r *simRuntime) {
			if now.Equal(spiralAt) {
				r.seats["noisy"].ReworkBounceProb = 0.75
			}
			if sc, ok := r.decision.Seats["noisy"]; ok && sc.Bottleneck.Signal == SignalRework && sc.X > 0 {
				reworkBottleneckSeen = true
			}
		},
	})
	rt.run(t0)

	if !reworkBottleneckSeen {
		t.Fatal("expected noisy seat to surface SignalRework bottleneck")
	}
	if rt.seatCuts["seat:noisy"] == 0 {
		t.Fatalf("expected rework spiral cuts on noisy seat, got 0 (target=%d)", rt.state.Seats["noisy"].Limiter.Target())
	}
	if rt.state.Seats["noisy"].Limiter.Target() >= 4 {
		t.Fatalf("expected noisy seat target < 4 under 75%% rework, got %d", rt.state.Seats["noisy"].Limiter.Target())
	}
	if rt.seatCuts["seat:clean-a"] != 0 || rt.seatCuts["seat:clean-b"] != 0 {
		t.Fatalf("clean peer seats should have 0 rework cuts, got %v", rt.seatCuts)
	}
}

// Scenario 12 (PR 3 motivating case): External compute saturation & fail-open.
// A fresh compute_queue pressure spike (0.92) cuts board WIP and surfaces
// bottleneck=external:compute_queue; after pressure eases, board recovers;
// an expired feed (ValidUntil < now) fails open with 0 cuts.
func TestSimExternalComputeSaturationAndFailOpen(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)
	spikeStart := t0.Add(6 * time.Hour)
	spikeEnd := t0.Add(14 * time.Hour)

	buildDur := func(rng *rand.Rand) time.Duration {
		return time.Duration(30+rng.IntN(11)) * time.Minute
	}
	makeSeats := func() []simSeatConfig {
		return []simSeatConfig{
			{Name: "b1", TrueCapacity: 3, ConfirmedWorkers: 3, Live: true, PullOnlyWhenWorkerFree: true, BuildDuration: buildDur},
			{Name: "b2", TrueCapacity: 3, ConfirmedWorkers: 3, Live: true, PullOnlyWhenWorkerFree: true, BuildDuration: buildDur},
			{Name: "b3", TrueCapacity: 3, ConfirmedWorkers: 3, Live: true, PullOnlyWhenWorkerFree: true, BuildDuration: buildDur},
		}
	}

	var (
		extBottleneckSeen bool
		targetDuringSpike int
	)
	rtLive := newSimRuntime(simConfig{
		Seed:           12,
		Profile:        ProfileAggressive,
		Tick:           5 * time.Minute,
		Warmup:         4 * time.Hour,
		Measure:        24 * time.Hour,
		ReviewerCount:  8,
		ReviewDuration: 5 * time.Minute,
		Seats:          makeSeats(),
		ExternalBoardFn: func(now time.Time) *ExternalPressure {
			if !now.Before(spikeStart) && now.Before(spikeEnd) {
				return &ExternalPressure{
					Value:      0.92,
					AsOf:       now,
					ValidUntil: now.Add(time.Minute),
					Label:      "compute_queue",
					Detail:     "queue=6 ratio=2.10",
				}
			}
			return &ExternalPressure{
				Value:      0.15,
				AsOf:       now,
				ValidUntil: now.Add(time.Minute),
				Label:      "compute_queue",
				Detail:     "queue=0 ratio=1.00",
			}
		},
		OnTick: func(now time.Time, r *simRuntime) {
			if r.decision.Board.Bottleneck.Signal == SignalExternal && r.decision.Board.Bottleneck.SubSignal == "compute_queue" {
				extBottleneckSeen = true
			}
			if now.Equal(spikeEnd.Add(-5 * time.Minute)) {
				targetDuringSpike = r.decision.Board.Target
			}
		},
	})
	rtLive.run(t0)
	targetAfterRecovery := rtLive.decision.Board.Target

	if !extBottleneckSeen || rtLive.boardCuts == 0 {
		t.Fatalf("expected external compute saturation cuts and external:compute_queue bottleneck (seen=%v cuts=%d)", extBottleneckSeen, rtLive.boardCuts)
	}
	if targetDuringSpike >= 9 {
		t.Fatalf("expected board target to shrink below 9 during external saturation, got %d", targetDuringSpike)
	}
	if targetAfterRecovery <= targetDuringSpike {
		t.Fatalf("expected board target to recover after external spike ended: during=%d after=%d", targetDuringSpike, targetAfterRecovery)
	}

	// Control run with expired ValidUntil: MUST fail open with 0 cuts!
	rtExpired := newSimRuntime(simConfig{
		Seed:           12,
		Profile:        ProfileAggressive,
		Tick:           5 * time.Minute,
		Warmup:         4 * time.Hour,
		Measure:        24 * time.Hour,
		ReviewerCount:  8,
		ReviewDuration: 5 * time.Minute,
		Seats:          makeSeats(),
		ExternalBoardFn: func(now time.Time) *ExternalPressure {
			return &ExternalPressure{
				Value:      0.99,
				AsOf:       now.Add(-5 * time.Minute),
				ValidUntil: now.Add(-time.Minute), // expired!
				Label:      "compute_queue",
			}
		},
	})
	rtExpired.run(t0)
	if rtExpired.boardCuts != 0 {
		t.Fatalf("expired external pressure feed must fail open with 0 cuts, got %d", rtExpired.boardCuts)
	}
}
