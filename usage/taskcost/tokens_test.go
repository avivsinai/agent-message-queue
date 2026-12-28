package taskcost

import (
	"reflect"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/usage/edge"
)

func TestTaskCostTokensAndDuration(t *testing.T) {
	start := time.Date(2026, time.January, 2, 12, 0, 0, 0, time.UTC)
	end := start.Add(45 * time.Minute)
	p1, p2 := 0.12, 0.50
	rows := []edge.HistoryLine{
		{
			Session: "worker", At: start.Add(5 * time.Minute),
			Counts: edge.HistoryCounts{In: 5000, Out: 1000, CacheRead: 40000, CacheWrite: 2500, CacheWrite1h: 1000, Cost: &p1, CostKind: "list-price"},
		},
		{
			Session: "worker", At: start.Add(20 * time.Minute),
			Counts: edge.HistoryCounts{In: 10000, Out: 2000, CacheRead: 30000, CacheWrite: 4000, CacheWrite1h: 1500, Cost: &p2, CostKind: "list-price"},
		},
		{
			// At end: excluded by half-open [start, end).
			Session: "worker", At: end,
			Counts: edge.HistoryCounts{In: 9999, Out: 9999, Cost: &p2},
		},
	}

	got := TaskCost(rows, "worker", start, end)
	wantTokens := TokenUsage{
		Input:        15000,
		Output:       3000,
		CacheRead:    70000,
		CacheWrite:   6500,
		CacheWrite1h: 2500,
		Fresh:        24500, // 15000 + 3000 + 6500
		Total:        94500, // 24500 + 70000
	}
	if got.Status != StatusOK || got.TokenStatus != TokenStatusOK || got.TokenRows != 2 || got.AcceptedRows != 2 {
		t.Fatalf("TaskCost statuses = %+v", got)
	}
	if got.Tokens == nil || *got.Tokens != wantTokens {
		t.Fatalf("TaskCost tokens = %+v, want %+v", got.Tokens, wantTokens)
	}
	if got.DurationSeconds != 2700 {
		t.Fatalf("TaskCost duration = %v, want 2700", got.DurationSeconds)
	}
	if sorted := SortedTaskCost(rows, "worker", start, end); !reflect.DeepEqual(sorted, got) {
		t.Fatalf("SortedTaskCost = %+v, want %+v", sorted, got)
	}
}

func TestTaskCostUnpricedRowsKeepExactTokens(t *testing.T) {
	start := time.Date(2026, time.January, 2, 12, 0, 0, 0, time.UTC)
	end := start.Add(10 * time.Minute)
	rows := []edge.HistoryLine{
		{
			Session: "worker", At: start.Add(time.Minute),
			Counts: edge.HistoryCounts{In: 5000, Out: 200, CacheRead: 15000, CacheWrite: 600, CacheWrite1h: 100},
		},
	}
	got := TaskCost(rows, "worker", start, end)
	if got.Status != StatusUnavailable || got.Reason != ReasonUnpricedRows || got.USD != nil {
		t.Fatalf("unpriced row money = %+v, want unavailable/unpriced_rows/nil", got)
	}
	if got.TokenStatus != TokenStatusOK || got.TokenRows != 1 || got.Tokens == nil {
		t.Fatalf("unpriced row tokens = %+v, want ok with exact counts", got)
	}
	want := TokenUsage{Input: 5000, Output: 200, CacheRead: 15000, CacheWrite: 600, CacheWrite1h: 100, Fresh: 5800, Total: 20800}
	if *got.Tokens != want {
		t.Fatalf("tokens = %+v, want %+v", *got.Tokens, want)
	}
}

func TestTaskCostRejectsInvalidTokenCounts(t *testing.T) {
	start := time.Date(2026, time.January, 2, 12, 0, 0, 0, time.UTC)
	end := start.Add(10 * time.Minute)
	rows := []edge.HistoryLine{
		{Session: "worker", At: start.Add(time.Minute), Counts: edge.HistoryCounts{In: -5, Out: 10}},
		{Session: "worker", At: start.Add(2 * time.Minute), Counts: edge.HistoryCounts{CacheWrite: 10, CacheWrite1h: 20}},
	}
	got := TaskCost(rows, "worker", start, end)
	if got.TokenStatus != TokenStatusUnavailable || got.Tokens != nil || got.TokenRows != 0 {
		t.Fatalf("invalid token counts were accepted: %+v", got)
	}
}

