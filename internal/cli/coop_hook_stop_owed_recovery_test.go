//go:build darwin || linux

package cli

import (
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

func TestCoopStopOwedFailsOpenInRecovery(t *testing.T) {
	testOwedFailsOpen(t, []owedFailOpenRow{
		{"mailbox in recovery", false, func(t *testing.T, seat *owedSeat) (string, func()) {
			control := t.TempDir()
			if err := zapgate.SlotAdd(seat.root, control, "e", "i"); err != nil {
				t.Fatal(err)
			}
			setClosedWakeRoot(t, seat.root, control, zapgate.ReasonRecovery)
			return `{}`, func() {
				g, _, err := zapgate.Status(seat.root)
				if err != nil {
					t.Fatal(err)
				}
				g.State, g.Reason = zapgate.StateOpen, ""
				g.Generation++
				if err := zapgate.WriteGate(control, g); err != nil {
					t.Fatal(err)
				}
			}
		}},
	})
}
