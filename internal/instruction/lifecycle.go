package instruction

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const (
	LifecycleSchema  = 1
	LifecycleContext = "instruction_lifecycle"

	ActionPromote   = "promote"
	ActionResolve   = "resolve"
	ActionAccept    = "accept"
	ActionSupersede = "supersede"

	ChannelOwnerTerminal = "owner_terminal"
	ChannelAgentSession  = "agent_session"

	StateUnpromoted = "unpromoted"
	StateOpen       = "open"
	StateDone       = "done"
	StateDeviated   = "deviated"
	StateSuperseded = "superseded"
	StateWithdrawn  = "withdrawn"

	TypeInstruction     = "instruction"
	TypeDecision        = "decision"
	TypeStandingOrder   = "standing_order"
	TypeTerminalCapture = "terminal_capture"

	maxDeviationReasonBytes = 64 << 10
)

var (
	ErrConflict      = errors.New("owner instruction lifecycle conflict")
	ErrUnauthorized  = errors.New("actor cannot change this owner instruction")
	ErrInvalidAction = errors.New("invalid owner instruction lifecycle action")
)

// Action is one immutable lifecycle message. MessageID, Created and Reason
// live in the AMQ envelope or body; the remaining fields are its context.
// Channel records which admitted actor path wrote the action. The owner
// channel is an unpinned-terminal convention, not a cryptographic signature.
type Action struct {
	Schema            int    `json:"schema"`
	Operation         string `json:"operation"`
	Actor             string `json:"actor"`
	Channel           string `json:"channel"`
	InstructionID     string `json:"instruction_id"`
	ExpectedID        string `json:"expected_id,omitempty"`
	InstructionSHA256 string `json:"instruction_sha256,omitempty"`
	Assignee          string `json:"assignee,omitempty"`
	Kind              string `json:"kind,omitempty"`
	State             string `json:"state,omitempty"`
	SuccessorID       string `json:"successor_id,omitempty"`
	Promise           int    `json:"promise,omitempty"`
	Due               string `json:"due,omitempty"`
	Trigger           string `json:"trigger,omitempty"`
	EscalationID      string `json:"escalation_id,omitempty"`

	MessageID string    `json:"-"`
	Created   time.Time `json:"-"`
	Reason    string    `json:"-"`
}

// Lifecycle is a projection, not a second record. CurrentID is the promotion,
// origin, or latest terminal action that the next mutation must name.
type Lifecycle struct {
	State        string             `json:"state"`
	Type         string             `json:"type"`
	CurrentID    string             `json:"current_id,omitempty"`
	PromotionID  string             `json:"promotion_id,omitempty"`
	PromotedAt   string             `json:"promoted_at,omitempty"`
	PromotedBy   string             `json:"promoted_by,omitempty"`
	Assignee     string             `json:"assignee,omitempty"`
	Actor        string             `json:"actor,omitempty"`
	ResolutionID string             `json:"resolution_id,omitempty"`
	AcceptedID   string             `json:"accepted_id,omitempty"`
	Reason       string             `json:"reason,omitempty"`
	SuccessorID  string             `json:"successor_id,omitempty"`
	Promises     []Promise          `json:"promises,omitempty"`
	Imported     *ImportedLifecycle `json:"imported,omitempty"`
}

// Projection is one original record and its derived lifecycle.
type Projection struct {
	Record    Record    `json:"record"`
	Lifecycle Lifecycle `json:"lifecycle"`
	Err       error     `json:"-"`
	ErrorCode string    `json:"error_code,omitempty"`
	recordErr error
}

type ownerMessage struct {
	message      format.Message
	senderOutbox bool
}

// Project reads the original and every linked owner action. Duplicate copies
// must agree; malformed or divergent history is an error, never an open state.
func Project(root *fsq.DeliveryRoot, namespace, id string) (Record, Lifecycle, error) {
	record, err := Lookup(root, namespace, id)
	if err != nil {
		return Record{}, Lifecycle{}, err
	}
	history, err := scanInstructionHistory(root)
	if err != nil {
		return Record{}, Lifecycle{}, err
	}
	if err := history.recordErrors[id]; err != nil {
		return record, Lifecycle{}, err
	}
	lifecycle, err := projectMessages(root, record, history.messages)
	return record, lifecycle, err
}

// ProjectAll projects every original owner-instruction ID in one history scan.
// Per-record failures stay on their Projection; only a history failure is returned.
func ProjectAll(root *fsq.DeliveryRoot) ([]Projection, error) {
	return projectAll(root)
}

// ProjectOpen projects open promoted or imported records.
// Candidate records use the per-record lookup.
func ProjectOpen(root *fsq.DeliveryRoot) ([]Projection, error) {
	return projectRetained(root, false)
}

// ProjectRetained projects promoted or imported records that remain on the owner board:
// open instructions and deviations, including owner-accepted deviations.
func ProjectRetained(root *fsq.DeliveryRoot) ([]Projection, error) {
	return projectRetained(root, true)
}

