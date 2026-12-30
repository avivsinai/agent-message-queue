// Package budget reserves percentage points on a shared provider login.
package budget

import (
	"errors"
	"fmt"
	"math"
	"time"
)

const freshness = 15 * time.Minute

var windows = [...]string{"5h", "7d"}

type policy struct {
	Seats []string `json:"seats"`
	Mode  string   `json:"mode"`
	Short rule     `json:"5h"`
	Long  rule     `json:"7d"`
}

type rule struct {
	Target  float64 `json:"target"`
	Guard   float64 `json:"guard"`
	Reserve float64 `json:"reserve"`
	Burst   float64 `json:"burst"`
}

// Limit preserves the provider observation clock, independent of board refreshes.
type Limit struct {
	Used        *float64
	AsOf, Reset time.Time
}

type bank struct {
	Reset, AsOf time.Time
	Credit      float64
}

type liability struct {
	Amount [2]float64
	Closed time.Time
}

type ledger struct {
	Updated time.Time
	Banks   [2]bank
	Holds   map[string]liability
}

// Round percentage arithmetic to millionths so repeated decimal quanta
// (e.g. ten 0.1 grants) spend exactly the configured amount.
func points(v float64) float64 { return math.Round(v*1e6) / 1e6 }

func (p policy) valid() bool {
	if len(p.Seats) == 0 || (p.Mode != "" && p.Mode != "fast" && p.Mode != "spread") {
		return false
	}
	for _, r := range []rule{p.Short, p.Long} {
		for _, v := range []float64{r.Target, r.Guard, r.Reserve, r.Burst} {
			if v < 0 || v > 100 || points(v) != v {
				return false
			}
		}
		if r.Target == 0 || r.Reserve == 0 || p.Mode == "spread" && r.Burst < r.Reserve {
			return false
		}
	}
	return true
}

func (l Limit) check(now time.Time, prev bank) error {
	invalid := l.Used == nil || *l.Used < 0 || *l.Used > 100 || !l.Reset.After(now)
	stale := l.AsOf.IsZero() || l.AsOf.After(now) || now.Sub(l.AsOf) > freshness || l.AsOf.Before(prev.AsOf)
	if invalid || stale || (!prev.Reset.After(now) && l.AsOf.Before(prev.Reset)) {
		return fmt.Errorf("missing, stale or invalid usage (observed=%s now=%s max_age=%s reset=%s)", l.AsOf.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano), freshness, l.Reset.Format(time.RFC3339Nano))
	}
	return nil
}

// A closed task can no longer spend in a window that began after closure.
// A tick within the same window proves nothing about any particular task.
func (s *ledger) outstanding(closed map[string]time.Time, now time.Time) ([2]float64, error) {
	var reserved [2]float64
	for id, h := range s.Holds {
		if id == "" || h.Amount == [2]float64{} || h.Closed.After(now) {
			return reserved, errors.New("invalid reservation")
		}
		if at := closed[id]; h.Closed.IsZero() && !at.After(now) {
			h.Closed = at
		}
		for j, v := range h.Amount {
			if v < 0 || v > 100 {
				return reserved, errors.New("invalid reservation amount")
			}
			reset := s.Banks[j].Reset
			if !h.Closed.IsZero() && h.Closed.Before(reset) && !reset.After(now) {
				h.Amount[j] = 0
			}
			reserved[j] = points(reserved[j] + h.Amount[j])
		}
		if h.Amount == [2]float64{} {
			delete(s.Holds, id)
		} else {
			s.Holds[id] = h
		}
	}
	return reserved, nil
}

// advance updates both banks even on a hold, so repeated checks accumulate
// bounded credit. Only a successful admission debits either bank.
func (s *ledger) advance(p policy, limits map[string]Limit, now time.Time, reserved [2]float64, force bool) error {
	var hold error
	for j, r := range []rule{p.Short, p.Long} {
		name := windows[j]
		l, b := limits[name], s.Banks[j]
		used := points(*l.Used)
		if used < *l.Used {
			used += 1e-6
		}
		headroom := max(0, points(r.Target-used-r.Guard-reserved[j]))
		credit := headroom
		if p.Mode == "spread" {
			credit = min(r.Burst, headroom)
			if b.Reset.After(now) {
				dt := min(now.Sub(s.Updated), time.Minute)
				c := min(b.Credit, credit)
				credit = min(credit, c+(headroom-c)*float64(dt)/float64(l.Reset.Sub(now)))
			}
		}
		s.Banks[j] = bank{Reset: l.Reset, AsOf: l.AsOf, Credit: credit}
		if !force && credit < r.Reserve && hold == nil {
			hold = fmt.Errorf("%s target=%g used=%g guard=%g reserved=%g headroom=%g credit=%g reserve=%g reset=%s", name, r.Target, used, r.Guard, reserved[j], headroom, credit, r.Reserve, l.Reset.Format(time.RFC3339Nano))
		}
	}
	s.Updated = now
	return hold
}
