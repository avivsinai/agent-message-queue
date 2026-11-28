package dialogguard

import "strings"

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

// durationWords renders one duration as short words ("<1m", "12m", "3h",
// "2d"): the same shape on every face of the board and doctor. One helper,
// because a Go duration string is not owner text.
func DurationWords(d interface{ Seconds() float64 }) string {
	secs := int(d.Seconds())
	switch {
	case secs < 60:
		return "<1m"
	case secs < 3600:
		return itoa(secs/60) + "m"
	case secs < 48*3600:
		return itoa(secs/3600) + "h"
	}
	return itoa(secs/(24*3600)) + "d"
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	if neg {
		return "-" + string(digits)
	}
	return string(digits)
}

// NameList reports whether any name in the list is set, for callers that
// join facts with separators: no empty field between separators.
func FirstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