func projectRetained(root *fsq.DeliveryRoot, includeDeviations bool) ([]Projection, error) {
	history, lifecycle, err := scanInstructionHistoryForOpen(root)
	if err != nil {
		return nil, err
	}
	if !lifecycle {
		return []Projection{}, nil
	}
	candidates := map[string]bool{}
	for id := range history.importIDs {
		candidates[id] = true
	}
	for _, stored := range history.messages {
		if _, lifecycle := stored.message.Header.Context[LifecycleContext]; lifecycle && len(stored.message.Header.Refs) > 0 {
			candidates[stored.message.Header.Refs[0]] = true
		}
	}
	ids := make([]string, 0, len(candidates))
	for id := range candidates {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return projectHistoryRecords(root, history, ids, true, includeDeviations)
}

// projectAll reads one header-filtered history snapshot, then projects every
// original owner instruction or capture. Per-record failures set Projection.Err;
// only a whole-history scan failure returns an error.
func projectAll(root *fsq.DeliveryRoot) ([]Projection, error) {
	history, err := scanInstructionHistory(root)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(history.recordIDs)+len(history.importIDs))
	for id := range history.recordIDs {
		ids = append(ids, id)
	}
	for id := range history.importIDs {
		if !history.recordIDs[id] {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return projectHistoryRecords(root, history, ids, false, false)
}

func projectHistoryRecords(root *fsq.DeliveryRoot, history instructionHistory, ids []string, openOnly, includeDeviations bool) ([]Projection, error) {
	out := make([]Projection, 0, len(ids))
	for _, id := range ids {
		record, err := Lookup(root, root.Base(), id)
		if errors.Is(err, ErrNotRecord) && !history.requiredIDs[id] {
			continue
		}
		if errors.Is(err, ErrUnsupportedProof) && history.importIDs[id] {
			continue
		}
		projection := Projection{Record: Record{MessageID: id, Namespace: root.Base(), ID: QualifiedID(root.Base(), id)}}
		projection.ErrorCode = projectionErrorCode(err)
		if err != nil {
			if openOnly {
				if errors.Is(err, ErrNotFound) || errors.Is(err, ErrNotRecord) || errors.Is(err, ErrUnsupportedProof) {
					continue
				}
				if (errors.Is(err, ErrInvalidProof) || errors.Is(err, ErrNotOwner)) && history.importIDs[id] {
					projection.Err = fmt.Errorf("lookup %s: %w", id, err)
					projection.Record.Kind = format.KindStatus
					projection.Record.Type = "owner_import"
					projection.Lifecycle.Type = "owner_import"
					out = append(out, projection)
					continue
				}
				return nil, fmt.Errorf("lookup %s: %w", id, err)
			}
			projection.Err = fmt.Errorf("lookup %s: %w", id, err)
			projection.recordErr = projection.Err
			out = append(out, projection)
			continue
		}
		projection.Record = record
		if recordErr := history.recordErrors[id]; recordErr != nil {
			projection.Err = recordErr
			projection.recordErr = recordErr
		} else {
			projection.Lifecycle, projection.Err = projectMessages(root, record, history.messages)
		}
		projection.ErrorCode = projectionErrorCode(projection.Err)
		if openOnly {
			retainedState := projection.Lifecycle.State == StateOpen || includeDeviations && projection.Lifecycle.State == StateDeviated
			retainedOrigin := projection.Lifecycle.PromotionID != "" || projection.Lifecycle.Imported != nil
			if projection.Err == nil && (!retainedState || !retainedOrigin) {
				continue
			}
			if projection.Err != nil {
				promoted, promotionErr := projectPromotionOnly(root, record, history.messages)
				if promotionErr != nil || promoted.PromotionID == "" {
					continue
				}
				projection.Lifecycle.Type = promoted.Type
				projection.Lifecycle.CurrentID = promoted.CurrentID
				projection.Lifecycle.PromotionID = promoted.PromotionID
				projection.Lifecycle.PromotedAt = promoted.PromotedAt
				projection.Lifecycle.PromotedBy = promoted.PromotedBy
				projection.Lifecycle.Assignee = promoted.Assignee
			}
		}
		out = append(out, projection)
	}
	return out, nil
}

func projectPromotionOnly(root *fsq.DeliveryRoot, record Record, messages []ownerMessage) (Lifecycle, error) {
	for _, stored := range messages {
		raw, present := stored.message.Header.Context[LifecycleContext]
		if !present {
			continue
		}
		object, ok := raw.(map[string]any)
		if !ok || object["operation"] != ActionPromote || !slices.Contains(stored.message.Header.Refs, record.MessageID) {
			continue
		}
		promoted, err := projectMessagesVisited(root, record, []ownerMessage{stored}, map[string]bool{})
		if err == nil && promoted.PromotionID != "" {
			return promoted, nil
		}
	}
	return Lifecycle{}, fmt.Errorf("%w: no valid promotion", ErrConflict)
}

func projectionErrorCode(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrNotFound):
		return "not_found"
	case errors.Is(err, ErrUnauthorized):
		return "unauthorized"
	case errors.Is(err, ErrInvalidAction):
		return "invalid_action"
	case errors.Is(err, ErrNotRecord):
		return "not_record"
	case errors.Is(err, ErrNotOwner):
		return "not_owner"
	case errors.Is(err, ErrInvalidProof):
		return "invalid_proof"
	case errors.Is(err, ErrUnsupportedProof):
		return "unsupported_proof"
	default:
		return "conflict"
	}
}

