package boardcontract

import (
	"slices"
	"strings"
)

// HumanOwnerHandle is the reserved handle for the human owner.
const HumanOwnerHandle = "user"

// ActiveWorkClass is how one work item enters active-work counting.
type ActiveWorkClass string

const (
	// ActiveWorkNone means the item is outside active work (for example,
	// open/queued backlog, closed/shipped work, or deferred items).
	ActiveWorkNone ActiveWorkClass = ""
	// ActiveWorkActive is live in-progress execution work held by an agent seat.
	ActiveWorkActive ActiveWorkClass = "active"
	// ActiveWorkWaiting is open work waiting downstream (for example, an open
	// non-draft pull request in review). It counts toward board delivery
	// inventory without occupying a builder execution slot.
	ActiveWorkWaiting ActiveWorkClass = "waiting"
	// ActiveWorkUncounted is in-progress or blocked work explicitly excluded
	// from active-work counts for a named ActiveWorkReason.
	ActiveWorkUncounted ActiveWorkClass = "uncounted"
)

// ActiveWorkReason names why an in-progress item is excluded from active-work
// counts. Every value is a stable machine key suitable for JSON and Prometheus
// labels.
type ActiveWorkReason string

const (
	ReasonEpic       ActiveWorkReason = "epic"
	ReasonBlocked    ActiveWorkReason = "blocked"
	ReasonOwner      ActiveWorkReason = "owner"
	ReasonMergedOpen ActiveWorkReason = "merged_open"
	ReasonPaused     ActiveWorkReason = "paused"
	ReasonStale      ActiveWorkReason = "stale"
)

// ActiveWorkReasons is the canonical display and export order of uncounted
// reasons.
var ActiveWorkReasons = []ActiveWorkReason{
	ReasonEpic,
	ReasonBlocked,
	ReasonOwner,
	ReasonMergedOpen,
	ReasonPaused,
	ReasonStale,
}

// ActiveWorkItem carries the structured fields that determine whether one work
// item counts as active execution, waiting delivery inventory, uncounted for an
// explicit reason, or outside active work altogether.
//
// Callers supply only the facts they hold locally:
//   - amq dispatch supplies local tracker fields from Beads JSON (zero network
//     or forge calls).
//   - amq-board supplies the same tracker and stage fields plus published forge
//     merge state, station state, and staleness evidence.
type ActiveWorkItem struct {
	ID             string
	Status         string   // Tracker status: "in_progress", "blocked", "open", "closed", etc.
	Stage          string   // Optional board Flow stage: "in_progress", "in_review", "blocked", "ready", "backlog", "shipped".
	IssueType      string   // Tracker issue type: "epic", "task", "bug", "decision", etc.
	Assignee       string   // Assigned handle, or "user" for the human owner.
	HumanOwner     bool     // True when owned by a human (OwnerHuman, OwnerContributor, or native "human" label).
	Labels         []string // Optional tracker labels (for example "human").
	Blocked        bool     // True when blocked by an open dependency or blocker state.
	HasOpenPR      bool     // True when an open non-draft pull request holds the work in review.
	MergedOpenBead bool     // True when a default-branch PR merged while the tracker bead stays in_progress.
	SeatPaused     bool     // True when the owning agent seat is paused, off, dark, or dormant.
	Stale          bool     // True when the card is stale or its tracker lease expired.
}

// ActiveWorkResult is the single classification of one ActiveWorkItem.
type ActiveWorkResult struct {
	ID     string           `json:"id"`
	Class  ActiveWorkClass  `json:"class"`
	Reason ActiveWorkReason `json:"reason,omitempty"`
}

// Counted reports whether the item counts toward active or waiting work.
func (r ActiveWorkResult) Counted() bool {
	return r.Class == ActiveWorkActive || r.Class == ActiveWorkWaiting
}

// ActiveWorkGroup is one uncounted-reason bucket with its stable reason key,
// count, and sorted item IDs.
type ActiveWorkGroup struct {
	Reason ActiveWorkReason `json:"reason"`
	Count  int              `json:"count"`
	IDs    []string         `json:"ids,omitempty"`
}

// ActiveWorkSummary is the shared active-work tally produced by
// CountActiveWork. Counted work splits into Active (execution) and Waiting
// (in review). Excluded in-progress work stays visible in NotCounted under its
// exact reason.
type ActiveWorkSummary struct {
	Active          int               `json:"active"`
	Waiting         int               `json:"waiting"`
	TotalCounted    int               `json:"total_counted"`
	ActiveIDs       []string          `json:"active_ids,omitempty"`
	WaitingIDs      []string          `json:"waiting_ids,omitempty"`
	NotCounted      []ActiveWorkGroup `json:"not_counted,omitempty"`
	NotCountedTotal int               `json:"not_counted_total"`
}

