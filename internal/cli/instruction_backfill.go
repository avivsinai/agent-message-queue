package cli

import (
	"encoding/hex"
	"flag"
	"os"

	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

func runInstructionBackfill(args []string) error {
	fs := flag.NewFlagSet("instruction backfill", flag.ContinueOnError)
	common := addCommonFlags(fs)
	dryRun := fs.Bool("dry-run", false, "Preview stable aliases without writing")
	confirm := fs.String("confirm", "", "SHA-256 of the exact dry-run plan")
	usage := usageWithFlags(fs, "amq instruction backfill (--dry-run | --confirm <plan-sha256>) --me user --json [options]",
		"Number existing native owner records on the base root.",
		"Existing and imported aliases never change. Missing native aliases append in creation-time and canonical-ID order.",
		"After confirmation, new native records number normally and start-numbering is a no-op.",
		"Changing history is retried outside the alias lock and then refused; run backfill --dry-run again after a refusal.")
	if handled, err := parseFlagsAllowPositionals(fs, args, usage); err != nil || handled {
		return err
	}
	if fs.NArg() != 0 {
		return UsageError("instruction backfill takes no positional arguments")
	}
	if *dryRun == (*confirm != "") {
		return UsageError("instruction backfill requires exactly one of --dry-run or --confirm")
	}
	if *confirm != "" {
		if len(*confirm) != 64 {
			return UsageError("instruction backfill --confirm requires 64 hexadecimal characters")
		}
		if _, err := hex.DecodeString(*confirm); err != nil {
			return UsageError("instruction backfill --confirm requires 64 hexadecimal characters")
		}
	}
	if !common.JSON {
		return UsageError("instruction backfill requires --json")
	}
	if err := ownerInstructionFlags(common); err != nil {
		return err
	}
	if sessionguard.InAgentSession() {
		return ContextMismatchError("instruction backfill requires an owner terminal outside an agent session")
	}
	if err := guardOwnerProofWrite(resolveRoot(common.Root), common.Me); err != nil {
		return err
	}
	rootPath, root, err := openInstructionRoot(common, "instruction backfill", "", false)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if resolveSessionName(rootPath) != "" {
		return UsageError("instruction backfill requires the base root, not a session root")
	}
	if err := guardOwnerProofWrite(rootPath, common.Me); err != nil {
		return err
	}
	if err := validateKnownHandlesDeliveryRoot(root, common.Strict, common.Me); err != nil {
		return err
	}
	if !*dryRun {
		admission, err := admitZapGate(root.Base())
		if err != nil {
			return err
		}
		defer admission.Release()
	}
	plan, err := instruction.Backfill(root, *confirm)
	if err != nil {
		return ActionRequiredError("instruction backfill: %v", err)
	}
	if !*dryRun {
		plan.Schema = "amq/owner-backfill-result/v1"
	}
	return writeJSON(os.Stdout, plan)
}
