package cli

import (
	"errors"
	"flag"
	iofs "io/fs"
	"os"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/team"
)

func runTeam(args []string) error {
	if len(args) == 0 || isHelp(args[0]) {
		return printGroupUsage(findCommand("team"))
	}
	switch args[0] {
	case "new":
		return runTeamNew(args[1:])
	case "defaults":
		return runTeamDefaults(args[1:])
	case "declare":
		return runTeamDeclare(args[1:])
	case "scale":
		return runTeamScale(args[1:])
	case "list":
		return runTeamList(args[1:])
	case "close":
		return runTeamClose(args[1:])
	case "open":
		return runTeamLifecycle("open", args[1:])
	default:
		return formatUnknownSubcommand("team", args[0])
	}
}

func guardDeclaredTeamLaunch(base, session string) error {
	if err := team.CheckLaunchAllowed(base, session); err != nil {
		return ActionRequiredError("%s", err)
	}
	return nil
}

func guardTeamRecordOwner(root, me, command string) error {
	if err := guardOwnerProofWrite(root, me); err != nil {
		return ContextMismatchError("%s: %v", command, err)
	}
	if me != "" && me != reservedHumanHandle {
		return ContextMismatchError("%s: team records must be changed by %q or an unpinned owner shell", command, reservedHumanHandle)
	}
	return nil
}

// resolveTeamSession returns the authenticated child and its parent base.
// The child is discovered by name. Never accept a competing session path.
func resolveTeamSession(common *commonFlags, session string) (string, string, error) {
	if err := validateSessionName(session); err != nil {
		return "", "", UsageError("invalid session: %v", err)
	}
	root, routed, err := resolveMailboxRoot(common, session)
	if err != nil {
		return "", "", err
	}
	if err := guardMailboxContext(common.flagSet, "team", root, routed, false, common.rootExplicit()); err != nil {
		return "", "", err
	}
	base, err := sessionBaseRoot(root)
	if err != nil {
		return "", "", err
	}
	return root, base, nil
}

func resolveTeamRecordBase(common *commonFlags, session string) (string, error) {
	_, base, err := resolveTeamSession(common, session)
	if err != nil && GetExitCode(err) == ExitNotFound {
		// Closing an existing declaration must not require its child folder.
		// Re-resolve only the base through the same pins and owner context.
		root, _, resolveErr := resolveMailboxRoot(common, "")
		if resolveErr == nil {
			resolveErr = guardMailboxContext(common.flagSet, "team", root, false, false, common.rootExplicit())
		}
		if resolveErr == nil {
			base, resolveErr = sessionBaseRoot(root)
		}
		err = resolveErr
	}
	return base, err
}

func runTeamList(args []string) error {
	fs := flag.NewFlagSet("team list", flag.ContinueOnError)
	common := addCommonFlags(fs)
	usage := usageWithFlags(fs, "amq team list [--json]", "List valid and skipped team records without reading mail.")
	if handled, err := parseFlags(fs, args, usage); err != nil || handled {
		return err
	}
	if fs.NArg() != 0 {
		return UsageError("team list accepts no positional arguments")
	}
	root := resolveRoot(common.Root)
	if err := warnListSessionMismatchFromRoot(common.rootExplicit(), baseRootOf(root), root); err != nil {
		return err
	}
	listing, err := team.ReadAll(baseRootOf(root))
	if err != nil {
		return err
	}
	if common.JSON {
		return writeJSON(os.Stdout, listing)
	}
	for _, record := range listing.Teams {
		if err := writeStdoutLine(record.Name + "\t" + record.State); err != nil {
			return err
		}
	}
	for _, skipped := range listing.Skipped {
		if err := writeStdoutLine(skipped.Name + "\tskipped\t" + skipped.Reason); err != nil {
			return err
		}
	}
	return nil
}

func runTeamClose(args []string) error {
	return runTeamLifecycle("close", args)
}

func runTeamLifecycle(operation string, args []string) error {
	summary, action, message, write := "Close", "closed", "Closed ", team.CloseDeclaredRecord
	launched := "A launched team ends with amq launch close --session <session> --stop, then amq session remove <session>."
	if operation == "open" {
		summary, action, message, write = "Open", "opened", "Opened ", team.OpenDeclaredRecord
		launched = "A launched record must use amq launch --session <session> --resume-only."
	}
	fs := flag.NewFlagSet("team "+operation, flag.ContinueOnError)
	common := addCommonFlags(fs)
	usage := usageWithFlags(fs, "amq team "+operation+" [options] <session>",
		summary+" a declared team record without touching harnesses or launch state.",
		"Only an unpinned owner shell or the reserved user handle may change records. Model history stays unchanged.",
		launched)
	if handled, err := parseFlagsAllowPositionals(fs, args, usage); handled || err != nil {
		return err
	}
	if fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "" {
		return UsageError("amq team %s requires exactly one session name", operation)
	}
	session := fs.Arg(0)
	if err := guardTeamRecordOwner(common.Root, common.Me, "amq team "+operation); err != nil {
		return err
	}
	base, err := resolveTeamRecordBase(common, session)
	if err != nil {
		return err
	}
	record, err := write(base, session)
	if operation == "open" && errors.Is(err, iofs.ErrNotExist) {
		// Reopening needs the session folder, as declaration does.
		if _, _, childErr := resolveTeamSession(common, session); childErr != nil {
			return childErr
		}
	}
	if operation == "open" && errors.Is(err, team.ErrLaunchBindingExists) {
		return ActionRequiredError("%v", err)
	}
	if err := teamRecordError(session, err); err != nil {
		return err
	}
	if common.JSON {
		return writeJSON(os.Stdout, map[string]any{
			"schema": "amq/team-record/v1", "action": action, "session": record.Session,
			"origin": record.Origin, "state": record.State, "created_utc": record.CreatedUTC, "closed_utc": record.ClosedUTC,
		})
	}
	if operation == "close" && record.Origin != team.OriginDeclared {
		// Close refuses an open launched team, so its session removal closed this.
		return writeStdoutLine("Team " + session + " has already ended.")
	}
	return writeStdoutLine(message + session + ". Declared model history is unchanged.")
}

// teamRecordError keeps the record outcomes of the declared close: a missing
// record is NotFound, an unreadable or conflicting one needs owner action.
func teamRecordError(name string, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, iofs.ErrNotExist):
		return NotFoundError("team record for session %q not found", name)
	case errors.Is(err, team.ErrRecordExists), errors.Is(err, team.ErrRecordUnreadable):
		return ActionRequiredError("%v", err)
	}
	return err
}
