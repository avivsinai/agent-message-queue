package usage

import (
	"testing"
	"time"
)

func TestHistoryViewRejectsNativeBillingFigures(t *testing.T) {
	zero := 0.0
	view := HistoryViewSnapshot{Schema: HistoryViewSchema, SourceTime: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC),
		Merge: HistoryMerge{Stats: HistoryMergeStats{Rows: 1}, Buckets: []HistoryBucket{{
			CostKind: "provider-billed",
			Counts:   Counts{Cost: &zero, CostKind: ListPrice},
		}}}}
	if err := ValidateHistoryView(view); err == nil {
		t.Fatal("native billing was accepted as a list-price equivalent")
	}
	view.Merge.Buckets[0].CostKind = ListPrice
	if _, err := EncodeHistoryView(view); err != nil {
		t.Fatalf("an explicit list-priced zero was rejected: %v", err)
	}
}
