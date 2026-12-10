package board

import (
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/gate"
)

var teamSecretPatterns = gate.SecretPatterns()

// teamMaskText applies the reference Team message-face redactions after
// bounding text. Verification uses the stored evidence; only this copy is changed.
func teamMaskText(text string) string {
	for _, pattern := range teamSecretPatterns {
		text = pattern.ReplaceAllString(text, "[hidden]")
	}
	var out strings.Builder
	last, start := 0, 0
	for i := 0; i <= len(text); i++ {
		if i < len(text) && teamTokenByte(text[i]) {
			continue
		}
		if token := text[start:i]; len(token) >= 32 && ((len(token) == 40 || len(token) == 64) && teamLowerHex(token) || teamSecretRun(token)) {
			out.WriteString(text[last:start])
			if (len(token) == 40 || len(token) == 64) && teamLowerHex(token) {
				out.WriteString(token[:9])
				out.WriteString("…")
			} else {
				out.WriteString("[hidden]")
			}
			last = i
		}
		start = i + 1
	}
	out.WriteString(text[last:])
	return out.String()
}

func teamTokenByte(ch byte) bool {
	return ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '+' || ch == '_' || ch == '=' || ch == '-'
}

func teamSecretRun(token string) bool {
	digit, letter := false, false
	for i := range token {
		digit = digit || token[i] >= '0' && token[i] <= '9'
		letter = letter || token[i] >= 'a' && token[i] <= 'z' || token[i] >= 'A' && token[i] <= 'Z'
	}
	return digit && letter
}

func teamLowerHex(token string) bool {
	for i := range token {
		if (token[i] < '0' || token[i] > '9') && (token[i] < 'a' || token[i] > 'f') {
			return false
		}
	}
	return true
}
