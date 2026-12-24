package cli

import (
	"errors"

	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// admitZapGate takes shared admission on root's zap slot. An unregistered
// root admits with no lock. A closed gate returns ActionRequiredError with
// the one-line ZAP_GATE_CLOSED text. A copied binding returns
// ActionRequiredError with BINDING_COPIED and the remedy.
//
// Every admitted one-shot command calls this once at its root before any
// state mutation, holds the handle for the whole unit of work, and releases
// it on return. Lock order: admission comes before every per-domain lock.
func admitZapGate(root string) (*zapgate.Handle, error) {
	return zapgate.Admit(root)
}

// checkWakeStart refuses a new wake after the queue moved away. Existing
// wake delivery keeps checkWakeRecovery, so surrender does not change a
// running wake's notification path.
func checkWakeStart(root string) error {
	h, err := admitZapGate(root)
	if err == nil {
		h.Release()
		return nil
	}
	var refusal *zapgate.Refusal
	if errors.As(err, &refusal) && refusal.Reason != zapgate.ReasonRecovery && refusal.Reason != zapgate.ReasonSurrendered {
		return nil
	}
	return err
}

// admitDoctorWakeRepair permits only host-local wake repair after surrender.
// A transfer fence, pause, recovery, or non-refusal error keeps its refusal.
func admitDoctorWakeRepair(root string) (*zapgate.Handle, error) {
	h, err := admitZapGate(root)
	var refusal *zapgate.Refusal
	if errors.As(err, &refusal) && refusal.Reason == zapgate.ReasonSurrendered {
		return nil, nil
	}
	return h, err
}

// Host-local wake state survives pauses and transfers. Reclaimed mail
// has an unknown outcome and must never trigger another turn.
func checkWakeRecovery(root string) error {
	h, err := admitZapGate(root)
	if err == nil {
		h.Release()
		return nil
	}
	var refusal *zapgate.Refusal
	if errors.As(err, &refusal) && refusal.Reason != zapgate.ReasonRecovery {
		return nil
	}
	return err
}

// Doorbells only suppress mail known to be in recovery. A broken binding
// must still let the agent see the drain failure.
func hookMailInRecovery(root string) bool {
	var refusal *zapgate.Refusal
	return errors.As(checkWakeRecovery(root), &refusal) && refusal.Reason == zapgate.ReasonRecovery
}
