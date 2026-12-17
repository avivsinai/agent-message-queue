//go:build darwin || linux

package cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

func TestLaunchSeatAddDryRunUsesRealPrepare(t *testing.T) {
	project, _ := launchCLIFixture(t, "demo")
	bin := t.TempDir()
	provider := "#!/bin/sh\ncase \"$1\" in --version) echo '1.0.0 (Claude Code)';; --help) echo '--session-id <uuid> --resume [value]';; esac\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(provider), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if output, err := exec.Command("git", "init", project).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, output)
	}
	for _, args := range [][]string{{"config", "user.email", "test@example.com"}, {"config", "user.name", "Test"}, {"commit", "--allow-empty", "-m", "initial"}} {
		if output, err := exec.Command("git", append([]string{"-C", project}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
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
	cfgData, err := os.ReadFile(filepath.Join(project, ".amq", "launch.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := launch.ParseProjectConfig(filepath.Join(project, ".amq", "launch.json"), cfgData)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := launch.PlanSeatAdd(launch.SeatAddRequest{ProjectRoot: project, Session: "demo", Model: "new-model", Config: cfg, Binding: binding, HasTeamRecord: true, RecordedCoders: 1, TicketHandles: []string{"demo-lead", "demo-1"}, Mailboxes: []string{"demo-lead", "demo-1"}, ExpectN: 2})
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := launchapi.Prepare(context.Background(), seatAddPrepareRequest(root, plan, binding))
	if err != nil {
		t.Fatalf("real Prepare: %v", err)
	}
	if prepared.Outcome != launchapi.PrepareOutcomeActionRequired || prepared.Reason != launch.ReasonSeatAddLayoutNotLive || len(prepared.RequiredActions) != 0 {
		t.Fatalf("Prepare fixture lost its dead-layout refusal: %+v", prepared)
	}
	oldPrepare := seatAddPrepare
	seatAddPrepare = launchapi.Prepare
	t.Cleanup(func() { seatAddPrepare = oldPrepare })
	if _, err := prepareLaunchSeatAdd(root, plan, binding, true, os.Stdout); err == nil || !strings.Contains(err.Error(), "run amq launch first") {
		t.Fatalf("dead-layout Prepare = %v", err)
	}
	seatAddPrepare = func(context.Context, launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, error) {
		prepared.RequiredActions = []launchapi.RequiredActionV1{{Kind: launchapi.RequiredActionRebindConfirmation}}
		prepared.Reason = "foreign_binding"
		return prepared, nil
	}
	if _, err := prepareLaunchSeatAdd(root, plan, binding, true, os.Stdout); err == nil || !strings.Contains(err.Error(), "rebind_confirmation") {
		t.Fatalf("non-trust Prepare action reached dry-run: %v", err)
	}
}

func TestValidateSeatAddPrepareRefusesSiblingRelaunch(t *testing.T) {
	plan := launch.SeatAddPlan{Agent: launch.ProjectAgentConfig{Handle: "demo-2"}, Config: launch.ProjectConfig{Agents: []launch.ProjectAgentConfig{{Handle: "demo-lead"}, {Handle: "demo-2"}}}}
	binding := launch.BindingRecord{Resources: launch.ResourceIdentitySet{Resources: []launch.ResourceIdentity{{Agent: "demo-lead", OpaqueID: "pane:lead"}}}}
	prepared := launchapi.PrepareResultV1{Observations: []launchapi.ParticipantObservationV1{{Handle: "demo-lead", Resource: "pane:other"}, {Handle: "demo-2", Resource: "none"}}}
	if err := validateSeatAddPrepare(plan, binding, prepared); err == nil {
		t.Fatal("sibling relaunch was accepted")
	}
	prepared.Observations[0].Resource = "pane:lead"
	prepared.Observations[0].ReasonCode = "live_participant_refused"
	if err := validateSeatAddPrepare(plan, binding, prepared); err == nil {
		t.Fatal("Prepare refusal reason was accepted")
	}
}
