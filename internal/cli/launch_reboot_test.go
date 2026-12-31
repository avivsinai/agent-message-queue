//go:build darwin || linux

package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// The terminal backend owns only in-memory leaves. Registration, trust,
// conversation planning, binding publication, and batch dispatch are real.
type rebootFixtureBackend struct {
	launch.Commands
	created         int
	conversationIDs []string
	inspect         launch.InspectStatus
	verifyErr       string
	missing         []launch.GhosttySeatEvidence
	focused         int
	focusITermTab   bool
	afterCreate     func(launch.CreateRequest)
	backend         string
	// joinLost returns the layout of a join without the joined seats.
	joinLost bool
}

func (b *rebootFixtureBackend) launcher() string {
	if b.backend != "" {
		return b.backend
	}
	return launch.LauncherTMux
}
func (b *rebootFixtureBackend) Detect() launch.DetectResult {
	profile := launch.TmuxProfile()
	if b.launcher() == launch.LauncherGhostty {
		profile = launch.RexProfile()
		profile.Backend = launch.LauncherGhostty
	}
	return launch.DetectResult{Available: true, Profile: profile, Effective: profile.Capabilities, HostIdentity: "host:test", InstanceIdentity: "socket:test"}
}
func (b *rebootFixtureBackend) Inspect(launch.InspectRequest) (launch.InspectResult, error) {
	status := b.inspect
	if status == "" {
		status = launch.InspectAbsent
	}
	return launch.InspectResult{Status: status, MissingSeats: b.missing}, nil
}
func (b *rebootFixtureBackend) Focus(req launch.FocusRequest) (launch.FocusResult, error) {
	b.focused++
	b.focusITermTab = req.ITermTab
	return launch.FocusResult{Outcome: launch.OutcomeAttached}, nil
}
func (b *rebootFixtureBackend) VerifyTerminalsAbsent(context.Context, launch.BindingRecord) error {
	if b.verifyErr != "" {
		return fmt.Errorf("%s", b.verifyErr)
	}
	return nil
}
func (b *rebootFixtureBackend) Create(r launch.CreateRequest) (launch.CreateResult, error) {
	b.created++
	if b.afterCreate != nil {
		b.afterCreate(r)
	}
	b.conversationIDs = append(b.conversationIDs, r.Plan.Agents[0].ConversationID)
	d := b.Detect()
	nonce := r.Plan.Agents[0].LaunchNonce
	resources := []launch.ResourceIdentity{{OpaqueID: "tmux:v1:pane:%1", Agent: "claude"}}
	if b.launcher() == launch.LauncherGhostty {
		resources = []launch.ResourceIdentity{{OpaqueID: "ghostty:v1:terminal:AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA", Agent: "claude"}}
	}
	if r.JoinBinding != nil {
		nonce = r.JoinBinding.LaunchNonce
		resources = slices.Clone(r.JoinBinding.Resources.Resources)
	}
	if r.JoinBinding != nil && !b.joinLost {
		for _, agent := range r.Plan.Agents {
			resources = append(resources, launch.ResourceIdentity{OpaqueID: fmt.Sprintf("tmux:v1:pane:%%%d", len(resources)+1), Agent: agent.Handle})
		}
	}
	return launch.CreateResult{Outcome: launch.OutcomeCreated, Profile: d.Profile.Identity(), Binding: launch.BindingRecord{
		Version: launch.BindingVersion, Backend: b.launcher(), LaunchNonce: nonce,
		Profile: d.Profile.Identity(), HostIdentity: d.HostIdentity, InstanceIdentity: d.InstanceIdentity,
		Resources: launch.ResourceIdentitySet{Version: launch.ResourceSetVersion, Resources: resources},
	}}, nil
}

// Use the real generated Claude carriers without spawning a provider for detection.
type rebootClaudeAdapter struct{ *launch.ClaudeAdapter }

func (rebootClaudeAdapter) Capabilities(context.Context) launch.AdapterCapabilities {
	return launch.AdapterCapabilities{Provider: launch.ClaudeProvider, Mode: launch.AdapterModeMint, Available: true, Fresh: true, Resume: true, ProviderVersion: "test"}
}

func prepareRebootSession(t *testing.T, project, session, boot string) (generation, conversationID string) {
	t.Helper()
	return prepareRebootSessionOnBackend(t, project, session, boot, launch.LauncherTMux)
}

func prepareRebootSessionOnBackend(t *testing.T, project, session, boot, launcher string) (generation, conversationID string) {
	t.Helper()
	t.Chdir(project)
	cfg, _, err := loadProjectLaunchConfig()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(project, defaultCoopRoot, session)
	id, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(path, id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	req, err := sessionLaunchRequest(project, session, root, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if req.Preflight != nil {
		if err := req.Preflight(); err != nil {
			// Re-entry fixtures model a declared record left by an older launch.
			// Seed that historical binding directly, then test the real CLI guard.
			req.Preflight = nil
		}
	}
	req.Launcher = launcher
	req.ConfirmTrust = func(launch.Plan, string) (bool, error) { return true, nil }
	first, err := launch.Reconcile(req)
	if err != nil || first.Outcome != launch.OutcomeCreated {
		t.Fatalf("seed %s: %+v, %v", session, first, err)
	}
	binding, err := launch.LoadBinding(root)
	if err != nil {
		t.Fatal(err)
	}
	if !launch.IsBootUUID(binding.BootID) {
		t.Skip("host lacks comparable boot UUID")
	}
	generation = binding.EffectiveGeneration()
	lease, err := launch.AcquireLease(root, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("claude"); err != nil {
		t.Fatal(err)
	}
	if boot != "current" {
		binding.BootID = boot
	}
	if err := launch.WriteBinding(root, lease, binding); err != nil {
		t.Fatal(err)
	}
	record := launch.ConversationRecord{Version: launch.ConversationVersion, Handle: "claude", State: launch.CaptureReady, LaunchNonce: binding.LaunchNonce, Identity: launch.ConversationIdentity{Provider: "claude", ID: binding.LaunchNonce}, ExecutionEvidence: &launch.ConversationExecutionEvidence{Backend: binding.Backend, Profile: binding.Profile, Outcome: launch.OutcomeCreated, LaunchNonce: binding.LaunchNonce, ConversationID: binding.LaunchNonce}}
	if err := launch.WriteConversation(root, lease, record); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	if session == "untrusted" {
		if err := os.Remove(req.TrustStore.Path()); err != nil {
			t.Fatal(err)
		}
	}
	return generation, binding.LaunchNonce
}

// Review finding: maintainer request. Refused launch arguments are named by
// position and option.
func TestLaunchResumeNamesRefusedArgumentByPositionAndOption(t *testing.T) {
	_, _, root := prepareDelegatedResumeCLI(t)
	project := filepath.Dir(filepath.Dir(root))
	cfg, _, err := loadProjectLaunchConfig()
	if err != nil {
		t.Fatal(err)
	}
	const value = "made-up-value-123"
	cfg.Agents[0].Command = []string{"claude", "--model", "sonnet", "--api-" + "key=" + value}
	data, err := launch.MarshalProjectConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, setupConfigPath), data, 0o600); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"--session", "collab", "--resume-only", "--json"})
	})
	var report launch.ReconcileResult
	if GetExitCode(err) != ExitActionRequired || json.Unmarshal([]byte(stdout), &report) != nil || len(report.Agents) != 1 {
		t.Fatalf("resume stdout = %q, stderr = %q, error = %v", stdout, stderr, err)
	}
	output := stdout + stderr
	if !strings.Contains(output, "argument 3 (--api-key) is not allowed") {
		t.Fatalf("resume output = %q, want argument position and option", output)
	}
	if strings.Contains(output, value) {
		t.Fatalf("resume output contains the argument value: %q", output)
	}
}

func endRebootSessionProcess(t *testing.T, project, session string) {
	t.Helper()
	endRebootSeatProcess(t, project, session, "claude")
}

