package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
)

func TestPermissionsWriteGateOffWritesNothing(t *testing.T) {
	home := permissionTestHome(t)
	if permlearn.BoardAutoAllowConsentEnabled() {
		t.Fatal("local permission writer is enabled in the reader release")
	}
	key := strings.Repeat("a", 64)
	if err := runPermissions([]string{"decide", key, "write"}); err == nil ||
		!strings.Contains(err.Error(), "phone") || !strings.Contains(err.Error(), "board passkey") {
		t.Fatalf("terminal write refusal = %v", err)
	}
	for _, path := range []string{claude.SettingsPath(home), filepath.Join(amqhome.Under(home), "extensions", "permlearn", "state.json")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("gated write created %s: %v", path, err)
		}
	}
}
