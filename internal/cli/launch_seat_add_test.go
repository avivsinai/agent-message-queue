//go:build darwin || linux

package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

type seatAddPromptReader struct {
	mutate func()
	done   bool
}

func (r *seatAddPromptReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, os.ErrClosed
	}
	r.done = true
	if r.mutate != nil {
		r.mutate()
	}
	return copy(p, "y\n"), nil
}

func writeSeatAddReviewerRole(t *testing.T, project string) {
	t.Helper()
	dir := filepath.Join(project, ".amq", "roles")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	role := []byte(`{"schema":1,"adapter":"claude","command":["claude"],"resume_policy":"resume"}`)
	if err := os.WriteFile(filepath.Join(dir, "reviewer.json"), role, 0o600); err != nil {
		t.Fatal(err)
	}
}

func prepareSeatAddCLI(t *testing.T) (string, string) {
	t.Helper()
	project, _ := launchCLIFixture(t, "collab")
	backend := &rebootFixtureBackend{inspect: launch.InspectPresent}
	launchBackends = func() map[string]launch.Backend {
		return map[string]launch.Backend{launch.LauncherTMux: backend}
	}
	prepareRebootSession(t, project, "collab", "current")
	sessionRoot := filepath.Join(project, defaultCoopRoot, "collab")
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Skip("no process identity on this platform")
	}
	// The program of an added seat is this test, so AMQ must be another file.
	amq := filepath.Join(t.TempDir(), "amq")
	if err := os.WriteFile(amq, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	launchAMQPath = func() string { return amq }
	reportSeatAddProgram(t, backend, sessionRoot, func(ticket *launch.ExecutionTicket) { confirmExecTicket(ticket, holder) })
	configPath := filepath.Join(sessionRoot, "meta", "config.json")
	if _, err := os.Stat(configPath); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(configPath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(configPath, []byte(`{"version":1,"agents":["claude"]}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return project, filepath.Join(project, setupConfigPath)
}

// reportSeatAddProgram makes each added seat report through its ticket.
func reportSeatAddProgram(t *testing.T, backend *rebootFixtureBackend, sessionRoot string, edit func(*launch.ExecutionTicket)) {
	t.Helper()
	var children sync.WaitGroup
	t.Cleanup(children.Wait)
	backend.afterCreate = func(r launch.CreateRequest) {
		for _, agent := range r.Plan.Agents {
			children.Go(func() {
				identity, err := fsq.SnapshotDeliveryRoot(sessionRoot)
				if err != nil {
					t.Error(err)
					return
				}
				root, err := fsq.OpenDeliveryRoot(sessionRoot, identity)
				if err != nil {
					t.Error(err)
					return
				}
				defer func() { _ = root.Close() }()
				if err := editTicketAfterLeaseRelease(root, agent.Handle, agent.LaunchNonce, edit); err != nil {
					t.Errorf("report of %s: %v", agent.Handle, err)
				}
			})
		}
	}
}

// Review finding of PR 2979: seat add said "Added" with exit 0 although the
// program of the new seat did not run.
func TestLaunchSeatAddReportsProgramThatDoesNotRun(t *testing.T) {
	project, declaration := prepareSeatAddCLI(t)
	backend := launchBackends()[launch.LauncherTMux].(*rebootFixtureBackend)
	reportSeatAddProgram(t, backend, filepath.Join(project, defaultCoopRoot, "collab"), func(ticket *launch.ExecutionTicket) {
		ticket.State, ticket.Reason = launch.ExecutionSpawnAttempted, "spawn_failed"
	})
	launchIsTerminal = func() bool { return true }
	launchInput = func() *bufio.Reader { return bufio.NewReader(strings.NewReader("y\n")) }
	stdout, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"seat", "add", "--session", "collab", "--handle", "worker", "--adapter", "claude"})
	})
	if GetExitCode(err) != ExitActionRequired || strings.Contains(stdout, "Added worker") {
		t.Fatalf("seat add = %v, want exit 6 without success text\n%s", err, stdout)
	}
	for _, want := range []string{"Declaration written: yes.", "execution_unconfirmed", "Detail: pane tmux:v1:pane:%2 reported that the provider could not execute", "worker stays declared in .amq/launch.json"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("output does not contain %q\n%s", want, stdout)
		}
	}
	// Review finding: the text named a second seat add, which cannot start it.
	if strings.Contains(stdout, "Retry: ") {
		t.Errorf("output names a command although no end is proved\n%s", stdout)
	}
	if data, readErr := os.ReadFile(declaration); readErr != nil || !strings.Contains(string(data), `"worker"`) {
		t.Errorf("declaration lost the seat: %s, %v", data, readErr)
	}
}

// Review finding: seat add on a declared seat with a dead pane gave the command
// only inside the remedy text, followed by a full stop.
func TestSeatAddGivesRestartOfDeclaredSeatAsRetryCommand(t *testing.T) {
	launched := launch.ReconcileResult{
		Outcome: launch.OutcomeActionRequired, AggregateCode: ExitActionRequired, Remedy: "correct the cause; then run replace worker",
		Restart: &launch.SeatRestart{Advice: "correct the cause; then", Command: "replace worker", Handles: []string{"worker"}},
	}
	for _, test := range []struct {
		handle, remedy string
		otherEnded     bool
	}{
		{handle: "worker", remedy: "worker stays declared in .amq/launch.json and keeps its mailbox; correct the cause; then run the retry command"},
		// Finding agent-message-queue-ty7i: the end of worker refused an exact add
		// of a living seat, and a new seat was called declared.
		{handle: "lead", remedy: "another seat ended; correct the cause; then run the retry command and add lead again", otherEnded: true},
	} {
		result := newLaunchSeatAddResult(launchSeatAddOptions{handle: test.handle})
		result.applyLaunchOutcome(launched)
		if result.RetryCommand != "replace worker" || result.Remedy != test.remedy {
			t.Errorf("result for %s = %+v", test.handle, result)
		}
		if got := seatAddOtherSeatEnded(launched, test.handle); got != test.otherEnded {
			t.Errorf("another seat ended for %s = %t, want %t", test.handle, got, test.otherEnded)
		}
	}
	// Review finding: the added seat runs, and only the kept worker ended.
	launched.Outcome = launch.OutcomeCreated
	launched.Agents = []launch.AgentReconcileResult{{Handle: "worker", Code: ExitActionRequired}, {Handle: "lead"}}
	result := newLaunchSeatAddResult(launchSeatAddOptions{handle: "lead"})
	result.applyLaunchOutcome(launched)
	if result.ExitCode != 0 || result.Remedy != "" || result.RetryCommand != "" {
		t.Errorf("result of the added seat = %+v", result)
	}
}

// Review finding: seat add said "Added" with exit 0 for a provider that this
// machine cannot start, although it wrote no declaration and opened no pane.
func TestLaunchSeatAddRefusesProviderThatCannotStart(t *testing.T) {
	_, declaration := prepareSeatAddCLI(t)
	before, err := os.ReadFile(declaration)
	if err != nil {
		t.Fatal(err)
	}
	adapters := launchAdapters
	launchAdapters = func(cfg launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
		known, err := adapters(cfg)
		return map[string]launch.HarnessAdapter{"claude": known["claude"], "codex": launchFixtureAdapter{name: "codex", reason: "version_probe_failed"}}, err
	}
	t.Cleanup(func() { launchAdapters = adapters })
	result, err := executeLaunchSeatAdd(launchSeatAddOptions{session: "collab", handle: "worker", adapter: "codex"})
	if err != nil || result.ExitCode != ExitActionRequired || result.Reason != "version_probe_failed" || result.DeclarationWritten {
		t.Fatalf("seat add = %+v, %v", result, err)
	}
	if after, err := os.ReadFile(declaration); err != nil || !bytes.Equal(after, before) {
		t.Errorf("declaration changed: %s, %v", after, err)
	}
}

// an empty aggregate reason must fall back to the failed seat's reason.
func TestSeatAddLaunchOutcomeFallsBackToPerSeatReason(t *testing.T) {
	result := newLaunchSeatAddResult(launchSeatAddOptions{})
	result.applyLaunchOutcome(launch.ReconcileResult{
		AggregateCode: ExitActionRequired,
		Agents: []launch.AgentReconcileResult{{
			Handle: "worker", Code: ExitActionRequired, Reason: "seat_join_refused", DebugDetail: "backend detail",
		}},
	})
	if result.Reason != "seat_join_refused" || result.Remedy == "" || result.Detail != "backend detail" || result.ExitCode != ExitActionRequired || !result.ActionRequired {
		t.Fatalf("result = %+v", result)
	}
}

// unsafe models must fail before trust and declaration writes.
func TestLaunchSeatAddUnsafeModelRefusedBeforePrompt(t *testing.T) {
	for _, tc := range []struct{ adapter, model string }{{"claude", "--dangerously-skip-permissions"}, {"pi", "-a"}} {
		t.Run(tc.adapter, func(t *testing.T) {
			_, declaration := prepareSeatAddCLI(t)
			before, err := os.ReadFile(declaration)
			if err != nil {
				t.Fatal(err)
			}
			promptReads := 0
			prompt := &seatAddPromptReader{}
			prompt.mutate = func() { promptReads++ }
			launchIsTerminal = func() bool { return true }
			launchInput = func() *bufio.Reader { return bufio.NewReader(prompt) }
			result, runErr := executeLaunchSeatAdd(launchSeatAddOptions{session: "collab", handle: "worker", adapter: tc.adapter, model: tc.model})
			after, readErr := os.ReadFile(declaration)
			if GetExitCode(runErr) != ExitUsage || result.DeclarationWritten || promptReads != 0 || readErr != nil || string(after) != string(before) {
				t.Fatalf("result = %+v, error=%v, prompt reads=%d", result, runErr, promptReads)
			}
		})
	}
}

// adapter input must reject provider arguments and unknown executables before trust.
func TestLaunchSeatAddUnsafeAdapterRefusedBeforePrompt(t *testing.T) {
	for _, adapter := range []string{"claude --dangerously-skip-permissions", "not-a-provider"} {
		t.Run(adapter, func(t *testing.T) {
			_, declaration := prepareSeatAddCLI(t)
			before, err := os.ReadFile(declaration)
			if err != nil {
				t.Fatal(err)
			}
			promptReads := 0
			prompt := &seatAddPromptReader{}
			prompt.mutate = func() { promptReads++ }
			launchIsTerminal = func() bool { return true }
			launchInput = func() *bufio.Reader { return bufio.NewReader(prompt) }
			result, runErr := executeLaunchSeatAdd(launchSeatAddOptions{session: "collab", handle: "worker", adapter: adapter})
			after, readErr := os.ReadFile(declaration)
			if GetExitCode(runErr) != ExitUsage || result.DeclarationWritten || promptReads != 0 || readErr != nil || string(after) != string(before) {
				t.Fatalf("result = %+v, error=%v, prompt reads=%d", result, runErr, promptReads)
			}
		})
	}
}

// non-interactive trust refusal must leave state untouched.
func TestLaunchSeatAddNonInteractiveTrustWritesNothing(t *testing.T) {
	project, declaration := prepareSeatAddCLI(t)
	launchIsTerminal = func() bool { return true }
	before, err := os.ReadFile(declaration)
	if err != nil {
		t.Fatal(err)
	}
	stdout, _, runErr := captureEnvOutput(t, func() error {
		return runLaunch([]string{"seat", "add", "--session", "collab", "--handle", "worker", "--adapter", "claude", "--json"})
	})
	if GetExitCode(runErr) != ExitActionRequired {
		t.Fatalf("error = %v (%d), output=%s", runErr, GetExitCode(runErr), stdout)
	}
	var result struct {
		Reason  string `json:"reason"`
		Remedy  string `json:"remedy"`
		Written bool   `json:"declaration_written"`
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("decode %s: %v", stdout, err)
	}
	if result.Reason != "untrusted_config_digest" || result.Written || !bytes.Contains([]byte(result.Remedy), []byte("launch API")) {
		t.Fatalf("result = %+v", result)
	}
	after, err := os.ReadFile(declaration)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("non-interactive trust refusal changed the declaration")
	}
	if _, err := os.Stat(filepath.Join(project, defaultCoopRoot, "collab", "agents", "worker")); !os.IsNotExist(err) {
		t.Fatalf("trust refusal provisioned worker mailbox: %v", err)
	}
}

// non-terminal and declined trust prompts must not write or record trust.
func TestLaunchSeatAddNonTerminalAndDeclinedPromptWriteNothing(t *testing.T) {
	for _, tc := range []struct {
		name     string
		terminal bool
		answer   string
	}{
		{name: "non terminal", answer: "y\n"},
		{name: "declined", terminal: true, answer: "n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project, declaration := prepareSeatAddCLI(t)
			launchIsTerminal = func() bool { return tc.terminal }
			launchInput = func() *bufio.Reader { return bufio.NewReader(bytes.NewBufferString(tc.answer)) }
			before, err := os.ReadFile(declaration)
			if err != nil {
				t.Fatal(err)
			}
			result, err := executeLaunchSeatAdd(launchSeatAddOptions{session: "collab", handle: "worker", adapter: "claude"})
			if err != nil || result.Reason != "untrusted_config_digest" || result.DeclarationWritten {
				t.Fatalf("result = %+v, error=%v", result, err)
			}
			after, err := os.ReadFile(declaration)
			if err != nil || string(after) != string(before) {
				t.Fatalf("declaration changed: %s, %v", after, err)
			}
			stateDir, err := launchStateDir()
			if err != nil {
				t.Fatal(err)
			}
			store, err := launch.OpenSessionTrustStore(stateDir, project, "", filepath.Join(project, defaultCoopRoot, "collab"))
			if err != nil {
				t.Fatal(err)
			}
			if _, trusted, err := store.LoadForDigest(result.DeclarationDigest); err != nil || trusted {
				t.Fatalf("unconfirmed digest was trusted: %t, %v", trusted, err)
			}
		})
	}
}

// Only the owner answers the seat add trust question: an agent session in a
// terminal gets exit 5 before the question, and nothing is written.
func TestLaunchSeatAddTrustPromptRefusesAgentSession(t *testing.T) {
	project, declaration := prepareSeatAddCLI(t)
	launchIsTerminal = func() bool { return true }
	launchInput = func() *bufio.Reader { return bufio.NewReader(strings.NewReader("y\n")) }
	stateDir, err := launchStateDir()
	if err != nil {
		t.Fatal(err)
	}
	declarationBefore, stateBefore := snapshotTreeDigest(t, declaration), snapshotTreeDigest(t, stateDir)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "agent-session")
	stdout, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"seat", "add", "--session", "collab", "--handle", "worker", "--adapter", "claude"})
	})
	// Review finding on #3079: the refusal says that saving launch trust is what it refused.
	if GetExitCode(err) != ExitContextMismatch || !strings.HasPrefix(err.Error(), "saving launch trust: owner-proof writes require an unpinned owner terminal outside an agent session") {
		t.Fatalf("agent answer = exit %d, %v\n%s", GetExitCode(err), err, stdout)
	}
	if strings.Contains(stdout, "Trust this declaration") || !strings.Contains(stdout, "Declaration written: no.") {
		t.Fatalf("output:\n%s", stdout)
	}
	if snapshotTreeDigest(t, declaration) != declarationBefore || snapshotTreeDigest(t, stateDir) != stateBefore {
		t.Fatal("refused answer changed the declaration or saved trust")
	}
	if _, err := os.Stat(filepath.Join(project, defaultCoopRoot, "collab", "agents", "worker")); !os.IsNotExist(err) {
		t.Fatalf("refused answer provisioned the worker mailbox: %v", err)
	}
}

func TestLaunchSeatAddDryRunShowsDigestWithoutWriting(t *testing.T) {
	project, declaration := prepareSeatAddCLI(t)
	before, err := os.ReadFile(declaration)
	if err != nil {
		t.Fatal(err)
	}
	stdout, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"seat", "add", "--session", "collab", "--handle", "worker", "--adapter", "claude", "--dry-run", "--json"})
	})
	if err != nil {
		t.Fatalf("seat add dry-run: %v; output=%s", err, stdout)
	}
	var result struct {
		Outcome            string `json:"outcome"`
		DeclarationDigest  string `json:"declaration_digest"`
		DeclarationWritten bool   `json:"declaration_written"`
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("decode %s: %v", stdout, err)
	}
	if result.Outcome != "preview" || result.DeclarationDigest == "" || result.DeclarationWritten {
		t.Fatalf("result = %+v, want digest-only preview", result)
	}
	after, err := os.ReadFile(declaration)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("dry-run changed declaration:\n%s", after)
	}
	if _, err := os.Stat(filepath.Join(project, defaultCoopRoot, "collab", "agents", "worker")); !os.IsNotExist(err) {
		t.Fatalf("dry-run provisioned worker mailbox: %v", err)
	}
}

func setSeatAddTestBackend(t *testing.T, sessionRoot, backend string) {
	t.Helper()
	identity, err := fsq.SnapshotDeliveryRoot(sessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(sessionRoot, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	binding, err := launch.LoadBinding(root)
	if err != nil {
		t.Fatal(err)
	}
	binding.Backend = backend
	lease, err := launch.AcquireLease(root, binding.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteBinding(root, lease, binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
}

// backend, generation, placement, Pi, and conflict refusals precede writes.
func TestLaunchSeatAddRefusalsLeaveDeclarationUntouched(t *testing.T) {
	for _, tc := range []struct {
		name, reason, backend, adapter string
		generation, layout             string
	}{
		{name: "generation", reason: "generation_mismatch", adapter: "claude", generation: "wrong"},
		{name: "commands", reason: "backend_join_unsupported", backend: launch.LauncherCommands, adapter: "claude"},
		{name: "cmux", reason: "backend_join_unsupported", backend: launch.LauncherCMux, adapter: "claude"},
		{name: "placement", reason: "placement_join_unsupported", adapter: "claude", layout: launch.LayoutMain},
		{name: "conflicting handle", reason: "declaration_conflict", adapter: "codex"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project, declaration := prepareSeatAddCLI(t)
			if tc.backend != "" {
				setSeatAddTestBackend(t, filepath.Join(project, defaultCoopRoot, "collab"), tc.backend)
			}
			if tc.layout != "" {
				data, err := os.ReadFile(declaration)
				if err != nil {
					t.Fatal(err)
				}
				config, err := launch.ParseProjectConfig(declaration, data)
				if err != nil {
					t.Fatal(err)
				}
				config.Layout.Type = tc.layout
				data, err = launch.MarshalProjectConfig(config)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(declaration, data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			handle := "worker"
			if tc.name == "conflicting handle" {
				handle = "claude"
			}
			before, err := os.ReadFile(declaration)
			if err != nil {
				t.Fatal(err)
			}
			result, err := executeLaunchSeatAdd(launchSeatAddOptions{session: "collab", handle: handle, adapter: tc.adapter, generation: tc.generation})
			if err != nil || result.Reason != tc.reason || result.DeclarationWritten {
				t.Fatalf("result = %+v, error=%v", result, err)
			}
			after, err := os.ReadFile(declaration)
			if err != nil || string(after) != string(before) {
				t.Fatalf("declaration changed: %s, %v", after, err)
			}
		})
	}
}

// external consumers and numbered consultants are outside managed seat add.
func TestLaunchSeatAddExternalAndNumberedConsultantsRefuseBeforePrompt(t *testing.T) {
	for _, tc := range []struct {
		name, handle string
		edit         func(map[string]any)
	}{
		{name: "external", handle: "external", edit: func(document map[string]any) { document["external"] = []string{"external"} }},
		{name: "numbered consultant", handle: "collab-consultant-1", edit: func(document map[string]any) {
			document["consultants"] = []any{map[string]any{"n": 1, "program": "claude"}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, declaration := prepareSeatAddCLI(t)
			original, err := os.ReadFile(declaration)
			if err != nil {
				t.Fatal(err)
			}
			var document map[string]any
			if err := json.Unmarshal(original, &document); err != nil {
				t.Fatal(err)
			}
			tc.edit(document)
			data, err := json.Marshal(document)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(declaration, data, 0o600); err != nil {
				t.Fatal(err)
			}
			promptReads := 0
			prompt := &seatAddPromptReader{}
			prompt.mutate = func() { promptReads++ }
			launchIsTerminal = func() bool { return true }
			launchInput = func() *bufio.Reader { return bufio.NewReader(prompt) }
			result, runErr := executeLaunchSeatAdd(launchSeatAddOptions{session: "collab", handle: tc.handle, adapter: "claude"})
			if runErr == nil || result.DeclarationWritten || promptReads != 0 {
				t.Fatalf("result = %+v, error=%v, prompt reads=%d", result, runErr, promptReads)
			}
		})
	}
}

// role model flags must refuse even when the role file exists.
func TestLaunchSeatAddRoleRejectsModel(t *testing.T) {
	project, declaration := prepareSeatAddCLI(t)
	writeSeatAddReviewerRole(t, project)
	before, err := os.ReadFile(declaration)
	if err != nil {
		t.Fatal(err)
	}
	if runErr := runLaunch([]string{"seat", "add", "--session", "collab", "--handle", "worker", "--role", "reviewer", "--model", "x", "--dry-run"}); GetExitCode(runErr) != ExitUsage {
		t.Fatalf("role model error = %v (%d)", runErr, GetExitCode(runErr))
	}
	after, err := os.ReadFile(declaration)
	if err != nil || string(after) != string(before) {
		t.Fatalf("declaration changed: %s, %v", after, err)
	}
}

func TestLaunchSeatAddIdenticalLiveSeatIsContinuation(t *testing.T) {
	_, declaration := prepareSeatAddCLI(t)
	launchIsTerminal = func() bool { return true }
	launchInput = func() *bufio.Reader { return bufio.NewReader(bytes.NewBufferString("y\n")) }
	before, err := os.ReadFile(declaration)
	if err != nil {
		t.Fatal(err)
	}
	result, err := executeLaunchSeatAdd(launchSeatAddOptions{session: "collab", handle: "claude", adapter: "claude"})
	if err != nil || result.ExitCode != 0 || result.Outcome != string(launch.OutcomeNoAction) || result.DeclarationWritten {
		t.Fatalf("result = %+v, error=%v", result, err)
	}
	after, err := os.ReadFile(declaration)
	if err != nil || string(after) != string(before) {
		t.Fatalf("declaration changed: %s, %v", after, err)
	}
}

func TestLaunchSeatAddACPDryRunUsesFreshJoinPlan(t *testing.T) {
	_, declaration := prepareSeatAddCLI(t)
	launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
		return map[string]launch.HarnessAdapter{
			"claude": launchFixtureAdapter{available: true},
			"acp":    launchFixtureAdapter{name: "acp", available: true},
		}, nil
	}
	before, err := os.ReadFile(declaration)
	if err != nil {
		t.Fatal(err)
	}
	result, err := executeLaunchSeatAdd(launchSeatAddOptions{session: "collab", handle: "worker", adapter: "acp", dry: true})
	if err != nil || result.ExitCode != 0 || result.DeclarationDigest == "" || result.MinimumReader != "v0.105.0" {
		t.Fatalf("result = %+v, error=%v", result, err)
	}
	after, err := os.ReadFile(declaration)
	if err != nil || string(after) != string(before) {
		t.Fatalf("dry-run changed declaration: %s, %v", after, err)
	}
}

// the documented --root form must work through the real CLI parser.
func TestLaunchSeatAddRootDryRunResolvesSession(t *testing.T) {
	project, _ := prepareSeatAddCLI(t)
	root := filepath.Join(project, defaultCoopRoot, "collab")
	stdout, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"seat", "add", "--root", root, "--handle", "worker", "--adapter", "claude", "--dry-run", "--json"})
	})
	var result launchSeatAddResult
	if decodeErr := json.Unmarshal([]byte(stdout), &result); err != nil || decodeErr != nil || result.ExitCode != 0 || result.Session != "collab" || result.DeclarationDigest == "" {
		t.Fatalf("result = %+v, error=%v, decode=%v; output=%s", result, err, decodeErr, stdout)
	}
}

// flag errors must use the launch-seat JSON error schema.
func TestLaunchSeatAddFlagErrorEmitsJSON(t *testing.T) {
	_, _ = prepareSeatAddCLI(t)
	stdout, _, runErr := captureEnvOutput(t, func() error {
		return runLaunch([]string{"seat", "add", "--json", "--handle"})
	})
	var result launchSeatAddResult
	if decodeErr := json.Unmarshal([]byte(stdout), &result); GetExitCode(runErr) != ExitUsage || decodeErr != nil || result.Outcome != "error" || result.Reason != "invalid_invocation" || result.ExitCode != ExitUsage {
		t.Fatalf("result = %+v, error=%v, decode=%v; output=%s", result, runErr, decodeErr, stdout)
	}
}

// --json after an earlier parse error must still select the JSON error object.
func TestLaunchSeatAddRawJSONFlagEmitsErrorObject(t *testing.T) {
	_, _ = prepareSeatAddCLI(t)
	stdout, _, runErr := captureEnvOutput(t, func() error {
		return runLaunch([]string{"seat", "add", "--unknown", "--json"})
	})
	var result launchSeatAddResult
	if decodeErr := json.Unmarshal([]byte(stdout), &result); GetExitCode(runErr) != ExitUsage || decodeErr != nil || result.Reason != "invalid_invocation" || result.ExitCode != ExitUsage {
		t.Fatalf("result = %+v, error=%v, decode=%v; output=%s", result, runErr, decodeErr, stdout)
	}
}

// cxgm.6 review: seat-add text must retain evidence without doubling remedy punctuation.
func TestLaunchSeatAddTextShowsLauncherEvidence(t *testing.T) {
	stdout, _, err := captureEnvOutput(t, func() error {
		return writeLaunchSeatAddText(launchSeatAddResult{
			ExitCode: ExitActionRequired,
			Reason:   "launcher_not_available",
			Evidence: "tmux: tmux binary missing",
			Remedy:   "Correct the reason shown for tmux and run the command again.",
		})
	})
	want := "Declaration written: no. launcher_not_available: Correct the reason shown for tmux and run the command again.\nObserved: tmux: tmux binary missing\n"
	if err != nil || stdout != want {
		t.Fatalf("output = %q, error=%v; want %q", stdout, err, want)
	}
}

func TestLaunchSeatAddErrorReasonCodes(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		code         int
		err          error
	}{
		{name: "not found", reason: "session_not_found", code: ExitNotFound, err: NotFoundError("missing")},
		{name: "context", reason: "context_mismatch", code: ExitContextMismatch, err: WithExitCode(ExitContextMismatch, errors.New("context"))},
		{name: "local", reason: "local_error", code: ExitError, err: errors.New("local")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _ = prepareSeatAddCLI(t)
			stdout, _, runErr := captureEnvOutput(t, func() error {
				return finishLaunchSeatAddResult(launchSeatAddOptions{json: true}, newLaunchSeatAddResult(launchSeatAddOptions{}), tc.err)
			})
			var result launchSeatAddResult
			if decodeErr := json.Unmarshal([]byte(stdout), &result); GetExitCode(runErr) != tc.code || decodeErr != nil || result.Reason != tc.reason || result.ExitCode != tc.code {
				t.Fatalf("result = %+v, error=%v, decode=%v; output=%s", result, runErr, decodeErr, stdout)
			}
		})
	}
}

// session names and explicitly empty models must fail validation.
func TestLaunchSeatAddRejectsInvalidSessionAndEmptyModel(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		code         int
		args         []string
	}{
		{name: "session", reason: "invalid_invocation", code: ExitUsage, args: []string{"seat", "add", "--session", "../x", "--handle", "worker", "--adapter", "claude", "--dry-run", "--json"}},
		{name: "empty model", reason: "invalid_invocation", code: ExitUsage, args: []string{"seat", "add", "--session", "collab", "--handle", "worker", "--adapter", "claude", "--model=", "--dry-run", "--json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _ = prepareSeatAddCLI(t)
			stdout, _, runErr := captureEnvOutput(t, func() error { return runLaunch(tc.args) })
			var result launchSeatAddResult
			if decodeErr := json.Unmarshal([]byte(stdout), &result); GetExitCode(runErr) != tc.code || decodeErr != nil || result.Reason != tc.reason || result.ExitCode != tc.code {
				t.Fatalf("result = %+v, error=%v, decode=%v; output=%s", result, runErr, decodeErr, stdout)
			}
		})
	}
}

// generation output supplies the token required by --if-generation.
func TestLaunchSeatAddGenerationInTextAndJSON(t *testing.T) {
	_, _ = prepareSeatAddCLI(t)
	stdout, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"seat", "add", "--session", "collab", "--handle", "worker", "--adapter", "claude", "--dry-run", "--json"})
	})
	var result launchSeatAddResult
	if decodeErr := json.Unmarshal([]byte(stdout), &result); err != nil || decodeErr != nil || result.Generation == "" {
		t.Fatalf("result = %+v, error=%v, decode=%v; output=%s", result, err, decodeErr, stdout)
	}
	text, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"seat", "add", "--session", "collab", "--handle", "worker", "--adapter", "claude", "--dry-run"})
	})
	if err != nil || !strings.Contains(text, "Generation: "+result.Generation) {
		t.Fatalf("text = %q, error=%v", text, err)
	}
}

// role, path, case, and alias Pi seats must not hit a seat-add-only refusal.
func TestLaunchSeatAddPiFormsAreNotRefused(t *testing.T) {
	for _, tc := range []struct {
		name, adapter, role string
	}{
		{name: "role", role: "pirole"},
		{name: "path", adapter: "/usr/local/bin/pi"},
		{name: "case", adapter: "PI"},
		{name: "alias", adapter: "mypi"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project, declaration := prepareSeatAddCLI(t)
			launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
				adapters := map[string]launch.HarnessAdapter{"claude": launchFixtureAdapter{available: true}}
				for _, name := range []string{"pi", "PI", "/usr/local/bin/pi", "mypi"} {
					adapters[name] = launchFixtureAdapter{name: "pi", available: true}
				}
				return adapters, nil
			}
			if tc.role != "" {
				dir := filepath.Join(project, ".amq", "roles")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				role := []byte(`{"schema":1,"adapter":"pi","command":["pi"],"resume_policy":"resume"}`)
				if err := os.WriteFile(filepath.Join(dir, "pirole.json"), role, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.adapter == "mypi" {
				dir := filepath.Join(os.Getenv("HOME"), ".amq")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "harnesses.json"), []byte(`{"aliases":{"mypi":"pi"}}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			options := launchSeatAddOptions{session: "collab", handle: "worker", adapter: tc.adapter, role: tc.role, dry: true}
			result, err := executeLaunchSeatAdd(options)
			if err != nil || result.ExitCode != 0 {
				t.Fatalf("dry-run result = %+v, error=%v", result, err)
			}
			launchIsTerminal = func() bool { return false }
			options.dry = false
			result, err = executeLaunchSeatAdd(options)
			if err != nil || result.Reason != "untrusted_config_digest" || result.DeclarationWritten {
				t.Fatalf("untrusted result = %+v, error=%v", result, err)
			}
			if data, readErr := os.ReadFile(declaration); readErr != nil || bytes.Contains(data, []byte(`"handle":"worker"`)) {
				t.Fatalf("declaration changed: %s, %v", data, readErr)
			}
		})
	}
}

