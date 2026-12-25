package zapwire

import (
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
)

const (
	maxRefusalLine = 512
	sameReleaseTip = "; check that both computers run the same amq-zap release"
)

var (
	codedCause = regexp.MustCompile(`^([A-Z][A-Z0-9_]{1,63}): (.+)$`)
	// An unquoted path can contain spaces, so nothing in the text says where it
	// ends. The match runs to the end of the piece between separators, and the
	// quote before a path goes with it.
	absolutePath = regexp.MustCompile(`(^|[^\pL\pN_./])['"]?(?:~?[/\\]|[A-Za-z]:[/\\]).*`)
	// What a failed command printed follows its exit state. Windows has
	// hexadecimal states, and a signal can end with "(core dumped)".
	commandOutput = regexp.MustCompile(`\b(exit status \S+|signal: [^:]+): .*`)
	// A --root option as hookfile.ShellQuote writes its path.
	quotedRoot = regexp.MustCompile(`--root '(?:[^']|'\\'')*'`)
)

// preparationRefusal returns the code and the line the sender sees when this
// receiver cannot prepare a transfer.
func preparationRefusal(cause error, workspace, code, line string) (string, string) {
	return causeRefusal(cause, "receiving", "receiver", workspace, code, line)
}

// pullRefusal returns the code and the line the pulling peer sees when this
// source cannot start the transfer. The peer learns nothing about a pull it is
// not authorized for, and nothing a tracker printed.
func pullRefusal(cause error, workspace string) (string, string) {
	code, line := causeRefusal(cause, "source", "source", workspace, "PREPARE_FAILED", "cannot start the transfer; a plan on that computer shows the cause")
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
	return code, line
}

// causeRefusal returns what a peer sees of a cause on this side: which computer
// it is about and what is wrong. A cause of the form "CODE: text" crosses as
// that code and one bounded line without absolute paths or command output. A
// path ends at ": " or "; ", so a remedy after it stays. Any other cause stays
// on this host and the given fallback crosses instead.
//
// A --root option below the workspace crosses relative to it, so the command
// that holds it works in the project folder of this host.
func causeRefusal(cause error, computer, side, workspace, code, line string) (string, string) {
	where := "on the " + computer + " computer: "
	if cause == nil {
		return code, where + line
	}
	text := strings.Map(func(r rune) rune {
		if format.IsControl(r) || format.IsBidiControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(cause.Error(), "?"))
	text = strings.Join(strings.Fields(text), " ")
	// The text has no control character here, so these two hide what may cross
	// from the path filter.
	hide := strings.NewReplacer("/", "\x00", `\`, "\x01")
	show := strings.NewReplacer("\x00", "/", "\x01", `\`)
	text = strings.ReplaceAll(text, "< /dev/null", hide.Replace("< /dev/null"))
	if workspace != "" {
		below := "--root " + strings.TrimSuffix(hookfile.ShellQuote(workspace+string(filepath.Separator)), "'")
		text = quotedRoot.ReplaceAllStringFunc(text, func(option string) string {
			relative, ok := strings.CutPrefix(option, below)
			if !ok {
				return option
			}
			where = "on the " + computer + " computer, in its project folder: "
			return "--root '" + hide.Replace(relative)
		})
	}
	match := codedCause.FindStringSubmatch(text)
	if match == nil {
		return code, "on the " + computer + " computer: " + line
	}
	code = match[1]
	clauses := strings.Split(commandOutput.ReplaceAllString(match[2], "$1"), ": ")
	for i := range clauses {
		pieces := strings.Split(clauses[i], "; ")
		for j := range pieces {
			pieces[j] = absolutePath.ReplaceAllString(pieces[j], "${1}[path on the "+side+"]")
		}
		clauses[i] = strings.Join(pieces, "; ")
	}
	line = show.Replace(strings.Join(clauses, ": "))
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
	return code, where + line
}
