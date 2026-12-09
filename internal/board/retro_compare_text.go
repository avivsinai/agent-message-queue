package board

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
)

// WriteRetroComparison renders two cohorts and the explicit changes between
// them. It intentionally does not produce an overall health or quality score.
func (s Snapshot) WriteRetroComparison(w io.Writer, comparison RetroComparison, period string) error {
	var b strings.Builder
	b.WriteString("Retro compare (current - previous): select opening times in [since, until).\n")
	b.WriteString("Later replies and closures stay with the opening window.\n")
	if err := s.writeRetroWindow(&b, "Current", comparison.Current, period); err != nil {
		return err
	}
	if err := s.writeRetroWindow(&b, "Previous", comparison.Previous, period); err != nil {
		return err
	}
	b.WriteString("\nDeltas (current - previous; time median / max):\n")
	if comparison.Seats == nil {
		b.WriteString("Changes: unknown; a window has incomplete history.\n")
	} else if len(comparison.Seats) == 0 {
		b.WriteString("Changes: no seat rows in either complete window.\n")
	} else {
		tw := tabwriter.NewWriter(&b, 0, 4, 2, ' ', 0)
		if _, err := fmt.Fprintln(tw, "seat\tpresence\trequests delta\topen delta\tfirst reply delta\tdone delta\tfollow-ups delta\trework total/max delta"); err != nil {
			return err
		}
		for _, row := range comparison.Seats {
			name := retroSeatLabel(row.Session, row.Handle, row.Human)
			if _, err := fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s / %s\t%s / %s\t%s\t%s / %s\n",
				name, row.Presence, retroCountDelta(row.Deltas["requests"]), retroCountDelta(row.Deltas["open"]),
				retroSecondsDelta(row.Deltas["first_reply_median_seconds"]), retroSecondsDelta(row.Deltas["first_reply_max_seconds"]),
				retroSecondsDelta(row.Deltas["done_median_seconds"]), retroSecondsDelta(row.Deltas["done_max_seconds"]),
				retroCountDelta(row.Deltas["follow_ups"]), retroCountDelta(row.Deltas["rework_rounds"]), retroCountDelta(row.Deltas["rework_rounds_max"])); err != nil {
				return err
			}
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	_, err := w.Write([]byte(b.String()))
	return err
}

func (s Snapshot) writeRetroWindow(b *strings.Builder, label string, window RetroWindow, period string) error {
	fmt.Fprintf(b, "\n%s window [%s, %s) (%s):\n", label, window.Since.UTC().Format(time.RFC3339Nano), window.Until.UTC().Format(time.RFC3339Nano), period)
	if window.UnknownCode != "" || window.Retro == nil {
		code := window.UnknownCode
		if code == "" {
			code = "history_unavailable"
		}
		fmt.Fprintf(b, "unknown (%s): %s\n", code, retroUnknownReason(code, window.Until))
		return nil
	}
	return s.WriteRetroText(b, *window.Retro, period)
}

func retroUnknownReason(code string, until time.Time) string {
	switch code {
	case "history_unavailable":
		return "request history is not available in this publication"
	case "history_incomplete":
		return "request-history coverage is incomplete"
	case "history_pruned":
		return "request-history coverage includes pruned messages"
	case "history_baseline_unknown":
		return "the first complete request-history baseline is not recorded"
	case "history_before_baseline":
		return "the window starts before the first complete request-history baseline"
	case "invalid_window":
		return fmt.Sprintf("a positive comparison window must end at %s", until.UTC().Format(time.RFC3339Nano))
	default:
		return "request-history coverage is unknown"
	}
}

func retroCountDelta(value *float64) string {
	if value == nil {
		return "-"
	}
	if *value == 0 {
		return "0"
	}
	return retroSignedNumber(*value)
}

func retroSecondsDelta(value *float64) string {
	if value == nil {
		return "-"
	}
	duration := *value
	if duration == 0 {
		return "0s"
	}
	if duration < 0 {
		return "-" + age(seconds(-duration))
	}
	return "+" + age(seconds(duration))
}

func retroSignedNumber(value float64) string {
	text := strconv.FormatFloat(value, 'f', -1, 64)
	if value > 0 {
		return "+" + text
	}
	return text
}
