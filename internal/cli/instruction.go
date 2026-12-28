package cli

import (
	"errors"
	"flag"
	"os"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/displayid"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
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
	if err := guardMailboxContext(common.flagSet, operation, root, routed, ignorePin, common.rootExplicit()); err != nil {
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
	if len(args) == 0 || isHelp(args[0]) {
		return printGroupUsage(findCommand("instruction"))
	}
	switch args[0] {
	case "list":
		return runInstructionList(args[1:])
	case "configure":
		return runInstructionConfigure(args[1:])
	case "start-numbering":
		return runInstructionStartNumbering(args[1:])
	case "backfill":
		return runInstructionBackfill(args[1:])
	case "answer":
		return runInstructionAnswer(args[1:])
	case "show":
		return runInstructionShow(args[1:])
	case "promote":
		return runInstructionPromote(args[1:])
	case "resolve":
		return runInstructionResolve(args[1:])
	case "accept":
		return runInstructionAccept(args[1:])
	case "supersede":
		return runInstructionSupersede(args[1:])
	case "promise":
		return runInstructionPromise(args[1:])
	case "import":
		return runInstructionImport(args[1:])
	default:
		return formatUnknownSubcommand("instruction", args[0])
	}
}

func splitInstructionArgs(fs *flag.FlagSet, args []string) (flagArgs, positionals []string) {
	// Go's flag parser stops at the first positional. Collect positionals
	// while retaining every registered flag and its value for the shared parser.
	literal := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" && !literal {
			literal = true
			continue
		}
		if literal || arg == "-" || !strings.HasPrefix(arg, "-") {
			positionals = append(positionals, arg)
			continue
		}
		flagArgs = append(flagArgs, arg)
		if strings.Contains(arg, "=") {
			continue
		}
		fl := fs.Lookup(strings.TrimLeft(arg, "-"))
		if fl == nil {
			continue
		}
		if value, ok := fl.Value.(interface{ IsBoolFlag() bool }); ok && value.IsBoolFlag() {
			continue
		}
		if i+1 < len(args) {
			i++
			flagArgs = append(flagArgs, args[i])
		}
	}
	return flagArgs, positionals
}

func parseInstructionIDArgs(fs *flag.FlagSet, args []string, usage func(), idFlag *string) (string, bool, error) {
	flagArgs, positionals := splitInstructionArgs(fs, args)
	if handled, err := parseFlagsAllowPositionals(fs, flagArgs, usage); err != nil {
		return "", false, err
	} else if handled {
		return "", true, nil
	}
	if len(positionals) > 1 {
		return "", false, UsageError("%s accepts only one positional ID", fs.Name())
	}
	if len(positionals) == 1 && *idFlag != "" {
		return "", false, UsageError("%s accepts --id or a positional ID, not both", fs.Name())
	}
	if len(positionals) == 1 {
		return positionals[0], false, nil
	}
	return *idFlag, false, nil
}

