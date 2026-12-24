package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/displayid"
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

func TestStandingOrderImportScopeAllDeliversToBaseAndSession(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	projectDir := t.TempDir()
	t.Cleanup(resetAmqrcCache)
	resetAmqrcCache()
	t.Chdir(projectDir)
	if _, err := captureEnvStdout(t, func() error {
		return runCoopInitInternal([]string{"--agents", "lead,coder", "--json"}, false)
	}); err != nil {
		t.Fatalf("coop init: %v", err)
	}
	root := filepath.Join(projectDir, defaultCoopRoot)
	bundle := syntheticStandingOrderBundle()
	bundle.Records[0].Scope = "all"
	bundlePath, digest := writeCLIStandingOrderBundle(t, bundle)
	runCLIStandingOrderImport(t, root, bundlePath, digest, true)
	// Review finding: PR #2817 review: scope-all import into a known .agent-mail base could not route notices to its session.
	counts := runStandingOrderImportCounts(t, root, bundlePath, digest)
	if counts["notices"] != 4 {
		t.Fatalf("base-and-session import notices = %d, want 4", counts["notices"])
	}
	for _, targetRoot := range []string{root, filepath.Join(root, defaultSessionName)} {
		for _, seat := range []string{"lead", "coder"} {
			if got := standingOrderInboxMessages(t, targetRoot, seat); got != 1 {
				t.Fatalf("notices for %s in %s = %d, want 1", seat, targetRoot, got)
			}
		}
	}
	if replay := runStandingOrderImportCounts(t, root, bundlePath, digest); replay["notices"] != 0 {
		t.Fatalf("base-and-session replay notices = %d, want 0", replay["notices"])
	}
}

func TestStandingOrderImportResumesPendingBundleAfterWithdrawal(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	rootPath := newCLIStandingOrderRoot(t)
	initial := syntheticStandingOrderBundle()
	initialPath, initialDigest := writeCLIStandingOrderBundle(t, initial)
	runCLIStandingOrderImport(t, rootPath, initialPath, initialDigest, false)

	bundle := syntheticStandingOrderBundle()
	second := bundle.Records[0]
	second.LegacyID, second.Number, second.Words = "S8", 8, "Keep every review written."
	raw := `{"source":"synthetic-second"}`
	second.SourceRecord, second.SourceRecordSHA256 = raw, instruction.Digest(raw)
	bundle.Records = append(bundle.Records, second)
	bundlePath, digest := writeCLIStandingOrderBundle(t, bundle)
	queue := reopenCLIImportRoot(t, rootPath)
	reservedAt := time.Now().UTC()
	plan, err := instruction.PlanImportAt(queue, bundle, reservedAt)
	if err != nil {
		t.Fatal(err)
	}
	assignments, err := instruction.ImportAssignments(plan)
	if err != nil {
		t.Fatal(err)
	}
	observed := instruction.ImportObservedMaxima(plan)
	if err := displayid.Reserve(queue, digest, assignments, observed, reservedAt); err != nil {
		t.Fatal(err)
	}
	if err := queue.Close(); err != nil {
		t.Fatal(err)
	}

	runSendJSONForTest(t, "--root", rootPath, "--me", "user", "--to", "user", "--allow-self",
		"--kind", "decision", "--thread", "standing-orders", "--labels", "standing-order-withdrawn",
		"--refs", plan.Records[0].CanonicalID, "--body", "Standing order withdrawn.", "--json")
	pending := func() bool {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(rootPath, displayid.SidecarPath))
		if err != nil {
			t.Fatal(err)
		}
		var state struct {
			Pending bool `json:"import_pending"`
		}
		if err := json.Unmarshal(data, &state); err != nil {
			t.Fatal(err)
		}
		return state.Pending
	}
	if !pending() {
		t.Fatal("production Reserve did not leave the bundle pending")
	}

	other := bundle
	other.Source.Snapshot = "source-other"
	otherPath, otherDigest := writeCLIStandingOrderBundle(t, other)
	var otherErr error
	_, _ = captureOutput(t, func() error {
		otherErr = runInstruction([]string{"import", "--root", rootPath, "--from", otherPath, "--expect-sha256", otherDigest, "--json"})
		return otherErr
	})
	if otherErr == nil || !strings.Contains(otherErr.Error(), "active in the bundle but withdrawn in the queue") || strings.Contains(otherErr.Error(), "import_pending") {
		t.Fatalf("different pending-bundle refusal = %v", otherErr)
	}
	if !pending() {
		t.Fatal("different bundle reached Reserve and changed the pending state")
	}

	// Review finding: PR #2817 review: withdrawal after Reserve made the matching pending bundle impossible to finish.
	counts := runStandingOrderImportCounts(t, rootPath, bundlePath, digest)
	if counts["notices"] != 1 || pending() {
		t.Fatalf("resumed counts = %#v, pending = %t; want one S8 notice and no reservation", counts, pending())
	}
	queue = reopenCLIImportRoot(t, rootPath)
	_, lifecycle, err := instruction.Project(queue, "", plan.Records[0].CanonicalID)
	if err != nil || lifecycle.State != instruction.StateWithdrawn {
		t.Fatalf("S7 lifecycle after resume = %#v, %v", lifecycle, err)
	}
	adds := map[string]int{}
	for _, message := range rulesChangeInboxMessages(t, rootPath, "synthetic-lead") {
		if message.Header.Subject == "Standing order" {
			adds[strings.TrimSpace(message.Body)]++
		}
	}
	if adds["Keep every diff tested."] != 1 || adds["Keep every review written."] != 1 {
		t.Fatalf("standing-order adds after resume = %#v, want one each and no new S7 add", adds)
	}
}

