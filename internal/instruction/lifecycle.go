package instruction

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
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
// Channel records which authenticated CLI path admitted the actor.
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

	MessageID string    `json:"-"`
	Created   time.Time `json:"-"`
	Reason    string    `json:"-"`
}

// Lifecycle is a projection, not a second record. CurrentID is the promotion,
// origin, or latest terminal action that the next mutation must name.
type Lifecycle struct {
	State        string `json:"state"`
	Type         string `json:"type"`
	CurrentID    string `json:"current_id,omitempty"`
	PromotionID  string `json:"promotion_id,omitempty"`
	PromotedBy   string `json:"promoted_by,omitempty"`
	Assignee     string `json:"assignee,omitempty"`
	ResolutionID string `json:"resolution_id,omitempty"`
	Reason       string `json:"reason,omitempty"`
	SuccessorID  string `json:"successor_id,omitempty"`
}

type ownerMessage struct {
	message format.Message
}

// Project reads the original and every linked owner action. Duplicate copies
// must agree; malformed or divergent history is an error, never an open state.
func Project(root *fsq.DeliveryRoot, namespace, id string) (Record, Lifecycle, error) {
	record, err := Lookup(root, namespace, id)
	if err != nil {
		return Record{}, Lifecycle{}, err
	}
	messages, err := readOwnerMessages(root)
	if err != nil {
		return Record{}, Lifecycle{}, err
	}
	lifecycle, err := projectMessages(root, record, messages)
	return record, lifecycle, err
}

// Apply validates and writes one action while serialized with capture
// retention. Replaying identical bytes is a no-op; reusing its ID for another
// action is a conflict. The lock remains held through read-back verification.
func Apply(root *fsq.DeliveryRoot, action Action) (Record, Lifecycle, error) {
	var record Record
	var lifecycle Lifecycle
	err := WithOwnerEvidenceLock(root, func() error {
		if err := validateActionIdentity(action); err != nil {
			return err
		}
		messages, err := readOwnerMessages(root)
		if err != nil {
			return err
		}
		newMessage, err := actionMessage(action)
		if err != nil {
			return err
		}
		for _, stored := range messages {
			if stored.message.Header.ID != action.MessageID {
				continue
			}
			if !reflect.DeepEqual(stored.message, newMessage) {
				return fmt.Errorf("%w: action ID %s has different content", ErrConflict, action.MessageID)
			}
			var lookupErr error
			record, lookupErr = Lookup(root, root.Base(), action.InstructionID)
			if lookupErr != nil {
				return lookupErr
			}
			lifecycle, lookupErr = projectMessages(root, record, messages)
			return lookupErr
		}
		record, err = Lookup(root, root.Base(), action.InstructionID)
		if err != nil {
			return err
		}
		lifecycle, err = projectMessages(root, record, messages)
		if err != nil {
			return err
		}
		if err := admitAction(root, record, lifecycle, messages, action); err != nil {
			return err
		}
		data, err := newMessage.Marshal()
		if err != nil {
			return err
		}
		if _, err := root.WriteFileAtomic(filepath.Join("agents", thread.HumanHandle, "outbox", "sent"), action.MessageID+".md", data, 0o600); err != nil {
			return err
		}
		after, err := readOwnerMessages(root)
		if err != nil {
			return err
		}
		lifecycle, err = projectMessages(root, record, after)
		return err
	})
	return record, lifecycle, err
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
	body := action.Reason
	if body != "" && !strings.HasSuffix(body, "\n") {
		body += "\n"
	}
	return format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: action.MessageID,
		From: thread.HumanHandle, To: []string{thread.HumanHandle}, Thread: CaptureThread,
		Created: action.Created.UTC().Format(time.RFC3339Nano), Refs: refs,
		Kind: format.KindEvent, Priority: format.PriorityLow, Notify: format.NotifyPassive,
		Context: map[string]any{LifecycleContext: raw}}, Body: body}, nil
}

func actionRefs(action Action) []string {
	values := []string{action.InstructionID}
	if action.Operation == ActionResolve || action.Operation == ActionSupersede {
		values = append(values, action.ExpectedID)
	}
	if action.Operation == ActionSupersede {
		values = append(values, action.SuccessorID)
	}
	refs := make([]string, 0, len(values))
	for _, value := range values {
		if !slices.Contains(refs, value) {
			refs = append(refs, value)
		}
	}
	return refs
}

