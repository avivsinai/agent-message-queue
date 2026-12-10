package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/notificationattempt"
)

type traceResultJSON struct {
	Root      string                  `json:"root"`
	Schema    string                  `json:"schema"`
	MessageID string                  `json:"message_id"`
	Status    string                  `json:"status"`
	Legs      map[string]traceLegJSON `json:"legs"`
}

func TestTraceJoinsWrittenAndIndeterminateNotificationAttempts(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
		t.Fatal(err)
	}
	writeTraceNotificationJournal(t, root, "codex",
		notificationattempt.Record{
			Schema:     notificationattempt.SchemaVersion,
			AttemptID:  "attempt-written",
			Phase:      notificationattempt.PhasePrepared,
			MessageIDs: []string{"msg-notification"},
			Agent:      "codex",
			Mode:       "raw",
			RecordedAt: "2026-09-01T08:00:00Z",
		},
		notificationattempt.Record{
			Schema:     notificationattempt.SchemaVersion,
			AttemptID:  "attempt-written",
			Phase:      notificationattempt.PhaseResult,
			MessageIDs: []string{"msg-notification"},
			Agent:      "codex",
			Mode:       "raw",
			RecordedAt: "2026-09-01T08:00:01Z",
			Outcome:    notificationattempt.OutcomeWritten,
			Detail:     "terminal bytes accepted",
		},
		notificationattempt.Record{
			Schema:     notificationattempt.SchemaVersion,
			AttemptID:  "attempt-indeterminate",
			Phase:      notificationattempt.PhasePrepared,
			MessageIDs: []string{"msg-notification"},
			Agent:      "codex",
			Mode:       "external",
			RecordedAt: "2026-09-01T08:00:02Z",
		},
	)

	result, _ := collectTrace(root, "msg-notification")
	leg := result.Legs["notification"]
	if leg.Status != "evidence" || leg.State != traceNotificationRecordPresent || len(leg.Evidence) != 2 {
		t.Fatalf("notification leg = %+v", leg)
	}
	states := map[string]bool{}
	for _, evidence := range leg.Evidence {
		states[evidence.State] = true
		if evidence.Authority != "notification_attempt" || evidence.Notification == nil {
			t.Fatalf("notification evidence = %+v", evidence)
		}
		if strings.Contains(evidence.Limitation, "seen") && evidence.State == notificationattempt.StateIndeterminate {
			t.Fatalf("indeterminate limitation should explain missing result: %+v", evidence)
		}
	}
	if !states[notificationattempt.OutcomeWritten] || !states[notificationattempt.StateIndeterminate] {
		t.Fatalf("notification states = %v", states)
	}
	// Notification-only evidence does not make the message found (audit 2026-11-10).
	if result.Status != "not_found" {
		t.Fatalf("status = %q, want not_found for notification-only evidence", result.Status)
	}
}

type traceLegJSON struct {
	Status   string            `json:"status"`
	State    string            `json:"state"`
	Evidence []json.RawMessage `json:"evidence"`
	Detail   string            `json:"detail"`
	NextStep string            `json:"next_step"`
}

