package usage

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestHistoryViewSchema1RejectsSchema2AndLegacySplice(t *testing.T) {
	if _, err := DecodeHistoryView([]byte(`{"schema":2,"merge":{"Buckets":[],"Stats":{"Rows":0}},"source_time":"2026-12-09T12:00:00Z","error_codes":[]}`)); err == nil || !strings.Contains(err.Error(), "unknown schema") {
		t.Fatalf("schema 2 decode err = %v, want unknown schema", err)
	}
	legacy := []byte(`{"schema":1,"merge":{"Buckets":[],"Stats":{"Rows":0}},"pass":{"state":"complete","started_at":"2026-12-09T11:00:00Z","finished_at":"2026-12-09T11:00:01Z"},"source_time":"2026-12-09T12:00:00Z","error_codes":[]}`)
	view, err := DecodeHistoryView(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if view.Schema != HistoryViewSchema || view.Pass != nil || !view.HasLegacyPass {
		t.Fatalf("legacy decode = %+v, want schema=1 Pass=nil HasLegacyPass=true", view)
	}
	clean, err := EncodeHistoryView(HistoryViewSnapshot{
		Schema:     HistoryViewSchema,
		Merge:      HistoryMerge{Buckets: []HistoryBucket{}},
		SourceTime: view.SourceTime,
		ErrorCodes: []string{},
	})
	if err != nil {
		t.Fatal(err)
	}
	decodedClean, err := DecodeHistoryView(clean)
	if err != nil || decodedClean.HasLegacyPass {
		t.Fatalf("clean decode = %+v, err=%v, want HasLegacyPass=false", decodedClean, err)
	}
	var out bytes.Buffer
	head := HistoryViewSnapshot{Schema: HistoryViewSchema, SourceTime: view.SourceTime, ErrorCodes: []string{}}
	delta := HistoryMergeDelta{PreviousRawHash: sha256.Sum256(legacy)}
	if err := SpliceHistoryView(&out, bytes.NewReader(legacy), head, delta); err == nil || !strings.Contains(err.Error(), "legacy view cannot be spliced") {
		t.Fatalf("SpliceHistoryView(legacy) err = %v, want legacy view cannot be spliced", err)
	}
}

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
				Merge:      HistoryMerge{Buckets: test.buckets, Stats: HistoryMergeStats{Rows: len(test.buckets), Revision: 3}},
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
