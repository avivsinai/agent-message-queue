package launch

import "fmt"

// MainSplit says which existing pane is split and which way the new pane goes.
// Parents are ordinal indices in the declared seats, not terminal identities.
type MainSplit struct {
	Parent     int
	Direction  string
	Percentage int
	Length     string
	Full       bool
}

// mainSplitPlan keeps the lead above at most two rows of remaining seats.
// Consultants share 30% of the lead row and the first coder split spans the
// full width below it. Other seats keep the old plan.
func mainSplitPlan(seats int, consultants int) []MainSplit {
	if consultants == 0 {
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
	for i := 1; i < consultants; i++ {
		percentage := (consultants - i) * 100 / (consultants - i + 1)
		plan = append(plan, MainSplit{Parent: i, Direction: "right", Length: fmt.Sprintf("%d%%", percentage)})
	}
	for i := consultants + 1; i < seats; i++ {
		if i == consultants+1 {
			plan = append(plan, MainSplit{Parent: 0, Direction: "down", Full: true})
			continue
		}
		plan = append(plan, MainSplit{Parent: i - 1, Direction: "right"})
	}
	return plan
}
