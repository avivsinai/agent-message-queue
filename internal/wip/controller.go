package wip

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"time"
)

// ClassifyItem assigns one work item to its accounting class using the seat's
// learned staleness horizon H_s. When hasHorizon is false (zero history), only
// ground-truth contradictions (such as MergedPROpenBead) become zombie and
// nothing is marked stale from age alone.
func ClassifyItem(item ItemObservation, ownerLive bool, horizon time.Duration, hasHorizon bool) WorkClass {
	if item.IsHuman || item.Owner == "user" || item.IsEpic {
		return ClassExcluded
	}
	if item.MergedPROpenBead {
		return ClassZombie
	}
	if item.IsBlocked || item.IsParked {
		return ClassParked
	}
	if item.IsDrain {
		return ClassDrain
	}
	if item.IsWaiting {
		return ClassWaiting
	}
	if !ownerLive {
		return ClassPaused
	}
	if hasHorizon && horizon > 0 {
		if item.EvidenceAgeBusy > 2*horizon {
			return ClassZombie
		}
		if item.EvidenceAgeBusy > horizon {
			return ClassStale
		}
	}
	return ClassActive
}

// StalenessHorizon returns the adaptive staleness horizon H_s = Q_95 of seat
// s's inter-evidence gaps over its last 64 gaps, falling back to the pooled
// fleet prior until the seat has MinSeatGapSamples (16) gaps, and returning
// (0, false) when the fleet has zero gap history.
func (s State) StalenessHorizon(seat string) (time.Duration, bool) {
	if ss, ok := s.Seats[seat]; ok && len(ss.EvidenceGaps.Values) >= MinSeatGapSamples {
		return Quantile(ss.EvidenceGaps.Values, 0.95)
	}
	var pooled []time.Duration
	names := sortedKeys(s.Seats)
	for _, name := range names {
		pooled = append(pooled, s.Seats[name].EvidenceGaps.Values...)
	}
	if len(pooled) == 0 {
		return 0, false
	}
	return Quantile(pooled, 0.95)
}

type seatCounts struct {
	active         int
	drain          int
	stale          int
	countedTaskIDs []string
}

