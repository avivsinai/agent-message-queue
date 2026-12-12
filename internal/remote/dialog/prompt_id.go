package dialog

import (
	"crypto/sha256"
	"fmt"
	"regexp"
)

// promptIDRe matches a lowercase canonical RFC 4122 UUID (36 chars), shared as
// prompt_id across wake dialog markers, doctor --ops, board snapshots, and
// remote dialog requests.
var promptIDRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ValidDialogID reports whether id is a remote dialog ID ("d-" + 32 hex chars).
func ValidDialogID(id string) bool { return idRe.MatchString(id) }

// ValidPromptID reports whether id is a valid lowercase canonical RFC 4122 UUID.
func ValidPromptID(id string) bool { return promptIDRe.MatchString(id) }

// ClaudePromptID returns a deterministic lowercase RFC 4122 UUIDv5-shaped
// correlation ID for one Claude Code PermissionRequest hook event from the
// per-invocation event identity (session_id, agent_id, tool_name, tool_use_id)
// available to both the wake dialog guard and the remote approval hook.
// Returns "" (fail closed) whenever sessionID, toolName, or toolUseID is empty
// so repeated identical tool calls without a per-invocation event ID never
// share a correlation key.
func ClaudePromptID(sessionID, agentID, toolName, toolUseID string) string {
	if sessionID == "" || toolName == "" || toolUseID == "" {
		return ""
	}
	h := sha256.New()
	writeField := func(s string) {
		_, _ = fmt.Fprintf(h, "%d:%s|", len(s), s)
	}
	writeField("claude-perm-v2")
	writeField(sessionID)
	writeField(agentID)
	writeField(toolName)
	writeField(toolUseID)
	var b [16]byte
	copy(b[:], h.Sum(nil)[:16])
	b[6] = (b[6] & 0x0f) | 0x50 // RFC 4122 version 5
	b[8] = (b[8] & 0x3f) | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
