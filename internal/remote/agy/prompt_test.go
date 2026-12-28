package agy

import (
	"strconv"
	"strings"
	"testing"
)

func TestParsePromptInputPortable(t *testing.T) {
	words := "typed\r\n\ufeff\texact bytes "
	input := `{"session_id":"01a165af-5f6d-7270-bb60-671490b46ea1","prompt":` + strconv.Quote(words) + `,"hook_event_name":"UserPromptSubmit","cwd":"/untrusted/worktree"}`
	got, ok := ParsePromptInput(strings.NewReader(input))
	if !ok || got.ConversationID != "01a165af-5f6d-7270-bb60-671490b46ea1" || got.Words != words || got.HookEventName != "UserPromptSubmit" {
		t.Fatalf("portable prompt = %+v, ok = %v", got, ok)
	}
}
