// Package route ranks the models that can take one ready task. It is pure:
// the caller supplies outcomes, candidates and account capacity, and every
// number in the result can be worked out by hand from the others.
package route

import (
	"cmp"
	"fmt"
	"slices"
)

const (
	// priorWeight is the number of pseudo-outcomes that the class prior adds.
	priorWeight = 4
	// neutralPrior is the clean rate assumed when no other model has a
	// finished task of the class.
	neutralPrior = 0.5
)

// Outcome is one task that a model worked on. Class is the task's frozen
// class. A nil Minutes or CostUSD was not measured; it is never zero.
type Outcome struct {
	Class, Model string
	// Matured is false while the task waits for its final verdict.
	Matured bool
	// Clean means that the first review passed. A task that ended without a
	// delivery is matured and not clean.
	Clean   bool
	Minutes *float64
	CostUSD *float64
}

// Task is one ready task.
type Task struct{ ID, Class string }

// Candidate is one model on the account that pays for it. An empty Account is
// an account that the caller could not identify.
type Candidate struct {
	Model   string `json:"model"`
	Account string `json:"account"`
}

// Input is everything that a ranking depends on.
type Input struct {
	Task       Task
	Others     []Task // the other ready tasks
	Outcomes   []Outcome
	Candidates []Candidate
	// Quanta is how many more tasks each account can take. An account that is
	// not in the map has an unknown capacity.
	Quanta map[string]int
	// Gamma is the clean deliveries that one USD is worth.
	Gamma          float64
	StartupMinutes float64
}

// Estimate is the evidence for one model in one task class.
type Estimate struct {
	Clean   int     `json:"s"`
	Matured int     `json:"n"`
	Pending int     `json:"pending"`
	Prior   float64 `json:"mu"`
	PHat    float64 `json:"p_hat"`
	// Minutes is the mean occupied worker time of Timed tasks. ClassMinutes
	// marks a mean over every model of the class, used when this model has no
	// timed task.
	Minutes      *float64 `json:"minutes"`
	Timed        int      `json:"timed"`
	ClassMinutes bool     `json:"class_minutes"`
	// CostUSD is the mean over the matured tasks. It is nil unless all of
	// them have an exclusive cost; Costed is how many do.
	CostUSD         *float64 `json:"cost_usd"`
	Costed          int      `json:"costed"`
	CostStatus      string   `json:"cost_status"`
	CostUnavailable bool     `json:"cost_unavailable"`
	// DeliveriesPerHour is nil when a term of its formula is not measured.
	DeliveriesPerHour *float64 `json:"deliveries_per_hr"`
}

// Row is one ranked candidate.
type Row struct {
	Candidate
	Estimate
	// Quanta is nil when the capacity of the account is unknown. The
	// opportunity cost and the net score are then unknown too.
	Quanta          *int     `json:"quanta"`
	OpportunityCost *float64 `json:"opportunity_cost"`
	NetScore        *float64 `json:"net_score"`
	Reason          string   `json:"reason"`
}

// Eligible reports whether the row can be recommended.
func (r Row) Eligible() bool { return r.tier() <= tierUnpriced }

// Gain is how much more one other ready task delivers per hour on an account
// than on its best alternative.
type Gain struct {
	Task  string  `json:"task"`
	Value float64 `json:"gain"`
}

// Result is the ranking and, per account, the positive gains that price it,
// largest first.
type Result struct {
	Rows  []Row
	Gains map[string][]Gain
}

// Rank scores every candidate for the task. Candidates with a net score come
// first, then those whose account capacity is unknown, then those without a
// throughput estimate, then those whose account is used up.
func Rank(in Input) Result {
	result := Result{Rows: make([]Row, 0, len(in.Candidates)), Gains: accountGains(in)}
	for _, candidate := range in.Candidates {
		row := Row{Candidate: candidate, Estimate: in.estimate(in.Task.Class, candidate.Model)}
		if quanta, known := in.Quanta[candidate.Account]; known {
			row.Quanta = &quanta
		}
		row.price(result.Gains[candidate.Account])
		result.Rows = append(result.Rows, row)
	}
	slices.SortFunc(result.Rows, func(a, b Row) int {
		return cmp.Or(cmp.Compare(a.tier(), b.tier()), cmp.Compare(b.score(), a.score()),
			cmp.Compare(a.Model, b.Model), cmp.Compare(a.Account, b.Account))
	})
	return result
}

