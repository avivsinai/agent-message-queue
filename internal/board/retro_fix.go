package board

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// RetroMetric identifies a measurement already computed by the board's retro
// view. The direction is part of the metric: wait decreases, closes increase.
type RetroMetric string

const (
	RetroMetricClosed         RetroMetric = "closed"
	RetroMetricSeatDoneMedian RetroMetric = "seat_done_median"
	RetroMetricSeatDoneMax    RetroMetric = "seat_done_max"
	RetroMetricOwnerWaitTotal RetroMetric = "owner_wait_total"
	RetroMetricOwnerWaitMax   RetroMetric = "owner_wait_max"
	RetroFixEvent                         = "retro-fix"
	RetroFixResultEvent                   = "retro_fix_result"
)

func (m RetroMetric) lowerIsBetter() bool { return m != RetroMetricClosed }

func parseRetroMetric(name string) (RetroMetric, error) {
	switch m := RetroMetric(name); m {
	case RetroMetricClosed, RetroMetricSeatDoneMedian, RetroMetricSeatDoneMax, RetroMetricOwnerWaitTotal, RetroMetricOwnerWaitMax:
		return m, nil
	default:
		return "", fmt.Errorf("unsupported retro metric %q (use closed, seat_done_median, seat_done_max, owner_wait_total, or owner_wait_max)", name)
	}
}

// RetroFixBaseline is the typed, exact evidence window shared by fix todos.
// The task message and its ordinary to/from fields supply ownership. Do not use
// a missing field as a zero measurement.
type RetroFixBaseline struct {
	Event    string
	Metric   RetroMetric
	Seat     string
	Target   float64
	Baseline float64
	BaselineWindow
}

type retroFixContext struct {
	Event         string  `json:"event"`
	Metric        string  `json:"metric"`
	Seat          string  `json:"seat"`
	Target        float64 `json:"target"`
	Baseline      float64 `json:"baseline"`
	BaselineSince string  `json:"baseline_since"`
	BaselineUntil string  `json:"baseline_until"`
	Started       string  `json:"started"`
	PeriodSeconds float64 `json:"window_seconds"`
}

func NewRetroFixContext(fix RetroFixBaseline) map[string]any {
	return map[string]any{
		"event": fix.Event, "metric": string(fix.Metric), "seat": fix.Seat,
		"target": fix.Target, "baseline": fix.Baseline,
		"baseline_since": fix.BaselineSince.Format(time.RFC3339Nano),
		"baseline_until": fix.BaselineUntil.Format(time.RFC3339Nano),
		"started":        fix.Started.Format(time.RFC3339Nano),
		"window_seconds": fix.Period.Seconds(),
	}
}

// BaselineWindow is the shared, typed evidence interval for a fix todo.
// Baseline covers [BaselineSince, BaselineUntil). Verification begins one
// complete period after Started; the baseline is useful evidence, not proof.
type BaselineWindow struct {
	BaselineSince time.Time
	BaselineUntil time.Time
	Started       time.Time
	Period        time.Duration
}

func newBaselineWindow(context map[string]any) BaselineWindow {
	since, _ := time.Parse(time.RFC3339Nano, stringValue(context["baseline_since"]))
	until, _ := time.Parse(time.RFC3339Nano, stringValue(context["baseline_until"]))
	started, _ := time.Parse(time.RFC3339Nano, stringValue(context["started"]))
	return BaselineWindow{BaselineSince: since, BaselineUntil: until, Started: started,
		Period: windowSeconds(context["window_seconds"])}
}

// ParseBaselineWindow parses common task-context fields without borrowing
// metric-specific validation. The caller validates its own remaining fields.
func ParseBaselineWindow(context map[string]any) (BaselineWindow, error) {
	for _, name := range []string{"baseline_since", "baseline_until", "started"} {
		if _, err := time.Parse(time.RFC3339Nano, stringValue(context[name])); err != nil {
			return BaselineWindow{}, fmt.Errorf("invalid %s: %w", name, err)
		}
	}
	w := newBaselineWindow(context)
	if w.Period <= 0 || w.Period > RetroComparisonMaxPeriod || !w.BaselineSince.Before(w.BaselineUntil) ||
		w.BaselineUntil.Sub(w.BaselineSince) != w.Period || !w.Started.Equal(w.BaselineUntil) {
		return BaselineWindow{}, fmt.Errorf("invalid baseline bounds or verification window")
	}
	return w, nil
}

func stringValue(value any) string {
	s, _ := value.(string)
	return s
}

