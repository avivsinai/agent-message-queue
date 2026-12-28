package agy

import (
	"encoding/json"
	"io"

	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
)

const maxPromptHookBytes = 6 << 20

// PromptInput is the agy UserPromptSubmit payload used for owner evidence.
type PromptInput struct {
	ConversationID string `json:"session_id"`
	Words          string `json:"prompt"`
	HookEventName  string `json:"hook_event_name"`
}

// ParsePromptInput reads one bounded agy hook payload. Other agy metadata is
// deliberately ignored; the portable conversation, exact words, and event are enough.
func ParsePromptInput(r io.Reader) (PromptInput, bool) {
	var in PromptInput
	raw, err := io.ReadAll(io.LimitReader(r, maxPromptHookBytes+1))
	if err != nil || len(raw) == 0 || len(raw) > maxPromptHookBytes || json.Unmarshal(raw, &in) != nil {
		return PromptInput{}, false
	}
	if in.HookEventName != "UserPromptSubmit" || !harnessidentity.ValidAgyConversationID(in.ConversationID) || len(in.Words) > instruction.MaxPromptBytes {
		return PromptInput{}, false
	}
	return in, true
}
