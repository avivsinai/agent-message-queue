// Package taskcost derives bounded usage facts for one seat's tasks. It has
// no clock, file, process, or pricing side effects. Callers supply normalized
// history lines and task spans explicitly.
package taskcost

import (
	"sort"
	"time"

	"github.com/avivsinai/agent-message-queue/usage/edge"
)

const (
	// StatusOK means every accepted history row has a price.
	StatusOK = "ok"
	// StatusPartial marks a lower bound from unpriced rows or excluded lead
	// work. USD never contains an invented value.
	StatusPartial = "partial"
	// StatusUnavailable means no cost can be attributed to the task.
	StatusUnavailable = "unavailable"

	ReasonNoRows       = "no_rows"
	ReasonUnpricedRows = "unpriced_rows"
	ReasonWorkerOnly   = "worker_only"
	ReasonNotExclusive = "not_exclusive"

	CostKindMixed = "mixed estimates and billed"
)

// TaskCostResult reports coverage and money for one task interval.
// AcceptedRows is the denominator for coverage; PricedRows is its numerator.
// USD is nil unless at least one contributing row has a recorded price.
type TaskCostResult struct {
	Status       string   `json:"status"`
	USD          *float64 `json:"usd"`
	Reason       string   `json:"reason,omitempty"`
	CostKind     string   `json:"cost_kind,omitempty"`
	PricedRows   int      `json:"priced_rows"`
	AcceptedRows int      `json:"accepted_rows"`
}

// TaskCost sums the recorded prices of rows for conversationID in [start,
// end). It reads rows in any order and does not mutate or retain them. A nil
// row price means unknown, not zero. If no accepted row has a price, or the
// interval is invalid, the cost is unavailable. Callers must establish seat
// exclusivity before treating this cost as attributable to one task.
func TaskCost(rows []edge.HistoryLine, conversationID string, start, end time.Time) TaskCostResult {
	return taskCostRows(rows, conversationID, start, end, true)
}

// SortedTaskCost is TaskCost for rows already sorted by At. It selects the
// half-open time range with two binary searches instead of rescanning the
// conversation for every task.
func SortedTaskCost(rows []edge.HistoryLine, conversationID string, start, end time.Time) TaskCostResult {
	if conversationID == "" || start.IsZero() || !start.Before(end) {
		return TaskCostResult{Status: StatusUnavailable, Reason: ReasonNoRows}
	}
	first := sort.Search(len(rows), func(i int) bool { return !rows[i].At.Before(start) })
	last := sort.Search(len(rows), func(i int) bool { return !rows[i].At.Before(end) })
	return taskCostRows(rows[first:last], conversationID, start, end, false)
}

func taskCostRows(rows []edge.HistoryLine, conversationID string, start, end time.Time, checkBounds bool) TaskCostResult {
	result := TaskCostResult{Status: StatusUnavailable, Reason: ReasonNoRows}
	if conversationID == "" || start.IsZero() || !start.Before(end) {
		return result
	}
	var total float64
	for _, row := range rows {
		if row.Session != conversationID || checkBounds && (row.At.Before(start) || !row.At.Before(end)) {
			continue
		}
		result.AcceptedRows++
		result.Status = StatusPartial
		result.Reason = ReasonUnpricedRows
		if row.Counts.Cost == nil {
			continue
		}
		result.PricedRows++
		result.CostKind = mergeCostKind(result.CostKind, row.Counts.CostKind)
		total += *row.Counts.Cost
	}
	if result.AcceptedRows == 0 {
		return result
	}
	if result.PricedRows == 0 {
		result.Status = StatusUnavailable
		return result
	}
	result.USD = &total
	if result.PricedRows == result.AcceptedRows {
		result.Status = StatusOK
		result.Reason = ""
	}
	return result
}

func mergeCostKind(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" || a == b {
		return a
	}
	return CostKindMixed
}