// Apply scans before taking the evidence lock. Under the lock it processes
// only new filenames, validates the new message, and commits its references.
// Replaying the same normalized action under its ID is a no-op; reusing an ID
// for another action fails. An agent action's ID is the stamp of its first
// attempt plus a suffix derived from its content (see lifecycleSuffix), so a
// retry finds its sender copy whose owner delivery failed by name, from one
// listing of the sender folder that opens no other file. The returned ID
// names the committed action.
func Apply(root *fsq.DeliveryRoot, action Action) (Record, Lifecycle, string, error) {
	callerID, suffix := action.MessageID, ""
	if action.Actor != thread.HumanHandle {
		var err error
		if suffix, err = lifecycleSuffix(action); err != nil {
			return Record{}, Lifecycle{}, "", err
		}
		if callerID != "" && !strings.HasSuffix(callerID, suffix) {
			return Record{}, Lifecycle{}, "", fmt.Errorf("%w: an agent action ID must be empty or derived from the action", ErrInvalidAction)
		}
		action.MessageID = action.Created.UTC().Format(fsq.IDStampLayout) + suffix
	}
	if err := validateActionIdentity(action); err != nil {
		return Record{}, Lifecycle{}, "", err
	}
	newMessage, err := actionMessage(action)
	if err != nil {
		return Record{}, Lifecycle{}, "", err
	}
	data, err := newMessage.MarshalPreserveBody()
	if err != nil {
		return Record{}, Lifecycle{}, "", err
	}
	roundTrip, err := format.ParseMessage(data)
	if err != nil || !reflect.DeepEqual(roundTrip, newMessage) {
		return Record{}, Lifecycle{}, "", fmt.Errorf("%w: action does not round-trip exactly", ErrInvalidAction)
	}
	history, err := scanInstructionHistory(root)
	if err != nil {
		return Record{}, Lifecycle{}, "", err
	}
	var record Record
	var lifecycle Lifecycle
	var committedID string
	err = WithOwnerEvidenceLock(root, func() error {
		if err := refreshInstructionHistory(root, &history); err != nil {
			return err
		}
		revalidateLifecycleSenders(root, &history)
		if err := history.recordErrors[action.InstructionID]; err != nil {
			return err
		}
		waiting := false
		if action.Actor != thread.HumanHandle {
			existing, err := agentActionName(root, action.Actor, suffix)
			if err != nil {
				return err
			}
			if existing != "" && existing != action.MessageID {
				action.MessageID = existing
				if newMessage, err = actionMessage(action); err != nil {
					return err
				}
				if data, err = newMessage.MarshalPreserveBody(); err != nil {
					return err
				}
			}
			if callerID != "" && callerID != action.MessageID {
				return fmt.Errorf("%w: an agent action ID must be empty or derived from the action", ErrInvalidAction)
			}
			waiting = existing != ""
		}
		for _, stored := range history.messages {
			if stored.message.Header.ID != action.MessageID {
				continue
			}
			if !reflect.DeepEqual(stored.message, newMessage) {
				normalized, err := normalizeAction(action)
				if err != nil || !sameStoredLifecycle(stored.message, normalized) {
					return fmt.Errorf("%w: action ID %s has different content", ErrConflict, action.MessageID)
				}
			}
			if !stored.senderOutbox {
				return fmt.Errorf("%w: action %s has no committed sender outbox copy", ErrConflict, action.MessageID)
			}
			var lookupErr error
			record, lookupErr = Lookup(root, root.Base(), action.InstructionID)
			if lookupErr != nil {
				return lookupErr
			}
			if record.Import != nil {
				return ErrUnsupportedProof
			}
			lifecycle, lookupErr = projectMessages(root, record, history.messages)
			committedID = action.MessageID
			return lookupErr
		}
		commit, commitAction, pending := newMessage, action, false
		if waiting {
			message, stored, err := waitingLifecycleCopy(root, action)
			if err != nil {
				return err
			}
			commit, commitAction, pending = message, stored, true
			if data, err = message.MarshalPreserveBody(); err != nil {
				return err
			}
		}
		var err error
		record, lifecycle, err = validateLifecycleCandidate(root, history, commit, commitAction)
		if err != nil {
			return err
		}
		id := commit.Header.ID
		outbox := fsq.MailboxRootRelativePath(action.Actor, fsq.MailboxOutboxSent)
		if action.Actor == thread.HumanHandle {
			if _, err := root.WriteFileAtomic(outbox, id+".md", data, 0o600); err != nil {
				return err
			}
			committedID = id
			return nil
		}
		if !pending {
			if err := root.EnsureAgentDirsSynced(action.Actor); err != nil {
				return err
			}
			// Owner-inbox delivery is the commit point. The sender copy must exist
			// first so a reader never caches delivery with no sender proof.
			if _, err := root.WriteFileAtomic(outbox, id+".md", data, 0o600); err != nil {
				return err
			}
		}
		if _, err := fsq.DeliverToInbox(root, thread.HumanHandle, id+".md", data); err != nil {
			return fmt.Errorf("lifecycle action %s was not delivered to the owner inbox; retry the same action to deliver it: %w", id, err)
		}
		committedID = id
		return nil
	})
	if err != nil {
		return record, Lifecycle{}, "", err
	}
	return record, lifecycle, committedID, nil
}

// validateLifecycleCandidate projects history plus one candidate action and
// runs every write-time check. A new action and a waiting sender copy both
// pass here immediately before owner delivery.
func validateLifecycleCandidate(root *fsq.DeliveryRoot, history instructionHistory, message format.Message, action Action) (Record, Lifecycle, error) {
	record, err := Lookup(root, root.Base(), action.InstructionID)
	if err != nil {
		return Record{}, Lifecycle{}, err
	}
	if record.Import != nil {
		return Record{}, Lifecycle{}, ErrUnsupportedProof
	}
	if action.Operation == ActionSupersede {
		// The successor must be native evidence for this write as well.
		if successor, lookupErr := Lookup(root, root.Base(), action.SuccessorID); lookupErr == nil && successor.Import != nil {
			return Record{}, Lifecycle{}, ErrUnsupportedProof
		}
	}
	candidateMessages := append(append([]ownerMessage(nil), history.messages...), ownerMessage{message: message, senderOutbox: true})
	slices.SortFunc(candidateMessages, compareOwnerMessages)
	lifecycle, err := projectMessages(root, record, candidateMessages)
	if err != nil {
		return Record{}, Lifecycle{}, err
	}
	if action.Operation == ActionPromiseRedate {
		if err := validatePromiseEscalation(root, action, lifecycle); err != nil {
			return Record{}, Lifecycle{}, err
		}
		// Write-only bound: the candidate lifecycle holds the new entry, so
		// a stored history past the limit refuses here, not in any reader.
		if err := checkPromiseHistoryBound(lifecycle, action.Promise); err != nil {
			return Record{}, Lifecycle{}, err
		}
	}
	return record, lifecycle, nil
}

// lifecycleSuffix names an agent lifecycle action by its actor, instruction,
// expected ID, operation and normalized content, without its ID or creation
// time. The hash input is a JSON array of strings, so field boundaries are
// unambiguous.
func lifecycleSuffix(action Action) (string, error) {
	// The ID and creation time are not part of the identity; placeholders
	// let the shared envelope validation run before the ID exists.
	action.MessageID = "derive"
	if action.Created.IsZero() {
		action.Created = time.Unix(0, 0)
	}
	normalized, err := normalizeAction(action)
	if err != nil {
		return "", err
	}
	fields, err := json.Marshal(normalized)
	if err != nil {
		return "", err
	}
	identity, err := json.Marshal([]string{"amq-instruction-lifecycle-v1", string(fields), normalized.Reason})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(identity)
	return "_lifecycle_" + hex.EncodeToString(digest[:16]), nil
}

// agentActionName lists the actor's sender folder once, by name only, for
// the one copy of the action with this suffix. It opens no file. Two
// matching names are a conflict; neither is chosen.
func agentActionName(root *fsq.DeliveryRoot, actor, suffix string) (string, error) {
	found := ""
	err := root.ScanDirNames(fsq.MailboxRootRelativePath(actor, fsq.MailboxOutboxSent), func(name string) error {
		stamp, ok := strings.CutSuffix(name, suffix+".md")
		if !ok || len(stamp) != len(fsq.IDStampLayout) {
			return nil
		}
		if _, ok := fsq.IDTime(stamp + suffix); !ok {
			return nil
		}
		if found != "" {
			return fmt.Errorf("%w: sender copies %s and %s name one lifecycle action", ErrConflict, found, stamp+suffix)
		}
		found = stamp + suffix
		return nil
	})
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return found, err
}

// normalizeAction returns the action as a reader decodes it from its message.
func normalizeAction(action Action) (Action, error) {
	message, err := actionMessage(action)
	if err != nil {
		return Action{}, err
	}
	return decodeAction(message, message.Header.Context[LifecycleContext])
}

