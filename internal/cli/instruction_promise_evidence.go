package cli

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strconv"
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
	defaultDeliveryEvidenceCommitLimit = 1000
	maxDeliveryEvidenceCommitLimit     = 10000
	deliveryGitTimeout                 = 30 * time.Second
)

type instructionPromiseDelivery struct {
	Repo   string
	Base   string
	Commit string
}

type deliveryCommit struct {
	SHA      string
	Parents  []string
	Subject  string
	Trailers []string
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

func runDeliveryGit(repo string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), deliveryGitTimeout)
	defer cancel()
	out, err := workspace.ReadDeliveryEvidenceGit(ctx, repo, args...)
	if err != nil {
		return nil, fmt.Errorf("git %s: %w", args[0], err)
	}
	return out, nil
}

func deliveryBaseSHA(repo, base string) (string, error) {
	info, err := os.Stat(repo)
	if err != nil {
		if os.IsNotExist(err) {
			return "", NotFoundError("delivery repository %q does not exist", repo)
		}
		return "", fmt.Errorf("inspect delivery repository: %w", err)
	}
	if !info.IsDir() {
		return "", NotFoundError("delivery repository %q is not a directory", repo)
	}
	if strings.TrimSpace(base) == "" {
		return "", UsageError("--base must not be empty")
	}
	if _, err := runDeliveryGit(repo, "rev-parse", "--git-dir"); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return "", NotFoundError("delivery repository %q is not a Git repository", repo)
		}
		return "", fmt.Errorf("inspect delivery Git repository: %w", err)
	}
	out, err := runDeliveryGit(repo, "rev-parse", "--verify", "--quiet", "--end-of-options", base+"^{commit}")
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return "", NotFoundError("delivery base %q was not found", base)
		}
		return "", fmt.Errorf("resolve delivery base: %w", err)
	}
	sha := strings.TrimSpace(string(out))
	if len(sha) != 40 {
		return "", fmt.Errorf("delivery base %q resolved to an invalid commit", base)
	}
	return sha, nil
}

func parseDeliveryLog(data []byte) ([]deliveryCommit, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil
	}
	fields := bytes.Split(data, []byte{0})
	commits := make([]deliveryCommit, 0, len(fields)/3)
	for len(fields) >= 3 {
		sha := strings.TrimSpace(string(fields[0]))
		subject := string(fields[1])
		trailers := string(fields[2])
		fields = fields[3:]
		if len(sha) != 40 {
			return nil, fmt.Errorf("delivery Git log returned an invalid commit ID")
		}
		commits = append(commits, deliveryCommit{SHA: sha, Subject: subject, Trailers: splitDeliveryTrailers(trailers)})
	}
	return commits, nil
}

func splitDeliveryTrailers(raw string) []string {
	var values []string
	for _, value := range strings.Split(raw, "\x1e") {
		if value = strings.TrimSpace(value); value != "" {
			values = append(values, value)
		}
	}
	return values
}

func deliveryCommitBySHA(repo, value string) (deliveryCommit, error) {
	if len(value) != 40 {
		return deliveryCommit{}, UsageError("--delivers must be a full 40-character commit SHA")
	}
	if _, err := hex.DecodeString(value); err != nil {
		return deliveryCommit{}, UsageError("--delivers must be a full 40-character commit SHA")
	}
	resolved, err := runDeliveryGit(repo, "rev-parse", "--verify", "--quiet", "--end-of-options", value+"^{commit}")
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return deliveryCommit{}, NotFoundError("delivery commit %q was not found", value)
		}
		return deliveryCommit{}, fmt.Errorf("resolve delivery commit: %w", err)
	}
	sha := strings.TrimSpace(string(resolved))
	out, err := runDeliveryGit(repo, "show", "--no-show-signature", "-s",
		"--format=%P%x00%s%x00%(trailers:key=Delivers,valueonly,unfold,separator=%x1e)", sha)
	if err != nil {
		return deliveryCommit{}, fmt.Errorf("read delivery commit: %w", err)
	}
	fields := bytes.SplitN(out, []byte{0}, 3)
	if len(fields) != 3 {
		return deliveryCommit{}, fmt.Errorf("delivery commit metadata is incomplete")
	}
	return deliveryCommit{SHA: sha, Parents: strings.Fields(string(fields[0])), Subject: string(fields[1]), Trailers: splitDeliveryTrailers(string(fields[2]))}, nil
}

