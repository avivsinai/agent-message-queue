package board

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

const (
	ModelsTunerFindingThreshold = 30
	ModelsAuditTaskThreshold    = 20
	qualityProposalLabel        = "quality-proposal"
	qualityProposalSubject      = "Question: Apply one coder-template edit for "
)

// ModelGateResult is the deterministic scheduler decision. Model, Miss and
// Count select the first highest qualifying row for the tuner skill.
type ModelGateResult struct {
	Gate    string          `json:"gate"`
	Due     bool            `json:"due"`
	Reason  string          `json:"reason,omitempty"`
	Model   string          `json:"model,omitempty"`
	Team    string          `json:"team,omitempty"`
	Miss    string          `json:"miss,omitempty"`
	Count   int             `json:"count,omitempty"`
	KeepBar *QualityKeepBar `json:"keep_bar,omitempty"`
}

// AttachQualityChange adds the open template change to the shared report.
// All time bounds come from the published snapshot, not the reader's clock.
func (s Snapshot) AttachQualityChange(report *ModelsReport, now time.Time) error {
	if report == nil {
		return nil
	}
	change, err := s.OpenQualityChange()
	if err != nil || change == nil {
		return err
	}
	if !now.After(change.Started) {
		evaluation := change.Evaluate(QualityChangeMetrics{}, now)
		s.completeQualityVerdict(&evaluation)
		report.QualityChange = &evaluation
		return nil
	}

	observed, err := s.ModelHistory(change.Started, now)
	if err != nil {
		return err
	}
	baselineHistory, err := s.ModelHistory(change.BaselineSince, now)
	if err != nil {
		return err
	}
	// The window is fixed and equal in length to the baseline. 30 settled
	// tasks or 14 days only makes the review due; it never closes the window.
	until := change.Started.Add(time.Duration(change.WindowSeconds) * time.Second)
	if now.Before(until) {
		until = now
	}
	metrics := qualityChangeHistoryMetrics(observed, ModelsWindow{Since: change.Started, Until: until, Covered: observed.Report.Window.Covered}, *change)
	metrics.TasksSinceStart = qualityChangeHistoryMetrics(observed, ModelsWindow{Since: change.Started, Until: now, Covered: true}, *change).WindowTasks
	evaluation := change.Evaluate(metrics, now)
	baselineMetrics := qualityChangeHistoryMetrics(baselineHistory, ModelsWindow{Since: change.BaselineSince, Until: change.BaselineUntil, Covered: baselineHistory.Report.Window.Covered}, *change)
	evaluation.Baseline = qualityMeasurement(change.BaselineSince, change.BaselineUntil, baselineMetrics, now, false)
	evaluation.baselineSet = true
	s.completeQualityVerdict(&evaluation)
	report.QualityChange = &evaluation
	return nil
}

func (s Snapshot) completeQualityVerdict(evaluation *QualityChangeEvaluation) {
	change := evaluation.Change
	if change.KeepBar == nil {
		evaluation.applyQualityVerdict()
		return
	}
	original, proposalCreated, ok := s.qualityProposalKeepBar(change)
	switch {
	case !ok && s.Pruned(change.ProposalID):
		evaluation.proposalPruned = true
	case !ok:
		evaluation.BarChangeCause = "proposal mismatch"
	case !s.qualityProposalApproved(change):
		evaluation.BarChangeCause = "answer"
	case original != *change.KeepBar || s.earlierQualityChange(change):
		evaluation.BarChangeCause = "proposal mismatch"
	case !change.Started.After(proposalCreated) || change.Started.After(change.created) ||
		change.created.After(change.Started.Add(qualityChangeOpenSkew)):
		evaluation.BarChangeCause = "window"
	}
	evaluation.applyQualityVerdict()
}

