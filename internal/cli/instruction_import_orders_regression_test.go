package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

func standingOrderCurNotices(t *testing.T, root, seat string) int {
	t.Helper()
	entries, err := os.ReadDir(fsq.AgentInboxCur(root, seat))
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".md" {
			continue
		}
		message, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxCur(root, seat), entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if message.Header.Thread == "standing-orders" {
			count++
		}
	}
	return count
}

func runStandingOrderImportCounts(t *testing.T, root, bundlePath, digest string) map[string]int {
	t.Helper()
	stdout, stderr := captureOutput(t, func() error {
		return runInstruction([]string{"import", "--root", root, "--from", bundlePath, "--expect-sha256", digest, "--json"})
	})
	if stderr != "" {
		t.Fatalf("standing-order import stderr = %q", stderr)
	}
	var result struct {
		Counts map[string]int `json:"counts"`
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("standing-order import result = %q: %v", stdout, err)
	}
	return result.Counts
}

func TestStandingOrderImportDelayedNoticeUsesSendTime(t *testing.T) {
	rootPath := newCLIStandingOrderRoot(t)
	bundle := syntheticStandingOrderBundle()
	root := reopenCLIImportRoot(t, rootPath)
	first, err := instruction.PlanImportAt(root, bundle, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if err := instruction.CommitImport(root, first); err != nil {
		t.Fatal(err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	afterCommit := time.Now().UTC()
	root = reopenCLIImportRoot(t, rootPath)
	defer func() { _ = root.Close() }()
	second, err := instruction.PlanImportAt(root, bundle, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	notices, err := planStandingOrderNotices(rootPath, second, bundle)
	if err != nil || len(notices) != 1 {
		t.Fatalf("delayed notices = %#v, %v", notices, err)
	}
	notice := notices[0].message.Header
	created, err := time.Parse(time.RFC3339Nano, notice.Created)
	if err != nil {
		t.Fatal(err)
	}
	idTime, ok := format.IDTime(notice.ID)
	// Review finding: a delayed notice reused the canonical order's historical ID and Created times, so incremental readers classified it as old.
	if !ok || idTime.Before(afterCommit.Truncate(time.Millisecond)) || created.Before(afterCommit.Truncate(time.Millisecond)) {
		t.Fatalf("delayed notice ID time = %v, Created = %v, committed before %v", idTime, created, afterCommit)
	}
	if notice.Context["order_created_at"] != bundle.Records[0].CreatedAt {
		t.Fatalf("delayed notice historical context = %#v", notice.Context)
	}
}

func TestStandingOrderImportNoticesSurviveCleanupAndReplay(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	root := newCLIStandingOrderRoot(t)
	bundle := syntheticStandingOrderBundle()
	bundlePath, digest := writeCLIStandingOrderBundle(t, bundle)
	runCLIStandingOrderImport(t, root, bundlePath, digest, false)
	if _, _, err := captureEnvOutput(t, func() error {
		return runDrain([]string{"--root", root, "--me", "synthetic-lead", "--json"})
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := captureEnvOutput(t, func() error {
		return runCleanup([]string{"--history-max-size", "1B", "--root", root, "--yes"})
	}); err != nil {
		t.Fatal(err)
	}
	// Review finding: cleanup removed an unlabeled import notice and the next replay delivered it again.
	if got := standingOrderCurNotices(t, root, "synthetic-lead"); got != 1 {
		t.Fatalf("notices after cleanup = %d, want 1", got)
	}
	counts := runStandingOrderImportCounts(t, root, bundlePath, digest)
	if counts["notices"] != 0 || standingOrderInboxMessages(t, root, "synthetic-lead") != 0 || standingOrderCurNotices(t, root, "synthetic-lead") != 1 {
		t.Fatalf("post-cleanup replay counts = %#v", counts)
	}
}

func TestStandingOrderImportSkipsInvalidMailboxDirectory(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	root := newCLIStandingOrderRoot(t)
	if err := os.Mkdir(filepath.Join(root, "agents", "Bad Dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	bundle := syntheticStandingOrderBundle()
	bundlePath, digest := writeCLIStandingOrderBundle(t, bundle)
	// Review finding: a stray agents directory with an invalid handle refused both import and dry-run.
	if _, _, err := captureEnvOutput(t, func() error {
		return runInstruction([]string{"import", "--root", root, "--from", bundlePath, "--expect-sha256", digest, "--dry-run", "--json"})
	}); err != nil {
		t.Fatalf("dry-run with stray mailbox directory: %v", err)
	}
}

func TestStandingOrderImportReplayReportsNoSentNotices(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	root := newCLIStandingOrderRoot(t)
	bundle := syntheticStandingOrderBundle()
	bundlePath, digest := writeCLIStandingOrderBundle(t, bundle)
	runCLIStandingOrderImport(t, root, bundlePath, digest, false)
	// Review finding: replay counted an already delivered notice as newly sent.
	if counts := runStandingOrderImportCounts(t, root, bundlePath, digest); counts["notices"] != 0 {
		t.Fatalf("replay notice counts = %#v, want zero sent", counts)
	}
}

func TestStandingOrderImportConcurrentNoticeDeliverySendsOnce(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	rootPath := newCLIStandingOrderRoot(t)
	bundle := syntheticStandingOrderBundle()
	bundlePath, digest := writeCLIStandingOrderBundle(t, bundle)
	root := reopenCLIImportRoot(t, rootPath)
	importStamp := time.Now().UTC()
	plan, err := instruction.PlanImportAt(root, bundle, importStamp)
	if err != nil {
		t.Fatal(err)
	}
	if err := instruction.CommitImport(root, plan); err != nil {
		t.Fatal(err)
	}
	secondPlan, err := instruction.PlanImportAt(root, bundle, importStamp.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}

	// Overlapping imports both checked for a copy before either send completed,
	// which duplicated notices and made every later import conflict.
	previousHook := standingOrderNoticeDeliveryHookForTest
	t.Cleanup(func() { standingOrderNoticeDeliveryHookForTest = previousHook })
	var checked sync.WaitGroup
	checked.Add(2)
	standingOrderNoticeDeliveryHookForTest = func() {
		probe, err := os.OpenFile(filepath.Join(rootPath, "agents", "user", standingOrderNoticeDeliveryLockFile), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			panic(err)
		}
		held, err := lock.TryLock(probe)
		if held {
			_ = lock.Unlock(probe)
		}
		_ = probe.Close()
		if err != nil {
			panic(err)
		}
		if !held {
			return
		}
		checked.Done()
		checked.Wait()
	}
	errs := make(chan error, 2)
	for _, current := range []instruction.ImportPlan{plan, secondPlan} {
		go func() {
			_, err := deliverStandingOrderNotices(rootPath, current, bundle, "add")
			errs <- err
		}()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	standingOrderNoticeDeliveryHookForTest = nil
	if got := standingOrderOutboxNotices(t, rootPath); got != 1 {
		t.Fatalf("owner-outbox notices = %d, want 1", got)
	}
	if got := standingOrderInboxMessages(t, rootPath, "synthetic-lead"); got != 1 {
		t.Fatalf("lead-inbox notices = %d, want 1", got)
	}
	if got := standingOrderInboxMessages(t, rootPath, "synthetic-coder"); got != 0 {
		t.Fatalf("coder-inbox notices = %d, want 0", got)
	}
	runCLIStandingOrderImport(t, rootPath, bundlePath, digest, false)
	if got := standingOrderOutboxNotices(t, rootPath); got != 1 {
		t.Fatalf("owner-outbox notices after replay = %d, want 1", got)
	}
}

func TestStandingOrderImportNoticeDeliveryLockBusyIsRetryable(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	rootPath := newCLIStandingOrderRoot(t)
	bundle := syntheticStandingOrderBundle()
	bundlePath, digest := writeCLIStandingOrderBundle(t, bundle)
	runCLIStandingOrderImport(t, rootPath, bundlePath, digest, false)
	root := reopenCLIImportRoot(t, rootPath)
	defer func() { _ = root.Close() }()
	file, err := root.OpenLockFile("agents/user", standingOrderNoticeDeliveryLockFile, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	held, err := lock.TryLock(file)
	if err != nil || !held {
		t.Fatalf("notice-delivery lock held = %t, %v", held, err)
	}
	defer func() { _ = lock.Unlock(file) }()

	// A second import must refuse with a retryable error while another run owns
	// delivery; proceeding can create another notice generation.
	before := cliImportFileList(t, rootPath)
	var runErr error
	stdout, _ := captureOutput(t, func() error {
		runErr = runInstruction([]string{"import", "--root", rootPath, "--from", bundlePath, "--expect-sha256", digest, "--json"})
		return runErr
	})
	if runErr == nil || GetExitCode(runErr) != ExitActionRequired ||
		!strings.Contains(runErr.Error(), "another import is delivering notices; run the import again") {
		t.Fatalf("busy-lock import = %v, stdout %q", runErr, stdout)
	}
	if after := cliImportFileList(t, rootPath); after != before {
		t.Fatal("busy-lock import changed the root")
	}
}
