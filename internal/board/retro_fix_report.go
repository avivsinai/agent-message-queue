package board

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// RetroFixReport derives status from stored messages. It never changes the
// task, its owner, or the published snapshot.
type RetroFixReport struct {
	Key      string
	ID       string
	Owner    string
	Baseline RetroFixBaseline
	Status   string
	Value    *float64
	Code     string
	Open     bool
	Closed   bool
	Problem  string
}

func (f RetroFixBaseline) meets(value float64) bool {
	if f.Metric.lowerIsBetter() {
		return value <= f.Target
	}
	return value >= f.Target
}

// RetroFixReports reads the same thread reduction used by retro. Results come
// from the board's own metric, never from the closer's message body.
func (s Snapshot) RetroFixReports(since, until time.Time, cfg Config, now time.Time) []RetroFixReport {
	var reports []RetroFixReport
	seen := map[string]bool{}
	namespaces := s.requestNamespaces()
	for _, root := range slices.Sorted(maps.Keys(namespaces)) {
		ns := namespaces[root]
		for _, obligation := range ns.obligations(s, time.Time{}) {
			opener := obligation.Opener
			if opener == nil || opener.Kind != "todo" || !slices.Contains(opener.Labels, RetroFixEvent) || seen[opener.ID] {
				continue
			}
			seen[opener.ID] = true
			fix, err := ParseRetroFix(opener.Context)
			if err != nil {
				reports = append(reports, RetroFixReport{Key: ns.keys[opener.ID], ID: opener.ID, Status: "unknown",
					Code: "invalid_metadata", Problem: err.Error(), Closed: obligation.Closed})
				continue
			}
			if len(opener.To) != 1 {
				reports = append(reports, RetroFixReport{Key: ns.keys[opener.ID], ID: opener.ID, Baseline: fix, Open: obligation.Open(), Closed: obligation.Closed,
					Status: "unknown", Code: "invalid_metadata", Problem: "retro-fix must have one owner"})
				continue
			}
			report := RetroFixReport{Key: ns.keys[opener.ID], ID: opener.ID, Owner: opener.To[0], Baseline: fix,
				Open: obligation.Open(), Closed: obligation.Closed}
			observed, err := s.VerifyRetroFix(fix, cfg, now)
			if err != nil {
				report.Problem = err.Error()
				report.Code = "invalid_metadata"
				report.Status = "unknown"
			} else {
				report.Status = outcomeStatus(observed)
				report.Code = observed.UnknownCode
				if observed.UnknownCode == "" {
					value := observed.Value
					report.Value = &value
				}
			}
			if obligation.Closed {
				if obligation.ClosedBy != nil {
					closedAt := obligation.ClosedBy.RawTime
					if (!since.IsZero() && closedAt.Before(since)) || (!until.IsZero() && !closedAt.Before(until)) {
						continue
					}
				}
				if status, code := retroFixCloseStatus(opener, obligation.ClosedBy); code != "" {
					report.Status, report.Code, report.Value = status, code, nil
				}
			} else if obligation.Expired {
				continue
			}
			reports = append(reports, report)
		}
	}
	slices.SortFunc(reports, func(a, b RetroFixReport) int { return strings.Compare(a.Key, b.Key) })
	return reports
}

func retroFixCloseStatus(opener, closer *thread.Entry) (string, string) {
	if closer == nil || closer.From != opener.To[0] {
		return "unknown", "closed_by_other"
	}
	return "", ""
}

func outcomeStatus(observed RetroFixObservation) string {
	if observed.UnknownCode != "" {
		return "unknown"
	}
	if observed.Verified {
		return "verified"
	}
	return "not yet"
}

// WriteRetroFixReports prints only the ordinary task identity and evidence.
// It does not print a guessed per-item cost or automatically close a task.
func WriteRetroFixReports(w io.Writer, reports []RetroFixReport) error {
	if len(reports) == 0 {
		return nil
	}
	if _, err := fmt.Fprintln(w, "\nFix follow-through:"); err != nil {
		return err
	}
	for _, report := range reports {
		if report.Key == "" {
			continue
		}
		value := "pending"
		if report.Value != nil {
			value = fmt.Sprintf("%v", *report.Value)
		}
		seat := ""
		if report.Baseline.Seat != "" {
			seat = " seat=" + report.Baseline.Seat
		}
		baseline, target := "unknown", "unknown"
		if report.Baseline.Event != "" {
			baseline, target = fmt.Sprintf("%v", report.Baseline.Baseline), FormatRetroFixTarget(report.Baseline)
		}
		if _, err := fmt.Fprintf(w, "- %s owner=%s metric=%s%s status=%s baseline=%s -> %s (target %s)\n",
			report.Key, report.Owner, report.Baseline.Metric, seat, report.Status, baseline, value, target); err != nil {
			return err
		}
		if report.Code != "" || report.Problem != "" {
			if _, err := fmt.Fprintf(w, "  evidence: %s %s\n", report.Code, report.Problem); err != nil {
				return err
			}
		}
	}
	return nil
}
