// Package taskcost derives bounded usage facts for one seat's tasks. It has
// no clock, file, process, or pricing side effects. Callers supply normalized
// history lines and task spans explicitly.
package taskcost

import (
	"time"

	"github.com/avivsinai/agent-message-queue/usage/edge"
)

const (
	// StatusOK means every accepted history row has a price.
	StatusOK = "ok"
	// StatusPartial means some accepted rows are unpriced. USD is a lower
	// bound from rows with a recorded price, and never an invented value.
	StatusPartial = "partial"
	// StatusUnavailable means the seat conversation has no accepted rows.
	StatusUnavailable = "unavailable"

	ReasonNoRows       = "no_rows"
	ReasonUnpricedRows = "unpriced_rows"
	ReasonWorkerOnly   = "worker_only"
)

// TaskCostResult reports usage rows accepted for one task interval.
// AcceptedRows is the denominator for coverage; PricedRows is its priced numerator. USD is
// nil when there are accepted rows but none of them has a recorded price.
type TaskCostResult struct {
	Status       string   `json:"status"`
	USD          *float64 `json:"usd"`
	Reason       string   `json:"reason,omitempty"`
	PricedRows   int      `json:"priced_rows"`
	AcceptedRows int      `json:"accepted_rows"`
}

// TaskCost sums the recorded prices of rows for conversationID in [start,
// end). It reads rows in any order and does not mutate or retain them. A nil
// row price means unknown, not zero. Callers also must establish seat
// exclusivity before treating this cost as attributable to one task.
func TaskCost(rows []edge.HistoryLine, conversationID string, start, end time.Time) TaskCostResult {
	result := TaskCostResult{Status: StatusUnavailable, Reason: ReasonNoRows}
	if conversationID == "" {
		return result
	}
	var total float64
	for _, row := range rows {
		if row.Session != conversationID || row.At.Before(start) || !row.At.Before(end) {
			continue
		}
		result.AcceptedRows++
		result.Status = StatusPartial
		result.Reason = ReasonUnpricedRows
		if row.Counts.Cost == nil {
			continue
		}
		result.PricedRows++
		total += *row.Counts.Cost
	}
	if result.AcceptedRows == 0 {
		return result
	}
	if result.PricedRows > 0 {
		result.USD = &total
	}
	if result.PricedRows == result.AcceptedRows {
		result.Status = StatusOK
		result.Reason = ""
	}
	return result
}