// waitingLifecycleCopy reads the actor's sender copy under the action's ID,
// which Apply calls only when the listing found that name and the owner
// history lacks it: a copy whose owner delivery failed. A file there that
// holds another action is a conflict.
func waitingLifecycleCopy(root *fsq.DeliveryRoot, action Action) (format.Message, Action, error) {
	normalized, err := normalizeAction(action)
	if err != nil {
		return format.Message{}, Action{}, err
	}
	id := action.MessageID
	message, err := format.ReadMessageFileRoot(root, filepath.Join(fsq.MailboxRootRelativePath(action.Actor, fsq.MailboxOutboxSent), id+".md"))
	if err != nil {
		return format.Message{}, Action{}, fmt.Errorf("read undelivered lifecycle action %s: %w", id, err)
	}
	if message.Header.ID != id {
		return format.Message{}, Action{}, fmt.Errorf("%w: filename and message ID differ for %s.md", ErrConflict, id)
	}
	raw, present := message.Header.Context[LifecycleContext]
	if !present {
		return format.Message{}, Action{}, fmt.Errorf("%w: action ID %s already names another sender message", ErrConflict, id)
	}
	stored, err := decodeAction(message, raw)
	if err != nil {
		return format.Message{}, Action{}, fmt.Errorf("%w: action ID %s already names another sender message: %v", ErrConflict, id, err)
	}
	if !sameLifecycleContent(stored, normalized) {
		return format.Message{}, Action{}, fmt.Errorf("%w: undelivered action %s has different content", ErrConflict, id)
	}
	return message, stored, nil
}

// sameStoredLifecycle reports whether a stored lifecycle message holds the
// normalized action want, apart from its ID and creation time.
func sameStoredLifecycle(message format.Message, want Action) bool {
	raw, present := message.Header.Context[LifecycleContext]
	if !present {
		return false
	}
	stored, err := decodeAction(message, raw)
	return err == nil && sameLifecycleContent(stored, want)
}

func sameLifecycleContent(a, b Action) bool {
	a.MessageID, b.MessageID = "", ""
	a.Created, b.Created = time.Time{}, time.Time{}
	return reflect.DeepEqual(a, b)
}

// validatePromiseEscalation checks the third and later re-date against the
// owner-visible thread state in the same locked history as the instruction.
func validatePromiseEscalation(root *fsq.DeliveryRoot, action Action, projected Lifecycle) error {
	index := slices.IndexFunc(projected.Promises, func(promise Promise) bool { return promise.Number == action.Promise })
	if index < 0 || len(projected.Promises[index].History) < 3 {
		return nil
	}
	refuse := func(reason string) error {
		return fmt.Errorf("%w: promise escalation %s", ErrConflict, reason)
	}
	scanRoots := []thread.ScanRoot{{Root: root.Base(), Agents: []string{thread.HumanHandle, action.Actor}}}
	scan, err := thread.CollectAll(scanRoots, time.Time{}, nil, nil)
	if err != nil {
		return refuse("question state could not be read")
	}
	var question *thread.Entry
	for index := range scan.Entries {
		if scan.Entries[index].ID == action.EscalationID {
			question = &scan.Entries[index]
			break
		}
	}
	if question == nil {
		return refuse("question is missing")
	}
	if question.Kind != format.KindQuestion || question.From != action.Actor || !slices.Equal(question.To, []string{thread.HumanHandle}) {
		return refuse("must be from the assignee to the owner")
	}
	taskRef, present, err := format.ParseTaskRef(question.Context)
	if err != nil || !present || taskRef != action.InstructionID {
		return refuse("question has a different task_ref")
	}
	decision, present, err := format.ParseDecision(question.Context)
	if err != nil || !present || len(decision.Options) != 2 {
		return refuse("question must offer exactly GO and NO GO")
	}
	first, second := decision.Options[0].Label, decision.Options[1].Label
	if (first != "GO" || second != "NO GO") && (first != "NO GO" || second != "GO") {
		return refuse("question must offer exactly GO and NO GO")
	}
	entries := make([]thread.Entry, 0, len(scan.Entries))
	for _, candidate := range scan.Entries {
		if candidate.Thread == question.Thread {
			entries = append(entries, candidate)
		}
	}
	reduction := thread.ReduceObligations(scanRoots, entries, time.Time{}, nil)
	if len(reduction.Ambiguous) != 0 || len(reduction.Unresolved) != 0 || len(reduction.Deferred) != 0 {
		return refuse("question state is indeterminate")
	}
	for _, obligation := range reduction.Obligations {
		if obligation.Opener.ID == action.EscalationID {
			if !obligation.Open() {
				return refuse("question is answered or settled")
			}
			return nil
		}
	}
	return refuse("question is not open")
}

func validateActionIdentity(action Action) error {
	if action.MessageID == "" || fsq.ValidateMessageFilename(action.MessageID+".md") != nil || action.Created.IsZero() {
		return fmt.Errorf("%w: action ID and creation time are required", ErrInvalidAction)
	}
	if err := fsq.ValidateMessageFilename(action.InstructionID + ".md"); err != nil {
		return fmt.Errorf("%w: instruction ID: %v", ErrInvalidAction, err)
	}
	if err := fsq.ValidateHandle(action.Actor); err != nil {
		return fmt.Errorf("%w: actor: %v", ErrInvalidAction, err)
	}
	switch action.Channel {
	case ChannelOwnerTerminal:
		if action.Actor != thread.HumanHandle {
			return fmt.Errorf("%w: owner terminal actor must be %q", ErrUnauthorized, thread.HumanHandle)
		}
	case ChannelAgentSession:
		if action.Actor == thread.HumanHandle {
			return fmt.Errorf("%w: agent session cannot use the reserved owner actor", ErrUnauthorized)
		}
	default:
		return fmt.Errorf("%w: unknown actor channel", ErrInvalidAction)
	}
	return nil
}

func actionMessage(action Action) (format.Message, error) {
	var raw map[string]any
	data, err := json.Marshal(action)
	if err != nil {
		return format.Message{}, err
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return format.Message{}, err
	}
	refs := actionRefs(action)
	return format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: action.MessageID,
		From: action.Actor, To: []string{thread.HumanHandle}, Thread: CaptureThread,
		Created: action.Created.UTC().Format(time.RFC3339Nano), Refs: refs,
		Kind: format.KindEvent, Priority: format.PriorityLow, Notify: format.NotifyPassive,
		Context: map[string]any{LifecycleContext: raw}}, Body: action.Reason}, nil
}