func deliveryReverted(repo, baseSHA, commitSHA string) (bool, error) {
	out, err := runDeliveryGit(repo, "log", "--max-count=1", "--fixed-strings",
		"--grep=This reverts commit "+commitSHA, "--format=%H", commitSHA+".."+baseSHA, "--")
	if err != nil {
		return false, fmt.Errorf("check later delivery reverts: %w", err)
	}
	return len(bytes.TrimSpace(out)) != 0, nil
}

func deliveryCommitMatches(commit deliveryCommit, base, instructionID string) bool {
	if len(commit.Parents) > 1 || strings.HasPrefix(commit.Subject, "Revert \"") {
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

func deliveryProof(commit deliveryCommit) string {
	subject := []rune(commit.Subject)
	if len(subject) > 60 {
		subject = append(subject[:57], '.', '.', '.')
	}
	return fmt.Sprintf("commit %s %q", commit.SHA[:12], strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, string(subject)))
}

func verifyDeliveryClose(root *fsq.DeliveryRoot, namespace, id string, number int, delivery instructionPromiseDelivery) (string, error) {
	baseSHA, err := deliveryBaseSHA(delivery.Repo, delivery.Base)
	if err != nil {
		return "", err
	}
	commit, err := deliveryCommitBySHA(delivery.Repo, delivery.Commit)
	if err != nil {
		return "", err
	}
	if _, err := runDeliveryGit(delivery.Repo, "merge-base", "--is-ancestor", commit.SHA, baseSHA); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return "", UsageError("delivery commit %s is not reachable from base %q", commit.SHA, delivery.Base)
		}
		return "", fmt.Errorf("check delivery ancestry: %w", err)
	}
	if !deliveryCommitMatches(commit, root.Base(), id) {
		return "", UsageError("delivery commit %s is a merge, a revert, or has no exact Delivers trailer for %s", commit.SHA, id)
	}
	reverted, err := deliveryReverted(delivery.Repo, baseSHA, commit.SHA)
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
	return deliveryProof(commit), nil
}

func runInstructionPromiseEvidence(args []string) error {
	fs := flag.NewFlagSet("instruction promise evidence", flag.ContinueOnError)
	common := addCommonFlags(fs)
	repo := fs.String("repo", ".", "Git repository containing the landed commits")
	base := fs.String("base", "main", "Git ref on which delivery must be reachable")
	days := fs.Int("days", defaultDeliveryEvidenceDays, "Commit age window in days")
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
	if *days <= 0 {
		return UsageError("--days must be positive")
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
	baseSHA, err := deliveryBaseSHA(*repo, *base)
	if err != nil {
		return err
	}
	since := time.Now().Add(-time.Duration(*days) * 24 * time.Hour).UTC().Format(time.RFC3339)
	format := "%H%x00%s%x00%(trailers:key=Delivers,valueonly,unfold,separator=%x1e)%x00"
	out, err := runDeliveryGit(*repo, "log", "--no-show-signature", "--no-merges",
		"--max-count="+strconv.Itoa(*maxCommits+1), "--since="+since, "--format="+format, baseSHA, "--")
	if err != nil {
		if errors.Is(err, workspace.ErrDeliveryEvidenceTooLarge) {
			return UsageError("delivery evidence exceeds the Git output limit; narrow --days or reduce --max-commits")
		}
		return fmt.Errorf("read delivery evidence: %w", err)
	}
	commits, err := parseDeliveryLog(out)
	if err != nil {
		return err
	}
	if len(commits) > *maxCommits {
		return UsageError("delivery evidence exceeds the commit limit of %d; narrow --days or raise --max-commits", *maxCommits)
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
			reverted, revertErr := deliveryReverted(*repo, baseSHA, commit.SHA)
			if revertErr != nil {
				return revertErr
			}
			seen[id] = true
			if reverted {
				break
			}
			entry := instructionPromiseEvidenceEntry{InstructionID: id, State: "close", Commit: commit.SHA,
				Subject: commit.Subject, Proof: deliveryProof(commit)}
			if len(openPromises) != 1 {
				entry.State = "review"
				entry.Reason = fmt.Sprintf("%d open promises", len(openPromises))
			} else {
				number := openPromises[0]
				entry.Promise = &number
			}
			entries = append(entries, entry)
			break
		}
	}
	return writeJSON(os.Stdout, entries)
}
