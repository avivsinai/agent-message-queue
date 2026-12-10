package launch

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"time"
)

const (
	ghosttyResizeProbePoints = 100
	ghosttySettleTimeout     = 2 * time.Second
	ghosttySettlePoll        = 50 * time.Millisecond
)

// SHORTCUT: measure through ttys because Ghostty's AppleScript has no pane
// size. Ceiling: one column per divider and at most three moves per divider;
// upgrade to one resize when Ghostty exposes a split ratio or pane size.
// Equalize the fresh window once, then move only the lead divider. Its outer
// move scales the equal consultant subtree proportionally.
func (b *GhosttyBackend) layoutGhosttyConsultants(layout Placement, ids []string) error {
	consultants := layout.ConsultantCount()
	if consultants < 1 || len(ids) < consultants+1 {
		return fmt.Errorf("consultant placement does not fit returned terminal IDs")
	}
	ctx, cancel := context.WithTimeout(context.Background(), backendCreateTimeout)
	defer cancel()
	call := append([]string{"main-layout"}, ids...)
	if _, err := b.run(ctx, call...); err != nil {
		return fmt.Errorf("equalize fresh Ghostty layout: %w", err)
	}
	top := ids[:consultants+1]
	ttys := make([]string, len(top))
	totalColumns := 0
	for i, id := range top {
		inspectCtx, inspectCancel := b.inspectCallContext()
		tty, err := b.run(inspectCtx, "terminal-tty", id)
		inspectCancel()
		if err != nil {
			return fmt.Errorf("read terminal tty: %w", err)
		}
		ttys[i] = tty
		cols, err := b.settledGhosttyColumns(ctx, tty, 0)
		if err != nil {
			return fmt.Errorf("read terminal columns: %w", err)
		}
		totalColumns += cols
	}
	if err := validateConsultantWidth(totalColumns, consultants); err != nil {
		return err
	}
	current, err := b.settledGhosttyColumns(ctx, ttys[0], 0)
	if err != nil {
		return fmt.Errorf("read lead columns: %w", err)
	}
	leadState, err := b.measureGhosttyDividerAdjustment(ctx, top[0], ttys[0], current, math.Round(0.7*float64(totalColumns)))
	if err != nil {
		return fmt.Errorf("adjust lead divider: %w", err)
	}
	states := make(map[int]dividerAdjustment, consultants)
	for i := 1; i <= consultants; i++ {
		states[i] = dividerAdjustment{scale: leadState.scale}
	}
	final := make([]int, len(top))
	consultantTotal := 0
	for i, tty := range ttys {
		cols, err := b.settledGhosttyColumns(ctx, tty, 0)
		if err != nil {
			return fmt.Errorf("verify terminal columns: %w", err)
		}
		final[i] = cols
		if i > 0 {
			consultantTotal += cols
		}
	}
	for range 2 {
		final, err = b.correctGhosttyConsultantOutlier(ctx, top, ttys, states, final, consultantTotal)
		if err != nil {
			return err
		}
	}
	if math.Abs(float64(final[0])-math.Round(0.7*float64(totalColumns))) > 1 {
		return fmt.Errorf("lead width %d is outside one column of target %.2f", final[0], 0.7*float64(totalColumns))
	}
	minConsultant, maxConsultant := final[1], final[1]
	for i := 1; i < len(final); i++ {
		minConsultant = min(minConsultant, final[i])
		maxConsultant = max(maxConsultant, final[i])
		average := float64(consultantTotal) / float64(consultants)
		if math.Abs(float64(final[i])-average) > 1 {
			return fmt.Errorf("consultant %d width %d is outside one column of average %.2f", i, final[i], average)
		}
	}
	if maxConsultant-minConsultant > 1 {
		return fmt.Errorf("consultant widths differ by %d columns", maxConsultant-minConsultant)
	}
	return nil
}

type dividerAdjustment struct {
	moves int
	scale float64
}

