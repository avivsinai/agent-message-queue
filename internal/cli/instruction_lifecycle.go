package cli

import (
	"errors"
	"flag"
	"os"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/picture"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type instructionMutationResult struct {
	ActionID      string                `json:"action_id"`
	Operation     string                `json:"operation"`
	InstructionID string                `json:"instruction_id"`
	Channel       string                `json:"channel"`
	Record        instruction.Record    `json:"record"`
	Lifecycle     instruction.Lifecycle `json:"lifecycle"`
	Permission    string                `json:"permission_to_execute"`
}

func actorInstructionFlags(common *commonFlags) error {
	if err := requireMe(common.Me); err != nil {
		return err
	}
	if common.Me == thread.HumanHandle {
		if err := guardOwnerProofWrite(resolveRoot(common.Root), common.Me); err != nil {
			return err
		}
	}
	me, err := normalizeHandle(common.Me)
	if err != nil {
		return UsageError("--me: %v", err)
	}
	common.Me = me
	return guardReservedOwnerHandle(me)
}

func validateOrdinaryMessageContext(context map[string]any) error {
	if format.HasContextKeyFold(context, picture.ContextKey) {
		return UsageError("context.pictures is reserved for --picture")
	}
	for _, key := range []string{instruction.CaptureContext, instruction.LifecycleContext, instruction.ImportContext, instruction.RelayContext} {
		if format.HasContextKeyFold(context, key) {
			return UsageError("context.%s is reserved for amq instruction", key)
		}
	}
	return nil
}

// validateOwnerProofContext accepts an owner proof only from the board, which
// writes as the owner behind the owner write guard. Every other owner path
// records its own proof.
func validateOwnerProofContext(context map[string]any, me string) error {
	if !format.HasContextKeyFold(context, format.OwnerProofKey) {
		return nil
	}
	if me != thread.HumanHandle {
		return UsageError("context.%s is reserved for the owner's own answers", format.OwnerProofKey)
	}
	proof, _, err := format.ParseOwnerProof(context)
	if err != nil {
		return UsageError("%v", err)
	}
	if proof.Surface != format.OwnerSurfaceBoard {
		return UsageError("context.%s is set by the board or by this command", format.OwnerProofKey)
	}
	return nil
}

// stampTerminalProof records that the owner gave this answer in a terminal.
// The caller has already passed the owner write guard.
func stampTerminalProof(context map[string]any) map[string]any {
	if format.HasContextKeyFold(context, format.OwnerProofKey) {
		return context
	}
	return format.WithOwnerProof(context, format.OwnerProof{Surface: format.OwnerSurfaceTerminal, Proof: format.OwnerProofTerminal})
}

func runInstructionPromote(args []string) error {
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
	idValue, handled, err := parseInstructionIDArgs(fs, args, usage, idFlag)
	if err != nil {
		return err
	} else if handled {
		return nil
	}
	*idFlag = idValue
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
	fs := flag.NewFlagSet("instruction resolve", flag.ContinueOnError)
	common := addCommonFlags(fs)
	idFlag := fs.String("id", "", "Instruction or promoted capture ID")
	stateFlag := fs.String("state", "", "Resolution: done, deviated or owner-only withdrawn")
	expectedFlag := fs.String("expected", "", "Current ID returned by instruction show")
	reasonFlag := fs.String("reason", "", "Required deviation reason: literal text, @file, or stdin")
	sessionFlag := fs.String("session", "", "Owner session under the resolved base root")
	ignoreSessionPinFlag := fs.Bool("ignore-session-pin", false, "With explicit --root, ignore a conflicting AM_SESSION pin")
	usage := usageWithFlags(fs, "amq instruction resolve <instruction-id> --state done|deviated|withdrawn --expected <current-id> [--reason <text>] --json [options]",
		"Record an immutable done, deviated or withdrawn resolution linked to the expected current state.",
		"The withdrawn state is owner-only; Drop records it through the same owner-terminal guard.",
		"Only the promotion's assignee or an unpinned owner terminal can resolve.",
		"A deviated resolution requires --reason. A receipt or ordinary status reply is not a resolution.",
		"Resolution does not grant approval or execution permission.")
	idValue, handled, err := parseInstructionIDArgs(fs, args, usage, idFlag)
	if err != nil {
		return err
	} else if handled {
		return nil
	}
	*idFlag = idValue
	if *idFlag == "" || *expectedFlag == "" {
		return UsageError("instruction resolve requires an instruction ID and --expected")
	}
	if *stateFlag != instruction.StateDone && *stateFlag != instruction.StateDeviated && *stateFlag != instruction.StateWithdrawn {
		return UsageError("--state must be done, deviated or withdrawn")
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
		warnAboutSecretText(reason, "reason")
	} else if flagWasVisited(fs, "reason") {
		return UsageError("--reason is only valid for a deviated resolution")
	}
	return runInstructionAction(common, *sessionFlag, *ignoreSessionPinFlag, instruction.ActionResolve, *idFlag, *expectedFlag, "", *stateFlag, "", "", "", reason)
}

