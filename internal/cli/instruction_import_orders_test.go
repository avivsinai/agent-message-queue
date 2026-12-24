package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/displayid"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
)

func writeCLIStandingOrderBundle(t *testing.T, bundle instruction.ImportBundle) (string, string) {
	t.Helper()
	data, err := json.Marshal(bundle)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "orders.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, instruction.Digest(string(data))
}

func syntheticStandingOrderBundle() instruction.ImportBundle {
	raw := `{"source":"synthetic"}`
	return instruction.ImportBundle{
		Schema: instruction.ImportSchemaV2,
		Source: instruction.ImportSource{System: "example", Snapshot: "source-1", ExportedAt: "2026-01-02T03:04:05Z"},
		Records: []instruction.ImportRecord{{
			Kind: instruction.ImportKindStandingOrder, LegacyID: "S7", Number: 7,
			CreatedAt: "2026-01-01T00:00:00Z", RecordKind: instruction.TypeStandingOrder, State: "active",
			Words: "Keep every diff tested.", Scope: "role:lead",
			SourceRecord: raw, SourceRecordSHA256: instruction.Digest(raw),
		}},
	}
}

func newCLIStandingOrderRoot(t *testing.T) string {
	t.Helper()
	root := newCLIImportRoot(t)
	configureSendTestRoot(t, root, "user", "synthetic-lead", "synthetic-coder")
	for _, seat := range []string{"synthetic-lead", "synthetic-coder"} {
		if err := fsq.EnsureAgentDirs(root, seat); err != nil {
			t.Fatal(err)
		}
	}
	writeRulesChangeIdentity(t, root, "synthetic-lead", "lead")
	writeRulesChangeIdentity(t, root, "synthetic-coder", "coder")
	return root
}

func standingOrderInboxMessages(t *testing.T, root, seat string) int {
	t.Helper()
	count := 0
	for _, message := range rulesChangeInboxMessages(t, root, seat) {
		if message.Header.Thread == "standing-orders" {
			count++
		}
	}
	return count
}

