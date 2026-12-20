package workspace

import (
	"context"
	"os"
)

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
	return runNativeWorktreeGit(ctx, repo, gitWorkspaceConfig, false, argv...)
}
