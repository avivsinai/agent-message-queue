package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/dirwatch"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// ownerWatchLook is how often owner watch decides, and how long a folder
// change must stay quiet before the list is computed again.
const ownerWatchLook = 500 * time.Millisecond

// ownerWatchLine is one line after the snapshot, with the counts after it.
type ownerWatchLine struct {
	Event    string           `json:"event"`
	Open     int              `json:"open"`
	Blocking int              `json:"blocking"`
	Complete bool             `json:"complete"`
	Request  *ownerRequestRow `json:"request,omitempty"`
	RootID   string           `json:"root_id,omitempty"`
	ID       string           `json:"id,omitempty"`
	At       *time.Time       `json:"at,omitempty"`
}

func runOwnerWatch(args []string) error {
	fs := flag.NewFlagSet("owner watch", flag.ContinueOnError)
	common := addCommonFlags(fs)
	maxAgeFlag := fs.String("max-age", fmt.Sprintf("%dd", thread.DefaultObligationMaxAge/(24*time.Hour)), "Mark requests older than this as older (e.g. 14d, 36h; 0 = none)")
	interval := fs.Duration("interval", 10*time.Second, "After a folder change, compute the list at most once per this time")
	recheck := fs.Duration("recheck", 5*time.Minute, "Compute the list this often also when no folder changed")
	heartbeat := fs.Duration("heartbeat", time.Minute, "Print a heartbeat line with the counts this often")
	usage := usageWithFlags(fs, "amq owner watch --json [--max-age <dur>] [--interval <dur>] [--recheck <dur>] [--heartbeat <dur>] [options]",
		"Print what amq owner list --json prints, then a line for each change: opened, changed or",
		"closed. It watches the owner's new and sent mail in each root, and computes the list after",
		"a change and every --recheck. A phone answer is written only to the requester's inbox, so",
		"it closes its request at the next recheck. A request that is no longer read because its",
		"root or its file could not be read is kept, not closed. It stops when its output closes.",
		"Read-only.")
	if handled, err := parseFlags(fs, args, usage); err != nil || handled {
		return err
	}
	if !common.JSON {
		return UsageError("--json is required")
	}
	if *interval <= 0 || *recheck <= 0 || *heartbeat <= 0 {
		return UsageError("--interval, --recheck and --heartbeat must be above 0")
	}
	maxAge, err := parseMaxAge(*maxAgeFlag)
	if err != nil {
		return UsageError("--max-age: %v", err)
	}
	base, err := sessionBaseRoot(common.Root)
	if err != nil {
		return err
	}
	return ownerWatch(context.Background(), os.Stdout, base, maxAge, *interval, *recheck, *heartbeat)
}