func actionRefs(action Action) []string {
	values := []string{action.InstructionID}
	if action.Operation == ActionResolve || action.Operation == ActionAccept || action.Operation == ActionSupersede || promiseOperation(action.Operation) {
		values = append(values, action.ExpectedID)
	}
	if action.Operation == ActionSupersede {
		values = append(values, action.SuccessorID)
	}
	if action.Operation == ActionPromiseRedate && action.EscalationID != "" {
		values = append(values, action.EscalationID)
	}
	refs := make([]string, 0, len(values))
	for _, value := range values {
		if !slices.Contains(refs, value) {
			refs = append(refs, value)
		}
	}
	return refs
}

type instructionHistory struct {
	messages      []ownerMessage
	recordIDs     map[string]bool
	importIDs     map[string]bool
	requiredIDs   map[string]bool
	recordErrors  map[string]error
	messageErrors map[string]error
	byID          map[string]ownerMessage
	files         map[string]bool
	headers       map[string]format.Header
	fullMessages  map[string]format.Message
	dirtyMessages bool
}

func newInstructionHistory() instructionHistory {
	return instructionHistory{recordIDs: map[string]bool{}, importIDs: map[string]bool{}, requiredIDs: map[string]bool{},
		recordErrors: map[string]error{}, messageErrors: map[string]error{}, byID: map[string]ownerMessage{},
		files: map[string]bool{}, headers: map[string]format.Header{}, fullMessages: map[string]format.Message{}}
}

func readOwnerMessages(root *fsq.DeliveryRoot) ([]ownerMessage, error) {
	history, err := scanInstructionHistory(root)
	return history.messages, err
}

func scanInstructionHistory(root *fsq.DeliveryRoot) (instructionHistory, error) {
	history := newInstructionHistory()
	if err := refreshInstructionHistory(root, &history); err != nil {
		return instructionHistory{}, err
	}
	return history, nil
}

// scanInstructionHistoryForOpen reuses headers only for one settled device,
// inode and ctime identity. Recent or replaced files are always read.
func scanInstructionHistoryForOpen(root *fsq.DeliveryRoot) (instructionHistory, bool, error) {
	history := newInstructionHistory()
	cache := loadInstructionHeaderCache(root)
	seen := map[string]bool{}
	found := false
	for _, leaf := range []fsq.MailboxLeaf{fsq.MailboxInboxNew, fsq.MailboxInboxCur, fsq.MailboxOutboxSent} {
		dir := fsq.MailboxRootRelativePath(thread.HumanHandle, leaf)
		entries, err := root.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return instructionHistory{}, false, err
		}
		versions, err := root.OpenVersionDir(dir)
		if err != nil {
			return instructionHistory{}, false, err
		}
		defer func() { _ = versions.Close() }()
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || filepath.Ext(name) != ".md" || strings.HasPrefix(name, ".") {
				continue
			}
			cacheKey := filepath.Join(string(leaf), name)
			seen[cacheKey] = true
			path := filepath.Join(dir, name)
			version, stable, err := versions.Version(name)
			if err != nil {
				return instructionHistory{}, false, fmt.Errorf("stat owner instruction history %s: %w", name, err)
			}
			flags, cached := cache.Entries[cacheKey]
			if cached {
				previous, complete := fsq.FileVersionFromFields(flags.File)
				cached = complete && stable && previous == version
			}
			if !cached {
				file, _, err := versions.Open(name)
				if err != nil {
					return instructionHistory{}, false, fmt.Errorf("read owner instruction history %s: %w", name, err)
				}
				opened, _, openedErr := fsq.OpenVersion(file, time.Now())
				header, err := format.ReadHeader(file)
				_ = file.Close()
				if err != nil {
					return instructionHistory{}, false, fmt.Errorf("read owner instruction history %s: %w", name, err)
				}
				history.headers[path] = header
				_, lifecycle := header.Context[LifecycleContext]
				_, capture := header.Context[CaptureContext]
				_, imported := header.Context[ImportContext]
				flags = instructionHeaderFlags{Lifecycle: lifecycle || slices.Contains(header.Labels, "standing-order-withdrawn"),
					Capture: capture, Import: imported, File: version.Fields()}
				// Keep only a settled version, as fsq.VersionCache does. A
				// second write in the same timestamp tick can leave every
				// field of an unsettled version equal.
				// Cache only when the listed version names the same file whose
				// descriptor supplied the header bytes. A directory swap can make
				// the path and held directory name different files.
				if stable && openedErr == nil && opened == version {
					cache.put(cacheKey, flags)
				} else {
					cache.drop(cacheKey)
				}
			}
			if !flags.Lifecycle && !flags.Import {
				continue
			}
			if _, preRead := history.fullMessages[path]; !preRead {
				file, info, err := versions.Open(name)
				if err != nil {
					return instructionHistory{}, false, fmt.Errorf("read owner instruction history %s: %w", name, err)
				}
				opened, _, openedErr := fsq.OpenVersion(file, time.Now())
				var data []byte
				if info.Size() <= format.MaxMessageSize {
					data, err = io.ReadAll(io.LimitReader(file, format.MaxMessageSize+1))
				} else {
					err = fmt.Errorf("%w: %d bytes", format.ErrMessageTooLarge, info.Size())
				}
				_ = file.Close()
				if err != nil {
					return instructionHistory{}, false, fmt.Errorf("read owner instruction history %s: %w", name, err)
				}
				message, err := format.ParseMessage(data)
				if err != nil {
					return instructionHistory{}, false, fmt.Errorf("read owner instruction history %s: %w", name, err)
				}
				history.headers[path] = message.Header
				history.fullMessages[path] = message
				if openedErr != nil || opened != version {
					cache.drop(cacheKey)
				}
			}
			history.files[path] = true
			if err := history.readUserFile(root, leaf, name); err != nil {
				return instructionHistory{}, false, err
			}
			if _, lifecycle := history.headers[path].Context[LifecycleContext]; lifecycle {
				found = true
			}
			if _, imported := history.headers[path].Context[ImportContext]; imported {
				found = true
			}
		}
	}
	rebuildInstructionMessages(&history)
	rebuildInstructionErrors(&history)
	cache.save(root.Base(), seen)
	return history, found, nil
}

