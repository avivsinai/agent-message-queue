package taskcost

import (
	"reflect"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/usage/edge"
)

func TestTaskCostRequiresValidStart(t *testing.T) {
	var start time.Time
	amount := 99.0
	rows := []edge.HistoryLine{{Session: "worker", At: start.Add(1000 * time.Hour), Counts: edge.HistoryCounts{Cost: &amount}}}
	got := TaskCost(rows, "worker", start, time.Date(2026, time.January, 2, 12, 0, 0, 0, time.UTC))
	if got.Status != StatusUnavailable || got.USD != nil || got.AcceptedRows != 0 {
		t.Fatalf("TaskCost accepted a zero start: %+v", got)
	}
}

func TestSortedTaskCostMatchesLinearScan(t *testing.T) {
	start := time.Date(2026, time.January, 2, 12, 0, 0, 0, time.UTC)
	one := 1.0
	rows := []edge.HistoryLine{
		{Session: "worker", At: start.Add(-time.Minute), Counts: edge.HistoryCounts{Cost: &one}},
		{Session: "worker", At: start.Add(time.Minute), Counts: edge.HistoryCounts{Cost: &one}},
		{Session: "worker", At: start.Add(2 * time.Minute)},
		{Session: "worker", At: start.Add(time.Hour), Counts: edge.HistoryCounts{Cost: &one}},
	}
	end := start.Add(time.Hour)
	if got, want := SortedTaskCost(rows, "worker", start, end), TaskCost(rows, "worker", start, end); !reflect.DeepEqual(got, want) {
		t.Fatalf("SortedTaskCost = %+v, want %+v", got, want)
	}
}

func TestTaskCost(t *testing.T) {
	start := time.Date(2026, time.January, 2, 12, 0, 0, 0, time.UTC)
	end := start.Add(2 * time.Hour)
	price := func(value float64) *float64 { return &value }
	row := func(session string, at time.Time, cost *float64) edge.HistoryLine {
		return edge.HistoryLine{Session: session, At: at, Counts: edge.HistoryCounts{Cost: cost}}
	}
	tests := []struct {
		name       string
		rows       []edge.HistoryLine
		session    string
		wantStatus string
		wantUSD    *float64
		wantReason string
		wantPriced int
		wantTotal  int
	}{
		{
			name: "priced rows sum and explicit zero remains known",
			rows: []edge.HistoryLine{
				row("worker", start.Add(time.Minute), price(1.25)),
				row("worker", start.Add(time.Hour), price(0)),
				row("worker", end, price(9)),
				row("other", start.Add(time.Minute), price(50)),
			},
			session: "worker", wantStatus: StatusOK, wantUSD: price(1.25), wantPriced: 2, wantTotal: 2,
		},
		{
			name: "unpriced row returns lower bound and coverage",
			rows: []edge.HistoryLine{
				row("worker", start.Add(time.Minute), price(1.5)),
				row("worker", start.Add(2*time.Minute), nil),
			},
			session: "worker", wantStatus: StatusPartial, wantUSD: price(1.5), wantReason: ReasonUnpricedRows, wantPriced: 1, wantTotal: 2,
		},
		{
			name: "only unpriced rows is unavailable",
			rows: []edge.HistoryLine{
				row("worker", start.Add(time.Minute), nil),
				row("worker", start.Add(2*time.Minute), nil),
			},
			session: "worker", wantStatus: StatusUnavailable, wantReason: ReasonUnpricedRows, wantTotal: 2,
		},
		{
			name:    "no matching conversation is unavailable",
			rows:    []edge.HistoryLine{row("other", start, price(10))},
			session: "worker", wantStatus: StatusUnavailable, wantReason: ReasonNoRows,
		},
		{name: "no rows is unavailable", session: "worker", wantStatus: StatusUnavailable, wantReason: ReasonNoRows},
		{
			name:       "empty conversation cannot attribute anonymous rows",
			rows:       []edge.HistoryLine{row("", start, price(10))},
			wantStatus: StatusUnavailable, wantReason: ReasonNoRows,
		},
		{
			name: "late rework rows are included and end is excluded",
			rows: []edge.HistoryLine{
				row("worker", start, price(1)),
				row("worker", start.Add(90*time.Minute), price(2)),
				row("worker", end, price(4)),
			},
			session: "worker", wantStatus: StatusOK, wantUSD: price(3), wantPriced: 2, wantTotal: 2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := TaskCost(tt.rows, tt.session, start, end)
			if got.Status != tt.wantStatus || got.Reason != tt.wantReason || got.PricedRows != tt.wantPriced || got.AcceptedRows != tt.wantTotal {
				t.Fatalf("TaskCost = %+v, want status=%s reason=%s priced=%d accepted=%d", got, tt.wantStatus, tt.wantReason, tt.wantPriced, tt.wantTotal)
			}
			if tt.wantUSD == nil {
				if got.USD != nil {
					t.Fatalf("TaskCost USD = %v, want unknown", *got.USD)
				}
			} else if got.USD == nil || *got.USD != *tt.wantUSD {
				t.Fatalf("TaskCost USD = %#v, want %v", got.USD, *tt.wantUSD)
			}
		})
	}
}
