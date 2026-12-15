package board

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/passkey"
)

func TestPasskeyStatusPublishesOnlySanitizedMetadata(t *testing.T) {
	model := Model{Passkey: &passkey.Status{State: "ready", Fingerprint: strings.Repeat("a", 64), RegisteredAt: "2026-12-13T22:00:00Z"}}
	raw, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"passkey":{"state":"ready","fingerprint":"`+strings.Repeat("a", 64)+`","registered_at":"2026-12-13T22:00:00Z"}`) {
		t.Fatalf("public passkey status = %s", raw)
	}
	if got := passkeyText(model); got != "Passkey ready · aaaaaaaaaaaaaaaa · registered 2026-12-13T22:00:00Z" {
		t.Fatalf("header passkey status = %q", got)
	}
	for _, state := range []string{"unregistered", "unavailable"} {
		model.Passkey = &passkey.Status{State: state, Detail: "not shown"}
		if got := passkeyText(model); got != "" {
			t.Fatalf("%s header = %q; want no header", state, got)
		}
	}
}
