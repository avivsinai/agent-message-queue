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
	h, err := zapgate.Admit(root)
	if err == nil {
		return h, nil
	}
	return nil, zapAdmissionError(err)
}

func zapAdmissionError(err error) error {
	var refusal *zapgate.Refusal
	if errors.As(err, &refusal) {
		return ActionRequiredError("%s", refusal.Error())
	}
	var copied *zapgate.BindingCopiedError
	if errors.As(err, &copied) {
		return ActionRequiredError("%s", copied.Error())
	}
	return err
}
