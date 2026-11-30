package agyidentity

import (
	"bufio"
	"errors"
	"io"
	"strings"
	"unicode"
)

// readProviderStderr retains one first non-empty diagnostic line only and
// bounds retained and read bytes. All further stderr is discarded locally;
// nothing is logged or persisted. The single reader ends at the pipe's EOF.
func readProviderStderr(reader io.Reader) string {
	buf := bufio.NewReaderSize(reader, 4096)
	var line strings.Builder
	for {
		r, _, err := buf.ReadRune()
		if err != nil {
			return strings.TrimSpace(line.String())
		}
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
		if strings.TrimSpace(line.String()) == "" && unicode.IsSpace(r) {
			continue // Leading space cannot consume the printable diagnostic budget.
		}
		if line.Len()+len(string(r)) > 200 {
			return strings.TrimSpace(line.String())
		}
		line.WriteRune(r)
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