func TestComposeTaskCostTokensAndExclusivity(t *testing.T) {
	wTok := &TokenUsage{Input: 100, Output: 50, CacheRead: 200, CacheWrite: 20, CacheWrite1h: 5, Fresh: 170, Total: 370}
	lTok := &TokenUsage{Input: 30, Output: 10, CacheRead: 40, Fresh: 40, Total: 80}

	t.Run("unpriced worker preserves composed tokens", func(t *testing.T) {
		worker := TaskCostResult{
			Status: StatusUnavailable, Reason: ReasonUnpricedRows,
			AcceptedRows: 2, Tokens: wTok, TokenStatus: TokenStatusOK, TokenRows: 2, DurationSeconds: 600,
		}
		lead := TaskCostResult{
			Status: StatusOK, USD: money(0.5), PricedRows: 1, AcceptedRows: 1,
			Tokens: lTok, TokenStatus: TokenStatusOK, TokenRows: 1, DurationSeconds: 600,
		}
		got := ComposeTaskCost(worker, lead, true, true)
		if got.Status != StatusUnavailable || got.Reason != ReasonUnpricedRows || got.USD != nil {
			t.Fatalf("USD = %+v, want unavailable/unpriced_rows", got)
		}
		if got.TokenStatus != TokenStatusOK || got.Tokens == nil || got.Tokens.Total != 450 || got.DurationSeconds != 600 {
			t.Fatalf("tokens/duration = %+v, want total=450 duration=600", got)
		}
	})

	t.Run("non-exclusive worker drops tokens and duration", func(t *testing.T) {
		worker := TaskCostResult{
			Status: StatusOK, USD: money(1.0), PricedRows: 1, AcceptedRows: 1,
			Tokens: wTok, TokenStatus: TokenStatusOK, TokenRows: 1, DurationSeconds: 600,
		}
		got := ComposeTaskCost(worker, unavailable(), false, true)
		if got.Status != StatusUnavailable || got.Reason != ReasonNotExclusive ||
			got.TokenStatus != TokenStatusUnavailable || got.Tokens != nil || got.USD != nil || got.DurationSeconds != 0 {
			t.Fatalf("non-exclusive worker leaked facts: %+v", got)
		}
	})

	t.Run("non-exclusive lead keeps worker-only lower bound tokens", func(t *testing.T) {
		worker := TaskCostResult{
			Status: StatusOK, USD: money(1.0), PricedRows: 1, AcceptedRows: 1,
			Tokens: wTok, TokenStatus: TokenStatusOK, TokenRows: 1, DurationSeconds: 300,
		}
		lead := TaskCostResult{
			Status: StatusOK, USD: money(2.0), PricedRows: 1, AcceptedRows: 1,
			Tokens: lTok, TokenStatus: TokenStatusOK, TokenRows: 1, DurationSeconds: 300,
		}
		got := ComposeTaskCost(worker, lead, true, false)
		if got.Status != StatusPartial || got.Reason != ReasonWorkerOnly || got.TokenStatus != TokenStatusPartial {
			t.Fatalf("shared lead status = %+v", got)
		}
		if got.Tokens == nil || *got.Tokens != *wTok || got.DurationSeconds != 300 {
			t.Fatalf("shared lead tokens/duration = %+v, want worker-only", got)
		}
	})
}

func TestOpenTaskCostMarksInFlightLowerBound(t *testing.T) {
	start := time.Date(2026, time.January, 2, 12, 0, 0, 0, time.UTC)
	now := start.Add(15 * time.Minute)
	p := 0.42
	rows := []edge.HistoryLine{
		{Session: "worker", At: start.Add(5 * time.Minute), Counts: edge.HistoryCounts{In: 1000, Out: 200, Cost: &p}},
		{Session: "worker", At: now, Counts: edge.HistoryCounts{In: 5000, Out: 500, Cost: &p}},
	}
	got := OpenTaskCost(rows, "worker", start, now)
	if !got.InFlight || got.Status != StatusPartial || got.Reason != ReasonInFlight || got.TokenStatus != TokenStatusPartial {
		t.Fatalf("OpenTaskCost = %+v, want in-flight partial lower bound", got)
	}
	if got.Tokens == nil || got.Tokens.Total != 1200 || got.USD == nil || *got.USD != 0.42 || got.DurationSeconds != 900 {
		t.Fatalf("OpenTaskCost values = %+v", got)
	}
	if sorted := SortedOpenTaskCost(rows, "worker", start, now); !reflect.DeepEqual(sorted, got) {
		t.Fatalf("SortedOpenTaskCost = %+v, want %+v", sorted, got)
	}
}

func TestOpenIntervalsByTask(t *testing.T) {
	base := time.Date(2026, time.January, 2, 12, 0, 0, 0, time.UTC)
	now := base.Add(time.Hour)

	t.Run("single open task after finished task is exclusive", func(t *testing.T) {
		events := []TaskEvent{
			{ID: "done", At: base},
			{ID: "done", At: base.Add(20 * time.Minute), Delivered: true},
			{ID: "live", At: base.Add(20 * time.Minute)},
		}
		got := OpenIntervalsByTask(events, now)
		iv, ok := got["live"]
		if !ok || !iv.Valid || !iv.Exclusive || !iv.Span.Start.Equal(base.Add(20*time.Minute)) || !iv.Span.End.Equal(now) {
			t.Fatalf("open interval = %+v ok=%v", iv, ok)
		}
		if _, hasDone := got["done"]; hasDone {
			t.Fatalf("closed task appeared in OpenIntervalsByTask: %+v", got)
		}
	})

	t.Run("overlapping open tasks are non-exclusive", func(t *testing.T) {
		events := []TaskEvent{
			{ID: "live-a", At: base},
			{ID: "live-b", At: base.Add(10 * time.Minute)},
		}
		got := OpenIntervalsByTask(events, now)
		if got["live-a"].Exclusive || got["live-b"].Exclusive {
			t.Fatalf("overlapping open tasks marked exclusive: %+v", got)
		}
	})

	t.Run("closed task overlapping open span makes open non-exclusive", func(t *testing.T) {
		events := []TaskEvent{
			{ID: "live", At: base},
			{ID: "other", At: base.Add(15 * time.Minute)},
			{ID: "other", At: base.Add(25 * time.Minute), Delivered: true},
		}
		got := OpenIntervalsByTask(events, now)
		if got["live"].Exclusive {
			t.Fatalf("open task overlapped by closed task marked exclusive: %+v", got["live"])
		}
	})

	t.Run("events after now do not poison open span at now", func(t *testing.T) {
		events := []TaskEvent{
			{ID: "live", At: base},
			{ID: "future", At: now.Add(5 * time.Minute)},
		}
		got := OpenIntervalsByTask(events, now)
		if !got["live"].Exclusive {
			t.Fatalf("future event poisoned open span: %+v", got["live"])
		}
	})
}
