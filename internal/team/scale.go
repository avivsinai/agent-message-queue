package team

import (
	"fmt"
	"maps"
	"slices"
	"time"
)

const (
	interval      = 60
	cooldown      = 5 * interval
	dwell         = 15 * interval
	confirmations = 2
)

// ScaleInput is one complete observation. Each account vector has one integer
// per applicable budget window, in the same order as the task charges.
type ScaleInput struct {
	Session  string             `json:"session"`
	Subject  string             `json:"subject_digest"`
	Observed time.Time          `json:"observed"`
	Review   *reviewLoad        `json:"review"`
	Headroom map[string][]int64 `json:"headroom"`
	Seats    []worker           `json:"seats"`
	Ready    []readyTask        `json:"ready"`
}

type reviewLoad struct {
	K int32 `json:"k_r"`
	Q int32 `json:"q"`
	P int32 `json:"p"`
}

type worker struct {
	Handle  string `json:"handle"`
	Account string `json:"account"`
	Status  string `json:"status"`
	Free    int    `json:"free"`
	Pinned  bool   `json:"pinned,omitempty"`
	Reserve bool   `json:"reserve,omitempty"`
}

type readyTask struct {
	ID   string             `json:"id"`
	Kind string             `json:"kind"`
	Cost map[string][]int64 `json:"cost"` // compatible handle -> charge
}

