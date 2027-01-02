package board

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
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
	root           string
	scopes         []modelEventScope
	thread         string
	at             time.Time
	recordedAt     time.Time
	seat           usage.RosterKey
	seatExplicit   bool
	selfAddressed  bool
	seatReason     string
	seatAssignedAt time.Time
	sha            string
	size           *string
	pr             int
	head           string
	repository     string
	mergedAt       *time.Time
	verdict        string
	reviewer       string
	round          int
	findings       []modelEventFinding
	falseDone      bool
	briefChanged   string
	briefOK        bool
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
	MergedAt   string                   `json:"merged_at"`
	Seat       *string                  `json:"seat"`
	Verdict    string                   `json:"verdict"`
	Reviewer   string                   `json:"reviewer"`
	Round      *int                     `json:"round"`
	FalseDone  *bool                    `json:"false_done"`
	Findings   *[]modelEventFindingJSON `json:"findings"`

	BriefChanged any `json:"brief_changed"`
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

func legacyModelDelivery(m Message) bool {
	return m.Context["event"] == nil && (m.Kind == "handoff" || m.Kind == "review_request")
}

type deliveryAssignmentKey struct {
	namespace, root, session, thread, task string
}

type deliveryAssignment struct {
	at   time.Time
	seat string
}

type deliveryAssignmentIndex map[deliveryAssignmentKey][]deliveryAssignment

// deliveryAssignmentIndex retains the assignment history on exact dispatch
// threads. It is used only for deliveries recorded before the optional seat
// field existed; newer events carry their hand-over assignee explicitly.
func (s Snapshot) deliveryAssignmentIndex() deliveryAssignmentIndex {
	index := deliveryAssignmentIndex{}
	for key, obligation := range s.allObligations(time.Time{}) {
		opener := obligation.Opener
		if opener == nil || opener.Kind != format.KindTodo || opener.RawTime.IsZero() || fsq.ValidateHandle(obligation.Owner.Handle) != nil {
			continue
		}
		task, present, err := format.ParseTaskRef(opener.Context)
		if err != nil || !present || opener.Thread != format.DispatchThreadID(task) {
			continue
		}
		message := s.messageEnvelope(key)
		for _, scope := range modelMessageScopes(message) {
			key := deliveryAssignmentKey{namespace: message.Namespace, root: scope.root, session: scope.session, thread: opener.Thread, task: task}
			index[key] = append(index[key], deliveryAssignment{at: opener.RawTime.UTC(), seat: obligation.Owner.Handle})
		}
	}
	return index
}

// assignmentTime returns the latest assignment to seat that was not after the
// delivery. Model use before that assignment belongs to other work.
func (index deliveryAssignmentIndex) assignmentTime(event modelEvent, seat string) time.Time {
	var assigned time.Time
	if seat == "" {
		return assigned
	}
	for _, scope := range event.scopes {
		key := deliveryAssignmentKey{namespace: event.namespace, root: scope.root, session: scope.session, thread: format.DispatchThreadID(event.task), task: event.task}
		for _, candidate := range index[key] {
			if candidate.seat == seat && !candidate.at.After(event.at) && candidate.at.After(assigned) {
				assigned = candidate.at
			}
		}
	}
	return assigned
}

// attribute chooses the last assignment that was not after the delivery.
// Different seats at the same latest assignment time are ambiguous. Without an
// assignment, a builder's reply to another seat credits its sender; a recorder's
// self-addressed event stays unknown. Ambiguity never falls back to the sender.
func (index deliveryAssignmentIndex) attribute(event modelEvent) (string, string) {
	var best deliveryAssignment
	found, ambiguous := false, false
	for _, scope := range event.scopes {
		key := deliveryAssignmentKey{namespace: event.namespace, root: scope.root, session: scope.session, thread: event.thread, task: event.task}
		for _, candidate := range index[key] {
			if candidate.at.After(event.at) {
				continue
			}
			switch {
			case !found || candidate.at.After(best.at):
				best, found, ambiguous = candidate, true, false
			case candidate.at.Equal(best.at) && candidate.seat != best.seat:
				ambiguous = true
			}
		}
	}
	if !found {
		if !event.selfAddressed {
			return event.seat.Handle, ""
		}
		return "", "seat_assignment_missing"
	}
	if ambiguous {
		return "", "seat_assignment_ambiguous"
	}
	return best.seat, ""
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
		switch {
		case legacyModelDelivery(m):
			event, legacy = "delivered", true
		case m.Kind == "review_response":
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
	result := modelEvent{messageID: m.ID, at: at.UTC(), recordedAt: at.UTC(), seat: usage.RosterKey{Session: m.Session, Handle: m.From},
		selfAddressed: len(m.To) == 1 && m.To[0] == m.From}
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
		if wire.MergedAt != "" {
			mergedAt, parseErr := time.Parse(time.RFC3339Nano, wire.MergedAt)
			if parseErr != nil {
				err = errors.New("delivered merged_at must be an RFC3339 timestamp")
			} else {
				mergedAt = mergedAt.UTC()
				result.mergedAt = &mergedAt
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
			result.findings, err = parseModelEventFindings(wire.Findings)
		}
	}
	if err == nil && result.kind == modelEventReviewed {
		briefChanged, ok := wire.BriefChanged.(string)
		if ok && strings.TrimSpace(briefChanged) != "" && result.verdict == "fix" && !result.falseDone && len(result.findings) == 0 {
			result.briefChanged = briefChanged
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
	if result.mergedAt != nil && result.mergedAt.After(result.at) {
		return modelEvent{}, errors.New("delivered merged_at is after the delivery record")
	}
	if result.kind == modelEventDelivered && !legacy && wire.Seat != nil {
		if fsq.ValidateHandle(*wire.Seat) != nil {
			return modelEvent{}, errors.New("delivered seat must be a valid handle")
		}
		result.seat.Handle = *wire.Seat
		result.seatExplicit = true
	}
	if result.kind == modelEventDelivered && result.mergedAt != nil {
		// A merged-PR delivery belongs to the merge-time window even when a
		// later finish records it. Legacy deliveries without merge evidence
		// retain their message-record time and assignment attribution.
		result.at = *result.mergedAt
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
	_, _, err := format.ParseTaskRef(map[string]any{format.TaskRefKey: id})
	return err == nil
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
