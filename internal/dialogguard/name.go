package dialogguard

// NameMax is the longest name a marker may carry as its what: a tool or
// prompt-kind name, never command text.
const NameMax = 64

// Name keeps a name-shaped value: [A-Za-z0-9_.:-], at most NameMax
// characters. Anything else reads empty. Doctor --ops, the wake and the
// board take every marker value they print through this one check, so a
// value that fails it shows as no bracket on every face.
func Name(value string) string {
	if value == "" || len(value) > NameMax {
		return ""
	}
	for _, r := range value {
		switch {
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r >= '0' && r <= '9',
			r == '_', r == '.', r == ':', r == '-':
		default:
			return ""
		}
	}
	return value
}

// Bracket wraps a checked name in parentheses, or reads empty when the
// value fails the name rule.
func Bracket(value string) string {
	if name := Name(value); name != "" {
		return " (" + name + ")"
	}
	return ""
}