func refreshInstructionHistory(root *fsq.DeliveryRoot, history *instructionHistory) error {
	for _, leaf := range []fsq.MailboxLeaf{fsq.MailboxInboxNew, fsq.MailboxInboxCur, fsq.MailboxOutboxSent} {
		dir := fsq.MailboxRootRelativePath(thread.HumanHandle, leaf)
		entries, err := root.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || filepath.Ext(name) != ".md" || strings.HasPrefix(name, ".") {
				continue
			}
			path := filepath.Join(dir, name)
			if history.files[path] {
				continue
			}
			history.files[path] = true
			if err := history.readUserFile(root, leaf, name); err != nil {
				return err
			}
		}
	}
	rebuildInstructionMessages(history)
	rebuildInstructionErrors(history)
	return nil
}

func rebuildInstructionMessages(history *instructionHistory) {
	if !history.dirtyMessages {
		return
	}
	history.messages = history.messages[:0]
	for _, message := range history.byID {
		history.messages = append(history.messages, message)
	}
	slices.SortFunc(history.messages, compareOwnerMessages)
	history.dirtyMessages = false
}

func compareOwnerMessages(a, b ownerMessage) int {
	at, _ := time.Parse(time.RFC3339Nano, a.message.Header.Created)
	bt, _ := time.Parse(time.RFC3339Nano, b.message.Header.Created)
	if n := at.Compare(bt); n != 0 {
		return n
	}
	return strings.Compare(a.message.Header.ID, b.message.Header.ID)
}

func rebuildInstructionErrors(history *instructionHistory) {
	history.recordErrors = map[string]error{}
	ids := make([]string, 0, len(history.messageErrors))
	for id := range history.messageErrors {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		refs := history.byID[id].message.Header.Refs
		if len(refs) == 0 {
			continue
		}
		target := refs[0]
		history.recordErrors[target] = errors.Join(history.recordErrors[target], history.messageErrors[id])
	}
}

func revalidateLifecycleSenders(root *fsq.DeliveryRoot, history *instructionHistory) {
	for id, stored := range history.byID {
		h := stored.message.Header
		if stored.senderOutbox || fsq.ValidateHandle(h.From) != nil {
			continue
		}
		if _, lifecycle := h.Context[LifecycleContext]; !lifecycle {
			continue
		}
		senderMessage, found, err := lifecycleSenderOutboxReader(root, h.From, id+".md")
		if err == nil && found {
			if !reflect.DeepEqual(senderMessage, stored.message) {
				err = fmt.Errorf("%w: sender outbox differs for %s", ErrConflict, id)
			} else {
				stored.senderOutbox = true
				history.byID[id] = stored
				history.dirtyMessages = true
			}
		}
		if err != nil {
			history.messageErrors[id] = err
		} else if stored.senderOutbox {
			delete(history.messageErrors, id)
		}
	}
	rebuildInstructionMessages(history)
	rebuildInstructionErrors(history)
}

func (history *instructionHistory) readUserFile(root *fsq.DeliveryRoot, leaf fsq.MailboxLeaf, name string) error {
	path := filepath.Join(fsq.MailboxRootRelativePath(thread.HumanHandle, leaf), name)
	header, cached := history.headers[path]
	if !cached {
		var err error
		header, err = format.ReadHeaderFileRoot(root, path)
		if err != nil {
			return fmt.Errorf("read owner instruction history %s: %w", name, err)
		}
		history.headers[path] = header
	}
	_, lifecycle := header.Context[LifecycleContext]
	_, imported := header.Context[ImportContext]
	_, nativeRecord := DisplayKind(thread.EntryFromHeader(header))
	importedOwnerStatus := header.From == thread.HumanHandle && header.FromProject == "" && imported && header.Kind == format.KindStatus
	if leaf == fsq.MailboxOutboxSent && (nativeRecord || importedOwnerStatus) {
		history.recordIDs[header.ID] = true
	}
	if leaf == fsq.MailboxOutboxSent && imported && header.Kind == format.KindStatus {
		history.importIDs[header.ID] = true
	}
	if lifecycle && len(header.Refs) > 0 {
		history.recordIDs[header.Refs[0]] = true
		history.requiredIDs[header.Refs[0]] = true
	}
	if !lifecycle && !imported && !slices.Contains(header.Labels, "standing-order-withdrawn") {
		return nil
	}
	history.dirtyMessages = true
	message, preRead := history.fullMessages[path]
	if !preRead {
		var err error
		message, err = format.ReadMessageFileRoot(root, path)
		if err != nil {
			return fmt.Errorf("read owner instruction history %s: %w", name, err)
		}
	}
	if id := strings.TrimSuffix(name, ".md"); message.Header.ID != id {
		return fmt.Errorf("%w: filename and message ID differ for %s", ErrConflict, name)
	}
	current, found := history.byID[message.Header.ID]
	if found && !reflect.DeepEqual(current.message, message) {
		return fmt.Errorf("%w: conflicting delivery copies for %s", ErrConflict, message.Header.ID)
	}
	current.message = message
	if lifecycle && fsq.ValidateHandle(message.Header.From) == nil {
		senderMessage, found, err := lifecycleSenderOutboxReader(root, message.Header.From, name)
		if err == nil && found {
			if !reflect.DeepEqual(senderMessage, message) {
				err = fmt.Errorf("%w: sender outbox differs for %s", ErrConflict, message.Header.ID)
			} else {
				current.senderOutbox = true
			}
		}
		if err != nil {
			history.messageErrors[message.Header.ID] = err
		}
	}
	history.byID[message.Header.ID] = current
	return nil
}

// Tests can hold this read boundary at a missing sender copy while keeping
// the production lookup attached to the authorized delivery root.
var lifecycleSenderOutboxReader = readLifecycleSenderOutbox

func readLifecycleSenderOutbox(root *fsq.DeliveryRoot, handle, name string) (format.Message, bool, error) {
	agents, err := root.OpenDirectChild("agents")
	if err != nil {
		return format.Message{}, false, err
	}
	defer func() { _ = agents.Close() }()
	mailbox, err := agents.OpenDirectChild(handle)
	if errors.Is(err, os.ErrNotExist) {
		return format.Message{}, false, nil
	}
	if err != nil {
		return format.Message{}, false, err
	}
	defer func() { _ = mailbox.Close() }()
	outbox, err := mailbox.OpenDirectChild("outbox")
	if errors.Is(err, os.ErrNotExist) {
		return format.Message{}, false, nil
	}
	if err != nil {
		return format.Message{}, false, err
	}
	defer func() { _ = outbox.Close() }()
	sent, err := outbox.OpenDirectChild("sent")
	if err != nil {
		return format.Message{}, false, err
	}
	defer func() { _ = sent.Close() }()
	message, err := format.ReadMessageFileRoot(sent, name)
	if errors.Is(err, os.ErrNotExist) {
		return format.Message{}, false, nil
	}
	if err != nil {
		return format.Message{}, false, err
	}
	return message, true, nil
}

