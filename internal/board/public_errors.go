package board

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// PublicCommandDetail preserves safe CLI diagnostics. Filesystem errors and
// absolute paths become one fixed operation reason at the reader boundary.
func PublicCommandDetail(prefix string, err error) string {
	if err == nil {
		return prefix
	}
	var pathErr *os.PathError
	var linkErr *os.LinkError
	var syscallErr *os.SyscallError
	if errors.As(err, &pathErr) || errors.As(err, &linkErr) || errors.As(err, &syscallErr) {
		return prefix
	}
	text := strings.TrimSpace(err.Error())
	if i := strings.IndexByte(text, '\n'); i >= 0 {
		text = text[:i]
	}
	for _, field := range strings.Fields(text) {
		token := strings.Trim(field, "\"'`,:;()[]{}")
		if filepath.IsAbs(token) || strings.HasPrefix(token, "~/") || strings.HasPrefix(token, `~\`) ||
			strings.HasPrefix(token, "./") || strings.HasPrefix(token, "../") ||
			len(token) >= 3 && token[1] == ':' && (token[2] == '/' || token[2] == '\\') {
			return prefix
		}
	}
	if len(text) > 200 {
		text = text[:200] + "..."
	}
	return prefix + ": " + text
}
