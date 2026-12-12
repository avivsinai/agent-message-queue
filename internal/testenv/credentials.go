package testenv

import "strings"

// FakeToken builds a credential-shaped test value without placing a complete
// token literal in source for secret scanners to report.
func FakeToken(prefix string, size int) string {
	return prefix + strings.Repeat("A", size)
}
