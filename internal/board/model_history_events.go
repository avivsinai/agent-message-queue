package board

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
)

type modelEventKind uint8

const (
	modelEventDelivered modelEventKind = iota + 1
	modelEventReviewed
	modelEventAudited
	modelEventFixOf
)

type modelEvent struct {
	kind      modelEventKind
	namespace string
	task      string
	taskLink  bool
	fixOf     string
	messageID string
	// root belongs to the message owner. scopes includes every physical copy
	// that may join a delivery; review routing never changes root.
	root       string
	scopes     []modelEventScope
	at         time.Time
	seat       usage.RosterKey
	sha        string
	size       *string
	pr         int
	head       string
	repository string
	verdict    string
	reviewer   string
	round      int
	findings   []modelEventFinding
	falseDone  bool
	approvedAt time.Time
}

type modelEventFinding struct {
	miss     string
	severity string
	inBrief  bool
}

type modelEventContext struct {
	Event      string                   `json:"event"`
	Task       string                   `json:"task"`
	FixOf      string                   `json:"fix-of"`
	SHA        string                   `json:"sha"`
	Size       string                   `json:"size"`
	PR         *int                     `json:"pr"`
	Head       string                   `json:"head"`
	Repository string                   `json:"repository"`
	Verdict    string                   `json:"verdict"`
	Reviewer   string                   `json:"reviewer"`
	Round      *int                     `json:"round"`
	FalseDone  *bool                    `json:"false_done"`
	Findings   *[]modelEventFindingJSON `json:"findings"`
	ApprovedAt string                   `json:"approved_at"`
}

type modelEventFindingJSON struct {
	Severity string `json:"sev"`
	Miss     string `json:"miss"`
	InBrief  *bool  `json:"in_brief"`
}

// modelEventCandidate identifies work records by their explicit model event
// or by the legacy work kinds and task tags. It never searches message prose.
func modelEventCandidate(m Message) bool {
	if m.ContextError != "" {
		return true
	}
	if value, ok := m.Context["event"]; ok && value != nil {
		name, ok := value.(string)
		if !ok || knownModelEvent(name) {
			return true
		}
	}
	if _, ok := m.Context["fix-of"]; ok || m.Context["task"] != nil {
		return true
	}
	if legacyModelEventKind(m.Kind) {
		return true
	}
	return firstTaskLabel(m.Labels) != "" || firstFixOfLabel(m.Labels) != ""
}

func knownModelEvent(event string) bool {
	return event == "delivered" || event == "reviewed" || event == "audited" || event == "fix-of"
}

func legacyModelEventKind(kind string) bool {
	return kind == "handoff" || kind == "review_request" || kind == "review_response"
}

// parseModelEvent decodes only the typed metadata. An explicit model event is
// strict. A legacy record missing required fields remains unmatched instead
// of gaining a guessed delivery, verdict, or false_done value.
func parseModelEvent(m Message) (modelEvent, error) {
	event, err := decodeModelEvent(m)
	if err == nil || !legacyModelEventKind(m.Kind) || m.Context["event"] != nil || m.ContextError != "" {
		return event, err
	}
	// A bad legacy delivery or verdict cannot cancel a valid, explicit escape.
	return parseLegacyModelEscape(m)
}

// exactTaskEvidence requires the structured task and every ordinary task
// label to agree. A task label alone does not establish the native task key.
func exactTaskEvidence(m Message, task string) bool {
	declared, ok := m.Context["task"].(string)
	if !ok || declared != task || !validModelTaskID(task) {
		return false
	}
	found := false
	for _, label := range m.Labels {
		if strings.HasPrefix(label, "task:fix-of:") {
			continue
		}
		id, ok := strings.CutPrefix(label, "task:")
		if !ok {
			continue
		}
		if id != task {
			return false
		}
		found = true
	}
	return found
}

