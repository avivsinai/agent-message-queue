package board

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"github.com/avivsinai/agent-message-queue/internal/wip"
)

const (
	wipStateFile    = "wip-state.json"
	wipPressureFile = "wip-pressure.json"
)

// WIPStepOptions configures one board-side dynamic WIP controller step.
type WIPStepOptions struct {
	Profile      wip.Profile
	PressureFile string // optional override for extensions/board/wip-pressure.json
}

// ObserveWIP projects a board Model into a wip.Observation using the shared
// boardcontract active-work classifier and any fresh account quota telemetry
// attached to m.Usage.
func ObserveWIP(m Model, cfg Config, now time.Time) wip.Observation {
	return ObserveWIPWithSnapshot(m, Snapshot{}, cfg, nil, now)
}

// ObserveWIPWithSnapshot projects a board Model and its backing Snapshot into a
// wip.Observation, wiring review wait, stale work, per-seat quota pacing (5h
// and 7d rolling windows), per-seat rework outcomes, and optional external
// compute pressure.
func ObserveWIPWithSnapshot(m Model, snap Snapshot, cfg Config, ext *wip.ExternalPressure, now time.Time) wip.Observation {
	if now.IsZero() {
		now = m.GeneratedAt
	}
	pausing := newSeatPauseIndex(m)

	seats := make(map[string]wip.SeatObservation, len(m.Stations))
	for _, st := range m.Stations {
		if st.Handle == "" || st.Handle == boardcontract.HumanOwnerHandle {
			continue
		}
		live := !isStationPaused(st.State)
		cur, exists := seats[st.Handle]
		if !exists {
			cur = wip.SeatObservation{Live: live, ConfirmedWorkers: 1}
		} else if live {
			// If any session station for this handle is live, treat the seat as live.
			cur.Live = true
		}
		seats[st.Handle] = cur
	}

	var (
		reviewActiveWaits []wip.ActiveWait
		reviewCompletions []wip.WaitCompletion
		acks              []wip.AckEvent
		waitingCount      int
		boardTaskIDs      []string
		seenCard          = map[string]bool{}
	)

	inspectCard := func(c Card) {
		if c.ID != "" {
			if seenCard[c.ID] {
				return
			}
			seenCard[c.ID] = true
		}
		aw := cardToActiveWorkItem(c, pausing.cardPaused(c), cfg, now)
		res := boardcontract.ClassifyActiveWork(aw)
		owner := aw.Assignee

		switch res.Class {
		case boardcontract.ActiveWorkActive:
			if owner != "" && owner != boardcontract.HumanOwnerHandle {
				so, ok := seats[owner]
				if !ok {
					so = wip.SeatObservation{Live: !aw.SeatPaused, ConfirmedWorkers: 1}
				}
				so.Active++
				if c.ID != "" {
					so.CountedTaskIDs = append(so.CountedTaskIDs, c.ID)
				}
				seats[owner] = so
				if !c.UpdatedAt.IsZero() && c.ID != "" {
					acks = append(acks, wip.AckEvent{
						ID:     "evid:" + c.ID,
						TaskID: c.ID,
						Seat:   owner,
						Kind:   wip.AckFirstEvidence,
						At:     c.UpdatedAt,
					})
				}
			}
			if c.ID != "" {
				boardTaskIDs = append(boardTaskIDs, c.ID)
			}

		case boardcontract.ActiveWorkWaiting:
			waitingCount++
			if c.ID != "" {
				boardTaskIDs = append(boardTaskIDs, c.ID)
			}
			since := reviewWaitStart(c)
			if !since.IsZero() && !now.IsZero() {
				age := max(time.Duration(0), now.Sub(since))
				reviewActiveWaits = append(reviewActiveWaits, wip.ActiveWait{
					ID:   c.ID,
					Kind: wip.WaitReview,
					Age:  age,
				})
			}

		case boardcontract.ActiveWorkUncounted:
			if res.Reason == boardcontract.ReasonStale && owner != "" && owner != boardcontract.HumanOwnerHandle {
				so, ok := seats[owner]
				if !ok {
					so = wip.SeatObservation{Live: !aw.SeatPaused, ConfirmedWorkers: 1}
				}
				so.Stale++
				seats[owner] = so
			}
		}
	}

	for _, col := range m.Columns {
		for _, c := range col.Cards {
			inspectCard(c)
		}
	}
	for _, c := range m.Forge {
		inspectCard(c)
	}
	for _, c := range m.Historical {
		if c.current {
			inspectCard(c)
		}
		if comp, ack, ok := historicalReviewOutcome(c); ok {
			reviewCompletions = append(reviewCompletions, comp)
			if ack.ID != "" {
				acks = append(acks, ack)
			}
		}
	}

	// Attach per-seat quota pacing from raw 5h / 7d / cap account usage limits.
	for handle, q := range extractSeatQuotas(m, now) {
		so, ok := seats[handle]
		if !ok {
			continue
		}
		so.Quota = q
		seats[handle] = so
	}

	readyCount := 0
	for _, stage := range m.Flow {
		if stage.ID == StageReady {
			readyCount += len(stage.CardIDs) + stage.Omitted
		}
	}

	slices.Sort(boardTaskIDs)
	for name, so := range seats {
		slices.Sort(so.CountedTaskIDs)
		seats[name] = so
	}

	return wip.Observation{
		At:              now,
		Cadence:         time.Minute,
		Seats:           seats,
		BoardWaiting:    waitingCount,
		BoardTaskIDs:    boardTaskIDs,
		WaitCompletions: reviewCompletions,
		ActiveWaits:     reviewActiveWaits,
		Acks:            acks,
		Rework:          extractReworkEvents(snap),
		ExternalBoard:   ext,
		ReadyQueueKnown: true,
		ReadyQueueLen:   readyCount,
	}
}

