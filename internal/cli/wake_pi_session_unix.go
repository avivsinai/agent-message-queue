//go:build darwin || linux

package cli

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/pi"
)

const envPiConfirmationNonce = "AMQ_PI_CONFIRMATION_NONCE"

func observePiSession(ctx context.Context, rootPath, handle, nonce string, owner launch.HolderIdentity) {
	if err := confirmWakePiSession(ctx, rootPath, handle, nonce, owner); err != nil {
		fmt.Fprintln(os.Stderr, "Pi session confirmation:", err)
	}
}

func confirmWakePiSession(ctx context.Context, rootPath, handle, nonce string, owner launch.HolderIdentity) error {
	identity, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		return err
	}
	root, err := fsq.OpenDeliveryRoot(rootPath, identity)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			now := time.Now()
			report := pi.LiveSessionReport(rootPath, handle, now)
			done, err := launch.ConfirmPiSession(root, handle, nonce, owner, report, now)
			if err != nil || done {
				return err
			}
		}
	}
}
