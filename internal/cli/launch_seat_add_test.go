//go:build darwin || linux

package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

type seatAddMutableAdapter struct {
	launchFixtureAdapter
	argv0 *string
}

func (a seatAddMutableAdapter) PlanFresh(req launch.PlanRequest) (launch.AgentPlan, error) {
	plan, err := a.launchFixtureAdapter.PlanFresh(req)
	plan.Argv[0] = *a.argv0
	return plan, err
}

func (a seatAddMutableAdapter) PlanResume(req launch.ResumeRequest) (launch.AgentPlan, error) {
	plan, err := a.launchFixtureAdapter.PlanResume(req)
	plan.Argv[0] = *a.argv0
	return plan, err
}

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

func seatAddDigestTrusted(t *testing.T, project, digest string) bool {
	t.Helper()
	stateDir, err := launchStateDir()
	if err != nil {
		t.Fatal(err)
	}
	store, err := launch.OpenSessionTrustStore(stateDir, project, "", filepath.Join(project, defaultCoopRoot, "collab"))
	if err != nil {
		t.Fatal(err)
	}
	_, trusted, err := store.LoadForDigest(digest)
	if err != nil {
		t.Fatal(err)
	}
	return trusted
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
	return project, filepath.Join(project, setupConfigPath)
}

// Review finding: an empty aggregate reason must fall back to the failed seat's reason.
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

// Review finding: unsafe models must fail before trust and declaration writes.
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

// Review finding: adapter input must reject provider arguments and unknown executables before trust.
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

// Review finding: non-interactive trust refusal must leave state untouched.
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

// Review finding: non-terminal and declined trust prompts must not write or record trust.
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

// Review finding: defensive preview fallbacks must keep adapter reasons and remedies stable.
func TestSeatAddPreviewFailureFallbacks(t *testing.T) {
	for _, preview := range []launch.ReconcileResult{
		{AggregateCode: ExitActionRequired, Reason: "untrusted_config_digest", Remedy: "trust", Plan: &launch.Plan{}},
		{AggregateCode: ExitActionRequired, Reason: "untrusted_config_digest", Remedy: "trust"},
	} {
		if reason := seatAddPreviewFailure(preview, "worker"); reason != "adapter_not_registered" {
			t.Fatalf("reason = %q", reason)
		}
		if remedy := seatAddPreviewRemedy(preview, "adapter_not_registered"); !strings.Contains(remedy, "supported managed adapter") {
			t.Fatalf("remedy = %q", remedy)
		}
	}
}

// Review finding: the second preview must reject a backend that changes while the trust prompt is open.
func TestLaunchSeatAddSecondPreviewRefusalPrecedesTrustAndWrite(t *testing.T) {
	project, declaration := prepareSeatAddCLI(t)
	backend := launchBackends()[launch.LauncherTMux].(*rebootFixtureBackend)
	prompt := &seatAddPromptReader{}
	prompt.mutate = func() { backend.inspect = launch.InspectUnknown }
	launchIsTerminal = func() bool { return true }
	launchInput = func() *bufio.Reader { return bufio.NewReader(prompt) }
	result, err := executeLaunchSeatAdd(launchSeatAddOptions{session: "collab", handle: "worker", adapter: "claude"})
	if err != nil || result.ExitCode != ExitActionRequired || result.Reason == "" || result.Reason == "untrusted_config_digest" || result.DeclarationWritten || seatAddDigestTrusted(t, project, result.DeclarationDigest) {
		t.Fatalf("result = %+v, error=%v", result, err)
	}
	if data, readErr := os.ReadFile(declaration); readErr != nil || bytes.Contains(data, []byte(`"handle":"worker"`)) {
		t.Fatalf("declaration changed: %s, %v", data, readErr)
	}
}

