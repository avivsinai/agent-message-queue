package board

import (
	"regexp"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/gate"
)

// The Team face historically accepted shorter HTTP authorization tokens and
// AKIA-shaped strings embedded in longer words. Keep those masks when using
// the stricter shared gate redactor so the public page never reveals more
// than the previous implementation did.
var (
	teamAuthorizationCompatibilityPattern = regexp.MustCompile(`(?i)\b(?:bearer|basic)\s+[A-Za-z0-9._~+/=-]{8,}`)
	teamAccessKeyCompatibilityPattern     = regexp.MustCompile(`AKIA[0-9A-Z]{16}`)
)

// teamMaskText applies the reference Team message-face redactions after
// bounding text. Verification uses the stored evidence; only this copy is changed.
func teamMaskText(text string) string {
	text = gate.RedactSharedSecrets(text, "[hidden]")
	text = teamAuthorizationCompatibilityPattern.ReplaceAllStringFunc(text, func(match string) string {
		token := match[strings.LastIndex(match, " ")+1:]
		if token == strings.ToLower(token) && !strings.ContainsAny(token, "0123456789=+/._~-") {
			return match
		}
		return "[hidden]"
	})
	text = teamAccessKeyCompatibilityPattern.ReplaceAllString(text, "[hidden]")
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