func (s Snapshot) qualityProposalKeepBar(change QualityChange) (QualityKeepBar, time.Time, bool) {
	for _, message := range s.Messages {
		if message.ID != change.ProposalID || message.Kind != "question" || !slices.Contains(message.Labels, qualityProposalLabel) {
			continue
		}
		raw, err := json.Marshal(message.Context)
		if err != nil {
			return QualityKeepBar{}, time.Time{}, false
		}
		var wire struct {
			Event   string          `json:"event"`
			Model   string          `json:"model"`
			Miss    string          `json:"miss"`
			KeepBar *QualityKeepBar `json:"keep_bar"`
		}
		created, createdErr := time.Parse(time.RFC3339Nano, message.Created)
		if json.Unmarshal(raw, &wire) != nil || createdErr != nil {
			return QualityKeepBar{}, time.Time{}, false
		}
		model, miss := wire.Model, wire.Miss
		if model == "" && miss == "" {
			identity, _ := qualityProposalIdentity(message.Subject)
			model, miss = identity.model, identity.miss
		}
		if wire.Event != "quality-proposal" || !validQualityKeepBar(wire.KeepBar) || !sameQualityModel(model, change.Model) || miss != change.Miss {
			return QualityKeepBar{}, time.Time{}, false
		}
		return *wire.KeepBar, created, true
	}
	return QualityKeepBar{}, time.Time{}, false
}

func (s Snapshot) qualityProposalApproved(change QualityChange) bool {
	for _, message := range s.Messages {
		if message.Kind != "answer" || message.From != "user" || !slices.Contains(message.Refs, change.ProposalID) ||
			strings.TrimSpace(s.messageEnvelope(message.Key).Body) != "Apply edit" {
			continue
		}
		created, err := time.Parse(time.RFC3339Nano, message.Created)
		if err == nil && created.Before(change.Started) {
			return true
		}
	}
	return false
}

func (s Snapshot) earlierQualityChange(change QualityChange) bool {
	for _, message := range s.Messages {
		if message.ID == change.MessageID || message.Kind != "todo" || !slices.Contains(message.Labels, "quality-change") ||
			stringValue(message.Context["proposal_id"]) != change.ProposalID {
			continue
		}
		created, err := time.Parse(time.RFC3339Nano, message.Created)
		if err != nil || created.Before(change.created) {
			return true
		}
	}
	return false
}

func (s Snapshot) qualityKeepBar(report ModelsReport, model, miss string) (QualityKeepBar, error) {
	bar := QualityKeepBar{HistoryWeeks: 4, SwingMultiplier: 2}
	change := QualityChange{Model: model, Miss: miss}
	if report.Window.Since.IsZero() || report.Window.Until.IsZero() || report.Window.Since.After(report.Window.Until.Add(-qualityChangeReviewGrace)) {
		return bar, nil
	}
	// The swing is the mean absolute change between consecutive complete
	// weekly miss rates. Four complete weeks give three changes; fewer weeks
	// leave history insufficient. The running report never supplies a week.
	rates := make([]float64, 0, bar.HistoryWeeks)
	for previous := bar.HistoryWeeks - 1; previous >= 0; previous-- {
		until := report.Window.Since.Add(-time.Duration(previous) * modelReportWindow)
		since := until.Add(-modelReportWindow)
		history, err := s.ModelHistory(since, report.Window.Until)
		if err != nil {
			return bar, err
		}
		metrics := qualityChangeHistoryMetrics(history, ModelsWindow{Since: since, Until: until, Covered: history.Report.Window.Covered}, change)
		measurement := qualityMeasurement(since, until, metrics, report.Window.Until, false)
		if !measurement.Verified || measurement.Rate == nil {
			return bar, nil
		}
		rates = append(rates, *measurement.Rate)
	}
	for i := 1; i < len(rates); i++ {
		bar.WeeklySwing += math.Abs(rates[i] - rates[i-1])
	}
	bar.WeeklySwing /= float64(len(rates) - 1)
	bar.RequiredReduction = bar.SwingMultiplier * bar.WeeklySwing
	bar.HistorySufficient = true
	return bar, nil
}

// qualityChangeHistoryMetrics selects only settled tasks (pass or takeover).
// aggregateModelQuality then retains every review round on those tasks.
func qualityChangeHistoryMetrics(history ModelHistory, window ModelsWindow, change QualityChange) QualityChangeMetrics {
	cohort := make([]ModelTask, 0, len(history.Tasks))
	delivered := 0
	for _, task := range history.Tasks {
		if task.DeliveredAt == nil || !modelTimeInWindow(*task.DeliveredAt, window) || !sameQualityModel(task.Model, change.Model) || !ModelAttributionUsable(task.Model, task.ModelStatus) {
			continue
		}
		delivered++
		cohort = append(cohort, task)
	}
	history.Tasks = SettledModelTasks(cohort, window)
	history.Report.Window = window
	history.Report.Models = aggregateModelQuality(history)
	metrics := qualityChangeReportMetrics(history.Report, change)
	metrics.pendingReviews = delivered - len(history.Tasks)
	return metrics
}

