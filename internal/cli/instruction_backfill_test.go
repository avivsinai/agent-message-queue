package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/displayid"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type backfillCLIResult struct {
	Schema          string `json:"schema"`
	DryRun          bool   `json:"dry_run"`
	PlanSHA256      string `json:"plan_sha256"`
	StartsNumbering bool   `json:"starts_numbering"`
	Kinds           map[string]struct {
		ExistingImported int    `json:"existing_imported"`
		ExistingNative   int    `json:"existing_native"`
		Backfill         int    `json:"backfill"`
		First            string `json:"first"`
		Last             string `json:"last"`
		NextAfter        uint64 `json:"next_after"`
	} `json:"kinds"`
	Assignments []struct {
		Created string `json:"created"`
		Root    string `json:"root"`
		ID      string `json:"id"`
		Kind    string `json:"kind"`
		Alias   string `json:"alias"`
	} `json:"assignments"`
	Skipped []struct {
		Root   string `json:"root"`
		ID     string `json:"id"`
		Reason string `json:"reason"`
	} `json:"skipped"`
}

func runBackfillCLI(t *testing.T, root string, args ...string) backfillCLIResult {
	t.Helper()
	command := append([]string{"backfill", "--root", root, "--json"}, args...)
	stdout, stderr, err := runDisplayInstruction(t, command...)
	if err != nil {
		t.Fatalf("backfill: %v, stderr = %q", err, stderr)
	}
	var result backfillCLIResult
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("backfill JSON = %q: %v", stdout, err)
	}
	return result
}

func assertBackfillShow(t *testing.T, root, alias, wantID string) {
	t.Helper()
	stdout, stderr, err := runDisplayInstruction(t, "show", alias, "--root", root, "--json")
	if err != nil {
		t.Fatalf("show %s: %v, stderr = %q", alias, err, stderr)
	}
	var show struct {
		Record struct {
			MessageID     string `json:"message_id"`
			DisplayNumber string `json:"display_number"`
		} `json:"record"`
	}
	if err := json.Unmarshal([]byte(stdout), &show); err != nil || show.Record.MessageID != wantID || show.Record.DisplayNumber != alias {
		t.Fatalf("show %s = %s, %v", alias, stdout, err)
	}
}

