package cli

import (
	"errors"
	"flag"
	"os"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func openInstructionRoot(common *commonFlags, operation, session string, ignorePin bool) (string, *fsq.DeliveryRoot, error) {
	root, routed, err := resolveMailboxRoot(common, session)
	if err != nil {
		return "", nil, err
	}
	if err := validatePinOverride(common, ignorePin, routed); err != nil {
		return "", nil, err
	}
	if err := guardMailboxContext(operation, root, routed, ignorePin, common.rootExplicit()); err != nil {
		return "", nil, err
	}
	identity, err := snapshotMailboxDeliveryRoot(root, routed, ignorePin)
	if err != nil {
		return "", nil, err
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		return "", nil, err
	}
	return root, deliveryRoot, nil
}

func ownerInstructionFlags(common *commonFlags) error {
	if common.Me == "" {
		common.Me = thread.HumanHandle
	}
	me, err := normalizeHandle(common.Me)
	if err != nil {
		return UsageError("--me: %v", err)
	}
	if me != thread.HumanHandle {
		return UsageError("this instruction operation must run as the reserved %q mailbox", thread.HumanHandle)
	}
	common.Me = me
	return guardReservedOwnerHandle(me)
}

func runInstruction(args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		return writeStdoutLine("amq instruction — read owner instructions and native terminal evidence\n\nusage: amq instruction show <namespace#message-id|message-id> --json [--verify-owner] [options]\n\nRun owner operations from an unpinned owner terminal. Raw captures are not instructions, approvals or execution permission.")
	}
	switch args[0] {
	case "show":
		return runInstructionShow(args[1:])
	default:
		return formatUnknownSubcommand("instruction", args[0])
	}
}

func runInstructionShow(args []string) error {
	// The registry-wide flag parser owns all other parsing. Translate the one
	// documented positional argument before calling it.
	if len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-' {
		args = append([]string{"--id", args[0]}, args[1:]...)
	}
	fs := flag.NewFlagSet("instruction show", flag.ContinueOnError)
	common := addCommonFlags(fs)
	idFlag := fs.String("id", "", "Owner message ID (also accepted as the single positional argument)")
	verify := fs.Bool("verify-owner", false, "Check the exact words against recorded native terminal provenance")
	sessionFlag := fs.String("session", "", "Owner session under the resolved base root")
	ignoreSessionPinFlag := fs.Bool("ignore-session-pin", false, "With explicit --root, ignore a conflicting AM_SESSION pin")
	usage := usageWithFlags(fs, "amq instruction show <namespace#message-id|message-id> --json [--verify-owner] [options]",
		"Read the exact immutable words and origin evidence of one owner instruction or terminal capture.",
		"",
		"A message ID is read only inside the explicitly routed owner root. A qualified namespace must match that root.",
		"No inbox message is claimed or moved and no receipt is changed.",
		"",
		"Legacy owner messages may be valid records with missing provenance. Verification never upgrades",
		"an agent quote, reserved sender name, receipt or status reply into owner authorship.",
		"The result concerns origin only: it is never approval or permission to execute anything.",
		"",
		"Example:",
		"  amq instruction show 2026-01-02T03-04-05.006Z_pid123_abcd1234 --json --verify-owner",
	)
	if handled, err := parseFlags(fs, args, usage); err != nil {
		return err
	} else if handled {
		return nil
	}
	idValue := *idFlag

	if idValue == "" {
		return UsageError("instruction show requires one message ID")
	}
	if !common.JSON {
		return UsageError("instruction show requires --json")
	}
	if err := ownerInstructionFlags(common); err != nil {
		return err
	}
	_, deliveryRoot, err := openInstructionRoot(common, "instruction show", *sessionFlag, *ignoreSessionPinFlag)
	if err != nil {
		return err
	}
	defer func() { _ = deliveryRoot.Close() }()
	if err := validateKnownHandlesDeliveryRoot(deliveryRoot, common.Strict, common.Me); err != nil {
		return err
	}
	namespace, id, err := instruction.ParseID(idValue)
	if err != nil {
		return UsageError("instruction ID: %v", err)
	}
	record, err := instruction.Lookup(deliveryRoot, namespace, id)
	if errors.Is(err, instruction.ErrNotFound) {
		return NotFoundError("%v", err)
	}
	if err != nil {
		return err
	}
	result := struct {
		Record       instruction.Record       `json:"record"`
		Verification instruction.Verification `json:"verification"`
		Permission   string                   `json:"permission_to_execute"`
	}{Record: record, Permission: "not_granted"}
	if *verify {
		result.Verification = record.Verify()
	} else {
		result.Verification.State = "not_checked"
	}
	return writeJSON(os.Stdout, result)
}
