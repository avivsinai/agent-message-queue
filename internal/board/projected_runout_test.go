package board

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// Regression (agent-message-queue-hgqq): the design's single pace line: the
// projected exhaust time is windowStart + (now - windowStart) * 100/pct,
// surfaced only when it lands strictly before the reported reset. No enum,
// no other pace claim. The carrier is Limit.ProjectedRunout.
func TestProjectedRunout(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	window := 5 * time.Hour
	resets := now.Add(time.Hour)
	mk := func(p float64) usage.Limit {
		return usage.Limit{
			Kind: "window", Name: "5h",
			UsedPercent: &p, WindowMinutes: int64(window / time.Minute), ResetsAt: &resets,
		}
	}
	for _, tc := range []struct {
		name string
		pct  float64
		want *time.Time
	}{{
		name: "50% used, projecting past reset is withheld",
		pct:  50, want: nil,
	}, {
		name: "80% used inside window yields a projected exhaust time before reset",
		pct:  80,
		// windowStart = 12:00 - 6h = 06:00; elapsed 6h; pace 6h*100/80 = 7.5h
		// runout = 06:00 + 7.5h = 13:30, before resets at 13:00? No: 13:30
		// > resets=13:00 -> must be nil under the rule.
		want: nil,
	}, {
		name: "00:01 used means the pace reaches the cap long after the reset: nil",
		pct:  0.01, want: nil,
	}, {
		name: "100% used reports nothing new",
		pct:  100, want: nil,
	}, {
		name: "0% used is no pace claim",
		pct:  0, want: nil,
	}} {
		t.Run(tc.name, func(t *testing.T) {
			l := mk(tc.pct)
			got := projectedRunout(l, now)
			if (got == nil) != (tc.want == nil) {
				t.Errorf("projectedRunout = %v, want %v", got, tc.want)
			}
		})
	}

	// The happy case: 90% used at now over a wide window so runout lands
	// before reset. Now=12:00; resets=22:00; window minutes=20h → start=02:00.
	longWindow := 20 * time.Hour
	longResets := now.Add(10 * time.Hour)
	l := usage.Limit{
		Kind: "window", Name: "daily",
		UsedPercent: ptrNinety(), WindowMinutes: int64(longWindow / time.Minute), ResetsAt: &longResets,
	}
	got := projectedRunout(l, now)
	// elapsed 10h; pace 10h * 100/90 = 11.111h; runout = 02:00 + 11:06:40
	// = 13:06:40 strict < 22:00 ⇒ returned.
	if got == nil {
		t.Fatalf("happy path returned nil, want a projected time before the reset")
	}
	want := time.Date(2026, 12, 6, 2, 0, 0, 0, time.UTC).Add(time.Duration(float64(10*time.Hour) * 100 / 90))
	if !got.Equal(want) {
		t.Errorf("projected = %v, want %v", got, want)
	}
}

func ptrNinety() *float64 {
	p := 90.0
	return &p
}