// Review finding: the second preview digest must match the plan approved at the trust prompt.
func TestLaunchSeatAddSecondPreviewDigestPrecedesTrustAndWrite(t *testing.T) {
	project, declaration := prepareSeatAddCLI(t)
	argv0 := "/usr/bin/true"
	adapter := seatAddMutableAdapter{launchFixtureAdapter: launchFixtureAdapter{available: true}, argv0: &argv0}
	launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
		return map[string]launch.HarnessAdapter{"claude": adapter}, nil
	}
	prompt := &seatAddPromptReader{}
	prompt.mutate = func() { argv0 = "/bin/true" }
	launchIsTerminal = func() bool { return true }
	launchInput = func() *bufio.Reader { return bufio.NewReader(prompt) }
	result, err := executeLaunchSeatAdd(launchSeatAddOptions{session: "collab", handle: "worker", adapter: "claude"})
	if err != nil || result.Reason != "declaration_changed" || result.DeclarationWritten || seatAddDigestTrusted(t, project, result.DeclarationDigest) {
		t.Fatalf("result = %+v, error=%v", result, err)
	}
	if data, readErr := os.ReadFile(declaration); readErr != nil || bytes.Contains(data, []byte(`"handle":"worker"`)) {
		t.Fatalf("declaration changed: %s, %v", data, readErr)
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

// Review finding: backend, generation, placement, Pi, and conflict refusals precede writes.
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

// Review finding: external consumers and numbered consultants are outside managed seat add.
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

// Review finding: role model flags must refuse even when the role file exists.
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

// Review finding: the documented --root form must work through the real CLI parser.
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

// Review finding: flag errors must use the launch-seat JSON error schema.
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

// Review finding: --json after an earlier parse error must still select the JSON error object.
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

// Review finding: raised errors must use the same reason codes as seat replace.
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

// Review finding: session names and explicitly empty models must fail validation.
func TestLaunchSeatAddRejectsInvalidSessionAndEmptyModel(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		code         int
		args         []string
	}{
		{name: "session", reason: "invalid_invocation", code: ExitUsage, args: []string{"seat", "add", "--session", "../x", "--handle", "worker", "--adapter", "claude", "--dry-run", "--json"}},
		{name: "empty model", reason: "action_required", code: ExitActionRequired, args: []string{"seat", "add", "--session", "collab", "--handle", "worker", "--adapter", "claude", "--model=", "--dry-run", "--json"}},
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

// Review finding: generation output supplies the token required by --if-generation.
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

// Review finding: seat add follows ordinary launch and has no provider-specific approval flag.
func TestLaunchSeatAddApprovePiFlagIsRejected(t *testing.T) {
	_, declaration := prepareSeatAddCLI(t)
	before, err := os.ReadFile(declaration)
	if err != nil {
		t.Fatal(err)
	}
	stdout, _, runErr := captureEnvOutput(t, func() error {
		return runLaunch([]string{"seat", "add", "--session", "collab", "--handle", "worker", "--adapter", "claude", "--approve-pi", "--dry-run", "--json"})
	})
	var result launchSeatAddResult
	after, readErr := os.ReadFile(declaration)
	if decodeErr := json.Unmarshal([]byte(stdout), &result); GetExitCode(runErr) != ExitUsage || decodeErr != nil || result.Reason != "invalid_invocation" || !strings.Contains(result.Remedy, "flag provided but not defined") || result.DeclarationWritten || readErr != nil || string(after) != string(before) {
		t.Fatalf("result = %+v, error=%v, decode=%v; output=%s", result, runErr, decodeErr, stdout)
	}
}

// Review finding: a symlinked declaration must fail before trust and writes.
// Review finding: role, path, case, and alias Pi seats must follow ordinary launch trust behavior.
func TestLaunchSeatAddPiFormsMatchPlainLaunch(t *testing.T) {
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
			agentDir := t.TempDir()
			t.Setenv("PI_CODING_AGENT_DIR", agentDir)
			options := launchSeatAddOptions{session: "collab", handle: "worker", adapter: tc.adapter, role: tc.role, dry: true}
			for _, savedApproval := range []bool{false, true} {
				trust, err := json.Marshal(map[string]bool{project: savedApproval})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(agentDir, "trust.json"), trust, 0o600); err != nil {
					t.Fatal(err)
				}
				result, err := executeLaunchSeatAdd(options)
				if err != nil || result.ExitCode != 0 || result.Reason == "pi_approval_required" {
					t.Fatalf("dry-run with saved approval %t = %+v, error=%v", savedApproval, result, err)
				}
			}
			launchIsTerminal = func() bool { return false }
			options.dry = false
			result, err := executeLaunchSeatAdd(options)
			if err != nil || result.Reason != "untrusted_config_digest" || result.DeclarationWritten {
				t.Fatalf("untrusted result = %+v, error=%v", result, err)
			}
			if data, readErr := os.ReadFile(declaration); readErr != nil || bytes.Contains(data, []byte(`"handle":"worker"`)) {
				t.Fatalf("declaration changed: %s, %v", data, readErr)
			}
		})
	}
}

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

