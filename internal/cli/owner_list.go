package cli

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/ownerask"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const ownerRequestsSchema = "amq/owner-requests/v1"

type ownerRequestsResult struct {
	Schema       string            `json:"schema"`
	Coverage     ownerCoverage     `json:"coverage"`
	Open         int               `json:"open"`
	Blocking     int               `json:"blocking"`
	Older        int               `json:"older"`
	Followed     int               `json:"followed"`
	Requests     []ownerRequestRow `json:"requests"`
	Follows      []thread.Follow   `json:"follows"`
	closed       map[string]bool   // the ids of the requests a message closed
	followDirs   []string          // folders where a live follow can change
	followStates []thread.Follow   // all states, for the stateful watch
}

// ownerCoverage is complete only when every root and every file was read and
// every message to or from the owner could be judged. Skipped,
// UnresolvedLineage and Ambiguous name what was not, as thread open does.
type ownerCoverage struct {
	Roots             int                 `json:"roots"`
	Read              int                 `json:"read"`
	Complete          bool                `json:"complete"`
	MaxAgeSeconds     int64               `json:"max_age_seconds"`
	Skipped           []thread.Skipped    `json:"skipped"`
	UnresolvedLineage []thread.Unresolved `json:"unresolved_lineage"`
	Ambiguous         []thread.Ambiguous  `json:"ambiguous"`
}

// ownerRequestRow is one request, without its body. RootID is the root_id of
// amq env --json for a root that holds a copy of the request, empty where the
// platform has none.
type ownerRequestRow struct {
	RootID      string                  `json:"root_id,omitempty"`
	ID          string                  `json:"id"`
	Kind        string                  `json:"kind"`
	From        participant             `json:"from"`
	Subject     string                  `json:"subject"`
	Since       time.Time               `json:"since"`
	ReplyBy     string                  `json:"reply_by,omitempty"`
	Blocking    bool                    `json:"blocking"`
	Door        string                  `json:"door,omitempty"`
	Options     []format.DecisionOption `json:"options,omitempty"`
	Recommended string                  `json:"recommended,omitempty"`
	NotValid    string                  `json:"not_valid,omitempty"`
	Older       bool                    `json:"older"`
	roots       []string                // the roots that hold a copy
}

func runOwner(args []string) error {
	switch {
	case len(args) == 0 || isHelp(args[0]):
		return printGroupUsage(findCommand("owner"))
	case args[0] == "list":
		return runOwnerList(args[1:])
	case args[0] == "watch":
		return runOwnerWatch(args[1:])
	case args[0] == "follow":
		return runOwnerFollow(args[1:])
	case args[0] == "unfollow":
		return runOwnerUnfollow(args[1:])
	case args[0] == "answer":
		return runOwnerAnswer(args[1:])
	}
	return formatUnknownSubcommand("owner", args[0])
}

func runOwnerList(args []string) error {
	fs := flag.NewFlagSet("owner list", flag.ContinueOnError)
	common := addCommonFlags(fs)
	maxAgeFlag := ownerMaxAgeFlag(fs)
	usage := usageWithFlags(fs, "amq owner list [--max-age <dur>] [options]",
		"List the open requests that wait on the owner (handle user) in the base root and every session.",
		"A reply or settlement in any session closes a request. An older request stays listed.",
		"The followed count and follows list contain only proved, unended follow results.",
		"Read-only: it never moves a message, writes a receipt, or reads a body.")
	if handled, err := parseFlags(fs, args, usage); err != nil || handled {
		return err
	}
	maxAge, err := parseMaxAge(*maxAgeFlag)
	if err != nil {
		return UsageError("--max-age: %v", err)
	}
	base, err := sessionBaseRoot(common.Root)
	if err != nil {
		return err
	}
	result, err := ownerRequests(base, maxAge, nil)
	if err != nil {
		return err
	}
	if common.JSON {
		return writeJSON(os.Stdout, result)
	}
	return writeStdout("%s", ownerRequestsText(result))
}

// ownerMaxAgeFlag adds the --max-age flag of amq owner list and watch.
func ownerMaxAgeFlag(fs *flag.FlagSet) *string {
	return fs.String("max-age", fmt.Sprintf("%dd", thread.DefaultObligationMaxAge/(24*time.Hour)), "Mark requests older than this as older (e.g. 14d, 36h; 0 = none)")
}