func (b *GhosttyBackend) correctGhosttyConsultantOutlier(ctx context.Context, top, ttys []string, states map[int]dividerAdjustment, final []int, consultantTotal int) ([]int, error) {
	consultants := len(final) - 1
	if consultants < 2 {
		return final, nil
	}
	average := float64(consultantTotal) / float64(consultants)
	worst, worstDelta := 1, 0.0
	for i := 1; i < len(final); i++ {
		if delta := math.Abs(float64(final[i]) - average); delta > worstDelta {
			worst, worstDelta = i, delta
		}
	}
	minimum, maximum := final[1], final[1]
	for _, cols := range final[1:] {
		minimum, maximum = min(minimum, cols), max(maximum, cols)
	}
	if worstDelta <= 1 {
		if maximum-minimum <= 1 {
			return final, nil
		}
		for i := 1; i < len(final); i++ {
			if final[i] == maximum {
				worst = i
				break
			}
		}
	}
	divider := worst
	if divider == consultants {
		divider--
	}
	state := states[divider]
	if state.moves >= 3 || state.scale == 0 {
		return final, nil
	}
	columns := int(math.Ceil(worstDelta - 1))
	if columns < 1 {
		columns = 1
	}
	step := int(math.Round(math.Abs(state.scale) * float64(columns)))
	if step > 1 {
		step--
	}
	low := float64(final[worst]) < average
	if low != (worst < consultants) {
		step = -step
	}
	if err := b.resizeGhosttySplit(ctx, top[divider], step); err != nil {
		return final, fmt.Errorf("correct consultant divider %d: %w", divider, err)
	}
	state.moves++
	states[divider] = state
	for i, tty := range ttys {
		cols, err := b.settledGhosttyColumns(ctx, tty, 0)
		if err != nil {
			return final, fmt.Errorf("verify corrected terminal columns: %w", err)
		}
		final[i] = cols
	}
	return final, nil
}

func (b *GhosttyBackend) measureGhosttyDividerAdjustment(ctx context.Context, id, tty string, initial int, target float64) (dividerAdjustment, error) {
	state := dividerAdjustment{}
	if math.Abs(float64(initial)-target) < 1 {
		return state, nil
	}
	probe := ghosttyResizeProbePoints
	if math.Abs(target-float64(initial)) < 10 {
		probe = 24
	}
	if target < float64(initial) {
		probe = -probe
	}
	if err := b.resizeGhosttySplit(ctx, id, probe); err != nil {
		return state, err
	}
	state.moves++
	moved, previous, action := probe, initial, probe
	for corrections := 0; corrections < 2; corrections++ {
		cols, err := b.settledGhosttyColumns(ctx, tty, previous)
		if err != nil {
			return state, err
		}
		if lastObserved := cols - previous; lastObserved != 0 {
			state.scale = float64(action) / float64(lastObserved)
		}
		if math.Abs(float64(cols)-target) < 1 {
			return state, nil
		}
		observed := cols - initial
		if observed == 0 {
			return state, fmt.Errorf("resize did not change terminal columns")
		}
		step := int(math.Round((target - float64(cols)) * float64(moved) / float64(observed)))
		if delta := math.Abs(target - float64(cols)); delta >= 1 && step != 0 {
			state.scale = math.Abs(float64(step)) / delta
		}
		if err := b.resizeGhosttySplit(ctx, id, step); err != nil {
			return state, err
		}
		state.moves++
		moved += step
		previous, action = cols, step
		if math.Abs(target-float64(cols)) < 2 {
			return state, nil
		}
	}
	cols, err := b.settledGhosttyColumns(ctx, tty, previous)
	if err != nil {
		return state, err
	}
	if math.Abs(float64(cols)-target) > 1 {
		return state, fmt.Errorf("width %d is outside one column of target %.2f", cols, target)
	}
	return state, nil
}

func (b *GhosttyBackend) resizeGhosttySplit(ctx context.Context, id string, points int) error {
	direction := "right"
	if points < 0 {
		points = -points
		direction = "left"
	}
	if points == 0 {
		return nil
	}
	callCtx, cancel := b.createCallContext()
	defer cancel()
	_, err := b.run(callCtx, "resize-split", id, direction, strconv.Itoa(points))
	return err
}

func (b *GhosttyBackend) ghosttyColumnsForLog(ids []string) []int {
	columns := make([]int, len(ids))
	for i, id := range ids {
		ctx, cancel := b.inspectCallContext()
		tty, err := b.run(ctx, "terminal-tty", id)
		cancel()
		if err != nil {
			continue
		}
		cols, err := b.ttyColumns(tty)
		if err == nil {
			columns[i] = cols
		}
	}
	return columns
}

func (b *GhosttyBackend) settledGhosttyColumns(ctx context.Context, tty string, unlike int) (int, error) {
	deadline := time.Now().Add(ghosttySettleTimeout)
	last := -1
	var lastErr error
	for {
		cols, err := b.ttyColumns(tty)
		if err == nil && cols > 0 && cols != unlike && cols == last {
			return cols, nil
		}
		if err != nil {
			lastErr = err
		} else if cols <= 0 {
			lastErr = fmt.Errorf("tty returned %d columns", cols)
		}
		last = cols
		if time.Now().After(deadline) {
			if lastErr != nil {
				return 0, lastErr
			}
			return 0, fmt.Errorf("tty columns did not settle")
		}
		if err := b.doSleep(ctx, ghosttySettlePoll); err != nil {
			return 0, err
		}
	}
}
