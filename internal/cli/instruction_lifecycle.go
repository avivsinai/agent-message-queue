package cli

import (
	"errors"
	"flag"
	"os"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type instructionMutationResult struct {
	ActionID   string                `json:"action_id"`
	Record     instruction.Record    `json:"record"`
	Lifecycle  instruction.Lifecycle `json:"lifecycle"`
	Permission string                `json:"permission_to_execute"`
}

func actorInstructionFlags(common *commonFlags) error {
	if common.Me == "" {
		common.Me = thread.HumanHandle
	}
	me, err := normalizeHandle(common.Me)
	if err != nil {
		return UsageError("--me: %v", err)
	}
	common.Me = me
	return guardReservedOwnerHandle(me)
}

func runInstructionPromote(args []string) error {
	if len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-' {
		args = append([]string{"--id", args[0]}, args[1:]...)
	}
	fs := flag.NewFlagSet("instruction promote", flag.ContinueOnError)
	common := addCommonFlags(fs)
	idFlag := fs.String("id", "", "Captured terminal event ID")
	kindFlag := fs.String("kind", instruction.TypeInstruction, "Promoted type: instruction, decision or standing-order")
	assigneeFlag := fs.String("assignee", "", "Handle allowed to record done/deviated (default: promoting seat)")
	sessionFlag := fs.String("session", "", "Owner session under the resolved base root")
	ignoreSessionPinFlag := fs.Bool("ignore-session-pin", false, "With explicit --root, ignore a conflicting AM_SESSION pin")
	usage := usageWithFlags(fs, "amq instruction promote <capture-id> [--kind instruction|decision|standing-order] [--assignee <handle>] --json [options]",
		"Classify exact captured owner evidence through an explicit immutable promotion.",
		"The captured lead or the unpinned owner terminal can promote; quoted owner text cannot.",
		"Without --assignee, the promoting seat records done or deviated. The owner can always resolve.",
		"Promotion does not grant approval or execution permission.")
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	if *idFlag == "" {
		return UsageError("instruction promote requires a capture ID")
	}
	kind := map[string]string{"instruction": instruction.TypeInstruction, "decision": instruction.TypeDecision,
		"standing-order": instruction.TypeStandingOrder, "standing_order": instruction.TypeStandingOrder}[*kindFlag]
	if kind == "" {
		return UsageError("--kind must be instruction, decision or standing-order")
	}
	if *assigneeFlag != "" {
		assignee, err := normalizeHandle(*assigneeFlag)
		if err != nil {
			return UsageError("--assignee: %v", err)
		}
		*assigneeFlag = assignee
	}
	return runInstructionAction(common, *sessionFlag, *ignoreSessionPinFlag, instruction.ActionPromote, *idFlag, "", "", "", kind, *assigneeFlag, "", "")
}

func runInstructionResolve(args []string) error {
	if len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-' {
		args = append([]string{"--id", args[0]}, args[1:]...)
	}
	fs := flag.NewFlagSet("instruction resolve", flag.ContinueOnError)
	common := addCommonFlags(fs)
	idFlag := fs.String("id", "", "Instruction or promoted capture ID")
	stateFlag := fs.String("state", "", "Resolution: done or deviated")
	expectedFlag := fs.String("expected", "", "Current ID returned by instruction show")
	reasonFlag := fs.String("reason", "", "Required deviation reason: literal text, @file, or stdin")
	sessionFlag := fs.String("session", "", "Owner session under the resolved base root")
	ignoreSessionPinFlag := fs.Bool("ignore-session-pin", false, "With explicit --root, ignore a conflicting AM_SESSION pin")
	usage := usageWithFlags(fs, "amq instruction resolve <instruction-id> --state done|deviated --expected <current-id> [--reason <text>] --json [options]",
		"Record an immutable done or deviated resolution linked to the expected current state.",
		"Only the promotion's assignee or an unpinned owner terminal can resolve.",
		"A deviated resolution requires --reason. A receipt or ordinary status reply is not a resolution.",
		"Resolution does not grant approval or execution permission.")
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	if *idFlag == "" || *expectedFlag == "" {
		return UsageError("instruction resolve requires an instruction ID and --expected")
	}
	if *stateFlag != instruction.StateDone && *stateFlag != instruction.StateDeviated {
		return UsageError("--state must be done or deviated")
	}
	reason := ""
	if *stateFlag == instruction.StateDeviated {
		var err error
		reason, err = resolveBody(*reasonFlag)
		if err != nil {
			return UsageError("--reason: %v", err)
		}
		if strings.TrimSpace(reason) == "" {
			return UsageError("--reason is required for a deviated resolution")
		}
	} else if flagWasVisited(fs, "reason") {
		return UsageError("--reason is only valid for a deviated resolution")
	}
	return runInstructionAction(common, *sessionFlag, *ignoreSessionPinFlag, instruction.ActionResolve, *idFlag, *expectedFlag, "", *stateFlag, "", "", "", reason)
}

