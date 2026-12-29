package board

import (
	"fmt"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
)

// ActiveWorkCount projects the model's current cards through the shared
// boardcontract active-work counting rule. It is pure and deterministic.
func ActiveWorkCount(m Model, cfg Config, now time.Time) boardcontract.ActiveWorkSummary {
	return buildActiveWork(m, cfg, now)
}

func buildActiveWork(m Model, cfg Config, now time.Time) boardcontract.ActiveWorkSummary {
	pausing := newSeatPauseIndex(m)
	var items []boardcontract.ActiveWorkItem
	appendCard := func(c Card) {
		items = append(items, cardToActiveWorkItem(c, pausing.cardPaused(c), cfg, now))
	}
	for _, col := range m.Columns {
		for _, c := range col.Cards {
			appendCard(c)
		}
	}
	for _, c := range m.Forge {
		appendCard(c)
	}
	for _, c := range m.Historical {
		if c.current {
			appendCard(c)
		}
	}
	return boardcontract.CountActiveWork(items)
}

type seatPauseIndex struct {
	hasFloor       bool
	bySeat         map[[2]string]StationState
	byHandle       map[string][]StationState
	rosterBySeat   map[[2]string]bool
	rosterByHandle map[string]bool
}

func newSeatPauseIndex(m Model) seatPauseIndex {
	idx := seatPauseIndex{
		hasFloor:       m.Stations != nil,
		bySeat:         make(map[[2]string]StationState, len(m.Stations)),
		byHandle:       make(map[string][]StationState, len(m.Stations)),
		rosterBySeat:   map[[2]string]bool{},
		rosterByHandle: map[string]bool{},
	}
	if !idx.hasFloor {
		return idx
	}
	for _, st := range m.Stations {
		idx.bySeat[[2]string{st.Session, st.Handle}] = st.State
		idx.byHandle[st.Handle] = append(idx.byHandle[st.Handle], st.State)
	}
	for _, rs := range m.Roster {
		for _, group := range [][]RosterAgent{rs.Agents, rs.Quiet} {
			for _, a := range group {
				if a.Human || a.Handle == "" {
					continue
				}
				idx.rosterBySeat[[2]string{a.Session, a.Handle}] = true
				idx.rosterByHandle[a.Handle] = true
			}
		}
	}
	return idx
}

func isStationPaused(state StationState) bool {
	switch state {
	case StationOff, StationLimit, StationModelError:
		return true
	default:
		return false
	}
}

func (idx seatPauseIndex) cardPaused(c Card) bool {
	if !idx.hasFloor {
		return false
	}
	owners := cardOwners(c)
	agentOwners := 0
	for _, o := range owners {
		if o.Kind != OwnerAgent || o.Handle == "" {
			continue
		}
		agentOwners++
		if !idx.ownerPaused(o) {
			return false
		}
	}
	return agentOwners > 0
}

func (idx seatPauseIndex) ownerPaused(o Owner) bool {
	if o.Session != "" {
		key := [2]string{o.Session, o.Handle}
		if state, ok := idx.bySeat[key]; ok {
			return isStationPaused(state)
		}
		return idx.rosterBySeat[key]
	}
	if states := idx.byHandle[o.Handle]; len(states) > 0 {
		for _, state := range states {
			if !isStationPaused(state) {
				return false
			}
		}
		return true
	}
	return idx.rosterByHandle[o.Handle]
}

func cardOwners(c Card) []Owner {
	if len(c.Owners) > 0 {
		return c.Owners
	}
	if len(c.Items) > 0 && c.Items[0].Owner.Kind != OwnerNone && c.Items[0].Owner.Kind != "" {
		return []Owner{c.Items[0].Owner}
	}
	return nil
}