func standingOrderOutboxNotices(t *testing.T, root string) int {
	t.Helper()
	count := 0
	for _, entry := range mustReadDir(t, fsq.AgentOutboxSent(root, "user")) {
		message, err := format.ReadMessageFile(filepath.Join(fsq.AgentOutboxSent(root, "user"), entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if message.Header.Thread == "standing-orders" && message.Header.Kind == format.KindStatus {
			count++
		}
	}
	return count
}

func runCLIStandingOrderImport(t *testing.T, root, bundlePath, digest string, dryRun bool) {
	t.Helper()
	args := []string{"import", "--root", root, "--from", bundlePath, "--expect-sha256", digest, "--json"}
	if dryRun {
		args = append(args, "--dry-run")
	}
	var runErr error
	_, stderr := captureOutput(t, func() error {
		runErr = runInstruction(args)
		return runErr
	})
	if runErr != nil {
		t.Fatalf("standing-order import: %v, stderr %q", runErr, stderr)
	}
}

func TestStandingOrderImportLaterSnapshotWithdrawsWithPassiveNotice(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	root := newCLIStandingOrderRoot(t)
	bundle := syntheticStandingOrderBundle()
	bundlePath, digest := writeCLIStandingOrderBundle(t, bundle)
	runCLIStandingOrderImport(t, root, bundlePath, digest, false)
	// Review finding: released-reader proof pruned a new historical withdrawal at the incremental cache cutoff.
	cacheTime := time.Now().UTC().Add(2 * time.Second)
	active, err := readStandingOrders(root, "synthetic-lead", "", cacheTime, false)
	if err != nil || len(active.orders) != 1 {
		t.Fatalf("active orders before withdrawal = %#v, %v", active.orders, err)
	}

	bundle.Source.Snapshot = "source-2"
	bundle.Records[0].State = "withdrawn"
	bundle.Records[0].ClosedAt = "2026-01-02T00:00:00Z"
	closedPath, closedDigest := writeCLIStandingOrderBundle(t, bundle)
	runCLIStandingOrderImport(t, root, closedPath, closedDigest, false)
	if got := standingOrderInboxMessages(t, root, "synthetic-lead"); got != 2 {
		t.Fatalf("notices after withdrawal = %d, want add and withdrawal", got)
	}
	read, err := readStandingOrders(root, "synthetic-lead", "", cacheTime.Add(2*time.Second), false)
	if err != nil || len(read.orders) != 0 {
		t.Fatalf("orders after withdrawal = %#v, %v", read.orders, err)
	}
	messages := rulesChangeInboxMessages(t, root, "synthetic-lead")
	withdrawals := 0
	for _, message := range messages {
		if message.Header.Thread == "standing-orders" && message.Header.Subject == "Standing order withdrawn" {
			withdrawals++
			if message.Header.Notify != "passive" || message.Header.Priority != "low" || len(message.Header.Refs) != 1 {
				t.Fatalf("withdrawal notice = %#v", message)
			}
		}
	}
	if withdrawals != 1 {
		t.Fatalf("withdrawal notices = %d, want 1", withdrawals)
	}
	beforeReplay := cliImportFileList(t, root)
	runCLIStandingOrderImport(t, root, closedPath, closedDigest, false)
	if after := cliImportFileList(t, root); after != beforeReplay || standingOrderInboxMessages(t, root, "synthetic-lead") != 2 {
		t.Fatal("withdrawal replay created a file or duplicate notice")
	}

	// Review finding: fresh closed history sent withdrawal notices again on rerun.
	for _, test := range []struct {
		name     string
		snapshot string
	}{
		{name: "same closed snapshot"},
		{name: "later closed snapshot", snapshot: "source-3"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fresh := newCLIStandingOrderRoot(t)
			runCLIStandingOrderImport(t, fresh, closedPath, closedDigest, false)
			beforeReplay := cliImportFileList(t, fresh)
			replayPath, replayDigest := closedPath, closedDigest
			if test.snapshot != "" {
				later := bundle
				later.Source.Snapshot = test.snapshot
				replayPath, replayDigest = writeCLIStandingOrderBundle(t, later)
			}
			runCLIStandingOrderImport(t, fresh, replayPath, replayDigest, false)
			if after := cliImportFileList(t, fresh); after != beforeReplay || standingOrderInboxMessages(t, fresh, "synthetic-lead") != 0 {
				t.Fatal("fresh closed replay created a file, conflict, or withdrawal notice")
			}
		})
	}
}

func TestStandingOrderImportResumesMissingNotices(t *testing.T) {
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
	assignments, err := instruction.ImportAssignments(plan)
	if err != nil {
		t.Fatal(err)
	}
	observed := instruction.ImportObservedMaxima(plan)
	if err := displayid.Reserve(root, digest, assignments, observed, importStamp); err != nil {
		t.Fatal(err)
	}
	if err := instruction.CommitImport(root, plan); err != nil {
		t.Fatal(err)
	}
	if err := displayid.ImportBatch(root, digest, assignments, observed); err != nil {
		t.Fatal(err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	if got := standingOrderInboxMessages(t, rootPath, "synthetic-lead"); got != 0 {
		t.Fatal("crash fixture delivered an addition notice")
	}
	runCLIStandingOrderImport(t, rootPath, bundlePath, digest, false)
	if got := standingOrderInboxMessages(t, rootPath, "synthetic-lead"); got != 1 {
		t.Fatalf("resumed addition notices = %d, want 1", got)
	}

	bundle.Source.Snapshot = "source-2"
	bundle.Records[0].State = "withdrawn"
	bundle.Records[0].ClosedAt = "2026-01-02T00:00:00Z"
	closedPath, closedDigest := writeCLIStandingOrderBundle(t, bundle)
	root = reopenCLIImportRoot(t, rootPath)
	closedStamp := importStamp.Add(time.Second)
	closedPlan, err := instruction.PlanImportAt(root, bundle, closedStamp)
	if err != nil {
		t.Fatal(err)
	}
	closedAssignments, err := instruction.ImportAssignments(closedPlan)
	if err != nil {
		t.Fatal(err)
	}
	if err := displayid.Reserve(root, closedDigest, closedAssignments, instruction.ImportObservedMaxima(closedPlan), closedStamp); err != nil {
		t.Fatal(err)
	}
	if err := instruction.CommitImport(root, closedPlan); err != nil {
		t.Fatal(err)
	}
	if err := displayid.ImportBatch(root, closedDigest, closedAssignments, instruction.ImportObservedMaxima(closedPlan)); err != nil {
		t.Fatal(err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	if got := standingOrderInboxMessages(t, rootPath, "synthetic-lead"); got != 1 {
		t.Fatalf("committed withdrawal delivered early = %d, want only the addition", got)
	}
	runCLIStandingOrderImport(t, rootPath, closedPath, closedDigest, false)
	if got := standingOrderInboxMessages(t, rootPath, "synthetic-lead"); got != 2 {
		t.Fatalf("resumed withdrawal notices = %d, want 2 total", got)
	}
	read, err := readStandingOrders(rootPath, "synthetic-lead", "", time.Now(), false)
	if err != nil || len(read.orders) != 0 {
		t.Fatalf("orders after resumed withdrawal = %#v, %v", read.orders, err)
	}
}

func TestStandingOrderImportLateResumeUsesCurrentIDTime(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	rootPath := newCLIStandingOrderRoot(t)
	bundle := syntheticStandingOrderBundle()
	bundle.Records[0].CreatedAt = "2026-01-01T02:00:00+02:00"
	bundlePath, digest := writeCLIStandingOrderBundle(t, bundle)
	root := reopenCLIImportRoot(t, rootPath)
	reservedAt := time.Now().Add(-10 * time.Minute).UTC()
	plan, err := instruction.PlanImportAt(root, bundle, reservedAt)
	if err != nil {
		t.Fatal(err)
	}
	assignments, err := instruction.ImportAssignments(plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := displayid.Reserve(root, digest, assignments, instruction.ImportObservedMaxima(plan), reservedAt); err != nil {
		t.Fatal(err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	// Review finding: a late resume reused an ID older than the incremental cache cutoff.
	if _, err := readStandingOrders(rootPath, "synthetic-lead", "", time.Now(), true); err != nil {
		t.Fatal(err)
	}
	runCLIStandingOrderImport(t, rootPath, bundlePath, digest, false)
	read, err := readStandingOrders(rootPath, "synthetic-lead", "", time.Now(), false)
	if err != nil || len(read.orders) != 1 || read.orders[0].Body != "Keep every diff tested.\n" {
		t.Fatalf("orders after late resume = %#v, %v", read.orders, err)
	}
	entries := mustReadDir(t, fsq.AgentOutboxSent(rootPath, "user"))
	found := false
	for _, entry := range entries {
		stored, err := format.ReadMessageFile(filepath.Join(fsq.AgentOutboxSent(rootPath, "user"), entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if stored.Header.Kind != format.KindDecision {
			continue
		}
		found = true
		idTime, ok := format.IDTime(entry.Name())
		if !ok || !idTime.After(reservedAt.Add(5*time.Minute)) {
			t.Fatalf("resumed ID time = %v, %v; reserved %v", idTime, ok, reservedAt)
		}
		if stored.Header.Created != "2026-01-01T00:00:00Z" {
			t.Fatalf("historical Created = %q", stored.Header.Created)
		}
	}
	if !found {
		t.Fatal("resumed canonical order is missing")
	}
}

func TestStandingOrderImportSuccessorNoticeReferencesPredecessor(t *testing.T) {
	root := newCLIStandingOrderRoot(t)
	bundle := syntheticStandingOrderBundle()
	previous := bundle.Records[0]
	previous.State, previous.SuccessorLegacyID, previous.ClosedAt = "replaced", "S8", "2026-01-02T00:00:00Z"
	successor := bundle.Records[0]
	successor.LegacyID, successor.Number = "S8", 8
	successor.Words = "Keep every diff and its tests."
	bundle.Records = []instruction.ImportRecord{previous, successor}
	queue := reopenCLIImportRoot(t, root)
	defer func() { _ = queue.Close() }()
	plan, err := instruction.PlanImportAt(queue, bundle, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	notices, err := planStandingOrderNotices(root, plan, bundle)
	if err != nil {
		t.Fatal(err)
	}
	for _, notice := range notices {
		if notice.recordIndex == 1 && notice.action == "add" {
			if len(notice.message.Header.Refs) != 1 || notice.message.Header.Refs[0] != plan.Records[0].CanonicalID {
				t.Fatalf("successor notice refs = %#v", notice.message.Header.Refs)
			}
			return
		}
	}
	t.Fatal("successor notice is missing")
}

func TestStandingOrderImportSessionScope(t *testing.T) {
	for _, test := range []struct {
		name      string
		session   string
		delivered bool
	}{
		{name: "delivers only to named session", session: "alpha", delivered: true},
		{name: "missing session writes without notices", session: "missing"},
	} {
		t.Run(test.name, func(t *testing.T) {
			setOptionalEnv(t, envMe, "", false)
			clearInstructionAgentMarkers(t)
			root := newCLIStandingOrderRoot(t)
			sessionRoot := root
			if test.delivered {
				_, stderr := captureOutput(t, func() error {
					return runSession([]string{"create", test.session, "--root", root, "--json"})
				})
				if stderr != "" {
					t.Fatalf("session create stderr = %q", stderr)
				}
				sessionRoot = filepath.Join(root, test.session)
				configureSendTestRoot(t, sessionRoot, "user", "synthetic-alpha")
				if err := fsq.EnsureAgentDirs(sessionRoot, "synthetic-alpha"); err != nil {
					t.Fatal(err)
				}
				writeRulesChangeIdentity(t, sessionRoot, "synthetic-alpha", "lead")
			}
			bundle := syntheticStandingOrderBundle()
			bundle.Records[0].Scope = "session:" + test.session
			bundlePath, digest := writeCLIStandingOrderBundle(t, bundle)
			runCLIStandingOrderImport(t, root, bundlePath, digest, false)
			if got := standingOrderInboxMessages(t, root, "synthetic-lead"); got != 0 {
				t.Fatalf("base notices = %d, want 0", got)
			}
			if test.delivered {
				if got := standingOrderInboxMessages(t, sessionRoot, "synthetic-alpha"); got != 1 {
					t.Fatalf("session notices = %d, want 1", got)
				}
				setOptionalEnv(t, envBaseRoot, root, true)
				read, err := readStandingOrders(sessionRoot, "synthetic-alpha", test.session, time.Now(), false)
				if err != nil || len(read.orders) != 1 || read.orders[0].AudienceSession != test.session {
					t.Fatalf("session SessionStart orders = %#v, %v", read.orders, err)
				}
				setOptionalEnv(t, envBaseRoot, "", false)
				beforeReplay := cliImportFileList(t, root)
				runCLIStandingOrderImport(t, root, bundlePath, digest, false)
				if after := cliImportFileList(t, root); after != beforeReplay || standingOrderInboxMessages(t, sessionRoot, "synthetic-alpha") != 1 {
					t.Fatal("session replay created a file or duplicate notice")
				}
				return
			}
			entries := mustReadDir(t, fsq.AgentOutboxSent(root, "user"))
			if len(entries) != 1 {
				t.Fatalf("missing-session canonical writes = %d, want 1", len(entries))
			}
			message, err := format.ReadMessageFile(filepath.Join(fsq.AgentOutboxSent(root, "user"), entries[0].Name()))
			if err != nil || message.Header.Context["order_audience_session"] != test.session {
				t.Fatalf("missing-session order = %#v, %v", message.Header.Context, err)
			}
		})
	}
}

func TestStandingOrderImportSourceOnlyRecordsAdvanceNumberingWithoutDelivery(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	root := newCLIStandingOrderRoot(t)
	bundle := syntheticStandingOrderBundle()
	bundle.Records[0].Gate = "synthetic.gate"
	project := bundle.Records[0]
	project.LegacyID, project.Number, project.Scope, project.Gate = "S8", 8, "project:example", ""
	bundle.Records = append(bundle.Records, project)
	bundlePath, digest := writeCLIStandingOrderBundle(t, bundle)
	runCLIStandingOrderImport(t, root, bundlePath, digest, false)
	entries, err := os.ReadDir(fsq.AgentOutboxSent(root, "user"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("source-only owner messages = %v, %v", entries, err)
	}
	if got := standingOrderInboxMessages(t, root, "synthetic-lead"); got != 0 {
		t.Fatalf("source-only notices = %d, want 0", got)
	}
	beforeReplay := cliImportFileList(t, root)
	runCLIStandingOrderImport(t, root, bundlePath, digest, false)
	if after := cliImportFileList(t, root); after != beforeReplay {
		t.Fatal("source-only replay changed the root")
	}

	sent := runSendJSONForTest(t, "--root", root, "--me", "user", "--to", "user", "--allow-self",
		"--kind", "decision", "--thread", "standing-orders", "--labels", "standing-order", "--body", "native after skipped IDs", "--json")
	stdout, _, err := runDisplayInstruction(t, "show", "S9", "--root", root, "--json")
	if err != nil {
		t.Fatal(err)
	}
	var show struct {
		Record struct {
			MessageID string `json:"message_id"`
		} `json:"record"`
	}
	if err := json.Unmarshal([]byte(stdout), &show); err != nil || show.Record.MessageID != sent["id"] {
		t.Fatalf("next native standing order = %s, sent %v", stdout, sent["id"])
	}
}

func TestStandingOrderImportDryRunDoesNotRepairNoticeOutbox(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	root := newCLIStandingOrderRoot(t)
	bundle := syntheticStandingOrderBundle()
	bundlePath, digest := writeCLIStandingOrderBundle(t, bundle)
	runCLIStandingOrderImport(t, root, bundlePath, digest, false)
	outbox := fsq.AgentOutboxSent(root, "user")
	var noticePath string
	for _, entry := range mustReadDir(t, outbox) {
		path := filepath.Join(outbox, entry.Name())
		message, err := format.ReadMessageFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if message.Header.Thread == "standing-orders" && message.Header.Kind == format.KindStatus {
			noticePath = path
			break
		}
	}
	if noticePath == "" {
		t.Fatal("imported notice outbox copy is missing")
	}
	var deliveredID string
	for _, message := range rulesChangeInboxMessages(t, root, "synthetic-lead") {
		if message.Header.Thread == "standing-orders" && message.Header.Kind == format.KindStatus {
			deliveredID = message.Header.ID
		}
	}
	if deliveredID == "" {
		t.Fatal("imported notice inbox copy is missing")
	}
	if err := os.Remove(noticePath); err != nil {
		t.Fatal(err)
	}
	// Review finding: a dry run repaired a missing owner-outbox notice copy.
	runCLIStandingOrderImport(t, root, bundlePath, digest, true)
	if _, err := os.Stat(noticePath); !os.IsNotExist(err) {
		t.Fatalf("dry-run restored the owner-outbox notice: %v", err)
	}
	runCLIStandingOrderImport(t, root, bundlePath, digest, false)
	repaired := 0
	for _, entry := range mustReadDir(t, outbox) {
		message, err := format.ReadMessageFile(filepath.Join(outbox, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if message.Header.Thread == "standing-orders" && message.Header.Kind == format.KindStatus {
			repaired++
			// Repair created a second message identity instead of restoring the delivered copy.
			if message.Header.ID != deliveredID {
				t.Fatalf("repaired outbox ID = %q, inbox ID = %q", message.Header.ID, deliveredID)
			}
		}
	}
	if repaired != 1 {
		t.Fatalf("real import repaired %d owner-outbox notices, want 1", repaired)
	}
}

func TestInstructionImportActivatesCurrentStandingOrderWithoutDuplicateReplay(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	root := newCLIStandingOrderRoot(t)
	bundle := syntheticStandingOrderBundle()
	bundlePath, digest := writeCLIStandingOrderBundle(t, bundle)

	ordinaryBefore := runSendJSONForTest(t, "--root", root, "--me", "user", "--to", "synthetic-lead",
		"--kind", "status", "--notify", "passive", "--body", "ordinary before", "--json")
	beforeID, _ := ordinaryBefore["id"].(string)
	if strings.Contains(beforeID, "_import_") {
		t.Fatalf("ordinary send ID changed: %q", beforeID)
	}
	beforeDryRun := cliImportFileList(t, root)
	var dryRun struct {
		Counts  map[string]int `json:"counts"`
		Records []struct {
			Scope        string `json:"scope"`
			Disposition  string `json:"disposition"`
			NoticeCount  int    `json:"notice_count"`
			CanonicalID  string `json:"canonical_id"`
			WithdrawalID string `json:"withdrawal_id"`
		} `json:"records"`
	}
	stdout, stderr := captureOutput(t, func() error {
		return runInstruction([]string{"import", "--root", root, "--from", bundlePath, "--expect-sha256", digest, "--dry-run", "--json"})
	})
	if stderr != "" || json.Unmarshal([]byte(stdout), &dryRun) != nil {
		t.Fatalf("dry-run = %s, stderr %q", stdout, stderr)
	}
	if dryRun.Counts["notices"] != 1 || len(dryRun.Records) != 1 || dryRun.Records[0].Scope != "role:lead" ||
		dryRun.Records[0].Disposition != "active" || dryRun.Records[0].NoticeCount != 1 || dryRun.Records[0].CanonicalID == "" {
		t.Fatalf("dry-run result = %#v", dryRun)
	}
	if after := cliImportFileList(t, root); after != beforeDryRun {
		t.Fatal("dry-run changed the root")
	}

	var runErr error
	_, stderr = captureOutput(t, func() error {
		runErr = runInstruction([]string{"import", "--root", root, "--from", bundlePath, "--expect-sha256", digest, "--json"})
		return runErr
	})
	if runErr != nil {
		t.Fatalf("import: %v, stderr %q", runErr, stderr)
	}
	if got := standingOrderInboxMessages(t, root, "synthetic-lead"); got != 1 {
		t.Fatalf("lead standing notices = %d, want 1", got)
	}
	if got := standingOrderInboxMessages(t, root, "synthetic-coder"); got != 0 {
		t.Fatalf("coder standing notices = %d, want 0", got)
	}
	messages := rulesChangeInboxMessages(t, root, "synthetic-lead")
	var noticeFound bool
	for _, message := range messages {
		if message.Header.Thread != "standing-orders" {
			continue
		}
		noticeFound = true
		if message.Header.Notify != "passive" || message.Header.Priority != "low" || message.Header.Kind != "status" || message.Body != "Keep every diff tested.\n" {
			t.Fatalf("notice = %#v", message)
		}
	}
	if !noticeFound {
		t.Fatal("standing-order notice is missing")
	}
	read, err := readStandingOrders(root, "synthetic-lead", "", time.Now(), false)
	if err != nil || len(read.orders) != 1 || read.orders[0].Body != "Keep every diff tested.\n" {
		t.Fatalf("SessionStart orders = %#v, %v", read.orders, err)
	}

	beforeReplay := cliImportFileList(t, root)
	_, stderr = captureOutput(t, func() error {
		runErr = runInstruction([]string{"import", "--root", root, "--from", bundlePath, "--expect-sha256", digest, "--json"})
		return runErr
	})
	if runErr != nil {
		t.Fatalf("replay: %v, stderr %q", runErr, stderr)
	}
	if after := cliImportFileList(t, root); after != beforeReplay || standingOrderInboxMessages(t, root, "synthetic-lead") != 1 {
		t.Fatal("replay created a file or duplicate notice")
	}
	ordinaryAfter := runSendJSONForTest(t, "--root", root, "--me", "user", "--to", "synthetic-lead",
		"--kind", "status", "--notify", "passive", "--body", "ordinary after", "--json")
	afterID, _ := ordinaryAfter["id"].(string)
	if strings.Contains(afterID, "_import_") || afterID == beforeID {
		t.Fatalf("ordinary IDs after import = before %q, after %q", beforeID, afterID)
	}
}
