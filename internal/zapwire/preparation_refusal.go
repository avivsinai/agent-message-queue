package zapwire

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

const (
	maxRefusalLine = 512
	hiddenPath     = "[path on the receiver]"
	sameReleaseTip = "; check that both computers run the same amq-zap release"
)

var (
	codedCause = regexp.MustCompile(`^([A-Z][A-Z0-9_]{1,63}): (.+)$`)
	// An unquoted path can contain spaces, so nothing in the text says where it
	// ends. The match runs to the end of the clause.
	absolutePath = regexp.MustCompile(`(^|[^\pL\pN_./])(?:~?[/\\]|[A-Za-z]:[/\\]).*`)
)

// preparationRefusal returns the code and the line the sender sees when this
// receiver cannot prepare a transfer. A cause of the form "CODE: text" crosses
// as that code and one bounded line without absolute paths. Any other cause
// stays on this host and the given fallback crosses instead.
func preparationRefusal(cause error, code, line string) (string, string) {
	if cause == nil {
		return code, line
	}
	text := strings.Map(func(r rune) rune {
		if format.IsControl(r) || format.IsBidiControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(cause.Error(), "?"))
	match := codedCause.FindStringSubmatch(strings.Join(strings.Fields(text), " "))
	if match == nil {
		return code, line
	}
	code = match[1]
	clauses := strings.Split(match[2], ": ")
	for i := range clauses {
		clauses[i] = absolutePath.ReplaceAllString(clauses[i], "${1}"+hiddenPath)
	}
	line = strings.Join(clauses, ": ")
	if len(line) > maxRefusalLine {
		cut := maxRefusalLine
		for !utf8.RuneStart(line[cut]) {
			cut--
		}
		line = line[:cut] + "..."
	}
	if code == "DIGEST_MISMATCH" {
		line += sameReleaseTip
	}
	return code, line
}