// Step advances the controller deterministically by one snapshot observation.
// prev is never mutated.
func Step(prev State, obs Observation, profile Profile) (State, Decision) {
	profile = profile.Normalized()
	alpha := clampAlpha(profile.Alpha())
	next := prev.Clone()

	// 1. Determine time delta and seat liveness.
	var dt time.Duration
	if !prev.LastAt.IsZero() && obs.At.After(prev.LastAt) {
		dt = obs.At.Sub(prev.LastAt)
	}

	seatNamesSet := make(map[string]struct{}, len(next.Seats)+len(obs.Seats))
	for name := range next.Seats {
		seatNamesSet[name] = struct{}{}
	}
	for name := range obs.Seats {
		seatNamesSet[name] = struct{}{}
	}
	for _, item := range obs.Items {
		if item.Owner != "" && item.Owner != "user" && !item.IsHuman {
			seatNamesSet[item.Owner] = struct{}{}
		}
		if item.DrainSeat != "" && item.DrainSeat != "user" {
			seatNamesSet[item.DrainSeat] = struct{}{}
		}
	}
	seatNames := make([]string, 0, len(seatNamesSet))
	for name := range seatNamesSet {
		seatNames = append(seatNames, name)
	}
	sort.Strings(seatNames)

	anyLive := false
	for _, name := range seatNames {
		if obs.Seats[name].Live {
			anyLive = true
			break
		}
	}

	// Advance busy-time clocks ONLY across live intervals so idle nights and
	// weekends contribute exactly zero elapsed time.
	if dt > 0 && next.WasAnyLive && anyLive {
		next.Busy += dt
	}
	next.WasAnyLive = anyLive
	if !obs.At.IsZero() && (next.LastAt.IsZero() || obs.At.After(next.LastAt)) {
		next.LastAt = obs.At
	}

	// Initialize unseen seats and advance per-seat busy clocks + evidence gaps.
	for _, name := range seatNames {
		so := obs.Seats[name]
		ss, exists := next.Seats[name]
		if !exists {
			initW := max(1, max(so.ConfirmedWorkers, so.Active+so.Drain))
			ss = SeatState{
				Limiter: Limiter{
					W: float64(initW),
				},
				EvidenceGaps:    DurationRing{Cap: GapRingCap},
				ActiveTimes:     DurationRing{Cap: ActiveTimeRingCap},
				WakeWaits:       DurationRing{Cap: WaitWindowCap},
				WakeBaseline:    NewBlockMinBaseline(),
				Rework:          BoolRing{Cap: ReworkSeatCap},
				LastCongested:   make(map[string]bool),
				StartupCredited: StringRing{Cap: SeenEventCap},
			}
		}
		if dt > 0 && ss.WasLive && so.Live {
			ss.Busy += dt
		}
		ss.WasLive = so.Live
		// If still in startup (never cut) and confirmed worker supply grew, adopt it.
		if !ss.Limiter.HasCut && so.ConfirmedWorkers > 0 && float64(so.ConfirmedWorkers) > ss.Limiter.W {
			ss.Limiter.W = float64(so.ConfirmedWorkers)
		}
		for _, gap := range so.EvidenceGaps {
			if gap > 0 {
				ss.EvidenceGaps.Push(gap, GapRingCap)
			}
		}
		next.Seats[name] = ss
	}

	// 2. Classify items (or fall back to direct counts) and compute n_s, N, uncounted.
	countsBySeat := make(map[string]*seatCounts, len(seatNames))
	for _, name := range seatNames {
		countsBySeat[name] = &seatCounts{}
	}
	uncounted := make(map[string]int)
	var boardActive, boardWaiting int
	var boardTaskIDs []string

	if len(obs.Items) > 0 {
		// Deduplicate board delivery inventory by DeliveryRoot so subagents,
		// retries, and split child beads under one root count once.
		rootClass := make(map[string]WorkClass)
		rootIDs := make(map[string]string)
		rootOrder := make([]string, 0, len(obs.Items))

		for _, item := range obs.Items {
			ownerLive := obs.Seats[item.Owner].Live
			horizon, hasHorizon := next.StalenessHorizon(item.Owner)
			cls := ClassifyItem(item, ownerLive, horizon, hasHorizon)

			switch cls {
			case ClassActive:
				if sc := countsBySeat[item.Owner]; sc != nil {
					sc.active++
					if item.ID != "" {
						sc.countedTaskIDs = append(sc.countedTaskIDs, item.ID)
					}
				}
			case ClassDrain:
				drainSeat := item.DrainSeat
				if drainSeat == "" {
					drainSeat = item.Owner
				}
				if sc := countsBySeat[drainSeat]; sc != nil {
					sc.drain++
					if item.ID != "" {
						sc.countedTaskIDs = append(sc.countedTaskIDs, item.ID)
					}
				}
			case ClassStale:
				if sc := countsBySeat[item.Owner]; sc != nil {
					sc.stale++
				}
				uncounted[string(ClassStale)]++
			case ClassZombie, ClassPaused, ClassParked, ClassExcluded:
				uncounted[string(cls)]++
			}

			if cls == ClassActive || cls == ClassWaiting {
				root := item.DeliveryRoot
				if root == "" {
					root = item.ID
				}
				if _, seen := rootClass[root]; !seen {
					rootOrder = append(rootOrder, root)
					rootClass[root] = cls
					rootIDs[root] = root
				} else if cls == ClassActive {
					// Active supersedes waiting for display breakdown.
					rootClass[root] = ClassActive
				}
			}
		}

		for _, root := range rootOrder {
			if rootClass[root] == ClassActive {
				boardActive++
			} else {
				boardWaiting++
			}
			if id := rootIDs[root]; id != "" {
				boardTaskIDs = append(boardTaskIDs, id)
			}
		}
		sort.Strings(boardTaskIDs)
		for _, name := range seatNames {
			sort.Strings(countsBySeat[name].countedTaskIDs)
		}
	} else {
		for _, name := range seatNames {
			so := obs.Seats[name]
			sc := countsBySeat[name]
			sc.active = max(0, so.Active)
			sc.drain = max(0, so.Drain)
			sc.stale = max(0, so.Stale)
			sc.countedTaskIDs = slices.Clone(so.CountedTaskIDs)
			sort.Strings(sc.countedTaskIDs)
			if so.Live {
				boardActive += sc.active
			}
			if sc.stale > 0 {
				uncounted[string(ClassStale)] += sc.stale
			}
		}
		boardWaiting = max(0, obs.BoardWaiting)
		boardTaskIDs = slices.Clone(obs.BoardTaskIDs)
		sort.Strings(boardTaskIDs)
	}
	boardN := boardActive + boardWaiting

	// If a seat started with active work already in flight on first observation,
	// ensure its cold-start W is at least its confirmed active+drain count.
	for _, name := range seatNames {
		if _, existed := prev.Seats[name]; !existed {
			ss := next.Seats[name]
			ns := countsBySeat[name].active + countsBySeat[name].drain
			if float64(ns) > ss.Limiter.W {
				ss.Limiter.W = float64(ns)
				next.Seats[name] = ss
			}
		}
	}

	// 3. Fold in completed waits and rework outcomes (with ID deduplication).
	for _, wc := range obs.WaitCompletions {
		if wc.ID != "" && !next.SeenWaits.Add(wc.ID, SeenEventCap) {
			continue
		}
		if !wc.At.IsZero() && wc.At.After(next.Cursor) {
			next.Cursor = wc.At
		}
		wait := max(time.Duration(0), wc.Wait)
		switch wc.Kind {
		case WaitReview:
			next.ReviewWaits.Push(wait, WaitWindowCap)
			next.ReviewBaseline.Observe(wait, next.BoardCongested[string(SignalReviewWait)])
		case WaitMerge:
			next.MergeWaits.Push(wait, WaitWindowCap)
			next.MergeBaseline.Observe(wait, next.BoardCongested[string(SignalMergeWait)])
		case WaitWake:
			if wc.Seat == "" {
				continue
			}
			ss, ok := next.Seats[wc.Seat]
			if !ok {
				continue
			}
			ss.WakeWaits.Push(wait, WaitWindowCap)
			ss.WakeBaseline.Observe(wait, ss.LastCongested[string(SignalWakeWait)])
			next.Seats[wc.Seat] = ss
		}
	}

	for _, rw := range obs.Rework {
		if rw.ID != "" && !next.SeenRework.Add(rw.ID, SeenEventCap) {
			continue
		}
		if !rw.At.IsZero() && rw.At.After(next.Cursor) {
			next.Cursor = rw.At
		}
		next.FleetRework.Push(rw.Bounced, ReworkFleetCap)
		if ss, ok := next.Seats[rw.Seat]; ok {
			ss.Rework.Push(rw.Bounced, ReworkSeatCap)
			next.Seats[rw.Seat] = ss
		}
	}

	// Group currently-waiting (right-censored) items by queue.
	var reviewActiveWaits, mergeActiveWaits []ActiveWait
	wakeActiveWaits := make(map[string][]ActiveWait)
	for _, aw := range obs.ActiveWaits {
		switch aw.Kind {
		case WaitReview:
			reviewActiveWaits = append(reviewActiveWaits, aw)
		case WaitMerge:
			mergeActiveWaits = append(mergeActiveWaits, aw)
		case WaitWake:
			if aw.Seat != "" {
				wakeActiveWaits[aw.Seat] = append(wakeActiveWaits[aw.Seat], aw)
			}
		}
	}

	// 4. Evaluate per-seat signals, fuse (max + argmax), and collect per-seat acks.
	seatAcks := make(map[string][]AckEvent)
	var boardAcks []AckEvent
	for _, ack := range obs.Acks {
		if ack.ID != "" && !next.SeenAcks.Add(ack.ID, SeenEventCap) {
			continue
		}
		if !ack.At.IsZero() && ack.At.After(next.Cursor) {
			next.Cursor = ack.At
		}
		if ack.Seat != "" {
			seatAcks[ack.Seat] = append(seatAcks[ack.Seat], ack)
		}
		if ack.Board {
			boardAcks = append(boardAcks, ack)
		}
	}

	var limitChanges []LimitChange
	seatScopes := make(map[string]Scope, len(seatNames))
	sumLiveTargets := 0
	sumAllTargets := 0

	fleetBounces := next.FleetRework.TrueCount()
	fleetTotal := len(next.FleetRework.Values)

	for _, name := range seatNames {
		so := obs.Seats[name]
		ss := next.Seats[name]
		sc := countsBySeat[name]
		ns := sc.active + sc.drain

		wakeSig, oldestWake := evalWaitSignal(
			SignalWakeWait,
			ss.WakeWaits.Values,
			wakeActiveWaits[name],
			ss.WakeBaseline,
			obs.Cadence,
			alpha,
			&ss.WakePersist,
			ss.Busy,
		)
		staleSig := evalStaleSignal(sc.active, sc.stale, next, name)
		quotaSig, quotaExhausted := evalQuotaSignal(so.Quota)
		reworkSig := evalReworkSignal(ss.Rework, fleetBounces, fleetTotal)
		extSig := evalExternalSignal(so.External, obs.At, alpha)

		signals := []SignalReading{wakeSig, staleSig, quotaSig, reworkSig, extSig}
		xs, bottleneck := fuseSignals(signals)

		ss.LastCongested[string(SignalWakeWait)] = wakeSig.Active && (wakeSig.Pressure > 0 || wakeSig.Util > 0.5)

		// Capture bound before processing acks in this step.
		wasBound := ss.Limiter.Bound || (so.Live && ns >= ss.Limiter.Target())

		// Completion-clocked AIMD growth on clean acks when bound and x <= 0.
		if so.Live {
			for _, ack := range seatAcks[name] {
				if ack.Forced {
					continue
				}
				oldW := ss.Limiter.W
				applied := applyAck(&ss.Limiter, &ss.ActiveTimes, &ss.StartupCredited, ack, wasBound, xs, alpha)
				if applied && ss.Limiter.W != oldW {
					limitChanges = append(limitChanges, LimitChange{
						Scope:     "seat:" + name,
						Direction: "up",
						OldW:      oldW,
						NewW:      ss.Limiter.W,
					})
				}
			}
		}

		// Congestion cut at most once per seat response time (median active time)
		// once in-flight load has drained to the previously reduced window (one cut per flight).
		if so.Live && xs > 0 {
			respTime := seatResponseTime(ss)
			drainedToWindow := !ss.Limiter.HasCut || float64(ns) <= math.Ceil(ss.Limiter.W)
			if drainedToWindow && (!ss.Limiter.HasCut || (ss.Busy-ss.Limiter.LastCut) >= respTime) {
				oldW := ss.Limiter.W
				cutLimiter(&ss.Limiter, float64(ns), wasBound, xs, alpha, ss.Busy)
				if bottleneck.Signal == SignalWakeWait && ss.WakePersist.Hot {
					ss.WakePersist.HotSince = ss.Busy
				}
				if ss.Limiter.W != oldW {
					limitChanges = append(limitChanges, LimitChange{
						Scope:     "seat:" + name,
						Direction: "down",
						Signal:    bottleneck.Signal,
						OldW:      oldW,
						NewW:      ss.Limiter.W,
					})
				}
			}
		}

		// Update bound flag for the post-step window.
		if so.Live {
			ss.Limiter.Bound = ns >= ss.Limiter.Target()
		}
		next.Seats[name] = ss

		target := ss.Limiter.Target()
		sumAllTargets += target
		if so.Live {
			sumLiveTargets += target
		}

		horizon, _ := next.StalenessHorizon(name)
		headroom := 0
		if so.Live && !quotaExhausted && target > ns {
			headroom = target - ns
		}
		phase := scopePhase(ns, target, xs, ss.Limiter.InSlowStart())
		seatScope := Scope{
			Active:         ns,
			Drain:          sc.drain,
			Stale:          sc.stale,
			Target:         target,
			W:              ss.Limiter.W,
			Headroom:       headroom,
			X:              xs,
			Phase:          phase,
			Live:           so.Live,
			QuotaExhausted: quotaExhausted,
			Horizon:        horizon,
			Bottleneck:     bottleneck,
			Signals:        signals,
			CountedTaskIDs: sc.countedTaskIDs,
		}
		if oldestWake.ID != "" {
			seatScope.OldestWaitID = oldestWake.ID
			seatScope.OldestWaitAge = oldestWake.Age
			seatScope.OldestWaitKind = WaitWake
		}
		seatScopes[name] = seatScope
	}

	// 5. Evaluate board signals, fuse (max + argmax), and update board limiter.
	revPersist := next.BoardPersist[string(SignalReviewWait)]
	reviewSig, oldestReview := evalWaitSignal(
		SignalReviewWait,
		next.ReviewWaits.Values,
		reviewActiveWaits,
		next.ReviewBaseline,
		obs.Cadence,
		alpha,
		&revPersist,
		next.Busy,
	)
	next.BoardPersist[string(SignalReviewWait)] = revPersist

	mergePersist := next.BoardPersist[string(SignalMergeWait)]
	mergeSig, oldestMerge := evalWaitSignal(
		SignalMergeWait,
		next.MergeWaits.Values,
		mergeActiveWaits,
		next.MergeBaseline,
		obs.Cadence,
		alpha,
		&mergePersist,
		next.Busy,
	)
	next.BoardPersist[string(SignalMergeWait)] = mergePersist

	extBoardSig := evalExternalSignal(obs.ExternalBoard, obs.At, alpha)

	boardSignals := []SignalReading{reviewSig, mergeSig, extBoardSig}
	xb, boardBottleneck := fuseSignals(boardSignals)

	next.BoardCongested[string(SignalReviewWait)] = reviewSig.Active && (reviewSig.Pressure > 0 || reviewSig.Util > 0.5)
	next.BoardCongested[string(SignalMergeWait)] = mergeSig.Active && (mergeSig.Pressure > 0 || mergeSig.Util > 0.5)

	// Compute current effective board target for bound checks.
	effectiveBoardTarget := func() int {
		if next.Board.Unconstrained {
			if sumLiveTargets > 0 {
				return sumLiveTargets
			}
			return max(1, sumAllTargets)
		}
		bw := next.Board.Target()
		if sumLiveTargets > 0 {
			return min(bw, sumLiveTargets)
		}
		return bw
	}

	boardWasBound := next.Board.Bound || (anyLive && !next.Board.Unconstrained && boardN >= effectiveBoardTarget())

	if anyLive {
		for _, ack := range boardAcks {
			if ack.Forced {
				continue
			}
			// While board is unconstrained, still record active times for baseline response time.
			if next.Board.Unconstrained {
				if ack.Kind == AckCompletion && ack.ActiveTime > 0 {
					next.BoardActiveTimes.Push(ack.ActiveTime, ActiveTimeRingCap)
				}
				continue
			}
			oldW := next.Board.W
			applied := applyAck(&next.Board, &next.BoardActiveTimes, nil, ack, boardWasBound, xb, alpha)
			if applied && next.Board.W != oldW {
				limitChanges = append(limitChanges, LimitChange{
					Scope:     "board",
					Direction: "up",
					OldW:      oldW,
					NewW:      next.Board.W,
				})
			}
		}
	}

	if anyLive && xb > 0 {
		respTime := boardResponseTime(next)
		drainedToWindow := !next.Board.HasCut || next.Board.Unconstrained || float64(boardN) <= math.Ceil(next.Board.W)
		if drainedToWindow && (!next.Board.HasCut || (next.Busy-next.Board.LastCut) >= respTime) {
			oldW := next.Board.W
			if next.Board.Unconstrained {
				// First shared friction establishes the board window from in-flight WIP.
				next.Board.W = math.Max(float64(max(1, sumLiveTargets)), float64(boardN))
				oldW = next.Board.W
			}
			cutLimiter(&next.Board, float64(boardN), boardWasBound, xb, alpha, next.Busy)
			if bp, ok := next.BoardPersist[string(boardBottleneck.Signal)]; ok && bp.Hot {
				bp.HotSince = next.Busy
				next.BoardPersist[string(boardBottleneck.Signal)] = bp
			}
			if next.Board.W != oldW || !prev.Board.HasCut {
				limitChanges = append(limitChanges, LimitChange{
					Scope:     "board",
					Direction: "down",
					Signal:    boardBottleneck.Signal,
					OldW:      oldW,
					NewW:      next.Board.W,
				})
			}
		}
	}

	boardTarget := effectiveBoardTarget()
	if anyLive {
		next.Board.Bound = !next.Board.Unconstrained && boardN >= boardTarget
	}

	seatOpenSum := 0
	for _, name := range seatNames {
		seatOpenSum += seatScopes[name].Headroom
	}

	boardHeadroom := 0
	if anyLive && boardTarget > boardN {
		boardHeadroom = boardTarget - boardN
	}
	boardW := next.Board.W
	if next.Board.Unconstrained {
		boardW = float64(boardTarget)
	}
	boardPhase := scopePhase(boardN, boardTarget, xb, next.Board.Unconstrained || next.Board.InSlowStart())

	boardScope := Scope{
		Active:         boardN,
		Waiting:        boardWaiting,
		Target:         boardTarget,
		W:              boardW,
		Headroom:       boardHeadroom,
		X:              xb,
		Phase:          boardPhase,
		Live:           anyLive,
		Unconstrained:  next.Board.Unconstrained,
		Bottleneck:     boardBottleneck,
		Signals:        boardSignals,
		CountedTaskIDs: boardTaskIDs,
	}
	// Surface the oldest waiting item for the board's active bottleneck (or overall oldest wait).
	switch boardBottleneck.Signal {
	case SignalMergeWait:
		if oldestMerge.ID != "" {
			boardScope.OldestWaitID = oldestMerge.ID
			boardScope.OldestWaitAge = oldestMerge.Age
			boardScope.OldestWaitKind = WaitMerge
		}
	case SignalReviewWait:
		if oldestReview.ID != "" {
			boardScope.OldestWaitID = oldestReview.ID
			boardScope.OldestWaitAge = oldestReview.Age
			boardScope.OldestWaitKind = WaitReview
		}
	default:
		if oldestReview.Age >= oldestMerge.Age && oldestReview.ID != "" {
			boardScope.OldestWaitID = oldestReview.ID
			boardScope.OldestWaitAge = oldestReview.Age
			boardScope.OldestWaitKind = WaitReview
		} else if oldestMerge.ID != "" {
			boardScope.OldestWaitID = oldestMerge.ID
			boardScope.OldestWaitAge = oldestMerge.Age
			boardScope.OldestWaitKind = WaitMerge
		}
	}

	idleSlots := 0
	if obs.ReadyQueueKnown && obs.ReadyQueueLen <= 0 && anyLive && xb <= 0 {
		idleSlots = min(boardHeadroom, seatOpenSum)
	}

	if len(uncounted) == 0 {
		uncounted = nil
	}

	decision := Decision{
		Version:      StateVersion,
		At:           obs.At,
		Profile:      profile,
		Alpha:        alpha,
		Board:        boardScope,
		Seats:        seatScopes,
		Uncounted:    uncounted,
		IdleSlots:    idleSlots,
		LimitChanges: limitChanges,
	}
	return next, decision
}

