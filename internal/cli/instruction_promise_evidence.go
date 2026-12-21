package cli

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/workspace"
)

const (
	defaultDeliveryEvidenceDays        = 14
	maxDeliveryEvidenceDays            = 3650
	defaultDeliveryEvidenceCommitLimit = 1000
	maxDeliveryEvidenceCommitLimit     = 10000
	deliveryGitTimeout                 = 30 * time.Second
)

type instructionPromiseDelivery struct {
	Repo   string
	Base   string
	Commit string
}

type instructionPromiseEvidenceEntry struct {
	InstructionID string `json:"instruction_id"`
	Promise       *int   `json:"promise"`
	State         string `json:"state"`
	Commit        string `json:"commit"`
	Subject       string `json:"subject"`
	Proof         string `json:"proof"`
	Reason        string `json:"reason,omitempty"`
}

func deliveryResolveError(repo, ref string, err error) error {
	switch workspace.ErrorCode(err) {
	case workspace.DeliveryRepositoryNotFound:
		return NotFoundError("delivery repository %q is not available", repo)
	case workspace.DeliveryBaseNotFound:
		return NotFoundError("delivery base %q was not found", ref)
	case workspace.DeliverySHA256Unsupported:
		return UsageError("delivery repository %q uses SHA-256 commits; only SHA-1 repositories are supported", repo)
	case workspace.DeliveryCommitNotFound:
		return NotFoundError("delivery commit or base %q was not found", ref)
	default:
		return err
	}
}

func deliveryCommitMatches(commit workspace.DeliveryCommit, base, instructionID string) bool {
	if commit.Merge || strings.HasPrefix(commit.Subject, "Revert \"") {
		return false
	}
	for _, trailer := range commit.Trailers {
		namespace, id, err := instruction.ParseID(strings.TrimSpace(trailer))
		if err == nil && id == instructionID && (namespace == "" || namespace == base) {
			return true
		}
	}
	return false
}

func deliveryProof(commit workspace.DeliveryCommit, base string) string {
	subject := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, commit.Subject)
	format := func(value string) string {
		return fmt.Sprintf("commit %s on %s %q", commit.SHA, base, value)
	}
	if proof := format(subject); len(proof) <= instruction.MaxPromiseTextBytes {
		return proof
	}
	runes := []rune(subject)
	low, high := 0, len(runes)
	for low < high {
		middle := (low + high + 1) / 2
		if len(format(string(runes[:middle])+"…")) <= instruction.MaxPromiseTextBytes {
			low = middle
		} else {
			high = middle - 1
		}
	}
	return format(string(runes[:low]) + "…")
}

func verifyDeliveryClose(root *fsq.DeliveryRoot, namespace, id string, number int, delivery instructionPromiseDelivery) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), deliveryGitTimeout)
	defer cancel()
	commit, err := workspace.ReadDeliveryCommit(ctx, delivery.Repo, delivery.Commit)
	if workspace.ErrorCode(err) == workspace.DeliveryCommitInvalid {
		return "", UsageError("--delivers must be a full 40-character commit SHA")
	}
	if workspace.ErrorCode(err) == workspace.DeliverySHA256Unsupported && len(delivery.Commit) == 64 {
		return "", UsageError("--delivers is a SHA-256 commit ID; only SHA-1 repositories are supported")
	}
	if err != nil {
		return "", deliveryResolveError(delivery.Repo, delivery.Commit, err)
	}
	baseSHA, err := workspace.ResolveDeliveryCommit(ctx, delivery.Repo, delivery.Base)
	if err != nil {
		return "", deliveryResolveError(delivery.Repo, delivery.Base, err)
	}
	reachable, err := workspace.DeliveryCommitReachable(ctx, delivery.Repo, commit.SHA, baseSHA)
	if err != nil {
		return "", err
	}
	if !reachable {
		return "", UsageError("delivery commit %s is not reachable from base %q", commit.SHA, delivery.Base)
	}
	if !deliveryCommitMatches(commit, root.Base(), id) {
		return "", UsageError("delivery commit %s is a merge, a revert, or has no exact Delivers trailer for %s", commit.SHA, id)
	}
	reverted, err := workspace.DeliveryCommitReverted(ctx, delivery.Repo, baseSHA, commit.SHA)
	if err != nil {
		return "", err
	}
	if reverted {
		return "", UsageError("delivery commit %s was reverted on base %q", commit.SHA, delivery.Base)
	}
	_, lifecycle, err := instruction.Project(root, namespace, id)
	if err != nil {
		return "", err
	}
	if lifecycle.State != instruction.StateOpen || lifecycle.PromotionID == "" {
		return "", UsageError("--delivers requires an open promoted instruction")
	}
	open := make([]int, 0, len(lifecycle.Promises))
	for _, promise := range lifecycle.Promises {
		if promise.State == instruction.PromiseStateOpen {
			open = append(open, promise.Number)
		}
	}
	if len(open) != 1 || open[0] != number {
		return "", UsageError("--delivers requires exactly one open promise and an explicit matching promise number")
	}
	return deliveryProof(commit, delivery.Base), nil
}

