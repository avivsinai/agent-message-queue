package wip

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// FormatDuration formats d concisely for operator-facing refusal and board lines.
func FormatDuration(d time.Duration) string {
	if d <= 0 {
		return "0s"
	}
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Round(time.Second)/time.Second))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int(d.Round(time.Minute)/time.Minute))
	}
	hours := int(d / time.Hour)
	mins := int((d % time.Hour).Round(time.Minute) / time.Minute)
	if mins == 60 {
		hours++
		mins = 0
	}
	if mins == 0 {
		return fmt.Sprintf("%dh", hours)
	}
	return fmt.Sprintf("%dh%dm", hours, mins)
}

// FormatRefusal renders a hand-verifiable refusal message containing:
//   - blocking scope and current vs learned target (active=X target=Y)
//   - bottleneck signal name and raw numbers (wait, baseline, pressure)
//   - counted task IDs
//   - suggested drain action or seat with the most headroom
//   - explicit override hint (--force-wip "<reason>")
func FormatRefusal(v Verdict, d Decision) string {
	var parts []string

	scope := v.BlockingScope
	if scope == "" {
		scope = "board"
	}
	parts = append(parts, fmt.Sprintf("WIP hold (%s active=%d target=%d profile=%s)",
		scope, v.Active, v.Target, d.Profile.Normalized()))

	if v.Bottleneck.Signal != SignalNone {
		if v.Bottleneck.Detail != "" {
			parts = append(parts, "bottleneck="+v.Bottleneck.Detail)
		} else {
			parts = append(parts, fmt.Sprintf("bottleneck=%s", v.Bottleneck.Signal))
		}
		if v.Bottleneck.Observed > 0 || v.Bottleneck.Baseline > 0 {
			parts = append(parts, fmt.Sprintf("wait=%s baseline=%s", FormatDuration(v.Bottleneck.Observed), FormatDuration(v.Bottleneck.Baseline)))
		}
		parts = append(parts, fmt.Sprintf("pressure=%.2f", v.Bottleneck.Pressure))
	} else {
		pressure := d.Board.X
		if strings.HasPrefix(scope, "seat:") {
			if sc, ok := d.Seats[strings.TrimPrefix(scope, "seat:")]; ok {
				pressure = sc.X
			}
		}
		parts = append(parts, fmt.Sprintf("bottleneck=at_target pressure=%.2f", pressure))
	}

	if len(v.CountedTaskIDs) > 0 {
		parts = append(parts, "counted="+strings.Join(v.CountedTaskIDs, ", "))
	}

	if v.SuggestedSeat != "" {
		parts = append(parts, fmt.Sprintf("seat with most headroom: %s (%d open)", v.SuggestedSeat, v.SuggestedSeatSlots))
	}
	if v.SuggestedDrain != "" {
		parts = append(parts, "next: "+v.SuggestedDrain)
	}
	parts = append(parts, `override: --force-wip "<reason>"`)

	return strings.Join(parts, " · ")
}

// FormatBoardLine renders the concise single-line WIP summary for amq-board
// and `amq-board check`.
func FormatBoardLine(d Decision) string {
	prof := d.Profile.Normalized()
	b := d.Board

	var statusBits []string
	statusBits = append(statusBits, string(prof))
	switch b.Phase {
	case PhaseOpen, PhaseStartup:
		if b.Headroom > 0 {
			statusBits = append(statusBits, fmt.Sprintf("%s +%d", b.Phase, b.Headroom))
		} else {
			statusBits = append(statusBits, string(b.Phase))
		}
	default:
		statusBits = append(statusBits, string(b.Phase))
	}

	statusBits = append(statusBits, fmt.Sprintf("pressure=%.2f", b.X))

	if b.Bottleneck.Signal != SignalNone && b.Bottleneck.Detail != "" {
		statusBits = append(statusBits, "bottleneck: "+b.Bottleneck.Detail)
	} else {
		statusBits = append(statusBits, "bottleneck: none")
	}

	// Surface review_wait wait/baseline numbers when active and not already in bottleneck.
	if b.Bottleneck.Signal != SignalReviewWait {
		for _, sig := range b.Signals {
			if sig.Signal == SignalReviewWait && sig.Active {
				statusBits = append(statusBits, fmt.Sprintf("review_wait %s vs %s", FormatDuration(sig.Observed), FormatDuration(sig.Baseline)))
				break
			}
		}
	}

	// Highlight any seat-level bottlenecks (e.g. stale_work overcommit).
	seatNames := sortedKeys(d.Seats)
	for _, name := range seatNames {
		sc := d.Seats[name]
		if sc.Bottleneck.Signal != SignalNone && sc.Bottleneck.Detail != "" {
			statusBits = append(statusBits, fmt.Sprintf("%s %s", name, sc.Bottleneck.Detail))
		}
	}

	line := fmt.Sprintf("WIP %d / target %d (%s)", b.Active, b.Target, strings.Join(statusBits, " · "))

	if len(d.Uncounted) > 0 {
		total := 0
		keys := make([]string, 0, len(d.Uncounted))
		for k, n := range d.Uncounted {
			if n > 0 {
				total += n
				keys = append(keys, k)
			}
		}
		if total > 0 {
			sort.Strings(keys)
			breakdown := make([]string, 0, len(keys))
			for _, k := range keys {
				breakdown = append(breakdown, fmt.Sprintf("%d %s", d.Uncounted[k], k))
			}
			line += fmt.Sprintf(" · not counted %d: %s", total, strings.Join(breakdown, ", "))
		}
	}

	if d.IdleSlots > 0 {
		line += fmt.Sprintf(" · idle slots %d (ready queue empty)", d.IdleSlots)
	}

	return line
}
