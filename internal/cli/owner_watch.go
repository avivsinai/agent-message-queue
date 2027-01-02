package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/dirwatch"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/ownerask"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// ownerWatchLook is how often owner watch decides, and how long after the
// first folder change it computes the list again.
const ownerWatchLook = 500 * time.Millisecond

// ownerWatchLine is one line after the snapshot, with the counts after it.
type ownerWatchLine struct {
	Event    string           `json:"event"`
	Open     int              `json:"open"`
	Blocking int              `json:"blocking"`
	Followed int              `json:"followed"`
	Complete bool             `json:"complete"`
	Request  *ownerRequestRow `json:"request,omitempty"`
	Follows  []thread.Follow  `json:"follows"`
	RootID   string           `json:"root_id,omitempty"`
	ID       string           `json:"id,omitempty"`
	At       time.Time        `json:"at,omitzero"`
}

func runOwnerWatch(args []string) error {
	fs := flag.NewFlagSet("owner watch", flag.ContinueOnError)
	common := addCommonFlags(fs)
	maxAgeFlag := ownerMaxAgeFlag(fs)
	interval := fs.Duration("interval", 10*time.Second, "After a folder change, compute the list at most once per this time")
	recheck := fs.Duration("recheck", 5*time.Minute, "Compute the list this often also when no folder changed")
	heartbeat := fs.Duration("heartbeat", time.Minute, "Print a heartbeat line with the counts this often")
	usage := usageWithFlags(fs, "amq owner watch --json [--max-age <dur>] [--interval <dur>] [--recheck <dur>] [--heartbeat <dur>] [options]",
		"Print what amq owner list --json prints, then a line for each change: opened, changed or",
		"closed, followed or heartbeat. It watches the owner's mail and live follow folders, then",
		"computes the list after a change and every --recheck. Followed lines carry proved results.",
		"A phone answer is written only to the requester's inbox, so",
		"it closes its request at the next recheck. A request that is no longer read because its",
		"root, a mail folder of it or its file could not be read is kept, not closed. When the list",
		"cannot be computed, it keeps the last list and marks it incomplete. It stops when its",
		"output closes. Read-only.")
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
	var watched, followDirs []string
	warned, failing := false, false
	stop := func() {
		if watch != nil {
			_ = watch.Close()
		}
		watch, watched = nil, nil
	}
	defer stop()
	// rewatch watches the folders that matter now, and reports whether it
	// opened a new watch. Where the system has no folder watch, only the
	// recheck finds a change.
	rewatch := func() bool {
		dirs := ownerWatchDirs(base, followDirs)
		if slices.Equal(dirs, watched) {
			return false
		}
		stop()
		next, err := dirwatch.Open(dirs)
		if err != nil {
			if !warned {
				warned = true
				_ = writeStderr("amq owner watch: %v; watching is paused until the watch opens again, and the list is computed every %s\n", err, recheck)
			}
			return false
		}
		watch, watched, warned = next, dirs, false
		return true
	}
	// list computes the list with its folders already watched. It also
	// reports whether the folders changed during the computation, for
	// example for a new session: a change there may not be in this list.
	cache := &ownerask.Cache{}
	list := func() (ownerRequestsResult, bool, error) {
		rewatch()
		result, err := ownerRequests(base, maxAge, cache)
		followDirs = result.followDirs
		return result, rewatch(), err
	}
	result, moved, err := list()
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
	_, rows, follows := ownerWatchDiff(nil, nil, result)
	complete := result.Coverage.Complete
	tick := time.NewTicker(ownerWatchLook)
	defer tick.Stop()
	// changed is when a folder changed after the last computation; zero
	// means that nothing waits.
	computed, beat, changed := time.Now(), time.Now(), time.Time{}
	if moved {
		changed = computed
	}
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
			// The wait runs from the first change, so steady mail does not
			// hold back the list.
			if changed.IsZero() {
				changed = time.Now()
			}
			if !ok {
				stop()
			}
			continue
		case <-failures:
			// A lost folder or an overflow: compute again, then watch anew.
			if changed.IsZero() {
				changed = time.Now()
			}
			stop()
			continue
		case now = <-tick.C:
		}
		var lines []ownerWatchLine
		if now.Sub(computed) >= recheck || !changed.IsZero() && now.Sub(changed) >= ownerWatchLook && now.Sub(computed) >= interval {
			computed, changed = now, time.Time{}
			next, moved, err := list()
			if moved {
				changed = now
			}
			if err != nil {
				// Keep the last rows: a request is not closed because the
				// list could not be read.
				if !failing {
					failing = true
					_ = writeStderr("amq owner watch: %v; the last list is kept\n", err)
				}
				complete = false
			} else {
				failing, complete = false, next.Coverage.Complete
				next.Follows = ownerask.RetainedFollowResults(next.followStates, follows, complete)
				next.Followed = len(next.Follows)
				lines, rows, follows = ownerWatchDiff(rows, follows, next)
			}
		}
		if now.Sub(beat) >= heartbeat {
			beat = now
			lines = append(lines, ownerWatchLine{Event: "heartbeat", Open: len(rows), Blocking: ownerWatchBlocking(rows), Followed: len(follows), Follows: follows, Complete: complete, At: now.UTC()})
		}
		for _, line := range lines {
			if err := enc.Encode(line); err != nil {
				return err
			}
		}
	}
}

