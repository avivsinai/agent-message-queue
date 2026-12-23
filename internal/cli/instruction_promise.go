package cli

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func runInstructionPromise(args []string) error {
	if len(args) == 0 || isHelp(args[0]) {
		_, err := fmt.Fprint(os.Stdout, `Usage:
  amq instruction promise list [--instruction <id>] [--all] --json
  amq instruction promise evidence [--repo .] [--base main] [--days 14] [--max-commits 1000] --json
  amq instruction promise add <instruction-id> --expected <current-id> --text <text> --due <RFC3339> [--trigger <text>] --json
  amq instruction promise redate <instruction-id> <number> --expected <current-id> --due <RFC3339> --reason <text> [--escalation <question-id>] --json
  amq instruction promise close <instruction-id> <number> --expected <current-id> [--reason <text> | --delivers <full-sha> [--repo .] [--base main]] --json

List shows open promises by default. Promise text stays at the owner instruction boundary.
Evidence lists commit-backed close proposals and never closes a promise.
Add, re-date and close require the assignee and the exact --expected action ID.
From the third re-date, --escalation must name the doer's unanswered, unsettled owner question with context.task_ref equal to the instruction ID. Its options are exactly GO and NO GO; indeterminate question history is refused.
`)
		return err
	}
	switch args[0] {
	case "add", "redate", "close":
		return runInstructionPromiseWrite(args[0], args[1:])
	case "list":
		return runInstructionPromiseList(args[1:])
	case "evidence":
		return runInstructionPromiseEvidence(args[1:])
	default:
		return formatUnknownSubcommand("instruction promise", args[0])
	}
}

type instructionPromiseListEntry struct {
	InstructionID string               `json:"instruction_id"`
	Promise       *instruction.Promise `json:"promise,omitempty"`
	ErrorCode     string               `json:"error_code,omitempty"`
}

func runInstructionPromiseList(args []string) error {
	fs := flag.NewFlagSet("instruction promise list", flag.ContinueOnError)
	common := addCommonFlags(fs)
	instructionID := fs.String("instruction", "", "Only this instruction message ID")
	all := fs.Bool("all", false, "Include closed promises")
	session := fs.String("session", "", "Owner session under the resolved base root")
	ignorePin := fs.Bool("ignore-session-pin", false, "With explicit --root, ignore a conflicting AM_SESSION pin")
	usage := usageWithFlags(fs, "amq instruction promise list [--instruction <id>] [--all] --json [options]",
		"List projected promises on owner instructions. Open promises are shown by default.",
		"Promise text is available only at the owner instruction boundary.")
	handled, err := parseFlagsAllowPositionals(fs, args, usage)
	if err != nil || handled {
		return err
	}
	if fs.NArg() != 0 {
		return UsageError("instruction promise list takes no positional arguments")
	}
	if !common.JSON {
		return UsageError("instruction promise list requires --json")
	}
	if err := ownerInstructionFlags(common); err != nil {
		return err
	}
	if sessionguard.InAgentSession() {
		return ContextMismatchError("instruction promise list requires an owner terminal outside an agent session")
	}
	_, root, err := openInstructionRoot(common, "instruction promise list", *session, *ignorePin)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := validateKnownHandlesDeliveryRoot(root, common.Strict, common.Me); err != nil {
		return err
	}
	filter := ""
	if *instructionID != "" {
		namespace, id, err := instruction.ParseID(*instructionID)
		if err != nil || namespace != "" && namespace != root.Base() {
			return UsageError("--instruction must name an instruction in the pinned root")
		}
		filter = id
	}
	projections, err := instruction.ProjectAll(root)
	if err != nil {
		return err
	}
	entries := []instructionPromiseListEntry{}
	for _, projection := range projections {
		if filter != "" && projection.Record.MessageID != filter {
			continue
		}
		if projection.Err != nil {
			if filter != "" {
				return projection.Err
			}
			// One unreadable instruction must not hide every other promise.
			entries = append(entries, instructionPromiseListEntry{InstructionID: projection.Record.MessageID, ErrorCode: projection.ErrorCode})
			continue
		}
		// The default list uses the same open-promoted rule as the floor.
		open := projection.Lifecycle.State == instruction.StateOpen && projection.Lifecycle.PromotionID != ""
		for i := range projection.Lifecycle.Promises {
			promise := projection.Lifecycle.Promises[i]
			if !*all && (!open || promise.State != instruction.PromiseStateOpen) {
				continue
			}
			entries = append(entries, instructionPromiseListEntry{InstructionID: projection.Record.MessageID, Promise: &promise})
		}
	}
	return writeJSON(os.Stdout, entries)
}

func parseInstructionPromiseArgs(fs *flag.FlagSet, args []string, usage func()) ([]string, bool, error) {
	flagArgs, positionals := splitInstructionArgs(fs, args)
	handled, err := parseFlagsAllowPositionals(fs, flagArgs, usage)
	return positionals, handled, err
}

