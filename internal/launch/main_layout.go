package launch

import (
	"fmt"
	"strings"
)

// TerminalSize is one terminal's PTY size in cells.
type TerminalSize struct {
	Row, Col uint16
}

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

// MainSizes is the realized main layout in terminal rows and columns, with
// lower seats grouped by their visual row.
type MainSizes struct {
	TopRows    uint16
	TopCols    uint16
	RowHeights []uint16
	SeatCols   []uint16
}

// measureMainSizes reads each owned terminal's PTY size in declaration order
// and groups the lower seats by row. firstRow is the planner's first lower row
// length. A row's seats must agree on height.
func measureMainSizes(sizes []TerminalSize, firstRow int) (MainSizes, error) {
	if len(sizes) == 0 || sizes[0].Row == 0 || sizes[0].Col == 0 {
		return MainSizes{}, fmt.Errorf("lead terminal has no PTY size")
	}
	out := MainSizes{TopRows: sizes[0].Row, TopCols: sizes[0].Col}
	for i, size := range sizes[1:] {
		if size.Row == 0 || size.Col == 0 {
			return MainSizes{}, fmt.Errorf("terminal %d has no PTY size", i+1)
		}
		out.SeatCols = append(out.SeatCols, size.Col)
		var row int
		if i < firstRow {
			row = 0
		} else {
			row = 1
		}
		if len(out.RowHeights) == row {
			out.RowHeights = append(out.RowHeights, size.Row)
		}
	}
	return out, nil
}

// MainRowsForResize returns the top pane's terminal rows, or zero when the
// lower seats do not have more than half the window height.
func (s MainSizes) MainRowsForResize() uint16 {
	lower := uint16(0)
	for _, height := range s.RowHeights {
		lower += height
	}
	total := s.TopRows + lower
	if total == 0 || s.TopRows*2 >= total {
		return 0
	}
	return total / 2
}

// Format reports the realized pane geometry for an operator summary.
func (s MainSizes) Format() string {
	parts := []string{fmt.Sprintf("lead %d rows x %d cols", s.TopRows, s.TopCols)}
	for i, cols := range s.SeatCols {
		parts = append(parts, fmt.Sprintf("seat%d %d cols", i+2, cols))
	}
	return strings.Join(parts, "; ")
}

// resizeMainTop sets the top pane's rows through its PTY.
func resizeMainTop(id string, rows uint16, resize func(id string, size TerminalSize) error) error {
	return resize(id, TerminalSize{Row: rows})
}