func projectMessages(root *fsq.DeliveryRoot, record Record, messages []ownerMessage) (Lifecycle, error) {
	return projectMessagesVisited(root, record, messages, map[string]bool{})
}

func projectMessagesVisited(root *fsq.DeliveryRoot, record Record, messages []ownerMessage, visited map[string]bool) (Lifecycle, error) {
	if visited[record.MessageID] {
		return Lifecycle{}, fmt.Errorf("%w: successor cycle at %s", ErrConflict, record.MessageID)
	}
	visited[record.MessageID] = true
	defer delete(visited, record.MessageID)
	lifecycle := Lifecycle{Type: record.Type}
	if record.Import != nil {
		lifecycle = initialImportedLifecycle(record)
	} else if record.Type == TypeTerminalCapture {
		lifecycle.State = StateUnpromoted
	} else {
		lifecycle.State = StateOpen
		lifecycle.CurrentID = record.MessageID
	}
	withdrawn := false
	var withdrawalID string
	promotions := 0
	for _, stored := range messages {
		message := stored.message
		if isWithdrawal(message, record.MessageID) {
			if withdrawn && withdrawalID != message.Header.ID {
				return Lifecycle{}, fmt.Errorf("%w: divergent withdrawals", ErrConflict)
			}
			withdrawn, withdrawalID = true, message.Header.ID
		}
		raw, present := message.Header.Context[LifecycleContext]
		if !present || !stored.senderOutbox || !slices.Contains(message.Header.Refs, record.MessageID) {
			continue
		}
		action, err := decodeAction(message, raw)
		if err != nil {
			return Lifecycle{}, err
		}
		if action.InstructionID != record.MessageID {
			continue
		}
		switch action.Operation {
		case ActionPromote:
			promotions++
			if promotions > 1 || lifecycle.State != StateUnpromoted || record.Capture == nil || !record.Verify().OwnerVerified {
				return Lifecycle{}, fmt.Errorf("%w: invalid or divergent promotion", ErrConflict)
			}
			if action.Channel == ChannelAgentSession && action.Actor != record.Capture.Source.Seat {
				return Lifecycle{}, fmt.Errorf("%w: only the captured lead seat can promote", ErrUnauthorized)
			}
			lifecycle.State = StateOpen
			lifecycle.Type = action.Kind
			lifecycle.CurrentID = action.MessageID
			lifecycle.PromotionID = action.MessageID
			lifecycle.PromotedAt = action.Created.UTC().Format(time.RFC3339Nano)
			lifecycle.PromotedBy = action.Actor
			lifecycle.Assignee = action.Assignee
			if lifecycle.Assignee == "" {
				lifecycle.Assignee = action.Actor
			}
		case ActionResolve:
			if action.State == StateWithdrawn && action.Channel != ChannelOwnerTerminal {
				return Lifecycle{}, fmt.Errorf("%w: only the owner can withdraw an instruction", ErrUnauthorized)
			}
			if lifecycle.State != StateOpen || action.ExpectedID != lifecycle.CurrentID || lifecycle.ResolutionID != "" {
				return Lifecycle{}, fmt.Errorf("%w: stale or divergent resolution", ErrConflict)
			}
			if action.Channel != ChannelOwnerTerminal && (action.Channel != ChannelAgentSession || action.Actor != lifecycle.Assignee) {
				return Lifecycle{}, fmt.Errorf("%w: only the assignee or owner can resolve", ErrUnauthorized)
			}
			lifecycle.State = action.State
			lifecycle.CurrentID = action.MessageID
			lifecycle.ResolutionID = action.MessageID
			lifecycle.Actor = action.Actor
			lifecycle.Reason = action.Reason
		case ActionAccept:
			if action.Channel != ChannelOwnerTerminal {
				return Lifecycle{}, acceptRefusal(action, lifecycle, "agent_channel", ErrUnauthorized)
			}
			if lifecycle.AcceptedID != "" {
				return Lifecycle{}, acceptRefusal(action, lifecycle, "repeat_accept", ErrConflict)
			}
			if lifecycle.State != StateDeviated {
				return Lifecycle{}, acceptRefusal(action, lifecycle, "not_deviated", ErrConflict)
			}
			if action.ExpectedID != lifecycle.CurrentID {
				return Lifecycle{}, acceptRefusal(action, lifecycle, "stale_expected_id", ErrConflict)
			}
			lifecycle.CurrentID = action.MessageID
			lifecycle.AcceptedID = action.MessageID
		case ActionSupersede:
			if action.Channel != ChannelOwnerTerminal {
				return Lifecycle{}, fmt.Errorf("%w: only the owner can supersede", ErrUnauthorized)
			}
			if lifecycle.State != StateOpen && lifecycle.State != StateDone && lifecycle.State != StateDeviated {
				return Lifecycle{}, fmt.Errorf("%w: supersession is not linked to a current instruction", ErrConflict)
			}
			if action.ExpectedID != lifecycle.CurrentID || action.InstructionSHA256 != Digest(record.Words) || lifecycle.SuccessorID != "" {
				return Lifecycle{}, fmt.Errorf("%w: stale instruction or conflicting successor", ErrConflict)
			}
			if err := checkSuccessor(root, record.Namespace, action.SuccessorID, record.MessageID, messages, visited); err != nil {
				return Lifecycle{}, err
			}
			lifecycle.State = StateSuperseded
			lifecycle.CurrentID = action.MessageID
			lifecycle.ResolutionID = action.MessageID
			lifecycle.Actor = action.Actor
			lifecycle.SuccessorID = action.SuccessorID
		case ActionPromiseAdd, ActionPromiseRedate, ActionPromiseClose:
			if err := applyPromiseAction(&lifecycle, action); err != nil {
				return Lifecycle{}, err
			}
		default:
			return Lifecycle{}, fmt.Errorf("%w: unknown operation %q", ErrConflict, action.Operation)
		}
	}
	if withdrawn {
		if lifecycle.Type != TypeStandingOrder || lifecycle.ResolutionID != "" {
			return Lifecycle{}, fmt.Errorf("%w: withdrawal conflicts with instruction history", ErrConflict)
		}
		lifecycle.State = StateWithdrawn
		lifecycle.CurrentID = withdrawalID
	}
	return lifecycle, nil
}