func readOwnerMessages(root *fsq.DeliveryRoot) ([]ownerMessage, error) {
	byID := map[string]format.Message{}
	for _, leaf := range []fsq.MailboxLeaf{fsq.MailboxInboxNew, fsq.MailboxInboxCur, fsq.MailboxOutboxSent} {
		dir := fsq.MailboxRootRelativePath(thread.HumanHandle, leaf)
		entries, err := root.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || filepath.Ext(name) != ".md" || strings.HasPrefix(name, ".") {
				continue
			}
			message, err := format.ReadMessageFileRoot(root, filepath.Join(dir, name))
			if err != nil {
				return nil, fmt.Errorf("read owner instruction history %s: %w", name, err)
			}
			if id := strings.TrimSuffix(name, ".md"); message.Header.ID != id {
				return nil, fmt.Errorf("%w: filename and message ID differ for %s", ErrConflict, name)
			}
			if previous, found := byID[message.Header.ID]; found {
				if !reflect.DeepEqual(previous, message) {
					return nil, fmt.Errorf("%w: conflicting delivery copies for %s", ErrConflict, message.Header.ID)
				}
				continue
			}
			byID[message.Header.ID] = message
		}
	}
	messages := make([]ownerMessage, 0, len(byID))
	for _, message := range byID {
		messages = append(messages, ownerMessage{message: message})
	}
	slices.SortFunc(messages, func(a, b ownerMessage) int {
		at, _ := time.Parse(time.RFC3339Nano, a.message.Header.Created)
		bt, _ := time.Parse(time.RFC3339Nano, b.message.Header.Created)
		if n := at.Compare(bt); n != 0 {
			return n
		}
		return strings.Compare(a.message.Header.ID, b.message.Header.ID)
	})
	return messages, nil
}

