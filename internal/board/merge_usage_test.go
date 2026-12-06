package board

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// Regression (agent-message-queue-hgqq): audit finding F7 (second half).
// A manual sync beside a watch published its partial coverage over the
// watch's complete stored figure for one account. The merge picks one side
// per account when next.Partial && !prev.Partial && the watch confirmed
// prev inside LimitsStaleAfter.
func TestMergePublishedUsagePerAccountSelection(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	mkAcc := func(key string, partial bool, other, worker int64) AccountUsage {
		detail := "complete"
		if partial {
			detail = "partial: reach budget"
		}
		return AccountUsage{
			Key: key, Harness: usage.Claude,
			Partial: partial, Detail: detail,
			Other: []Usage{
				{Window: "7d", Label: "last 7 d", Fresh: other, WindowFrom: now.Add(-7 * 24 * time.Hour), WindowTo: now},
			},
			Workers: []WorkerUsage{
				{Handle: "a", Usage: []Usage{{Window: "7d", Label: "last 7 d", Fresh: worker, WindowFrom: now.Add(-7 * 24 * time.Hour), WindowTo: now}}},
			},
		}
	}
	for _, tc := range []struct {
		name              string
		prevAge           time.Duration
		next              bool // whether next is partial
		prev              bool // whether prev is partial
		wantOther, wantWr int64
	}{
		{
			name: "kept complete prev within 15m over partial next",
			prev: false, next: true, prevAge: 5 * time.Minute,
			wantOther: 100, wantWr: 50,
		},
		{
			name: "expired after 15m takes the partial next",
			prev: false, next: true, prevAge: 16 * time.Minute,
			wantOther: 1, wantWr: 1,
		},
		{
			name: "partial prev also loses coverage to partial next",
			prev: true, next: true, prevAge: 5 * time.Minute,
			wantOther: 1, wantWr: 1,
		},
		{
			name: "complete next replaces even a fresh prev",
			prev: false, next: false, prevAge: 5 * time.Minute,
			wantOther: 1, wantWr: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prev := &UsageView{
				Accounts: []AccountUsage{mkAcc("claude:home-a", tc.prev, 100, 50)},
				Fleet: []Usage{
					{Window: "7d", Label: "last 7 d", Fresh: 150, WindowFrom: now.Add(-7 * 24 * time.Hour), WindowTo: now.Add(-tc.prevAge)},
				},
			}
			next := &UsageView{
				Accounts: []AccountUsage{mkAcc("claude:home-a", tc.next, 1, 1)},
				Fleet: []Usage{
					{Window: "7d", Label: "last 7 d", Fresh: 1, WindowFrom: now.Add(-7 * 24 * time.Hour), WindowTo: now},
				},
			}
			confirmedAt := now.Add(-tc.prevAge)
			got := mergePublishedUsage(prev, next, confirmedAt, now)
			if len(got.Accounts) != 1 {
				t.Fatalf("accounts = %d, want 1", len(got.Accounts))
			}
			if g := got.Accounts[0].Other[0].Fresh; g != tc.wantOther {
				t.Errorf("account other Fresh = %d, want %d", g, tc.wantOther)
			}
			if g := got.Accounts[0].Workers[0].Usage[0].Fresh; g != tc.wantWr {
				t.Errorf("worker Fresh = %d, want %d", g, tc.wantWr)
			}
			// Fleet: in the kept case recompute equals the sum of the
			// selected sides. In the other three cases the fast path
			// returns next itself, so its fleet is next's own.
			if tc.wantOther == 100 {
				if g := got.Fleet[0].Fresh; g != tc.wantOther+tc.wantWr {
					t.Errorf("fleet Fresh = %d, want %d (sum of selected sides)", g, tc.wantOther+tc.wantWr)
				}
			}
			if tc.wantOther == 100 {
				// The kept-case: prev is the complete side; its Detail is
				// the diagnosis the chosen figure came with, never next's
				// budget-limited narration.
				if got := got.Accounts[0].Detail; got != "complete" {
					t.Errorf("kept-prev case Detail = %q, want prev's %q", got, "complete")
				}
			} else {
				// Any case where next wins keeps next's partial narration.
				if tc.next && got.Accounts[0].Detail != "partial: reach budget" {
					t.Errorf("partial-next case Detail = %q, want %q", got.Accounts[0].Detail, "partial: reach budget")
				}
			}
		})
	}
}
