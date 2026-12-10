package board

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/reviewaudit"
)

const (
	OwnerAuditBatchSchema   = "amq/board-owner-audit-batch/v1"
	OwnerAuditGateSchema    = "amq/board-owner-audit-gate/v1"
	OwnerAuditLabel         = "owner-audit"
	OwnerAuditDeclinedLabel = "owner-audit-declined"
)

// OwnerAuditBatchFinding is public finding metadata with an optional
// bounded summary, never the review body.
type OwnerAuditBatchFinding struct {
	Index    int    `json:"index"`
	Severity string `json:"sev"`
	Miss     string `json:"miss"`
	InBrief  bool   `json:"in_brief"`
	Summary  string `json:"summary,omitempty"`
}

// OwnerAuditBatch samples one immutable reviewed event.
type OwnerAuditBatch struct {
	Version       int                      `json:"version"`
	Task          string                   `json:"task"`
	ReviewedEvent string                   `json:"reviewed_event"`
	Findings      []OwnerAuditBatchFinding `json:"findings"`
	review        *Message
}

// OwnerAuditQuestion is the read-only batch document for the lead to send.
type OwnerAuditQuestion struct {
	Schema       string          `json:"schema"`
	Subject      string          `json:"subject"`
	Batch        OwnerAuditBatch `json:"batch"`
	Context      map[string]any  `json:"context"`
	QuestionText string          `json:"question_text"`
}

type ownerAuditEvent struct {
	message  Message
	task     string
	verdict  string
	created  time.Time
	findings []OwnerAuditBatchFinding
}

// SelectOwnerAuditBatch picks unaudited findings from one reviewed event,
// preferring pass reviews and using deterministic time and ID tie breaks.
func (s Snapshot) SelectOwnerAuditBatch(maxFindings int) (OwnerAuditBatch, bool) {
	return s.selectOwnerAuditBatch(maxFindings, "")
}

func (s Snapshot) selectOwnerAuditBatch(maxFindings int, preferredVerdict string) (OwnerAuditBatch, bool) {
	if maxFindings <= 0 {
		return OwnerAuditBatch{}, false
	}
	unaudited := map[ownerAuditRef]bool{}
	for _, audit := range s.ProjectOwnerAudits() {
		if audit.ReasonCode == "unaudited" {
			unaudited[ownerAuditRef{namespace: audit.namespace, reviewedEvent: audit.ReviewedEvent, index: audit.Index}] = true
		}
	}
	events := []ownerAuditEvent{}
	for _, message := range s.Messages {
		event, ok := candidateOwnerAuditEvent(message)
		if !ok {
			continue
		}
		event.findings = slices.DeleteFunc(event.findings, func(finding OwnerAuditBatchFinding) bool {
			return !unaudited[ownerAuditRef{namespace: message.Namespace, reviewedEvent: message.ID, index: finding.Index}]
		})
		if len(event.findings) > 0 {
			events = append(events, event)
		}
	}
	if len(events) == 0 {
		return OwnerAuditBatch{}, false
	}
	slices.SortFunc(events, func(a, b ownerAuditEvent) int {
		if preferredVerdict != "" && a.verdict != b.verdict {
			if a.verdict == preferredVerdict {
				return -1
			}
			if b.verdict == preferredVerdict {
				return 1
			}
		}
		if a.verdict != b.verdict {
			if a.verdict == "pass" {
				return -1
			}
			if b.verdict == "pass" {
				return 1
			}
		}
		return cmp.Or(b.created.Compare(a.created), cmp.Compare(a.message.ID, b.message.ID), cmp.Compare(a.message.Namespace, b.message.Namespace))
	})
	selected := events[0]
	batch := OwnerAuditBatch{Version: 1, Task: selected.task, ReviewedEvent: selected.message.ID, Findings: slices.Clone(selected.findings)}
	if len(batch.Findings) > maxFindings {
		batch.Findings = batch.Findings[:maxFindings]
	}
	return batch, true
}

func ownerAuditFindingSummary(finding map[string]any) (string, bool) {
	raw, present := finding["summary"]
	if !present {
		return "", true
	}
	summary, ok := raw.(string)
	if !ok || format.ValidateFindingSummary(summary) != nil {
		return "", false
	}
	return summary, true
}

func ownerAuditSummaryFields(raw any) bool {
	batch, ok := raw.(map[string]any)
	if !ok {
		return false
	}
	findings, ok := batch["findings"].([]any)
	if !ok {
		return false
	}
	for _, raw := range findings {
		finding, ok := raw.(map[string]any)
		if !ok {
			return false
		}
		if _, ok := ownerAuditFindingSummary(finding); !ok {
			return false
		}
	}
	return true
}