func evalWaitSignal(
	kind SignalKind,
	completed []time.Duration,
	active []ActiveWait,
	baseline BlockMinBaseline,
	cadence time.Duration,
	alpha float64,
	persist *QueuePersist,
	busyClock time.Duration,
) (SignalReading, ActiveWait) {
	var oldest ActiveWait
	for _, aw := range active {
		if aw.Age > oldest.Age || (aw.Age == oldest.Age && (oldest.ID == "" || aw.ID < oldest.ID)) {
			oldest = aw
		}
	}

	baseVal, hasBase := baseline.Value()
	if !hasBase {
		if persist != nil {
			*persist = QueuePersist{}
		}
		return SignalReading{Signal: kind, Active: false, Pressure: -1}, oldest
	}
	effectiveBase := baseVal
	if cadence > effectiveBase {
		effectiveBase = cadence
	}
	if effectiveBase < minWaitFloor {
		effectiveBase = minWaitFloor
	}

	// Build the last-16 request window: up to WaitWindowCap oldest active waits
	// plus the most-recent completed waits to fill WaitWindowCap.
	activeSorted := slices.Clone(active)
	sort.Slice(activeSorted, func(i, j int) bool {
		if activeSorted[i].Age != activeSorted[j].Age {
			return activeSorted[i].Age > activeSorted[j].Age // oldest first
		}
		return activeSorted[i].ID < activeSorted[j].ID
	})
	if len(activeSorted) > WaitWindowCap {
		activeSorted = activeSorted[:WaitWindowCap]
	}

	needCompleted := WaitWindowCap - len(activeSorted)
	startCompleted := max(0, len(completed)-needCompleted)
	samples := make([]WaitSample, 0, len(activeSorted)+len(completed)-startCompleted)
	for _, w := range completed[startCompleted:] {
		samples = append(samples, WaitSample{Wait: w, Censored: false})
	}
	for _, aw := range activeSorted {
		samples = append(samples, WaitSample{Wait: aw.Age, Censored: true})
	}
	if len(samples) == 0 {
		if persist != nil {
			*persist = QueuePersist{}
		}
		return SignalReading{Signal: kind, Active: false, Pressure: -1}, oldest
	}

	q, ok := KaplanMeierMedian(samples)
	if !ok {
		if persist != nil {
			*persist = QueuePersist{}
		}
		return SignalReading{Signal: kind, Active: false, Pressure: -1}, oldest
	}

	u := 0.0
	if q > effectiveBase {
		u = 1.0 - float64(effectiveBase)/float64(q)
	}
	x := PressureFromUtil(u, alpha)

	// CoDel sojourn persistence: clear when queue empties or pressure <= 0;
	// require x > 0 to persist continuously for at least one baseline interval
	// B_k before surfacing actionable congestion (x > 0) to the limiter.
	persistNote := ""
	if len(active) == 0 || x <= 0 {
		if persist != nil {
			*persist = QueuePersist{}
		}
		if len(active) == 0 && x > 0 {
			// Queue already drained empty; hold probing without cutting an empty queue.
			x = 0
		}
	} else if persist != nil {
		if !persist.Hot {
			persist.Hot = true
			persist.HotSince = busyClock
		}
		elapsed := busyClock - persist.HotSince
		if elapsed < effectiveBase {
			// Transient burst: halt probing (x = 0) while checking if it clears within B_k.
			x = 0
			persistNote = fmt.Sprintf(", warming %s/%s", FormatDuration(elapsed), FormatDuration(effectiveBase))
		} else {
			persistNote = fmt.Sprintf(", persisted %s", FormatDuration(elapsed))
		}
	}

	cmp := "<="
	if u > alpha {
		cmp = ">"
	}
	detail := fmt.Sprintf("%s: median %s vs baseline %s (u=%.2f %s alpha=%.2f%s)",
		kind, FormatDuration(q), FormatDuration(effectiveBase), u, cmp, alpha, persistNote)

	return SignalReading{
		Signal:   kind,
		Active:   true,
		Pressure: x,
		Observed: q,
		Baseline: effectiveBase,
		Util:     u,
		Detail:   detail,
	}, oldest
}

