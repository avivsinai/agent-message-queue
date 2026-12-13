package main

import (
	"context"
	"fmt"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/receipt"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
)

// Only parked receipts have an unambiguous repair. The subsequent plan and
// closed-gate scan refuse other unsettled work without consuming any mail.
func settleReceipts(ctx context.Context, slot zapslot.Slot) error {
	scope, err := loadPlanScope(ctx, slot.Workspace, slot.Env, slot.Root)
	if err != nil {
		return err
	}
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
