package hookfile

import "strings"

// ShellQuote quotes s as one word for sh.
func ShellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// GuardAbsentBinary renders a hook command that a missing binary skips.
// Prefix and args retain the caller's invocation and result handling.
func GuardAbsentBinary(bin, prefix, args string) string {
	quoted := ShellQuote(bin)
	return `[ ! -x ` + quoted + ` ] || ` + prefix + quoted + " " + args
}
