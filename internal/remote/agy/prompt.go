package agy

import (
	"encoding/json"
	"io"

	"github.com/avivsinai/agent-message-queue/internal/agyidentity"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
)

const maxPromptHookBytes = 6 << 20

// PromptInput is the agy UserPromptSubmit payload used for owner evidence.
type PromptInput struct {
	ConversationID string `json:"conversationId"`
	Words          string `json:"lastUserInput"`
	HookEventName  string `json:"hookEventName"`
}

// ParsePromptInput reads one bounded agy hook payload. Other agy metadata is
// deliberately ignored; the conversation, exact words, and event are enough.
func ParsePromptInput(r io.Reader) (PromptInput, bool) {
	var in PromptInput
	raw, err := io.ReadAll(io.LimitReader(r, maxPromptHookBytes+1))
	if err != nil || len(raw) == 0 || len(raw) > maxPromptHookBytes || json.Unmarshal(raw, &in) != nil {
		return PromptInput{}, false
	}
	if in.HookEventName != "UserPromptSubmit" || !agyidentity.ValidConversationID(in.ConversationID) || len(in.Words) > instruction.MaxPromptBytes {
		return PromptInput{}, false
	}
	return in, true
}
