package board

import (
	"cmp"
	"fmt"
	"io"
	"slices"
	"strconv"
	"text/tabwriter"
	"time"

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
	WaitingNow       int     `json:"waiting_now"`
	OldestNowSeconds float64 `json:"oldest_now_seconds,omitempty"`
	LowerBound       bool    `json:"lower_bound,omitempty"`
}

// RetroView is the measured request history since a time.
type RetroView struct {
	Since     time.Time       `json:"since"`
	Requests  int             `json:"requests"`
	Seats     []RetroSeat     `json:"seats"`
	OwnerWait *RetroOwnerWait `json:"owner_wait,omitempty"`
}

type retroSamples struct {
	RetroSeat
	firstReplies []float64
	completions  []float64
}

// Retro measures the requests opened at or after since. It is pure; now is
// the caller's clock and cfg carries the resolved board settings.
func (s Snapshot) Retro(since, now time.Time, cfg Config) RetroView {
	view := RetroView{Since: since, Seats: []RetroSeat{}}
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
			if ob.Opener.RawTime.IsZero() || ob.Opener.RawTime.Before(since) {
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
	view.OwnerWait = s.ownerWait(since, now, cfg)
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

// ownerWait sums, over every obligation owed by the human handle in the same
// namespaces Retro reads, the waiting time the period [since, now] covers:
// from the opener's time to the first of the closing message, the obligation
// expiry (the Inbox's own cutoff, so a zero age disables expiry), or now,
// clipped to the period. An opener still waiting counts to now; an opener
// older than the period counts from since. An obligation closed without a
// readable closing time has no known interval: it adds nothing, waits for
// nothing, and marks the counts a lower bound. An obligation with no
// readable opener time never counts. Blocking reads the opener's recorded decision;
// WaitingNow names the intervals that reach now, and OldestNowSeconds the
// oldest of their unclipped openers. A partial history makes every count a
// lower bound; no history source in the snapshot measures nothing.
func (s Snapshot) ownerWait(since, now time.Time, cfg Config) *RetroOwnerWait {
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
			} else if maxAge != 0 && start.Add(maxAge).Before(end) {
				end = start.Add(maxAge)
				closed = true
			}
			if end.After(now) {
				end = now
			}
			from := start
			if from.Before(since) {
				from = since
			}
			if !end.After(from) {
				continue
			}
			w.Items++
			w.Seconds += end.Sub(from).Seconds()
			// One board reader: a not-valid block (a repeated context key,
			// a broken shape, an envelope that disagrees) is not counted as
			// blocking. The opener Message carries the context_error the
			// decode recorded, and readDecision refuses on it.
			if d, ok, _ := readDecision(MessageFromEntry("", "", "", *ob.Opener, "")); ok && d.Blocking {
				w.BlockingItems++
				w.BlockingSeconds += end.Sub(from).Seconds()
			}
			if !closed && end.Equal(now) {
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
		name := clean(seat.Session + "/" + seat.Handle)
		if seat.Human {
			name = "you"
		}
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
			return status + ": " + sourceGap(src).Gap
		}
	}
	return "unavailable: no history source in the snapshot"
}