func runInstructionSupersede(args []string) error {
	if len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-' {
		args = append([]string{"--id", args[0]}, args[1:]...)
	}
	fs := flag.NewFlagSet("instruction supersede", flag.ContinueOnError)
	common := addCommonFlags(fs)
	idFlag := fs.String("id", "", "Current instruction or promoted capture ID")
	expectedFlag := fs.String("expected", "", "Current ID returned by instruction show")
	digestFlag := fs.String("body-sha256", "", "SHA-256 of the exact current instruction body returned by instruction show")
	successorFlag := fs.String("successor", "", "Existing promoted successor instruction ID")
	sessionFlag := fs.String("session", "", "Owner session under the resolved base root")
	ignoreSessionPinFlag := fs.Bool("ignore-session-pin", false, "With explicit --root, ignore a conflicting AM_SESSION pin")
	usage := usageWithFlags(fs, "amq instruction supersede <instruction-id> --expected <current-id> --body-sha256 <digest> --successor <instruction-id> --json [options]",
		"Link an immutable successor through the authenticated owner path.",
		"--expected and --body-sha256 bind this exact change to the current ID and words; stale links are refused.",
		"Only the unpinned owner terminal can supersede. The successor must already be promoted.",
		"Supersession records classification history, never execution permission.")
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	if *idFlag == "" || *expectedFlag == "" || *digestFlag == "" || *successorFlag == "" {
		return UsageError("instruction supersede requires an instruction ID, --expected, --body-sha256 and --successor")
	}
	if err := ownerInstructionFlags(common); err != nil {
		return err
	}
	return runInstructionAction(common, *sessionFlag, *ignoreSessionPinFlag, instruction.ActionSupersede, *idFlag, *expectedFlag, *digestFlag, "", "", "", *successorFlag, "")
}

func runInstructionAction(common *commonFlags, session string, ignorePin bool, operation, idValue, expected, digest, state, kind, assignee, successor, reason string) error {
	if operation != instruction.ActionSupersede {
		if err := actorInstructionFlags(common); err != nil {
			return err
		}
	}
	if !common.JSON {
		return UsageError("instruction %s requires --json", operation)
	}
	channel := instruction.ChannelAgentSession
	if common.Me == thread.HumanHandle {
		channel = instruction.ChannelOwnerTerminal
	}
	_, root, err := openInstructionRoot(common, "instruction "+operation, session, ignorePin)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := validateKnownHandlesDeliveryRoot(root, common.Strict, common.Me); err != nil {
		return err
	}
	namespace, id, err := instruction.ParseID(idValue)
	if err != nil {
		return UsageError("instruction ID: %v", err)
	}
	if namespace != "" && namespace != root.Base() {
		return UsageError("instruction namespace does not match the pinned root")
	}
	for _, link := range []struct {
		name  string
		value *string
	}{{"expected", &expected}, {"successor", &successor}} {
		if *link.value == "" || operation == instruction.ActionPromote {
			continue
		}
		linkedNamespace, linkedID, err := instruction.ParseID(*link.value)
		if err != nil || linkedNamespace != "" && linkedNamespace != root.Base() {
			return UsageError("--%s must be an ID in the pinned root", link.name)
		}
		*link.value = linkedID
	}
	now := time.Now()
	actionID, err := format.NewMessageID(now)
	if err != nil {
		return err
	}
	action := instruction.Action{Schema: instruction.LifecycleSchema, Operation: operation,
		Actor: common.Me, Channel: channel, InstructionID: id, ExpectedID: expected,
		InstructionSHA256: digest, State: state, Kind: kind, Assignee: assignee, SuccessorID: successor,
		MessageID: actionID, Created: now, Reason: reason}
	record, lifecycle, err := instruction.Apply(root, action)
	if errors.Is(err, instruction.ErrNotFound) {
		return NotFoundError("%v", err)
	}
	if err != nil {
		return err
	}
	record.Type = lifecycle.Type
	return writeJSON(os.Stdout, instructionMutationResult{ActionID: actionID, Record: record,
		Lifecycle: lifecycle, Permission: "not_granted"})
}
