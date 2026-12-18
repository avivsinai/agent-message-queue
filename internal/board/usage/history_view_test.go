package usage

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/usage/edge"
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

func TestWriteHistoryViewStreamsEncoderBytes(t *testing.T) {
	cost := 0.25
	bucket := func(i int) HistoryBucket {
		b := HistoryBucket{Time: time.Date(2026, 12, 9, i%24, 0, 0, 0, time.UTC), Model: "model", Harness: "claude",
			Cwd: fmt.Sprintf("/w/<a&b>/é/%d", i), Session: "s", Prompt: int64(i), Counts: Counts{In: int64(i), Out: 2}}
		if i%2 == 0 {
			b.CostKind, b.Counts.CostKind, b.Counts.Cost = ListPrice, ListPrice, &cost
		}
		return b
	}
	many := make([]HistoryBucket, 300)
	for i := range many {
		many[i] = bucket(i)
	}
	for _, test := range []struct {
		name    string
		buckets []HistoryBucket
	}{
		{"nil", nil},
		{"empty", []HistoryBucket{}},
		{"one", []HistoryBucket{bucket(1)}},
		{"many", many},
	} {
		t.Run(test.name, func(t *testing.T) {
			view := HistoryViewSnapshot{Schema: HistoryViewSchema, SourceTime: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC),
				Merge: HistoryMerge{Buckets: test.buckets, Stats: HistoryMergeStats{Rows: len(test.buckets), Revision: 3}},
				Pass: &edge.HistoryPass{State: "complete", StartedAt: time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC),
					FinishedAt: time.Date(2026, 12, 9, 11, 1, 0, 0, time.UTC), ErrorCodes: []string{}},
				ErrorCodes: []string{"history_full"}}
			var want, got bytes.Buffer
			if err := json.NewEncoder(&want).Encode(view); err != nil {
				t.Fatal(err)
			}
			if err := WriteHistoryView(&got, view); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got.Bytes(), want.Bytes()) {
				t.Fatalf("streamed view differs from json.Encoder.Encode:\n got %q\nwant %q", got.Bytes(), want.Bytes())
			}
		})
	}
}