// ownerWatch prints the snapshot, then the lines for each change, until ctx
// ends or a line cannot be written. It keeps no state on disk: a restart
// prints a new snapshot.
func ownerWatch(ctx context.Context, out io.Writer, base string, maxAge, interval, recheck, heartbeat time.Duration) error {
	var watch *dirwatch.Watch
	var watched []string
	warned := false
	stop := func() {
		if watch != nil {
			_ = watch.Close()
		}
		watch, watched = nil, nil
	}
	defer stop()
	// rewatch watches the folders that matter now. Where the system has no
	// folder watch, only the recheck finds a change.
	rewatch := func() {
		if dirs := ownerWatchDirs(base); watch == nil || !slices.Equal(dirs, watched) {
			stop()
			var err error
			if watch, err = dirwatch.Open(dirs); err == nil {
				watched = dirs
			} else if !warned {
				warned = true
				fmt.Fprintf(os.Stderr, "amq owner watch: %v; the list is computed every %s\n", err, recheck)
			}
		}
	}
	// The watch opens before the snapshot, so a change made while the
	// snapshot is computed is seen.
	rewatch()
	result, err := ownerRequests(base, maxAge)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	if err := enc.Encode(struct {
		Event string `json:"event"`
		ownerRequestsResult
	}{"snapshot", result}); err != nil {
		return err
	}
	_, rows := ownerWatchDiff(nil, result)
	tick := time.NewTicker(ownerWatchLook)
	defer tick.Stop()
	computed, beat, changed, pending := time.Now(), time.Now(), time.Now(), false
	for {
		var changes <-chan string
		var failures <-chan error
		if watch != nil {
			changes, failures = watch.Changed(), watch.Errors()
		}
		var now time.Time
		select {
		case <-ctx.Done():
			return nil
		case _, ok := <-changes:
			if pending, changed = true, time.Now(); !ok {
				stop()
			}
			continue
		case <-failures:
			// A lost folder or an overflow: compute again, then watch anew.
			pending, changed = true, time.Now()
			stop()
			continue
		case now = <-tick.C:
		}
		var lines []ownerWatchLine
		if now.Sub(computed) >= recheck || pending && now.Sub(changed) >= ownerWatchLook && now.Sub(computed) >= interval {
			if result, err = ownerRequests(base, maxAge); err != nil {
				return err
			}
			computed, pending = now, false
			rewatch()
			lines, rows = ownerWatchDiff(rows, result)
		}
		if now.Sub(beat) >= heartbeat {
			beat = now
			at := now.UTC()
			lines = append(lines, ownerWatchLine{Event: "heartbeat", At: &at})
		}
		blocking := 0
		for _, row := range rows {
			// As in amq owner list, an older request is counted as older only.
			if row.Blocking && !row.Older {
				blocking++
			}
		}
		for _, line := range lines {
			line.Open, line.Blocking, line.Complete = len(rows), blocking, result.Coverage.Complete
			if err := enc.Encode(line); err != nil {
				return err
			}
		}
	}
}

// ownerWatchDiff returns the lines that turn rows into the result, and the
// new rows. A request that is gone is closed, unless a root or a file that
// holds it was not read: then it may still wait, so it is kept and counted.
func ownerWatchDiff(rows map[[2]string]ownerRequestRow, result ownerRequestsResult) ([]ownerWatchLine, map[[2]string]ownerRequestRow) {
	var lines []ownerWatchLine
	next := map[[2]string]ownerRequestRow{}
	for _, row := range result.Requests {
		key := [2]string{row.RootID, row.ID}
		next[key] = row
		old, ok := rows[key]
		// A copy that moved, for example when the owner reads it, changes
		// nothing.
		old.paths, row.paths = nil, nil
		if !ok {
			lines = append(lines, ownerWatchLine{Event: "opened", Request: &row})
		} else if !reflect.DeepEqual(old, row) {
			lines = append(lines, ownerWatchLine{Event: "changed", Request: &row})
		}
	}
	for key, row := range rows {
		if _, ok := next[key]; ok {
			continue
		}
		unread := slices.ContainsFunc(result.Coverage.Skipped, func(skipped thread.Skipped) bool {
			return slices.ContainsFunc(row.paths, func(path string) bool {
				return path == skipped.Path || strings.HasPrefix(path, skipped.Path+string(filepath.Separator))
			})
		})
		if unread {
			next[key] = row
			continue
		}
		lines = append(lines, ownerWatchLine{Event: "closed", RootID: key[0], ID: key[1]})
	}
	return lines, next
}

// ownerWatchDirs lists the folders whose change can change the list: the base,
// for a new session, and in each root the owner's new and sent mail, or its
// agents folder while it has no owner mailbox. A move to cur changes nothing.
func ownerWatchDirs(base string) []string {
	dirs := []string{base}
	sessions, _ := canonicalSessionRoots(base)
	for _, root := range append([]thread.ScanRoot{{Root: base}}, sessions...) {
		inbox, sent := fsq.AgentInboxNew(root.Root, thread.HumanHandle), fsq.AgentOutboxSent(root.Root, thread.HumanHandle)
		if dirExists(inbox) && dirExists(sent) {
			dirs = append(dirs, inbox, sent)
		} else if agents := fsq.AgentsRoot(root.Root); dirExists(agents) {
			dirs = append(dirs, agents)
		}
	}
	return dirs
}
