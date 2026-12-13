package launch

import (
	"context"
	"fmt"
	"log"
	"math"
	"strconv"
	"time"
)

const (
	ghosttyResizeProbePoints        = 100
	ghosttyColumnQuantizationMargin = 0.75
	ghosttySettleTimeout            = 2 * time.Second
	ghosttySettlePoll               = 50 * time.Millisecond
	ghosttySettlePollCount          = int(ghosttySettleTimeout / ghosttySettlePoll)
)

// SHORTCUT: measure through ttys because Ghostty's AppleScript has no pane
// size. Ceiling: one column per divider and at most three moves per divider;
// upgrade to one resize when Ghostty exposes a split ratio or pane size.
// Equalize the fresh window once, then move only the lead divider. Its outer
// move scales the equal consultant subtree proportionally.
func (b *GhosttyBackend) layoutGhosttyConsultants(windowID string, layout Placement, ids []string) (err error) {
	adjustment := dividerAdjustment{}
	consultants := layout.ConsultantCount()
	if consultants < 1 || len(ids) < consultants+1 {
		return fmt.Errorf("consultant placement does not fit returned terminal IDs")
	}
	ctx, cancel := context.WithTimeout(context.Background(), backendCreateTimeout)
	defer cancel()
	defer func() {
		if err == nil || !adjustment.changed {
			return
		}
		recoveryCtx, recoveryCancel := context.WithTimeout(context.Background(), backendCreateTimeout)
		defer recoveryCancel()
		call := append([]string{"main-layout"}, ids...)
		if _, recoveryErr := b.run(recoveryCtx, call...); recoveryErr != nil {
			err = fmt.Errorf("%w; equalize after geometry failure: %v", err, recoveryErr)
		}
	}()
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
	adjustment, err = b.measureGhosttyDividerAdjustment(ctx, top[0], ttys[0], current, math.Round(0.7*float64(totalColumns)))
	if err != nil {
		return fmt.Errorf("adjust lead divider: %w", err)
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
	logf := b.logf
	if logf == nil {
		logf = log.Printf
	}
	logf("ghostty consultant layout applied: window %s; resize moves %d; measured columns %v; window columns %d", windowID, adjustment.moves, final, totalColumns)
	return nil
}

type dividerAdjustment struct {
	moves   int
	changed bool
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
	previous, action := initial, probe
	stalled := false
	for corrections := 0; corrections < 2; corrections++ {
		cols, err := b.settledGhosttyColumns(ctx, tty, previous)
		if err != nil {
			state.changed = true // the accepted resize may already be visible
			return state, err
		}
		observed := cols - previous
		if observed != 0 {
			state.changed = true
		}
		if math.Abs(float64(cols)-target) < 1 {
			return state, nil
		}
		if observed == 0 {
			if action <= -ghosttyResizeProbePoints || action >= ghosttyResizeProbePoints {
				return state, fmt.Errorf("resize did not change terminal columns")
			}
			if state.moves > 1 {
				stalled = true
				break
			}
			// A small probe can quantize to zero columns. Try the larger probe
			// before declaring a stall; this consumes the second of three moves.
			step := ghosttyResizeProbePoints
			if action < 0 {
				step = -step
			}
			if err := b.resizeGhosttySplit(ctx, id, step); err != nil {
				return state, err
			}
			state.moves++
			previous, action = cols, step
			continue
		}
		// Quantization and clamps make the points-to-columns ratio local.
		// Correct from the last observed movement, never cumulative movement.
		// Two integer endpoint readings can misstate that movement by almost
		// one column; leave a margin without reducing a one-column observation.
		measured := float64(observed)
		if math.Abs(measured) > 1 {
			measured -= math.Copysign(ghosttyColumnQuantizationMargin, measured)
		}
		step := int(math.Round((target - float64(cols)) * float64(action) / measured))
		if step == 0 {
			return state, fmt.Errorf("local resize ratio cannot reach target %.2f from %d", target, cols)
		}
		if err := b.resizeGhosttySplit(ctx, id, step); err != nil {
			return state, err
		}
		state.moves++
		previous, action = cols, step
	}
	unlike := previous
	if stalled {
		unlike = 0 // the stall was already awaited; preserve the one-column boundary
	}
	cols, err := b.settledGhosttyColumns(ctx, tty, unlike)
	if err != nil {
		state.changed = true // the last accepted resize may already be visible
		return state, err
	}
	if cols != previous {
		state.changed = true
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

func (b *GhosttyBackend) ghosttyColumnsForLog(ids []string) []string {
	ctx, cancel := context.WithTimeout(context.Background(), ghosttySettleTimeout)
	defer cancel()
	columns := make([]string, len(ids))
	for i, id := range ids {
		columns[i] = "?"
		tty, err := b.run(ctx, "terminal-tty", id)
		if err != nil {
			continue
		}
		cols, err := b.ttyColumns(tty)
		if err == nil {
			columns[i] = strconv.Itoa(cols)
		}
	}
	return columns
}

func (b *GhosttyBackend) settledGhosttyColumns(ctx context.Context, tty string, unlike int) (int, error) {
	last := -1
	var lastErr error
	for poll := 0; ; poll++ {
		cols, err := b.ttyColumns(tty)
		if err == nil && cols > 0 && cols != unlike && cols == last {
			return cols, nil
		}
		if err != nil {
			lastErr = err
		} else if cols <= 0 {
			lastErr = fmt.Errorf("tty returned %d columns", cols)
		}
		unchanged := err == nil && cols > 0 && cols == last
		last = cols
		if poll == ghosttySettlePollCount {
			if unchanged && cols == unlike {
				return cols, nil
			}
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
