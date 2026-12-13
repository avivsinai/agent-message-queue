package zapwire

import (
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

func TestProbeTransferValidation(t *testing.T) {
	for _, tc := range []struct {
		name string
		page *zaptx.ProbeTransfers
	}{
		{"malformed first entry", &zaptx.ProbeTransfers{Count: 1, Transfers: []zaptx.ProbeTransfer{{ID: "not-a-transfer"}}}},
		{"zero first entry", &zaptx.ProbeTransfers{Count: 1, Transfers: []zaptx.ProbeTransfer{{}}}},
		{"negative count", &zaptx.ProbeTransfers{Count: -1}},
		{"empty continuation", &zaptx.ProbeTransfers{Count: 1, More: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateTransferPage(tc.page, tc.page.Count, ""); err == nil {
				t.Fatal("invalid peer evidence was accepted")
			}
		})
	}
}
