//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

type seatAddInspectBackend struct {
	launch.Backend
	status launch.InspectStatus
}

func (backend seatAddInspectBackend) Inspect(launch.InspectRequest) (launch.InspectResult, error) {
	return launch.InspectResult{Status: backend.status}, nil
}

func TestLaunchSeatAddWritesOnceAndContinuesRetry(t *testing.T) {
	project, _ := launchCLIFixture(t, "demo")
	writeSeatAddCLIDeclaration(t, project)
	base := filepath.Join(project, defaultCoopRoot)
	if err := config.WriteConfig(filepath.Join(base, "meta", "config.json"), config.Config{Version: 1}, false); err != nil {
		t.Fatal(err)
	}
	record := team.Record{Schema: team.SchemaVersion, Name: "demo", Repo: project, Session: "demo", State: "open", Origin: team.OriginLaunched,
		SubjectDigest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Lead: team.Seat{Handle: "demo-lead", Program: "claude", Model: "old-model", Worktree: project},
		Coders: []team.Seat{{Handle: "demo-1", Program: "claude", Model: "old-model", Worktree: filepath.Join(project, ".worktrees", "demo-coder-1")}}, CreatedUTC: "2026-12-09T20:00:00Z"}
	if err := team.EnsureRecord(base, record); err != nil {
		t.Fatal(err)
	}
	rootPath := filepath.Join(base, "demo")
	root := openSeatAddCLIRoot(t, rootPath)
	defer func() { _ = root.Close() }()
	lease, err := launch.AcquireLease(root, "")
	if err != nil {
		t.Fatal(err)
	}
	binding := launch.BindingRecord{Version: launch.BindingVersion, Backend: launch.LauncherTMux, HostIdentity: "host", InstanceIdentity: "instance", Profile: "tmux", LaunchNonce: "nonce", Resources: launch.ResourceIdentitySet{Version: launch.ResourceSetVersion, Resources: []launch.ResourceIdentity{{Agent: "demo-lead", OpaqueID: "pane:lead"}, {Agent: "demo-1", OpaqueID: "pane:1"}}}}
	if err := launch.WriteBinding(root, lease, binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	for _, handle := range []string{"demo-lead", "demo-1"} {
		if err := fsq.EnsureAgentDirs(rootPath, handle); err != nil {
			t.Fatal(err)
		}
		writeSeatAddCLIExecutionTicket(t, root, handle, project)
	}
	oldPrepare, oldApply, oldWakeWait := seatAddPrepare, seatAddApply, seatAddWakeWait
	oldBackends := launchBackends
	t.Cleanup(func() {
		seatAddPrepare, seatAddApply, seatAddWakeWait = oldPrepare, oldApply, oldWakeWait
		launchBackends = oldBackends
	})
	launchBackends = func() map[string]launch.Backend {
		return map[string]launch.Backend{launch.LauncherTMux: seatAddInspectBackend{Backend: launch.NewTmuxBackend("tmux"), status: launch.InspectPresent}}
	}
	seatAddWakeWait = func(context.Context, string, string, time.Time) (bool, string) { return true, "" }
	const digest = "sha256:0000000000000000000000000000000000000000000000000000000000000001"
	var participants int
	seatAddPrepare = func(_ context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, error) {
		participants = len(request.Intent.Participants)
		observations := make([]launchapi.ParticipantObservationV1, 0, len(request.Intent.Participants))
		for _, participant := range request.Intent.Participants {
			resourceID := "none"
			for _, resource := range binding.Resources.Resources {
				if resource.Agent == participant.Handle {
					resourceID = resource.OpaqueID
				}
			}
			observations = append(observations, launchapi.ParticipantObservationV1{Handle: participant.Handle, Resource: resourceID})
		}
		return launchapi.PrepareResultV1{Outcome: launchapi.PrepareOutcomeReady, SubjectDigest: digest, Observations: observations}, nil
	}
	preflights := 0
	seatAddApply = func(_ context.Context, request launchapi.ApplyRequestV1, preflight func() error) (launchapi.ApplyResultV1, error) {
		preflights++
		if err := preflight(); err != nil {
			return launchapi.ApplyResultV1{}, err
		}
		return launchapi.ApplyResultV1{Outcome: launch.ApplyOutcomeApplied, SubjectDigest: request.SubjectDigest}, nil
	}
	for attempt := 1; attempt <= 2; attempt++ {
		result, err := executeLaunchSeatAdd("demo", rootPath, "new-model", "", 2, false, os.Stdout)
		if err != nil {
			t.Fatalf("attempt %d: %v", attempt, err)
		}
		if result.Target.Handle != "demo-2" || result.Outcome != "added" {
			t.Fatalf("attempt %d result = %+v", attempt, result)
		}
		data, err := os.ReadFile(filepath.Join(project, ".amq", "launch.json"))
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := launch.ParseProjectConfig(filepath.Join(project, ".amq", "launch.json"), data)
		if err != nil {
			t.Fatal(err)
		}
		if len(cfg.Agents) != 3 || cfg.Agents[2].Handle != "demo-2" || !strings.Contains(strings.Join(cfg.Agents[2].Command, " "), "new-model") {
			t.Fatalf("attempt %d declaration = %+v", attempt, cfg.Agents)
		}
		updated, err := team.ReadRecord(base, "demo")
		if err != nil || len(updated.Coders) != 2 || updated.Coders[1].Handle != "demo-2" || updated.SubjectDigest != digest {
			t.Fatalf("attempt %d team record = %+v err=%v", attempt, updated, err)
		}
	}
	if preflights != 2 || participants != 3 {
		t.Fatalf("preflights=%d participants=%d", preflights, participants)
	}

	// A live, ticketed coder whose record write was interrupted must not be applied again.
	binding.Resources.Resources = append(binding.Resources.Resources, launch.ResourceIdentity{Agent: "demo-2", OpaqueID: "pane:2"})
	lease, err = launch.AcquireLease(root, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteBinding(root, lease, binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	writeSeatAddCLIExecutionTicket(t, root, "demo-2", project)
	recordPath := filepath.Join(base, "extensions", "amq-team", "teams", "demo.json")
	data, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	var coders []json.RawMessage
	if err := json.Unmarshal(document["coders"], &coders); err != nil {
		t.Fatal(err)
	}
	document["coders"], _ = json.Marshal(coders[:1])
	data, _ = json.MarshalIndent(document, "", "  ")
	if err := os.WriteFile(recordPath, append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	seatAddApply = func(_ context.Context, request launchapi.ApplyRequestV1, preflight func() error) (launchapi.ApplyResultV1, error) {
		return launchapi.ApplyResultV1{Outcome: launch.ApplyOutcomeActionRequired, ReasonCode: "binding_present_without_resumable_conversation"}, nil
	}
	t.Setenv(envSession, "demo")
	t.Setenv(envBaseRoot, base)
	t.Setenv(envRoot, rootPath)
	t.Setenv(envMe, "demo-lead")
	if _, err := executeLaunchSeatAdd("demo", rootPath, "new-model", "", 2, false, os.Stdout); err != nil {
		t.Fatalf("bound unrecorded in-session retry: %v", err)
	}
	for _, key := range []string{envSession, envBaseRoot, envRoot, envMe} {
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}

	// A definite failure after roster provisioning keeps the declaration for retry.
	seatAddApply = func(_ context.Context, request launchapi.ApplyRequestV1, preflight func() error) (launchapi.ApplyResultV1, error) {
		if err := preflight(); err != nil {
			return launchapi.ApplyResultV1{}, err
		}
		if err := fsq.EnsureAgentDirs(rootPath, "demo-3"); err != nil {
			t.Fatal(err)
		}
		return launchapi.ApplyResultV1{Outcome: launch.ApplyOutcomeActionRequired, ReasonCode: "definite_pre_create"}, nil
	}
	if _, err := executeLaunchSeatAdd("demo", rootPath, "third-model", "", 3, false, os.Stdout); err == nil {
		t.Fatal("definite Apply failure succeeded")
	} else if !strings.Contains(err.Error(), "definite_pre_create") {
		t.Fatalf("definite Apply failure = %v", err)
	}
	data, err = os.ReadFile(filepath.Join(project, ".amq", "launch.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := launch.ParseProjectConfig(filepath.Join(project, ".amq", "launch.json"), data)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Agents) != 4 || cfg.Agents[3].Handle != "demo-3" {
		t.Fatalf("pre-dispatch failure removed the retry declaration: %+v", cfg.Agents)
	}

	seatAddApply = func(_ context.Context, request launchapi.ApplyRequestV1, preflight func() error) (launchapi.ApplyResultV1, error) {
		if err := preflight(); err != nil {
			return launchapi.ApplyResultV1{}, err
		}
		return launchapi.ApplyResultV1{Outcome: launch.ApplyOutcomeApplied, SubjectDigest: request.SubjectDigest}, nil
	}
	seatAddWakeWait = func(context.Context, string, string, time.Time) (bool, string) {
		return false, "answer the folder trust prompt in the new seat"
	}
	held, err := executeLaunchSeatAdd("demo", rootPath, "third-model", "", 0, false, os.Stdout)
	wantRemedy := "amq launch seat add --root " + rootPath + " --model third-model --expect-n 3"
	if err == nil || !strings.Contains(err.Error(), "trust prompt") || !strings.Contains(err.Error(), wantRemedy) || held.Reason != "wake_not_ready" {
		t.Fatalf("wake hold = %+v, %v", held, err)
	}
	wakeErr := err
	updated, err := team.ReadRecord(base, "demo")
	if err != nil || len(updated.Coders) != 3 || updated.Coders[2].Handle != "demo-3" {
		t.Fatalf("wake hold lost the team record: %+v, %v", updated, err)
	}
	binding.Resources.Resources = append(binding.Resources.Resources, launch.ResourceIdentity{Agent: "demo-3", OpaqueID: "pane:3"})
	lease, err = launch.AcquireLease(root, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteBinding(root, lease, binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	writeSeatAddCLIExecutionTicket(t, root, "demo-3", project)
	seatAddApply = func(context.Context, launchapi.ApplyRequestV1, func() error) (launchapi.ApplyResultV1, error) {
		t.Fatal("intact wake-only retry ran Apply")
		return launchapi.ApplyResultV1{}, nil
	}
	seatAddWakeWait = func(context.Context, string, string, time.Time) (bool, string) { return true, "" }
	commandAt := strings.Index(wakeErr.Error(), "amq launch seat add ")
	if commandAt < 0 {
		t.Fatalf("wake retry is not a full runnable command: %v", wakeErr)
	}
	command := strings.Fields(wakeErr.Error()[commandAt:])
	t.Setenv(envSession, "demo")
	t.Setenv(envBaseRoot, base)
	t.Setenv(envRoot, rootPath)
	t.Setenv(envMe, "demo-lead")
	if err := runLaunchSeatAdd(command[4:], io.Discard); err != nil {
		t.Fatalf("printed wake retry failed: %v (command %q)", err, command)
	}
	updated, err = team.ReadRecord(base, "demo")
	if err != nil || len(updated.Coders) != 3 {
		t.Fatalf("printed wake retry changed the roster: %+v, %v", updated, err)
	}

	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	h.root = rootPath
	h.cfg = h.newConfig(wakeHoldPolicy{})
	h.cfg.me = "demo-3"
	installHeldSeatClaudeHooks(t)
	setLiveTestWake(t, h, "held-add-generation")
	holdPath := filepath.Join(fsq.AgentBase(rootPath, "demo-3"), wakeDialogFileName)
	if err := os.WriteFile(holdPath, []byte(`{"schema":1,"event":"Startup","harness":"claude"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	opened := time.Now().Add(-12 * time.Minute)
	if err := os.Chtimes(holdPath, opened, opened); err != nil {
		t.Fatal(err)
	}
	// Use the production wait variable, not another explicit assignment of the desired function.
	seatAddWakeWait = oldWakeWait
	wakeCtx, cancelWake := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancelWake()
	held, err = executeLaunchSeatAddContext(wakeCtx, "demo", rootPath, "third-model", "", 3, false, os.Stdout)
	if err == nil || held.Reason != "wake_not_ready" || !strings.Contains(err.Error(), "started") {
		t.Fatalf("real wake wait = %+v, %v", held, err)
	}

	launchBackends = func() map[string]launch.Backend {
		return map[string]launch.Backend{launch.LauncherTMux: seatAddInspectBackend{Backend: launch.NewTmuxBackend("tmux"), status: launch.InspectAbsent}}
	}
	seatAddWakeWait = func(context.Context, string, string, time.Time) (bool, string) { return true, "" }
	beforeDeclaration, err := os.ReadFile(filepath.Join(project, ".amq", "launch.json"))
	if err != nil {
		t.Fatal(err)
	}
	beforeRecord, err := team.ReadRecord(base, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := executeLaunchSeatAdd("demo", rootPath, "third-model", "", 3, false, os.Stdout); err == nil || !strings.Contains(err.Error(), "run amq launch first") {
		t.Fatalf("dead layout add = %v", err)
	}
	afterDeclaration, err := os.ReadFile(filepath.Join(project, ".amq", "launch.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeDeclaration, afterDeclaration) {
		t.Fatal("dead layout changed the declaration")
	}
	afterRecord, err := team.ReadRecord(base, "demo")
	if err != nil || len(afterRecord.Coders) != len(beforeRecord.Coders) {
		t.Fatal("dead layout changed the team record")
	}
}

func TestLaunchSeatAddRefusesDefaultSessionMismatch(t *testing.T) {
	project, _ := launchCLIFixture(t, "alpha", "beta")
	writeSeatAddCLIDeclaration(t, project)
	declarationPath := filepath.Join(project, ".amq", "launch.json")
	data, err := os.ReadFile(declarationPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := launch.ParseProjectConfig(declarationPath, data)
	if err != nil {
		t.Fatal(err)
	}
	cfg.DefaultSession = "alpha"
	cfg.Agents[0].Handle, cfg.Agents[1].Handle = "alpha-lead", "alpha-1"
	data, _ = json.Marshal(cfg)
	if err := os.WriteFile(declarationPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	root := openSeatAddCLIRoot(t, filepath.Join(project, defaultCoopRoot, "beta"))
	defer func() { _ = root.Close() }()
	lease, err := launch.AcquireLease(root, "")
	if err != nil {
		t.Fatal(err)
	}
	binding := launch.BindingRecord{Version: launch.BindingVersion, Backend: launch.LauncherTMux, HostIdentity: "host", InstanceIdentity: "instance", Profile: "tmux", LaunchNonce: "nonce", Resources: launch.ResourceIdentitySet{Version: launch.ResourceSetVersion}}
	if err := launch.WriteBinding(root, lease, binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	_, err = executeLaunchSeatAdd("beta", "", "new-model", "", 0, true, os.Stdout)
	if err == nil || !strings.Contains(err.Error(), "DefaultSession") {
		t.Fatalf("default-session mismatch = %v", err)
	}
}

func writeSeatAddCLIDeclaration(t *testing.T, project string) {
	t.Helper()
	cfg := launch.ProjectConfig{Schema: launch.ProjectConfigSchema, DefaultSession: "demo", Layout: launch.LayoutIntent{Type: launch.LayoutColumns}, Agents: []launch.ProjectAgentConfig{
		{Handle: "demo-lead", Adapter: "claude", Command: []string{"claude", "--model", "old-model"}, ResumePolicy: launch.ResumeEnabled},
		{Handle: "demo-1", Adapter: "claude", Command: []string{"claude", "--model", "old-model"}, ResumePolicy: launch.ResumeEnabled},
	}}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, ".amq", "launch.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeSeatAddCLIExecutionTicket(t *testing.T, root *fsq.DeliveryRoot, handle, project string) {
	t.Helper()
	ticket := launch.ExecutionTicket{Version: launch.ExecutionTicketVersion, Handle: handle, LaunchNonce: "11111111-1111-4111-8111-111111111111",
		Mode: launch.AdapterModeMint, Provider: "claude", State: launch.ExecutionPending, ProjectRoot: project, ProjectIdentity: "project",
		SessionRoot: root.Base(), SessionIdentity: "session", Cwd: project, CwdIdentity: "cwd", ProviderExecutable: "/provider",
		ProviderExecutableIdentity: "provider", AMQExecutable: "/amq", AMQExecutableIdentity: "amq",
		EnvDigest: "sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a", TargetArgv: []string{"provider"}}
	data, err := json.Marshal(ticket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.WriteFileAtomic("meta/launch/executions", handle+".json", data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func openSeatAddCLIRoot(t *testing.T, path string) *fsq.DeliveryRoot {
	t.Helper()
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(path, identity)
	if err != nil {
		t.Fatal(err)
	}
	return root
}