// a symlinked declaration must fail before trust and writes.
func TestLaunchSeatAddSymlinkRefusedBeforeTrustPrompt(t *testing.T) {
	_, declaration := prepareSeatAddCLI(t)
	target := declaration + ".target"
	if err := os.Rename(declaration, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, declaration); err != nil {
		t.Fatal(err)
	}
	promptReads := 0
	prompt := &seatAddPromptReader{}
	prompt.mutate = func() { promptReads++ }
	launchIsTerminal = func() bool { return true }
	launchInput = func() *bufio.Reader { return bufio.NewReader(prompt) }
	result, err := executeLaunchSeatAdd(launchSeatAddOptions{session: "collab", handle: "worker", adapter: "claude"})
	if err == nil || result.DeclarationWritten || promptReads != 0 {
		t.Fatalf("symlink result = %+v, error=%v, prompt reads=%d", result, err, promptReads)
	}
}

// Admission refuses apply without writing; dry-run remains a read-only preview.
func TestLaunchSeatAddAdmissionRefusalPrecedesWrite(t *testing.T) {
	_, declaration := prepareSeatAddCLI(t)
	launchBackends = func() map[string]launch.Backend { return map[string]launch.Backend{} }
	dryResult, err := executeLaunchSeatAdd(launchSeatAddOptions{session: "collab", handle: "worker", adapter: "claude", dry: true})
	if err != nil || dryResult.DeclarationDigest == "" || dryResult.DeclarationWritten {
		t.Fatalf("dry-run result = %+v, error=%v", dryResult, err)
	}
	launchIsTerminal = func() bool { return true }
	launchInput = func() *bufio.Reader { return bufio.NewReader(bytes.NewBufferString("y\n")) }
	before, err := os.ReadFile(declaration)
	if err != nil {
		t.Fatal(err)
	}
	result, err := executeLaunchSeatAdd(launchSeatAddOptions{session: "collab", handle: "worker", adapter: "claude"})
	if err != nil || result.Reason != "live_participant_refused" || result.DeclarationWritten {
		t.Fatalf("result = %+v, error=%v", result, err)
	}
	after, err := os.ReadFile(declaration)
	if err != nil || string(after) != string(before) {
		t.Fatalf("declaration changed: %s, %v", after, err)
	}
}