// Review finding: dry-run and apply must surface launcher refusal before trust and writes.
func TestLaunchSeatAddPreviewRefusalPrecedesWrite(t *testing.T) {
	_, declaration := prepareSeatAddCLI(t)
	launchBackends = func() map[string]launch.Backend { return map[string]launch.Backend{} }
	dryResult, err := executeLaunchSeatAdd(launchSeatAddOptions{session: "collab", handle: "worker", adapter: "claude", dry: true})
	if err != nil || dryResult.Reason != "launcher_not_available" || dryResult.ExitCode == 0 {
		t.Fatalf("dry-run result = %+v, error=%v", dryResult, err)
	}
	launchIsTerminal = func() bool { return true }
	launchInput = func() *bufio.Reader { return bufio.NewReader(bytes.NewBufferString("y\n")) }
	before, err := os.ReadFile(declaration)
	if err != nil {
		t.Fatal(err)
	}
	result, err := executeLaunchSeatAdd(launchSeatAddOptions{session: "collab", handle: "worker", adapter: "claude"})
	if err != nil || result.Reason != "launcher_not_available" || result.DeclarationWritten {
		t.Fatalf("result = %+v, error=%v", result, err)
	}
	after, err := os.ReadFile(declaration)
	if err != nil || string(after) != string(before) {
		t.Fatalf("declaration changed: %s, %v", after, err)
	}
}

// Review finding: a per-seat join refusal must not be hidden by an untrusted digest.
func TestLaunchSeatAddPerAgentRefusalPrecedesTrust(t *testing.T) {
	_, declaration := prepareSeatAddCLI(t)
	launchBackends()[launch.LauncherTMux].(*rebootFixtureBackend).inspect = launch.InspectUnknown
	before, err := os.ReadFile(declaration)
	if err != nil {
		t.Fatal(err)
	}
	dry, err := executeLaunchSeatAdd(launchSeatAddOptions{session: "collab", handle: "worker", adapter: "claude", dry: true})
	if err != nil || dry.ExitCode == 0 || dry.Reason == "" || dry.Reason == "untrusted_config_digest" {
		t.Fatalf("dry-run result = %+v, error=%v", dry, err)
	}
	promptReads := 0
	prompt := &seatAddPromptReader{}
	prompt.mutate = func() { promptReads++ }
	launchIsTerminal = func() bool { return true }
	launchInput = func() *bufio.Reader { return bufio.NewReader(prompt) }
	result, err := executeLaunchSeatAdd(launchSeatAddOptions{session: "collab", handle: "worker", adapter: "claude"})
	after, readErr := os.ReadFile(declaration)
	if err != nil || result.Reason != dry.Reason || result.DeclarationWritten || promptReads != 0 || readErr != nil || string(after) != string(before) {
		t.Fatalf("result = %+v, error=%v, prompt reads=%d", result, err, promptReads)
	}
}

// Review finding: text and JSON must report failures without add or would-add success text.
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

