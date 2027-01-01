package board

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

const (
	// QualityChangeTaskThreshold is the post-change task count that asks for a keep or rollback decision.
	QualityChangeTaskThreshold = 30
	// QualityChangeMaxAge is the longest a change waits for that decision.
	QualityChangeMaxAge      = 14 * 24 * time.Hour
	qualityChangeReviewGrace = 72 * time.Hour
	qualityChangeOpenSkew    = time.Minute
)

// QualityKeepBar is fixed in the proposal before measurement starts.
type QualityKeepBar struct {
	HistoryWeeks      int     `json:"history_weeks"`
	SwingMultiplier   float64 `json:"swing_multiplier"`
	WeeklySwing       float64 `json:"weekly_swing"`
	RequiredReduction float64 `json:"required_reduction"`
	HistorySufficient bool    `json:"history_sufficient"`
}

// QualityChange is the typed context of the one open template-change todo.
type QualityChange struct {
	MessageID     string          `json:"message_id"`
	Model         string          `json:"model"`
	Miss          string          `json:"miss"`
	Template      string          `json:"template"`
	Edit          string          `json:"edit"`
	ProposalID    string          `json:"proposal_id,omitempty"`
	KeepBar       *QualityKeepBar `json:"keep_bar,omitempty"`
	BaselineRate  float64         `json:"baseline_rate"`
	BaselineN     int             `json:"baseline_n"`
	BaselineSince time.Time       `json:"baseline_since"`
	BaselineUntil time.Time       `json:"baseline_until"`
	Started       time.Time       `json:"started"`
	WindowSeconds int64           `json:"window_seconds"`
	created       time.Time
}

// QualityChangeMetrics measures [Started, Started+WindowSeconds).
// TasksSinceStart counts settled tasks since Started; it makes the review due
// but does not close the window.
type QualityChangeMetrics struct {
	WindowTasks     int
	WindowFindings  int
	WindowComplete  bool
	TasksSinceStart int
	pendingReviews  int
}

// QualityMeasurement is a miss rate over N settled tasks. Unsettled tasks
// wait for 72 hours after the window closes. After that, at most 10% may be
// excluded; more than 10% leaves the measurement unknown.
type QualityMeasurement struct {
	Rate           *float64  `json:"rate"`
	N              int       `json:"n"`
	Since          time.Time `json:"since"`
	Until          time.Time `json:"until"`
	Complete       bool      `json:"complete"`
	Verified       bool      `json:"verified"`
	pendingReviews int
	waitingReviews bool
}

// QualityChangeEvaluation adds the current measurement and review cue.
type QualityChangeEvaluation struct {
	Change          QualityChange      `json:"change"`
	Baseline        QualityMeasurement `json:"baseline"`
	Current         QualityMeasurement `json:"current"`
	TasksSinceStart int                `json:"tasks_since_start"`
	PendingReviews  int                `json:"pending_reviews"`
	ReviewDue       bool               `json:"review_due"`
	Verdict         string             `json:"verdict"`
	MaxMissRate     *float64           `json:"max_miss_rate,omitempty"`
	BarChangeCause  string             `json:"bar_change_cause,omitempty"`
	proposalPruned  bool
	baselineSet     bool
	now             time.Time
	open            bool
}

// OpenQualityChange returns the fleet's one open quality-change todo. Two open
// changes or invalid typed context refuse measurement rather than choosing one.
func (s Snapshot) OpenQualityChange() (*QualityChange, error) {
	var found *QualityChange
	seen := map[string]bool{}
	for key := range s.openObligations(time.Time{}) {
		m := s.Messages[key]
		if seen[key] || m.Kind != "todo" || !slices.Contains(m.Labels, "quality-change") {
			continue
		}
		seen[key] = true
		change, err := parseQualityChange(m)
		if err != nil {
			return nil, fmt.Errorf("quality change %s: %w", m.ID, err)
		}
		if found != nil {
			return nil, errors.New("multiple quality-change todos are open")
		}
		found = change
	}
	return found, nil
}

func parseQualityChange(m Message) (*QualityChange, error) {
	if m.ContextError != "" {
		return nil, errors.New("invalid message context")
	}
	var wire struct {
		Event        string          `json:"event"`
		Model        string          `json:"model"`
		Miss         string          `json:"miss"`
		Template     string          `json:"template"`
		Edit         string          `json:"edit"`
		BaselineRate float64         `json:"baseline_rate"`
		BaselineN    int             `json:"baseline_n"`
		ProposalID   string          `json:"proposal_id"`
		KeepBar      *QualityKeepBar `json:"keep_bar"`
	}
	raw, err := json.Marshal(m.Context)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return nil, err
	}
	if wire.Event != "quality-change" {
		return nil, errors.New("context event must be quality-change")
	}
	for name, value := range map[string]string{"model": wire.Model, "template": wire.Template, "edit": wire.Edit} {
		if strings.TrimSpace(value) == "" {
			return nil, fmt.Errorf("context %s is required", name)
		}
	}
	if !validQualityMiss(wire.Miss) {
		return nil, errors.New("context miss must be X1 through X8")
	}
	if wire.BaselineRate < 0 {
		return nil, errors.New("context baseline_rate must not be negative")
	}
	if wire.BaselineN <= 0 {
		return nil, errors.New("context baseline_n must be positive")
	}
	created, err := time.Parse(time.RFC3339Nano, m.Created)
	if err != nil {
		return nil, fmt.Errorf("invalid todo creation time: %w", err)
	}
	window, err := ParseBaselineWindow(m.Context)
	if err != nil {
		return nil, fmt.Errorf("context baseline window: %w", err)
	}
	return &QualityChange{
		MessageID: m.ID, Model: wire.Model, Miss: wire.Miss, Template: wire.Template, Edit: wire.Edit,
		ProposalID: wire.ProposalID, KeepBar: wire.KeepBar, BaselineRate: wire.BaselineRate, BaselineN: wire.BaselineN,
		BaselineSince: window.BaselineSince, BaselineUntil: window.BaselineUntil, Started: window.Started,
		WindowSeconds: int64(window.Period / time.Second), created: created,
	}, nil
}

