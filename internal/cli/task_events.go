package cli

import (
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/reviewaudit"
)

func validateOwnerReviewDisposition(context map[string]any, kind, from, root string) error {
	if err := reviewaudit.ValidateEnvelope(context, kind, from); err != nil {
		return UsageError("%v", err)
	}
	if context["event"] == reviewaudit.DecisionEvent {
		return guardOwnerProofWrite(root, from)
	}
	return nil
}

var taskEventFields = map[string][]string{
	"delivered": {"event", "task", "sha", "size"},
	"reviewed":  {"event", "task", "verdict", "round", "findings", "false_done"},
	"audited":   {"event", "task", "findings", "agrees_with_lead"},
}

// validateTaskEvent applies the typed task-event contract only when a
// task:<id> label selects it. Unknown events and unlabelled messages retain
// their existing free-form context. Escape labels always need a valid id.
func validateTaskEvent(context map[string]any, labels []string) error {
	taskID := ""
	for _, label := range labels {
		var id string
		switch {
		case strings.HasPrefix(label, "task:"):
			id = strings.TrimPrefix(label, "task:")
			if taskID != "" {
				return fmt.Errorf("--labels: only one task:<id> label is allowed")
			}
			if !validTaskEventID(id) {
				return fmt.Errorf("--labels: %q has an invalid task id", label)
			}
			taskID = id
		case strings.HasPrefix(label, "fix-of:"):
			id = strings.TrimPrefix(label, "fix-of:")
			if !validTaskEventID(id) {
				return fmt.Errorf("--labels: %q has an invalid task id", label)
			}
		}
	}
	event, _ := context["event"].(string)
	fields, known := taskEventFields[event]
	if taskID == "" || !known {
		return nil
	}
	if err := checkTaskEventFields("context", context, fields...); err != nil {
		return err
	}
	task, ok := context["task"].(string)
	if !ok || !validTaskEventID(task) {
		return fmt.Errorf("context.task: want a valid task id")
	}
	if task != taskID {
		return fmt.Errorf("context.task %q does not match label task:%s", task, taskID)
	}

	switch event {
	case "delivered":
		sha, _ := context["sha"].(string)
		if !format.IsValidCommitOID(sha) {
			return fmt.Errorf("context.sha: want a full lowercase hex commit id")
		}
		size, _ := context["size"].(string)
		if size != "S" && size != "M" && size != "L" {
			return fmt.Errorf("context.size: want S, M, or L")
		}
		if head, present := context["head"]; present {
			headSHA, _ := head.(string)
			if !format.IsValidCommitOID(headSHA) {
				return fmt.Errorf("context.head: want a full lowercase hex commit id")
			}
		}
		if pr, present := context["pr"]; present {
			number, ok := pr.(float64)
			if !ok || number < 1 || math.Trunc(number) != number {
				return fmt.Errorf("context.pr: want a positive integer")
			}
		}
		if repository, present := context["repository"]; present {
			name, _ := repository.(string)
			if !validDeliveryRepository(name) {
				return fmt.Errorf("context.repository: want a canonical owner/repo name")
			}
		}
		if raw, present := context["merged_at"]; present {
			value, _ := raw.(string)
			if _, err := time.Parse(time.RFC3339Nano, value); err != nil {
				return fmt.Errorf("context.merged_at: want an RFC3339 timestamp")
			}
		}
		if seat, present := context["seat"]; present {
			handle, _ := seat.(string)
			if fsq.ValidateHandle(handle) != nil {
				return fmt.Errorf("context.seat: want a valid seat handle")
			}
		}
	case "reviewed":
		verdict, _ := context["verdict"].(string)
		if verdict != "pass" && verdict != "fix" && verdict != "takeover" {
			return fmt.Errorf("context.verdict: want pass, fix, or takeover")
		}
		round, ok := context["round"].(float64)
		if !ok || round < 1 || math.Trunc(round) != round {
			return fmt.Errorf("context.round: want an integer of at least 1")
		}
		if _, ok := context["false_done"].(bool); !ok {
			return fmt.Errorf("context.false_done: want true or false")
		}
		if raw, present := context["brief_changed"]; present {
			briefChanged, ok := raw.(string)
			if !ok || strings.TrimSpace(briefChanged) == "" {
				return fmt.Errorf("context.brief_changed: want a non-empty AMQ message id string")
			}
			findings, findingsOK := context["findings"].([]any)
			if verdict != "fix" || context["false_done"] == true || findingsOK && len(findings) != 0 {
				return fmt.Errorf("context.brief_changed: a message reference requires verdict fix, empty findings, and false_done false")
			}
		}
		if reviewer, present := context["reviewer"]; present {
			handle, _ := reviewer.(string)
			if fsq.ValidateHandle(handle) != nil {
				return fmt.Errorf("context.reviewer: want a valid seat handle")
			}
		}
		return validateTaskEventFindings(context)
	case "audited":
		if agrees := context["agrees_with_lead"]; agrees != nil {
			if _, ok := agrees.(bool); !ok {
				return fmt.Errorf("context.agrees_with_lead: want true, false, or null")
			}
		}
		return validateTaskEventFindings(context)
	}
	return nil
}

func validTaskEventID(id string) bool {
	_, _, err := format.ParseTaskRef(map[string]any{format.TaskRefKey: id})
	return err == nil
}

var deliveryRepositoryRe = regexp.MustCompile(`^[a-z0-9_.-]+/[a-z0-9_.-]+$`)

// validDeliveryRepository accepts only a canonical lowercase owner/repo name,
// matching the board's repository normalization so the retro can join CI.
func validDeliveryRepository(name string) bool {
	return deliveryRepositoryRe.MatchString(name)
}

func checkTaskEventFields(path string, object map[string]any, fields ...string) error {
	for _, field := range fields {
		if _, ok := object[field]; !ok {
			return fmt.Errorf("%s.%s: required", path, field)
		}
	}
	return nil
}

func validateTaskEventFindings(context map[string]any) error {
	findings, ok := context["findings"].([]any)
	if !ok {
		return fmt.Errorf("context.findings: want a list")
	}
	for i, raw := range findings {
		path := fmt.Sprintf("context.findings[%d]", i)
		finding, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: want an object", path)
		}
		if err := checkTaskEventFields(path, finding, "sev", "miss", "in_brief"); err != nil {
			return err
		}
		sev, _ := finding["sev"].(string)
		if sev != "high" && sev != "med" && sev != "low" {
			return fmt.Errorf("%s.sev: want high, med, or low", path)
		}
		miss, _ := finding["miss"].(string)
		if len(miss) != 2 || miss[0] != 'X' || miss[1] < '1' || miss[1] > '8' {
			return fmt.Errorf("%s.miss: want X1 through X8", path)
		}
		if _, ok := finding["in_brief"].(bool); !ok {
			return fmt.Errorf("%s.in_brief: want true or false", path)
		}
		if context["event"] == "reviewed" {
			if err := validateReviewFindingSummary(path, finding); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateReviewFindingSummary(path string, finding map[string]any) error {
	raw, present := finding["summary"]
	if !present {
		return nil
	}
	summary, ok := raw.(string)
	if !ok {
		return fmt.Errorf("%s.summary: want non-blank plain text", path)
	}
	if err := format.ValidateFindingSummary(summary); err != nil {
		return fmt.Errorf("%s.summary: %v", path, err)
	}
	return nil
}