// ownerWatchDiff returns the lines that turn rows into the result, each with
// the counts after it, and the new rows. A request that is gone is closed,
// unless no message closed it and a root or a file that holds it, or an
// earlier message it refers to, was not read: then it may still wait, so it is
// kept and counted. A request whose earlier message is missing is decided by
// the list.
func ownerWatchDiff(rows map[[2]string]ownerRequestRow, follows []thread.Follow, result ownerRequestsResult) ([]ownerWatchLine, map[[2]string]ownerRequestRow, []thread.Follow) {
	var lines []ownerWatchLine
	currentFollows, followed := result.Follows, result.Followed
	if !result.Coverage.Complete {
		currentFollows, followed = follows, len(follows)
	} else if !reflect.DeepEqual(follows, currentFollows) {
		lines = append(lines, ownerWatchLine{Event: "followed", Open: len(rows), Blocking: ownerWatchBlocking(rows), Followed: followed, Follows: currentFollows, Complete: true})
	}
	open, blocking := len(rows), ownerWatchBlocking(rows)
	// add appends the line for a request that goes from old to row, where
	// nil is no request, with the counts after it.
	add := func(line ownerWatchLine, old, row *ownerRequestRow) {
		if old != nil {
			open--
			if old.countsBlocking() {
				blocking--
			}
		}
		if row != nil {
			open++
			if row.countsBlocking() {
				blocking++
			}
		}
		line.Open, line.Blocking, line.Followed, line.Complete = open, blocking, followed, result.Coverage.Complete
		line.Follows = currentFollows
		lines = append(lines, line)
	}
	next := map[[2]string]ownerRequestRow{}
	for _, row := range result.Requests {
		key := [2]string{row.RootID, row.ID}
		next[key] = row
		old, ok := rows[key]
		// A copy that moved, for example when the owner reads it, changes
		// nothing.
		old.roots, row.roots = nil, nil
		if !ok {
			add(ownerWatchLine{Event: "opened", Request: &row}, nil, &row)
		} else if !reflect.DeepEqual(old, row) {
			add(ownerWatchLine{Event: "changed", Request: &row}, &old, &row)
		}
	}
	for key, row := range rows {
		if _, ok := next[key]; ok {
			continue
		}
		if !result.closed[key[1]] && ownerask.Missed(result.Coverage.Skipped, result.Coverage.UnresolvedLineage, key[1], row.roots...) {
			next[key] = row
			continue
		}
		add(ownerWatchLine{Event: "closed", RootID: key[0], ID: key[1]}, &row, nil)
	}
	return lines, next, currentFollows
}

