// Package zapprocess finds AMQ commands that could have started writing
// before a slot was registered. Plan checks them before the slot's first
// fence; process listing never changes process or queue state.
package zapprocess

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// WritersUnresolvedError identifies a command whose start predates slot
// registration, or cannot be established as later. Only the executable and
// its first subcommand are reported: arguments can contain private paths and
// message bodies.
type WritersUnresolvedError struct {
	PID        int
	Executable string
	Subcommand string
}

func (e *WritersUnresolvedError) Error() string {
	return fmt.Sprintf("WRITERS_UNRESOLVED: pid %d (%s %s) started before slot registration; let it finish or stop it, then rerun plan", e.PID, e.Executable, e.Subcommand)
}

// CheckWriters refuses when an AMQ-family process could predate created.
// A start in the same second counts as unresolved because ps has one-second
// precision; a missing start fails closed for the same reason.
func CheckWriters(ctx context.Context, created time.Time) error {
	processes, err := listProcesses(ctx)
	if err != nil {
		return fmt.Errorf("list AMQ writers: %w", err)
	}
	return checkWriters(processes, created)
}

type process struct {
	pid        int
	executable string
	args       []string
	started    time.Time
	startKnown bool
}

func checkWriters(processes []process, created time.Time) error {
	for _, p := range processes {
		executable := executableName(p.executable)
		if !amqFamily(executable) {
			continue
		}
		subcommand := firstSubcommand(p.args)
		if longRunningWriter(executable, subcommand, p.args) {
			continue
		}
		// Truncate both values: a process observed in the registration
		// second can have started either side of the file write.
		if p.startKnown && p.started.Truncate(time.Second).After(created.Truncate(time.Second)) {
			continue
		}
		return &WritersUnresolvedError{PID: p.pid, Executable: executable, Subcommand: subcommand}
	}
	return nil
}

func executableName(argv0 string) string {
	return strings.TrimSuffix(filepath.Base(argv0), ".exe")
}

func amqFamily(executable string) bool {
	return executable == "amq" || strings.HasPrefix(executable, "amq-")
}

// firstSubcommand skips global options and their separate values. It never
// returns the value of an option that takes one.
func firstSubcommand(args []string) string {
	for i := 1; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			if i+1 < len(args) {
				return args[i+1]
			}
			return ""
		}
		if !strings.HasPrefix(arg, "-") {
			return arg
		}
		if !strings.Contains(arg, "=") && globalOptionTakesValue(arg) {
			i++
		}
	}
	return ""
}

func globalOptionTakesValue(arg string) bool {
	switch arg {
	case "--root", "--session", "--project", "--me", "--to", "--from":
		return true
	}
	return false
}

// These processes do not write portable queue state. Processes that write it
// for their whole lifetime are deliberately not excluded: the writer lease
// added after the first scan specification makes an older, unleased copy an
// unresolved writer.
func longRunningWriter(executable, subcommand string, args []string) bool {
	switch executable {
	case "amq-keepalive":
		return true
	case "amq":
		return subcommand == "wake" || subcommand == "monitor"
	case "amq-board":
		return subcommand == "serve" || subcommand == "sync" && hasArg(args, "--watch")
	}
	return false
}

func hasArg(args []string, want string) bool {
	for _, arg := range args[1:] {
		if arg == want {
			return true
		}
	}
	return false
}