// Review finding: lease, reload, preflight, and plan-digest checks must stop unsafe writes or joins.
func TestLaunchSeatAddLeaseAndWriteRaceChecks(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		written      bool
		hook         func(*testing.T, *fsq.DeliveryRoot, string, *launch.Lease, *string)
	}{
		{name: "generation under lease", reason: "generation_mismatch", hook: func(t *testing.T, root *fsq.DeliveryRoot, _ string, lease *launch.Lease, _ *string) {
			binding, err := launch.LoadBinding(root)
			if err != nil {
				t.Fatal(err)
			}
			binding.Revision = "11111111-1111-4111-8111-111111111111"
			if err := launch.WriteBinding(root, lease, binding); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "post write reload", reason: "declaration_changed", written: true, hook: func(t *testing.T, _ *fsq.DeliveryRoot, declaration string, _ *launch.Lease, _ *string) {
			data, err := os.ReadFile(declaration)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(declaration, append(data, ' '), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "join preflight", reason: "launch_error", written: true, hook: func(t *testing.T, _ *fsq.DeliveryRoot, declaration string, _ *launch.Lease, _ *string) {
			data, err := os.ReadFile(declaration)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(declaration, append(data, ' '), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "plan digest", reason: "launch_error", written: true, hook: func(t *testing.T, _ *fsq.DeliveryRoot, _ string, _ *launch.Lease, digest *string) {
			*digest = "sha256:changed"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, declaration := prepareSeatAddCLI(t)
			backend := launchBackends()[launch.LauncherTMux].(*rebootFixtureBackend)
			backend.created = 0
			launchIsTerminal = func() bool { return true }
			launchInput = func() *bufio.Reader { return bufio.NewReader(bytes.NewBufferString("y\n")) }
			var restore []byte
			seatAddCrashHook = func(point string, root *fsq.DeliveryRoot, lease *launch.Lease, digest *string) {
				if tc.name == "post write reload" && point == "before_preflight" {
					if err := os.WriteFile(declaration, restore, 0o600); err != nil {
						t.Fatal(err)
					}
					return
				}
				if tc.name == "post write reload" && point == "after_write" {
					var err error
					restore, err = os.ReadFile(declaration)
					if err != nil {
						t.Fatal(err)
					}
				}
				if (tc.name == "generation under lease" && point == "after_lease") ||
					(tc.name == "post write reload" && point == "after_write") ||
					(tc.name == "join preflight" && point == "before_preflight") ||
					(tc.name == "plan digest" && point == "after_write") {
					tc.hook(t, root, declaration, lease, digest)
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

// Review finding: a caller inside the target session must not add a seat.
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

// Review finding: an edit made during trust confirmation must stop the older write.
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

// Review finding: retry must preserve atomic mode, report commit state, and finish as no_action without duplicates.
func TestLaunchSeatAddRetryKeepsOneDeclarationAfterLaunchFailure(t *testing.T) {
	project, declaration := prepareSeatAddCLI(t)
	launchIsTerminal = func() bool { return true }
	launchInput = func() *bufio.Reader { return bufio.NewReader(bytes.NewBufferString("y\n")) }
	options := launchSeatAddOptions{session: "collab", handle: "worker", adapter: "claude"}
	beforeInfo, err := os.Stat(declaration)
	if err != nil {
		t.Fatal(err)
	}
	var first launchSeatAddResult
	_, _, runErr := captureEnvOutput(t, func() error {
		var err error
		first, err = executeLaunchSeatAdd(options)
		return err
	})
	if runErr == nil && first.ExitCode == 0 {
		t.Fatalf("fake backend unexpectedly joined the seat: %+v", first)
	}
	if first.ExitCode == 0 || first.Reason == "untrusted_config_digest" {
		t.Fatalf("first result = %+v, want a post-trust launch failure", first)
	}
	if !first.DeclarationWritten || first.RetryCommand == "" {
		t.Fatalf("first result = %+v, want written declaration and retry; error=%v", first, runErr)
	}
	written, err := os.ReadFile(declaration)
	if err != nil {
		t.Fatal(err)
	}
	afterInfo, err := os.Stat(declaration)
	if err != nil {
		t.Fatal(err)
	}
	if afterInfo.Mode().Perm() != 0o600 || os.SameFile(beforeInfo, afterInfo) {
		t.Fatalf("atomic write changed mode or retained inode: before=%v after=%v", beforeInfo, afterInfo)
	}
	if bytes.Count(written, []byte(`"handle":"worker"`)) != 1 {
		t.Fatalf("worker declaration count is not one:\n%s", written)
	}
	sessionRoot := filepath.Join(project, defaultCoopRoot, "collab")
	stateDir, err := launchStateDir()
	if err != nil {
		t.Fatal(err)
	}
	store, err := launch.OpenSessionTrustStore(stateDir, project, "", sessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	if _, trusted, err := store.LoadForDigest(first.DeclarationDigest); err != nil || !trusted {
		t.Fatalf("confirmed digest is not trusted for the next plain launch: %t, %v", trusted, err)
	}
	clone := t.TempDir()
	if err := os.Mkdir(filepath.Join(clone, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(clone, setupConfigPath), written, 0o600); err != nil {
		t.Fatal(err)
	}
	cloneStore, err := launch.OpenSessionTrustStore(stateDir, clone, "", sessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	if _, trusted, err := cloneStore.LoadForDigest(first.DeclarationDigest); err != nil || trusted {
		t.Fatalf("declaration clone inherited trust: %t, %v", trusted, err)
	}
	failureText, _, err := captureEnvOutput(t, func() error { return writeLaunchSeatAddText(first) })
	if err != nil || !strings.Contains(failureText, "Commit .amq/launch.json before retrying") || !strings.Contains(failureText, "Retry:") {
		t.Fatalf("failure text = %q, error=%v", failureText, err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(sessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(sessionRoot, identity)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := launch.LoadBinding(root)
	if err != nil {
		t.Fatal(err)
	}
	binding.Resources.Resources = append(binding.Resources.Resources, launch.ResourceIdentity{Agent: "worker", OpaqueID: "tmux:v1:pane:%99"})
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
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	var second launchSeatAddResult
	_, _, _ = captureEnvOutput(t, func() error {
		var err error
		second, err = executeLaunchSeatAdd(options)
		return err
	})
	if second.ExitCode != 0 || second.Outcome != string(launch.OutcomeNoAction) || second.DeclarationWritten {
		t.Fatalf("retry result = %+v, want successful no_action", second)
	}
	after, err := os.ReadFile(declaration)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(after, []byte(`"handle":"worker"`)) != 1 || string(after) != string(written) {
		t.Fatalf("retry duplicated or changed declaration:\n%s", after)
	}
}