func evalStaleSignal(active, stale int, s State, seat string) SignalReading {
	if stale <= 0 {
		return SignalReading{Signal: SignalStaleWork, Active: false, Pressure: -1}
	}
	denom := active + stale
	u := float64(stale) / float64(denom)
	horizon, _ := s.StalenessHorizon(seat)
	detail := fmt.Sprintf("%s: %d stale of %d active+stale (horizon %s, x=%.2f)",
		SignalStaleWork, stale, denom, FormatDuration(horizon), u)
	return SignalReading{
		Signal:   SignalStaleWork,
		Active:   true,
		Pressure: clampFloat(u, 0, 1),
		Util:     u,
		Baseline: horizon,
		Detail:   detail,
	}
}

func evalQuotaSignal(q *QuotaObservation) (SignalReading, bool) {
	if q == nil || q.Cap <= 0 || q.ResetIn <= 0 {
		return SignalReading{Signal: SignalQuota, Active: false, Pressure: -1}, false
	}
	winPrefix := ""
	if q.WindowName != "" {
		winPrefix = q.WindowName + " "
	}
	remaining := q.Cap - q.Used
	if remaining <= 0 {
		detail := fmt.Sprintf("%s: %sexhausted (used %.0f/%.0f, resets in %s)",
			SignalQuota, winPrefix, q.Used, q.Cap, FormatDuration(q.ResetIn))
		return SignalReading{
			Signal:   SignalQuota,
			Active:   true,
			Pressure: 1.0,
			Util:     1.0,
			Detail:   detail,
		}, true
	}
	burn := max(0.0, q.BurnPerSec)
	d := burn * q.ResetIn.Seconds() / remaining
	x := clampFloat(d-1.0, -1, 1)
	detail := fmt.Sprintf("%s: %space d=%.2f (%.0f/%.0f remaining, resets in %s)",
		SignalQuota, winPrefix, d, remaining, q.Cap, FormatDuration(q.ResetIn))
	return SignalReading{
		Signal:   SignalQuota,
		Active:   true,
		Pressure: x,
		Util:     clampFloat(d, 0, 10),
		Detail:   detail,
	}, false
}

