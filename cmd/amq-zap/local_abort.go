package main

import (
	"fmt"
	"os"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
	"golang.org/x/term"
)

func runLocalAbort(root, tx string, jsonOut bool) int {
	if jsonOut || !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) {
		return reportRootError(fmt.Errorf("local settlement requires an owner terminal without --json"), exitcode.ExitActionRequired, jsonOut)
	}
	evidence, err := zaptx.InspectLocalAbort(root, tx)
	if err != nil {
		return rootError(err, false)
	}
	b := evidence.Begin
	slot, err := zapslot.Load(b.Env)
	if err != nil {
		return rootError(err, false)
	}
	if slot.Root != root || slot.PeerHostID != b.Peer || slot.Incarnation != b.SrcSlot || slot.Control != evidence.Control {
		return rootError(zaptx.ErrUnauthorized, false)
	}
	fmt.Printf("Environment %q, peer %q, source slot %q, destination slot %q, epoch %d, transaction %s.\nThe peer may remain fenced. Settle only if it is permanently gone.\n", b.Env, b.Peer, b.SrcSlot, b.DstSlot, b.Epoch, tx)
	if _, err := reclaimConfirmation("settle-local " + tx); err != nil {
		return rootError(err, false)
	}
	err = zapslot.Lock(b.Env, func() error {
		current, err := zapslot.Load(b.Env)
		if err != nil {
			return err
		}
		if current != slot {
			return zapslot.ErrMoved
		}
		return zaptx.SettleLocalAbort(root, evidence)
	})
	if err != nil {
		return rootError(err, false)
	}
	fmt.Printf("Settled abort %s locally without peer acknowledgement.\n", tx)
	if !evidence.Pull {
		fmt.Println(settledStep(root, zaptx.SettledPush{Tx: tx, Peer: b.Peer}))
	}
	return 0
}