func acceptRefusal(action Action, lifecycle Lifecycle, reason string, kind error) error {
	deviationID := action.ExpectedID
	if reason == "repeat_accept" && lifecycle.ResolutionID != "" {
		deviationID = lifecycle.ResolutionID
	}
	return fmt.Errorf("%w: instruction accept instruction_id=%s deviation_id=%s accepted_id=%s channel=%s refusal=%s",
		kind, action.InstructionID, deviationID, lifecycle.AcceptedID, action.Channel, reason)
}

func isWithdrawal(message format.Message, id string) bool {
	return message.Header.From == thread.HumanHandle && message.Header.FromProject == "" &&
		message.Header.Kind == format.KindDecision && slices.Contains(message.Header.Labels, "standing-order-withdrawn") &&
		slices.Contains(message.Header.Refs, id)
}

func checkSuccessor(root *fsq.DeliveryRoot, namespace, successorID, instructionID string, messages []ownerMessage, visited map[string]bool) error {
	if successorID == "" || successorID == instructionID {
		return fmt.Errorf("%w: successor must name another instruction", ErrConflict)
	}
	successor, err := Lookup(root, namespace, successorID)
	if err != nil {
		return fmt.Errorf("%w: successor: %v", ErrConflict, err)
	}
	lifecycle, err := projectMessagesVisited(root, successor, messages, visited)
	if err != nil {
		return fmt.Errorf("%w: successor history: %v", ErrConflict, err)
	}
	if lifecycle.State != StateOpen {
		return fmt.Errorf("%w: successor is %s, not open", ErrConflict, lifecycle.State)
	}
	return nil
}

func decodeAction(message format.Message, raw any) (Action, error) {
	h := message.Header
	if h.Thread != CaptureThread || h.FromProject != "" ||
		h.Kind != format.KindEvent || h.Priority != format.PriorityLow || h.Notify != format.NotifyPassive ||
		len(h.To) != 1 || h.To[0] != thread.HumanHandle || h.ContextError != "" {
		return Action{}, fmt.Errorf("%w: lifecycle message envelope is invalid", ErrInvalidAction)
	}
	object, ok := raw.(map[string]any)
	if !ok {
		return Action{}, fmt.Errorf("%w: context is not an object", ErrInvalidAction)
	}
	allowed := map[string]bool{"schema": true, "operation": true, "actor": true, "channel": true,
		"instruction_id": true, "expected_id": true, "instruction_sha256": true,
		"assignee": true, "kind": true, "state": true, "successor_id": true,
		"promise": true, "due": true, "trigger": true, "escalation_id": true}
	for key, value := range object {
		if !allowed[key] || value == nil {
			return Action{}, fmt.Errorf("%w: unknown or null context field %q", ErrInvalidAction, key)
		}
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return Action{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var action Action
	if err := decoder.Decode(&action); err != nil {
		return Action{}, fmt.Errorf("%w: %v", ErrInvalidAction, err)
	}
	action.MessageID = h.ID
	action.Reason = message.Body
	if h.From != action.Actor {
		return Action{}, fmt.Errorf("%w: lifecycle sender does not match its actor", ErrInvalidAction)
	}
	created, err := time.Parse(time.RFC3339Nano, h.Created)
	if err != nil {
		return Action{}, fmt.Errorf("%w: creation time", ErrInvalidAction)
	}
	action.Created = created
	if err := validateActionIdentity(action); err != nil {
		return Action{}, err
	}
	if action.Schema != LifecycleSchema {
		return Action{}, fmt.Errorf("%w: unsupported schema", ErrInvalidAction)
	}
	switch action.Operation {
	case ActionPromote:
		if action.Kind != TypeInstruction && action.Kind != TypeDecision && action.Kind != TypeStandingOrder ||
			action.ExpectedID != "" || action.InstructionSHA256 != "" || action.State != "" || action.SuccessorID != "" || action.Reason != "" || !emptyPromiseFields(action) {
			return Action{}, fmt.Errorf("%w: promotion fields", ErrInvalidAction)
		}
		if action.Assignee != "" && fsq.ValidateHandle(action.Assignee) != nil {
			return Action{}, fmt.Errorf("%w: assignee", ErrInvalidAction)
		}
	case ActionResolve:
		if action.State != StateDone && action.State != StateDeviated && action.State != StateWithdrawn || action.Kind != "" || action.Assignee != "" ||
			action.SuccessorID != "" || action.InstructionSHA256 != "" || action.ExpectedID == "" || !emptyPromiseFields(action) {
			return Action{}, fmt.Errorf("%w: resolution fields", ErrInvalidAction)
		}
		if action.State == StateDeviated && strings.TrimSpace(action.Reason) == "" ||
			(action.State == StateDone || action.State == StateWithdrawn) && action.Reason != "" || len(action.Reason) > maxDeviationReasonBytes {
			return Action{}, fmt.Errorf("%w: deviation reason is required and done has no reason", ErrInvalidAction)
		}
	case ActionAccept:
		if action.ExpectedID == "" || action.InstructionSHA256 != "" || action.SuccessorID != "" ||
			action.Kind != "" || action.Assignee != "" || action.State != "" || action.Reason != "" || !emptyPromiseFields(action) {
			return Action{}, fmt.Errorf("%w: acceptance fields", ErrInvalidAction)
		}
	case ActionSupersede:
		if action.ExpectedID == "" || action.SuccessorID == "" || action.InstructionSHA256 == "" ||
			action.Kind != "" || action.Assignee != "" || action.State != "" || action.Reason != "" || !emptyPromiseFields(action) {
			return Action{}, fmt.Errorf("%w: supersession fields", ErrInvalidAction)
		}
		if len(action.InstructionSHA256) != 64 {
			return Action{}, fmt.Errorf("%w: instruction body digest", ErrInvalidAction)
		}
	case ActionPromiseAdd, ActionPromiseRedate, ActionPromiseClose:
		action, err = validatePromiseAction(action)
		if err != nil {
			return Action{}, err
		}
	default:
		return Action{}, fmt.Errorf("%w: unknown operation %q", ErrInvalidAction, action.Operation)
	}
	wantRefs := actionRefs(action)
	for _, id := range wantRefs {
		if fsq.ValidateMessageFilename(id+".md") != nil {
			return Action{}, fmt.Errorf("%w: invalid linked message ID", ErrInvalidAction)
		}
	}
	if !reflect.DeepEqual(h.Refs, wantRefs) {
		return Action{}, fmt.Errorf("%w: lifecycle refs do not match its action", ErrInvalidAction)
	}
	return action, nil
}