type group struct {
	Account  string `json:"account"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Host     string `json:"host"`
}

type target struct {
	group
	Desired int `json:"d_g"`
}

type seatClock struct {
	Parked  bool  `json:"parked"`
	Changed int64 `json:"changed"`
	Surplus int64 `json:"surplus_since"`
	Healthy int   `json:"confirmations"`
}

type scaleState struct {
	Subject  string               `json:"subject_digest"`
	Last     int64                `json:"last"`
	Observed time.Time            `json:"observed"`
	Added    int64                `json:"added"`
	Seats    map[string]seatClock `json:"seats"`
}

type decision struct {
	Handle        string   `json:"handle"`
	Lifecycle     string   `json:"lifecycle"`
	Action        string   `json:"action"`
	Reason        string   `json:"reason"`
	Tasks         []string `json:"tasks,omitempty"`
	Confirmations int      `json:"confirmations"`
	Dwell         int64    `json:"dwell_remaining_s"`
	Idle          int64    `json:"surplus_remaining_s"`
}

type ScalePlan struct {
	Input     ScaleInput         `json:"input"`
	F         int64              `json:"f"`
	Remaining map[string][]int64 `json:"remaining"`
	Groups    []target           `json:"groups"`
	Seats     []decision         `json:"decisions"`
	Wait      int64              `json:"interval_remaining_s"`
	Cooldown  int64              `json:"cooldown_remaining_s"`
}

// allocate visits all existing parallel capacity before considering another
// seat. A cold seat receives just one task, regardless of its warm capacity.
func allocate(in ScaleInput, state scaleState, p *ScalePlan) []int {
	slots := make([]int, len(in.Seats))
	tiers := make([]int, len(slots))
	for i, s := range in.Seats {
		switch s.Status {
		case "idle", "busy":
			slots[i] = s.Free
		default:
			continue
		}
		if state.Seats[s.Handle].Parked {
			slots[i] = 0
			if s.Status == "idle" && s.Free > 0 {
				slots[i], tiers[i] = 1, 2
				if s.Reserve {
					tiers[i] = 3
				}
			}
		} else if s.Status == "idle" {
			tiers[i] = 1
		}
	}
	used := map[string]bool{}
	var selected []int
	for _, build := range []bool{false, true} {
		for tier := 0; tier <= 3; tier++ {
			for _, task := range in.Ready {
				if used[task.ID] || (task.Kind == "build") != build || (tier >= 2 && int64(len(selected)) >= p.F) {
					continue
				}
				for i, s := range in.Seats {
					cost := task.Cost[s.Handle]
					if tiers[i] != tier || slots[i] == 0 || len(cost) == 0 {
						continue
					}
					budget := p.Remaining[s.Account]
					if !funded(budget, cost) {
						continue
					}
					for j, n := range cost {
						budget[j] -= n
					}
					slots[i]--
					used[task.ID] = true
					p.Seats[i].Tasks = append(p.Seats[i].Tasks, task.ID)
					if tier >= 2 {
						selected = append(selected, i)
					}
					break
				}
			}
		}
	}
	return selected
}

func funded(budget, cost []int64) bool {
	for j, n := range cost {
		if n > budget[j] {
			return false
		}
	}
	return true
}

// planScale never mutates its observations or the prior checkpoint. Only
// applying a fresh observation advances the consecutive-sample clocks.
func planScale(in ScaleInput, groups []group, old scaleState, now int64) (ScalePlan, scaleState) {
	p := ScalePlan{
		Input:     in,
		F:         max(0, int64(max(2, in.Review.K))-int64(in.Review.Q)-int64(in.Review.P)),
		Remaining: maps.Clone(in.Headroom),
		Seats:     make([]decision, len(in.Seats)),
		Wait:      max(0, old.Last+interval-now),
		Cooldown:  max(0, old.Added+cooldown-now),
	}
	for k, v := range p.Remaining {
		p.Remaining[k] = slices.Clone(v)
	}
	order := allocate(in, old, &p)
	next := scaleState{Subject: in.Subject, Last: now, Observed: in.Observed, Added: old.Added, Seats: map[string]seatClock{}}
	indexes := map[group]int{}
	for i, s := range in.Seats {
		d := &p.Seats[i]
		c := old.Seats[s.Handle]
		if c.Changed == 0 {
			c.Changed = now
		}
		if now-old.Last >= 2*interval || in.Observed.Sub(old.Observed) >= 2*interval*time.Second {
			c.Healthy, c.Surplus = 0, 0
		}
		wanted := len(d.Tasks) > 0
		g := groups[i]
		j, ok := indexes[g]
		if !ok {
			j = len(p.Groups)
			indexes[g] = j
			p.Groups = append(p.Groups, target{group: g})
		}
		if s.Pinned || s.Status == "busy" || s.Status == "starting" || wanted {
			p.Groups[j].Desired++
		}
		d.Handle, d.Action, d.Lifecycle = s.Handle, "hold", "enabled"
		if c.Parked {
			d.Lifecycle = "parked"
			if s.Status == "idle" {
				d.Lifecycle = "drained"
			}
			if s.Status == "exited" {
				d.Lifecycle = "retired"
			}
		}
		d.Dwell = max(0, c.Changed+dwell-now)
		d.Idle = dwell
		if !c.Parked && !wanted && !s.Pinned && s.Status == "idle" {
			if c.Surplus == 0 {
				c.Surplus = now
			}
			d.Idle = max(0, c.Surplus+dwell-now)
		} else {
			c.Surplus = 0
		}
		if p.Wait == 0 && c.Parked && wanted {
			c.Healthy = min(confirmations, c.Healthy+1)
		} else if p.Wait == 0 {
			c.Healthy = 0
		}
		d.Confirmations = c.Healthy
		switch {
		case p.Wait > 0:
			d.Reason = "plan interval"
		case s.Status == "busy" && c.Parked:
			d.Action, d.Reason = "drain", "existing work"
		case s.Status != "idle":
			d.Reason = s.Status
		case c.Parked && wanted:
			d.Reason = "activation limit"
		case c.Parked:
			d.Reason = "no funded selection"
		case s.Pinned:
			d.Reason = "pinned"
		case wanted:
			d.Reason = "selected"
		case d.Dwell+d.Idle > 0:
			d.Reason = "dwell or surplus"
		default:
			d.Action, d.Reason = "park", "idle surplus"
			c = seatClock{Parked: true, Changed: now}
		}
		next.Seats[s.Handle] = c
	}
	if p.Wait > 0 {
		return p, old
	}
	for _, i := range order {
		d := &p.Seats[i]
		if d.Confirmations < confirmations {
			d.Reason = "need 2 confirmations"
			continue
		}
		if d.Dwell > 0 || p.Cooldown > 0 {
			d.Reason = "dwell or cooldown"
			continue
		}
		d.Action, d.Reason = "activate", "funded demand"
		next.Seats[d.Handle] = seatClock{Changed: now}
		next.Added = now
		break
	}
	return p, next
}

func (in ScaleInput) validate(record Record, host string, bound map[string]bool) ([]group, error) {
	if record.State != "open" || record.origin() != OriginLaunched || in.Subject == "" || in.Subject != record.SubjectDigest || in.Session != record.Session {
		return nil, fmt.Errorf("requires open launched team %q with subject %q, got %q", record.Session, record.SubjectDigest, in.Subject)
	}
	r := in.Review
	if r == nil || r.K < 0 || r.Q < 0 || r.P < 0 || in.Ready == nil || len(in.Ready) > 256 || len(in.Seats) == 0 || len(in.Seats) > 128 {
		return nil, fmt.Errorf("need nonnegative review load, 1..128 seats (%d) and explicit 0..256 ready tasks (%d)", len(in.Seats), len(in.Ready))
	}
	for _, account := range slices.Sorted(maps.Keys(in.Headroom)) {
		if !plainText(account, true) || len(in.Headroom[account]) == 0 || slices.Min(in.Headroom[account]) < 0 {
			return nil, fmt.Errorf("invalid account %q headroom %v", account, in.Headroom[account])
		}
	}
	coders := map[string]Seat{}
	for _, s := range record.Coders {
		if s.Role == "" {
			coders[s.Handle] = s
		}
	}
	accounts := map[string]string{}
	var groups []group
	for _, s := range in.Seats {
		seat, ok := coders[s.Handle]
		if !ok || !bound[s.Handle] || accounts[s.Handle] != "" {
			return nil, fmt.Errorf("%q requires one distinct approved bound coder", s.Handle)
		}
		h := in.Headroom[s.Account]
		if len(h) == 0 || s.Free < 0 {
			return nil, fmt.Errorf("%q invalid account %q headroom %v free %d", s.Handle, s.Account, h, s.Free)
		}
		switch s.Status {
		case "idle", "busy", "starting", "dirty", "unmerged", "exited":
		default:
			return nil, fmt.Errorf("%q unknown status %q", s.Handle, s.Status)
		}
		accounts[s.Handle] = s.Account
		groups = append(groups, group{s.Account, seat.Program, seat.Model, host})
	}
	for _, t := range in.Ready {
		if t.Cost == nil || !plainText(t.ID, true) || !slices.Contains([]string{"build", "review", "fix", "unblock"}, t.Kind) {
			return nil, fmt.Errorf("invalid task %q kind %q", t.ID, t.Kind)
		}
		for _, handle := range slices.Sorted(maps.Keys(t.Cost)) {
			cost := t.Cost[handle]
			h := in.Headroom[accounts[handle]]
			if accounts[handle] == "" || len(cost) != len(h) || slices.Min(cost) <= 0 {
				return nil, fmt.Errorf("%q for %q requires positive charges across %d windows, got %v", t.ID, handle, len(h), cost)
			}
		}
	}
	return groups, nil
}