// Review finding: a root with native records could not start numbering.
func TestInstructionBackfillStartsNativeNumbering(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	root := initializedSendMailboxRoot(t, "user")
	send := func(kind, body string, labels ...string) string {
		args := []string{"--root", root, "--me", "user", "--to", "user", "--allow-self", "--kind", kind, "--body", body, "--json"}
		if len(labels) > 0 {
			args = append(args, "--labels", labels[0])
		}
		return runSendJSONForTest(t, args...)["id"].(string)
	}
	first := send("todo", "first native instruction")
	second := send("decision", "native standing order", "standing-order")
	third := send("decision", "plain native decision")

	preview := runBackfillCLI(t, root, "--dry-run")
	if !preview.DryRun || !preview.StartsNumbering || preview.PlanSHA256 == "" {
		t.Fatalf("preview = %#v", preview)
	}
	if preview.Kinds["owner_record"].Backfill != 2 || preview.Kinds["standing_order"].Backfill != 1 || len(preview.Assignments) != 3 {
		t.Fatalf("preview counts = %#v", preview.Kinds)
	}
	if _, err := os.Stat(filepath.Join(root, displayid.SidecarPath)); !os.IsNotExist(err) {
		t.Fatalf("dry-run created sidecar: %v", err)
	}
	committed := runBackfillCLI(t, root, "--confirm", preview.PlanSHA256)
	if committed.DryRun || len(committed.Assignments) != 3 {
		t.Fatalf("commit = %#v", committed)
	}
	aliases := map[string]string{}
	for _, assignment := range committed.Assignments {
		aliases[assignment.ID] = assignment.Alias
	}
	if aliases[first] != fmt.Sprintf("OR-%04d", 1) || aliases[second] != "S1" || aliases[third] != fmt.Sprintf("OR-%04d", 2) {
		t.Fatalf("aliases = %#v", aliases)
	}
	for id, alias := range aliases {
		assertBackfillShow(t, root, alias, id)
	}

	before, err := os.ReadFile(filepath.Join(root, displayid.SidecarPath))
	if err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Stat(filepath.Join(root, displayid.SidecarPath))
	if err != nil {
		t.Fatal(err)
	}
	_, staleStderr, staleErr := runDisplayInstruction(t, "backfill", "--root", root, "--confirm", preview.PlanSHA256, "--json")
	if GetExitCode(staleErr) != ExitActionRequired || !strings.Contains(staleErr.Error(), "plan_changed") {
		t.Fatalf("stale confirm error = %v, stderr = %q", staleErr, staleStderr)
	}
	afterStale, err := os.ReadFile(filepath.Join(root, displayid.SidecarPath))
	if err != nil || string(afterStale) != string(before) {
		t.Fatalf("stale confirm rewrote sidecar: %v", err)
	}
	rerun := runBackfillCLI(t, root, "--dry-run")
	if len(rerun.Assignments) != 0 || rerun.Kinds["owner_record"].Backfill != 0 {
		t.Fatalf("rerun preview = %#v", rerun)
	}
	runBackfillCLI(t, root, "--confirm", rerun.PlanSHA256)
	afterRerun, err := os.ReadFile(filepath.Join(root, displayid.SidecarPath))
	if err != nil || string(afterRerun) != string(before) {
		t.Fatalf("no-op rerun rewrote sidecar: %v", err)
	}
	afterInfo, err := os.Stat(filepath.Join(root, displayid.SidecarPath))
	if err != nil || !os.SameFile(beforeInfo, afterInfo) {
		t.Fatalf("no-op rerun replaced sidecar: %v", err)
	}
	fourth := send("todo", "native after backfill")
	assertBackfillShow(t, root, fmt.Sprintf("OR-%04d", 3), fourth)
	stdout, stderr, err := runDisplayInstruction(t, "start-numbering", "--root", root, "--json")
	if err != nil {
		t.Fatalf("start after backfill: %v, stderr = %q", err, stderr)
	}
	var started struct {
		Started bool `json:"started"`
	}
	if err := json.Unmarshal([]byte(stdout), &started); err != nil || started.Started {
		t.Fatalf("start after backfill = %s, %v", stdout, err)
	}
	after, err := os.ReadFile(filepath.Join(root, displayid.SidecarPath))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) == string(before) {
		t.Fatal("new native allocation did not advance the sidecar")
	}
}

// Review finding: a malformed --confirm reached root access.
func TestInstructionBackfillRejectsMalformedConfirm(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	root := filepath.Join(t.TempDir(), "missing-root")
	_, stderr, err := runDisplayInstruction(t, "backfill", "--root", root, "--confirm", "nope", "--json")
	if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "64 hexadecimal") {
		t.Fatalf("malformed confirm = %v, stderr = %q", err, stderr)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("malformed confirm touched root: %v", err)
	}
}

// Review finding: the confirmation digest did not cover the assignment list.
func TestInstructionBackfillConfirmRejectsAddedRecord(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	root := initializedSendMailboxRoot(t, "user")
	send := func(body string) {
		runSendJSONForTest(t, "--root", root, "--me", "user", "--to", "user", "--allow-self", "--kind", "todo", "--body", body, "--json")
	}
	send("first native instruction")
	preview := runBackfillCLI(t, root, "--dry-run")
	send("added after preview")
	_, stderr, err := runDisplayInstruction(t, "backfill", "--root", root, "--confirm", preview.PlanSHA256, "--json")
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "plan_changed") {
		t.Fatalf("added-record confirmation = %v, stderr = %q", err, stderr)
	}
	if _, err := os.Lstat(filepath.Join(root, displayid.SidecarPath)); !os.IsNotExist(err) {
		t.Fatalf("rejected confirmation created sidecar: %v", err)
	}
}

