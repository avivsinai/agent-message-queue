package boardcontract

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// WIPFactsPath is the board's published dispatch facts, relative to the base root.
const WIPFactsPath = "extensions/board/wip.json"

// WIPFactsSchema names the only facts format that dispatch reads.
const WIPFactsSchema = "amq/board-wip/v1"

// WIPMergeWindow is the period whose merged pull requests set the review limit.
const WIPMergeWindow = 7 * 24 * time.Hour

// wipSeatWorkers is the worker count of one seat. AMQ has no evidence that a
// seat runs more than one worker, so no seat gets a higher count.
const wipSeatWorkers = 1

// WIPProfile is one opt-in setting of dispatch.wip_profile.
type WIPProfile struct {
	Name           string
	tasksPerWorker int
	reviewHalfDays int
}

var wipProfiles = []WIPProfile{
	{Name: "steady", tasksPerWorker: 1, reviewHalfDays: 1},
	{Name: "aggressive", tasksPerWorker: 2, reviewHalfDays: 2},
	{Name: "max", tasksPerWorker: 3, reviewHalfDays: 4},
}

// ParseWIPProfile reads the raw dispatch.wip_profile value. An omitted or
// empty value selects no profile.
func ParseWIPProfile(raw json.RawMessage) (*WIPProfile, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var name string
	err := json.Unmarshal(raw, &name)
	if err == nil && name == "" {
		return nil, nil
	}
	for _, p := range wipProfiles {
		if err == nil && p.Name == name {
			return &p, nil
		}
	}
	return nil, fmt.Errorf("dispatch.wip_profile is %s; use \"steady\", \"aggressive\" or \"max\"", raw)
}

// WIPFacts is what the board observed for the dispatch limits. It holds facts
// only; dispatch computes both limits from it on each command.
type WIPFacts struct {
	Schema string `json:"schema"`
	// ObservedAt is the oldest read among the sources of these facts.
	ObservedAt   time.Time `json:"observed_at"`
	Seats        []WIPSeat `json:"seats"`
	LiveBuilders int       `json:"live_builders"`
	// Merged counts distinct pull requests merged in WIPMergeWindow. It is nil
	// when the board did not observe the complete window.
	Merged  *int        `json:"merged_7d"`
	Reviews []WIPReview `json:"reviews"`
	// Stale names tasks in progress without recent evidence. They count.
	Stale []string `json:"stale"`
}

// WIPSeat is one mailbox. The same handle in two sessions is two seats.
type WIPSeat struct {
	Session string `json:"session"`
	Handle  string `json:"handle"`
}

// WIPReview is one open pull request that is not a draft. Task is empty when
// no open tracker task is linked to it.
type WIPReview struct {
	PR   string `json:"pr"`
	Task string `json:"task,omitempty"`
}

// CheckFresh refuses facts that cannot describe the present: another format,
// a time in the future, or a read older than the board's liveness window.
func (f WIPFacts) CheckFresh(now time.Time) error {
	switch age := now.Sub(f.ObservedAt); {
	case f.Schema != WIPFactsSchema:
		return fmt.Errorf("the board facts have schema %q, not %q", f.Schema, WIPFactsSchema)
	case age < 0:
		return fmt.Errorf("the board facts are from the future (%s)", f.ObservedAt.UTC().Format(time.RFC3339))
	case age > DefaultLivenessWindow:
		return fmt.Errorf("the board facts are older than %s (%s)", DefaultLivenessWindow, f.ObservedAt.UTC().Format(time.RFC3339))
	}
	return nil
}

// InReview reports whether a pull request for task waits in review.
func (f WIPFacts) InReview(task string) bool {
	return slices.ContainsFunc(f.Reviews, func(r WIPReview) bool { return r.Task == task })
}

// SeatHold explains why a seat that holds tasks cannot start another one. It
// is empty when the seat has a free slot. Tasks in review are not in tasks.
func (p WIPProfile) SeatHold(seat string, tasks, stale []string) string {
	limit := p.tasksPerWorker * wipSeatWorkers
	if len(tasks) < limit {
		return ""
	}
	ids := slices.Clone(tasks)
	slices.Sort(ids)
	for i, id := range ids {
		if slices.Contains(stale, id) {
			ids[i] += " (stale)"
		}
	}
	return fmt.Sprintf("HOLD %s %d >= %d per worker * %d worker = %d [%s]",
		seat, len(ids), p.tasksPerWorker, wipSeatWorkers, limit, strings.Join(ids, ", "))
}

// ReviewHold explains why the review queue cannot take more work. It is empty
// when the queue has room. One pull request alone never holds the board, and
// without a complete merge window there is no limit to compare with.
func (p WIPProfile) ReviewHold(liveBuilders int, merged *int, reviews []WIPReview) string {
	if merged == nil || len(reviews) <= 1 {
		return ""
	}
	// ceil(days * merged / 7), with days counted in halves.
	limit := max(liveBuilders, (p.reviewHalfDays**merged+13)/14)
	if len(reviews) < limit {
		return ""
	}
	ids := make([]string, len(reviews))
	for i, r := range reviews {
		ids[i] = r.PR
		if r.Task != "" {
			ids[i] = r.Task + " (" + r.PR + ")"
		}
	}
	slices.Sort(ids)
	return fmt.Sprintf("HOLD review %d >= max(%d live, ceil(%d merged * %g / 7)) = %d [%s]",
		len(ids), liveBuilders, *merged, float64(p.reviewHalfDays)/2, limit, strings.Join(ids, ", "))
}