func qualityChangeReportMetrics(report ModelsReport, change QualityChange) QualityChangeMetrics {
	metrics := QualityChangeMetrics{WindowComplete: report.Window.Covered}
	for _, model := range report.Models {
		if !sameQualityModel(model.Model, change.Model) || (model.Size != "" && model.Size != "all") || !hasAttributedTasks(model) {
			continue
		}
		metrics.WindowTasks += model.Tasks.Delivered - model.Tasks.AwaitingReview
		for _, miss := range model.Tagged {
			if miss.Miss == change.Miss {
				metrics.WindowFindings += miss.Count
			}
		}
	}
	return metrics
}

func sameQualityModel(a, b string) bool {
	a, b = NormalizeModelID(a), NormalizeModelID(b)
	return a != "" && a == b
}

// ModelGate evaluates tuner or audit without starting either workflow.
func (s Snapshot) ModelGate(report ModelsReport, gate string, now time.Time) (ModelGateResult, error) {
	result := ModelGateResult{Gate: gate, Reason: "insufficient_findings"}
	switch gate {
	case "audit":
		result.Reason = "insufficient_tasks"
	case "tuner":
	default:
		return result, fmt.Errorf("unknown models gate %q", gate)
	}
	if !report.Window.Covered {
		result.Reason = "history_incomplete"
		return result, nil
	}
	if gate == "tuner" {
		change, err := s.OpenQualityChange()
		if err != nil {
			return result, err
		}
		if change != nil {
			result.Reason = "open_quality_change"
			return result, nil
		}
		if s.hasOpenQualityProposal() {
			result.Reason = "open_quality_proposal"
			return result, nil
		}
	} else {
		tasks := 0
		for _, model := range report.Models {
			if model.Size == "" || model.Size == "all" {
				tasks += model.Tasks.Delivered - model.Tasks.AwaitingReview
			}
		}
		if tasks >= ModelsAuditTaskThreshold {
			result.Due, result.Reason = true, ""
		}
		return result, nil
	}

	unchanged := s.recentUnchangedProposals(now)
	result = GateTuner(ModelHistory{Report: report}, false, func(model, miss string) bool {
		return unchanged[qualityProposalKey{model: model, miss: miss}]
	})
	if result.Due {
		bar, err := s.qualityKeepBar(report, result.Model, result.Miss)
		if err != nil {
			return result, err
		}
		result.KeepBar = &bar
	}
	return result, nil
}

func (s Snapshot) hasOpenQualityProposal() bool {
	for key := range s.openObligations(time.Time{}) {
		m := s.Messages[key]
		if m.Kind == "question" && slices.Contains(m.Labels, qualityProposalLabel) {
			return true
		}
	}
	return false
}

type qualityProposalKey struct{ model, miss string }

func (s Snapshot) recentUnchangedProposals(now time.Time) map[qualityProposalKey]bool {
	proposals := map[string]qualityProposalKey{}
	for _, m := range s.Messages {
		if m.Kind == "question" && slices.Contains(m.Labels, qualityProposalLabel) {
			if key, ok := qualityProposalIdentity(m.Subject); ok {
				proposals[m.ID] = key
			}
		}
	}
	unchanged := map[qualityProposalKey]bool{}
	for _, m := range s.Messages {
		if m.Kind != "answer" || m.From != "user" || len(m.Refs) == 0 || strings.TrimSpace(s.messageEnvelope(m.Key).Body) != "Leave unchanged" {
			continue
		}
		key, ok := proposals[m.Refs[len(m.Refs)-1]]
		if !ok || unchanged[key] {
			continue
		}
		answered, err := time.Parse(time.RFC3339Nano, m.Created)
		if err == nil && !answered.Before(now.Add(-QualityChangeMaxAge)) && !answered.After(now) {
			unchanged[key] = true
		}
	}
	return unchanged
}

func qualityProposalIdentity(subject string) (qualityProposalKey, bool) {
	identity, ok := strings.CutPrefix(subject, qualityProposalSubject)
	if !ok {
		return qualityProposalKey{}, false
	}
	model, miss, ok := strings.Cut(identity, " ")
	if !ok || model == "" || !validQualityMiss(miss) {
		return qualityProposalKey{}, false
	}
	return qualityProposalKey{model: model, miss: miss}, true
}