func endRebootSeatProcess(t *testing.T, project, session, handle string) {
	t.Helper()
	path := filepath.Join(project, defaultCoopRoot, session)
	id, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(path, id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	binding, err := launch.LoadBinding(root)
	if err != nil {
		t.Fatal(err)
	}
	ticket, err := launch.LoadExecutionTicket(root, handle)
	if err != nil {
		t.Fatal(err)
	}
	holder := launch.LocalHolder(2147483647, "ended", binding.BootID)
	ticket.ProviderProcess = nil
	ticket.ExecutionProcess = &holder
	if ticket.TmuxPane != nil {
		ticket.TmuxPane.Exec = holder
	}
	if ticket.GhosttySeat != nil {
		ticket.GhosttySeat.Holder = &holder
	}
	lease, err := launch.AcquireLease(root, binding.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles(handle); err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteExecutionTicket(root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
}

func TestExecIdentityPublishHelper(t *testing.T) {
	if os.Getenv("AMQ_TEST_EXEC_PUBLISH") != "1" {
		return
	}
	binary := os.Getenv("AMQ_TEST_EXEC_BINARY")
	if binary == "" {
		binary = os.Getenv("AMQ_TEST_EXEC_HARNESS")
	}
	if os.Getenv("AMQ_TEST_EXEC_RUN_COOP") == "1" {
		sentinel := errors.New("exec sentinel")
		coopExecProcess = func(string, []string, []string) error { return sentinel }
		args := []string{"--root", os.Getenv("AMQ_TEST_EXEC_ROOT"), "--me", os.Getenv("AMQ_TEST_EXEC_ME"), "--no-wake", "--named=false", "-y", binary}
		if os.Getenv("AMQ_TEST_EXEC_MANAGED") == "1" {
			rootPath := os.Getenv("AMQ_TEST_EXEC_ROOT")
			id, err := fsq.SnapshotDeliveryRoot(rootPath)
			if err != nil {
				t.Fatal(err)
			}
			root, err := fsq.OpenDeliveryRoot(rootPath, id)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			ticket, err := launch.LoadExecutionTicket(root, os.Getenv("AMQ_TEST_EXEC_ME"))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Setenv(launch.InternalLaunchNonceEnv, ticket.LaunchNonce); err != nil {
				t.Fatal(err)
			}
			args = []string{"--root", rootPath, "--me", ticket.Handle, "--no-wake", "--named=false", "--managed-no-wake-reason", "test", binary}
			args = append(args, ticket.TargetArgv[1:]...)
		} else if filepath.Base(binary) == "amq-acp" {
			args = append(args, "host", "--", "claude")
		}
		if err := runCoopExec(args); !errors.Is(err, sentinel) {
			t.Fatalf("runCoopExec: %v", err)
		}
	} else {
		resolved := os.Getenv("AMQ_TEST_EXEC_RESOLVED")
		if resolved == "" {
			resolved = binary
		}
		if err := recordExecIdentity(resolved, os.Environ()); err != nil {
			t.Fatal(err)
		}
	}
	if ready := os.Getenv("AMQ_TEST_EXEC_READY"); ready != "" {
		if err := os.WriteFile(ready, []byte("ready"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if os.Getenv("AMQ_TEST_EXEC_WAIT") == "1" {
		time.Sleep(30 * time.Second)
	}
}

func publishExecIdentityChild(t *testing.T, harness string, identity harnessidentity.Identity, wait bool, binary ...string) {
	t.Helper()
	ready := filepath.Join(t.TempDir(), "published")
	executable := harness
	if len(binary) > 0 {
		executable = binary[0]
	}
	resolved := ""
	if len(binary) > 1 {
		resolved = binary[1]
	}
	runCoop, managed := "", ""
	if len(binary) > 2 && binary[2] == "coop" {
		runCoop = "1"
	}
	if len(binary) > 3 && binary[3] == "managed" {
		managed = "1"
	}
	command := exec.Command(os.Args[0], "-test.run=^TestExecIdentityPublishHelper$")
	command.Env = append(os.Environ(), "AMQ_TEST_EXEC_PUBLISH=1", "AMQ_TEST_EXEC_HARNESS="+harness, "AMQ_TEST_EXEC_BINARY="+executable, "AMQ_TEST_EXEC_RESOLVED="+resolved, "AMQ_TEST_EXEC_READY="+ready, "AMQ_TEST_EXEC_RUN_COOP="+runCoop, "AMQ_TEST_EXEC_MANAGED="+managed, "AMQ_TEST_EXEC_ROOT="+identity.Root, "AMQ_TEST_EXEC_ME="+identity.Me)
	if wait {
		command.Env = append(command.Env, "AMQ_TEST_EXEC_WAIT=1")
	}
	for key, value := range identity.Env() {
		command.Env = append(command.Env, key+"="+value)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	if wait {
		t.Cleanup(func() {
			_ = command.Process.Kill()
			_, _ = command.Process.Wait()
		})
	} else {
		if err := command.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	// Review finding: a real coop exec child exceeded the one-second ready budget under load.
	for range 1000 {
		if _, err := os.Stat(ready); err == nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("exec identity child did not publish")
}

func TestLaunchResumeAllNoDeclarationAndNoBindingSkips(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	declaration := filepath.Join(project, ".amq", "launch.json")
	if err := os.Remove(declaration); err != nil {
		t.Fatal(err)
	}
	out, _, err := captureEnvOutput(t, func() error { return runLaunch([]string{"resume", "--all", "--json"}) })
	var report struct{ Sessions []resumeRow }
	if err != nil || json.Unmarshal([]byte(out), &report) != nil || len(report.Sessions) != 1 {
		t.Fatalf("resume = %s, %v", out, err)
	}
	if row := report.Sessions[0]; row.Status != "skipped" || row.Reason != "no_binding" {
		t.Fatalf("row = %+v, want skipped/no_binding", row)
	}
	if _, err := os.Stat(declaration); !os.IsNotExist(err) {
		t.Fatalf("resume recreated declaration: %v", err)
	}
}

func prepareDelegatedResumeCLI(t *testing.T, policies ...launch.ResumePolicy) (string, *rebootFixtureBackend, string) {
	project, _ := launchCLIFixture(t, "collab")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
		return map[string]launch.HarnessAdapter{"claude": rebootClaudeAdapter{launch.NewClaudeAdapter("claude")}}, nil
	}
	backend := &rebootFixtureBackend{inspect: launch.InspectPresent}
	launchBackends = func() map[string]launch.Backend {
		return map[string]launch.Backend{launch.LauncherTMux: backend, launch.LauncherGhostty: backend}
	}
	if len(policies) > 0 {
		cfg, _, err := loadProjectLaunchConfig()
		if err != nil {
			t.Fatal(err)
		}
		cfg.Agents[0].ResumePolicy = policies[0]
		data, err := launch.MarshalProjectConfig(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(project, setupConfigPath), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const oldBoot = "f1421125-ef57-4914-b4e9-4bf2d1d08950"
	generation, _ := prepareRebootSession(t, project, "collab", oldBoot)
	root := filepath.Join(project, defaultCoopRoot, "collab")
	bindingPath := filepath.Join(root, "meta", "launch", "binding.json")
	raw, err := os.ReadFile(bindingPath)
	if err != nil {
		t.Fatal(err)
	}
	var binding launch.BindingRecord
	if err := json.Unmarshal(raw, &binding); err != nil {
		t.Fatal(err)
	}
	const terminal = "019C5A10-75D8-7EEF-8DB7-000000000201"
	binding.Backend = launch.LauncherGhostty
	binding.Resources = launch.ResourceIdentitySet{Version: launch.ResourceSetVersion, Resources: []launch.ResourceIdentity{{OpaqueID: "ghostty:v1:terminal:" + terminal, Agent: "claude"}}}
	raw, err = json.Marshal(binding)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bindingPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	ticketPath := filepath.Join(root, "meta", "launch", "executions", "claude.json")
	raw, err = os.ReadFile(ticketPath)
	if err != nil {
		t.Fatal(err)
	}
	var ticket map[string]any
	if err := json.Unmarshal(raw, &ticket); err != nil {
		t.Fatal(err)
	}
	holder := launch.LocalHolder(os.Getpid(), "previous process start", oldBoot)
	ticket["backend"] = launch.LauncherGhostty
	ticket["recover_exited_seat"] = true
	delete(ticket, "tmux_pane")
	delete(ticket, "seat_layout_nonce")
	delete(ticket, "seat_resource")
	ticket["ghostty_seat"] = map[string]any{"layout": binding.LaunchNonce, "terminal": terminal, "holder": holder}
	raw, err = json.Marshal(ticket)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ticketPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return generation, backend, root
}

func TestLaunchResumeAllPreviewsPreviousBootSeatRecoveryWithoutClaimingAttach(t *testing.T) {
	generation, backend, _ := prepareDelegatedResumeCLI(t)
	for _, targeted := range []bool{false, true} {
		args := []string{"--all", "--dry-run", "--json"}
		if targeted {
			args = []string{"resume", "--session", "collab", "--if-generation", generation, "--dry-run", "--json"}
		}
		out, _, err := captureEnvOutput(t, func() error {
			if targeted {
				return runLaunch(args)
			}
			return runLaunchResumeAll(args)
		})
		var report struct{ Sessions []resumeRow }
		if err != nil || json.Unmarshal([]byte(out), &report) != nil || len(report.Sessions) != 1 {
			t.Fatalf("targeted=%t dry-run = %s, %v", targeted, out, err)
		}
		row := report.Sessions[0]
		if row.Status != "eligible" || row.Reason != "recovery_not_previewed" || backend.focused != 0 {
			t.Fatalf("targeted=%t dry-run row = %+v, focuses = %d", targeted, row, backend.focused)
		}
	}
}

// Regression (cxgm.5 review): the delegated dry run previewed a fresh seat as
// eligible even though the real one-seat recovery refuses it.
func TestLaunchResumeAllDryRunRefusesFreshSeatRecovery(t *testing.T) {
	_, _, _ = prepareDelegatedResumeCLI(t, launch.ResumeFresh)
	out, _, err := captureEnvOutput(t, func() error { return runLaunchResumeAll([]string{"--all", "--dry-run", "--json"}) })
	var report struct{ Sessions []resumeRow }
	if GetExitCode(err) != ExitActionRequired || json.Unmarshal([]byte(out), &report) != nil || len(report.Sessions) != 1 {
		t.Fatalf("fresh delegated dry-run = %s, %v", out, err)
	}
	row := report.Sessions[0]
	if row.Status != "action_required" || row.Reason != launch.RebootReasonSeatRecoveryUnavailable ||
		!strings.Contains(row.Remedy, "exit the other seats") || !strings.Contains(row.Remedy, "amq launch close --session collab") {
		t.Fatalf("fresh delegated dry-run row = %+v", row)
	}
}

func TestLaunchResumeAllPreviewsStrictSubsetRecovery(t *testing.T) {
	_, backend, _ := prepareDelegatedResumeCLI(t)
	backend.inspect = launch.InspectUnknown
	backend.missing = []launch.GhosttySeatEvidence{{Handle: "claude", TabGroup: "restored-window"}}
	out, _, err := captureEnvOutput(t, func() error { return runLaunchResumeAll([]string{"--all", "--dry-run", "--json"}) })
	var report struct{ Sessions []resumeRow }
	if err != nil || json.Unmarshal([]byte(out), &report) != nil || len(report.Sessions) != 1 {
		t.Fatalf("strict-subset dry-run = %s, %v", out, err)
	}
	if row := report.Sessions[0]; row.Status != "eligible" || row.Reason != "recovery_not_previewed" {
		t.Fatalf("strict-subset row = %+v", row)
	}
}

func TestLaunchResumeAllRejectsFocusOnlyDelegatedRecovery(t *testing.T) {
	_, backend, root := prepareDelegatedResumeCLI(t)
	seedResumeTestWake(t, root)
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		return wakeProcessInfo{PID: pid, Running: true, StartToken: "12345", BootID: "11111111-1111-1111-1111-111111111111", Executable: "amq"}
	})
	out, _, err := captureEnvOutput(t, func() error { return runLaunch([]string{"resume", "--all", "--json"}) })
	var report struct{ Sessions []resumeRow }
	if GetExitCode(err) != ExitActionRequired || json.Unmarshal([]byte(out), &report) != nil || len(report.Sessions) != 1 {
		t.Fatalf("apply = %s, %v", out, err)
	}
	row := report.Sessions[0]
	if row.Status != "action_required" || row.Reason != "seat_recovery_unavailable" || backend.focused != 0 || len(row.Seats) != 1 || row.Seats[0].Status != "not_attempted" {
		t.Fatalf("apply row = %+v, focuses = %d", row, backend.focused)
	}
}

func prepareLiveRecoveredBootCLI(t *testing.T) (*rebootFixtureBackend, *fsq.DeliveryRoot, launch.BindingRecord, launch.HolderIdentity) {
	t.Helper()
	_, backend, rootPath := prepareDelegatedResumeCLI(t)
	id, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(rootPath, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	ticket, err := launch.LoadExecutionTicket(root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	ticket.GhosttySeat.Holder = &holder
	lease, err := launch.AcquireLease(root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err = lease.LockHandles("claude"); err != nil {
		t.Fatal(err)
	}
	if err = launch.WriteExecutionTicket(root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err = lease.Release(); err != nil {
		t.Fatal(err)
	}
	before, err := launch.LoadBinding(root)
	if err != nil {
		t.Fatal(err)
	}
	return backend, root, before, holder
}

func TestLaunchResumeAllHealsRecoveredBootOnApplyOnly(t *testing.T) {
	backend, root, before, holder := prepareLiveRecoveredBootCLI(t)
	out, _, err := captureEnvOutput(t, func() error { return runLaunchResumeAll([]string{"--all", "--dry-run", "--json"}) })
	if GetExitCode(err) != 0 {
		t.Fatalf("dry-run = %s, %v", out, err)
	}
	if got, _ := launch.LoadBinding(root); got.BootID != before.BootID {
		t.Fatalf("dry-run healed binding boot to %q", got.BootID)
	}
	out, _, err = captureEnvOutput(t, func() error { return runLaunch([]string{"resume", "--all", "--json"}) })
	if GetExitCode(err) != 0 || backend.focused != 0 {
		t.Fatalf("apply = %s, %v; focuses=%d", out, err, backend.focused)
	}
	if got, _ := launch.LoadBinding(root); got.BootID != holder.BootID {
		t.Fatalf("apply binding boot = %q, want %q", got.BootID, holder.BootID)
	}
}

func TestLaunchResumeClosedGateDoesNotHeal(t *testing.T) {
	_, root, before, _ := prepareLiveRecoveredBootCLI(t)
	if err := zapgate.SlotAdd(root.Base(), t.TempDir(), "e", "i"); err != nil {
		t.Fatal(err)
	}
	if err := zapgate.Pause(root.Base()); err != nil {
		t.Fatal(err)
	}
	out, _, err := captureEnvOutput(t, func() error { return runLaunch([]string{"resume", "--all", "--json"}) })
	if GetExitCode(err) == 0 {
		t.Fatalf("closed gate resume = %s, %v; want refusal", out, err)
	}
	if strings.Contains(out, "ZAP_UNADMITTED") {
		t.Fatalf("heal reached the binding write before admission: %s", out)
	}
	if got, _ := launch.LoadBinding(root); got.BootID != before.BootID {
		t.Fatalf("closed gate changed binding boot to %q", got.BootID)
	}
}

func TestLaunchResumePausedGateKeepsRecoveryRefusal(t *testing.T) {
	_, _, rootPath := prepareDelegatedResumeCLI(t)
	id, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(rootPath, id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	ticket, err := launch.LoadExecutionTicket(root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	ticket.State = launch.ExecutionPending
	ticket.GhosttySeat.Holder = nil
	lease, err := launch.AcquireLease(root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err = lease.LockHandles("claude"); err != nil {
		t.Fatal(err)
	}
	if err = launch.WriteExecutionTicket(root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err = lease.Release(); err != nil {
		t.Fatal(err)
	}
	before, err := launch.LoadBinding(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := zapgate.SlotAdd(root.Base(), t.TempDir(), "e", "i"); err != nil {
		t.Fatal(err)
	}
	if err := zapgate.Pause(root.Base()); err != nil {
		t.Fatal(err)
	}
	out, _, err := captureEnvOutput(t, func() error { return runLaunch([]string{"resume", "--all", "--json"}) })
	var report struct{ Sessions []resumeRow }
	if GetExitCode(err) != ExitActionRequired || json.Unmarshal([]byte(out), &report) != nil || len(report.Sessions) != 1 {
		t.Fatalf("paused recovery refusal = %s, %v", out, err)
	}
	if got := report.Sessions[0]; got.Status != "action_required" || got.Reason != "seat_recovery_unavailable" {
		t.Fatalf("paused recovery refusal row = %+v", got)
	}
	if got, _ := launch.LoadBinding(root); got.BootID != before.BootID {
		t.Fatalf("paused recovery refusal changed boot to %q", got.BootID)
	}
}

func TestLaunchResumePausedNoWriteSessionSkips(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	backend := &rebootFixtureBackend{inspect: launch.InspectPresent}
	launchBackends = func() map[string]launch.Backend {
		return map[string]launch.Backend{launch.LauncherTMux: backend, launch.LauncherGhostty: backend}
	}
	prepareRebootSession(t, project, "collab", "current")
	base := filepath.Join(project, defaultCoopRoot, "collab")
	if err := zapgate.SlotAdd(base, t.TempDir(), "e", "i"); err != nil {
		t.Fatal(err)
	}
	if err := zapgate.Pause(base); err != nil {
		t.Fatal(err)
	}
	out, _, err := captureEnvOutput(t, func() error { return runLaunch([]string{"resume", "--all", "--json"}) })
	var report struct{ Sessions []resumeRow }
	if GetExitCode(err) != 0 || json.Unmarshal([]byte(out), &report) != nil || len(report.Sessions) != 1 {
		t.Fatalf("paused no-write resume = %s, %v", out, err)
	}
	if report.Sessions[0].Status != "skipped" || report.Sessions[0].Reason != "layout_present" || backend.focused != 0 {
		t.Fatalf("paused no-write row = %+v, focuses=%d", report.Sessions[0], backend.focused)
	}
}

func TestLaunchResumeStaleGenerationDoesNotHeal(t *testing.T) {
	_, root, before, _ := prepareLiveRecoveredBootCLI(t)
	out, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"resume", "--session", "collab", "--if-generation", "00000000-0000-0000-0000-000000000099", "--json"})
	})
	if GetExitCode(err) != ExitActionRequired {
		t.Fatalf("stale-generation resume = %s, %v; want exit 6", out, err)
	}
	if got, _ := launch.LoadBinding(root); got.BootID != before.BootID {
		t.Fatalf("stale generation changed binding boot to %q", got.BootID)
	}
}

func TestLaunchResumeAllUnsupportedSeatFailsOtherwiseHealthySession(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
		return map[string]launch.HarnessAdapter{"claude": rebootClaudeAdapter{launch.NewClaudeAdapter("claude")}}, nil
	}
	cfg, _, err := loadProjectLaunchConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Agents = append(cfg.Agents, launch.ProjectAgentConfig{Handle: "codex", Adapter: "codex", Command: []string{"codex"}, ResumePolicy: launch.ResumeEnabled})
	data, err := launch.MarshalProjectConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, setupConfigPath), data, 0o600); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(project, defaultCoopRoot, "collab")
	if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
		t.Fatal(err)
	}
	backend := &rebootFixtureBackend{}
	launchBackends = func() map[string]launch.Backend { return map[string]launch.Backend{launch.LauncherTMux: backend} }
	prepareRebootSession(t, project, "collab", "f1421125-ef57-4914-b4e9-4bf2d1d08950")
	seedResumeTestWake(t, root)
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		return wakeProcessInfo{PID: pid, Running: true, StartToken: "12345", BootID: "11111111-1111-1111-1111-111111111111", Executable: "amq"}
	})
	out, _, err := captureEnvOutput(t, func() error { return runLaunch([]string{"resume", "--all", "--json"}) })
	var report struct{ Sessions []resumeRow }
	if GetExitCode(err) != ExitActionRequired || json.Unmarshal([]byte(out), &report) != nil || len(report.Sessions) != 1 {
		t.Fatalf("resume = %s, %v", out, err)
	}
	row := report.Sessions[0]
	if row.Status != "action_required" || row.Reason != "seat_not_ready" || len(row.Seats) != 2 {
		t.Fatalf("row = %+v", row)
	}
	if row.Seats[0].Status != "ready" || row.Seats[1].Status != "failed" || !strings.Contains(row.Seats[1].Reason, "adapter_not_registered") {
		t.Fatalf("seats = %+v", row.Seats)
	}
}

func TestLaunchResumeSessionRequiresExactGeneration(t *testing.T) {
	for _, test := range []struct {
		name              string
		changedGeneration bool
		sameBoot          bool
	}{
		{name: "happy path"},
		{name: "changed generation", changedGeneration: true},
		{name: "same boot absence keeps its reason", sameBoot: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			project, _ := launchCLIFixture(t, "collab", "other")
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
				return map[string]launch.HarnessAdapter{"claude": rebootClaudeAdapter{launch.NewClaudeAdapter("claude")}}, nil
			}
			backend := &rebootFixtureBackend{}
			launchBackends = func() map[string]launch.Backend { return map[string]launch.Backend{launch.LauncherTMux: backend} }
			boot := "f1421125-ef57-4914-b4e9-4bf2d1d08950"
			if test.sameBoot {
				boot = "current"
			}
			generation, conversationID := prepareRebootSession(t, project, "collab", boot)
			// Review found resume could not write its journal on an open registered family.
			if !test.changedGeneration && !test.sameBoot {
				base := filepath.Join(project, defaultCoopRoot)
				if err := os.WriteFile(filepath.Join(base, "meta", "config.json"), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := zapgate.SlotAdd(base, t.TempDir(), "e", "i"); err != nil {
					t.Fatal(err)
				}
			}
			requested := generation
			if test.changedGeneration {
				requested = "changed-generation"
			}
			created := backend.created
			out, _, err := captureEnvOutput(t, func() error {
				return runLaunch([]string{"resume", "--session", "collab", "--if-generation", requested, "--json"})
			})
			var report struct{ Sessions []resumeRow }
			if json.Unmarshal([]byte(out), &report) != nil || len(report.Sessions) != 1 {
				t.Fatalf("output = %q, error = %v", out, err)
			}
			row := report.Sessions[0]
			if test.changedGeneration || test.sameBoot {
				wantReason := "binding_changed"
				if test.sameBoot {
					// Review of this change: the exact generation does not hide a same-boot refusal.
					wantReason = "layout_absent_same_boot"
				}
				if GetExitCode(err) != ExitActionRequired || row.Status != "action_required" || row.Reason != wantReason || backend.created != created {
					t.Fatalf("refusal = %+v, creates = %d, error = %v, want reason %q", row, backend.created, err, wantReason)
				}
				return
			}
			if err != nil || row.Status != "started" || backend.created != created+1 {
				t.Fatalf("resume = %+v, creates = %d, error = %v", row, backend.created, err)
			}
			if got := backend.conversationIDs[len(backend.conversationIDs)-1]; got != conversationID {
				t.Fatalf("resumed conversation = %q, want saved %q", got, conversationID)
			}
		})
	}
}

// Review of PR #2022: a targeted skip must not report success.
func TestLaunchResumeSessionRefusesSkippedStates(t *testing.T) {
	for _, test := range []struct {
		name, reason string
		prepare      bool
		remedy       string
		verifyErr    string
	}{
		{name: "layout already present", reason: "layout_present", prepare: true},
		// agent-message-queue-cxgm.4: the row did not name the way back.
		{name: "session of another host", reason: "foreign_host", prepare: true, remedy: "amq launch --session collab --launcher tmux --rebind --resume-only"},
		{name: "closed session", reason: "no_binding"},
		{name: "multiline remedy", reason: "terminal_absence_unverified", prepare: true, remedy: "second line", verifyErr: "tmux: first line\nsecond line"},
	} {
		t.Run(test.name, func(t *testing.T) {
			project, _ := launchCLIFixture(t, "collab")
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
				return map[string]launch.HarnessAdapter{"claude": rebootClaudeAdapter{launch.NewClaudeAdapter("claude")}}, nil
			}
			backend := &rebootFixtureBackend{verifyErr: test.verifyErr}
			launchBackends = func() map[string]launch.Backend { return map[string]launch.Backend{launch.LauncherTMux: backend} }
			generation := "generation"
			if test.prepare {
				generation, _ = prepareRebootSession(t, project, "collab", "f1421125-ef57-4914-b4e9-4bf2d1d08950")
				if test.verifyErr == "" {
					backend.inspect = launch.InspectPresent
				}
			}
			if test.reason == "foreign_host" {
				moveBindingToAnotherHost(t, filepath.Join(project, defaultCoopRoot, "collab"))
			}
			created := backend.created
			out, _, err := captureEnvOutput(t, func() error {
				return runLaunch([]string{"resume", "--session", "collab", "--if-generation", generation, "--json"})
			})
			var report struct{ Sessions []resumeRow }
			if json.Unmarshal([]byte(out), &report) != nil || len(report.Sessions) != 1 {
				t.Fatalf("output = %q, error = %v", out, err)
			}
			row := report.Sessions[0]
			if GetExitCode(err) != ExitActionRequired || row.Status != "action_required" || row.Reason != test.reason || row.Remedy == "" || !strings.Contains(row.Remedy, test.remedy) || backend.created != created {
				t.Fatalf("targeted skip = %+v, creates = %d, error = %v", row, backend.created, err)
			}
			if test.verifyErr != "" {
				text, _, textErr := captureEnvOutput(t, func() error {
					return runLaunch([]string{"resume", "--session", "collab", "--if-generation", generation})
				})
				if GetExitCode(textErr) != ExitActionRequired || !strings.Contains(text, "tmux: first line second line") || strings.Contains(text, "tmux: first line\nsecond line") {
					t.Fatalf("text remedy = %q, error = %v; want one sanitized line", text, textErr)
				}
			}
		})
	}
}

func moveBindingToAnotherHost(t *testing.T, root string) {
	t.Helper()
	path := filepath.Join(root, "meta", "launch", "binding.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	moved := strings.Replace(string(raw), `"host:test"`, `"host:old"`, 1)
	if moved == string(raw) {
		t.Fatalf("binding names no host: %s", raw)
	}
	if err := os.WriteFile(path, []byte(moved), 0o600); err != nil {
		t.Fatal(err)
	}
}

// agent-message-queue-cxgm.4: resume --all skipped a session of another host
// and no text named the command that starts it here.
func TestLaunchResumeAllNamesTheWayBackFromAnotherHost(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
		return map[string]launch.HarnessAdapter{"claude": rebootClaudeAdapter{launch.NewClaudeAdapter("claude")}}, nil
	}
	backend := &rebootFixtureBackend{}
	launchBackends = func() map[string]launch.Backend { return map[string]launch.Backend{launch.LauncherTMux: backend} }
	// The reported program is this test binary, so it must not count as the AMQ image.
	fakeAMQ := filepath.Join(bin, "amq")
	if err := os.WriteFile(fakeAMQ, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	oldAMQPath := launchAMQPath
	launchAMQPath = func() string { return fakeAMQ }
	t.Cleanup(func() { launchAMQPath = oldAMQPath })
	prepareRebootSession(t, project, "collab", "f1421125-ef57-4914-b4e9-4bf2d1d08950")
	moveBindingToAnotherHost(t, filepath.Join(project, defaultCoopRoot, "collab"))
	created := backend.created

	out, _, err := captureEnvOutput(t, func() error { return runLaunch([]string{"resume", "--all", "--json"}) })
	var report struct{ Sessions []resumeRow }
	if err != nil || json.Unmarshal([]byte(out), &report) != nil || len(report.Sessions) != 1 {
		t.Fatalf("resume = %s, %v", out, err)
	}
	row := report.Sessions[0]
	const command = "amq launch --session collab --launcher tmux --rebind --resume-only"
	if row.Status != "skipped" || row.Reason != "foreign_host" || !strings.Contains(row.Remedy, command) {
		t.Fatalf("row = %+v, want skipped/foreign_host with %q", row, command)
	}
	if out, _, err = captureEnvOutput(t, func() error { return runLaunch([]string{"resume", "--all"}) }); err != nil || !strings.Contains(out, row.Remedy) {
		t.Fatalf("text resume = %s, %v, want remedy %q", out, err, row.Remedy)
	}
	if backend.created != created {
		t.Fatalf("resume started a session of another host: %d creates", backend.created-created)
	}

	// The new pane reports its program. Without that report the launch waits out its whole deadline.
	sessionRoot := filepath.Join(project, defaultCoopRoot, "collab")
	if holder, err := launch.HolderOf(os.Getpid()); err == nil {
		backend.afterCreate = func(r launch.CreateRequest) {
			publishExecHolderAfterLeaseRelease(t, sessionRoot, "claude", r.Plan.Agents[0].LaunchNonce, holder)
		}
	}
	// The printed command starts the team here; leave answers the old resource disposition.
	launchIsTerminal = func() bool { return true }
	answers := bufio.NewReader(strings.NewReader("leave\ny\n"))
	launchInput = func() *bufio.Reader { return answers }
	if out, _, err := captureEnvOutput(t, func() error { return runLaunch(strings.Fields(command)[2:]) }); backend.created != created+1 {
		t.Fatalf("%s: creates = %d, output %s, err %v", command, backend.created-created, out, err)
	}
}

// Review of PR #2022: a targeted pin mismatch is a context error, not a
// recovery refusal.
func TestLaunchResumeSessionContextMismatchExits5(t *testing.T) {
	project, _ := launchCLIFixture(t, "collab", "other")
	t.Setenv(envBaseRoot, filepath.Join(project, defaultCoopRoot))
	t.Setenv(envSession, "collab")
	out, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"resume", "--session", "other", "--if-generation", "generation", "--json"})
	})
	var report struct{ Sessions []resumeRow }
	if json.Unmarshal([]byte(out), &report) != nil || len(report.Sessions) != 1 {
		t.Fatalf("output = %q, error = %v", out, err)
	}
	row := report.Sessions[0]
	if GetExitCode(err) != ExitContextMismatch || row.Status != "action_required" || row.Reason != "outside_session_pin" || row.Remedy == "" {
		t.Fatalf("context mismatch = %+v, error = %v, want exit %d", row, err, ExitContextMismatch)
	}
}

// Review of this change: an explicit session never expands to duplicate roots.
func TestSelectLaunchResumeRootRejectsDuplicates(t *testing.T) {
	_, err := selectLaunchResumeRoot([]launch.LaunchRoot{{Session: "collab", Root: "/one"}, {Session: "collab", Root: "/two"}}, "collab")
	if GetExitCode(err) != ExitUsage || err == nil || err.Error() != "session collab is declared by more than one root" {
		t.Fatalf("duplicate root error = %v, exit = %d", err, GetExitCode(err))
	}
}

func seedResumeTestWake(t *testing.T, root string) {
	t.Helper()
	writeWakeLockForTest(t, root, "claude", wakeLock{PID: 4242, TTY: "/dev/ttys005", Started: time.Now().UTC().Format(time.RFC3339), ProcessStart: "12345", BootID: "11111111-1111-1111-1111-111111111111", Executable: "amq", WakeMode: wakeInjectModeRaw, Generation: "resume-ready"})
}

func TestLaunchResumeAllSameBootRequiresExplicitRecovery(t *testing.T) {
	project, _ := launchCLIFixture(t, "crash", "closed", "untrusted", "unreadable", "missing")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
		return map[string]launch.HarnessAdapter{"claude": rebootClaudeAdapter{launch.NewClaudeAdapter("claude")}}, nil
	}
	backend := &rebootFixtureBackend{}
	launchBackends = func() map[string]launch.Backend { return map[string]launch.Backend{launch.LauncherTMux: backend} }
	_, conversationID := prepareRebootSession(t, project, "crash", "current")
	prepareRebootSession(t, project, "untrusted", "current")
	prepareRebootSession(t, project, "unreadable", "current")
	prepareRebootSession(t, project, "missing", "current")
	for _, session := range []string{"crash", "untrusted", "unreadable", "missing"} {
		endRebootSessionProcess(t, project, session)
	}
	ticketPath := func(session string) string {
		return filepath.Join(project, defaultCoopRoot, session, "meta", "launch", "executions", "claude.json")
	}
	if err := os.WriteFile(ticketPath("unreadable"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(ticketPath("missing")); err != nil {
		t.Fatal(err)
	}
	seedResumeTestWake(t, filepath.Join(project, defaultCoopRoot, "crash"))
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		return wakeProcessInfo{PID: pid, Running: true, StartToken: "12345", BootID: "11111111-1111-1111-1111-111111111111", Executable: "amq"}
	})
	// A coordinator can restore the exact saved plans, but cannot confirm the changed one.
	t.Setenv("CLAUDECODE", "1")
	created := backend.created
	for _, step := range []struct {
		name, crashStatus string
		args              []string
		wantCreates       int
	}{
		{name: "default refuses", crashStatus: "action_required", args: []string{"resume", "--all", "--json"}},
		{name: "dry run", crashStatus: "eligible", args: []string{"resume", "--all", "--same-boot", "--dry-run", "--json"}},
		{name: "reopen", crashStatus: "started", args: []string{"resume", "--all", "--same-boot", "--json"}, wantCreates: 1},
	} {
		t.Run(step.name, func(t *testing.T) {
			out, _, err := captureEnvOutput(t, func() error { return runLaunch(step.args) })
			var report struct{ Sessions []resumeRow }
			if GetExitCode(err) != ExitActionRequired || json.Unmarshal([]byte(out), &report) != nil || len(report.Sessions) != 5 {
				t.Fatalf("resume = %s, %v", out, err)
			}
			rows := map[string]resumeRow{}
			for _, row := range report.Sessions {
				rows[row.Session] = row
			}
			if row := rows["crash"]; row.Status != step.crashStatus {
				t.Fatal(row)
			}
			if row := rows["closed"]; row.Status != "skipped" || row.Reason != "no_binding" {
				t.Fatalf("closed binding = %+v", row)
			}
			if step.name == "default refuses" {
				if row := rows["crash"]; row.Reason != "layout_absent_same_boot" || !strings.Contains(row.Remedy, "amq launch resume --all --same-boot") {
					t.Fatalf("default same-boot refusal = %+v", row)
				}
			} else if row := rows["untrusted"]; row.Status != "action_required" || row.Reason != "untrusted_config_digest" {
				t.Fatalf("changed trust = %+v", row)
			}
			if step.name != "default refuses" {
				for _, session := range []string{"unreadable", "missing"} {
					if row := rows[session]; row.Status != "action_required" || row.Reason == "" {
						t.Fatalf("%s seat = %+v", session, row)
					}
				}
				if row := rows["missing"]; !strings.Contains(row.Remedy, "Exit every seat of this team first") || !strings.Contains(row.Remedy, "amq launch --session missing --launcher tmux --resume-only") {
					t.Fatalf("missing-ticket remedy = %+v", row)
				}
			}
			if backend.created != created+step.wantCreates {
				t.Fatalf("created %d layouts, want %d", backend.created-created, step.wantCreates)
			}
			created = backend.created
		})
	}
	if got := backend.conversationIDs[len(backend.conversationIDs)-1]; got != conversationID {
		t.Fatalf("resumed conversation = %q, want saved %q", got, conversationID)
	}
	out, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"resume", "--session", "crash", "--if-generation", "generation", "--same-boot"})
	})
	if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "--same-boot requires --all") {
		t.Fatalf("targeted same-boot = %q, %v", out, err)
	}
}

