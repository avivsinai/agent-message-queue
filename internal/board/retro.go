package board

import (
	"cmp"
	"fmt"
	"io"
	"slices"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/ownerask"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// RetroSchema is the JSON schema name of a retro document.
const RetroSchema = "amq/board-retro/v1"

// RetroSeat is the request history of one owner of requests in the period.
type RetroSeat struct {
	Session          string  `json:"session,omitempty"`
	Handle           string  `json:"handle"`
	Human            bool    `json:"human,omitempty"`
	Requests         int     `json:"requests"`
	Open             int     `json:"open"`
	Replied          int     `json:"replied"`
	Closed           int     `json:"closed"`
	FirstReplyMedian float64 `json:"first_reply_median_seconds,omitempty"`
	FirstReplyMax    float64 `json:"first_reply_max_seconds,omitempty"`
	DoneMedian       float64 `json:"done_median_seconds,omitempty"`
	DoneMax          float64 `json:"done_max_seconds,omitempty"`
	FollowUps        int     `json:"follow_ups"`
	Rounds           int     `json:"rework_rounds"`
	RoundsMax        int     `json:"rework_rounds_max"`
}

// RetroOwnerWait measures how long the owner's own requests waited on him.
type RetroOwnerWait struct {
	Items            int     `json:"items"`
	Seconds          float64 `json:"seconds"`
	BlockingItems    int     `json:"blocking_items"`
	BlockingSeconds  float64 `json:"blocking_seconds"`
	MaxSeconds       float64 `json:"max_seconds,omitempty"`
	WaitingNow       int     `json:"waiting_now"`
	OldestNowSeconds float64 `json:"oldest_now_seconds,omitempty"`
	LowerBound       bool    `json:"lower_bound,omitempty"`
}

// RetroAskRouteSeat counts owner questions sent through AMQ and retained
// resolved question dialogs for one seat. An unresolved binding keeps its
// count without being assigned to a guessed session or handle.
type RetroAskRouteSeat struct {
	Session            string `json:"session,omitempty"`
	Handle             string `json:"handle,omitempty"`
	Binding            string `json:"binding,omitempty"`
	SeatUnresolved     bool   `json:"seat_unresolved,omitempty"`
	AMQQuestions       int    `json:"amq_questions"`
	DialogQuestions    int    `json:"dialog_questions,omitempty"`
	UnknownKindDialogs int    `json:"unknown_kind_dialogs,omitempty"`
	DialogUnavailable  bool   `json:"dialog_unavailable,omitempty"`
}

// RetroAskRouteLabel returns a terminal-safe seat or binding label.
func RetroAskRouteLabel(row RetroAskRouteSeat) string {
	label := row.Handle
	if row.Session != "" {
		label = row.Session + "/" + row.Handle
	}
	if row.SeatUnresolved {
		label = row.Binding + " (seat unresolved)"
	}
	return clean(label)
}

// RetroView is the measured request history since a time.
type RetroView struct {
	Since       time.Time          `json:"since"`
	Requests    int                `json:"requests"`
	Seats       []RetroSeat        `json:"seats"`
	Escapes     RetroEscapeSummary `json:"escapes"`
	OwnerWait   *RetroOwnerWait    `json:"owner_wait,omitempty"`
	OwnerAudits []OwnerAudit       `json:"owner_audits"`
	// Reviews is nil unless the caller explicitly opts into typed review data.
	Reviews *RetroReviewReport `json:"reviews,omitempty"`
	// Delivery records exact delivery, CI, and review evidence for this cohort.
	Delivery *RetroDeliveryReport `json:"delivery,omitempty"`
}

type retroSamples struct {
	RetroSeat
	firstReplies []float64
	completions  []float64
}

// Retro measures the requests opened at or after since. It is pure; now is
// the caller's clock and cfg carries the resolved board settings.
func (s Snapshot) Retro(since, now time.Time, cfg Config) RetroView {
	view := s.retroRange(since, now, time.Time{}, cfg)
	delivery := s.deliveryHistory(since, now, now)
	view.Delivery = &delivery
	return view
}

// retroRange optionally closes the opening-time cohort at until. Owner wait
// still uses now as its own end. Closing times after a cohort's end remain
// attached to that opening-time cohort.
func (s Snapshot) retroRange(since, now, until time.Time, cfg Config) RetroView {
	s = s.publicPictureView()
	escapeUntil := now
	if !until.IsZero() {
		escapeUntil = until
	}
	view := RetroView{
		Since:       since,
		Seats:       []RetroSeat{},
		Escapes:     s.RetroEscapes(since, escapeUntil),
		OwnerAudits: []OwnerAudit{},
	}
	type seatKey struct{ session, handle string }
	seats := map[seatKey]*retroSamples{}
	for _, ns := range s.requestNamespaces() {
		// A reply carries the entire lineage, including its direct parent.
		conversations := make(map[string][]*thread.Entry)
		for i := range ns.entries {
			msg := &ns.entries[i]
			for _, ref := range msg.Refs {
				messages := conversations[ref]
				if len(messages) == 0 || messages[len(messages)-1] != msg {
					conversations[ref] = append(messages, msg)
				}
			}
		}
		for _, ob := range ns.obligations(s, time.Time{}) {
			// A fix todo must not count in its own metric. It remains an
			// ordinary request in the separate follow-through list.
			if slices.Contains(ob.Opener.Labels, RetroFixEvent) {
				continue
			}
			if ob.Opener.RawTime.IsZero() || ob.Opener.RawTime.Before(since) {
				continue
			}
			if !until.IsZero() && !ob.Opener.RawTime.Before(until) {
				continue
			}
			key := seatKey{ob.Owner.Session, ob.Owner.Handle}
			seat := seats[key]
			if seat == nil {
				seat = &retroSamples{RetroSeat: RetroSeat{Session: key.session, Handle: key.handle, Human: key.handle == thread.HumanHandle}}
				seats[key] = seat
			}
			view.Requests++
			seat.record(ob, conversations[ob.Opener.ID])
		}
	}
	for _, seat := range seats {
		seat.FirstReplyMedian, seat.FirstReplyMax = medianMax(seat.firstReplies)
		seat.DoneMedian, seat.DoneMax = medianMax(seat.completions)
		view.Seats = append(view.Seats, seat.RetroSeat)
	}
	ownerWaitUntil := now
	if !until.IsZero() {
		ownerWaitUntil = until
	}
	view.OwnerWait = s.ownerWait(since, ownerWaitUntil, now, cfg)
	slices.SortFunc(view.Seats, func(a, b RetroSeat) int {
		if a.Human != b.Human {
			if a.Human {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(b.Requests, a.Requests), cmp.Compare(a.Session, b.Session), cmp.Compare(a.Handle, b.Handle))
	})
	return view
}

func (seat *retroSamples) record(ob *thread.Obligation, messages []*thread.Entry) {
	start := ob.Opener.RawTime
	seat.Requests++
	if ob.Open() {
		seat.Open++
	}
	if ob.Closed && ob.ClosedBy != nil {
		seat.Closed++
		seat.completions = append(seat.completions, ob.ClosedBy.RawTime.Sub(start).Seconds())
	}

	var first time.Time
	rounds := 0
	for _, m := range messages {
		if m.From == ob.Owner.Handle && !m.RawTime.IsZero() && (first.IsZero() || m.RawTime.Before(first)) {
			first = m.RawTime
		}
		if slices.Contains(m.Labels, "follow-up") {
			if m.Refs[0] == ob.Opener.ID {
				seat.FollowUps++
			}
			continue
		}
		if m.From == ob.Requester.Handle && (ob.ClosedBy == nil || m.ID != ob.ClosedBy.ID) {
			rounds++
		}
	}
	if !first.IsZero() {
		seat.Replied++
		seat.firstReplies = append(seat.firstReplies, first.Sub(start).Seconds())
	}
	seat.Rounds += rounds
	seat.RoundsMax = max(seat.RoundsMax, rounds)
}

func medianMax(samples []float64) (float64, float64) {
	n := len(samples)
	if n == 0 {
		return 0, 0
	}
	slices.Sort(samples)
	return (samples[(n-1)/2] + samples[n/2]) / 2, samples[n-1]
}

// ownerWait measures each human-owned obligation over [since, until). End
// times stop at until, including closes and expiries after that boundary.
// The current clock decides expiry and now-waiting metrics. WaitingNow and
// OldestNowSeconds apply only when until equals the current clock.
// A closed obligation with no known closing interval, an unreadable opener,
// or malformed blocking context remains an explicit measurement gap.
func (s Snapshot) ownerWait(since, until, now time.Time, cfg Config) *RetroOwnerWait {
	absent := true
	for _, nr := range s.Input.Results {
		if nr.Name == "amq-history" {
			absent = false
		}
	}
	if absent {
		return nil
	}
	var w RetroOwnerWait
	w.LowerBound = !historyComplete(s)
	maxAge := cfg.obligationMaxAge()
	for _, ns := range s.requestNamespaces() {
		for _, ob := range ns.obligations(s, time.Time{}) {
			if slices.Contains(ob.Opener.Labels, RetroFixEvent) {
				continue
			}
			if ob.Owner.Handle != thread.HumanHandle || ob.Opener.RawTime.IsZero() {
				continue
			}
			start := ob.Opener.RawTime
			end := now
			closed := false
			if ob.Closed {
				// A closed obligation with no readable closing time has no
				// known interval: nothing to add, nothing waiting, and the
				// counts stay a lower bound.
				if ob.ClosedBy == nil || ob.ClosedBy.RawTime.IsZero() {
					w.LowerBound = true
					continue
				}
				end = ob.ClosedBy.RawTime
				closed = true
			} else if maxAge != 0 && start.Add(maxAge).Before(now) {
				end = start.Add(maxAge)
				closed = true
			}
			if end.After(now) {
				end = now
			}
			if end.After(until) {
				end = until
			}
			from := start
			if from.Before(since) {
				from = since
			}
			if !end.After(from) {
				continue
			}
			w.Items++
			clipped := end.Sub(from).Seconds()
			w.Seconds += clipped
			w.MaxSeconds = max(w.MaxSeconds, clipped)
			// One decision reader: a not-valid block (a repeated context key,
			// a broken shape, an envelope that disagrees) is not counted as
			// blocking. The opener carries the context_error the decode
			// recorded, and ownerask.Decision refuses on it.
			if d, ok, _ := ownerask.Decision(*ob.Opener); ok && d.Blocking {
				w.BlockingItems++
				w.BlockingSeconds += end.Sub(from).Seconds()
			}
			if !closed && until.Equal(now) && end.Equal(now) {
				w.WaitingNow++
				if oldest := now.Sub(start).Seconds(); oldest > w.OldestNowSeconds {
					w.OldestNowSeconds = oldest
				}
			}
		}
	}
	return &w
}

// WriteRetroText renders the seat measurements and any gap in history coverage.
func (s Snapshot) WriteRetroText(w io.Writer, view RetroView, period string) error {
	if _, err := fmt.Fprintf(w, "Retro since %s (%s) · %d requests\n", view.Since.Format(time.RFC3339), clean(period), view.Requests); err != nil {
		return err
	}
	if view.Delivery != nil {
		outcome := "unknown (" + view.Delivery.HistoryReason + ")"
		if view.Delivery.HistoryCovered {
			noun := "deliveries"
			if len(view.Delivery.Rows) == 1 {
				noun = "delivery"
			}
			outcome = fmt.Sprintf("%d %s", len(view.Delivery.Rows), noun)
		}
		if _, err := fmt.Fprintf(w, "Delivery cohort [%s, %s): %s\n", view.Delivery.Since.UTC().Format(time.RFC3339Nano), view.Delivery.Until.UTC().Format(time.RFC3339Nano), outcome); err != nil {
			return err
		}
		if view.Delivery.HistoryCovered {
			if err := writeRetroDeliveryCohort(w, *view.Delivery); err != nil {
				return err
			}
		}
		if err := WriteRetroFlow(w, view.Delivery.Flow); err != nil {
			return err
		}
	}
	if err := WriteRetroEscapes(w, view.Escapes); err != nil {
		return err
	}
	if view.Requests == 0 {
		_, err := fmt.Fprintln(w, "No requests in this period.")
		if err != nil {
			return err
		}
		if err := writeOwnerWait(w, s, view.OwnerWait); err != nil {
			return err
		}
		return nil
	}
	table := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	if _, err := fmt.Fprintln(table, "seat\trequests\topen\tfirst reply (median / max)\tdone (median / max)\tfollow-ups\trework rounds (total / max)"); err != nil {
		return err
	}
	for _, seat := range view.Seats {
		name := retroSeatLabel(seat.Session, seat.Handle, seat.Human)
		_, err := fmt.Fprintf(table, "%s\t%d\t%d\t%s\t%s\t%d\t%d / %d\n", name, seat.Requests, seat.Open,
			durationPair(seat.Replied, seat.FirstReplyMedian, seat.FirstReplyMax),
			durationPair(seat.Closed, seat.DoneMedian, seat.DoneMax), seat.FollowUps, seat.Rounds, seat.RoundsMax)
		if err != nil {
			return err
		}
	}
	if err := table.Flush(); err != nil {
		return err
	}
	if err := writeOwnerWait(w, s, view.OwnerWait); err != nil {
		return err
	}
	if !historyComplete(s) {
		_, err := fmt.Fprintf(w, "history: %s\n", s.historyGapText())
		return err
	}
	return nil
}

func writeRetroDeliveryCohort(w io.Writer, report RetroDeliveryReport) error {
	for _, row := range report.Rows {
		model := retroModelText(row.Model, row.ModelStatus, row.ModelReason, row.Models, row.HelperModels)
		rounds := "-"
		if row.ReviewRounds != nil {
			rounds = strconv.Itoa(*row.ReviewRounds)
		}
		size := "-"
		if row.Size != nil {
			size = *row.Size
		}
		reviewer := ""
		if review := row.Review; review != nil {
			reviewer = fmt.Sprintf(" · reviewer=%s · reviewer_model=%s", review.Reviewer,
				retroModelText(review.ReviewerModel, review.ReviewerModelStatus, review.ReviewerModelReason, review.ReviewerModels, review.ReviewerHelpers))
		}
		if _, err := fmt.Fprintf(w, "%s · %s · model=%s · size=%s · review_rounds=%s%s\n",
			row.Task, retroSeatLabel(row.Session, row.Seat, false), model, size, rounds, reviewer); err != nil {
			return err
		}
		released := retroDeliveryTime(row.ReleasedAt)
		if row.ReleaseReason != "" {
			released += " (" + row.ReleaseReason + ")"
		}
		if _, err := fmt.Fprintf(w, "  ready=%s started=%s first_review=%s last_review=%s merged=%s released=%s delivered=%s\n",
			retroDeliveryTime(row.ReadyAt), retroDeliveryTime(row.StartedAt),
			retroDeliveryTime(row.FirstReviewAt), retroDeliveryTime(row.LastReviewAt),
			retroDeliveryTime(row.MergedAt), released, row.DeliveredAt.UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
	}
	if report.OmittedTasks > 0 {
		reasons := make([]string, 0, len(report.OmittedReasons))
		for reason, count := range report.OmittedReasons {
			reasons = append(reasons, fmt.Sprintf("%s=%d", reason, count))
		}
		sort.Strings(reasons)
		if _, err := fmt.Fprintf(w, "Omitted task events: %d (%s)\n", report.OmittedTasks, strings.Join(reasons, ", ")); err != nil {
			return err
		}
	}
	return nil
}

// retroModelText names a model with its source, or why it is unknown.
func retroModelText(model, status, reason string, mixed, helpers []string) string {
	if model == "" {
		model, status = "unknown", reason
		if len(mixed) > 0 {
			status += ": " + strings.Join(mixed, ", ")
		}
	}
	if status != "" {
		model += " (" + status + ")"
	}
	if len(helpers) > 0 {
		model += " + helpers " + strings.Join(helpers, ", ")
	}
	return model
}

func retroDeliveryTime(at *time.Time) string {
	if at == nil {
		return "-"
	}
	return at.UTC().Format(time.RFC3339Nano)
}

// writeOwnerWait renders the one owner-wait line. Durations go through the
// one age helper; a lower-bound history reads "at least" and never "0".
func writeOwnerWait(w io.Writer, s Snapshot, wait *RetroOwnerWait) error {
	if wait == nil {
		_, err := fmt.Fprintln(w, "Owner wait: unknown (no request history in this snapshot).")
		return err
	}
	if wait.Items == 0 && wait.WaitingNow == 0 {
		if historyComplete(s) {
			_, err := fmt.Fprintln(w, "Owner wait: none in this period.")
			return err
		}
		_, err := fmt.Fprintln(w, "Owner wait: unknown (the request history is partial).")
		return err
	}
	line := "Owner wait: "
	if wait.LowerBound {
		line += "at least "
	}
	line += age(seconds(wait.Seconds)) + " over " + strconv.Itoa(wait.Items) + " item" + plural(wait.Items)
	if wait.BlockingItems > 0 {
		line += " (blocking: " + age(seconds(wait.BlockingSeconds)) + " over " + strconv.Itoa(wait.BlockingItems) + ")"
	}
	if wait.WaitingNow > 0 {
		line += " · waiting now: " + strconv.Itoa(wait.WaitingNow) + ", oldest " + age(seconds(wait.OldestNowSeconds))
	} else {
		line += " · nothing waits now"
	}
	_, err := fmt.Fprintln(w, line)
	return err
}

func retroSeatLabel(session, handle string, human bool) string {
	if human {
		return "you"
	}
	return clean(session + "/" + handle)
}

func durationPair(count int, median, longest float64) string {
	if count == 0 {
		return "-"
	}
	return age(seconds(median)) + " / " + age(seconds(longest))
}

func (s Snapshot) historyGapText() string {
	for _, nr := range s.Input.Results {
		if nr.Name == "amq-history" {
			r := nr.Result
			src := SourceView{Name: nr.Name, Status: r.Status, Detail: r.Detail, Coverage: r.Coverage, Partial: r.Coverage.Partial()}
			status := string(src.Status)
			if src.Partial {
				status += " (partial)"
			}
			return status + ": " + sourceGap(src)
		}
	}
	return "unavailable: no history source in the snapshot"
}

// WriteRetroFlow prints aggregate timing evidence without task or seat names.
func WriteRetroFlow(w io.Writer, flow RetroFlowReport) error {
	if flow.Total == 0 {
		return nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\nFlow (%d tasks reached the user):\n  ready to user: %s (%d of %d tasks)\n", flow.Total, retroFlowMeanText(flow.Actual), flow.Actual.Covered, flow.Total)
	if flow.WaitShare == nil {
		b.WriteString("  Waiting share: not known (no task has all six stages)\n")
	} else {
		fmt.Fprintf(&b, "  At least %.0f %% of the time to the user was waiting between recorded steps. (%d tasks with all steps).\n", *flow.WaitShare*100, flow.WaitRows)
	}
	b.WriteString("  Waiting inside a review or a repair is not counted.\n")
	for _, stage := range flow.Stages {
		coverage := fmt.Sprintf("%d of %d", stage.Covered, flow.Total)
		if stage.Wait {
			coverage = "waiting, " + coverage
		}
		fmt.Fprintf(&b, "    %s: %s (%s)\n", stage.Stage, retroFlowMeanText(stage.RetroFlowMean), coverage)
	}
	fmt.Fprintf(&b, "  ready while the seat was free: %s\n  repair while the builder was busy: %s\n  waiting for the owner: not known (no record of it in the history)\n", retroFlowPartText(flow.Idle), retroFlowPartText(flow.RepairBusy))
	_, err := io.WriteString(w, b.String())
	return err
}
func retroFlowMeanText(mean RetroFlowMean) string {
	if mean.MeanSeconds == nil {
		return "not known (no rows have both times)"
	}
	return "mean " + retroFlowDuration(*mean.MeanSeconds)
}
func retroFlowPartText(part RetroFlowPart) string {
	if part.Seconds == nil || part.OfSeconds == nil {
		return "not known (" + part.Reason + ")"
	}
	return fmt.Sprintf("%s of %s (%d tasks)", retroFlowDuration(*part.Seconds), retroFlowDuration(*part.OfSeconds), part.Covered)
}
func retroFlowDuration(value float64) string {
	text := seconds(value).Round(time.Second).String()
	if strings.HasSuffix(text, "m0s") {
		return strings.TrimSuffix(text, "0s")
	}
	return text
}
