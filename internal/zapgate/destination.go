package zapgate

import (
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// BeginDestinationLocked runs after recording the prior gate under
// control.lock. A returning slot remains closed throughout the transition.
func BeginDestinationLocked(m Marker, g Gate) error {
	current, now, err := Status(m.RootPath)
	if err != nil {
		return err
	}
	if now != m || current != g {
		return ErrClosed
	}
	if err := requireNoStage(m); err != nil {
		return err
	}
	switch {
	case g.State == StateOpen && g.Reason == "":
	case g.State == StateClosed && g.Reason == ReasonSurrendered:
	case g.State == StateClosing && g.Reason == ReasonTransferFence:
	default:
		return ErrClosed
	}
	return closeAdmission(m.RootPath, m, g, ReasonTransferFence)
}

// ActivateLocked binds the installed generation in the same atomic write
// that admits its first writer. The caller verifies the active journal under
// control.lock before invoking this transition.
func ActivateLocked(c *fsq.DeliveryRoot, g Gate, grantHash string) error {
	raw, err := hex.DecodeString(grantHash)
	if err != nil || len(raw) != 32 || strings.ToLower(grantHash) != grantHash ||
		g.State != StateClosed || g.Reason != ReasonTransferFence {
		return ErrClosed
	}
	g.GrantHash = grantHash
	return ReopenFromTransferFence(c, g)
}

// RestoreSurrenderedLocked never admits a writer during a return abort.
func RestoreSurrenderedLocked(c *fsq.DeliveryRoot, g Gate) error {
	if g.Reason != ReasonTransferFence || (g.State != StateClosing && g.State != StateClosed) || g.Generation == ^uint64(0) {
		return ErrClosed
	}
	g.State = StateClosed
	return SetClosedReason(c, g, ReasonSurrendered)
}

func replaceGate(c *fsq.DeliveryRoot, g Gate) error {
	data, err := json.Marshal(g)
	if err != nil {
		return err
	}
	_, err = c.WriteFileAtomic(".", GateName, data, 0600)
	return err
}
