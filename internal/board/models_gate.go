package board

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// QualityProposalHold reports whether a model and miss have an open proposal
// or a recent declined proposal. The caller owns the proposal freshness rule.
type QualityProposalHold func(model, miss string) bool

// GateTuner decides whether one model and miss meets the tuner threshold.
// Aggregate rows over all teams; size-specific rows would double count them.
// Among equal counts it retains the report's first-seen key order.
func GateTuner(history ModelHistory, openQualityChange bool, openProposal QualityProposalHold) ModelGateResult {
	result := ModelGateResult{Gate: "tuner", Reason: "insufficient_findings"}
	if !history.Report.Window.Covered {
		result.Reason = "history_incomplete"
		return result
	}
	if openQualityChange {
		result.Reason = "open_quality_change"
		return result
	}
	type key struct{ model, miss string }
	type total struct {
		count int
		team  string
	}
	totals := map[key]total{}
	keys := []key{}
	for _, model := range history.Report.Models {
		if model.Model == "" || model.Size != "" && model.Size != "all" || !hasAttributedTasks(model) {
			continue
		}
		for _, miss := range model.Tagged {
			k := key{model: model.Model, miss: miss.Miss}
			current, found := totals[k]
			if !found {
				keys = append(keys, k)
				current.team = model.Team
			} else if current.team != model.Team {
				current.team = ""
			}
			current.count += miss.Count
			totals[k] = current
		}
	}
	held := false
	for _, k := range keys {
		current := totals[k]
		if current.count < ModelsTunerFindingThreshold {
			continue
		}
		if openProposal != nil && openProposal(k.model, k.miss) {
			held = true
			continue
		}
		if current.count > result.Count {
			result.Model, result.Team, result.Miss, result.Count = k.model, current.team, k.miss, current.count
		}
	}
	if result.Count > 0 {
		result.Due, result.Reason = true, ""
	} else if held {
		result.Reason = "open_quality_proposal"
	}
	return result
}

func hasAttributedTasks(model ModelQuality) bool {
	return model.ObservedN > 0 || model.ConfirmedN != nil && *model.ConfirmedN > 0 || model.DeclaredUnconfirmedN != nil && *model.DeclaredUnconfirmedN > 0
}

// SettledModelTasks selects the delivery cohort whose final verdict is pass
// or takeover. Callers apply their model and coverage filters separately.
func SettledModelTasks(tasks []ModelTask, window ModelsWindow) []ModelTask {
	settled := make([]ModelTask, 0, len(tasks))
	for _, task := range tasks {
		if task.DeliveredAt == nil || task.DeliveredAt.Before(window.Since) || !task.DeliveredAt.Before(window.Until) || !modelTaskSettled(task) {
			continue
		}
		settled = append(settled, task)
	}
	return settled
}

// GateAudit decides whether a fixed window's deterministic audit sample still
// has unaudited rows. The worker model named auditor never audits itself.
func GateAudit(history ModelHistory, window ModelsWindow, auditor string) ModelGateResult {
	result := ModelGateResult{Gate: "audit", Reason: "insufficient_tasks"}
	if !window.Covered {
		result.Reason = "history_incomplete"
		return result
	}
	sample := selectAuditTasks(history.Tasks, ModelsAuditTaskThreshold, window, auditor)
	if len(sample) < ModelsAuditTaskThreshold {
		return result
	}
	for _, task := range sample {
		if !task.Audited {
			result.Due, result.Reason = true, ""
			return result
		}
	}
	result.Reason = "window_audited"
	return result
}

// ErrModelSampleInsufficient means a window has fewer than 20 valid tasks.
var ErrModelSampleInsufficient = errors.New("insufficient valid audit tasks")

