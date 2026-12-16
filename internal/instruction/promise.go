package instruction

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	ActionPromiseAdd    = "promise_add"
	ActionPromiseRedate = "promise_redate"
	ActionPromiseClose  = "promise_close"

	PromiseStateOpen = "open"
	PromiseStateDone = "done"

	maxPromiseTextBytes = 64 << 10
	// The writer bounds one promise's re-date history so that it cannot
	// displace other instructions in the owner view; readers accept any length.
	maxPromiseRedateCount        = 64
	maxPromiseRedateReasonsBytes = 256 << 10
	// promiseWritesReleased keeps writers closed while released readers learn
	// the lifecycle operations. The writer release flips only this gate.
	promiseWritesReleased = false
)

var ErrPromiseWritesUnavailable = errors.New("promise writes are not available in this release")

// PromiseRedate records why one due time moved. The reader retains EscalationID
// as stored; the writer validates the owner question from the third re-date onward.
type PromiseRedate struct {
	PreviousDue  string `json:"previous_due"`
	Reason       string `json:"reason"`
	RedatedAt    string `json:"redated_at"`
	EscalationID string `json:"escalation_id,omitempty"`
}

// Promise is the projected state of one doer commitment on an instruction.
type Promise struct {
	Number      int             `json:"number"`
	Text        string          `json:"text"`
	Trigger     string          `json:"trigger,omitempty"`
	State       string          `json:"state"`
	Due         string          `json:"due"`
	History     []PromiseRedate `json:"history,omitempty"`
	ClosedAt    string          `json:"closed_at,omitempty"`
	CloseReason string          `json:"close_reason,omitempty"`
}

func promiseOperation(operation string) bool {
	return operation == ActionPromiseAdd || operation == ActionPromiseRedate || operation == ActionPromiseClose
}

func emptyPromiseFields(action Action) bool {
	return action.Promise == 0 && action.Due == "" && action.Trigger == "" && action.EscalationID == ""
}

func normalizePromiseDue(value string) (string, error) {
	due, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return "", fmt.Errorf("%w: promise due must be an RFC3339 time", ErrInvalidAction)
	}
	return due.UTC().Format(time.RFC3339Nano), nil
}

func validatePromiseAction(action Action) (Action, error) {
	if action.ExpectedID == "" || action.Kind != "" || action.Assignee != "" || action.State != "" ||
		action.SuccessorID != "" || action.InstructionSHA256 != "" || action.Promise <= 0 {
		return Action{}, fmt.Errorf("%w: promise fields", ErrInvalidAction)
	}
	if len(action.Reason) > maxPromiseTextBytes || len(action.Trigger) > maxPromiseTextBytes {
		return Action{}, fmt.Errorf("%w: promise text is too large", ErrInvalidAction)
	}
	switch action.Operation {
	case ActionPromiseAdd:
		if action.EscalationID != "" || strings.TrimSpace(action.Reason) == "" {
			return Action{}, fmt.Errorf("%w: promise add needs text and no escalation", ErrInvalidAction)
		}
	case ActionPromiseRedate:
		if action.Trigger != "" || strings.TrimSpace(action.Reason) == "" {
			return Action{}, fmt.Errorf("%w: promise re-date needs a reason", ErrInvalidAction)
		}
	case ActionPromiseClose:
		if action.Due != "" || action.Trigger != "" || action.EscalationID != "" {
			return Action{}, fmt.Errorf("%w: promise close fields", ErrInvalidAction)
		}
	default:
		return Action{}, fmt.Errorf("%w: unknown promise operation %q", ErrInvalidAction, action.Operation)
	}
	if action.Operation != ActionPromiseClose {
		due, err := normalizePromiseDue(action.Due)
		if err != nil {
			return Action{}, err
		}
		action.Due = due
	}
	return action, nil
}

func promiseReasonBytes(promise *Promise) int {
	total := 0
	for i := range promise.History {
		total += len(promise.History[i].Reason)
	}
	return total
}

// checkPromiseHistoryBound refuses a re-date on a promise whose stored
// history already fills the writer bound. The lifecycle holds the new entry,
// so both comparisons are strict. Readers never call this: they accept any
// stored history length.
func checkPromiseHistoryBound(lifecycle Lifecycle, number int) error {
	for i := range lifecycle.Promises {
		if lifecycle.Promises[i].Number != number {
			continue
		}
		promise := lifecycle.Promises[i]
		if len(promise.History) > maxPromiseRedateCount {
			return fmt.Errorf("%w: promise re-date history is full", ErrInvalidAction)
		}
		if promiseReasonBytes(&promise) > maxPromiseRedateReasonsBytes {
			return fmt.Errorf("%w: promise re-date reasons exceed the total size bound", ErrInvalidAction)
		}
		return nil
	}
	return nil
}

func applyPromiseAction(lifecycle *Lifecycle, action Action) error {
	if lifecycle.State != StateOpen || lifecycle.PromotionID == "" || action.ExpectedID != lifecycle.CurrentID {
		return fmt.Errorf("%w: promise change is stale or the instruction is not open", ErrConflict)
	}
	if action.Channel != ChannelAgentSession || action.Actor != lifecycle.Assignee {
		return fmt.Errorf("%w: only the instruction assignee can change a promise", ErrUnauthorized)
	}
	index := -1
	for i := range lifecycle.Promises {
		if lifecycle.Promises[i].Number == action.Promise {
			index = i
			break
		}
	}
	switch action.Operation {
	case ActionPromiseAdd:
		if index >= 0 || action.Promise != len(lifecycle.Promises)+1 {
			return fmt.Errorf("%w: promise number is not the next sequence", ErrConflict)
		}
		lifecycle.Promises = append(lifecycle.Promises, Promise{Number: action.Promise, Text: action.Reason,
			Trigger: action.Trigger, State: PromiseStateOpen, Due: action.Due})
	case ActionPromiseRedate, ActionPromiseClose:
		if index < 0 || lifecycle.Promises[index].State != PromiseStateOpen {
			return fmt.Errorf("%w: promise is missing or closed", ErrConflict)
		}
		promise := &lifecycle.Promises[index]
		if action.Operation == ActionPromiseRedate {
			// The reader requires a stored ID; the writer validates that question before writing.
			if len(promise.History) >= 2 && action.EscalationID == "" {
				return fmt.Errorf("%w: third and later promise re-dates require escalation", ErrConflict)
			}
			promise.History = append(promise.History, PromiseRedate{PreviousDue: promise.Due, Reason: action.Reason,
				RedatedAt: action.Created.UTC().Format(time.RFC3339Nano), EscalationID: action.EscalationID})
			promise.Due = action.Due
		} else {
			promise.State = PromiseStateDone
			promise.ClosedAt = action.Created.UTC().Format(time.RFC3339Nano)
			promise.CloseReason = action.Reason
		}
	}
	lifecycle.CurrentID = action.MessageID
	return nil
}
