package board

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/wip"
)

const wipStateFile = "wip-state.json"

// ObserveWIP projects a board Model into a wip.Observation using only the
// PR 2 signal set (review_wait + stale_work) and the shared boardcontract
// active-work classifier so counted WIP stays identical across board and dispatch.
//
// Quota, rework, and external pressure remain intentionally unset (neutral)
// until their motivating cases are wired in a follow-up change.
func ObserveWIP(m Model, cfg Config, now time.Time) wip.Observation {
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
		ReadyQueueKnown: true,
		ReadyQueueLen:   readyCount,
	}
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

// StepAndSaveWIP advances the dynamic WIP controller from snap using the PR 2
// signals (review wait + stale work), persists wip-state.json atomically under
// s.Dir, and returns the updated Decision. Missing or corrupt prior state starts
// cleanly from wip.NewState().
func (s Store) StepAndSaveWIP(snap Snapshot, cfg Config, profile wip.Profile, now time.Time) (wip.Decision, error) {
	if strings.TrimSpace(s.Dir) == "" {
		return wip.Decision{}, nil
	}
	prev := wip.NewState()
	if cp, ok := s.readWIPCheckpoint(); ok {
		prev = cp.State
	}
	model := snap.ProjectCheck(cfg, now, s.Freshness())
	obs := ObserveWIP(model, cfg, now)
	nextState, dec := wip.Step(prev, obs, profile)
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