func projectMessages(root *fsq.DeliveryRoot, record Record, messages []ownerMessage) (Lifecycle, error) {
	lifecycle := Lifecycle{Type: record.Type}
	if record.Type == TypeTerminalCapture {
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
		if !present {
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
			lifecycle.PromotedBy = action.Actor
			lifecycle.Assignee = action.Assignee
			if lifecycle.Assignee == "" {
				lifecycle.Assignee = action.Actor
			}
		case ActionResolve:
			if lifecycle.State != StateOpen || action.ExpectedID != lifecycle.CurrentID || lifecycle.ResolutionID != "" {
				return Lifecycle{}, fmt.Errorf("%w: stale or divergent resolution", ErrConflict)
			}
			if action.Channel != ChannelOwnerTerminal && (action.Channel != ChannelAgentSession || action.Actor != lifecycle.Assignee) {
				return Lifecycle{}, fmt.Errorf("%w: only the assignee or owner can resolve", ErrUnauthorized)
			}
			lifecycle.State = action.State
			lifecycle.CurrentID = action.MessageID
			lifecycle.ResolutionID = action.MessageID
			lifecycle.Reason = action.Reason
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
			if err := checkSuccessor(root, record.Namespace, action.SuccessorID, record.MessageID, messages); err != nil {
				return Lifecycle{}, err
			}
			lifecycle.State = StateSuperseded
			lifecycle.CurrentID = action.MessageID
			lifecycle.ResolutionID = action.MessageID
			lifecycle.SuccessorID = action.SuccessorID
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

func isWithdrawal(message format.Message, id string) bool {
	return message.Header.From == thread.HumanHandle && message.Header.FromProject == "" &&
		message.Header.Kind == format.KindDecision && slices.Contains(message.Header.Labels, "standing-order-withdrawn") &&
		slices.Contains(message.Header.Refs, id)
}

func checkSuccessor(root *fsq.DeliveryRoot, namespace, successorID, instructionID string, messages []ownerMessage) error {
	if successorID == "" || successorID == instructionID {
		return fmt.Errorf("%w: successor must name another instruction", ErrConflict)
	}
	successor, err := Lookup(root, namespace, successorID)
	if err != nil {
		return fmt.Errorf("%w: successor: %v", ErrConflict, err)
	}
	if successor.Type != TypeTerminalCapture {
		return nil
	}
	for _, stored := range messages {
		raw, present := stored.message.Header.Context[LifecycleContext]
		if !present {
			continue
		}
		action, err := decodeAction(stored.message, raw)
		if err != nil {
			return err
		}
		if action.Operation == ActionPromote && action.InstructionID == successorID {
			if _, err := projectMessages(root, successor, messages); err != nil {
				return fmt.Errorf("%w: successor history: %v", ErrConflict, err)
			}
			return nil
		}
	}
	return fmt.Errorf("%w: successor capture is not promoted", ErrConflict)
}

func decodeAction(message format.Message, raw any) (Action, error) {
	h := message.Header
	if h.Thread != CaptureThread || h.From != thread.HumanHandle || h.FromProject != "" ||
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
		"assignee": true, "kind": true, "state": true, "successor_id": true}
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
			action.ExpectedID != "" || action.InstructionSHA256 != "" || action.State != "" || action.SuccessorID != "" || action.Reason != "" {
			return Action{}, fmt.Errorf("%w: promotion fields", ErrInvalidAction)
		}
		if action.Assignee != "" && fsq.ValidateHandle(action.Assignee) != nil {
			return Action{}, fmt.Errorf("%w: assignee", ErrInvalidAction)
		}
	case ActionResolve:
		if action.State != StateDone && action.State != StateDeviated || action.Kind != "" || action.Assignee != "" ||
			action.SuccessorID != "" || action.InstructionSHA256 != "" || action.ExpectedID == "" {
			return Action{}, fmt.Errorf("%w: resolution fields", ErrInvalidAction)
		}
		if action.State == StateDeviated && strings.TrimSpace(action.Reason) == "" ||
			action.State == StateDone && action.Reason != "" || len(action.Reason) > maxDeviationReasonBytes {
			return Action{}, fmt.Errorf("%w: deviation reason is required and done has no reason", ErrInvalidAction)
		}
	case ActionSupersede:
		if action.ExpectedID == "" || action.SuccessorID == "" || action.InstructionSHA256 == "" ||
			action.Kind != "" || action.Assignee != "" || action.State != "" || action.Reason != "" {
			return Action{}, fmt.Errorf("%w: supersession fields", ErrInvalidAction)
		}
		if len(action.InstructionSHA256) != 64 {
			return Action{}, fmt.Errorf("%w: instruction body digest", ErrInvalidAction)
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

func admitAction(root *fsq.DeliveryRoot, record Record, current Lifecycle, messages []ownerMessage, action Action) error {
	if action.Schema != LifecycleSchema {
		return fmt.Errorf("%w: unsupported schema", ErrInvalidAction)
	}
	if _, err := decodeActionFromNew(action); err != nil {
		return err
	}
	switch action.Operation {
	case ActionPromote:
		if current.State != StateUnpromoted || record.Capture == nil || !record.Verify().OwnerVerified {
			return fmt.Errorf("%w: promotion requires verified raw owner evidence", ErrConflict)
		}
		if action.Channel == ChannelAgentSession && action.Actor != record.Capture.Source.Seat {
			return fmt.Errorf("%w: only the captured lead seat can promote", ErrUnauthorized)
		}
	case ActionResolve:
		if current.State != StateOpen || action.ExpectedID != current.CurrentID {
			return fmt.Errorf("%w: resolution does not name the current open instruction", ErrConflict)
		}
		if action.Channel != ChannelOwnerTerminal && action.Actor != current.Assignee {
			return fmt.Errorf("%w: only the assignee or owner can resolve", ErrUnauthorized)
		}
	case ActionSupersede:
		if action.Channel != ChannelOwnerTerminal {
			return fmt.Errorf("%w: only the verified owner path can supersede", ErrUnauthorized)
		}
		if current.State != StateOpen && current.State != StateDone && current.State != StateDeviated {
			return fmt.Errorf("%w: instruction is not current", ErrConflict)
		}
		if action.ExpectedID != current.CurrentID || action.InstructionSHA256 != Digest(record.Words) {
			return fmt.Errorf("%w: expected current ID or body digest differs", ErrConflict)
		}
		return checkSuccessor(root, record.Namespace, action.SuccessorID, record.MessageID, messages)
	default:
		return fmt.Errorf("%w: unknown operation", ErrInvalidAction)
	}
	return nil
}

func decodeActionFromNew(action Action) (Action, error) {
	message, err := actionMessage(action)
	if err != nil {
		return Action{}, err
	}
	encoded, err := message.Marshal()
	if err != nil {
		return Action{}, err
	}
	decoded, err := format.ParseMessage(encoded)
	if err != nil {
		return Action{}, err
	}
	return decodeAction(decoded, decoded.Header.Context[LifecycleContext])
}