// countsBlocking reports whether the row counts as blocking. As on the board,
// an older request is counted as older only.
func (row ownerRequestRow) countsBlocking() bool { return row.Blocking && !row.Older }

// ownerRequests reads the base root and every session under base once.
func ownerRequests(base string, maxAge time.Duration, cache *ownerask.Cache) (ownerRequestsResult, error) {
	roots, err := thread.ProjectRoots(base)
	if err != nil {
		return ownerRequestsResult{}, err
	}
	var cutoff time.Time
	if maxAge > 0 {
		cutoff = time.Now().UTC().Add(-maxAge)
	}
	found := ownerask.Open(roots, cutoff, cache)
	unread := unreadSessionFolders(base)
	found = found.WithAdditionalSkipped(unread)
	follows := found.FollowResults()
	result := ownerRequestsResult{Schema: ownerRequestsSchema, Open: len(found.Owed), Requests: ownerRequestRows(found.Owed, roots), Coverage: ownerCoverage{
		Roots: len(roots) + len(unread), Read: found.Read, Complete: found.Complete(),
		MaxAgeSeconds: int64(maxAge / time.Second), Skipped: found.Skipped, UnresolvedLineage: found.Unresolved, Ambiguous: found.Ambiguous,
	}, Followed: len(follows), Follows: follows}
	result.followStates = found.Follows
	result.closed = map[string]bool{}
	for _, ob := range found.Owner {
		if ob.Closed {
			result.closed[ob.Opener.ID] = true
		}
	}
	for _, row := range result.Requests {
		if row.countsBlocking() {
			result.Blocking++
		}
		if row.Older {
			result.Older++
		}
	}
	result.followDirs = ownerFollowWatchDirs(found, roots)
	return result, nil
}

// unreadSessionFolders lists each folder under base, other than the base's
// own state folders, that may be a session the session list leaves out: a
// link whose target is missing or holds an agents entry, one whose agents
// folder cannot be opened, is a link or is not a folder, and one with a
// legacy name or a name that is not valid. Each is a root not read.
func unreadSessionFolders(base string) []thread.Skipped {
	unread := []thread.Skipped{}
	children, _ := os.ReadDir(base)
	for _, child := range children {
		link := child.Type()&os.ModeSymlink != 0
		if !child.IsDir() && !link || baseOwnsDirName(child.Name()) {
			continue
		}
		path := filepath.Join(base, child.Name())
		item, skip, _ := classifySessionChild(base, child.Name())
		agents, err := os.Lstat(filepath.Join(path, "agents"))
		why := ""
		switch {
		case link:
			// A missing target can be a session on a disk that is not mounted.
			if target, statErr := os.Stat(path); statErr != nil || (target.IsDir() && !errors.Is(err, os.ErrNotExist)) {
				why = "the session folder is a link"
			}
		case err != nil && !errors.Is(err, os.ErrNotExist):
			why = err.Error()
		case skip.Reason == "non_canonical_name":
			why = "a session with a name that is not valid is not read"
		case item.Kind == sessionKindLegacy:
			why = "a session with a legacy name is not read"
		case err == nil && !agents.IsDir():
			why = "its agents entry is a link or not a folder"
		}
		if why != "" {
			unread = append(unread, thread.Skipped{Path: path, Error: why})
		}
	}
	return unread
}

// ownerRequestRows maps each owed request to its row, in the board's order.
func ownerRequestRows(owed []*thread.Obligation, roots []thread.ScanRoot) []ownerRequestRow {
	rows := []ownerRequestRow{}
	rootOf, rootIDs := map[string]string{}, map[string]string{}
	for _, root := range roots {
		rootOf[root.Session] = root.Root
	}
	for _, ob := range owed {
		opener := ob.Opener
		held := ownerRequestSession(ob)
		if _, ok := rootIDs[held]; !ok {
			rootIDs[held], _ = resolveTreeIdentityToken(rootOf[held])
		}
		row := ownerRequestRow{RootID: rootIDs[held], ID: opener.ID, Kind: opener.Kind, From: ob.Requester, Subject: opener.Subject, Since: opener.RawTime.UTC(), ReplyBy: opener.ReplyBy, Older: ob.Expired}
		if d, ok, why := ownerask.Decision(*opener); ok {
			row.Blocking, row.Recommended, row.Options = d.Blocking, d.Recommended, ownerask.Options(opener.Labels, d.Options)
			if d.IsOneWayDoor() {
				row.Door = format.DoorOneWay
			}
		} else if why != "" {
			row.NotValid = format.DecisionNotValidSentence(format.DecisionKey, why)
		}
		for _, occurrence := range opener.Occurrences {
			row.roots = append(row.roots, rootOf[occurrence.Session])
		}
		rows = append(rows, row)
	}
	sortOwnerRequests(rows)
	return rows
}