func ownerWatchBlocking(rows map[[2]string]ownerRequestRow) int {
	blocking := 0
	for _, row := range rows {
		if row.countsBlocking() {
			blocking++
		}
	}
	return blocking
}

// ownerWatchDirs lists the folders whose change can change the list: the base,
// for a new session, each base folder that is not a session yet, for its
// agents folder, and in each root the owner's new and sent mail. A folder
// that does not exist yet is watched at its nearest existing parent, up to
// the root, which changes when the folder is made. A move to cur changes
// nothing. When the base cannot be listed, it still lists the base root's
// folders.
func ownerWatchDirs(base string, followDirs []string) []string {
	// The folder watch does not follow a link, so it watches the folder that
	// a base link points to.
	if real, err := filepath.EvalSymlinks(base); err == nil {
		base = real
	}
	dirs := []string{base}
	children, _ := os.ReadDir(base)
	for _, child := range children {
		// The base's own folders hold no session and change often. A folder
		// that cannot be read would stop the whole watch: only a folder whose
		// agents folder is truly absent is watched.
		if _, skip, skipped := classifySessionChild(base, child.Name()); skipped && skip.Reason == "not_a_session" && !baseOwnsDirName(child.Name()) {
			if _, err := os.Lstat(filepath.Join(skip.Path, "agents")); errors.Is(err, fs.ErrNotExist) {
				dirs = append(dirs, skip.Path)
			}
		}
	}
	sessions, _ := thread.SessionRoots(base)
	for _, root := range append([]thread.ScanRoot{{Root: base}}, sessions...) {
		for _, dir := range []string{fsq.AgentInboxNew(root.Root, thread.HumanHandle), fsq.AgentOutboxSent(root.Root, thread.HumanHandle)} {
			for dir != root.Root && !dirExists(dir) {
				dir = filepath.Dir(dir)
			}
			if !slices.Contains(dirs, dir) {
				dirs = append(dirs, dir)
			}
		}
	}
	for _, dir := range followDirs {
		if !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

// ownerFollowWatchDirs names where a live follow's result or end can appear.
// Request results can be written by any recipient and received by the
// requester, in the sessions that hold the request or its routed recipient.
// The watch reuses the same owner scan as the request list.
func ownerFollowWatchDirs(found ownerask.Result, roots []thread.ScanRoot) []string {
	rootOf := map[string]string{}
	for _, root := range roots {
		rootOf[root.Session] = root.Root
	}
	dirs := []string{}
	add := func(session, dir string) {
		root := rootOf[session]
		if root == "" {
			return
		}
		for dir != root && !dirExists(dir) {
			dir = filepath.Dir(dir)
		}
		dirs = append(dirs, dir)
	}
	for _, follow := range found.Follows {
		if follow.State != thread.FollowFollowing && follow.State != thread.FollowCannotTell {
			continue
		}
		writer := thread.FollowWriterSentMailbox(follow.Record)
		add(writer.Session, fsq.AgentOutboxSent(rootOf[writer.Session], follow.Record.From))
		for _, entry := range found.Entries {
			if entry.ID != follow.Target {
				continue
			}
			for _, occurrence := range entry.Occurrences {
				if entry.From != thread.HumanHandle {
					add(occurrence.Session, fsq.AgentInboxNew(rootOf[occurrence.Session], entry.From))
				}
				for _, recipient := range entry.To {
					handle, routedSession, routed := strings.Cut(recipient, "@")
					session := occurrence.Session
					if routed {
						session = routedSession
					}
					if handle != "" && handle != thread.HumanHandle {
						add(session, fsq.AgentOutboxSent(rootOf[session], handle))
					}
				}
			}
		}
	}
	slices.Sort(dirs)
	return slices.Compact(dirs)
}
