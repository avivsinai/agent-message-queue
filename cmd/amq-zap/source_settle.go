package main

import (
	"fmt"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/receipt"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zapwire"
)

// Only parked receipts have an unambiguous repair. The subsequent plan and
// closed-gate scan refuse other unsettled work without consuming any mail.
func (p *planReport) settlePush(slot zapslot.Slot) error {
	if p.Destination.Versions["zap_push"] != "1" {
		return &zapwire.Refusal{Code: "NOT_SUPPORTED", Line: fmt.Sprintf("peer %q does not advertise zap_push version 1", slot.PeerHostID)}
	}
	return p.settleReceipts(slot)
}

func (p *planReport) settleReceipts(slot zapslot.Slot) error {
	scope := p.Scope
	h, err := zapgate.Admit(slot.Root)
	if err != nil {
		return err
	}
	defer h.Release()
	if h.Env() != slot.Env {
		return zapslot.ErrMoved
	}
	id, err := fsq.SnapshotDeliveryRoot(slot.Root)
	if err != nil {
		return err
	}
	token, err := fsq.StableTreeIdentityInfo(id.FileInfo())
	if err != nil || !fsq.SamePersistedTreeIdentity(token, slot.RootIdentity) {
		return zapslot.ErrMoved
	}
	base, err := fsq.OpenDeliveryRoot(slot.Root, id)
	if err != nil {
		return err
	}
	defer func() { _ = base.Close() }()
	repair := func(root *fsq.DeliveryRoot) error {
		for _, seat := range scope.Seats {
			if err := receipt.RepairPending(root, seat); err != nil {
				return fmt.Errorf("UNSETTLED_STATE: settle pending receipts for %q: %w", seat, err)
			}
		}
		return root.VerifyBase()
	}
	if err := repair(base); err != nil {
		return err
	}
	for _, session := range scope.Sessions {
		child, err := base.OpenDirectChild(session)
		if isNotExist(err) {
			continue // The scan of the queue refuses this session and names it.
		}
		if err != nil {
			return err
		}
		err = repair(child)
		_ = child.Close()
		if err != nil {
			return err
		}
	}
	return base.VerifyBase()
}