// Review finding: imported and native records lacked an explicit mixed-root order.
func TestInstructionBackfillAppendsAfterImportedHistory(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	root := initializedSendMailboxRoot(t, "user")
	first := runSendJSONForTest(t, "--root", root, "--me", "user", "--to", "user", "--allow-self", "--kind", "todo", "--body", "native one", "--json")["id"].(string)
	second := runSendJSONForTest(t, "--root", root, "--me", "user", "--to", "user", "--allow-self", "--kind", "todo", "--body", "native two", "--json")["id"].(string)
	bundle, digest := writeCLIImportBundle(t)
	stdout, stderr, err := runDisplayInstruction(t, "import", "--root", root, "--from", bundle, "--expect-sha256", digest, "--json")
	if err != nil {
		t.Fatalf("import: %v, stdout = %q, stderr = %q", err, stdout, stderr)
	}
	preview := runBackfillCLI(t, root, "--dry-run")
	summary := preview.Kinds["owner_record"]
	if summary.ExistingImported != 1 || summary.Backfill != 2 || summary.First != fmt.Sprintf("OR-%04d", 9002) || summary.Last != fmt.Sprintf("OR-%04d", 9003) {
		t.Fatalf("mixed preview = %#v", summary)
	}
	committed := runBackfillCLI(t, root, "--confirm", preview.PlanSHA256)
	aliases := map[string]string{}
	for _, assignment := range committed.Assignments {
		aliases[assignment.ID] = assignment.Alias
	}
	assertBackfillShow(t, root, aliases[first], first)
	assertBackfillShow(t, root, aliases[second], second)
	if aliases[first] != fmt.Sprintf("OR-%04d", 9002) || aliases[second] != fmt.Sprintf("OR-%04d", 9003) {
		t.Fatalf("mixed aliases = %#v", aliases)
	}
}

// Review finding: a promoted capture lost its original owner-record kind.
func TestInstructionBackfillPromotedCaptureStaysOwnerRecord(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	root := initializedSendMailboxRoot(t, "user", "lead")
	_, stderr, err := runDisplayInstruction(t, "configure", "--root", root, "--seat", "lead", "--harness", "pi",
		"--native-session", "sess-backfill", "--target-id", "pi:lead", "--instance", "inst-backfill",
		"--max-records", "2", "--max-age", "168h", "--enable", "--json")
	if err != nil {
		t.Fatalf("configure capture: %v, stderr = %q", err, stderr)
	}
	pinned := reopenCLIImportRoot(t, root)
	input := instruction.TerminalInput{Harness: "pi", Seat: "lead", NativeSession: "sess-backfill",
		TargetID: "pi:lead", Instance: "inst-backfill", EventID: "backfill-promoted-capture",
		Interactive: true, ObservedAt: time.Now().UTC(), Words: "standing owner words\n"}
	captured, err := instruction.CaptureTerminal(pinned, input)
	if err != nil || !captured.Captured {
		t.Fatalf("capture = %#v, %v", captured, err)
	}
	stdout, stderr, err := runDisplayInstruction(t, "promote", "--root", root, "--me", "user", "--kind", "standing-order", "--assignee", "user", "--json", input.EventID)
	if err != nil {
		t.Fatalf("promote: %v, stdout = %q, stderr = %q", err, stdout, stderr)
	}
	preview := runBackfillCLI(t, root, "--dry-run")
	if len(preview.Assignments) != 1 || preview.Assignments[0].Kind != string(displayid.KindOwnerRecord) || preview.Assignments[0].Alias != fmt.Sprintf("OR-%04d", 1) {
		t.Fatalf("capture preview = %#v", preview)
	}
	runBackfillCLI(t, root, "--confirm", preview.PlanSHA256)
	assertBackfillShow(t, root, fmt.Sprintf("OR-%04d", 1), input.EventID)
}