func runInstructionList(args []string) error {
	fs := flag.NewFlagSet("instruction list", flag.ContinueOnError)
	common := addCommonFlags(fs)
	stateFlag := fs.String("state", "", "Set to open for promoted or imported open records")
	includeDeviationsFlag := fs.Bool("include-deviations", false, "With --state open, retain deviated records for the owner board")
	sessionFlag := fs.String("session", "", "Owner session under the resolved base root")
	ignoreSessionPinFlag := fs.Bool("ignore-session-pin", false, "With explicit --root, ignore a conflicting AM_SESSION pin")
	mineFlag := fs.Bool("mine", false, "From a pinned agent seat: list only the owner words captured in this seat")
	usage := usageWithFlags(fs, "amq instruction list [--state open] [--include-deviations] --json [options]",
		"List owner records and their lifecycle. --state open selects promoted or imported open records.",
		"--include-deviations retains deviated records for the owner board.",
		"Per-record errors use error_code and do not hide other records. No inbox message is claimed or moved.",
		"Display aliases come from the base-root index; canonical records remain visible without it.",
		"The open filter reuses only settled device, inode and ctime identities; recent or replaced files are always read.",
		"",
		"amq instruction list --mine --json runs in a pinned agent seat. It lists only the captures of this",
		"seat in its own queue, with their lifecycle and alias, so the seat can promote them. It takes no",
		"--me, --root, --session, --ignore-session-pin, --state, --include-deviations or --strict. It prints",
		"{\"records\": [...], \"unattributed\": N, \"permission_to_execute\": \"not_granted\"}. Each row adds",
		"verification, the source check that promote applies. N counts owner records that name no valid seat,",
		"with no ID or words. The owner terminal sees them with amq instruction list --json.")
	handled, err := parseFlagsAllowPositionals(fs, args, usage)
	if err != nil || handled {
		return err
	}
	if fs.NArg() != 0 {
		return UsageError("instruction list takes no positional arguments")
	}
	if !common.JSON {
		return UsageError("instruction list requires --json")
	}
	if *mineFlag {
		return listMyCaptures(fs, common)
	}
	if *stateFlag != "" && *stateFlag != instruction.StateOpen {
		return UsageError("instruction list --state supports only open")
	}
	if *includeDeviationsFlag && *stateFlag != instruction.StateOpen {
		return UsageError("instruction list --include-deviations requires --state open")
	}
	if err := ownerInstructionFlags(common); err != nil {
		return err
	}
	// The board runs this read with its route pins, where AM_ME may be empty.
	// The owner boundary is the agent-session marker, as in the board reader.
	if sessionguard.InAgentSession() {
		return ContextMismatchError("instruction list requires an owner terminal outside an agent session")
	}
	rootPath, deliveryRoot, err := openInstructionRoot(common, "instruction list", *sessionFlag, *ignoreSessionPinFlag)
	if err != nil {
		return err
	}
	defer func() { _ = deliveryRoot.Close() }()
	if err := validateKnownHandlesDeliveryRoot(deliveryRoot, common.Strict, common.Me); err != nil {
		return err
	}
	var projections []instruction.Projection
	if *includeDeviationsFlag {
		projections, err = instruction.ProjectRetained(deliveryRoot)
	} else if *stateFlag == instruction.StateOpen {
		projections, err = instruction.ProjectOpen(deliveryRoot)
	} else {
		projections, err = instruction.ProjectAll(deliveryRoot)
	}
	if err != nil {
		return err
	}
	if projections == nil {
		projections = []instruction.Projection{}
	}
	display := loadInstructionDisplay(rootPath, common)
	for i := range projections {
		display.apply(&projections[i].Record)
	}
	return writeJSON(os.Stdout, projections)
}

