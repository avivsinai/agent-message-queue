package instruction

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestPromiseRedateCountIsBounded(t *testing.T) {
	root, input, _, promoted := promotedFixture(t, "lead", "lead")
	add := promiseTestAction(ActionPromiseAdd, "lead", input.EventID, promoted.CurrentID, 1)
	add.Due = "2026-12-16T18:00:00Z"
	add.Reason = "deliver"
	writeActionHistory(t, root, add)
	current := add.MessageID
	for number := 0; number < maxPromiseRedateCount; number++ {
		redate := promiseTestAction(ActionPromiseRedate, "lead", input.EventID, current, 1)
		redate.MessageID = "zz-redate-count-" + string(rune('a'+number/26)) + string(rune('a'+number%26))
		redate.Due = "2026-12-17T18:00:00Z"
		redate.Reason = "moved"
		redate.EscalationID = "owner-question"
		redate.Created = redate.Created.Add(time.Duration(number+1) * time.Minute)
		writeActionHistory(t, root, redate)
		current = redate.MessageID
	}
	_, lifecycle, err := Project(root, root.Base(), input.EventID)
	if err != nil {
		t.Fatal(err)
	}
	if len(lifecycle.Promises) != 1 || len(lifecycle.Promises[0].History) != maxPromiseRedateCount {
		t.Fatalf("history count = %d, want %d", len(lifecycle.Promises[0].History), maxPromiseRedateCount)
	}
	// One more re-date is refused as an invalid action before it can grow
	// the owner view further.
	over := promiseTestAction(ActionPromiseRedate, "lead", input.EventID, current, 1)
	over.MessageID = "zz-redate-count-over"
	over.Due = "2026-12-18T18:00:00Z"
	over.Reason = "moved again"
	over.EscalationID = "owner-question"
	lifecycle2 := lifecycle
	lifecycle2.Promises = append([]Promise(nil), lifecycle.Promises...)
	if err := applyPromiseAction(&lifecycle2, over); !errors.Is(err, ErrInvalidAction) {
		t.Fatalf("re-date past count bound = %v, want ErrInvalidAction", err)
	}
}

func TestPromiseRedateReasonSizeIsBounded(t *testing.T) {
	long := strings.Repeat("r", maxPromiseTextBytes)
	action := promiseTestAction(ActionPromiseRedate, "lead", "instruction", "current", 1)
	action.Due = "2026-12-17T18:00:00Z"
	action.Reason = long
	action.EscalationID = "owner-question"
	lifecycle := Lifecycle{State: StateOpen, PromotionID: "promote", CurrentID: "current", Assignee: "lead",
		Promises: []Promise{{Number: 1, Text: "deliver", State: PromiseStateOpen, Due: action.Due,
			History: []PromiseRedate{{PreviousDue: action.Due, Reason: long, RedatedAt: action.Created.Format(time.RFC3339Nano)},
				{PreviousDue: action.Due, Reason: long, RedatedAt: action.Created.Format(time.RFC3339Nano)},
				{PreviousDue: action.Due, Reason: long, RedatedAt: action.Created.Format(time.RFC3339Nano)},
				{PreviousDue: action.Due, Reason: long, RedatedAt: action.Created.Format(time.RFC3339Nano)}}}}}
	// Five max-size reasons exceed the promise's total reason bound even
	// though each reason alone is valid.
	if err := applyPromiseAction(&lifecycle, action); !errors.Is(err, ErrInvalidAction) {
		t.Fatalf("re-date past reason size bound = %v, want ErrInvalidAction", err)
	}
	// A reason that exactly fills the remaining budget still lands.
	lifecycle.Promises[0].History = lifecycle.Promises[0].History[:3]
	lifecycle.Promises[0].History[2].Reason = strings.Repeat("r", maxPromiseRedateReasonsBytes-3*maxPromiseTextBytes-1)
	if err := applyPromiseAction(&lifecycle, action); err != nil {
		t.Fatalf("re-date inside reason size bound = %v", err)
	}
}

func TestPromiseOpenInstructionSurvivesBoundedHistory(t *testing.T) {
	root, input, _, promoted := promotedFixture(t, "lead", "lead")
	add := promiseTestAction(ActionPromiseAdd, "lead", input.EventID, promoted.CurrentID, 1)
	add.Due = "2026-12-16T18:00:00Z"
	add.Reason = "deliver"
	writeActionHistory(t, root, add)
	current := add.MessageID
	long := strings.Repeat("r", maxPromiseTextBytes)
	for number := 0; number < 4; number++ {
		redate := promiseTestAction(ActionPromiseRedate, "lead", input.EventID, current, 1)
		redate.MessageID = "zz-redate-size-" + string(rune('1'+number))
		redate.Due = "2026-12-17T18:00:00Z"
		redate.Reason = long
		redate.EscalationID = "owner-question"
		redate.Created = redate.Created.Add(time.Duration(number+1) * time.Minute)
		writeActionHistory(t, root, redate)
		current = redate.MessageID
	}
	record, lifecycle, err := Project(root, root.Base(), input.EventID)
	if err != nil {
		t.Fatal(err)
	}
	// The open instruction and its promise stay projected; the bound, not
	// the reader, stops history growth.
	if record.MessageID != input.EventID || lifecycle.State != StateOpen || record.Words == "" ||
		len(lifecycle.Promises) != 1 || len(lifecycle.Promises[0].History) != 4 {
		t.Fatalf("open instruction with bounded history = %#v", lifecycle)
	}
	if promiseReasonBytes(&lifecycle.Promises[0]) > maxPromiseRedateReasonsBytes {
		t.Fatalf("stored reasons exceed the bound: %d", promiseReasonBytes(&lifecycle.Promises[0]))
	}
}