func evalReworkSignal(seatRing BoolRing, fleetBounces, fleetTotal int) SignalReading {
	total := len(seatRing.Values)
	if total < MinReworkSamples {
		return SignalReading{Signal: SignalRework, Active: false, Pressure: -1}
	}
	bounces := seatRing.TrueCount()
	rs := WilsonLowerBound(bounces, total, WilsonZ80)

	// Exclude this seat's own recent window from the fleet reference so a
	// single-seat fleet or fleet-wide rework spiral cannot mask itself in r_0.
	peerTotal := max(0, fleetTotal-total)
	peerBounces := max(0, fleetBounces-bounces)
	r0 := 0.25
	refLabel := "floor"
	if peerTotal >= MinReworkSamples {
		r0 = float64(peerBounces) / float64(peerTotal)
		refLabel = "fleet"
	}
	if r0 >= 1.0 {
		r0 = 0.999
	}

	x := -1.0
	// Require at least 2 bounces so a single unlucky review never triggers a cut.
	if bounces >= 2 && rs > r0 {
		x = clampFloat((rs-r0)/(1.0-r0), 0, 1)
	}
	detail := fmt.Sprintf("%s: %d/%d bounced (wilson80=%.2f vs %s %.2f)",
		SignalRework, bounces, total, rs, refLabel, r0)
	return SignalReading{
		Signal:   SignalRework,
		Active:   true,
		Pressure: x,
		Util:     rs,
		Detail:   detail,
	}
}

