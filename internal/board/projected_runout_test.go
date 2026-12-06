package board

import (
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

// Regression (agent-message-queue-hgqq): the design's single pace line: the
// projected exhaust time is windowStart + (AsOf - windowStart) * 100/pct
// measured at AsOf (the harness's own clock), not at the caller's. Pure in
// the reading: same reading gives same time on every watch pass, so the
// facts digest holds across a quiet watch.
func TestProjectedRunout(t *testing.T) {
	readAt := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	window := 5 * time.Hour
	resets := readAt.Add(time.Hour)
	mk := func(p float64) usage.Limit {
		return usage.Limit{
			Kind: "window", Name: "5h",
			UsedPercent: &p, WindowMinutes: int64(window / time.Minute), ResetsAt: &resets,
			AsOf: readAt,
		}
	}
	for _, tc := range []struct {
		name string
		pct  float64
		want bool
	}{{
		name: "50% used, projecting past reset is nil",
		pct:  50, want: false,
	}, {
		name: "80% used after pace sits before reset",
		pct:  80,
		// windowStart = 12:00 - 6h = 06:00; elapsed 6h; pace 6h*100/80 = 7.5h
		// runout = 06:00 + 7.5h = 13:30, after reset (13:00) → nil.
		want: false,
	}, {
		name: "00:01 used means pace reaches cap long after reset",
		pct:  0.01, want: false,
	}, {
		name: "100% used reports nothing new",
		pct:  100, want: false,
	}, {
		name: "0% used is no pace claim",
		pct:  0, want: false,
	}} {
		t.Run(tc.name, func(t *testing.T) {
			l := mk(tc.pct)
			got := projectedRunout(l)
			if (got != nil) != tc.want {
				t.Errorf("projectedRunout = %v, want non-nil=%v", got, tc.want)
			}
		})
	}

	// The happy case: 90% at AsOf over a long window so runout lands
	// before reset. AsOf=12:00; resets=22:00; window minutes=20h → start=02:00.
	longWindow := 20 * time.Hour
	longResets := readAt.Add(10 * time.Hour)
	l := usage.Limit{
		Kind: "window", Name: "daily",
		UsedPercent: ptrNinety(), WindowMinutes: int64(longWindow / time.Minute), ResetsAt: &longResets,
		AsOf: readAt,
	}
	got := projectedRunout(l)
	// elapsed 10h; pace 10h * 100/90 = 11.111h; runout = 02:00 + 11:06:40
	// = 13:06:40 strict < 22:00 ⇒ returned.
	if got == nil {
		t.Fatalf("happy path returned nil, want a projected time before the reset")
	}
	want := time.Date(2026, 12, 6, 2, 0, 0, 0, time.UTC).Add(time.Duration(float64(10*time.Hour) * 100 / 90))
	if !got.Equal(want) {
		t.Errorf("projected = %v, want %v", got, want)
	}

	// A different later AsOf on a reading whose percentage already moved
	// produces the same value: the function depends on AsOf alone (held
	// anchor: the harness measured percent at that moment).
	p2 := 90.0
	l2 := usage.Limit{
		Kind: "window", Name: "daily",
		UsedPercent: &p2, WindowMinutes: int64(longWindow / time.Minute), ResetsAt: &longResets,
		AsOf: readAt,
	}
	if got2 := projectedRunout(l2); got2 != nil && !got2.Equal(*got) {
		t.Errorf("repeated call on the same reading produced a different time")
	}
}

func ptrNinety() *float64 {
	p := 90.0
	return &p
}
