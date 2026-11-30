package launch

// MainSplit says which existing pane is split and which way the new pane goes.
// Parents are ordinal indices in the declared seats, not terminal identities.
type MainSplit struct {
	Parent    int
	Direction string
}

// mainSplitPlan keeps the lead above at most two rows of remaining seats.
// Each Ghostty split also yields the child in declaration order.
func mainSplitPlan(seats int) []MainSplit {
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