func runInstructionShow(args []string) error {
	fs := flag.NewFlagSet("instruction show", flag.ContinueOnError)
	common := addCommonFlags(fs)
	idFlag := fs.String("id", "", "Owner message ID (also accepted as the single positional argument)")
	verify := fs.Bool("verify-owner", false, "Check the exact words against recorded native terminal provenance")
	sessionFlag := fs.String("session", "", "Owner session under the resolved base root")
	ignoreSessionPinFlag := fs.Bool("ignore-session-pin", false, "With explicit --root, ignore a conflicting AM_SESSION pin")
	usage := usageWithFlags(fs, "amq instruction show <namespace#message-id|message-id> --json [--verify-owner] [options]",
		"Read the exact immutable words and origin evidence of one owner instruction or terminal capture.",
		"OR-12 and its zero-padded form resolve the same owner-record display alias.",
		"The base-root index stores each target root and canonical ID. Wrong-root reads name the exact rerun.",
		"Instruction writes take canonical IDs only; aliases are display-only and never grant authority.",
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
	idValue, handled, err := parseInstructionIDArgs(fs, args, usage, idFlag)
	if err != nil {
		return err
	} else if handled {
		return nil
	}
	if idValue == "" {
		return UsageError("instruction show requires one message ID")
	}
	if !common.JSON {
		return UsageError("instruction show requires --json")
	}
	if err := ownerInstructionFlags(common); err != nil {
		return err
	}
	rootPath, deliveryRoot, err := openInstructionRoot(common, "instruction show", *sessionFlag, *ignoreSessionPinFlag)
	if err != nil {
		return err
	}
	defer func() { _ = deliveryRoot.Close() }()
	if err := validateKnownHandlesDeliveryRoot(deliveryRoot, common.Strict, common.Me); err != nil {
		return err
	}
	aliasInput := ""
	var display instructionDisplay
	if displayid.AliasIntent(idValue) {
		aliasInput = idValue
		resolved, target, resolveErr := resolveInstructionDisplay(rootPath, common, *sessionFlag, idValue)
		if resolveErr != nil {
			return instructionDisplayError(aliasInput, resolveErr)
		}
		display = resolved
		idValue = instruction.QualifiedID(rootPath, target.ID)
	} else {
		display = loadInstructionDisplay(rootPath, common)
	}
	namespace, id, err := instruction.ParseID(idValue)
	if err != nil {
		return UsageError("instruction ID: %v", err)
	}
	record, lifecycle, err := instruction.Project(deliveryRoot, namespace, id)
	if errors.Is(err, instruction.ErrNotFound) {
		return NotFoundError("%v", err)
	}
	if err != nil {
		return err
	}
	if aliasInput != "" && displayKind(record.Type) != display.kind {
		return instructionDisplayError(aliasInput, &displayid.Error{Code: "not_found", Reason: "wrong_kind", Value: aliasInput})
	}
	display.apply(&record)
	record.Type = lifecycle.Type
	result := struct {
		Record       instruction.Record       `json:"record"`
		Lifecycle    instruction.Lifecycle    `json:"lifecycle"`
		Verification instruction.Verification `json:"verification"`
		Permission   string                   `json:"permission_to_execute"`
		AliasInput   string                   `json:"alias_input,omitempty"`
	}{Record: record, Lifecycle: lifecycle, Permission: "not_granted", AliasInput: aliasInput}
	if *verify {
		result.Verification = record.Verify()
	} else {
		result.Verification.State = "not_checked"
	}
	if err := writeJSON(os.Stdout, result); err != nil {
		return err
	}
	if *verify && !result.Verification.OwnerVerified {
		return ActionRequiredError("owner verification is %s, not verified_terminal", result.Verification.State)
	}
	return nil
}

// listMyCaptures lists the captures whose source seat is this pinned seat, in
// its own queue, and leaves out the captures of other seats. A record that
// names no valid agent seat, one with an error and no readable capture or a
// capture whose source seat is not a valid agent handle, is counted and never
// shown: it may belong to any seat, and an unknown future capture type must
// not block this seat's list.
func listMyCaptures(fs *flag.FlagSet, common *commonFlags) error {
	for _, name := range []string{"me", "root", "session", "ignore-session-pin", "state", "include-deviations", "strict"} {
		if flagWasVisited(fs, name) {
			return UsageError("instruction list --mine takes no --%s: it reads only this pinned seat's queue", name)
		}
	}
	seat, err := pinnedSeat("instruction list --mine", "agent seat")
	if err != nil {
		return err
	}
	root, err := openConfigAuthority(seat.Root, seat.RootID)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	projections, err := instruction.ProjectAll(root)
	if err != nil {
		return ActionRequiredError("instruction list --mine: the owner history of this queue cannot be read; the owner terminal sees the cause with amq instruction list --json")
	}
	// Each row carries the source check that promote applies, so a capture
	// that promote refuses says why.
	type row struct {
		instruction.Projection
		Verification instruction.Verification `json:"verification"`
	}
	display := loadInstructionDisplay(seat.Root, common)
	mine, unattributed := []row{}, 0
	for _, projection := range projections {
		switch capture := projection.Record.Capture; {
		case capture == nil:
			if projection.ErrorCode != "" {
				unattributed++
			}
		case capture.Source.Seat == seat.Me:
			display.apply(&projection.Record)
			mine = append(mine, row{projection, projection.Record.Verify()})
		case fsq.ValidateHandle(capture.Source.Seat) != nil || capture.Source.Seat == thread.HumanHandle:
			unattributed++
		}
	}
	return writeJSON(os.Stdout, struct {
		Records      []row  `json:"records"`
		Unattributed int    `json:"unattributed"`
		Permission   string `json:"permission_to_execute"`
	}{mine, unattributed, "not_granted"})
}