// SampleTasks returns the same order-independent, duplicate-free sample on
// every run, with audited flags intact. It caps at the valid row count and
// targets 80% first-pass pass and 20% fix or takeover, spread over size groups
// as supply allows. Unknown size is its own group. Audit candidates come from
// SettledModelTasks and need a known first verdict. Unknown or mismatched model
// attribution is ineligible, including a blank model ID.
func SampleTasks(tasks []ModelTask, n int, window ModelsWindow, auditor string) ([]ModelTask, error) {
	if n < ModelsAuditTaskThreshold {
		return nil, fmt.Errorf("audit sample size %d is below %d", n, ModelsAuditTaskThreshold)
	}
	selected := selectAuditTasks(tasks, n, window, auditor)
	if len(selected) < ModelsAuditTaskThreshold {
		return nil, fmt.Errorf("%w: got %d, need %d", ErrModelSampleInsufficient, len(selected), ModelsAuditTaskThreshold)
	}
	return selected, nil
}

type auditCandidate struct {
	task      ModelTask
	canonical string
	order     string
}

func selectAuditTasks(tasks []ModelTask, n int, window ModelsWindow, auditor string) []ModelTask {
	byID := map[string]auditCandidate{}
	for _, task := range SettledModelTasks(tasks, window) {
		if task.SettledAt == nil || !task.SettledAt.Before(window.Until) {
			continue
		}
		if !ModelAttributionUsable(task.Model, task.ModelStatus) || SameModel(task.Model, auditor) || strings.TrimSpace(task.Task) == "" || task.FirstVerdict == nil {
			continue
		}
		verdict := *task.FirstVerdict
		if verdict != "pass" && verdict != "fix" && verdict != "takeover" {
			continue
		}
		canonical, err := json.Marshal(task)
		if err != nil {
			continue
		}
		candidate := auditCandidate{task: task, canonical: string(canonical)}
		if previous, found := byID[task.Task]; found && candidate.canonical >= previous.canonical {
			continue
		}
		byID[task.Task] = candidate
	}

	seed := window.Since.UTC().Format(time.RFC3339Nano) + "/" + window.Until.UTC().Format(time.RFC3339Nano)
	groups := map[string]map[string][]auditCandidate{}
	for id, candidate := range byID {
		// Sample identity is bound only to window and task ID. Auditing or any
		// later evidence must not move another task into the sample.
		sum := sha256.Sum256([]byte(seed + "\x00" + id))
		candidate.order = string(sum[:])
		size := "unknown"
		if candidate.task.Size != nil && strings.TrimSpace(*candidate.task.Size) != "" {
			size = *candidate.task.Size
		}
		bucket := "pass"
		if *candidate.task.FirstVerdict != "pass" {
			bucket = "fix"
		}
		if groups[size] == nil {
			groups[size] = map[string][]auditCandidate{}
		}
		groups[size][bucket] = append(groups[size][bucket], candidate)
	}
	sizes := make([]string, 0, len(groups))
	for size, verdicts := range groups {
		sizes = append(sizes, size)
		for _, candidates := range verdicts {
			slices.SortFunc(candidates, func(a, b auditCandidate) int {
				if order := strings.Compare(a.order, b.order); order != 0 {
					return order
				}
				return strings.Compare(a.canonical, b.canonical)
			})
		}
	}
	slices.Sort(sizes)

	selected := make([]ModelTask, 0, n)
	positions := map[string]int{}
	for i := 0; i < n; i++ {
		verdict := "pass"
		if i%5 == 4 {
			verdict = "fix"
		}
		task, ok := takeAuditCandidate(groups, positions, sizes, i, verdict)
		if !ok {
			if verdict == "pass" {
				verdict = "fix"
			} else {
				verdict = "pass"
			}
			task, ok = takeAuditCandidate(groups, positions, sizes, i, verdict)
		}
		if !ok {
			break
		}
		selected = append(selected, task)
	}
	return selected
}

func takeAuditCandidate(groups map[string]map[string][]auditCandidate, positions map[string]int, sizes []string, offset int, verdict string) (ModelTask, bool) {
	for i := range sizes {
		size := sizes[(offset+i)%len(sizes)]
		key := size + "\x00" + verdict
		position := positions[key]
		candidates := groups[size][verdict]
		if position >= len(candidates) {
			continue
		}
		positions[key] = position + 1
		return candidates[position].task, true
	}
	return ModelTask{}, false
}
