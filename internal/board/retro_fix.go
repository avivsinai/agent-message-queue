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
	Event         string
	Metric        RetroMetric
	Seat          string
	Target        float64
	Baseline      float64
	BaselineSince time.Time
	BaselineUntil time.Time
	Started       time.Time
	Period        time.Duration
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

func newRetroFixContext(fix RetroFixBaseline) map[string]any {
	return map[string]any{
		"event": fix.Event, "metric": string(fix.Metric), "seat": fix.Seat,
		"target": fix.Target, "baseline": fix.Baseline,
		"baseline_since": fix.BaselineSince.Format(time.RFC3339Nano),
		"baseline_until": fix.BaselineUntil.Format(time.RFC3339Nano),
		"started":        fix.Started.Format(time.RFC3339Nano),
		"window_seconds": fix.Period.Seconds(),
	}
}

func parseRetroFixContext(context map[string]any) (RetroFixBaseline, error) {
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
	since, err := time.Parse(time.RFC3339Nano, typed.BaselineSince)
	if err != nil {
		return RetroFixBaseline{}, fmt.Errorf("invalid baseline_since: %w", err)
	}
	until, err := time.Parse(time.RFC3339Nano, typed.BaselineUntil)
	if err != nil {
		return RetroFixBaseline{}, fmt.Errorf("invalid baseline_until: %w", err)
	}
	started, err := time.Parse(time.RFC3339Nano, typed.Started)
	if err != nil {
		return RetroFixBaseline{}, fmt.Errorf("invalid started: %w", err)
	}
	seconds := typed.PeriodSeconds
	fix := RetroFixBaseline{Event: typed.Event, Metric: metric, Seat: typed.Seat,
		Target: typed.Target, Baseline: typed.Baseline, BaselineSince: since,
		BaselineUntil: until, Started: started, Period: time.Duration(seconds * float64(time.Second))}
	if math.IsNaN(fix.Target) || math.IsInf(fix.Target, 0) || fix.Target < 0 ||
		math.IsNaN(fix.Baseline) || math.IsInf(fix.Baseline, 0) || fix.Baseline < 0 ||
		!fix.BaselineSince.Before(fix.BaselineUntil) || fix.BaselineUntil.Sub(fix.BaselineSince) != fix.Period ||
		fix.Period <= 0 || fix.Period > RetroComparisonMaxPeriod || !fix.Started.Equal(fix.BaselineUntil) {
		return RetroFixBaseline{}, fmt.Errorf("invalid retro-fix baseline bounds, targets, or window")
	}
	return fix, nil
}

func (s Snapshot) NewRetroFixBaseline(name, seat string, target float64, period time.Duration, cfg Config, now time.Time) (RetroFixBaseline, error) {
	metric, err := parseRetroMetric(name)
	if err != nil {
		return RetroFixBaseline{}, err
	}
	if math.IsNaN(target) || math.IsInf(target, 0) || target < 0 || period <= 0 || period > RetroComparisonMaxPeriod {
		return RetroFixBaseline{}, fmt.Errorf("target must be finite and non-negative; window must be positive and fit two retro windows")
	}
	if metric == RetroMetricClosed && target != math.Trunc(target) {
		return RetroFixBaseline{}, fmt.Errorf("closed target must be a non-negative integer")
	}
	since := now.Add(-period)
	if code := s.retroWindowCoverage(since); code != "" {
		return RetroFixBaseline{}, fmt.Errorf("retro baseline unavailable (%s): choose a window covered by complete retained history", code)
	}
	view := s.retroRange(since, now, now, cfg)
	fix := RetroFixBaseline{Event: RetroFixEvent, Metric: metric, Seat: seat, Target: target,
		BaselineSince: since, BaselineUntil: now, Started: now, Period: period}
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
		if seat != "" {
			return RetroFixBaseline{}, fmt.Errorf("owner wait is fleet-wide: do not select --seat")
		}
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
	since := f.Started.Add(f.Period)
	until := since.Add(f.Period)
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

func formatRetroFixTarget(f RetroFixBaseline) string {
	if f.Metric == RetroMetricClosed {
		return strconv.Itoa(int(f.Target))
	}
	return age(seconds(f.Target))
}