// Review finding: damaged lifecycle evidence blocked numbering a valid record.
func TestInstructionBackfillSkipsDamagedHistory(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	root := initializedSendMailboxRoot(t, "user", "lead")
	nativeID := runSendJSONForTest(t, "--root", root, "--me", "user", "--to", "user", "--allow-self", "--kind", "todo", "--body", "valid native instruction", "--json")["id"].(string)
	action := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: "bad-action",
		From: "lead", To: []string{thread.HumanHandle}, Thread: instruction.CaptureThread,
		Kind: format.KindEvent, Priority: format.PriorityLow, Notify: format.NotifyPassive,
		Created: "2026-01-02T03:05:05Z", Refs: []string{"missing-record"},
		Context: map[string]any{instruction.LifecycleContext: map[string]any{
			"schema": instruction.LifecycleSchema, "operation": instruction.ActionResolve, "actor": "lead",
			"channel": instruction.ChannelAgentSession, "instruction_id": "missing-record", "state": instruction.StateDone,
		}}}}
	data, err := action.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		filepath.Join(fsq.AgentInboxNew(root, thread.HumanHandle), action.Header.ID+".md"),
		filepath.Join(fsq.AgentOutboxSent(root, "lead"), action.Header.ID+".md"),
	} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	lifecycleFailure := action
	lifecycleFailure.Header.ID = "bad-lifecycle"
	lifecycleFailure.Header.Refs = []string{nativeID}
	lifecycleFailure.Header.Context = map[string]any{instruction.LifecycleContext: map[string]any{
		"schema": instruction.LifecycleSchema, "operation": "invalid", "actor": "lead",
		"channel": instruction.ChannelAgentSession, "instruction_id": nativeID,
	}}
	data, err = lifecycleFailure.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		filepath.Join(fsq.AgentInboxNew(root, thread.HumanHandle), lifecycleFailure.Header.ID+".md"),
		filepath.Join(fsq.AgentOutboxSent(root, "lead"), lifecycleFailure.Header.ID+".md"),
	} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mismatched := action
	mismatched.Header.ID = "mismatched-action"
	mismatched.Header.Refs = []string{nativeID}
	mismatched.Header.Context = map[string]any{instruction.LifecycleContext: map[string]any{
		"schema": instruction.LifecycleSchema, "operation": instruction.ActionResolve, "actor": "lead",
		"channel": instruction.ChannelAgentSession, "instruction_id": nativeID, "state": instruction.StateDone,
	}}
	mismatched.Body = "inbox copy\n"
	data, err = mismatched.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentInboxNew(root, thread.HumanHandle), mismatched.Header.ID+".md"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	mismatched.Body = "outbox copy differs\n"
	data, err = mismatched.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentOutboxSent(root, "lead"), mismatched.Header.ID+".md"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	assertLifecycleDamage := func() {
		t.Helper()
		_, _, err := runDisplayInstruction(t, "show", "--root", root, "--me", "user", "--id", nativeID, "--json")
		if err == nil || !strings.Contains(err.Error(), "sender outbox differs for mismatched-action") {
			t.Fatalf("show lifecycle damage = %v", err)
		}
	}
	assertLifecycleDamage()
	if err := os.Mkdir(filepath.Join(root, "Bad Session"), 0o700); err != nil {
		t.Fatal(err)
	}
	preview := runBackfillCLI(t, root, "--dry-run")
	if len(preview.Assignments) != 1 || preview.Assignments[0].ID != nativeID {
		t.Fatalf("valid assignments = %#v", preview.Assignments)
	}
	foundMissing := false
	for _, skipped := range preview.Skipped {
		if skipped.Root == "base" && skipped.ID == "missing-record" && skipped.Reason != "" {
			foundMissing = true
		}
		if skipped.ID == nativeID {
			t.Fatalf("valid record with damaged lifecycle was skipped: %#v", skipped)
		}
		if skipped.Root == "session/Bad Session" {
			t.Fatalf("session without an owner outbox was reported: %#v", skipped)
		}
	}
	if !foundMissing {
		t.Fatalf("skipped evidence = %#v", preview.Skipped)
	}
	runBackfillCLI(t, root, "--confirm", preview.PlanSHA256)
	assertLifecycleDamage()
	index, err := displayid.Load(reopenCLIImportRoot(t, root))
	if err != nil {
		t.Fatal(err)
	}
	if alias, found := index.Lookup(displayid.KindOwnerRecord, displayid.Target{Root: "base", ID: nativeID}); !found || alias != fmt.Sprintf("OR-%04d", 1) {
		t.Fatalf("native record alias = %q, found=%v", alias, found)
	}
}
