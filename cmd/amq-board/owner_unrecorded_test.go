package main

import (
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func TestUnrecordedReadStateMatrix(t *testing.T) {
	states := []struct {
		name       string
		status     board.SourceStatus
		readFailed bool
		ok         bool
	}{
		{name: "ok", status: board.StatusOK, ok: true},
		{name: "degraded", status: board.StatusDegraded},
		{name: "failed", status: board.StatusDegraded, readFailed: true},
	}
	for _, source := range states {
		for _, history := range states {
			for _, gate := range []string{"closed", "opening", "open"} {
				t.Run(source.name+"_"+history.name+"_"+gate, func(t *testing.T) {
					results := []board.NamedResult{
						{Name: "amq", Result: board.Result{Status: source.status, ReadFailed: source.readFailed,
							UnrecordedRead: true, Unrecorded: []board.OwnerCapture{{Created: "2026-01-02T03:04:05Z"}}}},
						{Name: "amq-history", Result: board.Result{Status: history.status, ReadFailed: history.readFailed}},
					}
					validateUnrecordedResult(results, true)
					got := results[0].Result
					if want := source.ok && history.ok; got.UnrecordedRead != want || !want && len(got.Unrecorded) != 0 {
						t.Fatalf("read = %v captures = %d, want read %v with no stale count", got.UnrecordedRead, len(got.Unrecorded), want)
					}
				})
			}
		}
	}
	t.Run("unreadable_capture_body", func(t *testing.T) {
		results := []board.NamedResult{
			{Name: "amq", Result: board.Result{Status: board.StatusOK, UnrecordedRead: true, Unrecorded: []board.OwnerCapture{{Created: "2026-01-02T03:04:05Z"}}}},
			{Name: "amq-history", Result: board.Result{Status: board.StatusOK}},
		}
		validateUnrecordedResult(results, false)
		if results[0].Result.UnrecordedRead || len(results[0].Result.Unrecorded) != 0 {
			t.Fatalf("unreadable evidence retained a count: %#v", results[0].Result)
		}
	})
}