// UncountedCount returns the number of uncounted items for reason.
func (s ActiveWorkSummary) UncountedCount(reason ActiveWorkReason) int {
	for _, g := range s.NotCounted {
		if g.Reason == reason {
			return g.Count
		}
	}
	return 0
}

// ClassifyActiveWork classifies one work item under the shared active-work
// rule. Items outside active/in-review/blocked work return ActiveWorkNone.
//
// Precedence for uncounted reasons is structural-first:
//  1. epic (container, never a unit of work)
//  2. merged_open (work already merged to default branch with no open PR left)
//  3. owner (human-owned or "user" work is never agent WIP)
//  4. blocked (cannot progress while blocked)
//  5. paused (dark/off/paused seat on execution work; never misclassified as stale)
//  6. stale (live seat's card past stale threshold or with expired lease)
func ClassifyActiveWork(item ActiveWorkItem) ActiveWorkResult {
	status := strings.ToLower(strings.TrimSpace(item.Status))
	stage := strings.ToLower(strings.TrimSpace(item.Stage))

	inProgress := status == "in_progress" || stage == "in_progress"
	inReview := item.HasOpenPR || stage == "in_review"
	isBlockedStatus := status == "blocked" || (stage == "blocked" && status != "open" && status != "closed" && status != "deferred")
	if !inProgress && !inReview && !isBlockedStatus {
		return ActiveWorkResult{ID: item.ID, Class: ActiveWorkNone}
	}

	switch {
	case strings.EqualFold(strings.TrimSpace(item.IssueType), "epic"):
		return ActiveWorkResult{ID: item.ID, Class: ActiveWorkUncounted, Reason: ReasonEpic}
	case item.MergedOpenBead && !inReview:
		return ActiveWorkResult{ID: item.ID, Class: ActiveWorkUncounted, Reason: ReasonMergedOpen}
	case isHumanOwned(item):
		return ActiveWorkResult{ID: item.ID, Class: ActiveWorkUncounted, Reason: ReasonOwner}
	case item.Blocked || isBlockedStatus:
		return ActiveWorkResult{ID: item.ID, Class: ActiveWorkUncounted, Reason: ReasonBlocked}
	case item.SeatPaused && !inReview:
		return ActiveWorkResult{ID: item.ID, Class: ActiveWorkUncounted, Reason: ReasonPaused}
	case item.Stale:
		return ActiveWorkResult{ID: item.ID, Class: ActiveWorkUncounted, Reason: ReasonStale}
	case inReview:
		return ActiveWorkResult{ID: item.ID, Class: ActiveWorkWaiting}
	default:
		return ActiveWorkResult{ID: item.ID, Class: ActiveWorkActive}
	}
}

// CountActiveWork classifies items with ClassifyActiveWork, deduplicates by
// non-empty ID, and returns a deterministic summary with sorted IDs and
// canonical reason ordering.
func CountActiveWork(items []ActiveWorkItem) ActiveWorkSummary {
	var summary ActiveWorkSummary
	seen := make(map[string]bool, len(items))
	byReasonCount := make(map[ActiveWorkReason]int, len(ActiveWorkReasons))
	byReasonIDs := make(map[ActiveWorkReason][]string, len(ActiveWorkReasons))

	for _, item := range items {
		if item.ID != "" {
			if seen[item.ID] {
				continue
			}
			seen[item.ID] = true
		}
		res := ClassifyActiveWork(item)
		switch res.Class {
		case ActiveWorkActive:
			summary.Active++
			if item.ID != "" {
				summary.ActiveIDs = append(summary.ActiveIDs, item.ID)
			}
		case ActiveWorkWaiting:
			summary.Waiting++
			if item.ID != "" {
				summary.WaitingIDs = append(summary.WaitingIDs, item.ID)
			}
		case ActiveWorkUncounted:
			summary.NotCountedTotal++
			byReasonCount[res.Reason]++
			if item.ID != "" {
				byReasonIDs[res.Reason] = append(byReasonIDs[res.Reason], item.ID)
			}
		}
	}

	summary.TotalCounted = summary.Active + summary.Waiting
	slices.Sort(summary.ActiveIDs)
	slices.Sort(summary.WaitingIDs)
	for _, reason := range ActiveWorkReasons {
		n := byReasonCount[reason]
		if n == 0 {
			continue
		}
		ids := byReasonIDs[reason]
		slices.Sort(ids)
		summary.NotCounted = append(summary.NotCounted, ActiveWorkGroup{
			Reason: reason,
			Count:  n,
			IDs:    ids,
		})
	}
	return summary
}

func isHumanOwned(item ActiveWorkItem) bool {
	if item.HumanOwner {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(item.Assignee), HumanOwnerHandle) {
		return true
	}
	for _, label := range item.Labels {
		if strings.EqualFold(strings.TrimSpace(label), "human") {
			return true
		}
	}
	return false
}