func TestOwnerRecordImportIgnoresUnrelatedDamagedOutboxFile(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	root := newCLIImportRoot(t)
	damaged := filepath.Join(fsq.AgentOutboxSent(root, "user"), "damaged.md")
	if err := os.WriteFile(damaged, []byte("not frontmatter\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bundlePath, digest := writeCLIImportBundle(t)
	// Review finding: PR #2817 review: an owner-only bundle failed on an unrelated damaged outbox file.
	runCLIStandingOrderImport(t, root, bundlePath, digest, false)

	queue := reopenCLIImportRoot(t, root)
	_, err := instruction.PlanImportAt(queue, syntheticStandingOrderBundle(), time.Now().UTC())
	if err == nil || !strings.Contains(err.Error(), "damaged.md") {
		t.Fatalf("standing-order state parse error = %v, want damaged filename", err)
	}
}

func TestStandingOrderImportDelayedNoticeUsesSendTime(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	rootPath := newCLIStandingOrderRoot(t)
	bundle := syntheticStandingOrderBundle()
	root := reopenCLIImportRoot(t, rootPath)
	plannedAt := time.Now().UTC()
	plan, err := instruction.PlanImportAt(root, bundle, plannedAt)
	if err != nil {
		t.Fatal(err)
	}
	if err := instruction.CommitImport(root, plan); err != nil {
		t.Fatal(err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	var sendWindowStart time.Time
	previousHook := standingOrderNoticeDeliveryHookForTest
	t.Cleanup(func() { standingOrderNoticeDeliveryHookForTest = previousHook })
	standingOrderNoticeDeliveryHookForTest = func() { sendWindowStart = time.Now().UTC() }
	sent, err := deliverStandingOrderNotices(rootPath, plan, bundle, "add")
	sendWindowEnd := time.Now().UTC()
	if err != nil || sent != 1 {
		t.Fatalf("delayed delivery sent = %d, %v; want 1", sent, err)
	}
	var notice format.Header
	for _, entry := range mustReadDir(t, fsq.AgentOutboxSent(rootPath, "user")) {
		stored, err := format.ReadMessageFile(filepath.Join(fsq.AgentOutboxSent(rootPath, "user"), entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if stored.Header.Kind == format.KindStatus {
			notice = stored.Header
		}
	}
	created, err := time.Parse(time.RFC3339Nano, notice.Created)
	if err != nil {
		t.Fatal(err)
	}
	idTime, ok := format.IDTime(notice.ID)
	// PR #2817 review: a notice delayed after planning used the plan time instead of its send time.
	if !ok || idTime.Before(sendWindowStart.Truncate(time.Millisecond)) || idTime.After(sendWindowEnd) ||
		created.Before(sendWindowStart) || created.After(sendWindowEnd) {
		t.Fatalf("notice ID time = %v, Created = %v; send window %v to %v", idTime, created, sendWindowStart, sendWindowEnd)
	}
	if notice.Context["order_created_at"] != bundle.Records[0].CreatedAt {
		t.Fatalf("delayed notice historical context = %#v", notice.Context)
	}
}

func TestStandingOrderImportSkipsOrderWithdrawnBeforeAddSend(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	rootPath := newCLIStandingOrderRoot(t)
	bundle := syntheticStandingOrderBundle()
	root := reopenCLIImportRoot(t, rootPath)
	plan, err := instruction.PlanImportAt(root, bundle, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if err := instruction.CommitImport(root, plan); err != nil {
		t.Fatal(err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	closed := syntheticStandingOrderBundle()
	closed.Source.Snapshot = "source-2"
	closed.Records[0].State = "withdrawn"
	closed.Records[0].ClosedAt = "2026-01-02T00:00:00Z"
	previousHook := standingOrderNoticeDeliveryHookForTest
	t.Cleanup(func() { standingOrderNoticeDeliveryHookForTest = previousHook })
	standingOrderNoticeDeliveryHookForTest = func() {
		queue := reopenCLIImportRoot(t, rootPath)
		// A later run: an order written in the same millisecond counts as part of this import.
		closedPlan, err := instruction.PlanImportAt(queue, closed, time.Now().UTC().Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if err := instruction.CommitImport(queue, closedPlan); err != nil {
			t.Fatal(err)
		}
		withdrawals, err := standingOrderNotices(rootPath, closedPlan, closed)
		if err != nil {
			t.Fatal(err)
		}
		if err := queue.Close(); err != nil {
			t.Fatal(err)
		}
		for _, notice := range withdrawals {
			if err := sendStandingOrderNotice(rootPath, notice); err != nil {
				t.Fatal(err)
			}
		}
	}
	sent, err := deliverStandingOrderNotices(rootPath, plan, bundle, "add")
	if err != nil {
		t.Fatal(err)
	}
	adds, withdrawals := 0, 0
	for _, message := range rulesChangeInboxMessages(t, rootPath, "synthetic-lead") {
		switch message.Header.Subject {
		case "Standing order":
			adds++
		case "Standing order withdrawn":
			withdrawals++
		}
	}
	// PR #2817 review: an addition planned before a withdrawal was still announced as active afterward.
	if sent != 0 || adds != 0 || withdrawals != 1 {
		t.Fatalf("sent = %d, add notices = %d, withdrawal notices = %d; want 0, 0, 1", sent, adds, withdrawals)
	}
}

func TestStandingOrderImportProjectsBeforeEachAdd(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	rootPath := newCLIStandingOrderRoot(t)
	bundle := syntheticStandingOrderBundle()
	bundle.Records[0].Scope = "all"
	root := reopenCLIImportRoot(t, rootPath)
	plan, err := instruction.PlanImportAt(root, bundle, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if err := instruction.CommitImport(root, plan); err != nil {
		t.Fatal(err)
	}
	closed := syntheticStandingOrderBundle()
	closed.Source.Snapshot = "source-2"
	closed.Records[0].Scope = "all"
	closed.Records[0].State = "withdrawn"
	closed.Records[0].ClosedAt = "2026-01-02T00:00:00Z"
	// A later run: an order written in the same millisecond counts as part of this import.
	closedPlan, err := instruction.PlanImportAt(root, closed, time.Now().UTC().Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	previousHook := standingOrderNoticeDeliveryHookForTest
	t.Cleanup(func() { standingOrderNoticeDeliveryHookForTest = previousHook })
	hookCalls := 0
	standingOrderNoticeDeliveryHookForTest = func() {
		hookCalls++
		if hookCalls != 2 {
			return
		}
		queue := reopenCLIImportRoot(t, rootPath)
		if err := instruction.CommitImport(queue, closedPlan); err != nil {
			t.Fatal(err)
		}
		if err := queue.Close(); err != nil {
			t.Fatal(err)
		}
	}
	addsSent, err := deliverStandingOrderNotices(rootPath, plan, bundle, "add")
	if err != nil {
		t.Fatal(err)
	}
	standingOrderNoticeDeliveryHookForTest = nil
	withdrawalsSent, err := deliverStandingOrderNotices(rootPath, closedPlan, closed, "withdraw")
	if err != nil {
		t.Fatal(err)
	}
	adds, withdrawals := 0, 0
	for _, seat := range []string{"synthetic-lead", "synthetic-coder"} {
		for _, message := range rulesChangeInboxMessages(t, rootPath, seat) {
			switch message.Header.Subject {
			case "Standing order":
				adds++
			case "Standing order withdrawn":
				withdrawals++
			}
		}
	}
	// Review finding: PR #2817 review: a board withdrawal could reach the second seat before its stale projected add.
	if addsSent != 1 || withdrawalsSent != 2 || adds != 1 || withdrawals != 2 {
		t.Fatalf("sent adds = %d, withdrawals = %d; inbox adds = %d, withdrawals = %d; want 1, 2, 1, 2", addsSent, withdrawalsSent, adds, withdrawals)
	}
}

// Each order is projected again, so a withdrawal that commits while an earlier
// order is being delivered still stops a later order's add.
func TestStandingOrderImportProjectsEachOrder(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	rootPath := newCLIStandingOrderRoot(t)
	twoOrders := func(snapshot, secondState, secondClosedAt string) instruction.ImportBundle {
		bundle := syntheticStandingOrderBundle()
		bundle.Source.Snapshot = snapshot
		raw := `{"source":"synthetic-second"}`
		second := bundle.Records[0]
		second.LegacyID, second.Number, second.Words = "S8", 8, "Keep every review written."
		second.SourceRecord, second.SourceRecordSHA256 = raw, instruction.Digest(raw)
		second.State, second.ClosedAt = secondState, secondClosedAt
		bundle.Records = append(bundle.Records, second)
		return bundle
	}
	bundle := twoOrders("source-1", "active", "")
	root := reopenCLIImportRoot(t, rootPath)
	plan, err := instruction.PlanImportAt(root, bundle, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if err := instruction.CommitImport(root, plan); err != nil {
		t.Fatal(err)
	}
	closedPlan, err := instruction.PlanImportAt(root, twoOrders("source-2", "withdrawn", "2026-01-02T00:00:00Z"), time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	previousHook := standingOrderNoticeDeliveryHookForTest
	t.Cleanup(func() { standingOrderNoticeDeliveryHookForTest = previousHook })
	hookCalls := 0
	standingOrderNoticeDeliveryHookForTest = func() {
		hookCalls++
		if hookCalls != 1 {
			return
		}
		queue := reopenCLIImportRoot(t, rootPath)
		if err := instruction.CommitImport(queue, closedPlan); err != nil {
			t.Fatal(err)
		}
		if err := queue.Close(); err != nil {
			t.Fatal(err)
		}
	}
	addsSent, err := deliverStandingOrderNotices(rootPath, plan, bundle, "add")
	if err != nil {
		t.Fatal(err)
	}
	var words []string
	for _, message := range rulesChangeInboxMessages(t, rootPath, "synthetic-lead") {
		if message.Header.Subject == "Standing order" {
			words = append(words, message.Body)
		}
	}
	if addsSent != 1 || len(words) != 1 || !strings.Contains(words[0], "Keep every diff tested.") {
		t.Fatalf("sent adds = %d, lead adds = %q; want only the first order's add", addsSent, words)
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
		probe, err := os.OpenFile(filepath.Join(rootPath, "agents", "user", fsq.StandingOrderNoticeDeliveryLock), os.O_CREATE|os.O_RDWR, 0o600)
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
	busyErrors := 0
	for range 2 {
		err := <-errs
		if err == nil {
			continue
		}
		if err.Error() != "another import is delivering notices; run the import again" {
			t.Fatal(err)
		}
		busyErrors++
	}
	if busyErrors > 1 {
		t.Fatal("both concurrent deliveries hit the retryable lock error")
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
	file, err := root.OpenLockFile(fsq.AgentBase("", "user"), fsq.StandingOrderNoticeDeliveryLock, 0o600)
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