func runInstructionPromiseWrite(operation string, args []string) error {
	fs := flag.NewFlagSet("instruction promise "+operation, flag.ContinueOnError)
	common := addCommonFlags(fs)
	expected := fs.String("expected", "", "Current ID returned by instruction show")
	due := fs.String("due", "", "Promise due time in RFC3339 form")
	reason := fs.String("reason", "", "Re-date reason or close evidence")
	text := fs.String("text", "", "Promise text")
	trigger := fs.String("trigger", "", "Optional promise trigger")
	escalation := fs.String("escalation", "", "Open owner question required from the third re-date")
	var delivers, repo, base *string
	if operation == "close" {
		delivers = fs.String("delivers", "", "Full landed commit SHA proposing this close")
		repo = fs.String("repo", ".", "Git repository containing the landed commit")
		base = fs.String("base", "main", "Git ref on which delivery must be reachable")
	}
	session := fs.String("session", "", "Owner session under the resolved base root")
	ignorePin := fs.Bool("ignore-session-pin", false, "With explicit --root, ignore a conflicting AM_SESSION pin")
	usage := usageWithFlags(fs, "amq instruction promise "+operation+" <instruction-id> [number] --expected <current-id> [options] --json",
		"Record a doer promise mutation on an open promoted instruction.",
		"From the third re-date, --escalation names the doer's unanswered, unsettled question to the owner with context.task_ref equal to the instruction ID.",
		"The question offers exactly GO and NO GO. Indeterminate question history is refused.")
	positionals, handled, err := parseInstructionPromiseArgs(fs, args, usage)
	if err != nil || handled {
		return err
	}
	wantPositionals := 2
	if operation == "add" {
		wantPositionals = 1
	}
	if len(positionals) != wantPositionals {
		return UsageError("instruction promise %s requires an instruction ID and promise number", operation)
	}
	if !common.JSON {
		return UsageError("instruction promise %s requires --json", operation)
	}
	if *expected == "" {
		return UsageError("instruction promise %s requires --expected", operation)
	}
	number := 1
	if operation != "add" {
		number, err = strconv.Atoi(positionals[1])
		if err != nil || number <= 0 {
			return UsageError("promise number must be a positive integer")
		}
	}
	body := *text
	if operation != "add" {
		body = *reason
	}
	var delivery *instructionPromiseDelivery
	deliveryFlagSet, deliversSet := false, false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "repo", "base":
			deliveryFlagSet = true
		case "delivers":
			deliversSet = true
		}
	})
	if operation == "close" && !deliversSet && deliveryFlagSet {
		return UsageError("--repo and --base require --delivers")
	}
	if operation == "close" && deliversSet {
		if body != "" {
			return UsageError("--delivers and --reason are mutually exclusive")
		}
		delivery = &instructionPromiseDelivery{Repo: *repo, Base: *base, Commit: *delivers}
	}
	if operation == "add" || operation == "redate" || body != "" {
		body, err = resolveBody(body)
		if err != nil {
			return err
		}
	}
	return runInstructionPromiseAction(common, *session, *ignorePin, operation, positionals[0], *expected, number, *due, *trigger, *escalation, body, delivery)
}

func runInstructionPromiseAction(common *commonFlags, session string, ignorePin bool, operation, idValue, expected string, number int, due, trigger, escalation, body string, delivery *instructionPromiseDelivery) error {
	if err := actorInstructionFlags(common); err != nil {
		return err
	}
	if common.Me == thread.HumanHandle {
		return UsageError("promises are recorded by the instruction assignee")
	}
	channel := instruction.ChannelAgentSession
	_, root, err := openInstructionRoot(common, "instruction promise "+operation, session, ignorePin)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	admission, err := admitZapGate(root.Base())
	if err != nil {
		return err
	}
	defer admission.Release()
	if err := validateKnownHandlesDeliveryRoot(root, common.Strict, common.Me); err != nil {
		return err
	}
	namespace, id, err := instruction.ParseID(idValue)
	if err != nil || namespace != "" && namespace != root.Base() {
		return UsageError("instruction ID must name an instruction in the pinned root")
	}
	for name, value := range map[string]*string{"expected": &expected, "escalation": &escalation} {
		if *value == "" {
			continue
		}
		linkedNamespace, linkedID, err := instruction.ParseID(*value)
		if err != nil || linkedNamespace != "" && linkedNamespace != root.Base() {
			return UsageError("--%s must be an ID in the pinned root", name)
		}
		*value = linkedID
	}
	if operation == "add" {
		_, projected, err := instruction.Project(root, namespace, id)
		if err != nil {
			return err
		}
		number = len(projected.Promises) + 1
	}
	if delivery != nil {
		body, err = verifyDeliveryClose(root, namespace, id, number, *delivery)
		if err != nil {
			return err
		}
	}
	now := time.Now()
	actionID, err := format.NewMessageID(now)
	if err != nil {
		return err
	}
	action := instruction.Action{Schema: instruction.LifecycleSchema, Operation: "promise_" + operation,
		Actor: common.Me, Channel: channel, InstructionID: id, ExpectedID: expected, Promise: number,
		Due: strings.TrimSpace(due), Trigger: trigger, EscalationID: escalation, MessageID: actionID, Created: now, Reason: body}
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
	return writeJSON(os.Stdout, instructionMutationResult{ActionID: committedID, Operation: action.Operation, InstructionID: record.MessageID,
		Channel: channel, Record: record, Lifecycle: lifecycle, Permission: "not_granted"})
}
