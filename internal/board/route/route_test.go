package route

import (
	"fmt"
	"math"
	"math/rand"
	"testing"
)

func near(t *testing.T, name string, got *float64, want float64) {
	t.Helper()
	if got == nil || math.Abs(*got-want) > 1e-9 {
		t.Fatalf("%s = %v, want %g", name, got, want)
	}
}

func number(value float64) *float64 { return &value }

func outcomes(model string, clean, missed int, minutes float64) []Outcome {
	var out []Outcome
	for i := range clean + missed {
		out = append(out, Outcome{Class: "bug", Model: model, Matured: true, Clean: i < clean, Minutes: &minutes})
	}
	return out
}

func TestEstimateShrinksSmallSamplesTowardTheOtherModels(t *testing.T) {
	others := outcomes("other", 3, 1, 30) // mu = 3/4
	for _, test := range []struct {
		name          string
		outcomes      []Outcome
		clean, n      int
		prior, pHat   float64
		perHour       float64
		classMinutes  bool
		wantNoMinutes bool
	}{
		{name: "no evidence at all", prior: 0.5, pHat: 0.5, wantNoMinutes: true},
		{name: "n=0 is the prior", outcomes: others, prior: 0.75, pHat: 0.75, perHour: 1.5, classMinutes: true},
		{name: "one clean task", outcomes: append(outcomes("m", 1, 0, 60), others...), clean: 1, n: 1, prior: 0.75, pHat: 0.8, perHour: 0.8},
		{name: "one non-delivery", outcomes: append(outcomes("m", 0, 1, 60), others...), n: 1, prior: 0.75, pHat: 0.6, perHour: 0.6},
		{name: "a sole model does not confirm itself", outcomes: outcomes("m", 1, 0, 60), clean: 1, n: 1, prior: 0.5, pHat: 0.6, perHour: 0.6},
		{name: "larger sample", outcomes: append(outcomes("m", 6, 10, 20), others...), clean: 6, n: 16, prior: 0.75, pHat: 0.45, perHour: 1.35},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := Input{Outcomes: test.outcomes}.estimate("bug", "m")
			if got.Clean != test.clean || got.Matured != test.n || got.ClassMinutes != test.classMinutes {
				t.Fatalf("estimate = %+v", got)
			}
			near(t, "mu", &got.Prior, test.prior)
			near(t, "p_hat", &got.PHat, test.pHat)
			if test.wantNoMinutes {
				if got.Minutes != nil || got.DeliveriesPerHour != nil {
					t.Fatalf("unmeasured work time became %+v", got)
				}
				return
			}
			near(t, "deliveries_per_hr", got.DeliveriesPerHour, test.perHour)
		})
	}
}

func TestEstimateLeavesPendingTasksOut(t *testing.T) {
	settled := append(outcomes("m", 2, 1, 30), outcomes("other", 1, 1, 30)...)
	want := Input{Outcomes: settled}.estimate("bug", "m")
	pending := Outcome{Class: "bug", Minutes: number(500), CostUSD: number(9)}
	all := settled
	for _, model := range []string{"m", "m", "other"} {
		pending.Model = model
		all = append(all, pending)
	}
	got := Input{Outcomes: all}.estimate("bug", "m")
	if got.Pending != 2 || got.Matured != want.Matured || got.PHat != want.PHat || *got.Minutes != *want.Minutes {
		t.Fatalf("pending tasks changed the estimate: %+v, want %+v", got, want)
	}
}

func TestEstimateKeepsAnUnavailableCostExplicit(t *testing.T) {
	tasks := outcomes("m", 2, 0, 60) // mu = 0.5, p_hat = 4/6
	tasks[0].CostUSD = number(1)
	partial := Input{Outcomes: tasks}.estimate("bug", "m")
	if !partial.CostUnavailable || partial.CostStatus != "unavailable" || partial.CostUSD != nil || partial.Costed != 1 {
		t.Fatalf("partial cost = %+v", partial)
	}
	near(t, "gamma 0", partial.DeliveriesPerHour, 4.0/6)

	in := Input{Task: Task{ID: "a", Class: "bug"}, Outcomes: tasks, Gamma: 0.1, StartupMinutes: 15, Candidates: []Candidate{{Model: "m", Account: "x"}}, Quanta: map[string]int{"x": 1}}
	row := Rank(in).Rows[0]
	if row.DeliveriesPerHour != nil || row.NetScore != nil || row.Eligible() {
		t.Fatalf("a missing cost was priced: %+v", row)
	}
	tasks[1].CostUSD = number(3)
	row = Rank(in).Rows[0]
	near(t, "cost_usd", row.CostUSD, 2)
	near(t, "deliveries_per_hr", row.DeliveriesPerHour, 60*(4.0/6-0.1*2)/(60+15))
	if row.CostUnavailable || row.CostStatus != "ok" {
		t.Fatalf("complete cost = %+v", row)
	}
}

