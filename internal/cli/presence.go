package cli

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/presence"
	"github.com/avivsinai/agent-message-queue/internal/roster"
)

// afterServingGenerationCheck is a test-only handoff seam between authority
// validation and the presence write. It is nil outside tests.
var afterServingGenerationCheck func()

type presenceListItem struct {
	Schema             int                    `json:"schema,omitempty"`
	Handle             string                 `json:"handle"`
	Status             string                 `json:"status"`
	LastSeen           string                 `json:"last_seen,omitempty"`
	Note               string                 `json:"note,omitempty"`
	NoteAt             string                 `json:"note_at,omitempty"`
	HookActivity       *presence.HookActivity `json:"hook_activity,omitempty"`
	Kind               string                 `json:"kind"`
	PresenceApplicable bool                   `json:"presence_applicable"`
	// PresenceError is set when presence.json exists but cannot be read;
	// Status is then "unknown".
	PresenceError string `json:"presence_error,omitempty"`
	agentRegistrationJSON
}

func runPresence(args []string) error {
	if len(args) == 0 || isHelp(args[0]) {
		return printGroupUsage(findCommand("presence"))
	}
	switch args[0] {
	case "set":
		return runPresenceSet(args[1:])
	case "list":
		return runPresenceList(args[1:])
	default:
		return formatUnknownSubcommand("presence", args[0])
	}
}

func runPresenceSet(args []string) error {
	fs := flag.NewFlagSet("presence set", flag.ContinueOnError)
	common := addCommonFlags(fs)
	statusFlag := fs.String("status", "", "Status string")
	noteFlag := fs.String("note", "", "Optional note")
	fromHook := fs.Bool("from-hook", false, "Report harness activity separately from status and note")
	servingGeneration := fs.String("serving-generation", "", "Require this live pi bridge generation with --from-hook")
	usage := usageWithFlags(fs, "amq presence set --me <agent> --status <status> [options]")
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	if err := requireMe(common.Me); err != nil {
		return err
	}
	me, err := normalizeHandle(common.Me)
	if err != nil {
		return UsageError("--me: %v", err)
	}
	common.Me = me
	root := resolveRoot(common.Root)
	if me == reservedHumanHandle {
		if err := guardOwnerProofWrite(root, me); err != nil {
			return err
		}
	}

	// Validate handle against config.json
	if err := validateKnownHandles(root, common.Strict, me); err != nil {
		return err
	}

	// Zap gate: presence set mutates portable state.
	admission, err := admitZapGate(root)
	if err != nil {
		return err
	}
	defer admission.Release()

	status := strings.TrimSpace(*statusFlag)
	if status == "" {
		return UsageError("--status is required")
	}
	note := strings.TrimSpace(*noteFlag)
	if *fromHook && note != "" {
		return UsageError("--note cannot be used with --from-hook")
	}
	if *fromHook && status != "running" && status != "idle" {
		return UsageError("--from-hook requires --status running or idle")
	}
	if *servingGeneration != "" && !*fromHook {
		return UsageError("--serving-generation requires --from-hook")
	}
	var p presence.Presence
	if *servingGeneration != "" {
		p, err = presence.SetHookActivityWithCheck(root, common.Me, status, "", new(bool), true, *servingGeneration, func() error {
			live := inspectWakePiBridgeLiveness(root, common.Me, time.Now())
			if live.State != piBridgeLivenessLive && live.State != piBridgeLivenessNotReady || live.Generation != *servingGeneration {
				return ContextMismatchError("reported pi bridge no longer serves this mailbox")
			}
			if afterServingGenerationCheck != nil {
				afterServingGenerationCheck()
			}
			return nil
		})
	} else if *fromHook {
		p, err = presence.SetHookActivity(root, common.Me, status, "", new(bool), true)
	} else {
		p, err = presence.SetStatus(root, common.Me, status, note)
	}
	if err != nil {
		return err
	}
	if common.JSON {
		return writeJSON(os.Stdout, p)
	}
	if err := writeStdout("Presence updated for %s\n", common.Me); err != nil {
		return err
	}
	return nil
}

