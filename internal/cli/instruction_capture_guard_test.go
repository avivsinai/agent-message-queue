package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type ownerProofWriterCase struct {
	path string
	name string
	run  func(*testing.T, string, instructionCLIInput) error
}

func ownerProofWriterCases(replyIDs map[string]string) []ownerProofWriterCase {
	return []ownerProofWriterCase{
		{path: "instruction accept", name: "lifecycle accept", run: func(_ *testing.T, root string, evidence instructionCLIInput) error {
			return runInstruction([]string{"accept", "--root", root, "--me", "user", "--expected", "missing", "--json", evidence.EventID})
		}},
		{path: "instruction configure", name: "instruction configure", run: func(_ *testing.T, root string, _ instructionCLIInput) error {
			return runInstruction([]string{"configure", "--root", root, "--me", "user", "--seat", "lead", "--disable", "--json"})
		}},
		{path: "instruction start-numbering", name: "instruction start-numbering", run: func(_ *testing.T, root string, _ instructionCLIInput) error {
			return runInstruction([]string{"start-numbering", "--root", root, "--me", "user", "--json"})
		}},
		{path: "instruction backfill", name: "instruction backfill", run: func(_ *testing.T, root string, _ instructionCLIInput) error {
			return runInstruction([]string{"backfill", "--root", root, "--me", "user", "--dry-run", "--json"})
		}},
		{path: "instruction import", name: "owner-history import as owner", run: func(_ *testing.T, root string, _ instructionCLIInput) error {
			return runInstruction([]string{"import", "--root", root, "--me", "user", "--from", "missing.json", "--expect-sha256", strings.Repeat("0", 64), "--dry-run", "--json"})
		}},
		{path: "instruction promote", name: "lifecycle promote", run: func(_ *testing.T, root string, evidence instructionCLIInput) error {
			return runInstruction([]string{"promote", "--root", root, "--me", "user", "--json", evidence.EventID})
		}},
		{path: "instruction resolve", name: "lifecycle resolve", run: func(_ *testing.T, root string, evidence instructionCLIInput) error {
			return runInstruction([]string{"resolve", "--root", root, "--me", "user", "--state", "done", "--expected", "missing", "--json", evidence.EventID})
		}},
		{path: "instruction supersede", name: "lifecycle supersede", run: func(_ *testing.T, root string, evidence instructionCLIInput) error {
			return runInstruction([]string{"supersede", "--root", root, "--me", "user", "--expected", "missing", "--body-sha256", instruction.Digest("x"), "--successor", "other", "--json", evidence.EventID})
		}},
		{path: "cleanup", name: "destructive capture cleanup", run: func(_ *testing.T, root string, _ instructionCLIInput) error {
			return runCleanup([]string{"--root", root, "--me", "lead", "--history-max-size", "1B", "--yes", "--json"})
		}},
		{path: "permissions decide", name: "permission decision as owner", run: func(_ *testing.T, _ string, _ instructionCLIInput) error {
			return runPermissionsDecide([]string{"pattern", "block"})
		}},
		{path: "permissions forget", name: "permission forget as owner", run: func(_ *testing.T, _ string, _ instructionCLIInput) error {
			return runPermissionsForget([]string{"pattern"})
		}},
		{path: "permissions reset", name: "permission reset as owner", run: func(_ *testing.T, _ string, _ instructionCLIInput) error {
			return runPermissionsReset(nil)
		}},
		{path: "send", name: "send as owner", run: func(_ *testing.T, root string, _ instructionCLIInput) error {
			return runSend([]string{"--root", root, "--me", "user", "--to", "lead", "--body", "forged owner words"})
		}},
		{path: "reply", name: "reply as owner", run: func(_ *testing.T, root string, _ instructionCLIInput) error {
			return runReply([]string{"--root", root, "--me", "user", "--id", replyIDs[root], "--body", "forged owner answer"})
		}},
		{path: "owner answer", name: "owner answer", run: func(_ *testing.T, root string, _ instructionCLIInput) error {
			return runOwner([]string{"answer", "--root", root, replyIDs[root], "an answer"})
		}},
		{path: "owner follow", name: "owner follow", run: func(_ *testing.T, root string, _ instructionCLIInput) error {
			return runOwner([]string{"follow", "--root", root, "--me", "user", "missing"})
		}},
		{path: "owner unfollow", name: "owner unfollow", run: func(_ *testing.T, root string, _ instructionCLIInput) error {
			return runOwner([]string{"unfollow", "--root", root, "--me", "user", "missing"})
		}},
		{path: "team declare", name: "team declare as owner", run: func(_ *testing.T, root string, _ instructionCLIInput) error {
			return runTeamDeclare([]string{"--root", root, "--me", "user", "--lead", "lead=opus", "collab"})
		}},
		{path: "team new", name: "team new as owner", run: func(_ *testing.T, _ string, _ instructionCLIInput) error {
			// The real create; TestTeamNewAgentSessionPassesOnAPreview covers
			// the preview that an agent session may run.
			return runTeam([]string{"new"})
		}},
		{path: "team defaults", name: "team defaults as owner", run: func(_ *testing.T, _ string, _ instructionCLIInput) error {
			return runTeam([]string{"defaults", "--reset"})
		}},
		{path: "session remove", name: "session remove as owner", run: func(_ *testing.T, root string, _ instructionCLIInput) error {
			return runSessionRemove([]string{"--root", root, "--me", "user", "collab"})
		}},
		{path: "session restore", name: "session restore as owner", run: func(_ *testing.T, root string, _ instructionCLIInput) error {
			return runSessionRestore([]string{"--root", root, "--me", "user", "collab"})
		}},
		{path: "team close", name: "team close as owner", run: func(_ *testing.T, root string, _ instructionCLIInput) error {
			return runTeamClose([]string{"--root", root, "--me", "user", "collab"})
		}},
		{path: "team open", name: "team open as owner", run: func(_ *testing.T, root string, _ instructionCLIInput) error {
			return runTeam([]string{"open", "--root", root, "--me", "user", "collab"})
		}},
		{path: "thread settle", name: "settle as owner", run: func(_ *testing.T, root string, _ instructionCLIInput) error {
			return runThreadSettle([]string{"--root", root, "--me", "user", "--requester", "lead", "--thread", "work/owner-proof", "--older-than", "0", "--reason", "forged withdrawal"})
		}},
		{path: "thread settle", name: "stale settle as owner", run: func(_ *testing.T, root string, _ instructionCLIInput) error {
			return runThreadSettle([]string{"--root", root, "--me", "user", "--stale-resolved", "--json"})
		}},
	}
}

