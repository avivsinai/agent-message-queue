package source

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// publicCommandDetail preserves safe CLI diagnostics. Filesystem errors and
// absolute paths become one fixed operation reason at the source boundary.
func publicCommandDetail(prefix string, err error) string {
	if err == nil {
		return prefix
	}
	var pathErr *os.PathError
	var linkErr *os.LinkError
	var syscallErr *os.SyscallError
	if errors.As(err, &pathErr) || errors.As(err, &linkErr) || errors.As(err, &syscallErr) {
		return prefix
	}
	text := errLine(err)
	for _, field := range strings.Fields(text) {
		token := strings.Trim(field, "\"'`,:;()[]{}")
		if filepath.IsAbs(token) || strings.HasPrefix(token, "~/") || strings.HasPrefix(token, `~\`) ||
			strings.HasPrefix(token, "./") || strings.HasPrefix(token, "../") ||
			len(token) >= 3 && token[1] == ':' && (token[2] == '/' || token[2] == '\\') {
			return prefix
		}
	}
	return prefix + ": " + text
}
