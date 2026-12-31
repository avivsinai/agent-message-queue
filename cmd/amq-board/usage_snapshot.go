package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"time"

	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/machineid"
)

func runUsageSnapshot(args []string, _ io.Reader, stdout io.Writer) int {
	flags := flag.NewFlagSet("usage-snapshot", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	asJSON := flags.Bool("json", true, "emit compact JSON snapshot")
	window := flags.String("window", "7d", "trailing window: 5h, 7d, 30d, or all")
	hostID := flags.String("host", "", "host identifier override (defaults to local machine id / hostname)")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsage
	}
	if flags.NArg() != 0 {
		fmt.Fprintf(os.Stderr, "amq-board usage-snapshot: unexpected argument %q\n", flags.Arg(0))
		return exitUsage
	}

	store, err := readHistoryViewStore()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintln(os.Stderr, "amq-board usage-snapshot: no local usage history view found (run amq-board sync first)")
			return exitcode.ExitNotFound
		}
		fmt.Fprintf(os.Stderr, "amq-board usage-snapshot: %v\n", err)
		return exitGeneral
	}
	view, err := loadHistoryView(store)
	if err != nil {
		fmt.Fprintf(os.Stderr, "amq-board usage-snapshot: %v\n", err)
		return exitGeneral
	}
	if view == nil {
		fmt.Fprintln(os.Stderr, "amq-board usage-snapshot: no local usage history view found (run amq-board sync first)")
		return exitcode.ExitNotFound
	}

	id := strings.TrimSpace(*hostID)
	if id == "" {
		if mid := machineid.ID(); mid != "" {
			id = mid
		} else if h, err := os.Hostname(); err == nil && strings.TrimSpace(h) != "" {
			id = strings.TrimSpace(h)
		} else {
			id = "unknown-host"
		}
	}

	snap, err := boardusage.BuildHostUsageSnapshot(*view, id, boardusage.DefaultConfig("").Prices.AsOf, time.Now().UTC(), *window)
	if err != nil {
		fmt.Fprintf(os.Stderr, "amq-board usage-snapshot: %v\n", err)
		return exitUsage
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		if err := enc.Encode(snap); err != nil {
			fmt.Fprintf(os.Stderr, "amq-board usage-snapshot: %v\n", err)
			return exitGeneral
		}
		return 0
	}
	_, _ = fmt.Fprintf(stdout, "host=%s revision=%d buckets=%d\n", snap.HostID, snap.Revision, len(snap.Buckets))
	return 0
}