func evalExternalSignal(ext *ExternalPressure, now time.Time, alpha float64) SignalReading {
	if ext == nil || math.IsNaN(ext.Value) || math.IsInf(ext.Value, 0) {
		return SignalReading{Signal: SignalExternal, Active: false, Pressure: -1}
	}
	if !ext.ValidUntil.IsZero() && !now.IsZero() && now.After(ext.ValidUntil) {
		return SignalReading{Signal: SignalExternal, Active: false, Pressure: -1}
	}
	p := clampFloat(ext.Value, 0, 1)
	x := PressureFromUtil(p, alpha)
	name := string(SignalExternal)
	if ext.Label != "" {
		name += ":" + ext.Label
	}
	cmp := "<="
	if p > alpha {
		cmp = ">"
	}
	detail := fmt.Sprintf("%s: p=%.2f %s alpha=%.2f", name, p, cmp, alpha)
	if ext.Detail != "" {
		detail += " (" + ext.Detail + ")"
	}
	return SignalReading{
		Signal:    SignalExternal,
		SubSignal: ext.Label,
		Active:    true,
		Pressure:  x,
		Util:      p,
		Detail:    detail,
	}
}

func fuseSignals(signals []SignalReading) (float64, SignalReading) {
	maxX := -1.0
	var bottleneck SignalReading
	for _, sig := range signals {
		if !sig.Active {
			continue
		}
		if sig.Pressure > maxX {
			maxX = sig.Pressure
			bottleneck = sig
		}
	}
	if maxX <= 0 {
		// Only attribute an active bottleneck when overloaded (x > 0).
		return maxX, SignalReading{Signal: SignalNone, Pressure: maxX}
	}
	return maxX, bottleneck
}