// A join refusal after the ordinary trust decision must not write the declaration.
func TestLaunchSeatAddJoinRefusalDoesNotWriteDeclaration(t *testing.T) {
	_, declaration := prepareSeatAddCLI(t)
	launchBackends()[launch.LauncherTMux].(*rebootFixtureBackend).inspect = launch.InspectUnknown
	before, err := os.ReadFile(declaration)
	if err != nil {
		t.Fatal(err)
	}
	promptReads := 0
	prompt := &seatAddPromptReader{}
	prompt.mutate = func() { promptReads++ }
	launchIsTerminal = func() bool { return true }
	launchInput = func() *bufio.Reader { return bufio.NewReader(prompt) }
	result, err := executeLaunchSeatAdd(launchSeatAddOptions{session: "collab", handle: "worker", adapter: "claude"})
	after, readErr := os.ReadFile(declaration)
	if err != nil || result.ExitCode != ExitActionRequired || result.Reason == "" || result.Reason == "untrusted_config_digest" || result.DeclarationWritten || promptReads != 1 || readErr != nil || string(after) != string(before) {
		t.Fatalf("result = %+v, error=%v, prompt reads=%d", result, err, promptReads)
	}
}

// Review finding: PR #2770 feedback: setup sessions without session config failed after writing the declaration.
func TestLaunchSeatAddUsesBaseRosterWithoutSessionConfig(t *testing.T) {
	project, _ := prepareSeatAddCLI(t)
	sessionRoot := filepath.Join(project, defaultCoopRoot, "collab")
	if err := os.WriteFile(filepath.Join(project, defaultCoopRoot, "meta", "config.json"), []byte(`{"version":1,"agents":["claude"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(sessionRoot, "meta", "config.json")); err != nil {
		t.Fatal(err)
	}
	launchIsTerminal = func() bool { return true }
	launchInput = func() *bufio.Reader { return bufio.NewReader(strings.NewReader("y\n")) }
	result, err := executeLaunchSeatAdd(launchSeatAddOptions{session: "collab", handle: "worker", adapter: "claude"})
	if err != nil || result.ExitCode != 0 || !result.DeclarationWritten {
		t.Fatalf("add without session config = %+v, error=%v", result, err)
	}
	cfg, err := config.LoadConfig(filepath.Join(project, defaultCoopRoot, "meta", "config.json"))
	if err != nil || !slices.Contains(cfg.Agents, "worker") {
		t.Fatalf("base roster = %+v, error=%v", cfg, err)
	}
	if _, err := os.Stat(filepath.Join(sessionRoot, "meta", "config.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("add created a session config: %v", err)
	}
}

// Review finding: PR #2770 feedback: the trust prompt held the session lease and blocked close and seat operations.
func TestLaunchSeatAddTrustPromptDoesNotHoldLease(t *testing.T) {
	project, _ := prepareSeatAddCLI(t)
	identity, err := fsq.SnapshotDeliveryRoot(filepath.Join(project, defaultCoopRoot, "collab"))
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(filepath.Join(project, defaultCoopRoot, "collab"), identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	prompt := &seatAddPromptReader{}
	var promptErr error
	prompt.mutate = func() {
		lease, acquireErr := launch.AcquireLease(root, "11111111-1111-4111-8111-111111111111")
		if acquireErr != nil {
			promptErr = acquireErr
			return
		}
		promptErr = lease.Release()
	}
	launchIsTerminal = func() bool { return true }
	launchInput = func() *bufio.Reader { return bufio.NewReader(prompt) }
	result, err := executeLaunchSeatAdd(launchSeatAddOptions{session: "collab", handle: "worker", adapter: "claude"})
	if err != nil || result.ExitCode != 0 || promptErr != nil {
		t.Fatalf("prompt lease result = %+v, error=%v, prompt lease=%v", result, err, promptErr)
	}
}

// Review finding: PR #2770 feedback: a completed add reused the old generation, so stale tokens still passed.
func TestLaunchSeatAddAdvancesGeneration(t *testing.T) {
	project, _ := prepareSeatAddCLI(t)
	identity, err := fsq.SnapshotDeliveryRoot(filepath.Join(project, defaultCoopRoot, "collab"))
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(filepath.Join(project, defaultCoopRoot, "collab"), identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	before, err := launch.LoadBinding(root)
	if err != nil {
		t.Fatal(err)
	}
	before.Revision = "33333333-3333-4333-8333-333333333333"
	lease, err := launch.AcquireLease(root, before.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteBinding(root, lease, before); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	launchIsTerminal = func() bool { return true }
	launchInput = func() *bufio.Reader { return bufio.NewReader(strings.NewReader("y\n")) }
	first, err := executeLaunchSeatAdd(launchSeatAddOptions{session: "collab", handle: "worker", adapter: "claude"})
	if err != nil || first.ExitCode != 0 {
		t.Fatalf("first add = %+v, error=%v", first, err)
	}
	after, err := launch.LoadBinding(root)
	if err != nil {
		t.Fatal(err)
	}
	if after.EffectiveGeneration() == before.EffectiveGeneration() {
		t.Fatalf("generation stayed %q", after.EffectiveGeneration())
	}
	if first.Generation != after.EffectiveGeneration() {
		t.Fatalf("result generation = %q, binding generation = %q", first.Generation, after.EffectiveGeneration())
	}
	stale, err := executeLaunchSeatAdd(launchSeatAddOptions{session: "collab", handle: "other", adapter: "claude", generation: before.EffectiveGeneration()})
	if err != nil || stale.Reason != "generation_mismatch" || stale.DeclarationWritten {
		t.Fatalf("stale generation add = %+v, error=%v", stale, err)
	}
	second, err := executeLaunchSeatAdd(launchSeatAddOptions{session: "collab", handle: "other", adapter: "claude", generation: first.Generation})
	if err != nil || second.ExitCode != 0 || !second.DeclarationWritten {
		t.Fatalf("chained generation add = %+v, error=%v", second, err)
	}
}

// Review finding: PR #2770 feedback: the printed retry repeated the old generation and could not finish.
func TestLaunchSeatAddPrintedRetryUsesCurrentGeneration(t *testing.T) {
	project, _ := prepareSeatAddCLI(t)
	sessionRoot := filepath.Join(project, defaultCoopRoot, "collab")
	identity, err := fsq.SnapshotDeliveryRoot(sessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(sessionRoot, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	binding, err := launch.LoadBinding(root)
	if err != nil {
		t.Fatal(err)
	}
	options := launchSeatAddOptions{session: "collab", handle: "worker", adapter: "claude", generation: binding.EffectiveGeneration(), json: true}
	preview, err := executeLaunchSeatAdd(launchSeatAddOptions{session: options.session, handle: options.handle, adapter: options.adapter, generation: options.generation, dry: true, json: true})
	if err != nil || preview.DeclarationDigest == "" {
		t.Fatalf("retry preview = %+v, error=%v", preview, err)
	}
	stateDir, err := launchStateDir()
	if err != nil {
		t.Fatal(err)
	}
	store, err := launch.OpenSessionTrustStore(stateDir, project, "", sessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Replace(launch.TrustRecord{SemanticDigest: preview.DeclarationDigest}); err != nil {
		t.Fatal(err)
	}
	launchIsTerminal = func() bool { return false }
	seatAddReconcileCrashHook = func(stage string) error {
		if stage == "binding_written" {
			return errors.New("injected crash after binding write")
		}
		return nil
	}
	t.Cleanup(func() { seatAddReconcileCrashHook = nil })
	backend := launchBackends()[launch.LauncherTMux].(*rebootFixtureBackend)
	report := backend.afterCreate
	backend.afterCreate, backend.joinLost = nil, true
	first, firstErr := executeLaunchSeatAdd(options)
	backend.afterCreate, backend.joinLost = report, false
	if firstErr == nil || !first.DeclarationWritten || first.RetryCommand == "" {
		t.Fatalf("binding crash = %+v, error=%v", first, firstErr)
	}
	parts := strings.Fields(first.RetryCommand)
	if len(parts) < 3 || parts[0] != "amq" || parts[1] != "launch" {
		t.Fatalf("invalid retry command %q", first.RetryCommand)
	}
	seatAddReconcileCrashHook = nil
	output, stderr, retryErr := captureEnvOutput(t, func() error { return runLaunch(parts[2:]) })
	var retry launchSeatAddResult
	if err := json.Unmarshal([]byte(output), &retry); err != nil || retryErr != nil || retry.ExitCode != 0 || retry.DeclarationWritten || retry.RetryCommand != "" {
		t.Fatalf("printed retry = %s, stderr=%s, error=%v, result=%+v, decode=%v", output, stderr, retryErr, retry, err)
	}
	after, err := launch.LoadBinding(root)
	if err != nil || retry.Generation != after.EffectiveGeneration() {
		t.Fatalf("retry generation = %q, binding = %+v, error=%v", retry.Generation, after, err)
	}
}

// text and JSON must report failures without add or would-add success text.
func TestLaunchSeatAddMissingBindingReturnsErrorResult(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	_ = project
	for _, tc := range []struct {
		name     string
		jsonMode bool
		dry      bool
	}{
		{name: "text"},
		{name: "JSON", jsonMode: true},
		{name: "dry-run text", dry: true},
		{name: "dry-run JSON", jsonMode: true, dry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"seat", "add", "--session", "collab", "--handle", "worker", "--adapter", "claude"}
			if tc.jsonMode {
				args = append(args, "--json")
			}
			if tc.dry {
				args = append(args, "--dry-run")
			}
			stdout, _, runErr := captureEnvOutput(t, func() error { return runLaunch(args) })
			if runErr == nil {
				t.Fatalf("missing binding succeeded: %s", stdout)
			}
			if tc.jsonMode {
				var result struct {
					Outcome  string `json:"outcome"`
					Reason   string `json:"reason"`
					ExitCode int    `json:"exit_code"`
				}
				if err := json.Unmarshal([]byte(stdout), &result); err != nil || result.Outcome != "error" || result.Reason != "session_not_found" || result.ExitCode == 0 {
					t.Fatalf("JSON result = %+v, decode=%v; output=%s", result, err, stdout)
				}
			} else if strings.Contains(stdout, "Added worker") || strings.Contains(stdout, "Would add worker") {
				t.Fatalf("error printed success: %s", stdout)
			}
		})
	}
}

// Lease, lost-edit, and reload checks must stop unsafe writes or joins.
func TestLaunchSeatAddLeaseAndWriteRaceChecks(t *testing.T) {
	for _, tc := range []struct {
		name, reason, point string
		written             bool
		hook                func(*testing.T, *fsq.DeliveryRoot, string, *launch.Lease)
	}{
		{name: "generation under lease", reason: "generation_mismatch", point: "after_admission", hook: func(t *testing.T, root *fsq.DeliveryRoot, _ string, lease *launch.Lease) {
			binding, err := launch.LoadBinding(root)
			if err != nil {
				t.Fatal(err)
			}
			binding.Revision = "11111111-1111-4111-8111-111111111111"
			if err := launch.WriteBinding(root, lease, binding); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "edit immediately before write", reason: "declaration_changed", point: "before_declaration_write", hook: func(t *testing.T, _ *fsq.DeliveryRoot, declaration string, _ *launch.Lease) {
			data, err := os.ReadFile(declaration)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(declaration, append(data, ' '), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "post write reload", reason: "declaration_changed", point: "after_write", written: true, hook: func(t *testing.T, _ *fsq.DeliveryRoot, declaration string, _ *launch.Lease) {
			data, err := os.ReadFile(declaration)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(declaration, append(data, ' '), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, declaration := prepareSeatAddCLI(t)
			backend := launchBackends()[launch.LauncherTMux].(*rebootFixtureBackend)
			backend.created = 0
			launchIsTerminal = func() bool { return true }
			launchInput = func() *bufio.Reader { return bufio.NewReader(bytes.NewBufferString("y\n")) }
			seatAddCrashHook = func(point string, root *fsq.DeliveryRoot, lease *launch.Lease) {
				if point == tc.point {
					tc.hook(t, root, declaration, lease)
				}
			}
			t.Cleanup(func() { seatAddCrashHook = nil })
			result, _ := executeLaunchSeatAdd(launchSeatAddOptions{session: "collab", handle: "worker", adapter: "claude"})
			if result.Reason != tc.reason || result.DeclarationWritten != tc.written || backend.created != 0 {
				t.Fatalf("result = %+v, backend creates=%d", result, backend.created)
			}
		})
	}
}

// a caller inside the target session must not add a seat.
func TestLaunchSeatAddCallerInsideTargetSessionRefused(t *testing.T) {
	project, declaration := prepareSeatAddCLI(t)
	t.Setenv(envBaseRoot, filepath.Join(project, defaultCoopRoot))
	t.Setenv(envRoot, filepath.Join(project, defaultCoopRoot, "collab"))
	t.Setenv(envSession, "collab")
	before, err := os.ReadFile(declaration)
	if err != nil {
		t.Fatal(err)
	}
	result, err := executeLaunchSeatAdd(launchSeatAddOptions{session: "collab", handle: "worker", adapter: "claude"})
	if err != nil || result.Reason != "caller_in_target_session" || result.DeclarationWritten {
		t.Fatalf("result = %+v, error=%v", result, err)
	}
	after, err := os.ReadFile(declaration)
	if err != nil || string(after) != string(before) {
		t.Fatalf("declaration changed: %s, %v", after, err)
	}
}

// an edit made during trust confirmation must stop the older write.
func TestLaunchSeatAddRefusesDeclarationChangedBeforeWrite(t *testing.T) {
	_, declaration := prepareSeatAddCLI(t)
	backend := &rebootFixtureBackend{inspect: launch.InspectPresent}
	launchBackends = func() map[string]launch.Backend { return map[string]launch.Backend{launch.LauncherTMux: backend} }
	prompt := &seatAddPromptReader{}
	prompt.mutate = func() {
		data, err := os.ReadFile(declaration)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(declaration, append(data, ' '), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	launchIsTerminal = func() bool { return true }
	launchInput = func() *bufio.Reader { return bufio.NewReader(prompt) }
	var result launchSeatAddResult
	_, _, runErr := captureEnvOutput(t, func() error {
		var err error
		result, err = executeLaunchSeatAdd(launchSeatAddOptions{session: "collab", handle: "worker", adapter: "claude"})
		return err
	})
	if runErr != nil || result.Reason != "declaration_changed" || result.DeclarationWritten {
		t.Fatalf("result = %+v, error=%v", result, runErr)
	}
	if backend.created != 0 {
		t.Fatalf("changed declaration created %d layouts", backend.created)
	}
	data, err := os.ReadFile(declaration)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasSuffix(data, []byte(" ")) || bytes.Contains(data, []byte(`"handle":"worker"`)) {
		t.Fatalf("newer declaration was overwritten or added to:\n%s", data)
	}
}
