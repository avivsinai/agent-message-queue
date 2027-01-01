package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

// runUsageSnapshot prints the saved token use of this computer for a board on
// another computer of the same owner. It collects nothing.
func runUsageSnapshot(args []string, _ io.Reader, stdout io.Writer) int {
	flags := flag.NewFlagSet("amq-board usage-snapshot", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	asJSON := flags.Bool("json", false, "print JSON, the only format (required)")
	window := flags.String("window", "30d", "the time to cover: 5h, 7d, 30d or all")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsage
	}
	if flags.NArg() != 0 || !*asJSON || board.NormalizeHistoryWindow(*window) == "" {
		fmt.Fprintln(os.Stderr, "usage: amq-board usage-snapshot --json [--window 5h|7d|30d|all]")
		return exitUsage
	}
	saved := (&serveSnapshot{history: readHistoryViewStore}).readSavedHistory()
	if saved.docErr != nil {
		fmt.Fprintln(os.Stderr, "amq-board usage-snapshot:", saved.docErr)
		return exitGeneral
	}
	if saved.snapshot == nil {
		fmt.Fprintln(os.Stderr, "amq-board usage-snapshot: No usage history is saved on this computer. Run amq-board serve or amq-board sync --watch here.")
		return exitcode.ExitNotFound
	}
	snapshot, err := board.NewUsageSnapshot(*saved.snapshot, *window)
	if err == nil {
		err = json.NewEncoder(stdout).Encode(snapshot)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board usage-snapshot:", err)
		return exitGeneral
	}
	return 0
}
