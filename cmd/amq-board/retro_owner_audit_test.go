package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func TestRetroJSONIncludesOwnerAuditsWithoutChangingText(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	fixture := retroCommandFixture()
	cfg := board.FileConfig{Board: fixture.Input.Config}
	code := 0
	output := captureTestStdout(t, func() {
		code = retroPublishedAt(fixture, cfg, "14d", true, false, board.Freshness{}, now)
	})
	var payload map[string]json.RawMessage
	if code != 0 || json.Unmarshal([]byte(output), &payload) != nil {
		t.Fatalf("retro JSON exit = %d, output = %s", code, output)
	}
	audits, ok := payload["owner_audits"]
	if !ok || string(audits) != "[]" {
		t.Fatalf("owner_audits = %s, want []", audits)
	}
	text := captureTestStdout(t, func() {
		code = retroPublishedAt(fixture, cfg, "14d", false, false, board.Freshness{}, now)
	})
	if code != 0 || strings.Contains(text, "owner_audits") {
		t.Fatalf("text retro changed: exit %d\n%s", code, text)
	}
}