func runInstructionPromiseEvidence(args []string) error {
	fs := flag.NewFlagSet("instruction promise evidence", flag.ContinueOnError)
	common := addCommonFlags(fs)
	repo := fs.String("repo", ".", "Git repository containing the landed commits")
	base := fs.String("base", "main", "Git ref on which delivery must be reachable")
	days := fs.Int("days", defaultDeliveryEvidenceDays, "Commit age window in days (1-3650)")
	maxCommits := fs.Int("max-commits", defaultDeliveryEvidenceCommitLimit, "Maximum commits to scan (up to 10000)")
	session := fs.String("session", "", "Owner session under the resolved base root")
	ignorePin := fs.Bool("ignore-session-pin", false, "With explicit --root, ignore a conflicting AM_SESSION pin")
	usage := usageWithFlags(fs, "amq instruction promise evidence [--repo .] [--base main] [--days 14] [--max-commits 1000] --json [options]",
		"List commit-backed close proposals for open owner promises. This command never closes a promise.",
		"Evidence runs only at the owner terminal outside an agent session.")
	handled, err := parseFlagsAllowPositionals(fs, args, usage)
	if err != nil || handled {
		return err
	}
	if fs.NArg() != 0 {
		return UsageError("instruction promise evidence takes no positional arguments")
	}
	if !common.JSON {
		return UsageError("instruction promise evidence requires --json")
	}
	if *days <= 0 || *days > maxDeliveryEvidenceDays {
		return UsageError("--days must be between 1 and %d", maxDeliveryEvidenceDays)
	}
	if *maxCommits <= 0 || *maxCommits > maxDeliveryEvidenceCommitLimit {
		return UsageError("--max-commits must be between 1 and %d", maxDeliveryEvidenceCommitLimit)
	}
	if err := ownerInstructionFlags(common); err != nil {
		return err
	}
	if sessionguard.InAgentSession() {
		return ContextMismatchError("instruction promise evidence requires an owner terminal outside an agent session")
	}
	_, root, err := openInstructionRoot(common, "instruction promise evidence", *session, *ignorePin)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := validateKnownHandlesDeliveryRoot(root, common.Strict, common.Me); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), deliveryGitTimeout)
	defer cancel()
	since := time.Now().Add(-time.Duration(*days) * 24 * time.Hour)
	baseSHA, commits, err := workspace.ListDeliveryCommits(ctx, *repo, *base, since, *maxCommits)
	if err != nil {
		switch workspace.ErrorCode(err) {
		case workspace.DeliveryOutputLimit, workspace.DeliveryCommitLimit:
			return UsageError("delivery evidence exceeds its read bound; narrow --days")
		default:
			return deliveryResolveError(*repo, *base, err)
		}
	}
	projections, err := instruction.ProjectAll(root)
	if err != nil {
		return err
	}
	open := map[string][]int{}
	for _, projection := range projections {
		if projection.Err != nil || projection.Lifecycle.State != instruction.StateOpen || projection.Lifecycle.PromotionID == "" {
			continue
		}
		var promises []int
		for _, promise := range projection.Lifecycle.Promises {
			if promise.State == instruction.PromiseStateOpen {
				promises = append(promises, promise.Number)
			}
		}
		if len(promises) > 0 {
			open[projection.Record.MessageID] = promises
		}
	}
	entries := []instructionPromiseEvidenceEntry{}
	seen := map[string]bool{}
	for _, commit := range commits {
		if strings.HasPrefix(commit.Subject, "Revert \"") {
			continue
		}
		for _, trailer := range commit.Trailers {
			namespace, id, parseErr := instruction.ParseID(strings.TrimSpace(trailer))
			if parseErr != nil || seen[id] || (namespace != "" && namespace != root.Base()) {
				continue
			}
			openPromises, ok := open[id]
			if !ok {
				continue
			}
			reverted, revertErr := workspace.DeliveryCommitReverted(ctx, *repo, baseSHA, commit.SHA)
			if revertErr != nil {
				return revertErr
			}
			if reverted {
				continue
			}
			seen[id] = true
			entry := instructionPromiseEvidenceEntry{InstructionID: id, State: "close", Commit: commit.SHA,
				Subject: commit.Subject, Proof: deliveryProof(commit, *base)}
			if len(openPromises) != 1 {
				entry.State = "review"
				entry.Reason = fmt.Sprintf("%d open promises", len(openPromises))
			} else {
				number := openPromises[0]
				entry.Promise = &number
			}
			entries = append(entries, entry)
		}
	}
	return writeJSON(os.Stdout, entries)
}