func TestTraceCommandEntryPointJoinsCurrentEvidence(t *testing.T) {
	root := t.TempDir()
	for _, agent := range []string{"alice", "bob"} {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			t.Fatalf("EnsureAgentDirs(%s): %v", agent, err)
		}
	}
	configureSendTestRoot(t, root, "alice", "bob")

	sent := runSendJSONForTest(t,
		"--root", root,
		"--me", "alice",
		"--to", "bob",
		"--subject", "trace target",
		"--body", "please trace this",
		"--json",
	)
	messageID, _ := sent["id"].(string)
	if messageID == "" {
		t.Fatalf("send result has no id: %#v", sent)
	}
	if _, _, err := captureEnvOutput(t, func() error {
		return runReply([]string{
			"--root", root,
			"--me", "bob",
			"--id", messageID,
			"--body", "reply evidence",
			"--json",
		})
	}); err != nil {
		t.Fatalf("runReply: %v", err)
	}

	if _, err := deliverToInboxForTest(t, root, "alice", messageID+".md", []byte("malformed trace fixture")); err != nil {
		t.Fatalf("deliver malformed message: %v", err)
	}
	drainCmd := exec.Command(os.Args[0], "drain", "--me", "alice", "--root", root, "--json")
	drainCmd.Env = append(os.Environ(), cliHelperEnv+"=1", "AMQ_NO_UPDATE_CHECK=1")
	if output, err := drainCmd.CombinedOutput(); err != nil {
		t.Fatalf("drain malformed message: %v\noutput: %s", err, output)
	}

	cmd := exec.Command(os.Args[0], "trace", messageID, "--root", root, "--json")
	cmd.Env = append(os.Environ(), cliHelperEnv+"=1", "AMQ_NO_UPDATE_CHECK=1")
	stdout, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			t.Fatalf("trace command failed: %v\nstderr: %s", err, exitErr.Stderr)
		}
		t.Fatalf("trace command failed: %v", err)
	}

	var result traceResultJSON
	if err := json.Unmarshal(stdout, &result); err != nil {
		t.Fatalf("unmarshal trace JSON: %v\nstdout: %s", err, stdout)
	}
	if result.Schema != "amq/trace/v1" || result.MessageID != messageID || result.Status != "found" {
		t.Fatalf("trace identity/status = %#v", result)
	}
	for _, name := range []string{"message", "route", "delivery", "dlq", "receipts", "thread"} {
		leg := result.Legs[name]
		if leg.Status != "evidence" || len(leg.Evidence) == 0 {
			t.Fatalf("%s leg = %#v", name, leg)
		}
	}
	deliveryEvidence := decodeTraceEvidence(t, result.Legs["delivery"].Evidence[0])
	if deliveryEvidence["authority"] == "" || deliveryEvidence["durability"] != "no_evidence" {
		t.Fatalf("delivery evidence contract = %#v", deliveryEvidence)
	}
	dlqEvidence := decodeTraceEvidence(t, result.Legs["dlq"].Evidence[0])
	dlq, _ := dlqEvidence["dlq"].(map[string]any)
	if dlq["original_id"] != messageID {
		t.Fatalf("dlq evidence contract = %#v", dlqEvidence)
	}
	receiptEvidence := decodeTraceEvidence(t, result.Legs["receipts"].Evidence[0])
	receiptRecord, _ := receiptEvidence["receipt"].(map[string]any)
	if receiptRecord["msg_id"] != messageID || receiptRecord["stage"] == "" {
		t.Fatalf("receipt evidence contract = %#v", receiptEvidence)
	}
	threadEvidence := decodeTraceEvidence(t, result.Legs["thread"].Evidence[0])
	relation, _ := threadEvidence["relation"].(map[string]any)
	if relation["message_id"] == "" || relation["relation"] == "" {
		t.Fatalf("thread evidence contract = %#v", threadEvidence)
	}
	notification := result.Legs["notification"]
	if notification.Status != "no_evidence" || notification.NextStep == "" {
		t.Fatalf("notification leg = %#v", notification)
	}
	if notification.State != traceNotificationLedgerAbsent || notification.Detail != "no notification attempt ledger file was found" {
		t.Fatalf("notification absent state = %#v", notification)
	}

	textOutput, _ := captureOutput(t, func() error {
		return runTrace([]string{messageID, "--root", root})
	})
	for _, want := range []string{"parse_error", "dlq by alice", "references_target", "durability no_evidence"} {
		if !strings.Contains(textOutput, want) {
			t.Fatalf("trace text missing %q:\n%s", want, textOutput)
		}
	}
}

// A delivered message in a different queue used to look lost in this queue.
func TestTraceMissingMessageReportsSearchScope(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "agents"), 0o700); err != nil {
		t.Fatal(err)
	}

	other := t.TempDir()
	configureSendTestRoot(t, other, "alice", "bob")
	sent := runSendJSONForTest(t, "--root", other, "--me", "alice", "--to", "bob", "--body", "message in a different queue", "--json")
	id := sent["id"].(string)
	stdout, _ := captureOutput(t, func() error {
		err := runTrace([]string{id, "--root", root, "--json"})
		if err == nil || GetExitCode(err) != ExitNotFound {
			t.Fatalf("trace missing error = %v, exit = %d", err, GetExitCode(err))
		}
		return nil
	})

	var result traceResultJSON
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("unmarshal trace JSON: %v\nstdout: %s", err, stdout)
	}
	if result.Status != "not_found" {
		t.Fatalf("status = %q, want not_found", result.Status)
	}
	text, _ := captureOutput(t, func() error {
		if err := runTrace([]string{id, "--root", root}); GetExitCode(err) != ExitNotFound {
			t.Fatalf("text trace error = %v, want not found", err)
		}
		return nil
	})
	if result.Root != root || !strings.Contains(text, strconv.Quote(root)) {
		t.Errorf("missing searched root %q: JSON root %q, text %s", root, result.Root, text)
	}
	for _, hint := range []string{"--root", "amq route explain", "--project"} {
		if !strings.Contains(text, hint) || !strings.Contains(result.Legs["message"].NextStep, hint) {
			t.Errorf("missing %q in text or JSON recovery guidance", hint)
		}
	}
	for name, leg := range result.Legs {
		if leg.Status != "no_evidence" {
			t.Fatalf("%s status = %q, want no_evidence", name, leg.Status)
		}
		if leg.NextStep == "" {
			t.Fatalf("%s no_evidence leg has no next_step", name)
		}
	}
}

