package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestNativeInstructionReceiverGuardRails(t *testing.T) {
	// A removed stub or harness-identity guard must fail this live-record test.
	t.Setenv("AM_ME", "")
	clearInstructionAgentMarkers(t)
	path := t.TempDir()
	if err := fsq.EnsureRootDirs(path); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(path, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	if err := instruction.WriteCaptureConfig(root, instruction.CaptureConfig{
		Schema: instruction.CaptureSchema, Enabled: true, Seat: "lead", RootNamespace: path,
		Harness: "pi", NativeSession: "session-1", TargetID: "pi:lead", Instance: "instance-1",
		MaxRecords: instruction.DefaultMaxRecords, MaxAgeSeconds: int64(instruction.DefaultMaxAge / time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		me     string
		pin    string
		stubID string
		reason string
	}{
		{name: "granted stub", me: "lead", stubID: "granted-1", reason: "amq_granted_stub"},
		{name: "harness identity mismatch", me: "coder"},
		{name: "AM_ME cannot be widened by --me", me: "lead", pin: "coder"},
		{name: "malformed AM_ME", me: "lead", pin: "coder/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AM_ME", tc.pin)
			input := instruction.TerminalInput{Harness: "pi", NativeSession: "session-1", Seat: "lead",
				TargetID: "pi:lead", Instance: "instance-1", EventID: "native-guard-event",
				Interactive: true, Words: "todo: must not be attributed to the owner", ObservedAt: time.Now().UTC()}
			wire := struct {
				instruction.TerminalInput
				StubID string `json:"stub_id,omitempty"`
			}{TerminalInput: input, StubID: tc.stubID}
			data, err := json.Marshal(wire)
			if err != nil {
				t.Fatal(err)
			}
			args := []string{"--root", path, "--me", tc.me}
			if tc.reason != "" {
				stdout, _ := captureOutput(t, func() error {
					return runNativeInstructionCapture(args, bytes.NewReader(data))
				})
				var result instruction.CaptureResult
				if err := json.Unmarshal([]byte(stdout), &result); err != nil || result.Captured || result.Reason != tc.reason {
					t.Fatalf("result = %#v, error = %v", result, err)
				}
			} else {
				var callErr error
				_, _ = captureOutput(t, func() error {
					callErr = runNativeInstructionCapture(args, bytes.NewReader(data))
					return nil
				})
				if callErr == nil || GetExitCode(callErr) != ExitContextMismatch {
					t.Fatalf("identity mismatch error = %v", callErr)
				}
			}
			if _, err := instruction.Lookup(root, root.Base(), input.EventID); !errors.Is(err, instruction.ErrNotFound) {
				t.Fatalf("guard wrote owner evidence: %v", err)
			}
		})
	}
}

type ownerProofWriterCase struct {
	path string
	name string
	run  func(*testing.T, string, instructionCLIInput) error
}

func ownerProofWriterCases(replyIDs map[string]string, data []byte) []ownerProofWriterCase {
	lifecycleActor := func() string {
		if os.Getenv(envMe) == thread.HumanHandle {
			return thread.HumanHandle
		}
		return "lead"
	}
	return []ownerProofWriterCase{
		{path: "__instruction-capture", name: "instruction capture", run: func(t *testing.T, root string, _ instructionCLIInput) error {
			return runNativeInstructionCapture([]string{"--root", root, "--me", "lead"}, bytes.NewReader(data))
		}},
		{path: "instruction configure", name: "instruction configure", run: func(_ *testing.T, root string, _ instructionCLIInput) error {
			return runInstruction([]string{"configure", "--root", root, "--me", "user", "--seat", "lead", "--disable", "--json"})
		}},
		{path: "instruction promote", name: "lifecycle promote", run: func(_ *testing.T, root string, evidence instructionCLIInput) error {
			return runInstruction([]string{"promote", "--root", root, "--me", lifecycleActor(), "--json", evidence.EventID})
		}},
		{path: "instruction resolve", name: "lifecycle resolve", run: func(_ *testing.T, root string, evidence instructionCLIInput) error {
			return runInstruction([]string{"resolve", "--root", root, "--me", lifecycleActor(), "--state", "done", "--expected", "missing", "--json", evidence.EventID})
		}},
		{path: "instruction supersede", name: "lifecycle supersede", run: func(_ *testing.T, root string, evidence instructionCLIInput) error {
			return runInstruction([]string{"supersede", "--root", root, "--me", "user", "--expected", "missing", "--body-sha256", instruction.Digest("x"), "--successor", "other", "--json", evidence.EventID})
		}},
		{path: "cleanup", name: "destructive capture cleanup", run: func(_ *testing.T, root string, _ instructionCLIInput) error {
			return runCleanup([]string{"--root", root, "--me", "lead", "--history-max-size", "1B", "--yes", "--json"})
		}},
		{path: "send", name: "send as owner", run: func(_ *testing.T, root string, _ instructionCLIInput) error {
			return runSend([]string{"--root", root, "--me", "user", "--to", "lead", "--body", "forged owner words"})
		}},
		{path: "reply", name: "reply as owner", run: func(_ *testing.T, root string, _ instructionCLIInput) error {
			return runReply([]string{"--root", root, "--me", "user", "--id", replyIDs[root], "--body", "forged owner answer"})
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
	input := instruction.TerminalInput{Harness: "pi", NativeSession: "session-1", Seat: "lead",
		TargetID: "pi:lead", Instance: "instance-1", EventID: "owner-proof-native-pin",
		Interactive: true, Words: "must not cross the pinned identity", ObservedAt: time.Now().UTC()}
	data, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	replyIDs := map[string]string{}
	writers := ownerProofWriterCases(replyIDs, data)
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
		for _, writer := range writers {
			t.Run(identity.name+"/"+writer.name, func(t *testing.T) {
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
	data, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		pin  string
		run  func(string) error
	}{
		{name: "capture", pin: "lead", run: func(root string) error {
			return runNativeInstructionCapture([]string{"--root", root, "--me", "lead"}, bytes.NewReader(data))
		}},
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
				setOptionalEnv(t, envMe, "lead", true)
				expected := "missing"
				if operation == "resolve" {
					stdout, _ := captureOutput(t, func() error {
						return runInstruction([]string{"promote", "--root", beta, "--me", "lead", "--json", evidence.EventID})
					})
					var promoted instructionCLIResult
					if err := json.Unmarshal([]byte(stdout), &promoted); err != nil || promoted.Lifecycle.CurrentID == "" {
						t.Fatalf("setup promotion = %q, %v", stdout, err)
					}
					expected = promoted.Lifecycle.CurrentID
				}
				if operation == "configure" {
					setOptionalEnv(t, envMe, "user", true)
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
						callErr = runInstruction([]string{"promote", "--me", "lead", "--session", "beta", "--json", evidence.EventID})
					case "resolve":
						callErr = runInstruction([]string{"resolve", "--me", "lead", "--session", "beta", "--state", "done", "--expected", expected, "--json", evidence.EventID})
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
	if err == nil || GetExitCode(err) != ExitContextMismatch {
		t.Fatalf("malformed AM_ME error = %v, want context mismatch", err)
	}
	if _, err := os.Stat(filepath.Join(fsq.AgentOutboxSent(root, thread.HumanHandle), evidence.EventID+".md")); err != nil {
		t.Fatalf("malformed AM_ME changed owner evidence: %v", err)
	}
}
