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

// TaskCostResult reports coverage, tokens, duration, and money for one task
// interval. AcceptedRows is the denominator for coverage; PricedRows is the
// money numerator and TokenRows is the token numerator. USD is nil unless at
// least one contributing row has a recorded price. Tokens is nil unless at
// least one contributing row carried valid token counts; unpriced rows still
// yield exact token counts. InFlight marks an open [start, now) span whose
// counts and cost are lower bounds and must never enter settled aggregates.
type TaskCostResult struct {
	Status          string      `json:"status"`
	USD             *float64    `json:"usd"`
	Reason          string      `json:"reason,omitempty"`
	CostKind        string      `json:"cost_kind,omitempty"`
	PricedRows      int         `json:"priced_rows"`
	AcceptedRows    int         `json:"accepted_rows"`
	Tokens          *TokenUsage `json:"tokens,omitempty"`
	TokenStatus     string      `json:"token_status,omitempty"`
	TokenRows       int         `json:"token_rows,omitempty"`
	DurationSeconds float64     `json:"duration_seconds,omitempty"`
	InFlight        bool        `json:"in_flight,omitempty"`
}

// TaskCost sums recorded prices, token counts, and working duration of rows
// for conversationID in [start, end). It reads rows in any order and does not
// mutate or retain them. A nil row price means unknown, not zero. If no
// accepted row has a price, or the interval is invalid, USD cost is
// unavailable while token counts remain independently available when recorded.
// Callers must establish seat exclusivity before treating this result as
// attributable to one task.
func TaskCost(rows []edge.HistoryLine, conversationID string, start, end time.Time) TaskCostResult {
	return taskCostRows(rows, conversationID, start, end, true)
}

// SortedTaskCost is TaskCost for rows already sorted by At. It selects the
// half-open time range with two binary searches instead of rescanning the
// conversation for every task.
func SortedTaskCost(rows []edge.HistoryLine, conversationID string, start, end time.Time) TaskCostResult {
	if conversationID == "" || start.IsZero() || !start.Before(end) {
		return TaskCostResult{Status: StatusUnavailable, Reason: ReasonNoRows, TokenStatus: TokenStatusUnavailable}
	}
	first := sort.Search(len(rows), func(i int) bool { return !rows[i].At.Before(start) })
	last := sort.Search(len(rows), func(i int) bool { return !rows[i].At.Before(end) })
	return taskCostRows(rows[first:last], conversationID, start, end, false)
}

// OpenTaskCost attributes rows and elapsed duration in the open half-open span
// [start, now) for live in-flight work. The result is explicitly marked
// InFlight and capped at partial lower-bound status so it is never conflated
// with settled task totals.
func OpenTaskCost(rows []edge.HistoryLine, conversationID string, start, now time.Time) TaskCostResult {
	return MarkInFlight(TaskCost(rows, conversationID, start, now))
}

// SortedOpenTaskCost is OpenTaskCost for rows already sorted by At.
func SortedOpenTaskCost(rows []edge.HistoryLine, conversationID string, start, now time.Time) TaskCostResult {
	return MarkInFlight(SortedTaskCost(rows, conversationID, start, now))
}

// MarkInFlight caps a measured result of an open span at a lower bound.
func MarkInFlight(result TaskCostResult) TaskCostResult {
	result.InFlight = true
	if result.Status == StatusOK {
		result.Status = StatusPartial
		result.Reason = ReasonInFlight
	}
	if result.TokenStatus == TokenStatusOK {
		result.TokenStatus = TokenStatusPartial
	}
	return result
}

func taskCostRows(rows []edge.HistoryLine, conversationID string, start, end time.Time, checkBounds bool) TaskCostResult {
	result := TaskCostResult{Status: StatusUnavailable, Reason: ReasonNoRows, TokenStatus: TokenStatusUnavailable}
	if conversationID == "" || start.IsZero() || !start.Before(end) {
		return result
	}
	result.DurationSeconds = end.Sub(start).Seconds()
	var total float64
	var tokens TokenUsage
	for _, row := range rows {
		if row.Session != conversationID || checkBounds && (row.At.Before(start) || !row.At.Before(end)) {
			continue
		}
		result.AcceptedRows++
		result.Status = StatusPartial
		result.Reason = ReasonUnpricedRows
		if rowHasTokenCounts(row.Counts) {
			result.TokenRows++
			addRowTokenCounts(&tokens, row.Counts)
		}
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
	result.TokenStatus = TokenCoverageStatus(result.TokenRows, result.AcceptedRows)
	if result.TokenRows > 0 {
		t := tokens
		result.Tokens = &t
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