func runPresenceList(args []string) error {
	fs := flag.NewFlagSet("presence list", flag.ContinueOnError)
	common := addCommonFlags(fs)
	usage := usageWithFlags(fs, "amq presence list [options]\n\nText output includes every stored note and its own note_at age, or (age unknown) for a legacy record without one. JSON includes note_at. Only the board Floor hides notes older than liveness_window; presence list does not drop old records.")
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	root := resolveRoot(common.Root)

	// One delivery root: every mailbox there, whether or not it has
	// presence, plus the reserved human handle.
	scope := inventoryDeliveryRoot(root, classifyRoot(root))
	if scope.Err != nil {
		return scope.Err
	}
	for _, skipped := range scope.Skipped {
		if err := writeStderr("warning: skipping invalid handle %s: %s\n", skipped.Name, skipped.Reason); err != nil {
			return err
		}
	}
	rows := scope.Agents
	if !inventoryHasHandle(rows, reservedHumanHandle) && scope.Declarations.AnyPresent() {
		rows = append(rows, inventoryAgent{
			Handle:       reservedHumanHandle,
			Registration: roster.ClassifyAt(scope.Declarations, root, reservedHumanHandle),
		})
	}

	items := make([]presenceListItem, 0, len(rows))
	for _, row := range rows {
		human := row.Registration.Kind == "human"
		item := presenceListItem{
			Handle:             row.Handle,
			Status:             "unknown",
			Kind:               row.Registration.Kind,
			PresenceApplicable: !human,
		}
		if row.Presence != nil {
			item = presenceListItemFromPresence(root, *row.Presence, row.Registration.Kind, !human)
		} else if human {
			item.Status = "human"
		}
		if row.PresenceErr != nil {
			item.PresenceError = row.PresenceErr.Error()
		}
		item.agentRegistrationJSON = row.Registration.JSON()
		items = append(items, item)
	}

	if common.JSON {
		return writeJSON(os.Stdout, items)
	}
	if len(items) == 0 {
		if err := writeStdoutLine("No presence data."); err != nil {
			return err
		}
		return nil
	}
	for _, item := range items {
		if !item.PresenceApplicable {
			if err := writeStdout("%s  human\n", item.Handle); err != nil {
				return err
			}
			if item.Note != "" {
				if err := writeStdout("  %s\n", item.Note); err != nil {
					return err
				}
			}
			continue
		}
		line := item.Handle + "  " + item.Status
		if item.LastSeen != "" {
			line += "  " + item.LastSeen
		}
		if item.RegistrationStatus != registrationDeclared {
			line += "  [" + string(item.RegistrationStatus) + "]"
		}
		if err := writeStdoutLine(line); err != nil {
			return err
		}
		note, since, hasAge := presence.NoteDisplay(item.Note, item.NoteAt, time.Now(), 0)
		if note != "" {
			// The line shape stays main's so a reader or a script keeps
			// parsing it; the age appends to the note, with no prefix.
			text := note + " (age unknown)"
			if hasAge {
				text = fmt.Sprintf("%s (%s ago)", note, since.Round(time.Minute))
			}
			if err := writeStdout("  %s\n", text); err != nil {
				return err
			}
		}
		if item.HookActivity != nil {
			activity := item.HookActivity
			line := "  hook " + activity.State
			if observed, err := time.Parse(time.RFC3339Nano, activity.ObservedAt); err == nil {
				line += fmt.Sprintf(" (observed %s ago)", time.Since(observed).Round(time.Minute))
			}
			if activity.BackgroundActive {
				line += "; background active"
			}
			if err := writeStdout("%s\n", line); err != nil {
				return err
			}
		}
	}
	return nil
}

// currentHookActivity hides activity from a displaced generation. Records
// without a source generation have no owner authority to compare and remain
// compatible with Claude and existing presence records.
func currentHookActivity(root, handle string, activity *presence.HookActivity) *presence.HookActivity {
	if activity == nil || activity.SourceGeneration == "" {
		return activity
	}
	live := inspectWakePiBridgeLiveness(root, handle, time.Now())
	if (live.State != piBridgeLivenessLive && live.State != piBridgeLivenessNotReady && live.State != piBridgeLivenessStale) || live.Generation != activity.SourceGeneration {
		return nil
	}
	return activity
}

func presenceListItemFromPresence(root string, p presence.Presence, kind string, presenceApplicable bool) presenceListItem {
	status := p.Status
	if status == "" {
		status = "unknown"
		if kind == "human" {
			status = "human"
		}
	}
	return presenceListItem{
		Schema:             p.Schema,
		Handle:             p.Handle,
		Status:             status,
		LastSeen:           p.LastSeen,
		Note:               p.Note,
		NoteAt:             p.NoteAt,
		HookActivity:       currentHookActivity(root, p.Handle, p.HookActivity),
		Kind:               kind,
		PresenceApplicable: presenceApplicable,
	}
}
