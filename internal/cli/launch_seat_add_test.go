package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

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
	defer root.Close()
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
	oldPrepare, oldApply := seatAddPrepare, seatAddApply
	t.Cleanup(func() { seatAddPrepare, seatAddApply = oldPrepare, oldApply })
	const digest = "sha256:0000000000000000000000000000000000000000000000000000000000000001"
	var participants int
	seatAddPrepare = func(_ context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, error) {
		participants = len(request.Intent.Participants)
		return launchapi.PrepareResultV1{Outcome: launchapi.PrepareOutcomeReady, SubjectDigest: digest}, nil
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
