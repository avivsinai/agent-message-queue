package launch

import (
	"errors"
	"reflect"
	"testing"
)

func TestO7g5PeerUnsupportedPresentRemainsSeatLocal(t *testing.T) {
	f := newGhosttyRecoveryFixture(t, "first", "neighbor")
	f.markSeatProcessExited(t, "first")
	f.useIdleShell(t, "399327 1 399327 9999\n9999 399327 9999 9999\n")
	original := f.request.CheckSeatRuntime
	f.request.CheckSeatRuntime = func(ticket ExecutionTicket, state SeatRuntimeState) (string, error) {
		if ticket.Handle == "first" && state == SeatExited {
			return "", errors.New("provider cannot prove saved conversation")
		}
		return original(ticket, state)
	}
	before := f.binding(t)
	got, err := Reconcile(f.request)
	if err != nil || got.AggregateCode != 6 || got.Outcome != OutcomeActionRequired {
		t.Fatalf("expected refusal: %+v %v", got, err)
	}
	if len(f.dispatched) != 0 || !reflect.DeepEqual(f.binding(t), before) {
		t.Fatal("mutation despite provider inability")
	}
}

func TestO7g5PeerMixedPresentAbsentRecovery(t *testing.T) {
	f := newGhosttyRecoveryFixture(t, "first", "second")
	f.useIdleShell(t, "399327 1 399327 9999\n9999 399327 9999 9999\n")
	f.markSeatProcessExited(t, "first")
	f.markSeatProcessExited(t, "second")
	f.closeSeatTerminal(t, "second")
	got, err := Reconcile(f.request)
	if err != nil || got.AggregateCode != 0 || got.Outcome != OutcomeRecovered {
		t.Fatalf("mixed failed: %+v %v", got, err)
	}
}
