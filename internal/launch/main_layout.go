package launch

// MainSplit says which existing pane is split and which way the new pane goes.
// Parents are ordinal indices in the declared seats, not terminal identities.
type MainSplit struct {
	Parent     int
	Direction  string
	Percentage int
	Full       bool
}

// mainSplitPlan keeps the lead above at most two rows of remaining seats.
// With a consultant, its right split takes 30% of the lead row and the first
// coder split spans the full width below it. Other seats keep the old plan.
func mainSplitPlan(seats int, consultant bool) []MainSplit {
	if !consultant {
		if seats < 2 {
			return nil
		}
		firstRow := seats / 2
		plan := make([]MainSplit, 0, seats-1)
		plan = append(plan, MainSplit{Parent: 0, Direction: "down"})
		for i := 2; i <= firstRow; i++ {
			plan = append(plan, MainSplit{Parent: i - 1, Direction: "right"})
		}
		for i := firstRow + 1; i < seats; i++ {
			plan = append(plan, MainSplit{Parent: i - firstRow, Direction: "down"})
		}
		return plan
	}
	if seats < 2 {
		return nil
	}
	plan := make([]MainSplit, 0, seats-1)
	plan = append(plan, MainSplit{Parent: 0, Direction: "right", Percentage: 30})
	for i := 1; i < seats-1; i++ {
		if i == 1 {
			plan = append(plan, MainSplit{Parent: 0, Direction: "down", Full: true})
			continue
		}
		plan = append(plan, MainSplit{Parent: i, Direction: "right"})
	}
	return plan
}
