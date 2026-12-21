package cli

import (
	"flag"
	"os"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/displayid"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

func runInstructionImport(args []string) error {
	fs := flag.NewFlagSet("instruction import", flag.ContinueOnError)
	common := addCommonFlags(fs)
	from := fs.String("from", "", "Generic owner-history bundle, or - for stdin")
	expectSHA256 := fs.String("expect-sha256", "", "SHA-256 of the exact bundle")
	dryRun := fs.Bool("dry-run", false, "Validate and print the import plan without writing")
	usage := usageWithFlags(fs, "amq instruction import --from FILE --expect-sha256 <digest> [--dry-run] --json [options]",
		"Validate or import owner history and standing orders into the base root.",
		"The owner terminal and exact bundle digest are required. Imported owner records remain unverified history; active standing orders are advisory.",
		"Without --dry-run, canonical records commit before their aliases and targeted passive notices. Rerun the same bundle after an interrupted import.")
	if handled, err := parseFlagsAllowPositionals(fs, args, usage); err != nil || handled {
		return err
	}
	if fs.NArg() != 0 {
		return UsageError("instruction import takes no positional arguments")
	}
	if *from == "" || *expectSHA256 == "" {
		return UsageError("instruction import requires --from and --expect-sha256")
	}
	if !common.JSON {
		return UsageError("instruction import requires --json")
	}
	if err := ownerInstructionFlags(common); err != nil {
		return err
	}
	if sessionguard.InAgentSession() {
		return ContextMismatchError("instruction import requires an owner terminal outside an agent session")
	}
	if err := guardOwnerProofWrite(resolveRoot(common.Root), common.Me); err != nil {
		return err
	}
	bundle, err := readInstructionImportBundle(*from, *expectSHA256)
	if err != nil {
		return err
	}
	rootPath, root, err := openInstructionRoot(common, "instruction import", "", false)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if resolveSessionName(rootPath) != "" {
		return UsageError("instruction import requires the base root, not a session root")
	}
	if err := validateKnownHandlesDeliveryRoot(root, common.Strict, common.Me); err != nil {
		return err
	}
	importStamp, err := displayid.ImportTime(root, *expectSHA256)
	if err != nil {
		return err
	}
	plan, err := instruction.PlanImportAt(root, bundle, importStamp)
	if err != nil {
		return err
	}
	notices, err := planStandingOrderNotices(rootPath, plan, bundle)
	if err != nil {
		return err
	}
	if *dryRun {
		for _, notice := range notices {
			plan.Records[notice.recordIndex].NoticeCount++
		}
	}
	sentNotices := 0
	if !*dryRun {
		assignments, err := instruction.ImportAssignments(plan)
		if err != nil {
			return err
		}
		admission, err := admitZapGate(root.Base())
		if err != nil {
			return err
		}
		release := func() {
			if admission != nil {
				admission.Release()
				admission = nil
			}
		}
		defer release()
		observed := instruction.ImportObservedMaxima(plan)
		if err := displayid.Reserve(root, *expectSHA256, assignments, observed, importStamp); err != nil {
			return ActionRequiredError("reserve owner-history import: %v", err)
		}
		if err := instruction.CommitImport(root, plan); err != nil {
			return ActionRequiredError("commit owner-history records; rerun the same bundle to resume: %v", err)
		}
		for _, record := range plan.Records {
			if record.RecordKind == instruction.TypeStandingOrder && record.Disposition != "source_only" {
				if _, err := readStandingOrders(rootPath, common.Me, "", time.Now(), true); err != nil {
					return ActionRequiredError("refresh standing-order history; rerun the same bundle to resume: %v", err)
				}
				break
			}
		}
		if err := displayid.ImportBatch(root, *expectSHA256, assignments, observed); err != nil {
			return ActionRequiredError("commit owner-history aliases; rerun the same bundle to resume: %v", err)
		}
		release()
		sent, err := deliverStandingOrderNotices(rootPath, plan, bundle, "withdraw")
		sentNotices += sent
		if err != nil {
			return ActionRequiredError("deliver standing-order withdrawals; rerun the same bundle to resume: %v", err)
		}
		sent, err = deliverStandingOrderNotices(rootPath, plan, bundle, "add")
		sentNotices += sent
		if err != nil {
			return ActionRequiredError("deliver standing orders; rerun the same bundle to resume: %v", err)
		}
	}
	resultSchema := "amq/owner-history-import-result/v1"
	if *dryRun {
		resultSchema = "amq/owner-history-import-plan/v1"
	}
	noticeCount := sentNotices
	if *dryRun {
		noticeCount = len(notices)
	}
	result := struct {
		Schema  string                         `json:"schema"`
		DryRun  bool                           `json:"dry_run"`
		Source  instruction.ImportSource       `json:"source"`
		Counts  map[string]int                 `json:"counts"`
		Records []instruction.ImportPlanRecord `json:"records"`
	}{
		Schema: resultSchema, DryRun: *dryRun, Source: bundle.Source,
		Counts:  map[string]int{"records": len(bundle.Records), "created": plan.Created, "skipped": plan.Skipped, "source_only": plan.SourceOnly, "notices": noticeCount},
		Records: plan.Records,
	}
	return writeJSON(os.Stdout, result)
}

func readInstructionImportBundle(from, expectedSHA256 string) (instruction.ImportBundle, error) {
	if from == "-" {
		return instruction.ReadImportDigest(os.Stdin, expectedSHA256)
	}
	file, err := os.Open(from)
	if err != nil {
		return instruction.ImportBundle{}, err
	}
	defer func() { _ = file.Close() }()
	return instruction.ReadImportDigest(file, expectedSHA256)
}