func TestTraceDoesNotFollowAgentsSymlinkOutsidePinnedRoot(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	for _, agent := range []string{"alice", "bob"} {
		if err := fsq.EnsureAgentDirs(outside, agent); err != nil {
			t.Fatalf("EnsureAgentDirs(%s): %v", agent, err)
		}
	}
	configureSendTestRoot(t, outside, "alice", "bob")
	sent := runSendJSONForTest(t,
		"--root", outside,
		"--me", "alice",
		"--to", "bob",
		"--body", "must stay outside",
		"--json",
	)
	messageID, _ := sent["id"].(string)
	if err := os.Symlink(filepath.Join(outside, "agents"), filepath.Join(root, "agents")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	result, _ := collectTrace(root, messageID)
	if result.Status != "not_found" {
		t.Fatalf("status = %q, want not_found", result.Status)
	}
	message := result.Legs["message"]
	if message.Status != "error" || len(message.Evidence) != 0 || message.NextStep == "" {
		t.Fatalf("message leg followed outside root or hid error: %#v", message)
	}
}

func decodeTraceEvidence(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var evidence map[string]any
	if err := json.Unmarshal(raw, &evidence); err != nil {
		t.Fatalf("unmarshal trace evidence: %v\nraw: %s", err, raw)
	}
	return evidence
}

func writeTraceNotificationJournal(t testing.TB, root, agent string, records ...notificationattempt.Record) {
	t.Helper()
	writeTraceNotificationJournalNamed(t, root, agent, notificationattempt.LogFilename, records...)
}

func writeTraceNotificationJournalNamed(t testing.TB, root, agent, filename string, records ...notificationattempt.Record) {
	t.Helper()
	var data []byte
	for _, record := range records {
		line, err := json.Marshal(record)
		if err != nil {
			t.Fatalf("marshal notification attempt record: %v", err)
		}
		data = append(data, line...)
		data = append(data, '\n')
	}
	deliveryRoot := openDeliveryRootForCLITest(t, root)
	if _, err := deliveryRoot.WriteFileAtomic(
		filepath.Join("agents", agent, "receipts"),
		filename,
		data,
		0o600,
	); err != nil {
		t.Fatalf("write notification attempt journal: %v", err)
	}
}

// trace takes its message id after the flags too (audit 2026-11-10).
func TestTraceAcceptsMessageIDAfterFlags(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	stdout, _ := captureOutput(t, func() error {
		if err := runTrace([]string{"--root", root, "--json", "missing-message"}); GetExitCode(err) != ExitNotFound {
			t.Fatalf("trace error = %v, exit = %d, want not found", err, GetExitCode(err))
		}
		return nil
	})
	var result traceResultJSON
	if err := json.Unmarshal([]byte(stdout), &result); err != nil || result.Status != "not_found" {
		t.Fatalf("trace JSON = %s (%v), want status not_found", stdout, err)
	}
}

func TestTraceGateFindingsPreserveCopyAndReference(t *testing.T) {
	const target = "2026-01-02T10-00-00.000Z_pid100_11111111"
	const older = "2026-01-01T09-00-00.000Z_pid100_22222222"
	writeHeader := func(t *testing.T, root, agent, filename, id string) {
		t.Helper()
		data, err := (format.Message{Header: format.Header{
			Schema: format.CurrentSchema, ID: id, From: "bob", To: []string{"alice"},
			Thread: "task/gate", Created: "2026-01-01T10:00:00Z", Refs: []string{older},
		}}).Marshal()
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(fsq.AgentOutboxSent(root, agent), filename)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	base := func(t *testing.T) string {
		t.Helper()
		root := t.TempDir()
		for _, agent := range []string{"alice", "bob"} {
			if err := fsq.EnsureAgentDirs(root, agent); err != nil {
				t.Fatal(err)
			}
		}
		return root
	}
	t.Run("corrupt target copy remains evidence", func(t *testing.T) {
		// Gate finding on a3616230: an early target cache suppressed late errors.
		root := base(t)
		writeHeader(t, root, "alice", target+".md", target)
		path := filepath.Join(fsq.AgentInboxCur(root, "bob"), target+".md")
		if err := os.WriteFile(path, []byte("not a message"), 0o600); err != nil {
			t.Fatal(err)
		}
		result, _ := collectTrace(root, target)
		if result.Status != "partial" {
			t.Fatalf("status = %s, want partial", result.Status)
		}
		if result.Legs["message"].Status != "error" || result.Legs["delivery"].Status != "evidence" {
			t.Fatalf("malformed target evidence is missing: %+v", result.Legs)
		}
	})
	t.Run("custom target preserves its older reference", func(t *testing.T) {
		// Gate finding on a3616230: direct refs were absent behind a custom name.
		root := base(t)
		writeHeader(t, root, "alice", "custom.md", target)
		writeHeader(t, root, "bob", older+".md", older)
		result, _ := collectTrace(root, target)
		var found bool
		for _, ev := range result.Legs["thread"].Evidence {
			if ev.Relation != nil && ev.Relation.MessageID == older && ev.Relation.Relation == "referenced_by_target" {
				found = true
			}
		}
		if !found {
			t.Fatalf("reference disappeared: %+v", result.Legs["thread"])
		}
	})
}