// extractSeatQuotas converts fresh account-level 5h, 7d, cap, and reached
// limits from m.Usage into per-seat wip.QuotaObservation pacing inputs.
// Missing, unlimited, or stale limits are ignored (neutral).
func extractSeatQuotas(m Model, now time.Time) map[string]*wip.QuotaObservation {
	if m.Usage == nil || len(m.Usage.Accounts) == 0 || now.IsZero() {
		return nil
	}
	out := make(map[string]*wip.QuotaObservation)
	harnessAccounts := make(map[string][]*wip.QuotaObservation)

	merge := func(handle string, cand *wip.QuotaObservation) {
		if handle == "" || handle == boardcontract.HumanOwnerHandle || cand == nil {
			return
		}
		if cur, ok := out[handle]; !ok || quotaTighter(cand, cur) {
			cp := *cand
			out[handle] = &cp
		}
	}

	for _, a := range m.Usage.Accounts {
		active := activeAccount(a)
		legacy := a.Kind == "" && a.RemoteKey == "" && !a.Unattributed && !a.Unlisted
		if !active && !legacy {
			continue
		}
		q := tightestAccountQuota(a.Limits, now)
		if q == nil {
			continue
		}
		if h := strings.ToLower(strings.TrimSpace(a.Harness)); h != "" {
			harnessAccounts[h] = append(harnessAccounts[h], q)
		}
		for _, w := range a.Workers {
			merge(w.Handle, q)
		}
	}

	// If a seat has no explicit worker-usage row yet, fall back only when there
	// is a single unambiguous active account for its harness.
	for _, st := range m.Stations {
		if st.Handle == "" || st.Handle == boardcontract.HumanOwnerHandle {
			continue
		}
		if _, already := out[st.Handle]; already {
			continue
		}
		h := strings.ToLower(strings.TrimSpace(st.Harness))
		if qs := harnessAccounts[h]; len(qs) == 1 {
			merge(st.Handle, qs[0])
		}
	}
	return out
}

func tightestAccountQuota(ls []usage.Limit, now time.Time) *wip.QuotaObservation {
	if len(ls) == 0 {
		return nil
	}
	// Keep the freshest fresh fact for each (name, bucket) limit.
	freshest := make(map[string]*usage.Limit, len(ls))
	for i := range ls {
		l := &ls[i]
		if l.Unlimited || !capFresh(l, now) {
			continue
		}
		key := l.Name + "\x00" + l.Bucket
		if cur, ok := freshest[key]; !ok || l.AsOf.After(cur.AsOf) {
			freshest[key] = l
		}
	}

	var best *wip.QuotaObservation
	for i := range ls {
		l := &ls[i]
		if freshest[l.Name+"\x00"+l.Bucket] != l {
			continue
		}
		cand := quotaFromLimit(l, now)
		if cand == nil {
			continue
		}
		if best == nil || quotaTighter(cand, best) {
			best = cand
		}
	}
	return best
}