func validQualityKeepBar(bar *QualityKeepBar) bool {
	return bar != nil && bar.HistoryWeeks == 4 && bar.SwingMultiplier == 2 &&
		bar.WeeklySwing >= 0 && bar.RequiredReduction >= 0 &&
		math.Abs(bar.RequiredReduction-2*bar.WeeklySwing) <= 1e-9
}

func validQualityChangeWindow(change QualityChange) bool {
	return change.KeepBar == nil || !change.KeepBar.HistorySufficient || change.WindowSeconds == int64(modelReportWindow/time.Second)
}

func validQualityMiss(miss string) bool {
	return len(miss) == 2 && miss[0] == 'X' && miss[1] >= '1' && miss[1] <= '8'
}

func qualityMeasurement(since, until time.Time, metrics QualityChangeMetrics, now time.Time, open bool) QualityMeasurement {
	measurement := QualityMeasurement{
		N: metrics.WindowTasks, Since: since, Until: until,
		Complete: metrics.WindowComplete, pendingReviews: metrics.pendingReviews,
	}
	delivered := metrics.WindowTasks + metrics.pendingReviews
	switch {
	case open:
	case metrics.pendingReviews > 0 && now.Before(until.Add(qualityChangeReviewGrace)):
		measurement.waitingReviews = true
	case metrics.pendingReviews*10 > delivered:
	default:
		measurement.Verified = metrics.WindowComplete && metrics.WindowTasks > 0
	}
	if measurement.Verified {
		rate := float64(metrics.WindowFindings) / float64(metrics.WindowTasks)
		measurement.Rate = &rate
	}
	return measurement
}

// Evaluate reports the current measurement through one comparison window.
func (c QualityChange) Evaluate(metrics QualityChangeMetrics, now time.Time) QualityChangeEvaluation {
	until := c.Started.Add(time.Duration(c.WindowSeconds) * time.Second)
	due := metrics.TasksSinceStart >= QualityChangeTaskThreshold || !now.Before(c.Started.Add(QualityChangeMaxAge))
	current := qualityMeasurement(c.Started, until, metrics, now, now.Before(until))
	evaluation := QualityChangeEvaluation{
		Change: c, Current: current, TasksSinceStart: metrics.TasksSinceStart, ReviewDue: due,
		PendingReviews: metrics.pendingReviews, now: now, open: now.Before(until),
	}
	evaluation.applyQualityVerdict()
	return evaluation
}

func (e *QualityChangeEvaluation) applyQualityVerdict() {
	e.Verdict = ""
	e.MaxMissRate = nil
	if e.Change.KeepBar == nil {
		return
	}
	e.Verdict = "pending"
	baselineRate := e.Change.BaselineRate
	if e.baselineSet && e.Baseline.Verified && e.Baseline.Rate != nil {
		baselineRate = *e.Baseline.Rate
	}
	maximum := math.Max(0, baselineRate-e.Change.KeepBar.RequiredReduction)
	e.MaxMissRate = &maximum
	switch {
	case e.BarChangeCause != "":
		e.Verdict = "bar_changed"
	case e.Change.ProposalID == "" || !validQualityKeepBar(e.Change.KeepBar):
		e.Verdict = "bar_changed"
		e.BarChangeCause = "proposal mismatch"
	case !validQualityChangeWindow(e.Change):
		e.Verdict = "bar_changed"
		e.BarChangeCause = "window"
	case e.proposalPruned:
		e.Verdict = "proposal_pruned"
	case !e.Change.KeepBar.HistorySufficient:
		e.Verdict = "not_enough_history"
	case !e.ReviewDue:
	case e.qualityUnknownFinal():
		e.Verdict = "not_enough_history"
	case !e.Current.Verified || e.Current.Rate == nil || (e.baselineSet && (!e.Baseline.Verified || e.Baseline.Rate == nil)):
	case *e.Current.Rate <= maximum+1e-9 && *e.Current.Rate < baselineRate:
		e.Verdict = "keep"
	default:
		e.Verdict = "rolled_back"
	}
}

func (e *QualityChangeEvaluation) qualityUnknownFinal() bool {
	currentUnknown := !e.Current.Verified || e.Current.Rate == nil
	baselineUnknown := e.baselineSet && (!e.Baseline.Verified || e.Baseline.Rate == nil)
	if !currentUnknown && !baselineUnknown {
		return false
	}
	currentReady := !currentUnknown || !e.now.Before(e.Current.Until.Add(qualityChangeReviewGrace))
	baselineReady := !baselineUnknown || !e.now.Before(e.Baseline.Until.Add(qualityChangeReviewGrace))
	return currentReady && baselineReady
}
