package board

import (
	"cmp"
	"slices"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const (
	// RetroComparisonSchema identifies the two-window comparison JSON envelope.
	RetroComparisonSchema = "amq/board-retro-comparison/v1"
	// RetroComparisonMaxPeriod is the largest period that can be subtracted twice safely.
	RetroComparisonMaxPeriod = time.Duration(1<<63-1) / 2
)

// RetroWindow is a half-open opening-time cohort [since, until). Retro is
// omitted when complete request history cannot cover the whole window.
type RetroWindow struct {
	Since       time.Time  `json:"since"`
	Until       time.Time  `json:"until"`
	Covered     bool       `json:"covered"`
	Retro       *RetroView `json:"retro,omitempty"`
	UnknownCode string     `json:"unknown_code,omitempty"`
	// Reviews is nil by default, so comparison JSON keeps its existing shape.
	Reviews *RetroReviewReport `json:"reviews,omitempty"`
}

// RetroSeatDelta compares one seat's measurements. A null delta means the
// two windows do not provide comparable measurements; it is not a zero.
type RetroSeatDelta struct {
	Session  string              `json:"session,omitempty"`
	Handle   string              `json:"handle"`
	Human    bool                `json:"human,omitempty"`
	Presence string              `json:"presence"` // both, new, or gone.
	Deltas   map[string]*float64 `json:"deltas"`
}

// RetroComparison contains adjacent cohorts. Seats is null until both
// cohorts are covered by complete request history.
type RetroComparison struct {
	Current         RetroWindow      `json:"current"`
	Previous        RetroWindow      `json:"previous"`
	Seats           []RetroSeatDelta `json:"seats"`
	HistoryBaseline time.Time        `json:"history_baseline,omitzero"`
}

var retroDeltaFields = [...]string{
	"requests", "open", "first_reply_median_seconds", "first_reply_max_seconds",
	"done_median_seconds", "done_max_seconds", "follow_ups", "rework_rounds", "rework_rounds_max",
}

func unknownRetroWindow(since, until time.Time, code string) RetroWindow {
	return RetroWindow{Since: since, Until: until, UnknownCode: code}
}

// RetroComparison compares adjacent equal-length opening-time cohorts from
// one published snapshot. A result never substitutes an absent older history
// or a seat absent from a cohort with zero measurements.
func (s Snapshot) RetroComparison(since, now time.Time, cfg Config) RetroComparison {
	period := now.Sub(since)
	current := RetroWindow{Since: since, Until: now}
	comparison := RetroComparison{Current: current, Seats: []RetroSeatDelta{}, HistoryBaseline: s.HistoryBaseline}
	if period <= 0 || period > RetroComparisonMaxPeriod {
		comparison.Current.UnknownCode = "invalid_window"
		comparison.Previous = unknownRetroWindow(time.Time{}, since, "invalid_window")
		return comparison
	}
	previousStart := since.Add(-period)
	comparison.Previous = RetroWindow{Since: previousStart, Until: since}
	if code := s.retroWindowCoverage(since); code != "" {
		comparison.Current.UnknownCode = code
	} else {
		comparison.Current.Covered = true
		view := s.retroRange(since, now, now, cfg)
		delivery := s.deliveryHistory(since, now, now)
		view.Delivery = &delivery
		comparison.Current.Retro = &view
	}
	if code := s.retroWindowCoverage(previousStart); code != "" {
		comparison.Previous.UnknownCode = code
	} else {
		comparison.Previous.Covered = true
		view := s.retroRange(previousStart, now, since, cfg)
		delivery := s.deliveryHistory(previousStart, since, now)
		view.Delivery = &delivery
		comparison.Previous.Retro = &view
	}
	if comparison.Current.Retro != nil && comparison.Previous.Retro != nil {
		comparison.Seats = compareRetroSeats(comparison.Current.Retro.Seats, comparison.Previous.Retro.Seats)
	} else {
		comparison.Seats = nil
	}
	return comparison
}

// AMQHistoryLowerBound reports whether the window lacks complete AMQ history.
func (s Snapshot) AMQHistoryLowerBound(since time.Time) bool {
	return s.retroWindowCoverage(since) != ""
}

func (s Snapshot) retroWindowCoverage(since time.Time) string {
	present := false
	for _, nr := range s.Input.Results {
		if nr.Name == "amq-history" {
			present = true
			break
		}
	}
	if !present {
		return "history_unavailable"
	}
	if !historyComplete(s) {
		return "history_incomplete"
	}
	if !s.PrunedBefore.IsZero() && since.Before(s.PrunedBefore) {
		return "history_pruned"
	}
	for _, created := range s.PrunedIDs {
		if !created.Before(since) {
			return "history_pruned"
		}
	}
	if s.HistoryBaseline.IsZero() {
		return "history_baseline_unknown"
	}
	if since.Before(s.HistoryBaseline) {
		return "history_before_baseline"
	}
	return ""
}

func nullRetroDeltas() map[string]*float64 {
	values := make(map[string]*float64, len(retroDeltaFields))
	for _, name := range retroDeltaFields {
		values[name] = nil
	}
	return values
}

func measureDelta(current, previous float64, measured bool) *float64 {
	if !measured {
		return nil
	}
	delta := current - previous
	return &delta
}

func compareRetroSeats(current, previous []RetroSeat) []RetroSeatDelta {
	type key struct{ session, handle string }
	latest := make(map[key]RetroSeat, len(current))
	earlier := make(map[key]RetroSeat, len(previous))
	keys := make([]key, 0, len(current)+len(previous))
	for _, seat := range current {
		k := key{seat.Session, seat.Handle}
		latest[k] = seat
		keys = append(keys, k)
	}
	for _, seat := range previous {
		k := key{seat.Session, seat.Handle}
		earlier[k] = seat
		if _, exists := latest[k]; !exists {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, func(a, b key) int {
		aHuman, bHuman := a.handle == thread.HumanHandle, b.handle == thread.HumanHandle
		if aHuman != bHuman {
			if aHuman {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(a.session, b.session), cmp.Compare(a.handle, b.handle))
	})
	rows := make([]RetroSeatDelta, 0, len(keys))
	for _, key := range keys {
		now, inCurrent := latest[key]
		before, inPrevious := earlier[key]
		row := RetroSeatDelta{
			Session: key.session, Handle: key.handle, Human: key.handle == thread.HumanHandle,
			Presence: "both", Deltas: nullRetroDeltas(),
		}
		if !inCurrent || !inPrevious {
			row.Presence = "gone"
			if inCurrent {
				row.Presence = "new"
			}
			rows = append(rows, row)
			continue
		}
		replied := now.Replied > 0 && before.Replied > 0
		closed := now.Closed > 0 && before.Closed > 0
		row.Deltas["requests"] = measureDelta(float64(now.Requests), float64(before.Requests), true)
		row.Deltas["open"] = measureDelta(float64(now.Open), float64(before.Open), true)
		row.Deltas["follow_ups"] = measureDelta(float64(now.FollowUps), float64(before.FollowUps), true)
		row.Deltas["rework_rounds"] = measureDelta(float64(now.Rounds), float64(before.Rounds), true)
		row.Deltas["rework_rounds_max"] = measureDelta(float64(now.RoundsMax), float64(before.RoundsMax), true)
		row.Deltas["first_reply_median_seconds"] = measureDelta(now.FirstReplyMedian, before.FirstReplyMedian, replied)
		row.Deltas["first_reply_max_seconds"] = measureDelta(now.FirstReplyMax, before.FirstReplyMax, replied)
		row.Deltas["done_median_seconds"] = measureDelta(now.DoneMedian, before.DoneMedian, closed)
		row.Deltas["done_max_seconds"] = measureDelta(now.DoneMax, before.DoneMax, closed)
		rows = append(rows, row)
	}
	return rows
}