func candidateOwnerAuditEvent(message Message) (ownerAuditEvent, bool) {
	event := ownerAuditEvent{message: message}
	if message.ContextError != "" || message.Context["event"] != "reviewed" {
		return event, false
	}
	event.task, _ = message.Context["task"].(string)
	if _, _, err := format.ParseTaskRef(map[string]any{format.TaskRefKey: event.task}); err != nil {
		return event, false
	}
	event.verdict, _ = message.Context["verdict"].(string)
	if event.verdict != "pass" && event.verdict != "fix" {
		return event, false
	}
	event.created, _ = time.Parse(time.RFC3339Nano, message.Created)
	findings, ok := message.Context["findings"].([]any)
	if !ok {
		return event, false
	}
	for i, raw := range findings {
		finding, ok := raw.(map[string]any)
		if !ok {
			return ownerAuditEvent{}, false
		}
		sev, _ := finding["sev"].(string)
		miss, _ := finding["miss"].(string)
		inBrief, boolOK := finding["in_brief"].(bool)
		summary, summaryOK := ownerAuditFindingSummary(finding)
		if (sev != "high" && sev != "med" && sev != "low") || len(miss) != 2 || miss[0] != 'X' || miss[1] < '1' || miss[1] > '8' || !boolOK || !summaryOK {
			return ownerAuditEvent{}, false
		}
		event.findings = append(event.findings, OwnerAuditBatchFinding{Index: i, Severity: sev, Miss: miss, InBrief: inBrief, Summary: summary})
	}
	return event, true
}

// ParseOwnerAuditBatch accepts only a complete, bounded question batch.
func ParseOwnerAuditBatch(context map[string]any) (OwnerAuditBatch, bool) {
	batch := OwnerAuditBatch{}
	raw, ok := context["owner_audit"]
	if !ok {
		return batch, false
	}
	data, err := json.Marshal(raw)
	if err != nil || !ownerAuditSummaryFields(raw) || json.Unmarshal(data, &batch) != nil || batch.Version != 1 || fsq.ValidateMessageFilename(batch.ReviewedEvent+".md") != nil {
		return OwnerAuditBatch{}, false
	}
	if _, _, err := format.ParseTaskRef(map[string]any{format.TaskRefKey: batch.Task}); err != nil || len(batch.Findings) == 0 || len(batch.Findings) > 10 {
		return OwnerAuditBatch{}, false
	}
	seen := map[int]bool{}
	for _, finding := range batch.Findings {
		if finding.Index < 0 || seen[finding.Index] || (finding.Severity != "high" && finding.Severity != "med" && finding.Severity != "low") || len(finding.Miss) != 2 || finding.Miss[0] != 'X' || finding.Miss[1] < '1' || finding.Miss[1] > '8' {
			return OwnerAuditBatch{}, false
		}
		seen[finding.Index] = true
	}
	return batch, true
}

// NewOwnerAuditQuestion prepares exact text. It performs no delivery.
func NewOwnerAuditQuestion(batch OwnerAuditBatch) OwnerAuditQuestion {
	return OwnerAuditQuestion{
		Schema: OwnerAuditBatchSchema, Subject: fmt.Sprintf("Audit %d review findings for %s", len(batch.Findings), batch.Task),
		Batch: batch, Context: batch.Context(), QuestionText: batch.QuestionText(),
	}
}

// Context is the nested batch proof carried by the lead's owner question.
func (batch OwnerAuditBatch) Context() map[string]any {
	findings := make([]any, 0, len(batch.Findings))
	for _, finding := range batch.Findings {
		value := map[string]any{"index": finding.Index, "sev": finding.Severity, "miss": finding.Miss, "in_brief": finding.InBrief}
		if finding.Summary != "" {
			value["summary"] = finding.Summary
		}
		findings = append(findings, value)
	}
	return map[string]any{"owner_audit": map[string]any{
		"version": batch.Version, "task": batch.Task, "reviewed_event": batch.ReviewedEvent, "findings": findings,
	}}
}

// QuestionText gives one a1 decision template and a typed decline label.
func (batch OwnerAuditBatch) QuestionText() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Owner review audit for task %s.\nChoose one disposition for each sampled finding; one decision covers the batch.\n\n", batch.Task)
	for _, finding := range batch.Findings {
		brief := "Not in the brief"
		if finding.InBrief {
			brief = "The brief asked for this"
		}
		name, _ := reviewaudit.MissName(finding.Miss)
		fmt.Fprintf(&b, "- Finding %d: %s severity. %s. %s. Choose agree, false_alarm, or not_worth_it.\n", finding.Index+1, finding.Severity, name, brief)
	}
	dispositions := make([]map[string]any, 0, len(batch.Findings))
	for _, finding := range batch.Findings {
		dispositions = append(dispositions, map[string]any{"index": finding.Index, "disposition": "<agree|false_alarm|not_worth_it>"})
	}
	context := map[string]any{"event": "review_disposition", "version": 1, "task": batch.Task,
		"reviewed_event": batch.ReviewedEvent, "dispositions": dispositions}
	encoded, _ := json.MarshalIndent(context, "", "  ")
	b.WriteString("\nEdit the dispositions to your choices, save as dispositions.json, then answer the audit question:\n\n")
	b.WriteString("```json\n")
	b.Write(encoded)
	b.WriteString("\n```\n\n")
	b.WriteString("```sh\namq reply --me user --id <question-message-id> --kind decision --labels done --context @dispositions.json --body \"Owner review dispositions.\"\n```\n\n")
	fmt.Fprintf(&b, "Reviewed event: %s. Indexes must name that event exactly.\n", batch.ReviewedEvent)
	fmt.Fprintf(&b, "To decline the whole batch:\n```sh\namq reply --me user --id <question-message-id> --kind decision --labels %s,done --body \"Declined this review audit.\"\n```", OwnerAuditDeclinedLabel)
	return b.String()
}
