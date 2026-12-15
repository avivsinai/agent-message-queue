package cli

import (
	"errors"
	"flag"
	"fmt"
	iofs "io/fs"
	"os"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/team"
)

type teamLifecycleResult struct {
	Schema      string `json:"schema"`
	Name        string `json:"name"`
	Wanted      string `json:"wanted"`
	RecordState string `json:"record_state"`
	Outcome     string `json:"outcome"`
	Reason      string `json:"reason,omitempty"`
}

func runTeam(args []string) error {
	if len(args) == 0 || isHelp(args[0]) {
		return printGroupUsage(findCommand("team"))
	}
	switch args[0] {
	case "declare":
		return runTeamDeclare(args[1:])
	case "list":
		return runTeamList(args[1:])
	case "close":
		return runTeamLifecycle("closed", args[1:])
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
	if err := guardMailboxContext("team", root, routed, false, common.rootExplicit()); err != nil {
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
		root, _, resolveErr := resolveMailboxRoot(common, "")
		if resolveErr == nil {
			resolveErr = guardMailboxContext("team", root, false, false, common.rootExplicit())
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
	listing, err := team.ReadAll(baseRootOf(resolveRoot(common.Root)))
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
	return runTeamLifecycle("closed", args)
}

func runTeamLifecycle(want string, args []string) error {
	operation := "open"
	if want == "closed" {
		operation = "close"
	}
	fs := flag.NewFlagSet("team "+operation, flag.ContinueOnError)
	common := addCommonFlags(fs)
	usage := usageWithFlags(fs, "amq team "+operation+" [options] NAME [--json]",
		"Change one declared team record's lifecycle state.",
		"Only an unmarked owner terminal may write.",
		"Launched teams keep their launch-owned lifecycle; use amq launch close.")
	if handled, err := parseFlagsAllowPositionals(fs, args, usage); err != nil || handled {
		return err
	}
	if fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "" {
		return UsageError("team %s requires exactly one NAME", operation)
	}
	name := fs.Arg(0)
	if err := validateSessionName(name); err != nil {
		return UsageError("team name: %v", err)
	}
	result := teamLifecycleResult{Schema: "amq/team-lifecycle/v1", Name: name, Wanted: want, Outcome: "action_required"}
	finish := func(err error) error {
		if common.JSON {
			if writeErr := writeJSON(os.Stdout, result); writeErr != nil {
				return writeErr
			}
		}
		return err
	}
	if err := guardTeamRecordOwner(common.Root, common.Me, "amq team "+operation); err != nil {
		result.Reason = err.Error()
		return finish(err)
	}
	root, err := resolveTeamRecordBase(common, name)
	if err != nil {
		result.Reason = err.Error()
		return finish(err)
	}
	record, err := team.ReadRecord(root, name)
	if err := teamRecordError(name, err); err != nil {
		result.Reason = err.Error()
		return finish(err)
	}
	result.RecordState = record.State
	if record.Origin != team.OriginDeclared {
		result.Reason = fmt.Sprintf("this team was launched; use amq launch close --session %s", name)
		return finish(errors.New(result.Reason))
	}
	var updated team.Record
	if want == "closed" {
		updated, err = team.CloseDeclaredRecord(root, name)
	} else {
		updated, err = team.Transition(root, name, want, record.SubjectDigest, time.Now())
	}
	if err := teamRecordError(name, err); err != nil {
		result.Reason = err.Error()
		return finish(err)
	}
	action := "opened"
	message := "Opened "
	if want == "closed" {
		action = "closed"
		message = "Closed "
	}
	if common.JSON {
		return writeJSON(os.Stdout, map[string]any{
			"schema": "amq/team-lifecycle/v1", "action": action, "session": updated.Session,
			"origin": updated.Origin, "state": updated.State, "created_utc": updated.CreatedUTC, "closed_utc": updated.ClosedUTC,
		})
	}
	return writeStdoutLine(message + name + ". Declared model history is unchanged.")
}

// teamRecordError keeps the record outcomes of the declared close: a missing
// record is NotFound, an unreadable or conflicting one needs owner action.
func teamRecordError(name string, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, iofs.ErrNotExist):
		return NotFoundError("team record for session %q not found", name)
	case errors.Is(err, team.ErrRecordExists), errors.Is(err, team.ErrRecordUnreadable), errors.Is(err, team.ErrRecordConflict):
		return ActionRequiredError("%v", err)
	}
	return err
}
