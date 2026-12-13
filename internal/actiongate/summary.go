package actiongate

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/gate"
)

const (
	maxSummary     = 192
	maxAuditReason = 128
)

// boundedSummary keeps an action target on one printable UTF-8 line. It is a
// display and audit summary, not the authorization input; the exact raw input
// is represented by the validated fingerprint while this summary is cleaned.
func boundedSummary(value string) string { return boundedDisplay(value, maxSummary) }

func boundedReason(value string) string { return boundedDisplay(value, maxAuditReason) }

func boundedDisplay(value string, limit int) string {
	// Redact before the display limit so a long credential cannot leave a
	// partial value in the truncated prefix.
	value = gate.Redact(value)
	value = strings.ToValidUTF8(value, "�")
	var b strings.Builder
	for _, r := range value {
		if unicode.IsControl(r) {
			r = '�'
		}
		if b.Len()+utf8.RuneLen(r) > limit-len("…") {
			b.WriteString("…")
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

func validSummary(value string) bool {
	return value == boundedSummary(value) && utf8.RuneCountInString(value) <= maxSummary
}
