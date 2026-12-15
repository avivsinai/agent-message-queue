package zapwire

import (
	"errors"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

// The observed tracker diagnostic was lost at both authenticated boundaries.
func TestPullTrackerSchemaMismatch(t *testing.T) {
	cfg := pullConfig(pullHello(), nil)
	cfg.AuthorizePull = func(string, zaptx.Pull) (zaptx.Hello, error) {
		return zaptx.Hello{}, errors.New("TRACKER_SCHEMA_MISMATCH: tracker output and ssh://secret.invalid/repo must stay local")
	}
	peer, left, done := pullPair(t, cfg)
	_, err := peer.Pull(t.Context(), zaptx.Pull{Proto: Protocol, Env: "test", DstSlot: "client-inc", Epoch: 1, Versions: cfg.Versions})
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Code != "TRACKER_SCHEMA_MISMATCH" || refusal.Line != "upgrade bd on the source host" {
		t.Fatalf("refusal = %v, want source schema mismatch", err)
	}
	if strings.Contains(err.Error(), "secret.invalid") {
		t.Fatalf("refusal disclosed tracker output: %v", err)
	}
	_ = left.Close()
	<-done
}