func windowSeconds(value any) time.Duration {
	n, _ := value.(float64)
	if n <= 0 || n > float64(RetroComparisonMaxPeriod)/float64(time.Second) || n != math.Trunc(n) {
		return 0
	}
	return time.Duration(n) * time.Second
}

func (w BaselineWindow) following() (time.Time, time.Time) {
	since := w.Started.Add(w.Period)
	return since, since.Add(w.Period)
}

func ParseRetroFix(context map[string]any) (RetroFixBaseline, error) {
	if context["event"] != RetroFixEvent {
		return RetroFixBaseline{}, fmt.Errorf("not a retro-fix task")
	}
	raw, err := json.Marshal(context)
	if err != nil {
		return RetroFixBaseline{}, err
	}
	var typed retroFixContext
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&typed); err != nil {
		return RetroFixBaseline{}, fmt.Errorf("invalid retro-fix context: %w", err)
	}
	metric, err := parseRetroMetric(typed.Metric)
	if err != nil {
		return RetroFixBaseline{}, err
	}
	window, err := ParseBaselineWindow(context)
	if err != nil {
		return RetroFixBaseline{}, err
	}
	fix := RetroFixBaseline{Event: typed.Event, Metric: metric, Seat: typed.Seat,
		Target: typed.Target, Baseline: typed.Baseline, BaselineWindow: window}
	if math.IsNaN(fix.Target) || math.IsInf(fix.Target, 0) || fix.Target < 0 ||
		math.IsNaN(fix.Baseline) || math.IsInf(fix.Baseline, 0) || fix.Baseline < 0 {
		return RetroFixBaseline{}, fmt.Errorf("invalid retro-fix baseline or target")
	}
	if fix.Metric == RetroMetricClosed && fix.Target != math.Trunc(fix.Target) {
		return RetroFixBaseline{}, fmt.Errorf("closed target must be a non-negative integer")
	}
	if (fix.Metric == RetroMetricSeatDoneMedian || fix.Metric == RetroMetricSeatDoneMax) && fix.Seat == "" ||
		(fix.Metric == RetroMetricOwnerWaitTotal || fix.Metric == RetroMetricOwnerWaitMax) && fix.Seat != "" {
		return RetroFixBaseline{}, fmt.Errorf("metric and seat selection are inconsistent")
	}
	return fix, nil
}

func ValidateRetroFixParameters(name, seat string, target float64, period time.Duration) error {
	metric, err := parseRetroMetric(name)
	if err != nil {
		return err
	}
	if math.IsNaN(target) || math.IsInf(target, 0) || target < 0 || period <= 0 || period > RetroComparisonMaxPeriod {
		return fmt.Errorf("target must be finite and non-negative; window must be positive and fit two retro windows")
	}
	if period%time.Second != 0 {
		return fmt.Errorf("window must use whole seconds so its task context is exact")
	}
	if metric == RetroMetricClosed && target != math.Trunc(target) {
		return fmt.Errorf("closed target must be a non-negative integer")
	}
	if (metric == RetroMetricSeatDoneMedian || metric == RetroMetricSeatDoneMax) && seat == "" {
		return fmt.Errorf("%s requires --seat", metric)
	}
	if (metric == RetroMetricOwnerWaitTotal || metric == RetroMetricOwnerWaitMax) && seat != "" {
		return fmt.Errorf("%s is fleet-wide: do not select --seat", metric)
	}
	return nil
}

