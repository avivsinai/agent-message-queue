package instruction

import (
	"errors"
	"strings"
	"testing"
)

func historyEntries(count int, reason string) []PromiseRedate {
	entries := make([]PromiseRedate, count)
	for i := range entries {
		entries[i] = PromiseRedate{PreviousDue: "2026-12-16T18:00:00Z", Reason: reason,
			RedatedAt: "2026-12-16T19:00:00Z"}
	}
	return entries
}

// The writer bound refuses a re-date when the stored history, including the
// candidate entry, exceeds the count or the total reason size. Readers
// accept any length, so nothing else calls this.
// Review finding: PR 2794 fixture audit found that the history-bound test used
// promises with empty text, which production never writes.
func TestCheckPromiseHistoryBound(t *testing.T) {
	long := strings.Repeat("r", MaxPromiseTextBytes)
	for name, tt := range map[string]struct {
		promises []Promise
		number   int
		want     error
	}{
		"64 re-dates accepted": {
			promises: []Promise{{Text: "deliver", Number: 1, State: PromiseStateOpen, Due: "2026-12-16T18:00:00Z",
				History: historyEntries(maxPromiseRedateCount, "moved")}},
			number: 1,
		},
		"65 re-dates refused": {
			promises: []Promise{{Text: "deliver", Number: 1, State: PromiseStateOpen, Due: "2026-12-16T18:00:00Z",
				History: historyEntries(maxPromiseRedateCount+1, "moved")}},
			number: 1,
			want:   ErrInvalidAction,
		},
		"exactly 256 KiB of reasons accepted": {
			promises: []Promise{{Text: "deliver", Number: 1, State: PromiseStateOpen, Due: "2026-12-16T18:00:00Z",
				History: historyEntries(maxPromiseRedateCount, strings.Repeat("r", maxPromiseRedateReasonsBytes/maxPromiseRedateCount))}},
			number: 1,
		},
		"one byte more refused": {
			promises: []Promise{{Text: "deliver", Number: 1, State: PromiseStateOpen, Due: "2026-12-16T18:00:00Z",
				History: historyEntries(maxPromiseRedateCount, strings.Repeat("r", maxPromiseRedateReasonsBytes/maxPromiseRedateCount+1))}},
			number: 1,
			want:   ErrInvalidAction,
		},
		"another promise's bound does not touch this one": {
			promises: []Promise{
				{Text: "deliver", Number: 1, State: PromiseStateOpen, Due: "2026-12-16T18:00:00Z", History: historyEntries(1, "moved")},
				{Text: "deliver", Number: 2, State: PromiseStateOpen, Due: "2026-12-16T18:00:00Z",
					History: historyEntries(maxPromiseRedateCount+5, long)},
			},
			number: 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			lifecycle := Lifecycle{State: StateOpen, PromotionID: "promote", CurrentID: "current", Assignee: "lead",
				Promises: tt.promises}
			if got := checkPromiseHistoryBound(lifecycle, tt.number); !errors.Is(got, tt.want) {
				t.Fatalf("checkPromiseHistoryBound = %v, want %v", got, tt.want)
			}
		})
	}
}
