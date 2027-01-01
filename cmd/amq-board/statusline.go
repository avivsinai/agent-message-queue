package main

import (
	"io"

	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/usagecache"
)

// statusline is a silent Claude Code stdin relay. A status line must never
// wait, print an error or change its harness setting, so all errors exit 0.
func statusline(args []string, stdin io.Reader, stdout io.Writer) int {
	if len(args) != 0 || stdin == nil {
		return 0
	}
	data, _ := io.ReadAll(io.LimitReader(stdin, 1<<20+1))
	_ = usagecache.RecordClaudeStatusline(data)
	if home, err := harness.UserClaudeConfigDir(); err == nil {
		_ = usagecache.RecordClaudeRateLimitEvent(home, "", data)
	}
	return 0
}