// Review finding: cover a real ended Ghostty process on a current-boot binding.
func TestLaunchResumeAllSameBootGhosttyEndedSeat(t *testing.T) {
	project, _ := launchCLIFixture(t, "crash")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
		return map[string]launch.HarnessAdapter{"claude": rebootClaudeAdapter{launch.NewClaudeAdapter("claude")}}, nil
	}
	backend := &rebootFixtureBackend{backend: launch.LauncherGhostty}
	launchBackends = func() map[string]launch.Backend { return map[string]launch.Backend{launch.LauncherGhostty: backend} }
	_, conversationID := prepareRebootSessionOnBackend(t, project, "crash", "current", launch.LauncherGhostty)
	endRebootSessionProcess(t, project, "crash")
	seedResumeTestWake(t, filepath.Join(project, defaultCoopRoot, "crash"))
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		return wakeProcessInfo{PID: pid, Running: true, StartToken: "12345", BootID: "11111111-1111-1111-1111-111111111111", Executable: "amq"}
	})
	created := backend.created
	for _, dry := range []bool{true, false} {
		args := []string{"resume", "--all", "--same-boot", "--json"}
		if dry {
			args = append(args, "--dry-run")
		}
		out, _, err := captureEnvOutput(t, func() error { return runLaunch(args) })
		var report struct{ Sessions []resumeRow }
		if err != nil || json.Unmarshal([]byte(out), &report) != nil || len(report.Sessions) != 1 {
			t.Fatalf("dry=%t: %s, %v", dry, out, err)
		}
		want := "started"
		if dry {
			want = "eligible"
		}
		if row := report.Sessions[0]; row.Status != want || row.Reason == "current_boot_seat_closed" {
			t.Fatalf("dry=%t: %+v", dry, row)
		}
	}
	if backend.created != created+1 || backend.conversationIDs[len(backend.conversationIDs)-1] != conversationID {
		t.Fatalf("created=%d conversations=%v, want one saved conversation", backend.created-created, backend.conversationIDs)
	}
}

