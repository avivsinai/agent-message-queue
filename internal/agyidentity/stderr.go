package agyidentity

import (
	"errors"
	"io"
	"strings"
	"unicode"
)

// readProviderStderr retains one first non-empty diagnostic line only and
// bounds retained and read bytes. All further stderr is discarded locally;
// nothing is logged or persisted. The single reader ends at the pipe's EOF.
func readProviderStderr(reader io.Reader) string {
	buf := make([]byte, 4096)
	var line strings.Builder
	for {
		n, err := reader.Read(buf)
		for _, r := range string(buf[:n]) {
			if r == '\n' || r == '\r' {
				if text := strings.TrimSpace(line.String()); text != "" {
					return text
				}
				line.Reset()
				continue
			}
			if unicode.IsControl(r) || unicode.In(r, unicode.Cf) || unicode.In(r, unicode.Zl, unicode.Zp) {
				continue
			}
			if line.Len()+len(string(r)) > 200 {
				return line.String()
			}
			line.WriteRune(r)
		}
		if err != nil {
			return strings.TrimSpace(line.String())
		}
	}
}

type providerStderr struct{ line string }

func (e providerStderr) Error() string { return "provider wrote a diagnostic" }

func providerStderrError(line string) error {
	if line == "" {
		return nil
	}
	return providerStderr{line: line}
}

func providerStderrLine(err error) string {
	var diagnostic providerStderr
	if errors.As(err, &diagnostic) {
		return diagnostic.line
	}
	return ""
}