// grid builds an input whose throughput is values[task][account]. Each task has
// its own class, and all outcomes are clean, so p_hat is 1.
func grid(values [][]float64, quanta []int) Input {
	in := Input{Quanta: map[string]int{}}
	for a, k := range quanta {
		name := fmt.Sprint("account-", a)
		in.Quanta[name] = k
		in.Candidates = append(in.Candidates, Candidate{Model: fmt.Sprint("model-", a), Account: name})
	}
	for i, row := range values {
		task := Task{ID: fmt.Sprint("task-", i), Class: fmt.Sprint("class-", i)}
		if i == 0 {
			in.Task = task
		} else {
			in.Others = append(in.Others, task)
		}
		for a, value := range row {
			in.Outcomes = append(in.Outcomes, Outcome{Class: task.Class, Model: fmt.Sprint("model-", a), Matured: true, Clean: true, Minutes: number(60 / value)})
		}
	}
	return in
}

// best is the largest total throughput of any assignment within the capacity.
func best(values [][]float64, quanta []int) float64 {
	if len(values) == 0 {
		return 0
	}
	total := best(values[1:], quanta)
	for a, value := range values[0] {
		if quanta[a] > 0 {
			quanta[a]--
			total = max(total, value+best(values[1:], quanta))
			quanta[a]++
		}
	}
	return total
}

func TestOpportunityCostMatchesExhaustiveAssignment(t *testing.T) {
	random := rand.New(rand.NewSource(3212))
	for trial := range 400 {
		accounts, others := 2+random.Intn(2), random.Intn(5)
		scarce, k := random.Intn(accounts), 1+random.Intn(4)
		quanta := make([]int, accounts)
		for a := range quanta {
			quanta[a] = others + 1
		}
		quanta[scarce] = k
		values := make([][]float64, others+1)
		for i := range values {
			for range accounts {
				values[i] = append(values[i], float64(1+random.Intn(8)))
			}
		}
		rows := Rank(grid(values, quanta)).Rows
		rest := best(values[1:], quanta)
		for _, row := range rows {
			var a int
			if _, err := fmt.Sscanf(row.Account, "account-%d", &a); err != nil {
				t.Fatal(err)
			}
			quanta[a]--
			displaced := rest - best(values[1:], quanta)
			quanta[a]++
			near(t, fmt.Sprintf("trial %d opportunity cost of %s", trial, row.Account), row.OpportunityCost, displaced)
			near(t, "net score", row.NetScore, values[0][a]-displaced)
		}
		near(t, fmt.Sprintf("trial %d recommendation", trial), rows[0].NetScore, best(values, quanta)-rest)
	}
}

func TestRankSavesTheLastGrantAndOrdersUnknownAccounts(t *testing.T) {
	values := [][]float64{{2.40, 2.25, 1.80, 9, 9}, {3.30, 2.25, 1.80, 1, 9}}
	in := grid(values, []int{1, 9, 9, 9, 0})
	delete(in.Quanta, "account-3")
	rows := Rank(in).Rows
	for i, want := range []string{"account-1", "account-2", "account-0", "account-3", "account-4"} {
		if rows[i].Account != want {
			t.Fatalf("row %d = %+v, want %s", i, rows[i], want)
		}
	}
	for _, row := range rows {
		switch row.Account {
		case "account-0":
			near(t, "opportunity cost", row.OpportunityCost, 1.05)
			near(t, "net score", row.NetScore, 1.35)
		case "account-1":
			near(t, "net score", row.NetScore, 2.25)
		case "account-3":
			if row.OpportunityCost != nil || row.NetScore != nil || !row.Eligible() {
				t.Fatalf("unknown capacity was priced: %+v", row)
			}
		case "account-4":
			if row.NetScore != nil || row.Eligible() {
				t.Fatalf("a used-up account is eligible: %+v", row)
			}
		}
	}
	in.Quanta["account-0"] = 2
	if top := Rank(in).Rows[0]; top.Account != "account-0" || *top.OpportunityCost != 0 {
		t.Fatalf("spare capacity kept a price: %+v", top)
	}
}