// estimate applies the shrunk clean rate and the throughput formula. The prior
// comes from the other models of the class, so a model never confirms itself.
func (in Input) estimate(class, model string) Estimate {
	var e Estimate
	var otherClean, otherMatured, classTimed int
	var minutes, classMinutes, cost float64
	for _, o := range in.Outcomes {
		if o.Class != class {
			continue
		}
		own := o.Model == model
		if !o.Matured {
			if own {
				e.Pending++
			}
			continue
		}
		if o.Minutes != nil {
			classTimed++
			classMinutes += *o.Minutes
		}
		if !own {
			otherMatured++
			if o.Clean {
				otherClean++
			}
			continue
		}
		e.Matured++
		if o.Clean {
			e.Clean++
		}
		if o.Minutes != nil {
			e.Timed++
			minutes += *o.Minutes
		}
		if o.CostUSD != nil {
			e.Costed++
			cost += *o.CostUSD
		}
	}
	e.Prior = neutralPrior
	if otherMatured > 0 {
		e.Prior = float64(otherClean) / float64(otherMatured)
	}
	e.PHat = (float64(e.Clean) + priorWeight*e.Prior) / float64(e.Matured+priorWeight)
	switch {
	case e.Timed > 0:
		mean := minutes / float64(e.Timed)
		e.Minutes = &mean
	case classTimed > 0:
		mean := classMinutes / float64(classTimed)
		e.Minutes, e.ClassMinutes = &mean, true
	}
	if e.Matured > 0 && e.Costed == e.Matured {
		mean := cost / float64(e.Costed)
		e.CostUSD, e.CostStatus = &mean, "ok"
	} else {
		e.CostUnavailable, e.CostStatus = true, "unavailable"
	}
	if e.Minutes == nil || *e.Minutes+in.StartupMinutes <= 0 || in.Gamma > 0 && e.CostUnavailable {
		return e
	}
	value := e.PHat
	if in.Gamma > 0 {
		value -= in.Gamma * *e.CostUSD
	}
	value = 60 * value / (*e.Minutes + in.StartupMinutes)
	e.DeliveriesPerHour = &value
	return e
}

// accountGains lists what each other ready task gains from each account. A
// task without a positive alternative can also stay undone, which is worth 0.
func accountGains(in Input) map[string][]Gain {
	gains := map[string][]Gain{}
	for _, task := range in.Others {
		best := map[string]float64{}
		for _, candidate := range in.Candidates {
			if quanta, known := in.Quanta[candidate.Account]; known && quanta <= 0 {
				continue
			}
			value := in.estimate(task.Class, candidate.Model).DeliveriesPerHour
			if value != nil {
				best[candidate.Account] = max(best[candidate.Account], *value)
			}
		}
		for account, value := range best {
			alternative := 0.0
			for other, otherValue := range best {
				if other != account {
					alternative = max(alternative, otherValue)
				}
			}
			if value > alternative {
				gains[account] = append(gains[account], Gain{Task: task.ID, Value: value - alternative})
			}
		}
	}
	for _, list := range gains {
		slices.SortFunc(list, func(a, b Gain) int {
			return cmp.Or(cmp.Compare(b.Value, a.Value), cmp.Compare(a.Task, b.Task))
		})
	}
	return gains
}

// price subtracts the opportunity cost: with k tasks left on the account, this
// task displaces the k-th largest gain, or nothing when fewer tasks compete.
func (r *Row) price(gains []Gain) {
	switch {
	case r.Quanta != nil && *r.Quanta <= 0:
		r.Reason = "account has no task left"
		return
	case r.DeliveriesPerHour == nil && r.Minutes == nil:
		r.Reason = "no measured work time in this class"
		return
	case r.DeliveriesPerHour == nil:
		r.Reason = "gamma needs a cost, and the cost is unavailable"
		return
	case r.Quanta == nil:
		r.Reason = "account quota unknown; ranked by deliveries_per_hr after priced rows"
		return
	}
	k, cost := *r.Quanta, 0.0
	r.Reason = fmt.Sprintf("k=%d, %d competing: spare capacity", k, len(gains))
	if len(gains) >= k {
		cost = gains[k-1].Value
		r.Reason = fmt.Sprintf("k=%d, %d competing: displaces %s", k, len(gains), gains[k-1].Task)
	}
	net := *r.DeliveriesPerHour - cost
	r.OpportunityCost, r.NetScore = &cost, &net
}

const (
	tierPriced = iota
	tierUnpriced
	tierUnscored
	tierExhausted
)

func (r Row) tier() int {
	switch {
	case r.NetScore != nil:
		return tierPriced
	case r.Quanta != nil && *r.Quanta <= 0:
		return tierExhausted
	case r.DeliveriesPerHour != nil:
		return tierUnpriced
	}
	return tierUnscored
}

func (r Row) score() float64 {
	switch {
	case r.NetScore != nil:
		return *r.NetScore
	case r.DeliveriesPerHour != nil:
		return *r.DeliveriesPerHour
	}
	return 0
}