func runInstructionAccept(args []string) error {
	fs := flag.NewFlagSet("instruction accept", flag.ContinueOnError)
	common := addCommonFlags(fs)
	idFlag := fs.String("id", "", "Deviated instruction or promoted capture ID")
	expectedFlag := fs.String("expected", "", "Current deviation ID returned by instruction show")
	sessionFlag := fs.String("session", "", "Owner session under the resolved base root")
	ignoreSessionPinFlag := fs.Bool("ignore-session-pin", false, "With explicit --root, ignore a conflicting AM_SESSION pin")
	usage := usageWithFlags(fs, "amq instruction accept <instruction-id> --expected <deviation-id> --json [options]",
		"Accept the exact current deviation through the unpinned owner terminal.",
		"Only a deviated instruction can be accepted. --expected refuses stale or repeat acceptance.",
		"Acceptance records the owner's decision; it does not change the deviation reason or grant execution permission.")
	idValue, handled, err := parseInstructionIDArgs(fs, args, usage, idFlag)
	if err != nil {
		return err
	} else if handled {
		return nil
	}
	*idFlag = idValue
	if *idFlag == "" || *expectedFlag == "" {
		return UsageError("instruction accept requires an instruction ID and --expected")
	}
	return runInstructionAction(common, *sessionFlag, *ignoreSessionPinFlag, instruction.ActionAccept, *idFlag, *expectedFlag, "", "", "", "", "", "")
}

func runInstructionSupersede(args []string) error {
	fs := flag.NewFlagSet("instruction supersede", flag.ContinueOnError)
	common := addCommonFlags(fs)
	idFlag := fs.String("id", "", "Current instruction or promoted capture ID")
	expectedFlag := fs.String("expected", "", "Current ID returned by instruction show")
	digestFlag := fs.String("body-sha256", "", "SHA-256 of the exact current instruction body returned by instruction show")
	successorFlag := fs.String("successor", "", "Existing promoted successor instruction ID")
	sessionFlag := fs.String("session", "", "Owner session under the resolved base root")
	ignoreSessionPinFlag := fs.Bool("ignore-session-pin", false, "With explicit --root, ignore a conflicting AM_SESSION pin")
	usage := usageWithFlags(fs, "amq instruction supersede <instruction-id> --expected <current-id> --body-sha256 <digest> --successor <instruction-id> --json [options]",
		"Link an immutable successor through the unpinned owner terminal.",
		"--expected and --body-sha256 bind this exact change to the current ID and words; stale links are refused.",
		"Only the unpinned owner terminal can supersede. The successor must already be promoted.",
		"Supersession records classification history, never execution permission.")
	idValue, handled, err := parseInstructionIDArgs(fs, args, usage, idFlag)
	if err != nil {
		return err
	} else if handled {
		return nil
	}
	*idFlag = idValue
	if *idFlag == "" || *expectedFlag == "" || *digestFlag == "" || *successorFlag == "" {
		return UsageError("instruction supersede requires an instruction ID, --expected, --body-sha256 and --successor")
	}
	return runInstructionAction(common, *sessionFlag, *ignoreSessionPinFlag, instruction.ActionSupersede, *idFlag, *expectedFlag, *digestFlag, "", "", "", *successorFlag, "")
}

func runInstructionAction(common *commonFlags, session string, ignorePin bool, operation, idValue, expected, digest, state, kind, assignee, successor, reason string) error {
	if err := actorInstructionFlags(common); err != nil {
		return err
	}
	if operation == instruction.ActionAccept && common.Me != thread.HumanHandle {
		return UsageError("instruction accept instruction_id=%s deviation_id=%s channel=%s refusal=agent_channel",
			idValue, expected, instruction.ChannelAgentSession)
	}
	if operation == instruction.ActionResolve && state == instruction.StateWithdrawn && common.Me != thread.HumanHandle {
		return UsageError("instruction drop must run as the reserved %q mailbox", thread.HumanHandle)
	}
	if operation == instruction.ActionSupersede && common.Me != thread.HumanHandle {
		return UsageError("instruction supersede must run as the reserved %q mailbox", thread.HumanHandle)
	}
	if !common.JSON {
		return UsageError("instruction %s requires --json", operation)
	}
	channel := instruction.ChannelAgentSession
	if common.Me == thread.HumanHandle {
		channel = instruction.ChannelOwnerTerminal
	}
	rootPath, root, err := openInstructionRoot(common, "instruction "+operation, session, ignorePin)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if common.Me == thread.HumanHandle {
		if err := guardOwnerProofWrite(rootPath, common.Me); err != nil {
			return err
		}
	}
	// Lifecycle commands write immutable owner evidence: admit before mutation.
	admission, err := admitZapGate(root.Base())
	if err != nil {
		return err
	}
	defer admission.Release()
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
	// Apply gives an agent action its derived ID, so a retry after a failed
	// owner delivery lands on the waiting sender copy.
	if action.Actor != thread.HumanHandle {
		action.MessageID = ""
	}
	record, lifecycle, committedID, err := instruction.Apply(root, action)
	if errors.Is(err, instruction.ErrNotFound) {
		return NotFoundError("%v", err)
	}
	if err != nil {
		return err
	}
	record.Type = lifecycle.Type
	return writeJSON(os.Stdout, instructionMutationResult{ActionID: committedID, Operation: operation,
		InstructionID: id, Channel: channel, Record: record, Lifecycle: lifecycle, Permission: "not_granted"})
}
