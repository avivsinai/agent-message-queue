// Package zapprocess finds AMQ commands that could have started writing
// before a slot was registered. Plan, push and the source of a pull check them
// before the slot's first fence; process listing never changes process or
// queue state.
package zapprocess

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// WritersUnresolvedError identifies a command whose start predates slot
// registration, or cannot be established as later. Only the executable and
// its recognized subcommand are reported: arguments can contain private paths
// and message bodies.
type WritersUnresolvedError struct {
	PID        int
	Executable string
	Subcommand string
}

func (e *WritersUnresolvedError) Error() string {
	subcommand := e.Subcommand
	if subcommand == "" {
		subcommand = "unknown"
	}
	remedy := "let it finish or stop it, then try again"
	if e.Executable == "amq" && subcommand == "launch" {
		// The scan cannot tell a launch that waits at a prompt from one that works.
		remedy = "if it waits for an answer in its terminal, answer it there; let it finish, then try again"
	}
	return fmt.Sprintf("WRITERS_UNRESOLVED: pid %d (%s %s) started before slot registration; %s", e.PID, e.Executable, subcommand, remedy)
}

// CheckWriters refuses when another AMQ-family process could predate created.
// A start in the same second counts as unresolved because ps has one-second
// precision; a missing start fails closed for the same reason.
func CheckWriters(ctx context.Context, root string, created time.Time) error {
	processes, err := listProcesses(ctx)
	if err != nil {
		return fmt.Errorf("list AMQ writers: %w", err)
	}
	return checkWriters(processes, created, os.Getpid(), remoteScan{root, verifiedRemotePair})
}

type process struct {
	pid        int
	executable string
	// args excludes argv0. nil means argv0 was not provable; an empty slice
	// means it was consumed and there are no arguments.
	args       []string
	started    time.Time
	startKnown bool
}

var safeCommandName = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

func checkWriters(processes []process, created time.Time, scannerPID int, remote remoteScan) error {
	var resolved map[int]bool
	for _, p := range processes {
		// The scanner is still checking the slot before its own writes.
		// Another invocation with identical arguments may already be writing.
		if p.pid == scannerPID {
			continue
		}
		executable := executableName(p.executable)
		if !amqFamily(executable) {
			continue
		}
		// A process in the registration second can have started on
		// either side of the file write.
		if p.startKnown && p.started.Truncate(time.Second).After(created.Truncate(time.Second)) {
			continue
		}
		if executable == "amq-keepalive" {
			continue
		}
		if !safeCommandName.MatchString(executable) {
			return &WritersUnresolvedError{PID: p.pid, Executable: "unknown"}
		}
		subcommand, tail, recognized := firstSubcommand(p.args)
		if !recognized {
			return &WritersUnresolvedError{PID: p.pid, Executable: executable}
		}
		if executable == "amq-remote" && (subcommand == "up" || subcommand == "serve") {
			if resolved == nil {
				resolved = remote.leasedPairs(processes)
			}
			if resolved[p.pid] {
				continue
			}
		}
		if longRunningWriter(executable, subcommand, tail) {
			continue
		}
		return &WritersUnresolvedError{PID: p.pid, Executable: executable, Subcommand: subcommand}
	}
	if len(resolved) > 0 {
		return zapgate.ProbeIdle(remote.root)
	}
	return nil
}

func executableName(argv0 string) string {
	return strings.TrimSuffix(filepath.Base(argv0), ".exe")
}

func amqFamily(executable string) bool {
	return executable == "amq" || strings.HasPrefix(executable, "amq-")
}

// firstSubcommand skips known global options and their separate values. It
// reports an unrecognized command, including an option-looking or malformed
// word, rather than allowing argv text to hide a writer or enter an error.
func firstSubcommand(args []string) (string, []string, bool) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			if i+1 < len(args) && safeCommandName.MatchString(args[i+1]) {
				return args[i+1], args[i+2:], true
			}
			return "", nil, false
		}
		if !strings.Contains(arg, "=") && globalOptionTakesValue(arg) {
			if i+1 >= len(args) {
				return "", nil, false
			}
			i++
			continue
		}
		if globalBooleanOption(arg) {
			continue
		}
		if !strings.HasPrefix(arg, "-") && safeCommandName.MatchString(arg) {
			return arg, args[i+1:], true
		}
		return "", nil, false
	}
	// Only the bare amq wake loop is recognized without arguments. Other
	// bare invocations remain unresolved, not silently certified read-only.
	return "", nil, false
}

func globalBooleanOption(arg string) bool {
	switch arg {
	case "--no-update-check", "--json", "--strict",
		"--no-update-check=true", "--no-update-check=false",
		"--json=true", "--json=false", "--strict=true", "--strict=false":
		return true
	}
	return false
}

func globalOptionTakesValue(arg string) bool {
	switch arg {
	case "--root", "--base-root", "--session", "--project", "--me":
		return true
	}
	return false
}

// These per-unit processes either do not write portable queue state or admit
// each portable write through the zap gate. Processes that write it for their
// whole lifetime are deliberately not excluded: the writer lease added after
// the first scan specification makes an older, unleased copy an unresolved
// writer. Wake one-shot subcommands and other co-op subcommands are not loops.
//
// A Claude permission hook stays open until its question is answered. Its only
// portable write is the buzz roster entry, which it admits and finishes before
// it asks. The identity record beside it and the approval state after the
// answer are never transferred, and an approval write is admitted anew. Its
// other records are outside the queue. The other Claude hooks of amq-remote
// are one-shots.
func longRunningWriter(executable, subcommand string, args []string) bool {
	switch executable {
	case "amq":
		if subcommand == "monitor" {
			return true
		}
		if subcommand == "coop" && len(args) == 2 && args[0] == "hook" {
			return args[1] == "wait" || args[1] == "codex-wait"
		}
		return subcommand == "wake" && (len(args) == 0 || strings.HasPrefix(args[0], "-"))
	case "amq-board":
		return subcommand == "serve" || subcommand == "sync" && hasArg(args, "--watch")
	case "amq-remote":
		return subcommand == "claude" && len(args) > 0 && args[0] == "permission-hook"
	}
	return false
}

func hasArg(args []string, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}
