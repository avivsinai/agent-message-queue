package cli

import (
	"errors"
	"slices"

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

// checkWakeStart refuses a new wake for mail that no command can drain here:
// a queue in recovery or one that moved to another computer.
func checkWakeStart(root string) error {
	return checkWakeGate(root, zapgate.ReasonRecovery, zapgate.ReasonSurrendered)
}

// Host-local wake state survives pauses and transfers. Reclaimed mail
// has an unknown outcome and must never trigger another turn.
func checkWakeRecovery(root string) error {
	return checkWakeGate(root, zapgate.ReasonRecovery)
}

// checkWakeGate reports a closed gate only for the given reasons. A gate
// that cannot be read is always an error.
func checkWakeGate(root string, reasons ...string) error {
	h, err := admitZapGate(root)
	if err == nil {
		h.Release()
		return nil
	}
	var refusal *zapgate.Refusal
	if errors.As(err, &refusal) && !slices.Contains(reasons, refusal.Reason) {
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