func cardToActiveWorkItem(c Card, seatPaused bool, cfg Config, now time.Time) boardcontract.ActiveWorkItem {
	var (
		hasBead         bool
		status          string
		issueType       string
		assignee        string
		humanOwner      bool
		labels          []string
		blocked         = c.Stage == StageBlocked || c.Column == ColumnBlocked
		hasOpenPR       bool
		anyOpenPR       bool
		hasDefaultMerge bool
		expiredLease    bool
	)

	for _, it := range c.Items {
		switch {
		case it.Ref.Kind == RefBead:
			if !hasBead {
				hasBead = true
				status = evidenceValue(it, "status")
				if status == "" {
					switch it.State {
					case StateActive:
						status = "in_progress"
					case StateBlocked:
						status = "blocked"
					case StateDone:
						status = "closed"
					case StateQueued, StateOpenUnowned:
						status = "open"
					}
				}
				issueType = evidenceValue(it, "issue_type")
			}
			if it.State == StateBlocked {
				blocked = true
			}
			if !now.IsZero() {
				for _, ev := range it.Evidence {
					if ev.Field == FieldLeaseExpiresAt && !ev.At.IsZero() && ev.At.Before(now) {
						expiredLease = true
					}
				}
			}
		case it.Ref.Kind == RefForge && ForgeType(it) == ForgePullRequest:
			if it.State != StateDone {
				anyOpenPR = true
				if !isDraft(it) {
					hasOpenPR = true
				}
			} else if evidenceValue(it, "default_base_merge") == "true" {
				hasDefaultMerge = true
			}
		}
	}
	if isEpic(c) {
		issueType = "epic"
	}
	for _, o := range cardOwners(c) {
		switch o.Kind {
		case OwnerHuman, OwnerContributor:
			humanOwner = true
		case OwnerAgent:
			if assignee == "" {
				assignee = o.Handle
			}
		}
	}
	if bc := cardBeadConvention(c); bc != nil && bc.Human {
		humanOwner = true
		labels = []string{LabelHuman}
	}
	mergedOpenBead := hasBead && status == "in_progress" && hasDefaultMerge && !anyOpenPR
	stale := c.stale || expiredLease || (!c.UpdatedAt.IsZero() && !now.IsZero() && cfg.StaleAfter > 0 && now.Sub(c.UpdatedAt) > cfg.StaleAfter)

	return boardcontract.ActiveWorkItem{
		ID:             c.ID,
		Status:         status,
		Stage:          string(c.Stage),
		IssueType:      issueType,
		Assignee:       assignee,
		HumanOwner:     humanOwner,
		Labels:         labels,
		Blocked:        blocked,
		HasOpenPR:      hasOpenPR,
		MergedOpenBead: mergedOpenBead,
		SeatPaused:     seatPaused,
		Stale:          stale,
	}
}

func activeWorkReasonLabel(reason boardcontract.ActiveWorkReason) string {
	switch reason {
	case boardcontract.ReasonEpic:
		return "epic"
	case boardcontract.ReasonBlocked:
		return "blocked"
	case boardcontract.ReasonOwner:
		return "owner"
	case boardcontract.ReasonMergedOpen:
		return "merged PR, open bead"
	case boardcontract.ReasonPaused:
		return "paused/dark seat"
	case boardcontract.ReasonStale:
		return "stale"
	default:
		return string(reason)
	}
}

func activeWorkNotCountedLine(summary boardcontract.ActiveWorkSummary) string {
	if summary.NotCountedTotal == 0 || len(summary.NotCounted) == 0 {
		return ""
	}
	parts := make([]string, 0, len(summary.NotCounted))
	for _, group := range summary.NotCounted {
		parts = append(parts, fmt.Sprintf("%d %s", group.Count, activeWorkReasonLabel(group.Reason)))
	}
	return fmt.Sprintf("not counted (%d): %s", summary.NotCountedTotal, strings.Join(parts, " · "))
}

func activeWorkSummaryLine(summary boardcontract.ActiveWorkSummary) string {
	if summary.TotalCounted == 0 && summary.NotCountedTotal == 0 {
		return ""
	}
	line := fmt.Sprintf("counted: %d active · %d waiting", summary.Active, summary.Waiting)
	if notCounted := activeWorkNotCountedLine(summary); notCounted != "" {
		line += " · " + notCounted
	}
	return line
}