func (s Snapshot) NewRetroFixBaseline(name, seat string, target float64, period time.Duration, cfg Config, now time.Time) (RetroFixBaseline, error) {
	if err := ValidateRetroFixParameters(name, seat, target, period); err != nil {
		return RetroFixBaseline{}, err
	}
	metric := RetroMetric(name)
	since := now.Add(-period)
	if code := s.retroWindowCoverage(since); code != "" {
		return RetroFixBaseline{}, fmt.Errorf("retro baseline unavailable (%s): [%s, %s) is not covered by retained history beginning %s", code, since.Format(time.RFC3339), now.Format(time.RFC3339), s.HistoryBaseline.Format(time.RFC3339))
	}
	view := s.retroRange(since, now, now, cfg)
	fix := RetroFixBaseline{Event: RetroFixEvent, Metric: metric, Seat: seat, Target: target,
		BaselineWindow: BaselineWindow{BaselineSince: since, BaselineUntil: now, Started: now, Period: period}}
	switch metric {
	case RetroMetricClosed:
		if seat != "" {
			selected, unknown := findRetroFixSeat(view, seat)
			if unknown != "" {
				return RetroFixBaseline{}, fmt.Errorf("retro baseline unavailable (%s)", unknown)
			}
			fix.Baseline = float64(selected.Closed)
		} else {
			fix.Baseline = float64(retroFixClosed(view))
		}
	case RetroMetricSeatDoneMedian, RetroMetricSeatDoneMax:
		seat, unknown := findRetroFixSeat(view, seat)
		if unknown != "" {
			return RetroFixBaseline{}, fmt.Errorf("retro baseline unavailable (%s)", unknown)
		}
		if seat.Closed == 0 {
			return RetroFixBaseline{}, fmt.Errorf("retro baseline unavailable (no_samples): no completed requests in this window")
		}
		fix.Baseline = seat.DoneMedian
		if metric == RetroMetricSeatDoneMax {
			fix.Baseline = seat.DoneMax
		}
	case RetroMetricOwnerWaitTotal, RetroMetricOwnerWaitMax:
		if view.OwnerWait == nil {
			return RetroFixBaseline{}, fmt.Errorf("retro baseline unavailable (history_unavailable)")
		}
		fix.Baseline = view.OwnerWait.Seconds
		if metric == RetroMetricOwnerWaitMax {
			fix.Baseline = view.OwnerWait.MaxSeconds
		}
	}
	return fix, nil
}

// RetroFixObservation is the complete window's metric, or a typed reason that
// makes it unknown. Coverage examines stored history only.
type RetroFixObservation struct {
	Value       float64
	UnknownCode string
	Verified    bool
}

// VerifyRetroFix evaluates [started+window, started+2*window). Current-partial
// history can never close a fix. A successful complete window carries the same
// interval as its numeric result.
func (s Snapshot) VerifyRetroFix(f RetroFixBaseline, cfg Config, now time.Time) (RetroFixObservation, error) {
	since, until := f.following()
	if now.Before(until) {
		return RetroFixObservation{UnknownCode: "incomplete_window"}, nil
	}
	if code := s.retroWindowCoverage(since); code != "" {
		return RetroFixObservation{UnknownCode: code}, nil
	}
	view := s.retroRange(since, until, until, cfg)
	report := RetroFixObservation{}
	switch f.Metric {
	case RetroMetricClosed:
		if f.Seat != "" {
			selected, unknown := findRetroFixSeat(view, f.Seat)
			if unknown != "" {
				return RetroFixObservation{UnknownCode: unknown}, nil
			}
			report.Value = float64(selected.Closed)
		} else {
			report.Value = float64(retroFixClosed(view))
		}
	case RetroMetricSeatDoneMedian, RetroMetricSeatDoneMax:
		seat, unknown := findRetroFixSeat(view, f.Seat)
		if unknown != "" {
			return RetroFixObservation{UnknownCode: unknown}, nil
		}
		if seat.Closed == 0 {
			return RetroFixObservation{UnknownCode: "no_samples"}, nil
		}
		report.Value = seat.DoneMedian
		if f.Metric == RetroMetricSeatDoneMax {
			report.Value = seat.DoneMax
		}
	case RetroMetricOwnerWaitTotal, RetroMetricOwnerWaitMax:
		if f.Seat != "" {
			return report, fmt.Errorf("owner wait is fleet-wide: do not select --seat")
		}
		if view.OwnerWait == nil {
			return RetroFixObservation{UnknownCode: "history_unavailable"}, nil
		}
		report.Value = view.OwnerWait.Seconds
		if f.Metric == RetroMetricOwnerWaitMax {
			report.Value = view.OwnerWait.MaxSeconds
		}
	default:
		return report, fmt.Errorf("unsupported retro metric %q", f.Metric)
	}
	if f.Metric.lowerIsBetter() {
		report.Verified = report.Value <= f.Target
	} else {
		report.Verified = report.Value >= f.Target
	}
	return report, nil
}

func findRetroFixSeat(view RetroView, name string) (RetroSeat, string) {
	if name == "" {
		return RetroSeat{}, "seat_required"
	}
	for _, seat := range view.Seats {
		if retroSeatLabel(seat.Session, seat.Handle, seat.Human) == name {
			return seat, ""
		}
	}
	return RetroSeat{}, "seat_missing"
}

func retroFixClosed(view RetroView) int {
	closed := 0
	for _, seat := range view.Seats {
		closed += seat.Closed
	}
	return closed
}

func FormatRetroFixTarget(f RetroFixBaseline) string {
	if f.Metric == RetroMetricClosed {
		return strconv.Itoa(int(f.Target))
	}
	return age(seconds(f.Target))
}