func TestOwnerProofWritersEnforceAMME(t *testing.T) {
	replyIDs := map[string]string{}
	writers := ownerProofWriterCases(replyIDs)
	empty := ""
	coder := "coder"
	spacedLead := " lead"
	owner := "user"
	for _, identity := range []struct {
		name              string
		pin               *string
		marker            string
		managed           bool
		managedRootID     bool
		managedBaseRootID bool
	}{
		{name: "mismatched pin", pin: &coder},
		{name: "set empty pin", pin: &empty},
		{name: "noncanonical pin", pin: &spacedLead},
		{name: "agent session without pin", marker: envClaudeSession},
		{name: "agent session with owner pin", pin: &owner, marker: envClaudeSession},
		{name: "managed session without handle", managed: true},
		{name: "managed seat without harness marker", pin: &owner, marker: sessionguard.ManagedSessionEnv, managed: true},
		{name: "root identity pin without handle", managedRootID: true},
		{name: "base root identity pin without handle", managedBaseRootID: true},
	} {
		t.Run(identity.name, func(t *testing.T) {
			clearInstructionAgentMarkers(t)
			setOptionalEnv(t, envMe, "", identity.pin != nil)
			if identity.pin != nil {
				t.Setenv(envMe, *identity.pin)
			}
			if identity.marker != "" {
				t.Setenv(identity.marker, "agent-session")
			}
			root := t.TempDir()
			for _, name := range []string{envBaseRoot, envRootID, envBaseRootID, envSession} {
				setOptionalEnv(t, name, "", false)
			}
			setOptionalEnv(t, envRoot, root, true)
			if identity.managed {
				t.Setenv(envBaseRoot, root)
				t.Setenv(envSession, "")
			}
			if err := runInit([]string{"--root", root, "--agents", "lead,user,coder"}); err != nil {
				t.Fatal(err)
			}
			enableInstructionCaptureForCLI(t, root)
			evidence := writeInstructionCLICapture(t, root, "owner-proof-cleanup-pin", "preserve owner evidence\n", time.Now().UTC().Add(-8*24*time.Hour))
			original := runSendJSONForTest(t, "--root", root, "--me", "lead", "--to", "user", "--kind", "question", "--body", "Choose", "--json")
			replyIDs[root] = original["id"].(string)
			if identity.managedRootID {
				t.Setenv(envRootID, "root-id")
			}
			if identity.managedBaseRootID {
				t.Setenv(envBaseRootID, "base-root-id")
			}
			for _, writer := range writers {
				t.Run(writer.name, func(t *testing.T) {
					var callErr error
					_, _ = captureOutput(t, func() error {
						callErr = writer.run(t, root, evidence)
						return nil
					})
					if callErr == nil || GetExitCode(callErr) != ExitContextMismatch {
						t.Fatalf("owner-proof write error = %v, want context mismatch", callErr)
					}
					if _, err := os.Stat(filepath.Join(fsq.AgentOutboxSent(root, thread.HumanHandle), evidence.EventID+".md")); err != nil {
						t.Fatalf("refused %s changed owner evidence: %v", writer.name, err)
					}
				})
			}
		})
	}
}

