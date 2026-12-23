package workspace

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	DeliveryRepositoryNotFound = "delivery_repository_not_found"
	DeliveryCommitInvalid      = "delivery_commit_invalid"
	DeliveryCommitNotFound     = "delivery_commit_not_found"
	DeliveryCommitUnreadable   = "delivery_commit_unreadable"
	DeliveryBaseNotFound       = "delivery_base_not_found"
	DeliverySHA256Unsupported  = "delivery_sha256_unsupported"
	DeliveryCommitLimit        = "delivery_commit_limit"
	DeliveryOutputLimit        = "delivery_output_limit"
)

// DeliveryCommit is the commit metadata used by owner-promise evidence.
type DeliveryCommit struct {
	SHA      string
	Merge    bool
	Subject  string
	Trailers []string
}

func runDeliveryEvidenceGit(ctx context.Context, repo string, args ...string) ([]byte, error) {
	out, err := runWorktreeGitWithOverrides(ctx, repo, gitWorkspaceConfig, false, nil, args...)
	if errors.Is(err, errWorktreeGitOutputOverflow) {
		return nil, &WorktreeError{Code: DeliveryOutputLimit, Detail: "delivery Git output exceeds 1 MiB", Cause: err}
	}
	return out, err
}

func resolveDeliveryRepo(ctx context.Context, repo string) (string, error) {
	absolute, err := filepath.Abs(repo)
	if err != nil {
		return "", &WorktreeError{Code: DeliveryRepositoryNotFound, Detail: fmt.Sprintf("cannot resolve delivery repository %q", repo), Cause: err}
	}
	info, err := os.Stat(absolute)
	if err != nil || !info.IsDir() {
		return "", &WorktreeError{Code: DeliveryRepositoryNotFound, Detail: fmt.Sprintf("delivery repository %q is not a directory", repo), Cause: err}
	}
	if _, err := runDeliveryEvidenceGit(ctx, absolute, "rev-parse", "--git-dir"); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return "", &WorktreeError{Code: DeliveryRepositoryNotFound, Detail: fmt.Sprintf("delivery repository %q is not a Git repository", repo), Cause: err}
		}
		return "", err
	}
	return absolute, nil
}