func quotaFromLimit(l *usage.Limit, now time.Time) *wip.QuotaObservation {
	label := quotaWindowLabel(l)
	switch l.Kind {
	case "reached":
		if l.Past {
			return nil
		}
		resetIn := time.Hour
		if l.ResetsAt != nil && l.ResetsAt.After(now) {
			resetIn = l.ResetsAt.Sub(now)
		}
		return &wip.QuotaObservation{
			Used:       100,
			Cap:        100,
			BurnPerSec: 1,
			ResetIn:    resetIn,
			WindowName: label,
		}
	case "window":
		if l.ResetsAt == nil || !l.ResetsAt.After(now) {
			return nil
		}
		usedPct, ok := nearCapUsedPercent(l)
		if !ok || math.IsNaN(usedPct) || math.IsInf(usedPct, 0) {
			return nil
		}
		resetsIn := l.ResetsAt.Sub(now)
		leftPct := nearCapLeftPercent(l, usedPct)
		if leftPct <= 0 {
			return &wip.QuotaObservation{
				Used:       100,
				Cap:        100,
				BurnPerSec: 1,
				ResetIn:    resetsIn,
				WindowName: label,
			}
		}
		var winDur time.Duration
		if l.WindowMinutes > 0 {
			winDur = time.Duration(l.WindowMinutes) * time.Minute
		} else if resetsIn <= 5*time.Hour {
			winDur = 5 * time.Hour
		} else {
			winDur = 7 * 24 * time.Hour
		}
		if winDur < resetsIn {
			winDur = resetsIn
		}
		minElapsed := max(5*time.Minute, winDur/20)
		elapsed := max(winDur-resetsIn, minElapsed)
		used := max(0.0, usedPct)
		return &wip.QuotaObservation{
			Used:       used,
			Cap:        100,
			BurnPerSec: used / elapsed.Seconds(),
			ResetIn:    resetsIn,
			WindowName: label,
		}
	case "cap":
		usedPct, ok := nearCapUsedPercent(l)
		if !ok || math.IsNaN(usedPct) || math.IsInf(usedPct, 0) {
			return nil
		}
		leftPct := nearCapLeftPercent(l, usedPct)
		if leftPct <= 0 {
			resetIn := time.Hour
			if l.ResetsAt != nil && l.ResetsAt.After(now) {
				resetIn = l.ResetsAt.Sub(now)
			}
			return &wip.QuotaObservation{
				Used:       100,
				Cap:        100,
				BurnPerSec: 1,
				ResetIn:    resetIn,
				WindowName: label,
			}
		}
		if l.ResetsAt == nil || !l.ResetsAt.After(now) {
			return nil
		}
		resetsIn := l.ResetsAt.Sub(now)
		winDur := 30 * 24 * time.Hour
		if l.WindowMinutes > 0 {
			winDur = time.Duration(l.WindowMinutes) * time.Minute
		}
		if winDur < resetsIn {
			winDur = resetsIn
		}
		minElapsed := max(5*time.Minute, winDur/20)
		elapsed := max(winDur-resetsIn, minElapsed)
		used := max(0.0, usedPct)
		return &wip.QuotaObservation{
			Used:       used,
			Cap:        100,
			BurnPerSec: used / elapsed.Seconds(),
			ResetIn:    resetsIn,
			WindowName: label,
		}
	default:
		return nil
	}
}

func quotaWindowLabel(l *usage.Limit) string {
	if l.WindowMinutes > 0 {
		switch {
		case l.WindowMinutes == 300:
			return "5h"
		case l.WindowMinutes == 7*24*60:
			return "7d"
		case l.WindowMinutes%(24*60) == 0:
			return fmt.Sprintf("%dd", l.WindowMinutes/(24*60))
		case l.WindowMinutes%60 == 0:
			return fmt.Sprintf("%dh", l.WindowMinutes/60)
		default:
			return fmt.Sprintf("%dm", l.WindowMinutes)
		}
	}
	if name := strings.TrimSpace(l.Name); name != "" {
		return name
	}
	if bucket := strings.TrimSpace(l.Bucket); bucket != "" {
		return bucket
	}
	return l.Kind
}

func quotaPaceRatio(q *wip.QuotaObservation) float64 {
	if q == nil || q.Cap <= 0 || q.ResetIn <= 0 {
		return -1
	}
	rem := q.Cap - q.Used
	if rem <= 0 {
		return math.Inf(1)
	}
	return max(0.0, q.BurnPerSec) * q.ResetIn.Seconds() / rem
}