func TestOwnerSendAndReplyAdvanceEvidenceGeneration(t *testing.T) {
	clearInstructionAgentMarkers(t)
	setOptionalEnv(t, envMe, "", false)
	root := t.TempDir()
	if err := runInit([]string{"--root", root, "--agents", "lead,user"}); err != nil {
		t.Fatal(err)
	}
	runSendJSONForTest(t, "--root", root, "--me", "user", "--to", "lead", "--body", "owner decision", "--json")
	question := runSendJSONForTest(t, "--root", root, "--me", "lead", "--to", "user", "--kind", "question", "--body", "Choose", "--json")
	runSendJSONForTest(t, "--root", root, "--me", "lead", "--to", "user", "--body", "ordinary agent message", "--json")
	if err := runReply([]string{"--root", root, "--me", "user", "--id", question["id"].(string), "--body", "owner answer"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "agents", "user", ".instruction-capture-generation"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(data)); got != "2 2" {
		t.Fatalf("owner write generation = %q, want two writes and two plan changes", got)
	}
}

func TestAgentReferenceToCaptureAdvancesEvidenceGeneration(t *testing.T) {
	clearInstructionAgentMarkers(t)
	setOptionalEnv(t, envMe, "", false)
	root := t.TempDir()
	if err := runInit([]string{"--root", root, "--agents", "lead,user"}); err != nil {
		t.Fatal(err)
	}
	enableInstructionCaptureForCLI(t, root)
	evidence := writeInstructionCLICapture(t, root, "agent-reference-target", "preserve this owner decision\n", time.Now().UTC())
	generationPath := filepath.Join(root, "agents", "user", ".instruction-capture-generation")
	readPlan := func() int {
		t.Helper()
		data, err := os.ReadFile(generationPath)
		if err != nil {
			t.Fatal(err)
		}
		fields := strings.Fields(string(data))
		if len(fields) != 2 {
			t.Fatalf("generation = %q", data)
		}
		plan, err := strconv.Atoi(fields[1])
		if err != nil {
			t.Fatal(err)
		}
		return plan
	}
	before := readPlan()
	runSendJSONForTest(t, "--root", root, "--me", "lead", "--to", "user", "--refs", evidence.EventID, "--body", "completed against the owner instruction", "--json")
	if after := readPlan(); after != before+1 {
		t.Fatalf("agent evidence reference plan = %d, want %d", after, before+1)
	}
	before = readPlan()
	runSendJSONForTest(t, "--root", root, "--me", "lead", "--to", "user", "--body", "ordinary agent update", "--json")
	if after := readPlan(); after != before {
		t.Fatalf("agent delivery without evidence refs took the evidence lock: plan %d -> %d", before, after)
	}
	for _, tc := range []struct{ id, name string }{
		{id: "staged-only-ref", name: ".amq-capture-" + instruction.Digest("staged-only-ref")[:16] + "-0123456789abcdef.md"},
		{id: "parked-only-ref", name: ".amq-prune-parked-only-ref.md.conflict-0123456789abcdef"},
	} {
		if err := os.WriteFile(filepath.Join(fsq.AgentOutboxSent(root, thread.HumanHandle), tc.name), []byte("hidden evidence"), 0o600); err != nil {
			t.Fatal(err)
		}
		before = readPlan()
		runSendJSONForTest(t, "--root", root, "--me", "lead", "--to", "user", "--refs", tc.id, "--body", "reference to hidden owner evidence", "--json")
		if after := readPlan(); after != before+1 {
			t.Fatalf("%s did not advance the plan: %d -> %d", tc.id, before, after)
		}
	}
}

func TestOwnerSendAdvancesTargetSessionEvidenceGeneration(t *testing.T) {
	clearInstructionAgentMarkers(t)
	setOptionalEnv(t, envMe, "", false)
	base := t.TempDir()
	if err := runInit([]string{"--root", base, "--agents", "user"}); err != nil {
		t.Fatal(err)
	}
	create := func(name string) sessionCreateResult {
		t.Helper()
		output, err := captureEnvStdout(t, func() error {
			return runSessionCreate([]string{"--root", base, "--json", name})
		})
		if err != nil {
			t.Fatal(err)
		}
		var result sessionCreateResult
		if err := json.Unmarshal([]byte(output), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	target := create("target")
	source := create("source")
	enableInstructionCaptureForCLI(t, target.Path)
	evidence := writeInstructionCLICapture(t, target.Path, "cross-session-owner-reference", "preserve target evidence\n", time.Now().UTC())
	generationPath := filepath.Join(target.Path, "agents", "user", ".instruction-capture-generation")
	readPlan := func() int {
		t.Helper()
		data, err := os.ReadFile(generationPath)
		if err != nil {
			t.Fatal(err)
		}
		fields := strings.Fields(string(data))
		if len(fields) != 2 {
			t.Fatalf("generation = %q", data)
		}
		plan, err := strconv.Atoi(fields[1])
		if err != nil {
			t.Fatal(err)
		}
		return plan
	}
	before := readPlan()
	runSendJSONForTest(t, "--root", base, "--from-session", source.Name, "--me", "user", "--to", "user", "--session", target.Name,
		"--refs", evidence.EventID, "--body", "owner reference to target evidence", "--json")
	if after := readPlan(); after != before+1 {
		t.Fatalf("target evidence plan = %d, want %d", after, before+1)
	}
}

func TestOwnerSendTakesLocksInOneOrder(t *testing.T) {
	clearInstructionAgentMarkers(t)
	setOptionalEnv(t, envMe, "", false)
	base := t.TempDir()
	if err := runInit([]string{"--root", base, "--agents", "user"}); err != nil {
		t.Fatal(err)
	}
	create := func(name string) sessionCreateResult {
		t.Helper()
		output, err := captureEnvStdout(t, func() error {
			return runSessionCreate([]string{"--root", base, "--json", name})
		})
		if err != nil {
			t.Fatal(err)
		}
		var result sessionCreateResult
		if err := json.Unmarshal([]byte(output), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	alpha := create("alpha")
	beta := create("beta")
	for _, root := range []string{alpha.Path, beta.Path} {
		enableInstructionCaptureForCLI(t, root)
	}
	alphaEvidence := writeInstructionCLICapture(t, alpha.Path, "lock-order-alpha", "alpha evidence\n", time.Now().UTC())
	betaEvidence := writeInstructionCLICapture(t, beta.Path, "lock-order-beta", "beta evidence\n", time.Now().UTC())
	plan := func(root string) string {
		data, err := os.ReadFile(filepath.Join(root, "agents", "user", ".instruction-capture-generation"))
		if os.IsNotExist(err) {
			return "none"
		}
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(data))
	}
	sourceAdvanced := func(source, target sessionCreateResult, evidenceID string) bool {
		t.Helper()
		held, err := os.OpenFile(filepath.Join(target.Path, "agents", "user", ".instruction-capture.lock"), os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = held.Close() }()
		if ok, err := lock.TryLock(held); err != nil || !ok {
			t.Fatalf("hold target lock: %v %v", ok, err)
		}
		before := plan(source.Path)
		_, sendErr := captureEnvStdout(t, func() error {
			return runSend([]string{"--root", base, "--from-session", source.Name, "--me", "user", "--to", "user", "--session", target.Name,
				"--refs", evidenceID, "--body", "owner reference across sessions", "--json"})
		})
		if sendErr == nil || !strings.Contains(sendErr.Error(), "busy") {
			t.Fatalf("send while the target lock is held: %v", sendErr)
		}
		return plan(source.Path) != before
	}
	betaFirst := sourceAdvanced(beta, alpha, alphaEvidence.EventID)
	alphaFirst := sourceAdvanced(alpha, beta, betaEvidence.EventID)
	if betaFirst == alphaFirst {
		t.Fatalf("lock order changed between directions: beta first=%t, alpha first=%t", betaFirst, alphaFirst)
	}
}

func TestOwnerSendSameRootEvidenceLockDoesNotDeadlock(t *testing.T) {
	clearInstructionAgentMarkers(t)
	setOptionalEnv(t, envMe, "", false)
	root := t.TempDir()
	if err := runInit([]string{"--root", root, "--agents", "user"}); err != nil {
		t.Fatal(err)
	}
	enableInstructionCaptureForCLI(t, root)
	evidence := writeInstructionCLICapture(t, root, "same-root-owner-reference", "preserve same-root evidence\n", time.Now().UTC())
	done := make(chan error, 1)
	go func() {
		done <- runSend([]string{"--root", root, "--me", "user", "--to", "user", "--allow-self", "--refs", evidence.EventID,
			"--body", "same-root owner reference", "--json"})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("same-root owner send deadlocked on the evidence lock")
	}
}

func TestHandoffUserNoticeAdvancesEvidenceGeneration(t *testing.T) {
	clearInstructionAgentMarkers(t)
	setOptionalEnv(t, envMe, "", false)
	root := t.TempDir()
	if err := runInit([]string{"--root", root, "--agents", "lead,user,bob,carol"}); err != nil {
		t.Fatal(err)
	}
	enableInstructionCaptureForCLI(t, root)
	evidence := writeInstructionCLICapture(t, root, "handoff-reference-target", "preserve the handoff evidence\n", time.Now().UTC())
	generationPath := filepath.Join(root, "agents", "user", ".instruction-capture-generation")
	readPlan := func() int {
		t.Helper()
		data, err := os.ReadFile(generationPath)
		if err != nil {
			t.Fatal(err)
		}
		fields := strings.Fields(string(data))
		if len(fields) != 2 {
			t.Fatalf("generation = %q", data)
		}
		plan, err := strconv.Atoi(fields[1])
		if err != nil {
			t.Fatal(err)
		}
		return plan
	}
	request := runSendJSONForTest(t, "--root", root, "--me", "user", "--to", "bob", "--kind", "todo", "--refs", evidence.EventID, "--body", "review against the owner evidence", "--json")
	before := readPlan()
	if _, err := runHandoffAs(t, root, "bob", request["id"].(string), "carol", "--json"); err != nil {
		t.Fatal(err)
	}
	if after := readPlan(); after != before+1 {
		t.Fatalf("user handoff notice plan = %d, want %d", after, before+1)
	}
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	delivery, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = delivery.Close() }()
	first := outgoingMessage{recipients: []string{thread.HumanHandle}, deliveryFS: delivery, refs: []string{evidence.EventID}}
	second := outgoingMessage{recipients: []string{thread.HumanHandle}, deliveryFS: delivery, refs: []string{evidence.EventID}}
	before = readPlan()
	if err := deliverHandoffWithOwnerReferenceLock(first, second, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if after := readPlan(); after != before+1 {
		t.Fatalf("two user legs took %d plan changes, want one", after-before)
	}
}

func TestSettleUserDecisionAdvancesEvidenceGeneration(t *testing.T) {
	clearInstructionAgentMarkers(t)
	setOptionalEnv(t, envMe, "", false)
	root := t.TempDir()
	if err := runInit([]string{"--root", root, "--agents", "lead,user,bob"}); err != nil {
		t.Fatal(err)
	}
	enableInstructionCaptureForCLI(t, root)
	evidence := writeInstructionCLICapture(t, root, "settle-reference-target", "preserve the settlement evidence\n", time.Now().UTC())
	runSendJSONForTest(t, "--root", root, "--me", "bob", "--to", "user", "--kind", "todo", "--refs", evidence.EventID, "--body", "settle against the owner evidence", "--json")
	generationPath := filepath.Join(root, "agents", "user", ".instruction-capture-generation")
	readPlan := func() int {
		t.Helper()
		data, err := os.ReadFile(generationPath)
		if err != nil {
			t.Fatal(err)
		}
		fields := strings.Fields(string(data))
		if len(fields) != 2 {
			t.Fatalf("generation = %q", data)
		}
		plan, err := strconv.Atoi(fields[1])
		if err != nil {
			t.Fatal(err)
		}
		return plan
	}
	before := readPlan()
	if err := runThreadSettle([]string{"--root", root, "--me", "bob", "--thread", "p2p/bob__user", "--older-than", "0"}); err != nil {
		t.Fatal(err)
	}
	if after := readPlan(); after != before+1 {
		t.Fatalf("user settlement decision plan = %d, want %d", after, before+1)
	}
}

func TestOwnerProofWritersEnforceAMRoot(t *testing.T) {
	input := instruction.TerminalInput{Harness: "pi", NativeSession: "session-1", Seat: "lead",
		TargetID: "pi:lead", Instance: "instance-1", EventID: "owner-proof-root-pin",
		Interactive: true, Words: "must not cross the pinned root", ObservedAt: time.Now().UTC()}
	for _, tc := range []struct {
		name string
		pin  string
		run  func(string) error
	}{
		{name: "promote", pin: "lead", run: func(root string) error {
			return runInstruction([]string{"promote", "--root", root, "--me", "lead", "--json", input.EventID})
		}},
		{name: "configure", pin: "user", run: func(root string) error {
			return runInstruction([]string{"configure", "--root", root, "--me", "user", "--seat", "lead", "--disable", "--json"})
		}},
		{name: "send as owner", pin: "user", run: func(root string) error {
			return runSend([]string{"--root", root, "--me", "user", "--to", "lead", "--body", "forged owner words"})
		}},
		{name: "cleanup", pin: "user", run: func(root string) error {
			return runCleanup([]string{"--root", root, "--history-max-size", "1B", "--yes", "--json"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearInstructionAgentMarkers(t)
			root, other := t.TempDir(), t.TempDir()
			setOptionalEnv(t, envRoot, root, true)
			for _, path := range []string{root, other} {
				if err := runInit([]string{"--root", path, "--agents", "lead,user"}); err != nil {
					t.Fatal(err)
				}
			}
			enableInstructionCaptureForCLI(t, root)
			writeInstructionCLICapture(t, root, input.EventID, "preserve owner evidence\n", time.Now().UTC().Add(-8*24*time.Hour))
			t.Setenv(envRoot, other)
			t.Setenv(envMe, tc.pin)
			var callErr error
			_, _ = captureOutput(t, func() error {
				callErr = tc.run(root)
				return nil
			})
			if callErr == nil || GetExitCode(callErr) != ExitContextMismatch {
				t.Fatalf("AM_ROOT bypass error = %v, want context mismatch", callErr)
			}
			if _, err := os.Stat(filepath.Join(fsq.AgentOutboxSent(root, thread.HumanHandle), input.EventID+".md")); err != nil {
				t.Fatalf("refused %s changed owner evidence: %v", tc.name, err)
			}
		})
	}
}

func TestOwnerProofInstructionSessionCannotWidenAMRoot(t *testing.T) {
	for _, marker := range []string{"", sessionguard.PiSessionEnv} {
		for _, operation := range []string{"promote", "resolve", "configure"} {
			t.Run(marker+"/"+operation, func(t *testing.T) {
				clearInstructionAgentMarkers(t)
				for _, name := range []string{envRoot, envBaseRoot, envRootID, envBaseRootID, envSession} {
					setOptionalEnv(t, name, "", false)
				}
				base := t.TempDir()
				alpha, beta := filepath.Join(base, "alpha"), filepath.Join(base, "beta")
				for _, root := range []string{alpha, beta} {
					if err := runInit([]string{"--root", root, "--agents", "lead,user"}); err != nil {
						t.Fatal(err)
					}
				}
				evidence := writeInstructionCLICapture(t, beta, "session-pin-"+operation, "preserve beta evidence\n", time.Now().UTC())
				setOptionalEnv(t, envMe, "user", true)
				expected := "missing"
				if operation == "resolve" {
					stdout, _ := captureOutput(t, func() error {
						return runInstruction([]string{"promote", "--root", beta, "--me", "user", "--json", evidence.EventID})
					})
					var promoted instructionCLIResult
					if err := json.Unmarshal([]byte(stdout), &promoted); err != nil || promoted.Lifecycle.CurrentID == "" {
						t.Fatalf("setup promotion = %q, %v", stdout, err)
					}
					expected = promoted.Lifecycle.CurrentID
				}
				t.Setenv(envRoot, alpha)
				t.Setenv(envBaseRoot, base)
				t.Setenv(envSession, "alpha")
				rootID, baseRootID := treeIdentityTokens(alpha, base)
				t.Setenv(envRootID, rootID)
				t.Setenv(envBaseRootID, baseRootID)
				if marker != "" {
					t.Setenv(marker, "managed-native-session")
				}
				before, _ := filepath.Glob(filepath.Join(fsq.AgentOutboxSent(beta, thread.HumanHandle), "*.md"))
				var callErr error
				_, _ = captureOutput(t, func() error {
					switch operation {
					case "promote":
						callErr = runInstruction([]string{"promote", "--me", "user", "--session", "beta", "--json", evidence.EventID})
					case "resolve":
						callErr = runInstruction([]string{"resolve", "--me", "user", "--session", "beta", "--state", "done", "--expected", expected, "--json", evidence.EventID})
					case "configure":
						callErr = runInstruction([]string{"configure", "--me", "user", "--session", "beta", "--seat", "lead", "--disable", "--json"})
					}
					return nil
				})
				if callErr == nil || GetExitCode(callErr) != ExitContextMismatch {
					t.Fatalf("routed owner-proof write error = %v, want context mismatch", callErr)
				}
				after, _ := filepath.Glob(filepath.Join(fsq.AgentOutboxSent(beta, thread.HumanHandle), "*.md"))
				if len(after) != len(before) {
					t.Fatalf("refused %s added beta evidence: before=%d after=%d", operation, len(before), len(after))
				}
				settings := filepath.Join(beta, "agents", "lead", "extensions", "instructions", "capture.json")
				if _, err := os.Stat(settings); !os.IsNotExist(err) {
					t.Fatalf("refused %s wrote beta capture settings: %v", operation, err)
				}
			})
		}
	}
}

func TestOwnerProofBaseRootMaySelectDirectSession(t *testing.T) {
	clearInstructionAgentMarkers(t)
	for _, name := range []string{envBaseRoot, envRootID, envBaseRootID, envSession} {
		setOptionalEnv(t, name, "", false)
	}
	base := t.TempDir()
	child := filepath.Join(base, "owner")
	for _, root := range []string{base, child, filepath.Join(base, "alpha")} {
		if err := runInit([]string{"--root", root, "--agents", "lead,user"}); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(envRoot, base)
	for _, actor := range []string{"user", "lead", ""} {
		setOptionalEnv(t, envMe, actor, actor != "")
		commandActor := actor
		if commandActor == "" {
			commandActor = "user"
		}
		if err := guardOwnerProofWrite(child, commandActor); err != nil {
			t.Fatalf("%q could not select a direct child of its base: %v", actor, err)
		}
	}
	t.Setenv(envMe, "lead")
	t.Setenv(envRoot, filepath.Join(base, "alpha"))
	if err := guardOwnerProofWrite(child, "lead"); err == nil || GetExitCode(err) != ExitContextMismatch {
		t.Fatalf("lead widened its session root to a sibling: %v", err)
	}
}

func TestCleanupRefusesMatchingNonOwnerPin(t *testing.T) {
	t.Setenv(envMe, "coder")
	clearInstructionAgentMarkers(t)
	root := t.TempDir()
	setOptionalEnv(t, envRoot, root, true)
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	enableInstructionCaptureForCLI(t, root)
	evidence := writeInstructionCLICapture(t, root, "owner-proof-cleanup-nonowner", "preserve owner evidence\n", time.Now().UTC().Add(-8*24*time.Hour))
	err := runCleanup([]string{"--root", root, "--history-max-size", "1B", "--yes", "--json"})
	if err == nil || GetExitCode(err) != ExitContextMismatch {
		t.Fatalf("matching non-owner cleanup error = %v, want context mismatch", err)
	}
	if _, err := os.Stat(filepath.Join(fsq.AgentOutboxSent(root, thread.HumanHandle), evidence.EventID+".md")); err != nil {
		t.Fatalf("non-owner cleanup changed owner evidence: %v", err)
	}
}

func TestLifecycleRejectsMalformedAMME(t *testing.T) {
	t.Setenv("AM_ME", "coder/")
	clearInstructionAgentMarkers(t)
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	evidence := writeInstructionCLICapture(t, root, "owner-proof-malformed-pin", "preserve owner evidence\n", time.Now().UTC())
	err := runInstruction([]string{"promote", "--root", root, "--json", evidence.EventID})
	if err == nil || GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "invalid handle") {
		t.Fatalf("malformed non-owner AM_ME error = %v (exit %d), want handle validation", err, GetExitCode(err))
	}
	if _, err := os.Stat(filepath.Join(fsq.AgentOutboxSent(root, thread.HumanHandle), evidence.EventID+".md")); err != nil {
		t.Fatalf("malformed AM_ME changed owner evidence: %v", err)
	}
}
