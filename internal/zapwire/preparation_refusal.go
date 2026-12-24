package zapwire

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

const (
	maxRefusalLine = 512
	sameReleaseTip = "; check that both computers run the same amq-zap release"
)

var (
	codedCause = regexp.MustCompile(`^([A-Z][A-Z0-9_]{1,63}): (.+)$`)
	// An unquoted path can contain spaces, so nothing in the text says where it
	// ends. The match runs to the end of the clause.
	absolutePath = regexp.MustCompile(`(^|[^\pL\pN_./])(?:~?[/\\]|[A-Za-z]:[/\\]).*`)
	// What a failed command printed follows its exit state.
	commandOutput = regexp.MustCompile(`\b(exit status \d+|signal: [a-z ]+): .*`)
)

// preparationRefusal returns the code and the line the sender sees when this
// receiver cannot prepare a transfer.
func preparationRefusal(cause error, code, line string) (string, string) {
	return causeRefusal(cause, "receiver", code, line)
}

// pullRefusal returns the code and the line the pulling peer sees when this
// source cannot start the transfer. The peer learns nothing about a pull it is
// not authorized for, and nothing a tracker or another command printed.
func pullRefusal(cause error) (string, string) {
	code, line := causeRefusal(cause, "source", "PREPARE_FAILED", "cannot start the transfer; run amq-zap plan there to see the cause")
	switch code {
	case "NOT_AUTHORIZED", "PEER_NOT_PINNED":
		return "NOT_AUTHORIZED", "pull does not match the local source binding"
	case "SUPERSEDED":
		return code, "the owning incarnation was retired"
	case "TRACKER_UNAVAILABLE":
		return code, "check the declared source tracker"
	case "TRACKER_SCHEMA_MISMATCH":
		return code, "upgrade bd on the source host"
	}
	return code, "on the source computer: " + commandOutput.ReplaceAllString(line, "$1")
}

// causeRefusal returns what a peer sees of a cause on this side. A cause of the
// form "CODE: text" crosses as that code and one bounded line without absolute
// paths. Any other cause stays on this host and the given fallback crosses
// instead.
func causeRefusal(cause error, side, code, line string) (string, string) {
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
		clauses[i] = absolutePath.ReplaceAllString(clauses[i], "${1}[path on the "+side+"]")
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
