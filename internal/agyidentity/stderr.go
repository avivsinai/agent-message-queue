package agyidentity

import (
	"bufio"
	"fmt"
	"io"
	"strings"
	"unicode"
)

// readProviderStderr retains one first non-empty diagnostic line only
// while draining all later input until EOF. Retention is bounded, not the
// provider's pipe capacity. It is neither returned nor persisted.
func readProviderStderr(reader io.Reader) string {
	return readProviderStderrProgress(reader, nil)
}

func readProviderStderrProgress(reader io.Reader, firstDiagnostic chan<- string) string {
	buf := bufio.NewReaderSize(reader, 4096)
	notified := false
	var line strings.Builder
	var text string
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
			if text != "" && !notified && firstDiagnostic != nil {
				firstDiagnostic <- text
				notified = true
			}
			continue
		}
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf) || line.Len() >= 200 {
			continue
		}
		if strings.TrimSpace(line.String()) == "" && unicode.IsSpace(r) {
			continue
		}
		if line.Len()+len(string(r)) <= 200 {
			line.WriteRune(r)
		}
	}
}

// writeProviderStderr owns the only destination allowed for the provider
// wording. This output path is separate from returned and stored errors.
func writeProviderStderr(w io.Writer, line string) {
	if w != nil && line != "" {
		_, _ = fmt.Fprintf(w, "Google CLI said: %s\n", line)
	}
}
