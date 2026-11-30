package agyidentity

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
)

// readProviderStderr retains one first non-empty diagnostic line only and
// bounds retained bytes. All further stderr is discarded locally;
// nothing is logged or persisted. The single reader ends at the pipe's EOF.
func readProviderStderr(reader io.Reader) string {
	buf := bufio.NewReaderSize(reader, 4096)
	var line strings.Builder
	var text string
	// ReadRune avoids rune-split accounting. The descriptor drains through
	// EOF even after its first diagnostic is completed; only text is bounded.
	for {
		r, _, err := buf.ReadRune()
		if err != nil {
			if text == "" {
				text = strings.TrimSpace(line.String())
			}
			return text
		}
		if text != "" {
			continue
		}
		if r == '\n' || r == '\r' {
			text = strings.TrimSpace(line.String())
			line.Reset()
			continue
		}
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf) || unicode.In(r, unicode.Zl, unicode.Zp) {
			continue
		}
		if strings.TrimSpace(line.String()) == "" && unicode.IsSpace(r) {
			continue // Leading space cannot consume the printable diagnostic budget.
		}
		if line.Len()+len(string(r)) <= 200 {
			line.WriteRune(r)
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

// WriteProviderStderrForPane emits an ephemeral operator hint. The line is
// never part of the error itself, and no empty hint produces output.
func WriteProviderStderrForPane(w io.Writer, err error) error {
	if line := providerStderrLine(err); line != "" {
		_, writeErr := fmt.Fprintf(w, "Google CLI said: %s\n", line)
		return writeErr
	}
	return nil
}