func applyAck(
	l *Limiter,
	activeTimes *DurationRing,
	startupCredited *StringRing,
	ack AckEvent,
	wasBound bool,
	x float64,
	alpha float64,
) bool {
	inSlowStart := l.InSlowStart()

	// Compute active-time weight BEFORE appending this completion so a sudden
	// burst of micro-beads cannot immediately shrink the baseline median.
	weight := 1.0
	if !inSlowStart && ack.Kind == AckCompletion && ack.ActiveTime > 0 && activeTimes != nil {
		if med, ok := activeTimes.Median(); ok && med > 0 {
			weight = math.Min(1.0, float64(ack.ActiveTime)/float64(med))
		}
	}

	// Always record real completion active times for future weighting and response times.
	if ack.Kind == AckCompletion && ack.ActiveTime > 0 && activeTimes != nil {
		activeTimes.Push(ack.ActiveTime, ActiveTimeRingCap)
	}

	if !wasBound || x > 0 {
		return false
	}

	if inSlowStart {
		switch ack.Kind {
		case AckFirstEvidence:
			if startupCredited != nil && ack.TaskID != "" {
				if !startupCredited.Add(ack.TaskID, SeenEventCap) {
					return false
				}
			}
			weight = 1.0
		case AckCompletion:
			if startupCredited != nil && ack.TaskID != "" && startupCredited.Contains(ack.TaskID) {
				// Already credited for first evidence during startup; do not double-count.
				return false
			}
			weight = 1.0
		default:
			return false
		}
		l.W += weight * (-x)
		return true
	}

	// Cruise mode: only clean completions probe.
	if ack.Kind != AckCompletion {
		return false
	}
	if l.W < 1 {
		l.W = 1
	}
	l.W += weight * (-x) * alpha / ((1.0 - alpha) * l.W)
	return true
}

