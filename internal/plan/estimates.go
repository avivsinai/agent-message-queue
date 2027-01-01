package plan

import (
	"fmt"
	"math"
	"slices"
	"time"
)

type startValues struct {
	build, review, repair float64
	first, later          float64
}

var starts = [3]startValues{
	{.77, .10, .31, .83, .89},
	{1.45, .09, .41, .69, .78},
	{2.51, .16, .98, .53, .63},
}

type durationStat struct {
	sum time.Duration
	n   int
}

type stageTimes struct {
	durationStat
	samples []time.Duration
}

func (s *stageTimes) add(d time.Duration) {
	s.durationStat.add(d)
	s.samples = append(s.samples, d)
}

// A small sample cannot resolve the slowest five percent. In that case
// compare with three times the observed mean. Normal waits under an hour
// never require the lead's attention.
func (s stageTimes) slowAfter() (time.Duration, bool) {
	switch {
	case s.n == 0:
		return 0, false
	case s.n < 20:
		return max(time.Hour, 3*(s.sum/time.Duration(s.n))), true
	default:
		return max(time.Hour, s.samples[s.n-1-s.n/20]), true
	}
}

type passStat struct {
	pass, n int
}

type estimates struct {
	build, review, repair [3]stageTimes
	first, later          [3]passStat
	twoFirst, twoLater    [3]passStat
	twoDuration           [3]durationStat
	end                   durationStat
	reject                map[string]passStat
	projectReject         passStat
}

func readEstimates(history []HistoryRow) estimates {
	e := estimates{reject: map[string]passStat{}}
	for _, row := range history {
		z := sizeOf(row.Size)
		d := time.Duration(row.Hours * float64(time.Hour))
		switch row.Kind {
		case Build:
			if !row.HoursUnknown {
				e.build[z].add(d)
			}
		case Inspect:
			if !row.HoursUnknown {
				e.review[z].add(d)
				if row.Reviews >= 2 {
					e.twoDuration[z].add(d)
				}
			}
			if row.Pass == nil {
				continue
			}
			passed := 0
			if *row.Pass {
				passed = 1
			}
			rate := &e.first[z]
			if row.Round > 1 {
				rate = &e.later[z]
			}
			if row.Reviews >= 2 {
				rate = &e.twoFirst[z]
				if row.Round > 1 {
					rate = &e.twoLater[z]
				}
			}
			rate.add(passed)
			if row.Reviewer != "" {
				r := e.reject[row.Reviewer]
				r.add(1 - passed)
				e.reject[row.Reviewer] = r
				e.projectReject.add(1 - passed)
			}
		case Repair:
			if !row.HoursUnknown {
				e.repair[z].add(d)
			}
		case Release:
			if !row.HoursUnknown {
				e.end.add(d)
			}
		}
	}
	for z := range e.build {
		slices.Sort(e.build[z].samples)
		slices.Sort(e.review[z].samples)
		slices.Sort(e.repair[z].samples)
	}
	return e
}

func (s *durationStat) add(d time.Duration) { s.sum += d; s.n++ }
func (s *passStat) add(n int)               { s.pass += n; s.n++ }

func (s durationStat) value(fallback float64) float64 {
	if s.n < 5 {
		return fallback
	}
	return s.sum.Hours() / float64(s.n)
}

func (s passStat) value(fallback float64) float64 {
	if s.n < 5 {
		return fallback
	}
	return float64(s.pass) / float64(s.n)
}

func sizeOf(s Size) int {
	if s == Small {
		return 0
	}
	if s == Large {
		return 2
	}
	return 1
}

type classEstimate struct {
	build, review, repair float64
	first, later          float64
}

func (e estimates) values(item Item) classEstimate {
	z, start := sizeOf(item.Class), starts[sizeOf(item.Class)]
	v := classEstimate{
		build: e.build[z].value(start.build), review: e.review[z].value(start.review),
		repair: e.repair[z].value(start.repair), first: e.first[z].value(start.first), later: e.later[z].value(start.later),
	}
	if item.reviews() >= 2 {
		v.review = e.twoDuration[z].value(1.5 * v.review)
		v.first = e.twoFirst[z].value(v.first)
		v.later = e.twoLater[z].value(v.later)
	}
	return v
}

func (e estimates) remaining(item Item, elapsed, ownerWait float64) float64 {
	v := e.values(item)
	if item.Stage == Building {
		used := time.Duration(max(0, elapsed) * float64(time.Hour))
		var left durationStat
		for _, d := range e.build[sizeOf(item.Class)].samples {
			if d > used {
				left.add(d - used)
			}
		}
		v.build = left.value(v.build)
	}
	after := (v.repair + v.review) / math.Max(v.later, .05)
	end := e.end.value(.57)
	switch item.Stage {
	case Review:
		p := v.first
		if item.Round > 1 {
			p = v.later
		}
		return v.review + (1-p)*after + end + ownerWait
	case Merge:
		return end + ownerWait
	case Rework:
		return after + end + ownerWait
	default:
		return v.build + v.review + (1-v.first)*after + end + ownerWait
	}
}

func (e estimates) rejection(reviewer string) float64 {
	if r := e.reject[reviewer]; r.n > 0 {
		return float64(r.pass) / float64(r.n)
	}
	if e.projectReject.n > 0 {
		return float64(e.projectReject.pass) / float64(e.projectReject.n)
	}
	return -1
}

func (e estimates) report() []Estimate {
	var out []Estimate
	for z, size := range []Size{Small, Medium, Large} {
		start := starts[z]
		for _, row := range []struct {
			name     string
			stat     stageTimes
			fallback float64
		}{{"build", e.build[z], start.build}, {"review", e.review[z], start.review}, {"rework", e.repair[z], start.repair}} {
			out = append(out, Estimate{Name: fmt.Sprintf("%s:%s", row.name, size), Hours: row.stat.value(row.fallback), Samples: row.stat.n})
		}
	}
	return append(out, Estimate{Name: "land+release", Hours: e.end.value(.57), Samples: e.end.n})
}
