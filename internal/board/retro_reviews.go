package board

import (
	"cmp"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// RetroReviewReport contains review cycles from one publication and explicit
// time bounds. A nil Seats slice means history coverage is unknown, not zero.
type RetroReviewReport struct {
	Window ModelsWindow      `json:"window"`
	Seats  []RetroReviewSeat `json:"seats"`
}

// RetroReviewSeat aggregates by exact reviewing seat. The lead model fields
// describe the latest review; they do not partition verdicts by model.
type RetroReviewSeat struct {
	Session             string    `json:"session,omitempty"`
	Handle              string    `json:"handle"`
	LeadModel           string    `json:"lead_model,omitempty"`
	LeadModelStatus     string    `json:"lead_model_status"`
	LeadModelReason     string    `json:"lead_model_reason,omitempty"`
	LeadModelAt         time.Time `json:"lead_model_at"`
	Go                  int       `json:"go"`
	ChangesRequested    int       `json:"changes_requested"`
	Hold                int       `json:"hold"`
	Commits             int       `json:"commits"`
	N                   int       `json:"n"`
	Unknown             int       `json:"unknown"`
	DeclaredUnconfirmed int       `json:"declared_unconfirmed"`
	VerdictConflicts    int       `json:"verdict_conflicts"`
}

// retroReviewCycle is one typed review before repeated-message suppression.
// It never carries worker attribution, message prose, or a repository path.
type retroReviewCycle struct {
	seat       usage.RosterKey
	task       string
	sha        string
	messageID  string
	round      int
	verdict    string
	reviewedAt time.Time
	reviewer   ModelAttribution
}

func retroReviewEvidence(review modelReview, deliveries []modelDelivery) retroReviewCycle {
	cycle := retroReviewCycle{
		seat: review.event.seat, task: review.event.task, messageID: review.event.messageID,
		round: review.event.round, verdict: review.event.verdict,
		reviewedAt: review.event.at, reviewer: review.reviewer,
	}
	if review.cycle.delivery <= 0 || review.cycle.delivery > len(deliveries) {
		return cycle
	}
	candidate := deliveries[review.cycle.delivery-1]
	if candidate.ambiguousSHA || !candidate.event.at.Before(review.event.at) {
		return cycle
	}
	cycle.sha = candidate.event.sha
	return cycle
}

// Empty SHA retains one task/round key; message IDs do not create review cycles.
type retroReviewCycleKey struct {
	session, handle, task, sha string
	round                      int
}

type retroReviewAggregate struct {
	row          RetroReviewSeat
	keys         []retroReviewCycleKey
	commits      map[string]struct{}
	cycles       map[retroReviewCycleKey]string
	firstCreated map[retroReviewCycleKey]time.Time
	conflicts    map[retroReviewCycleKey]bool
	latest       map[retroReviewCycleKey]retroReviewCycle
}

func newRetroReviewAggregate(session, handle string) *retroReviewAggregate {
	return &retroReviewAggregate{
		row: RetroReviewSeat{Session: session, Handle: handle}, commits: map[string]struct{}{},
		cycles: map[retroReviewCycleKey]string{}, firstCreated: map[retroReviewCycleKey]time.Time{},
		conflicts: map[retroReviewCycleKey]bool{},
		latest:    map[retroReviewCycleKey]retroReviewCycle{},
	}
}

func (group *retroReviewAggregate) add(cycle retroReviewCycle) {
	key := retroReviewCycleKey{
		session: cycle.seat.Session, handle: cycle.seat.Handle,
		task: cycle.task, round: cycle.round, sha: cycle.sha,
	}
	if previous, seen := group.cycles[key]; seen {
		if previous != cycle.verdict {
			group.conflicts[key] = true
		}
	} else {
		group.cycles[key] = cycle.verdict
		group.keys = append(group.keys, key)
	}
	if first, seen := group.firstCreated[key]; !seen || cycle.reviewedAt.Before(first) {
		group.firstCreated[key] = cycle.reviewedAt
	}
	last, present := group.latest[key]
	if !present || last.reviewedAt.Before(cycle.reviewedAt) ||
		last.reviewedAt.Equal(cycle.reviewedAt) && last.messageID < cycle.messageID {
		group.latest[key] = cycle
	}
}

// RetroReviewReport projects typed review events from the same snapshot as
// retro. A cycle belongs to [since, until) by its first review timestamp; later
// verdicts stay with that cycle. Earlier deliveries supply exact candidates.
func (s Snapshot) RetroReviewReport(since, until time.Time) (RetroReviewReport, error) {
	history, err := s.ModelHistory(since, until)
	if err != nil {
		return RetroReviewReport{Window: history.Report.Window}, err
	}
	return history.reviewReport(since, until), nil
}

// PublishedMetricsHistory shares one event reduction across review verdicts and
// quality. Unlike the interactive views it never consults live team records,
// the delivery index or a separate usage history.
func (s Snapshot) PublishedMetricsHistory(since, until time.Time, cfg Config) (RetroView, RetroReviewReport, ModelsReport, error) {
	s = s.publicPictureView()
	retro := s.retroRange(since, until, until, cfg)
	h, err := s.modelHistoryEvents(since, until)
	if err != nil {
		return retro, RetroReviewReport{}, ModelsReport{}, err
	}
	h.Tasks, h.Findings, h.reviewCycles = s.projectAttributedEvents(h.events, h.Report.Window, h.Report.Window.Covered, s.publishedAttribution())
	h.attachModelTaskCosts(s)
	h.completeModelReport(h.events)
	return retro, h.reviewReport(since, until), h.Report, s.EvidenceError()
}

func (history ModelHistory) reviewReport(since, until time.Time) RetroReviewReport {
	report := RetroReviewReport{Window: history.Report.Window, Seats: []RetroReviewSeat{}}
	if !history.Report.Window.Covered {
		report.Seats = nil
		return report
	}
	groups := map[usage.RosterKey]*retroReviewAggregate{}
	for _, cycle := range history.reviewCycles {
		group := groups[cycle.seat]
		if group == nil {
			group = newRetroReviewAggregate(cycle.seat.Session, cycle.seat.Handle)
			groups[cycle.seat] = group
		}
		group.add(cycle)
	}
	seats := make([]usage.RosterKey, 0, len(groups))
	for seat := range groups {
		seats = append(seats, seat)
	}
	slices.SortFunc(seats, func(a, b usage.RosterKey) int {
		return cmp.Or(cmp.Compare(a.Session, b.Session), cmp.Compare(a.Handle, b.Handle))
	})
	for _, seat := range seats {
		group := groups[seat]
		slices.SortFunc(group.keys, func(a, b retroReviewCycleKey) int {
			left, right := group.latest[a], group.latest[b]
			return cmp.Or(left.reviewedAt.Compare(right.reviewedAt), cmp.Compare(left.messageID, right.messageID))
		})
		for _, key := range group.keys {
			first := group.firstCreated[key]
			if first.Before(since) || !first.Before(until) {
				continue
			}
			cycle := group.latest[key]
			group.row.N++
			if cycle.sha != "" {
				group.commits[cycle.sha] = struct{}{}
			}
			verdict, conflicted := group.cycles[key], group.conflicts[key]
			switch {
			case conflicted:
				group.row.VerdictConflicts++
			case verdict == "pass":
				group.row.Go++
			case verdict == "fix":
				group.row.ChangesRequested++
			case verdict == "takeover":
				group.row.Hold++
			}
			group.row.LeadModel = cycle.reviewer.Model
			group.row.LeadModelStatus = cycle.reviewer.Status
			group.row.LeadModelReason = cycle.reviewer.Reason
			group.row.LeadModelAt = cycle.reviewedAt
			switch cycle.reviewer.Status {
			case ModelUnknown:
				group.row.Unknown++
			case ModelDeclaredUnconfirmed:
				group.row.DeclaredUnconfirmed++
			}
		}
		if group.row.N == 0 {
			continue
		}
		group.row.Commits = len(group.commits)
		report.Seats = append(report.Seats, group.row)
	}
	return report
}

// WriteRetroReviewText renders the opt-in report without changing default
// retro output. It does not derive a model-quality aggregate from these rows.
func WriteRetroReviewText(w io.Writer, report RetroReviewReport) error {
	var b strings.Builder
	fmt.Fprintf(&b, "\nReview verdicts by seat [%s, %s):\n", report.Window.Since.UTC().Format(time.RFC3339Nano), report.Window.Until.UTC().Format(time.RFC3339Nano))
	if report.Seats == nil {
		code := report.Window.UnknownCode
		if code == "" {
			code = "history_incomplete"
		}
		fmt.Fprintf(&b, "Reviews unknown (%s): %s.\n", code, retroUnknownReason(code, report.Window.Until))
	} else if len(report.Seats) == 0 {
		b.WriteString("No verified review cycles in this window.\n")
	} else {
		tw := tabwriter.NewWriter(&b, 0, 4, 2, ' ', 0)
		if _, err := fmt.Fprintln(tw, "seat\tgo\tchanges_requested\thold\tcommits\tn\tunknown\tdeclared_unconfirmed\tconflicts\tmodel (latest review)"); err != nil {
			return err
		}
		for _, row := range report.Seats {
			seat := retroSeatLabel(row.Session, row.Handle, row.Handle == thread.HumanHandle)
			if _, err := fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%s\n", seat,
				row.Go, row.ChangesRequested, row.Hold, row.Commits, row.N,
				row.Unknown, row.DeclaredUnconfirmed, row.VerdictConflicts, clean(retroReviewModel(row))); err != nil {
				return err
			}
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	b.WriteString("Mapping: pass = go, fix = changes_requested, takeover = hold.\n")
	b.WriteString("n is deduplicated review cycles. Unknown is unknown reviewer attribution. Conflicts supply no verdict bucket.\n")
	_, err := io.WriteString(w, b.String())
	return err
}

func retroReviewModel(row RetroReviewSeat) string {
	if row.LeadModel == "" || row.LeadModelStatus == ModelUnknown {
		if row.LeadModelReason != "" {
			return "unknown (" + row.LeadModelReason + ")"
		}
		return "unknown"
	}
	if row.LeadModelStatus == ModelDeclaredUnconfirmed || row.LeadModelStatus == ModelObserved {
		return row.LeadModel + " (" + row.LeadModelStatus + ")"
	}
	return row.LeadModel
}