func quotaTighter(a, b *wip.QuotaObservation) bool {
	pa, pb := quotaPaceRatio(a), quotaPaceRatio(b)
	if pa != pb {
		return pa > pb
	}
	return a.WindowName < b.WindowName
}

// extractReworkEvents reads closed agent obligations from snap and emits
// deterministic per-seat rework outcomes (bounced when requester sent >= 1
// non-follow-up round before settlement).
func extractReworkEvents(snap Snapshot) []wip.ReworkEvent {
	if len(snap.Messages) == 0 && len(snap.Input.Results) == 0 {
		return nil
	}
	view := snap.publicPictureView()
	var events []wip.ReworkEvent
	for _, ns := range view.requestNamespaces() {
		conversations := make(map[string][]*thread.Entry)
		for i := range ns.entries {
			msg := &ns.entries[i]
			for _, ref := range msg.Refs {
				messages := conversations[ref]
				if len(messages) == 0 || messages[len(messages)-1] != msg {
					conversations[ref] = append(messages, msg)
				}
			}
		}
		for _, ob := range ns.obligations(view, time.Time{}) {
			if !ob.Closed || ob.ClosedBy == nil {
				continue
			}
			if ob.Owner.Handle == "" || ob.Owner.Handle == thread.HumanHandle {
				continue
			}
			if slices.Contains(ob.Opener.Labels, RetroFixEvent) {
				continue
			}
			rounds := 0
			for _, m := range conversations[ob.Opener.ID] {
				if slices.Contains(m.Labels, "follow-up") {
					continue
				}
				if m.From == ob.Requester.Handle && m.ID != ob.ClosedBy.ID {
					rounds++
				}
			}
			events = append(events, wip.ReworkEvent{
				ID:      "ob:" + ob.Opener.ID,
				Seat:    ob.Owner.Handle,
				Bounced: rounds > 0,
				At:      ob.ClosedBy.RawTime,
			})
		}
	}
	slices.SortFunc(events, func(a, b wip.ReworkEvent) int {
		if c := a.At.Compare(b.At); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return events
}

// ReadExternalPressure reads and parses a producer-agnostic wip-pressure.json
// file at path. Missing, symlinked, unreadable, invalid, unsupported-version,
// or expired files return nil (strict fail-open).
func ReadExternalPressure(path string, now time.Time) *wip.ExternalPressure {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	ext, ok := wip.ParseExternalPressure(raw, now)
	if !ok {
		return nil
	}
	return ext
}

func reviewWaitStart(c Card) time.Time {
	if !c.StageSince.IsZero() {
		return c.StageSince
	}
	if !c.OpenedAt.IsZero() {
		return c.OpenedAt
	}
	return c.UpdatedAt
}

func historicalReviewOutcome(c Card) (wip.WaitCompletion, wip.AckEvent, bool) {
	if c.ID == "" {
		return wip.WaitCompletion{}, wip.AckEvent{}, false
	}
	var openedAt, mergedAt time.Time
	var owner string
	for _, it := range c.Items {
		if it.Ref.Kind == RefForge && ForgeType(it) == ForgePullRequest && it.State == StateDone {
			for _, ev := range it.Evidence {
				if ev.Field == "createdAt" && !ev.At.IsZero() && (openedAt.IsZero() || ev.At.Before(openedAt)) {
					openedAt = ev.At
				}
			}
			if !it.UpdatedAt.IsZero() && (mergedAt.IsZero() || it.UpdatedAt.After(mergedAt)) {
				mergedAt = it.UpdatedAt
			}
			if !it.Reason.Since.IsZero() && (mergedAt.IsZero() || it.Reason.Since.After(mergedAt)) {
				mergedAt = it.Reason.Since
			}
		}
	}
	if openedAt.IsZero() && !c.OpenedAt.IsZero() {
		openedAt = c.OpenedAt
	}
	if mergedAt.IsZero() {
		mergedAt = c.UpdatedAt
	}
	if openedAt.IsZero() || mergedAt.IsZero() || !mergedAt.After(openedAt) {
		return wip.WaitCompletion{}, wip.AckEvent{}, false
	}
	for _, o := range cardOwners(c) {
		if o.Kind == OwnerAgent && o.Handle != "" {
			owner = o.Handle
			break
		}
	}
	waitDur := mergedAt.Sub(openedAt)
	comp := wip.WaitCompletion{
		ID:   "review:" + c.ID,
		Kind: wip.WaitReview,
		Wait: waitDur,
		At:   mergedAt,
	}
	ack := wip.AckEvent{
		ID:         "done:" + c.ID,
		TaskID:     c.ID,
		Seat:       owner,
		Board:      true,
		Kind:       wip.AckCompletion,
		ActiveTime: waitDur,
		At:         mergedAt,
	}
	return comp, ack, true
}

// attachUncountedSummary mirrors PR 1's shared ActiveWork uncounted breakdown
// onto dec.Uncounted so Floor/status lines and ActiveWork agree exactly.
func attachUncountedSummary(dec *wip.Decision, summary boardcontract.ActiveWorkSummary) {
	if summary.NotCountedTotal == 0 {
		dec.Uncounted = nil
		return
	}
	out := make(map[string]int, len(summary.NotCounted))
	for _, g := range summary.NotCounted {
		if g.Count > 0 {
			out[string(g.Reason)] = g.Count
		}
	}
	dec.Uncounted = out
}

// StepAndSaveWIP advances the dynamic WIP controller from snap, persists
// wip-state.json atomically under s.Dir, and returns the updated Decision.
// Missing or corrupt prior state starts cleanly from wip.NewState().
func (s Store) StepAndSaveWIP(snap Snapshot, cfg Config, profile wip.Profile, now time.Time) (wip.Decision, error) {
	return s.StepAndSaveWIPWithOptions(snap, cfg, WIPStepOptions{Profile: profile}, now)
}

// StepAndSaveWIPWithOptions advances the dynamic WIP controller from snap with
// explicit profile and optional external pressure file path, persists
// wip-state.json atomically under s.Dir, and returns the updated Decision.
func (s Store) StepAndSaveWIPWithOptions(snap Snapshot, cfg Config, opt WIPStepOptions, now time.Time) (wip.Decision, error) {
	if strings.TrimSpace(s.Dir) == "" {
		return wip.Decision{}, nil
	}
	prev := wip.NewState()
	if cp, ok := s.readWIPCheckpoint(); ok {
		prev = cp.State
	}
	pressurePath := strings.TrimSpace(opt.PressureFile)
	if pressurePath == "" {
		pressurePath = filepath.Join(s.Dir, wipPressureFile)
	}
	ext := ReadExternalPressure(pressurePath, now)
	model := snap.ProjectCheck(cfg, now, s.Freshness())
	obs := ObserveWIPWithSnapshot(model, snap, cfg, ext, now)
	nextState, dec := wip.Step(prev, obs, opt.Profile)
	attachUncountedSummary(&dec, model.ActiveWork)

	data, err := wip.MarshalCheckpoint(wip.Checkpoint{
		Version:  wip.StateVersion,
		State:    nextState,
		Decision: dec,
	})
	if err != nil {
		return dec, err
	}
	if _, err := fsq.WriteFileAtomicFollowLinks(s.Dir, wipStateFile, data, 0o600); err != nil {
		return dec, err
	}
	return dec, nil
}

// ReadWIPDecision reads the latest persisted WIP Decision from s.Dir/wip-state.json.
// Returns (nil, false) when the file is absent or unreadable (cold-start safe).
func (s Store) ReadWIPDecision() (*wip.Decision, bool) {
	cp, ok := s.readWIPCheckpoint()
	if !ok || cp.Decision.At.IsZero() {
		return nil, false
	}
	dec := cp.Decision
	return &dec, true
}

func (s Store) readWIPCheckpoint() (wip.Checkpoint, bool) {
	if strings.TrimSpace(s.Dir) == "" {
		return wip.Checkpoint{}, false
	}
	path := filepath.Join(s.Dir, wipStateFile)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return wip.Checkpoint{}, false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return wip.Checkpoint{}, false
		}
		return wip.Checkpoint{}, false
	}
	cp, err := wip.UnmarshalCheckpoint(raw)
	if err != nil {
		return wip.Checkpoint{}, false
	}
	return cp, true
}

func (s Store) attachWIPDecision(snap *Snapshot) {
	if snap == nil {
		return
	}
	if dec, ok := s.ReadWIPDecision(); ok {
		snap.WIP = dec
	}
}
