package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// buildTestAMQ signs the test copy after Go links it. macOS 26.5 can reject
// linker-signed ad hoc binaries spawned from a temporary directory with a
// Launch Constraint violation; installed AMQ builds are unaffected.
func buildTestAMQ(t *testing.T, repoRoot, destination string, buildArgs ...string) {
	t.Helper()
	args := make([]string, 0, len(buildArgs)+4)
	args = append(args, "build")
	args = append(args, buildArgs...)
	args = append(args, "-o", destination, "./cmd/amq")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = repoRoot
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("build test amq timed out: %v\n%s", ctx.Err(), output)
	}
	if err != nil {
		t.Fatalf("build test amq: %v\n%s", err, output)
	}
	signTestAMQ(t, destination)
}

var (
	sharedTestAMQOnce sync.Once
	sharedTestAMQPath string
	sharedTestAMQErr  error
)

// sharedTestAMQ builds the real command once per test process. Its image lives
// in the package temp root, not a test's TempDir, because parallel and later
// tests execute it after the first test has returned.
func sharedTestAMQ(t *testing.T) string {
	t.Helper()
	sharedTestAMQOnce.Do(func() {
		sharedTestAMQPath = filepath.Join(cliSecureTempRoot, "shared-amq")
		buildSharedTestBinary(t, sharedTestAMQPath, "./cmd/amq", &sharedTestAMQErr)
	})
	if sharedTestAMQErr != nil {
		t.Fatal(sharedTestAMQErr)
	}
	return sharedTestAMQPath
}

func buildSharedTestBinary(t *testing.T, destination, pkg string, errSlot *error) {
	t.Helper()
	repo, err := cliTestRepoRoot()
	if err != nil {
		*errSlot = err
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "build", "-o", destination, pkg)
	cmd.Dir = repo
	cmd.Env = cliTestBuildEnv
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		*errSlot = fmt.Errorf("build shared test %s timed out: %w\n%s", pkg, ctx.Err(), output)
		return
	}
	if err != nil {
		*errSlot = fmt.Errorf("build shared test %s: %w\n%s", pkg, err, output)
		return
	}
	*errSlot = fmt.Errorf("sign shared test %s did not complete", pkg)
	signTestAMQ(t, destination)
	*errSlot = nil
	if err := os.Chmod(destination, 0o555); err != nil {
		*errSlot = fmt.Errorf("make shared test %s read-only: %w", pkg, err)
	}
}

func copyTestAMQ(t *testing.T, destination string) {
	t.Helper()
	source, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test binary: %v", err)
	}
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatalf("read test binary: %v", err)
	}
	if err := os.WriteFile(destination, data, 0o700); err != nil {
		t.Fatalf("write test amq: %v", err)
	}
	signTestAMQ(t, destination)
}
