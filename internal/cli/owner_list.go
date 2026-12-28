package cli

import (
	"cmp"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/ownerask"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const ownerRequestsSchema = "amq/owner-requests/v1"

type ownerRequestsResult struct {
	Schema   string            `json:"schema"`
	Coverage ownerCoverage     `json:"coverage"`
	Open     int               `json:"open"`
	Blocking int               `json:"blocking"`
	Older    int               `json:"older"`
	Requests []ownerRequestRow `json:"requests"`
}

// ownerCoverage is complete only when every root and every file was read.
type ownerCoverage struct {
	Roots         int                `json:"roots"`
	Read          int                `json:"read"`
	Complete      bool               `json:"complete"`
	MaxAgeSeconds int64              `json:"max_age_seconds"`
	Failed        []ownerask.Failure `json:"failed"`
}

// ownerRequestRow is one request, without its body. RootID is the root_id of
// amq env --json for the owner's root, empty where the platform has none.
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
}

func runOwner(args []string) error {
	switch {
	case len(args) == 0 || isHelp(args[0]):
		return printGroupUsage(findCommand("owner"))
	case args[0] == "list":
		return runOwnerList(args[1:])
	}
	return formatUnknownSubcommand("owner", args[0])
}

func runOwnerList(args []string) error {
	fs := flag.NewFlagSet("owner list", flag.ContinueOnError)
	common := addCommonFlags(fs)
	maxAgeFlag := fs.String("max-age", fmt.Sprintf("%dd", thread.DefaultObligationMaxAge/(24*time.Hour)), "Mark requests older than this as older (e.g. 14d, 36h; 0 = none)")
	usage := usageWithFlags(fs, "amq owner list [--max-age <dur>] [options]",
		"List the open requests that wait on the owner (handle user) in the base root and every session.",
		"A reply or settlement in any session closes a request. An older request stays listed.",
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
	sessions, err := canonicalSessionRoots(base)
	if err != nil {
		return err
	}
	roots := append([]thread.ScanRoot{{Root: base}}, sessions...)
	var cutoff time.Time
	if maxAge > 0 {
		cutoff = time.Now().UTC().Add(-maxAge)
	}
	owed, failed := ownerask.Open(roots, cutoff)
	result := ownerRequestsResult{Schema: ownerRequestsSchema, Requests: []ownerRequestRow{}, Coverage: ownerCoverage{
		Roots: len(roots), Read: len(roots), Complete: len(failed) == 0, MaxAgeSeconds: int64(maxAge / time.Second), Failed: failed,
	}}
	for _, f := range failed {
		if f.Path == "" {
			result.Coverage.Read--
		}
	}
	rootIDs := map[string]string{}
	for _, root := range roots {
		rootIDs[root.Session], _ = resolveTreeIdentityToken(root.Root)
	}
	for _, ob := range owed {
		opener := ob.Opener
		row := ownerRequestRow{RootID: rootIDs[ob.Owner.Session], ID: opener.ID, Kind: opener.Kind, From: ob.Requester, Subject: opener.Subject, Since: opener.RawTime.UTC(), ReplyBy: opener.ReplyBy, Older: ob.Expired}
		if d, ok, why := ownerask.Decision(*opener); ok {
			row.Blocking, row.Recommended, row.Options = d.Blocking, d.Recommended, ownerask.Options(opener.Labels, d.Options)
			if d.IsOneWayDoor() {
				row.Door = format.DoorOneWay
			}
		} else {
			row.NotValid = why
		}
		result.Requests = append(result.Requests, row)
		result.Open++
		if row.Blocking {
			result.Blocking++
		}
		if row.Older {
			result.Older++
		}
	}
	// The board's order: open blocking, then open, then older; oldest first.
	rank := func(row ownerRequestRow) int {
		if row.Older {
			return 2
		} else if row.Blocking {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(result.Requests, func(a, b ownerRequestRow) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), a.Since.Compare(b.Since), cmp.Compare(a.ID, b.ID))
	})
	if common.JSON {
		return writeJSON(os.Stdout, result)
	}
	return writeStdout("%s", ownerRequestsText(result))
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
		fmt.Fprintf(&b, "  [%s] %s · from %s · since %s", tag, row.Subject, participantLabel(row.From), row.Since.Format(time.RFC3339))
		if row.ReplyBy != "" {
			b.WriteString(" · reply by " + row.ReplyBy)
		}
		b.WriteString("\n")
		for i, option := range row.Options {
			fmt.Fprintf(&b, "    %c) %s", 'A'+i, option.Label)
			if option.Label == row.Recommended {
				b.WriteString(" (recommended)")
			}
			b.WriteString("\n")
		}
		if row.NotValid != "" {
			fmt.Fprintf(&b, "    Decision not valid: %s\n", row.NotValid)
		}
	}
	for _, f := range result.Coverage.Failed {
		fmt.Fprintf(&b, "  Not read: %s: %s\n", strings.TrimSpace(sessionLabel(f.Session)+" "+f.Path), f.Error)
	}
	return b.String()
}
