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
	case "declare":
		return runTeamDeclare(args[1:])
	case "close":
		return runTeamClose(args[1:])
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
	if err := guardMailboxContext("team", root, routed, false, common.rootExplicit()); err != nil {
		return "", "", err
	}
	base, err := sessionBaseRoot(root)
	if err != nil {
		return "", "", err
	}
	return root, base, nil
}

func runTeamClose(args []string) error {
	fs := flag.NewFlagSet("team close", flag.ContinueOnError)
	common := addCommonFlags(fs)
	usage := usageWithFlags(fs, "amq team close [options] <session>",
		"Close a declared team record without touching harnesses or launch state.",
		"Only an unpinned owner shell or the reserved user handle may change records. Model history stays unchanged.",
		"A launched record must use amq launch close --session <session>.")
	if handled, err := parseFlagsAllowPositionals(fs, args, usage); handled || err != nil {
		return err
	}
	if fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "" {
		return UsageError("amq team close requires exactly one session name")
	}
	session := fs.Arg(0)
	if err := guardTeamRecordOwner(common.Root, common.Me, "amq team close"); err != nil {
		return err
	}
	_, base, err := resolveTeamSession(common, session)
	if err != nil && GetExitCode(err) == ExitNotFound {
		// Closing an existing declaration must not require its child folder.
		// Re-resolve only the base through the same pins and owner context.
		var root string
		root, _, err = resolveMailboxRoot(common, "")
		if err == nil {
			err = guardMailboxContext("team", root, false, false, common.rootExplicit())
		}
		if err == nil {
			base, err = sessionBaseRoot(root)
		}
	}
	if err != nil {
		return err
	}
	record, err := team.CloseDeclaredRecord(base, session)
	if errors.Is(err, iofs.ErrNotExist) {
		return NotFoundError("team record for session %q not found", session)
	}
	if errors.Is(err, team.ErrRecordExists) || errors.Is(err, team.ErrRecordUnreadable) {
		return ActionRequiredError("%v", err)
	}
	if err != nil {
		return err
	}
	if common.JSON {
		return writeJSON(os.Stdout, map[string]any{
			"schema": "amq/team-record/v1", "action": "closed", "session": record.Session,
			"origin": record.Origin, "state": record.State, "created_utc": record.CreatedUTC, "closed_utc": record.ClosedUTC,
		})
	}
	return writeStdoutLine("Closed " + session + ". Declared model history is unchanged.")
}
