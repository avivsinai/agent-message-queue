package board

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	// QualityChangeTaskThreshold is the post-change task count that asks for a keep or rollback decision.
	QualityChangeTaskThreshold = 30
	// QualityChangeMaxAge is the longest a change waits for that decision.
	QualityChangeMaxAge = 14 * 24 * time.Hour
)

// QualityChange is the typed context of the one open template-change todo.
type QualityChange struct {
	MessageID     string    `json:"message_id"`
	Model         string    `json:"model"`
	Miss          string    `json:"miss"`
	Template      string    `json:"template"`
	Edit          string    `json:"edit"`
	BaselineRate  float64   `json:"baseline_rate"`
	BaselineN     int       `json:"baseline_n"`
	BaselineSince time.Time `json:"baseline_since"`
	BaselineUntil time.Time `json:"baseline_until"`
	Started       time.Time `json:"started"`
}

// QualityChangeMetrics measures the change's model and miss after Started.
// Window fields cover [Started, Started+baseline duration). TasksSinceStart
// covers all tasks since Started so the review threshold does not stop at the
// comparison window's end.
type QualityChangeMetrics struct {
	WindowTasks     int
	WindowFindings  int
	WindowComplete  bool
	TasksSinceStart int
}

// QualityMeasurement is a miss rate over N delivered tasks. Rate is nil until
// the full comparison window has complete coverage and at least one task.
type QualityMeasurement struct {
	Rate     *float64  `json:"rate"`
	N        int       `json:"n"`
	Since    time.Time `json:"since"`
	Until    time.Time `json:"until"`
	Complete bool      `json:"complete"`
	Verified bool      `json:"verified"`
}

// QualityChangeEvaluation adds the current measurement and review cue.
type QualityChangeEvaluation struct {
	Change          QualityChange      `json:"change"`
	Current         QualityMeasurement `json:"current"`
	TasksSinceStart int                `json:"tasks_since_start"`
	ReviewDue       bool               `json:"review_due"`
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
		Event         string    `json:"event"`
		Model         string    `json:"model"`
		Miss          string    `json:"miss"`
		Template      string    `json:"template"`
		Edit          string    `json:"edit"`
		BaselineRate  float64   `json:"baseline_rate"`
		BaselineN     int       `json:"baseline_n"`
		BaselineSince time.Time `json:"baseline_since"`
		BaselineUntil time.Time `json:"baseline_until"`
		Started       time.Time `json:"started"`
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
	if len(wire.Miss) != 2 || wire.Miss[0] != 'X' || wire.Miss[1] < '1' || wire.Miss[1] > '8' {
		return nil, errors.New("context miss must be X1 through X8")
	}
	if wire.BaselineRate < 0 {
		return nil, errors.New("context baseline_rate must not be negative")
	}
	if wire.BaselineN <= 0 {
		return nil, errors.New("context baseline_n must be positive")
	}
	if wire.BaselineSince.IsZero() || wire.BaselineUntil.IsZero() || !wire.BaselineSince.Before(wire.BaselineUntil) {
		return nil, errors.New("context baseline window is invalid")
	}
	if wire.Started.IsZero() || wire.BaselineUntil.After(wire.Started) {
		return nil, errors.New("context started must follow the baseline window")
	}
	return &QualityChange{
		MessageID: m.ID, Model: wire.Model, Miss: wire.Miss, Template: wire.Template, Edit: wire.Edit,
		BaselineRate: wire.BaselineRate, BaselineN: wire.BaselineN,
		BaselineSince: wire.BaselineSince, BaselineUntil: wire.BaselineUntil, Started: wire.Started,
	}, nil
}

// Evaluate compares an equal-length post-change window with the baseline.
func (c QualityChange) Evaluate(metrics QualityChangeMetrics, now time.Time) QualityChangeEvaluation {
	until := c.Started.Add(c.BaselineUntil.Sub(c.BaselineSince))
	current := QualityMeasurement{
		N: metrics.WindowTasks, Since: c.Started, Until: until,
		Complete: metrics.WindowComplete,
		Verified: !now.Before(until) && metrics.WindowComplete && metrics.WindowTasks > 0,
	}
	if current.Verified {
		rate := float64(metrics.WindowFindings) / float64(metrics.WindowTasks)
		current.Rate = &rate
	}
	return QualityChangeEvaluation{
		Change: c, Current: current, TasksSinceStart: metrics.TasksSinceStart,
		ReviewDue: metrics.TasksSinceStart >= QualityChangeTaskThreshold || !now.Before(c.Started.Add(QualityChangeMaxAge)),
	}
}
