package cli

import (
	"flag"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/ownerask"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// runOwnerAnswer turns an option number or label into the option's label and
// sends it with amq reply --me user, which runs every check of an owner
// answer, so a decision question still takes one answer.
func runOwnerAnswer(args []string) error {
	fs := flag.NewFlagSet("owner answer", flag.ContinueOnError)
	var rootFlag string
	registerImplicitRootFlag(fs, &rootFlag, "Root directory for the queue")
	jsonFlag := fs.Bool("json", false, "Emit the JSON of amq reply")
	usage := usageWithFlags(fs, "amq owner answer <request-id> <option> [--json] [options]",
		"Answer a question that waits on the owner (handle user), by the id that amq owner list prints.",
		"<option> is an option number (1 is option A of amq owner list) or an option label, with case folded. It must name one option.",
		"For a question without options, <option> is the answer text, read as amq reply --body reads it.",
		"The answer is sent by amq reply --me user, with all its checks: a decision question takes one answer from the owner.",
		"A request that someone other than the owner closed is refused.",
		"Owner answers require an unpinned owner terminal outside an agent session.")
	flagArgs, positionals := splitInstructionArgs(fs, args)
	if handled, err := parseFlagsAllowPositionals(fs, flagArgs, usage); err != nil || handled {
		return err
	}
	if len(positionals) != 2 {
		return UsageError("amq owner answer takes a request id and an option; usage: amq owner answer <request-id> <option>")
	}
	id, choice := positionals[0], positionals[1]
	base, err := sessionBaseRoot(rootFlag)
	if err != nil {
		return err
	}
	if err := guardOwnerProofWrite(base, thread.HumanHandle); err != nil {
		return err
	}
	sessions, err := canonicalSessionRoots(base)
	if err != nil {
		return err
	}
	roots := append([]thread.ScanRoot{{Root: base}}, sessions...)
	found := ownerask.Open(roots, time.Time{})
	requests := slices.Concat(found.Owed, found.Closed)
	i := slices.IndexFunc(requests, func(ob *thread.Obligation) bool { return ob.Opener.ID == id })
	if i < 0 {
		return NotFoundError("no request %s waits on the owner; amq owner list shows the open requests", id)
	}
	ob := requests[i]
	// After the owner's own answer, amq reply decides whether another may
	// follow: it refuses a second answer to a decision question. A request
	// that someone else closed no longer waits on the owner.
	if ob.Closed && (ob.ClosedBy == nil || ob.ClosedBy.From != thread.HumanHandle) {
		return UsageError("request %s is closed: it no longer waits on the owner", id)
	}
	if ob.Opener.Kind != format.KindQuestion {
		return UsageError("request %s is a %s; amq owner answer answers questions: use amq reply --me user --id %s", id, ob.Opener.Kind, id)
	}
	body := choice
	if d, ok, _ := ownerask.Decision(*ob.Opener); ok {
		if body, err = ownerAnswerOption(ownerask.Options(ob.Opener.Labels, d.Options), choice); err != nil {
			return UsageError("request %s: %v", id, err)
		}
	}
	held := slices.IndexFunc(roots, func(r thread.ScanRoot) bool { return r.Session == ownerRequestSession(ob) })
	reply := []string{"--root", roots[held].Root, "--me", thread.HumanHandle, "--id", id, "--body", body}
	if *jsonFlag {
		reply = append(reply, "--json")
	}
	return runReply(reply)
}

// ownerAnswerOption returns the label of the one option that choice names: by
// its number, 1-based in the order amq owner list shows, or by its label with
// case folded. A choice that names two options is refused.
func ownerAnswerOption(options []format.DecisionOption, choice string) (string, error) {
	var named []string
	n, numErr := strconv.Atoi(choice)
	if numErr == nil && n >= 1 && n <= len(options) {
		named = append(named, options[n-1].Label)
	}
	for _, option := range options {
		if strings.EqualFold(option.Label, choice) && !slices.Contains(named, option.Label) {
			named = append(named, option.Label)
		}
	}
	switch {
	case len(named) == 1:
		return named[0], nil
	case len(named) > 1:
		return "", fmt.Errorf("option %q names more than one option: %q", choice, named)
	case numErr == nil:
		return "", fmt.Errorf("option %d is out of range: the question has %d options", n, len(options))
	}
	return "", fmt.Errorf("option %q matches no option label", choice)
}