// ownerRequestSession is the session of the root that holds the request: the
// owner's session when it holds a copy, else the session of the first copy
// read, never a root that was not seen to hold it.
func ownerRequestSession(ob *thread.Obligation) string {
	if slices.ContainsFunc(ob.Opener.Occurrences, func(o thread.Occurrence) bool { return o.Session == ob.Owner.Session }) {
		return ob.Owner.Session
	}
	return ob.Opener.Occurrences[0].Session
}

// sortOwnerRequests puts rows in the board's order: open blocking, then
// open, then older; oldest first in each group.
func sortOwnerRequests(rows []ownerRequestRow) {
	rank := func(row ownerRequestRow) int {
		if row.Older {
			return 2
		} else if row.Blocking {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(rows, func(a, b ownerRequestRow) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), a.Since.Compare(b.Since), cmp.Compare(a.ID, b.ID))
	})
}

func ownerRequestsText(result ownerRequestsResult) string {
	var b strings.Builder
	switch result.Open {
	case 0:
		b.WriteString("No request waits on you.")
	case 1:
		fmt.Fprintf(&b, "1 request waits on you (%d blocking, %d older).", result.Blocking, result.Older)
	default:
		fmt.Fprintf(&b, "%d requests wait on you (%d blocking, %d older).", result.Open, result.Blocking, result.Older)
	}
	complete := "complete"
	if !result.Coverage.Complete {
		complete = "incomplete"
	}
	fmt.Fprintf(&b, " Coverage: %d of %d roots read, %s.\n", result.Coverage.Read, result.Coverage.Roots, complete)
	for _, row := range result.Requests {
		tag := row.Kind
		if row.Blocking {
			tag += ", blocking"
		}
		if row.Older {
			tag += ", older"
		}
		if row.Door != "" {
			tag += ", " + row.Door
		}
		subject := row.Subject
		if subject == "" {
			subject = "(no subject)"
		}
		// Agents write these fields: no control byte reaches the terminal.
		fmt.Fprintf(&b, "  [%s] %s · from %s · since %s", tag, sanitizeForTTY(subject), sanitizeForTTY(participantLabel(row.From)), row.Since.Format(time.RFC3339))
		if row.ReplyBy != "" {
			b.WriteString(" · reply by " + sanitizeForTTY(row.ReplyBy))
		}
		b.WriteString(" · id " + sanitizeForTTY(row.ID))
		b.WriteString("\n")
		for i, option := range row.Options {
			fmt.Fprintf(&b, "    %c) %s", 'A'+i, option.Label)
			if option.Label == row.Recommended {
				b.WriteString(" (recommended)")
			}
			b.WriteString("\n")
		}
		if row.NotValid != "" {
			fmt.Fprintf(&b, "    %s\n", sanitizeForTTY(row.NotValid))
		}
	}
	for _, skipped := range result.Coverage.Skipped {
		fmt.Fprintf(&b, "  Not read: %s\n", sanitizeForTTY(skipped.Path+": "+skipped.Error))
	}
	for _, un := range result.Coverage.UnresolvedLineage {
		fmt.Fprintf(&b, "  Unresolved: %s\n", sanitizeForTTY(un.ID+" from "+un.From+" refers to "+un.Reason+" "+un.MissingRef))
	}
	for _, amb := range result.Coverage.Ambiguous {
		fmt.Fprintf(&b, "  Ambiguous: %s\n", sanitizeForTTY(amb.ID+" from "+amb.From+": "+amb.Reason))
	}
	return b.String()
}