func cutLimiter(l *Limiter, n float64, wasBound bool, x, alpha float64, busyClock time.Duration) {
	// When the limiter was bound at its current window, cut smoothly from W so a
	// transient completion dip on the same tick or small x does not snap off a
	// full integer slot prematurely. When unbound (unused capacity or first
	// friction), cut from min(W, n) so an unused limit cannot wind up.
	base := l.W
	if !wasBound || l.Unconstrained {
		base = math.Min(l.W, n)
	}
	newW := math.Max(1.0, base*(1.0-(1.0-alpha)*x))
	l.W = newW
	l.Ssthresh = newW
	l.LastCut = busyClock
	l.HasCut = true
	l.Unconstrained = false
}

func seatResponseTime(ss SeatState) time.Duration {
	if med, ok := ss.ActiveTimes.Median(); ok && med > 0 {
		return med
	}
	if b, ok := ss.WakeBaseline.Value(); ok && b > 0 {
		return b
	}
	return 0
}

func boardResponseTime(s State) time.Duration {
	var best time.Duration
	if b, ok := s.ReviewBaseline.Value(); ok && b > best {
		best = b
	}
	if b, ok := s.MergeBaseline.Value(); ok && b > best {
		best = b
	}
	if med, ok := s.BoardActiveTimes.Median(); ok && med > best {
		best = med
	}
	return best
}

func scopePhase(active, target int, x float64, inSlowStart bool) Phase {
	if x > 0 {
		return PhaseCongested
	}
	if active >= target {
		return PhaseFull
	}
	if inSlowStart {
		return PhaseStartup
	}
	return PhaseOpen
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
