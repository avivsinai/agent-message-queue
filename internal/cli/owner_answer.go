package cli

import (
	"flag"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/ownerask"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// runOwnerAnswer finds the question by id, in any state, to read its options.
// It turns the owner's option into a label by the phone's rule and sends it
// with amq reply --me user, which runs every check of an owner answer.
func runOwnerAnswer(args []string) error {
	fs := flag.NewFlagSet("owner answer", flag.ContinueOnError)
	var rootFlag string
	registerImplicitRootFlag(fs, &rootFlag, "Root directory for the queue")
	jsonFlag := fs.Bool("json", false, "Emit the JSON of amq reply")
	usage := usageWithFlags(fs, "amq owner answer <request-id> <option> [--json] [options]",
		"Answer a question to the owner (handle user), by the id that amq owner list prints. A todo or a review request is answered with amq reply.",
		"<option> names an option as on the phone: its label with case folded, else its number (1 is option A of amq owner list). A label that two options fold to names none.",
		"For a question without options, <option> is the answer text, read as amq reply --body reads it.",
		"The answer is sent by amq reply --me user from the root that holds the question, and amq reply decides: it refuses a second answer to a decision question.",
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
	roots, err := projectScanRoots(base)
	if err != nil {
		return err
	}
	found := ownerask.Open(roots, time.Time{})
	i := slices.IndexFunc(found.Owner, func(ob *thread.Obligation) bool { return ob.Opener.ID == id })
	if i < 0 {
		return NotFoundError("no request to the owner has id %s; amq owner list shows the open requests", id)
	}
	ob := found.Owner[i]
	if ob.Opener.Kind != format.KindQuestion {
		return UsageError("request %s is a %s; amq owner answer answers questions: use amq reply --me user --id %s", id, ob.Opener.Kind, id)
	}
	rootOf := map[string]string{}
	for _, root := range roots {
		rootOf[root.Session] = root.Root
	}
	// amq reply answers from one root, so a request with a copy in the
	// owner's mailbox of two roots is refused with both.
	var copies []string
	for _, o := range ob.Opener.Occurrences {
		if o.Agent == thread.HumanHandle && !slices.Contains(copies, rootOf[o.Session]) {
			copies = append(copies, rootOf[o.Session])
		}
	}
	if len(copies) > 1 {
		return UsageError("request %s has a copy in more than one root, %s; answer it with amq reply --me user --root <root> --id %s", id, strings.Join(copies, " and "), id)
	}
	body := choice
	if d, ok, _ := ownerask.Decision(*ob.Opener); ok {
		options := ownerask.Options(ob.Opener.Labels, d.Options)
		if body, ok = ownerask.DecisionLabel(options, choice); !ok {
			return UsageError("request %s: %q names no single option; answer with %s", id, choice, ownerask.OptionChoices(options))
		}
	}
	reply := []string{"--root", rootOf[ownerRequestSession(ob)], "--me", thread.HumanHandle, "--id", id, "--body", body}
	if *jsonFlag {
		reply = append(reply, "--json")
	}
	return runReply(reply)
}