func writeRecoveryWrapperTicket(t *testing.T, rootPath, executable string) {
	t.Helper()
	id, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(rootPath, id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	ticket, err := launch.LoadExecutionTicket(root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	ticket.Wrapper = &launch.Wrapper{Executable: executable}
	ticket.WrapperExecutableIdentity = "test-wrapper"
	ticket.Execution = &launch.PrepareExecutionOptions{WakeMode: "disabled", AuditReason: "test"}
	ticket.TargetArgv = append([]string{executable}, ticket.TargetArgv...)
	for i := range ticket.DynamicArgv {
		ticket.DynamicArgv[i].Index++
	}
	lease, err := launch.AcquireLease(root, ticket.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("claude"); err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteExecutionTicket(root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
}

func writeContainerSeatTicket(t *testing.T, rootPath string, holder launch.HolderIdentity) {
	t.Helper()
	id, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(rootPath, id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	held, err := launch.AcquireExecutionLock(root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(rootPath, "meta", "launch", "executions", "claude.lock"))
	if err != nil {
		t.Fatal(err)
	}
	lockIdentity, err := fsq.StableFileIdentityInfo(info)
	if err != nil {
		t.Fatal(err)
	}
	ticket, err := launch.LoadExecutionTicket(root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	binding, err := launch.LoadBinding(root)
	if err != nil {
		t.Fatal(err)
	}
	if holder.BootID == "" {
		holder.BootID = binding.BootID
	}
	ticket.ProviderProcess = nil
	ticket.ExecutionProcess = &holder
	ticket.ExecutionLock = lockIdentity
	if ticket.TmuxPane != nil {
		ticket.TmuxPane.Exec = holder
	}
	lease, err := launch.AcquireLease(root, binding.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("claude"); err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteExecutionTicket(root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
}

// Review finding: a same-boot container move is not a reboot, and a ticket process is not a hand restart.
func TestLaunchResumeContainerSameBootChecks(t *testing.T) {
	for _, ticketOwned := range []bool{false, true} {
		name := "managed Pi identity"
		if ticketOwned {
			name = "ticket-owned registry record"
		}
		t.Run(name, func(t *testing.T) {
			project, _ := launchCLIFixture(t, "crash")
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			binary := filepath.Join(bin, "pi")
			if ticketOwned {
				binary = filepath.Join(bin, "claude")
			}
			if err := os.WriteFile(binary, []byte("#!/bin/sh\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
				return map[string]launch.HarnessAdapter{"claude": rebootClaudeAdapter{launch.NewClaudeAdapter("claude")}}, nil
			}
			backend := &rebootFixtureBackend{}
			launchBackends = func() map[string]launch.Backend { return map[string]launch.Backend{launch.LauncherTMux: backend} }
			prepareRebootSession(t, project, "crash", "current")
			endRebootSessionProcess(t, project, "crash")
			rootPath := filepath.Join(project, defaultCoopRoot, "crash")
			rootID, err := fsq.StableTreeIdentity(rootPath)
			if err != nil {
				t.Fatal(err)
			}
			harnessName := "pi"
			if ticketOwned {
				harnessName = launch.ClaudeProvider
			}
			identity := harnessidentity.Identity{Root: rootPath, BaseRoot: rootPath, Session: "crash", Me: "claude", RootID: rootID, BaseRootID: rootID}
			publishExecIdentityChild(t, harnessName, identity, false, binary, "", "coop")
			holder := launch.HolderIdentity{PID: 2147483647, ProcessStart: "ended", PIDNamespace: "4026531999"}
			if ticketOwned {
				entries, err := harnessidentity.ExecList()
				if err != nil || len(entries) != 1 {
					t.Fatalf("ticket-owned fixture records = %d, %v", len(entries), err)
				}
				record := entries[0].Record
				record.Holder.PIDNamespace = "4026531999"
				if err := harnessidentity.ExecPublish(record); err != nil {
					t.Fatal(err)
				}
				holder = record.Holder
			} else if entries, err := harnessidentity.ExecList(); err != nil || len(entries) != 0 {
				t.Fatalf("managed Pi wrote %d registry records, %v", len(entries), err)
			}
			writeContainerSeatTicket(t, rootPath, holder)
			id, err := fsq.SnapshotDeliveryRoot(rootPath)
			if err != nil {
				t.Fatal(err)
			}
			root, err := fsq.OpenDeliveryRoot(rootPath, id)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			cfg, _, err := loadProjectLaunchConfig()
			if err != nil {
				t.Fatal(err)
			}
			req, err := sessionLaunchRequest(project, "crash", root, cfg)
			if err != nil {
				t.Fatal(err)
			}
			binding, err := launch.LoadBinding(root)
			if err != nil {
				t.Fatal(err)
			}
			req.ResumeOnly = true
			req.Launcher = launch.LauncherAuto
			req.RebootGeneration = binding.EffectiveGeneration()
			created := backend.created
			admission, err := admitZapGate(root.Base())
			if err != nil {
				t.Fatal(err)
			}
			defer admission.Release()
			req.Admission = admission
			for _, preview := range []bool{true, false} {
				mode := "apply"
				if preview {
					mode = "preview"
				}
				t.Run(mode, func(t *testing.T) {
					var result launch.ReconcileResult
					if preview {
						result, err = launch.PreviewReboot(req)
					} else {
						result, err = launch.Reconcile(req)
					}
					want := launch.OutcomeCreated
					if preview {
						want = launch.OutcomeWouldCreate
					}
					if err != nil || result.Outcome != want {
						t.Fatalf("%s %s = %+v, %v", name, mode, result, err)
					}
				})
			}
			if backend.created != created+1 {
				t.Fatalf("%s created %d layouts", name, backend.created-created)
			}
		})
	}
}

// Review finding: another container's old registry record must not block reboot recovery.
func TestLaunchResumePreviousBootSkipsOtherNamespaceRegistryRecord(t *testing.T) {
	project, _ := launchCLIFixture(t, "crash")
	bin := t.TempDir()
	binary := filepath.Join(bin, "claude")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
		return map[string]launch.HarnessAdapter{"claude": rebootClaudeAdapter{launch.NewClaudeAdapter("claude")}}, nil
	}
	backend := &rebootFixtureBackend{}
	launchBackends = func() map[string]launch.Backend { return map[string]launch.Backend{launch.LauncherTMux: backend} }
	const oldBoot = "f1421125-ef57-4914-b4e9-4bf2d1d08950"
	prepareRebootSession(t, project, "crash", oldBoot)
	endRebootSessionProcess(t, project, "crash")
	rootPath := filepath.Join(project, defaultCoopRoot, "crash")
	rootID, err := fsq.StableTreeIdentity(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	identity := harnessidentity.Identity{Root: rootPath, BaseRoot: rootPath, Session: "crash", Me: "claude", RootID: rootID, BaseRootID: rootID}
	publishExecIdentityChild(t, launch.ClaudeProvider, identity, false, binary, "", "coop")
	entries, err := harnessidentity.ExecList()
	if err != nil || len(entries) != 1 {
		t.Fatalf("container fixture records = %d, %v", len(entries), err)
	}
	record := entries[0].Record
	record.Holder.PIDNamespace = "4026531999"
	record.Holder.BootID = oldBoot
	if err := harnessidentity.ExecPublish(record); err != nil {
		t.Fatal(err)
	}
	id, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(rootPath, id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	cfg, _, err := loadProjectLaunchConfig()
	if err != nil {
		t.Fatal(err)
	}
	req, err := sessionLaunchRequest(project, "crash", root, cfg)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := launch.LoadBinding(root)
	if err != nil {
		t.Fatal(err)
	}
	req.ResumeOnly = true
	req.Launcher = launch.LauncherAuto
	req.RebootGeneration = binding.EffectiveGeneration()
	created := backend.created
	admission, err := admitZapGate(root.Base())
	if err != nil {
		t.Fatal(err)
	}
	defer admission.Release()
	req.Admission = admission
	for _, preview := range []bool{true, false} {
		name := "apply"
		if preview {
			name = "preview"
		}
		t.Run(name, func(t *testing.T) {
			var result launch.ReconcileResult
			if preview {
				result, err = launch.PreviewReboot(req)
			} else {
				result, err = launch.Reconcile(req)
			}
			want := launch.OutcomeCreated
			if preview {
				want = launch.OutcomeWouldCreate
			}
			if err != nil || result.Outcome != want {
				t.Fatalf("container record %s = %+v, %v", name, result, err)
			}
		})
	}
	if backend.created != created+1 {
		t.Fatalf("container record created %d layouts", backend.created-created)
	}
}

// Review finding: only a wrapped or uncovered identity observed after reboot blocks recovery.
func TestLaunchResumePreviousBootChecksIdentityObservedAfterBoot(t *testing.T) {
	for _, afterBoot := range []bool{true, false} {
		name := "before boot"
		if afterBoot {
			name = "after boot"
		}
		t.Run(name, func(t *testing.T) {
			project, _ := launchCLIFixture(t, "crash")
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			binary := filepath.Join(bin, "pi")
			if err := os.WriteFile(binary, []byte("#!/bin/sh\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
				return map[string]launch.HarnessAdapter{"claude": rebootClaudeAdapter{launch.NewClaudeAdapter("claude")}}, nil
			}
			backend := &rebootFixtureBackend{}
			launchBackends = func() map[string]launch.Backend { return map[string]launch.Backend{launch.LauncherTMux: backend} }
			prepareRebootSession(t, project, "crash", "f1421125-ef57-4914-b4e9-4bf2d1d08950")
			endRebootSessionProcess(t, project, "crash")
			rootPath := filepath.Join(project, defaultCoopRoot, "crash")
			rootID, err := fsq.StableTreeIdentity(rootPath)
			if err != nil {
				t.Fatal(err)
			}
			identity := harnessidentity.Identity{Root: rootPath, BaseRoot: rootPath, Session: "crash", Me: "claude", RootID: rootID, BaseRootID: rootID}
			publishExecIdentityChild(t, "pi", identity, false, binary, "", "coop")
			if entries, err := harnessidentity.ExecList(); err != nil || len(entries) != 0 {
				t.Fatalf("Pi identity wrote %d registry records, %v", len(entries), err)
			}
			id, err := fsq.SnapshotDeliveryRoot(rootPath)
			if err != nil {
				t.Fatal(err)
			}
			root, err := fsq.OpenDeliveryRoot(rootPath, id)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			if !afterBoot {
				record, err := agentidentity.ReadPinned(root, "claude")
				if err != nil {
					t.Fatal(err)
				}
				bootAt, err := launch.CurrentBootTime()
				if err != nil {
					t.Fatal(err)
				}
				record.ObservedAt = bootAt.Add(-time.Hour).UTC().Format(time.RFC3339Nano)
				if err := agentidentity.Publish(root, record); err != nil {
					t.Fatal(err)
				}
			}
			cfg, _, err := loadProjectLaunchConfig()
			if err != nil {
				t.Fatal(err)
			}
			req, err := sessionLaunchRequest(project, "crash", root, cfg)
			if err != nil {
				t.Fatal(err)
			}
			binding, err := launch.LoadBinding(root)
			if err != nil {
				t.Fatal(err)
			}
			req.ResumeOnly = true
			req.Launcher = launch.LauncherAuto
			req.RebootGeneration = binding.EffectiveGeneration()
			created := backend.created
			admission, err := admitZapGate(root.Base())
			if err != nil {
				t.Fatal(err)
			}
			defer admission.Release()
			req.Admission = admission
			for _, preview := range []bool{true, false} {
				mode := "apply"
				if preview {
					mode = "preview"
				}
				t.Run(mode, func(t *testing.T) {
					var result launch.ReconcileResult
					if preview {
						result, err = launch.PreviewReboot(req)
					} else {
						result, err = launch.Reconcile(req)
					}
					if afterBoot {
						if err != nil || result.Reason != "seat_live_or_unverified" || !strings.Contains(result.Remedy, "last started as pi") {
							t.Fatalf("post-boot Pi %s = %+v, %v", mode, result, err)
						}
						if backend.created != created {
							t.Fatalf("post-boot Pi %s created %d layouts", mode, backend.created-created)
						}
						return
					}
					want := launch.OutcomeCreated
					if preview {
						want = launch.OutcomeWouldCreate
					}
					if err != nil || result.Outcome != want {
						t.Fatalf("pre-boot Pi %s = %+v, %v", mode, result, err)
					}
				})
			}
		})
	}
}

// Review finding: a current-boot hand restart must not use the container skip.
func TestLaunchResumePreviousBootRefusesCurrentOtherNamespaceHandRestart(t *testing.T) {
	project, _ := launchCLIFixture(t, "crash")
	bin := t.TempDir()
	binary := filepath.Join(bin, "claude")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
		return map[string]launch.HarnessAdapter{"claude": rebootClaudeAdapter{launch.NewClaudeAdapter("claude")}}, nil
	}
	backend := &rebootFixtureBackend{}
	launchBackends = func() map[string]launch.Backend { return map[string]launch.Backend{launch.LauncherTMux: backend} }
	prepareRebootSession(t, project, "crash", "f1421125-ef57-4914-b4e9-4bf2d1d08950")
	endRebootSessionProcess(t, project, "crash")
	rootPath := filepath.Join(project, defaultCoopRoot, "crash")
	rootID, err := fsq.StableTreeIdentity(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	identity := harnessidentity.Identity{Root: rootPath, BaseRoot: rootPath, Session: "crash", Me: "claude", RootID: rootID, BaseRootID: rootID}
	publishExecIdentityChild(t, launch.ClaudeProvider, identity, true, binary, "", "coop")
	entries, err := harnessidentity.ExecList()
	if err != nil || len(entries) != 1 {
		t.Fatalf("current container fixture records = %d, %v", len(entries), err)
	}
	record := entries[0].Record
	record.Holder.PIDNamespace = "4026531999"
	if err := harnessidentity.ExecPublish(record); err != nil {
		t.Fatal(err)
	}
	entries, err = harnessidentity.ExecList()
	if err != nil || len(entries) != 1 {
		t.Fatalf("current container replacement records = %d, %v", len(entries), err)
	}
	id, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(rootPath, id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	cfg, _, err := loadProjectLaunchConfig()
	if err != nil {
		t.Fatal(err)
	}
	req, err := sessionLaunchRequest(project, "crash", root, cfg)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := launch.LoadBinding(root)
	if err != nil {
		t.Fatal(err)
	}
	req.ResumeOnly = true
	req.Launcher = launch.LauncherAuto
	req.RebootGeneration = binding.EffectiveGeneration()
	created := backend.created
	admission, err := admitZapGate(root.Base())
	if err != nil {
		t.Fatal(err)
	}
	defer admission.Release()
	req.Admission = admission
	for _, preview := range []bool{true, false} {
		name := "apply"
		if preview {
			name = "preview"
		}
		t.Run(name, func(t *testing.T) {
			var result launch.ReconcileResult
			if preview {
				result, err = launch.PreviewReboot(req)
			} else {
				result, err = launch.Reconcile(req)
			}
			if err != nil || result.Reason != "seat_live_or_unverified" || !strings.Contains(result.Remedy, "another container or PID namespace") {
				t.Fatalf("current container hand restart %s = %+v, %v", name, result, err)
			}
			if backend.created != created {
				t.Fatalf("current container hand restart %s created %d layouts", name, backend.created-created)
			}
		})
	}
}

// Review finding: an unbound fresh seat with no ticket never ran, unless a hand start says otherwise.
func TestLaunchResumeSameBootAllowsNeverStartedDeclaredSeat(t *testing.T) {
	for _, live := range []bool{false, true} {
		name := "never started"
		if live {
			name = "live by hand"
		}
		t.Run(name, func(t *testing.T) {
			project, _ := launchCLIFixture(t, "crash")
			bin := t.TempDir()
			binary := filepath.Join(bin, "claude")
			if err := os.WriteFile(binary, []byte("#!/bin/sh\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
				return map[string]launch.HarnessAdapter{"claude": rebootClaudeAdapter{launch.NewClaudeAdapter("claude")}}, nil
			}
			backend := &rebootFixtureBackend{}
			launchBackends = func() map[string]launch.Backend { return map[string]launch.Backend{launch.LauncherTMux: backend} }
			prepareRebootSession(t, project, "crash", "current")
			endRebootSessionProcess(t, project, "crash")
			cfg, _, err := loadProjectLaunchConfig()
			if err != nil {
				t.Fatal(err)
			}
			cfg.Agents = append(cfg.Agents, launch.ProjectAgentConfig{Handle: "helper", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: launch.ResumeFresh})
			data, err := launch.MarshalProjectConfig(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(project, setupConfigPath), data, 0o600); err != nil {
				t.Fatal(err)
			}
			rootPath := filepath.Join(project, defaultCoopRoot, "crash")
			if err := fsq.EnsureAgentDirs(rootPath, "helper"); err != nil {
				t.Fatal(err)
			}
			rootID, err := fsq.StableTreeIdentity(rootPath)
			if err != nil {
				t.Fatal(err)
			}
			if live {
				identity := harnessidentity.Identity{Root: rootPath, BaseRoot: rootPath, Session: "crash", Me: "helper", RootID: rootID, BaseRootID: rootID}
				publishExecIdentityChild(t, launch.ClaudeProvider, identity, true, binary, "", "coop")
			}
			id, err := fsq.SnapshotDeliveryRoot(rootPath)
			if err != nil {
				t.Fatal(err)
			}
			root, err := fsq.OpenDeliveryRoot(rootPath, id)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			if _, err := launch.LoadExecutionTicket(root, "helper"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("helper ticket = %v", err)
			}
			binding, err := launch.LoadBinding(root)
			if err != nil {
				t.Fatal(err)
			}
			req, err := sessionLaunchRequest(project, "crash", root, cfg)
			if err != nil {
				t.Fatal(err)
			}
			req.ResumeOnly = true
			req.AllowSameBootResume = true
			req.Launcher = launch.LauncherAuto
			req.RebootGeneration = binding.EffectiveGeneration()
			untrusted, err := launch.PreviewReboot(req)
			if err != nil || untrusted.Reason != "untrusted_config_digest" {
				t.Fatalf("fresh helper trust = %+v, %v", untrusted, err)
			}
			if err := req.TrustStore.Replace(launch.TrustRecord{SemanticDigest: untrusted.SemanticDigest}); err != nil {
				t.Fatal(err)
			}
			created := backend.created
			admission, err := admitZapGate(root.Base())
			if err != nil {
				t.Fatal(err)
			}
			defer admission.Release()
			req.Admission = admission
			for _, preview := range []bool{true, false} {
				mode := "apply"
				if preview {
					mode = "preview"
				}
				t.Run(mode, func(t *testing.T) {
					var result launch.ReconcileResult
					if preview {
						result, err = launch.PreviewReboot(req)
					} else {
						result, err = launch.Reconcile(req)
					}
					if live {
						if err != nil || result.Reason != "seat_live_or_unverified" || !strings.Contains(result.Remedy, "exit the harness for helper") {
							t.Fatalf("live fresh helper %s = %+v, %v", mode, result, err)
						}
						if backend.created != created {
							t.Fatalf("live fresh helper %s created %d layouts", mode, backend.created-created)
						}
						return
					}
					want := launch.OutcomeCreated
					if preview {
						want = launch.OutcomeWouldCreate
					}
					if err != nil || result.Outcome != want {
						t.Fatalf("never-started helper %s = %+v, %v", mode, result, err)
					}
				})
			}
		})
	}
}

// Review finding: a declared seat outside the saved binding can still be alive.
func TestLaunchResumeSameBootChecksDeclaredSeatOutsideBinding(t *testing.T) {
	project, _ := launchCLIFixture(t, "crash")
	bin := t.TempDir()
	binary := filepath.Join(bin, "claude")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
		return map[string]launch.HarnessAdapter{"claude": rebootClaudeAdapter{launch.NewClaudeAdapter("claude")}}, nil
	}
	backend := &rebootFixtureBackend{}
	launchBackends = func() map[string]launch.Backend { return map[string]launch.Backend{launch.LauncherTMux: backend} }
	cfg, _, err := loadProjectLaunchConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Agents = append(cfg.Agents, launch.ProjectAgentConfig{Handle: "helper", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: launch.ResumeEnabled})
	data, err := launch.MarshalProjectConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, setupConfigPath), data, 0o600); err != nil {
		t.Fatal(err)
	}
	rootPath := filepath.Join(project, defaultCoopRoot, "crash")
	if err := fsq.EnsureAgentDirs(rootPath, "helper"); err != nil {
		t.Fatal(err)
	}
	prepareRebootSession(t, project, "crash", "current")
	endRebootSessionProcess(t, project, "crash")
	endRebootSeatProcess(t, project, "crash", "helper")
	id, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(rootPath, id)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := launch.LoadBinding(root)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := launch.AcquireLease(root, binding.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("helper"); err != nil {
		t.Fatal(err)
	}
	helperConversation := "11111111-1111-4111-8111-111111111111"
	record := launch.ConversationRecord{Version: launch.ConversationVersion, Handle: "helper", State: launch.CaptureReady, LaunchNonce: binding.LaunchNonce, Identity: launch.ConversationIdentity{Provider: "claude", ID: helperConversation}, ExecutionEvidence: &launch.ConversationExecutionEvidence{Backend: binding.Backend, Profile: binding.Profile, Outcome: launch.OutcomeCreated, LaunchNonce: binding.LaunchNonce, ConversationID: helperConversation}}
	if err := launch.WriteConversation(root, lease, record); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	rootID, err := fsq.StableTreeIdentity(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	identity := harnessidentity.Identity{Root: rootPath, BaseRoot: rootPath, Session: "crash", Me: "helper", RootID: rootID, BaseRootID: rootID}
	publishExecIdentityChild(t, launch.ClaudeProvider, identity, true, binary, "", "coop")
	id, err = fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err = fsq.OpenDeliveryRoot(rootPath, id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	binding, err = launch.LoadBinding(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, resource := range binding.Resources.Resources {
		if resource.Agent == "helper" {
			t.Fatal("fixture unexpectedly binds helper")
		}
	}
	entries, err := harnessidentity.ExecList()
	if err != nil || len(entries) != 1 || entries[0].Record.Me != "helper" {
		t.Fatalf("helper registry records = %+v, %v", entries, err)
	}
	cfg, _, err = loadProjectLaunchConfig()
	if err != nil {
		t.Fatal(err)
	}
	req, err := sessionLaunchRequest(project, "crash", root, cfg)
	if err != nil {
		t.Fatal(err)
	}
	req.ResumeOnly = true
	req.AllowSameBootResume = true
	req.Launcher = launch.LauncherAuto
	req.RebootGeneration = binding.EffectiveGeneration()
	created := backend.created
	admission, err := admitZapGate(root.Base())
	if err != nil {
		t.Fatal(err)
	}
	defer admission.Release()
	req.Admission = admission
	for _, preview := range []bool{true, false} {
		name := "apply"
		if preview {
			name = "preview"
		}
		t.Run(name, func(t *testing.T) {
			var result launch.ReconcileResult
			if preview {
				result, err = launch.PreviewReboot(req)
			} else {
				result, err = launch.Reconcile(req)
			}
			if err != nil || result.Reason != "seat_live_or_unverified" || !strings.Contains(result.Remedy, "exit the harness for helper") {
				t.Fatalf("unbound helper %s = %+v, %v", name, result, err)
			}
			if backend.created != created {
				t.Fatalf("unbound helper %s created %d layouts", name, backend.created-created)
			}
		})
	}
}

// Review finding: wrappers hide the provider, while resolved aliases must retain it.
func TestLaunchResumeSameBootExecIdentityRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, wantRemedy, wantReason, restart string
		wrapped, alias, namedWrapper          bool
		previousBoot, damagedRegistry         bool
		damagedIdentity                       bool
		wantRecords                           int
	}{
		{name: "wrapper", wrapped: true, wantRecords: 0, wantRemedy: "behind a wrapper"},
		{name: "named wrapper", wrapped: true, namedWrapper: true, wantRecords: 1, wantRemedy: "behind a wrapper"},
		{name: "alias", alias: true, wantRecords: 1, wantRemedy: "exit the harness for claude"},
		// Review finding: the old ticket does not describe a later hand restart.
		{name: "ACP hand restart", restart: "acp", wantRecords: 0, wantRemedy: "last started as claude behind amq-acp"},
		{name: "Pi hand restart", restart: "pi", wantRecords: 0, wantRemedy: "last started as pi"},
		{name: "unknown hand restart", restart: "unknown", wantRecords: 0, wantRemedy: "last started as an unknown program"},
		// Review finding: reboot recovery and damaged registry records must fail closed.
		{name: "previous boot registry", restart: "claude", previousBoot: true, wantRecords: 1, wantRemedy: "exit the harness for claude"},
		{name: "damaged registry", restart: "claude", damagedRegistry: true, wantRecords: 1, wantReason: "runtime_unverified", wantRemedy: "The record can belong to any project on this computer. Inspect it first: a record from a newer amq needs an amq upgrade. If no running session uses it, repair or move it, then retry."},
		// Review finding: an unreadable last-identity record must fail closed with a next step.
		{name: "damaged identity", restart: "acp", damagedIdentity: true, wantRecords: 0, wantReason: "runtime_unverified", wantRemedy: "Exit every seat of this team, then run: amq launch --session crash --launcher tmux --resume-only from its project."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project, _ := launchCLIFixture(t, "crash")
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
				return map[string]launch.HarnessAdapter{"claude": rebootClaudeAdapter{launch.NewClaudeAdapter("claude")}}, nil
			}
			backend := &rebootFixtureBackend{}
			launchBackends = func() map[string]launch.Backend { return map[string]launch.Backend{launch.LauncherTMux: backend} }
			boot := "current"
			if tc.previousBoot {
				boot = "f1421125-ef57-4914-b4e9-4bf2d1d08950"
			}
			prepareRebootSession(t, project, "crash", boot)
			endRebootSessionProcess(t, project, "crash")
			rootPath := filepath.Join(project, defaultCoopRoot, "crash")
			rootID, err := fsq.StableTreeIdentity(rootPath)
			if err != nil {
				t.Fatal(err)
			}
			identity := harnessidentity.Identity{Root: rootPath, BaseRoot: rootPath, Session: "crash", Me: "claude", RootID: rootID, BaseRootID: rootID}
			binary := filepath.Join(bin, "amq-acp")
			wrapperExecutable := "/usr/bin/env"
			if tc.namedWrapper {
				binary = filepath.Join(bin, "tools", "claude")
				wrapperExecutable = binary
				if err := os.MkdirAll(filepath.Dir(binary), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			switch tc.restart {
			case "pi":
				binary = filepath.Join(bin, "pi")
			case "unknown":
				binary = filepath.Join(bin, "unregistered-script")
			case "claude":
				binary = filepath.Join(bin, "claude")
			}
			if tc.wrapped || tc.restart != "" {
				if err := os.WriteFile(binary, []byte("#!/bin/sh\n"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if tc.wrapped {
				writeRecoveryWrapperTicket(t, rootPath, wrapperExecutable)
			}
			if tc.alias {
				if err := os.MkdirAll(filepath.Join(os.Getenv("HOME"), ".amq"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), ".amq", "harnesses.json"), []byte(`{"aliases":{"claude-work":"claude","pi-work":"pi"}}`), 0o600); err != nil {
					t.Fatal(err)
				}
				binary = filepath.Join(bin, "claude-work")
				if err := os.WriteFile(binary, []byte("#!/bin/sh\n"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			managed := ""
			if tc.namedWrapper {
				managed = "managed"
			}
			publishExecIdentityChild(t, launch.ClaudeProvider, identity, true, binary, "", "coop", managed)
			entries, err := harnessidentity.ExecList()
			if err != nil || len(entries) != tc.wantRecords {
				t.Fatalf("%s publisher wrote %d records, %v", tc.name, len(entries), err)
			}
			if tc.damagedRegistry {
				dir := filepath.Join(os.Getenv("HOME"), ".amq", "exec-records", "records")
				files, err := os.ReadDir(dir)
				if err != nil || len(files) != 1 {
					t.Fatalf("registry records = %v, %v", files, err)
				}
				if err := os.WriteFile(filepath.Join(dir, files[0].Name()), []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.damagedIdentity {
				if err := os.WriteFile(filepath.Join(rootPath, "agents", "claude", "identity.json"), []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.alias {
				piBinary := filepath.Join(bin, "pi-work")
				if err := os.WriteFile(piBinary, []byte("#!/bin/sh\n"), 0o700); err != nil {
					t.Fatal(err)
				}
				publishExecIdentityChild(t, "pi", identity, true, piBinary, "", "coop")
				entries, err = harnessidentity.ExecList()
				if err != nil || len(entries) != tc.wantRecords {
					t.Fatalf("Pi alias changed record count to %d, %v", len(entries), err)
				}
			}
			id, err := fsq.SnapshotDeliveryRoot(rootPath)
			if err != nil {
				t.Fatal(err)
			}
			root, err := fsq.OpenDeliveryRoot(rootPath, id)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			cfg, _, err := loadProjectLaunchConfig()
			if err != nil {
				t.Fatal(err)
			}
			req, err := sessionLaunchRequest(project, "crash", root, cfg)
			if err != nil {
				t.Fatal(err)
			}
			binding, err := launch.LoadBinding(root)
			if err != nil {
				t.Fatal(err)
			}
			req.ResumeOnly = true
			req.AllowSameBootResume = !tc.previousBoot
			req.Launcher = launch.LauncherAuto
			req.RebootGeneration = binding.EffectiveGeneration()
			created := backend.created
			admission, err := admitZapGate(root.Base())
			if err != nil {
				t.Fatal(err)
			}
			defer admission.Release()
			req.Admission = admission
			wantReason := tc.wantReason
			if wantReason == "" {
				wantReason = "seat_live_or_unverified"
			}
			for _, preview := range []bool{true, false} {
				name := "apply"
				if preview {
					name = "preview"
				}
				t.Run(name, func(t *testing.T) {
					var result launch.ReconcileResult
					if preview {
						result, err = launch.PreviewReboot(req)
					} else {
						result, err = launch.Reconcile(req)
					}
					if err != nil || result.Reason != wantReason || !strings.Contains(result.Remedy, tc.wantRemedy) {
						t.Fatalf("%s %s = %+v, %v", tc.name, name, result, err)
					}
					if backend.created != created {
						t.Fatalf("%s %s created %d layouts", tc.name, name, backend.created-created)
					}
				})
			}
		})
	}
}

// Review finding: registry filters must ignore ended processes, other roots and other handles.
func TestLaunchResumeSameBootRegistryEligibleRows(t *testing.T) {
	project, _ := launchCLIFixture(t, "crash")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
		return map[string]launch.HarnessAdapter{"claude": rebootClaudeAdapter{launch.NewClaudeAdapter("claude")}}, nil
	}
	backend := &rebootFixtureBackend{}
	launchBackends = func() map[string]launch.Backend { return map[string]launch.Backend{launch.LauncherTMux: backend} }
	prepareRebootSession(t, project, "crash", "current")
	endRebootSessionProcess(t, project, "crash")
	root := filepath.Join(project, defaultCoopRoot, "crash")
	rootID, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	identity := harnessidentity.Identity{Root: root, BaseRoot: root, Session: "crash", Me: "claude", RootID: rootID, BaseRootID: rootID}
	otherRoot := t.TempDir()
	otherID, err := fsq.StableTreeIdentity(otherRoot)
	if err != nil {
		t.Fatal(err)
	}
	otherIdentity := harnessidentity.Identity{Root: otherRoot, BaseRoot: otherRoot, Session: "other", Me: "claude", RootID: otherID, BaseRootID: otherID}
	check := func(wantEligible bool) {
		t.Helper()
		out, _, err := captureEnvOutput(t, func() error { return runLaunch([]string{"resume", "--all", "--same-boot", "--dry-run", "--json"}) })
		var report struct{ Sessions []resumeRow }
		if json.Unmarshal([]byte(out), &report) != nil || len(report.Sessions) != 1 {
			t.Fatalf("resume = %s, %v", out, err)
		}
		row := report.Sessions[0]
		if wantEligible && (err != nil || row.Status != "eligible") {
			t.Fatalf("eligible registry row = %+v, %v", row, err)
		}
		if !wantEligible && (GetExitCode(err) != ExitActionRequired || row.Reason != "seat_live_or_unverified") {
			t.Fatalf("live matching registry row = %+v, %v", row, err)
		}
	}
	publishExecIdentityChild(t, launch.ClaudeProvider, identity, false)
	check(true)
	publishExecIdentityChild(t, launch.ClaudeProvider, otherIdentity, true)
	check(true)
	otherHandle := identity
	otherHandle.Me = "other"
	publishExecIdentityChild(t, launch.ClaudeProvider, otherHandle, true)
	check(true)
	publishExecIdentityChild(t, launch.ClaudeProvider, identity, true)
	check(false)
}

// Review finding: a missing ticket needs a working single-session recovery route.
func TestLaunchResumeOnlyAllowsMissingTicket(t *testing.T) {
	project, _ := launchCLIFixture(t, "missing")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
		return map[string]launch.HarnessAdapter{"claude": rebootClaudeAdapter{launch.NewClaudeAdapter("claude")}}, nil
	}
	backend := &rebootFixtureBackend{}
	launchBackends = func() map[string]launch.Backend { return map[string]launch.Backend{launch.LauncherTMux: backend} }
	prepareRebootSession(t, project, "missing", "current")
	if err := os.Remove(filepath.Join(project, defaultCoopRoot, "missing", "meta", "launch", "executions", "claude.json")); err != nil {
		t.Fatal(err)
	}
	seedResumeTestWake(t, filepath.Join(project, defaultCoopRoot, "missing"))
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		return wakeProcessInfo{PID: pid, Running: true, StartToken: "12345", BootID: "11111111-1111-1111-1111-111111111111", Executable: "amq"}
	})
	created := backend.created
	t.Setenv("TERM_PROGRAM", "tmux")
	if _, _, err := captureEnvOutput(t, func() error {
		return runLaunch([]string{"--session", "missing", "--launcher", "tmux", "--resume-only", "--dry-run"})
	}); err != nil {
		t.Fatal(err)
	}
	if backend.created != created {
		t.Fatalf("missing-ticket dry-run created %d layouts", backend.created-created)
	}
}

// Review finding: apply dropped the damaged-ticket reason and remedy returned by preview.
func TestLaunchResumeDamagedBoundTicketMatchesPreviewAndApply(t *testing.T) {
	project, _ := launchCLIFixture(t, "crash")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
		return map[string]launch.HarnessAdapter{"claude": rebootClaudeAdapter{launch.NewClaudeAdapter("claude")}}, nil
	}
	backend := &rebootFixtureBackend{}
	launchBackends = func() map[string]launch.Backend { return map[string]launch.Backend{launch.LauncherTMux: backend} }
	prepareRebootSession(t, project, "crash", "current")
	rootPath := filepath.Join(project, defaultCoopRoot, "crash")
	if err := os.WriteFile(filepath.Join(rootPath, "meta", "launch", "executions", "claude.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	id, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(rootPath, id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	cfg, _, err := loadProjectLaunchConfig()
	if err != nil {
		t.Fatal(err)
	}
	req, err := sessionLaunchRequest(project, "crash", root, cfg)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := launch.LoadBinding(root)
	if err != nil {
		t.Fatal(err)
	}
	req.ResumeOnly = true
	req.AllowSameBootResume = true
	req.Launcher = launch.LauncherAuto
	req.RebootGeneration = binding.EffectiveGeneration()
	preview, err := launch.PreviewReboot(req)
	if err != nil || preview.Reason != "ticket_unverified" || preview.Remedy == "" {
		t.Fatalf("damaged ticket preview = %+v, %v", preview, err)
	}
	admission, err := admitZapGate(root.Base())
	if err != nil {
		t.Fatal(err)
	}
	defer admission.Release()
	req.Admission = admission
	created := backend.created
	apply, err := launch.Reconcile(req)
	if err != nil || apply.Reason != preview.Reason || apply.Remedy != preview.Remedy {
		t.Fatalf("damaged ticket preview = %+v, apply = %+v, %v", preview, apply, err)
	}
	if backend.created != created {
		t.Fatalf("damaged ticket created %d layouts", backend.created-created)
	}
}

func TestLaunchResumeAllReopensPreviousBootSessions(t *testing.T) {
	one, _ := launchCLIFixture(t, "first")
	two, _ := launchCLIFixture(t, "second", "closed", "legacy", "untrusted", "sibling")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	launchAdapters = func(launch.ProjectConfig) (map[string]launch.HarnessAdapter, error) {
		return map[string]launch.HarnessAdapter{"claude": rebootClaudeAdapter{launch.NewClaudeAdapter("claude")}}, nil
	}
	backend := &rebootFixtureBackend{}
	launchBackends = func() map[string]launch.Backend { return map[string]launch.Backend{launch.LauncherTMux: backend} }
	const priorBoot = "f1421125-ef57-4914-b4e9-4bf2d1d08950"
	prepareRebootSession(t, one, "first", priorBoot)
	prepareRebootSession(t, two, "legacy", "")
	prepareRebootSession(t, two, "untrusted", priorBoot)
	// A trust confirmation in the same project used to displace the first session.
	prepareRebootSession(t, two, "sibling", priorBoot)
	prepareRebootSession(t, two, "second", priorBoot)
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		return wakeProcessInfo{PID: pid, Running: true, StartToken: "12345", BootID: "11111111-1111-1111-1111-111111111111", Executable: "amq"}
	})
	for _, item := range []struct{ project, session string }{{one, "first"}, {two, "legacy"}, {two, "untrusted"}, {two, "sibling"}, {two, "second"}} {
		seedResumeTestWake(t, filepath.Join(item.project, defaultCoopRoot, item.session))
	}
	seedCreates := backend.created
	for _, dry := range []bool{true, false} {
		args := []string{"resume", "--all", "--json"}
		if dry {
			args = append(args, "--dry-run")
		}
		out, _, err := captureEnvOutput(t, func() error { return runLaunch(args) })
		var report struct{ Sessions []resumeRow }
		if GetExitCode(err) != ExitActionRequired || json.Unmarshal([]byte(out), &report) != nil {
			t.Fatalf("dry=%t: %s %v", dry, out, err)
		}
		want := "started"
		if dry {
			want = "eligible"
		}
		status := map[string]string{}
		for _, r := range report.Sessions {
			status[r.Session] = r.Status
			if !dry && (r.Session == "first" || r.Session == "second" || r.Session == "sibling") &&
				(len(r.Seats) != 1 || r.Seats[0].Handle != "claude" || r.Seats[0].Status != "ready") {
				t.Fatalf("ready session %s has seats %+v", r.Session, r.Seats)
			}
			// The resume review found that preview ignored the saved plan's trust.
			if r.Session == "untrusted" && (r.Status != "action_required" || r.Reason != "untrusted_config_digest") {
				t.Fatalf("dry=%t: %+v", dry, r)
			}
			if r.Session == "legacy" && r.Reason != "binding_boot_id_missing" {
				t.Fatal(r)
			}
		}
		if len(status) != 6 || status["sibling"] != want || status["first"] != want || status["second"] != want || status["closed"] != "skipped" || status["legacy"] != "action_required" {
			t.Fatalf("dry=%t: %s", dry, out)
		}
		expected := seedCreates
		if !dry {
			expected += 3
		}
		if backend.created != expected {
			t.Fatalf("created %d layouts, want %d", backend.created, expected)
		}
	}
	if _, err := os.Stat(filepath.Join(two, defaultCoopRoot, "closed", "meta", "launch", "binding.json")); !os.IsNotExist(err) {
		t.Fatalf("closed binding: %v", err)
	}
}
