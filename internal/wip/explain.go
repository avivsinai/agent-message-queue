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
//   - blocking scope and current vs learned target
//   - bottleneck signal name and raw numbers (when present)
//   - counted task IDs
//   - suggested drain action or seat with the most headroom
func FormatRefusal(v Verdict, d Decision) string {
	var parts []string

	scope := v.BlockingScope
	if scope == "" {
		scope = "board"
	}
	parts = append(parts, fmt.Sprintf("WIP hold (%s %d/%d, profile=%s)",
		scope, v.Active, v.Target, d.Profile.Normalized()))

	if v.Bottleneck.Signal != SignalNone && v.Bottleneck.Detail != "" {
		parts = append(parts, "bottleneck: "+v.Bottleneck.Detail)
	} else if v.Bottleneck.Signal != SignalNone {
		parts = append(parts, fmt.Sprintf("bottleneck: %s (x=%.2f)", v.Bottleneck.Signal, v.Bottleneck.Pressure))
	} else {
		parts = append(parts, "bottleneck: at learned capacity")
	}

	if len(v.CountedTaskIDs) > 0 {
		parts = append(parts, "counted: "+strings.Join(v.CountedTaskIDs, ", "))
	}

	if v.SuggestedSeat != "" {
		parts = append(parts, fmt.Sprintf("seat with most headroom: %s (%d open)", v.SuggestedSeat, v.SuggestedSeatSlots))
	}
	if v.SuggestedDrain != "" {
		parts = append(parts, "next: "+v.SuggestedDrain)
	}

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

	if b.Bottleneck.Signal != SignalNone && b.Bottleneck.Detail != "" {
		statusBits = append(statusBits, "bottleneck: "+b.Bottleneck.Detail)
	} else {
		statusBits = append(statusBits, "bottleneck: none")
	}

	// Highlight any seat-level bottlenecks (e.g. quota throttling on one seat).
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
