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
// Among equal counts it retains the report's row order.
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
	held := false
	for _, model := range history.Report.Models {
		for _, miss := range model.Tagged {
			if miss.Count < ModelsTunerFindingThreshold {
				continue
			}
			if openProposal != nil && openProposal(model.Model, miss.Miss) {
				held = true
				continue
			}
			if miss.Count > result.Count {
				result.Model, result.Team, result.Miss, result.Count = model.Model, model.Team, miss.Miss, miss.Count
			}
		}
	}
	if result.Count > 0 {
		result.Due, result.Reason = true, ""
	} else if held {
		result.Reason = "open_quality_proposal"
	}
	return result
}

// GateAudit decides whether a fixed window has a new 20-task audit sample.
// Once every task in that deterministic sample is audited, the window is done.
func GateAudit(history ModelHistory, window ModelsWindow) ModelGateResult {
	result := ModelGateResult{Gate: "audit", Reason: "insufficient_tasks"}
	if !window.Covered {
		result.Reason = "history_incomplete"
		return result
	}
	previous := selectAuditTasks(history.Tasks, ModelsAuditTaskThreshold, window, true)
	if len(previous) == ModelsAuditTaskThreshold {
		audited := true
		for _, task := range previous {
			audited = audited && task.Audited
		}
		if audited {
			result.Reason = "window_audited"
			return result
		}
	}
	if len(selectAuditTasks(history.Tasks, ModelsAuditTaskThreshold, window, false)) == ModelsAuditTaskThreshold {
		result.Due, result.Reason = true, ""
	}
	return result
}

// ErrModelSampleInsufficient means a window cannot fill a fresh audit sample.
var ErrModelSampleInsufficient = errors.New("insufficient unaudited audit tasks")

// SampleTasks returns an order-independent, duplicate-free sample. It targets
// 80% first-pass passes and 20% fixes, spread over size groups as supply allows.
// Unknown size is its own group. Unknown time/verdict and takeover are excluded.
func SampleTasks(tasks []ModelTask, n int, window ModelsWindow) ([]ModelTask, error) {
	if n < ModelsAuditTaskThreshold {
		return nil, fmt.Errorf("audit sample size %d is below %d", n, ModelsAuditTaskThreshold)
	}
	selected := selectAuditTasks(tasks, n, window, false)
	if len(selected) != n {
		return nil, fmt.Errorf("%w: got %d, need %d", ErrModelSampleInsufficient, len(selected), n)
	}
	return selected, nil
}

type auditCandidate struct {
	task      ModelTask
	canonical string
	order     string
}

// selectAuditTasks also serves GateAudit's check of the previous sample, so
// its includeAudited argument deliberately includes already-audit rows.
func selectAuditTasks(tasks []ModelTask, n int, window ModelsWindow, includeAudited bool) []ModelTask {
	byID := map[string]auditCandidate{}
	for _, task := range tasks {
		if !includeAudited && task.Audited || strings.TrimSpace(task.Task) == "" || task.DeliveredAt == nil || task.FirstVerdict == nil {
			continue
		}
		verdict := *task.FirstVerdict
		if verdict != "pass" && verdict != "fix" || task.DeliveredAt.Before(window.Since) || !task.DeliveredAt.Before(window.Until) {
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
		sum := sha256.Sum256([]byte(seed + "\x00" + id + "\x00" + candidate.canonical))
		candidate.order = string(sum[:])
		size := "unknown"
		if candidate.task.Size != nil && strings.TrimSpace(*candidate.task.Size) != "" {
			size = *candidate.task.Size
		}
		verdict := *candidate.task.FirstVerdict
		if groups[size] == nil {
			groups[size] = map[string][]auditCandidate{}
		}
		groups[size][verdict] = append(groups[size][verdict], candidate)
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