func validDeliveryCommit(value string) bool {
	if len(value) != 40 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func resolveDeliveryRef(ctx context.Context, repo, ref, missingCode string) (string, error) {
	commit, ok, err := resolveLocalCommit(ctx, repo, ref, nil)
	if err != nil {
		return "", err
	}
	if ok && len(commit) == 64 {
		return "", &WorktreeError{Code: DeliverySHA256Unsupported, Detail: "SHA-256 delivery repositories are unsupported"}
	}
	if !ok || !validDeliveryCommit(commit) {
		return "", &WorktreeError{Code: missingCode, Detail: fmt.Sprintf("delivery ref %q was not found as a SHA-1 commit", ref)}
	}
	return commit, nil
}

// ResolveDeliveryCommit resolves one full SHA-1 commit without fetching.
func ResolveDeliveryCommit(ctx context.Context, repo, ref string) (string, error) {
	absolute, err := resolveDeliveryRepo(ctx, repo)
	if err != nil {
		return "", err
	}
	return resolveDeliveryRef(ctx, absolute, ref, DeliveryCommitNotFound)
}

// ReadDeliveryCommit reads the exact metadata used to evaluate a Delivers trailer.
func ReadDeliveryCommit(ctx context.Context, repo, ref string) (DeliveryCommit, error) {
	if len(ref) == 64 && validWorktreeCommit(ref) {
		return DeliveryCommit{}, &WorktreeError{Code: DeliverySHA256Unsupported, Detail: "SHA-256 delivery commits are unsupported"}
	}
	if !validDeliveryCommit(ref) {
		return DeliveryCommit{}, &WorktreeError{Code: DeliveryCommitInvalid, Detail: "delivery commit must be a full SHA-1 commit ID"}
	}
	absolute, err := resolveDeliveryRepo(ctx, repo)
	if err != nil {
		return DeliveryCommit{}, err
	}
	sha, err := resolveDeliveryRef(ctx, absolute, ref, DeliveryCommitNotFound)
	if err != nil {
		return DeliveryCommit{}, err
	}
	out, err := runDeliveryEvidenceGit(ctx, absolute, "show", "--no-show-signature", "-s",
		"--format=%P%x00%s%x00%(trailers:key=Delivers,valueonly,unfold,separator=%x1e)", sha)
	if err != nil {
		return DeliveryCommit{}, err
	}
	fields := bytes.SplitN(out, []byte{0}, 3)
	if len(fields) != 3 {
		return DeliveryCommit{}, &WorktreeError{Code: DeliveryCommitUnreadable, Detail: "delivery commit metadata is incomplete"}
	}
	return DeliveryCommit{SHA: sha, Merge: len(strings.Fields(string(fields[0]))) > 1,
		Subject: string(fields[1]), Trailers: splitDeliveryTrailers(string(fields[2]))}, nil
}

// DeliveryCommitReachable reports whether commit is an ancestor of baseCommit.
func DeliveryCommitReachable(ctx context.Context, repo, commit, baseCommit string) (bool, error) {
	if !validDeliveryCommit(commit) || !validDeliveryCommit(baseCommit) {
		return false, &WorktreeError{Code: DeliveryCommitNotFound, Detail: "delivery reachability requires full SHA-1 commit IDs"}
	}
	absolute, err := resolveDeliveryRepo(ctx, repo)
	if err != nil {
		return false, err
	}
	return commitReachableFromWithOverrides(ctx, absolute, commit, baseCommit, nil)
}

// ListDeliveryCommits reads a bounded, non-merge trailer window from base.
func ListDeliveryCommits(ctx context.Context, repo, base string, since time.Time, maxCommits int) (string, []DeliveryCommit, error) {
	absolute, err := resolveDeliveryRepo(ctx, repo)
	if err != nil {
		return "", nil, err
	}
	if maxCommits <= 0 || maxCommits > 10000 {
		return "", nil, &WorktreeError{Code: DeliveryCommitLimit, Detail: "delivery commit limit must be between 1 and 10000"}
	}
	baseSHA, err := resolveDeliveryRef(ctx, absolute, base, DeliveryBaseNotFound)
	if err != nil {
		return "", nil, err
	}
	format := "%H%x00%s%x00%(trailers:key=Delivers,valueonly,unfold,separator=%x1e)%x00"
	out, err := runDeliveryEvidenceGit(ctx, absolute, "log", "--no-show-signature", "--no-merges",
		"--max-count="+strconv.Itoa(maxCommits+1), "--since="+since.UTC().Format(time.RFC3339), "--format="+format, baseSHA, "--")
	if err != nil {
		return "", nil, err
	}
	commits, err := parseDeliveryLog(out)
	if err != nil {
		return "", nil, err
	}
	if len(commits) > maxCommits {
		return "", nil, &WorktreeError{Code: DeliveryCommitLimit, Detail: fmt.Sprintf("delivery evidence exceeds %d commits", maxCommits)}
	}
	return baseSHA, commits, nil
}

// DeliveryCommitReverted reports whether base history after commit contains
// Git's full-SHA standard revert sentence.
func DeliveryCommitReverted(ctx context.Context, repo, baseSHA, commitSHA string) (bool, error) {
	absolute, err := resolveDeliveryRepo(ctx, repo)
	if err != nil {
		return false, err
	}
	if !validDeliveryCommit(commitSHA) || !validDeliveryCommit(baseSHA) {
		return false, &WorktreeError{Code: DeliveryCommitNotFound, Detail: "delivery revert check requires full commit IDs"}
	}
	out, err := runDeliveryEvidenceGit(ctx, absolute, "log", "--max-count=1", "--fixed-strings",
		"--grep=This reverts commit "+commitSHA, "--format=%H", commitSHA+".."+baseSHA, "--")
	if err != nil {
		return false, err
	}
	return len(bytes.TrimSpace(out)) != 0, nil
}

func parseDeliveryLog(data []byte) ([]DeliveryCommit, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil
	}
	fields := bytes.Split(data, []byte{0})
	commits := make([]DeliveryCommit, 0, len(fields)/3)
	for len(fields) >= 3 {
		sha := strings.TrimSpace(string(fields[0]))
		subject := string(fields[1])
		trailers := string(fields[2])
		fields = fields[3:]
		if !validDeliveryCommit(sha) {
			return nil, &WorktreeError{Code: DeliveryCommitUnreadable, Detail: "delivery Git log returned an invalid commit ID"}
		}
		commits = append(commits, DeliveryCommit{SHA: sha, Subject: subject, Trailers: splitDeliveryTrailers(trailers)})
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
