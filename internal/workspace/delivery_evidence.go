package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
)

// ErrDeliveryEvidenceTooLarge marks the shared Git reader's output bound.
// Callers can turn it into a command-specific remedy without losing other
// workspace error types.
var ErrDeliveryEvidenceTooLarge = errors.New("delivery evidence Git output is too large")

// ReadDeliveryEvidenceGit runs a read-only Git metadata query with repository
// hooks, fsmonitor, and signatures disabled. The shared runner validates the
// Git executable, bounds output, and preserves the caller's context deadline.
func ReadDeliveryEvidenceGit(ctx context.Context, repo string, args ...string) ([]byte, error) {
	argv := []string{"-C", repo,
		"-c", "core.hooksPath=" + os.DevNull,
		"-c", "core.fsmonitor=false",
		"-c", "core.untrackedCache=false",
		"-c", "log.showSignature=false",
	}
	argv = append(argv, args...)
	out, err := runNativeWorktreeGit(ctx, repo, gitWorkspaceConfig, false, argv...)
	var worktreeErr *WorktreeError
	if errors.As(err, &worktreeErr) && worktreeErr.Code == "worktree_identity_unreadable" &&
		strings.Contains(worktreeErr.Detail, "git output exceeds 1 MiB") {
		return nil, fmt.Errorf("%w: %v", ErrDeliveryEvidenceTooLarge, err)
	}
	return out, err
}