// incompleteDeliveryEvent retains the cohort fact of a typed delivery even
// when strict model-quality validation rejects it. A missing or invalid SHA
// stays null downstream; this record never enters ModelHistory.Tasks.
func incompleteDeliveryEvent(m Message) (modelEvent, bool) {
	if m.ContextError != "" || m.Context["event"] != "delivered" || m.ID == "" || strings.TrimSpace(m.From) == "" {
		return modelEvent{}, false
	}
	task, ok := m.Context["task"].(string)
	if !ok || !validModelTaskID(task) {
		return modelEvent{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, m.Created)
	if err != nil {
		return modelEvent{}, false
	}
	event := modelEvent{
		kind: modelEventDelivered, namespace: m.Namespace, task: task,
		taskLink: exactTaskEvidence(m, task), messageID: m.ID, at: at.UTC(),
		seat: usage.RosterKey{Session: m.Session, Handle: m.From},
	}
	if sha, ok := m.Context["sha"].(string); ok && validModelSHA(sha) == nil {
		event.sha = sha
	}
	if head, ok := m.Context["head"].(string); ok && validModelSHA(head) == nil {
		event.head = head
	}
	if repository, ok := m.Context["repository"].(string); ok {
		if _, valid := canonicalRetroRepository(repository); valid {
			event.repository = repository
		}
	}
	if pr, ok := m.Context["pr"].(float64); ok && pr > 0 && pr == float64(int(pr)) {
		event.pr = int(pr)
	}
	if size, ok := m.Context["size"].(string); ok && (size == "S" || size == "M" || size == "L") {
		event.size = new(string)
		*event.size = size
	}
	return event, true
}

func decodeModelEvent(m Message) (modelEvent, error) {
	if m.ContextError != "" {
		return modelEvent{}, errors.New("model event context contains duplicate keys")
	}
	if m.ID == "" {
		return modelEvent{}, errors.New("model event has no message ID")
	}
	at, err := time.Parse(time.RFC3339Nano, m.Created)
	if err != nil {
		return modelEvent{}, errors.New("model event has no valid creation timestamp")
	}
	event := ""
	if raw, present := m.Context["event"]; present && raw != nil {
		name, ok := raw.(string)
		if !ok {
			return modelEvent{}, errors.New("model event name is not a string")
		}
		if !knownModelEvent(name) {
			return modelEvent{}, errNotModelEvent
		}
		event = name
	}
	if event == "" && m.Context["fix-of"] != nil {
		event = "fix-of"
	}
	legacy := false
	if event == "" {
		switch m.Kind {
		case "handoff", "review_request":
			event, legacy = "delivered", true
		case "review_response":
			event, legacy = "reviewed", true
		default:
			if firstFixOfLabel(m.Labels) == "" {
				return modelEvent{}, errNotModelEvent
			}
			event = "fix-of"
		}
	}
	var wire modelEventContext
	data, err := json.Marshal(m.Context)
	if err != nil {
		return modelEvent{}, fmt.Errorf("model event context: %w", err)
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return modelEvent{}, fmt.Errorf("model event context: %w", err)
	}
	result := modelEvent{messageID: m.ID, at: at.UTC(), seat: usage.RosterKey{Session: m.Session, Handle: m.From}}
	result.task, err = modelEventTaskID(wire.Task, m.Labels)
	if err != nil {
		return modelEvent{}, err
	}
	if event == "fix-of" {
		result.fixOf = result.task
	}
	if value, present := m.Context["fix-of"]; present {
		fixOf, ok := value.(string)
		if !ok || !validModelTaskID(fixOf) {
			return modelEvent{}, errors.New("fix-of must name a canonical task ID")
		}
		result.fixOf = fixOf
	} else if label := firstFixOfLabel(m.Labels); label != "" {
		result.fixOf = label
	}
	switch event {
	case "delivered":
		result.kind, result.sha, err = modelEventDelivered, wire.SHA, validModelSHA(wire.SHA)
		if err == nil && wire.Head != "" {
			if headErr := validModelSHA(wire.Head); headErr != nil {
				err = errors.New("delivered head must be a full hexadecimal commit ID")
			} else {
				result.head = wire.Head
			}
		}
		if wire.PR != nil {
			if *wire.PR <= 0 {
				err = errors.New("delivered pr must be a positive integer")
			} else {
				result.pr = *wire.PR
			}
		}
		if wire.Repository != "" {
			if _, ok := canonicalRetroRepository(wire.Repository); !ok {
				err = errors.New("delivered repository must be a canonical owner/repo name")
			} else {
				result.repository = wire.Repository
			}
		}
	case "fix-of":
		result.kind = modelEventFixOf
	case "audited":
		result.kind, result.sha, err = modelEventAudited, wire.SHA, validModelSHA(wire.SHA)
	case "reviewed":
		result.kind = modelEventReviewed
		if wire.Verdict != "pass" && wire.Verdict != "fix" && wire.Verdict != "takeover" {
			err = errors.New("reviewed verdict must be pass, fix, or takeover")
		} else if wire.Round == nil || *wire.Round <= 0 {
			err = errors.New("reviewed round must be a positive integer")
		} else if wire.FalseDone == nil {
			err = errors.New("reviewed false_done must be a boolean")
		} else if legacy && wire.Findings == nil {
			err = errNotModelEvent
		} else if !legacy && wire.Findings == nil {
			err = errors.New("reviewed findings must be an array, including when empty")
		} else {
			result.verdict, result.round, result.falseDone = wire.Verdict, *wire.Round, *wire.FalseDone
			if reviewer := strings.TrimSpace(wire.Reviewer); reviewer != "" && fsq.ValidateHandle(reviewer) == nil {
				result.reviewer = reviewer
			}
			// An optional merge SHA binds a land-recorded review to its delivery
			// regardless of timestamp order; older reviews omit it.
			if wire.SHA != "" && validModelSHA(wire.SHA) == nil {
				result.sha = wire.SHA
			}
			// An optional approved_at records the actual final-GO time, distinct
			// from this land-time record. A malformed value stays unknown (zero);
			// it never becomes a fabricated approval time.
			if wire.ApprovedAt != "" {
				if at, perr := time.Parse(time.RFC3339Nano, wire.ApprovedAt); perr == nil {
					result.approvedAt = at
				}
			}
			result.findings, err = parseModelEventFindings(wire.Findings)
		}
	}
	if err != nil {
		return modelEvent{}, err
	}
	if result.kind == modelEventDelivered || result.kind == modelEventReviewed {
		if strings.TrimSpace(m.From) == "" {
			return modelEvent{}, errors.New("model event has no sender seat")
		}
	}
	if wire.Size != "" {
		if wire.Size != "S" && wire.Size != "M" && wire.Size != "L" {
			return modelEvent{}, errors.New("delivery size must be S, M, or L")
		}
		result.size = new(string)
		*result.size = wire.Size
	}
	return result, nil
}

var errNotModelEvent = errors.New("not enough structured model-event evidence")

func parseLegacyModelEscape(m Message) (modelEvent, error) {
	if m.ID == "" {
		return modelEvent{}, errors.New("model escape has no message ID")
	}
	at, err := time.Parse(time.RFC3339Nano, m.Created)
	if err != nil {
		return modelEvent{}, errors.New("model escape has no valid creation timestamp")
	}
	var fixOf string
	if raw, present := m.Context["fix-of"]; present {
		name, ok := raw.(string)
		if !ok || !validModelTaskID(name) {
			return modelEvent{}, errors.New("fix-of must name a canonical task ID")
		}
		fixOf = name
	} else {
		for _, label := range m.Labels {
			id := strings.TrimPrefix(label, "task:fix-of:")
			if id == label || !validModelTaskID(id) {
				continue
			}
			if fixOf != "" && fixOf != id {
				return modelEvent{}, errors.New("conflicting fix-of references")
			}
			fixOf = id
		}
	}
	if fixOf == "" {
		return modelEvent{}, errNotModelEvent
	}
	return modelEvent{kind: modelEventFixOf, task: fixOf, fixOf: fixOf,
		messageID: m.ID, at: at.UTC(), seat: usage.RosterKey{Session: m.Session, Handle: m.From}}, nil
}

func modelEventTaskID(contextTask string, labels []string) (string, error) {
	if contextTask != "" {
		if !validModelTaskID(contextTask) {
			return "", errors.New("task is not a canonical task ID")
		}
		if label := firstTaskLabel(labels); label != "" && label != contextTask {
			return "", errors.New("message task labels disagree")
		}
		return contextTask, nil
	}
	if label := firstTaskLabel(labels); label != "" {
		return label, nil
	}
	if label := firstFixOfLabel(labels); label != "" {
		return label, nil
	}
	return "", errors.New("model event has no canonical task ID")
}

func validModelTaskID(id string) bool {
	if id == "" || len(id) > 128 || id != strings.TrimSpace(id) {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || i > 0 && (c == '-' || c == '_') {
			continue
		}
		return false
	}
	return true
}

func validModelSHA(sha string) error {
	if len(sha) != 40 && len(sha) != 64 {
		return errors.New("delivered or audited sha must be a full hexadecimal commit ID")
	}
	for _, c := range sha {
		if c >= '0' && c <= '9' || c >= 'a' && c <= 'f' {
			continue
		}
		return errors.New("sha must contain only lowercase hexadecimal characters")
	}
	return nil
}

func firstTaskLabel(labels []string) string {
	for _, label := range labels {
		if strings.HasPrefix(label, "task:fix-of:") {
			continue
		}
		if id := strings.TrimPrefix(label, "task:"); id != label && validModelTaskID(id) {
			return id
		}
	}
	return ""
}

func firstFixOfLabel(labels []string) string {
	const prefix = "task:fix-of:"
	for _, label := range labels {
		if id := strings.TrimPrefix(label, prefix); id != label && validModelTaskID(id) {
			return id
		}
	}
	return ""
}

func parseModelEventFindings(input *[]modelEventFindingJSON) ([]modelEventFinding, error) {
	if input == nil {
		return nil, nil
	}
	findings := make([]modelEventFinding, 0, len(*input))
	for _, raw := range *input {
		if !validQualityMiss(raw.Miss) || raw.Severity != "high" && raw.Severity != "med" && raw.Severity != "low" || raw.InBrief == nil {
			return nil, errors.New("reviewed finding has invalid sev, miss, or in_brief")
		}
		findings = append(findings, modelEventFinding{miss: raw.Miss, severity: raw.Severity, inBrief: *raw.InBrief})
	}
	return findings, nil
}
