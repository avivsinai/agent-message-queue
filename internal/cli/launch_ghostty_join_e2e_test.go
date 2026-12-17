//go:build darwin

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

type ghosttyJoinFixture struct {
	project  string
	rootPath string
	root     *fsq.DeliveryRoot
	binding  launch.BindingRecord
	request  launchapi.PrepareRequestV1
	modePath string
	splitLog string
}

func newGhosttyJoinFixture(t *testing.T) ghosttyJoinFixture {
	t.Helper()
	project, _ := launchCLIFixture(t, "demo")
	for _, args := range [][]string{{"init"}, {"config", "user.email", "test@example.com"}, {"config", "user.name", "Test"}, {"commit", "--allow-empty", "-m", "initial"}} {
		if output, err := exec.Command("git", append([]string{"-C", project}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	cfg := launch.ProjectConfig{Schema: launch.ProjectConfigSchema, DefaultSession: "demo", Layout: launch.LayoutIntent{Type: launch.LayoutColumns}, Agents: []launch.ProjectAgentConfig{
		{Handle: "demo-lead", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: launch.ResumeEnabled},
		{Handle: "demo-1", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: launch.ResumeEnabled},
		{Handle: "demo-2", Adapter: "claude", Command: []string{"claude"}, ResumePolicy: launch.ResumeFresh, Worktree: &launch.WorktreeDeclaration{Path: ".worktrees/demo-coder-2"}},
	}}
	data, err := launch.MarshalProjectConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, setupConfigPath), data, 0o600); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(project, defaultCoopRoot)
	if err := config.WriteConfig(filepath.Join(base, "meta", "config.json"), config.Config{Version: 1}, false); err != nil {
		t.Fatal(err)
	}
	rootPath := filepath.Join(base, "demo")
	identity, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(rootPath, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	for _, handle := range []string{"demo-lead", "demo-1"} {
		if err := fsq.EnsureAgentDirs(rootPath, handle); err != nil {
			t.Fatal(err)
		}
		writeGhosttyJoinTicket(t, root, handle, project)
		ticket, err := launch.LoadExecutionTicket(root, handle)
		if err != nil {
			t.Fatal(err)
		}
		ticket.State = launch.ExecutionAcknowledged
		ticket.Reason = "child_spawn_acknowledged"
		lease, err := launch.AcquireLease(root, ticket.LaunchNonce)
		if err != nil {
			t.Fatal(err)
		}
		if err := lease.LockHandles(handle); err != nil {
			t.Fatal(err)
		}
		if err := launch.WriteExecutionTicket(root, lease, ticket); err != nil {
			t.Fatal(err)
		}
		conversation := launch.ConversationRecord{Version: launch.ConversationVersion, Handle: handle, State: launch.CaptureReady,
			Identity: launch.ConversationIdentity{Provider: launch.ClaudeProvider, ID: fmt.Sprintf("11111111-1111-4111-8111-11111111111%d", len(handle)%2)}, LaunchNonce: ticket.LaunchNonce,
			ExecutionEvidence: &launch.ConversationExecutionEvidence{Backend: launch.LauncherGhostty, Profile: "ghostty", Outcome: launch.OutcomeCreated, LaunchNonce: ticket.LaunchNonce, ConversationID: fmt.Sprintf("11111111-1111-4111-8111-11111111111%d", len(handle)%2)}}
		if err := launch.WriteConversation(root, lease, conversation); err != nil {
			t.Fatal(err)
		}
		if err := lease.Release(); err != nil {
			t.Fatal(err)
		}
	}

	bin := t.TempDir()
	modePath := filepath.Join(bin, "ghostty-mode")
	terminals := filepath.Join(bin, "terminals")
	splitLog := filepath.Join(bin, "splits")
	if err := os.WriteFile(terminals, []byte("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa,bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(modePath, []byte("live"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
last=""
for arg in "$@"; do last="$arg"; done
mode=$(cat %s)
case "$last" in
  app-generation) if [ "$mode" = new_generation ]; then printf 'next-generation\n'; else printf 'generation\n'; fi; exit 0 ;;
esac
case "$*" in
  *"get version"*) printf '1.3.0\n' ;;
  *"repeat with w in windows"*) if [ "$mode" != window_gone ]; then printf 'window\n'; fi ;;
  *"repeat with t in terminals"*) if [ "$mode" != terminals_gone ]; then cat %s; fi ;;
  *"return count of (terminals whose id"*) printf '1\n' ;;
  *"set newTerm to split"*) printf 'split\n' >> %s; printf 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa,bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb,cccccccc-cccc-4ccc-8ccc-cccccccccccc\n' > %s; printf 'cccccccc-cccc-4ccc-8ccc-cccccccccccc\n' ;;
  *"input text payload"*) : ;;
  *'send key "enter"'*) if [ "$mode" = crash_after_split ]; then exit 1; fi ;;
  *"return tty of item 1 of matches"*) printf '/dev/ttys005\n' ;;
  *) printf 'unknown fake ghostty call: %%s\n' "$*" >&2; exit 1 ;;
esac
`, shellQuoteArg(modePath), shellQuoteArg(terminals), shellQuoteArg(splitLog), shellQuoteArg(terminals))
	if err := os.WriteFile(filepath.Join(bin, "osascript"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	provider := "#!/bin/sh\ncase \"$1\" in --version) echo '1.0.0 (Claude Code)';; --help) echo '--session-id <uuid> --resume [value]';; esac\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(provider), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	detect := launch.NewGhosttyBackend().Detect()
	if !detect.Available {
		t.Fatalf("fake Ghostty unavailable: %+v", detect.Degradations)
	}
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	nonce := "11111111-1111-4111-8111-111111111111"
	binding := launch.BindingRecord{Version: launch.BindingVersion, Backend: launch.LauncherGhostty, BootID: holder.BootID,
		HostIdentity: detect.HostIdentity, InstanceIdentity: detect.InstanceIdentity, Profile: detect.Profile.Identity(), LaunchNonce: nonce,
		Resources: launch.ResourceIdentitySet{Version: launch.ResourceSetVersion, Resources: []launch.ResourceIdentity{
			{OpaqueID: "ghostty:v1:window:window:" + nonce}, {OpaqueID: "launch:v1:close-generation:generation"},
			{OpaqueID: "ghostty:v1:terminal:aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Agent: "demo-lead"}, {OpaqueID: "ghostty:v1:terminal:bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Agent: "demo-1"},
		}}}
	lease, err := launch.AcquireLease(root, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteBinding(root, lease, binding); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	participants := make([]launchapi.ParticipantV1, 0, len(cfg.Agents))
	for _, agent := range cfg.Agents {
		participant := launchapi.ParticipantV1{Handle: agent.Handle, Runnable: true, Executable: agent.Command[0], Args: agent.Command[1:], ResumePolicy: launchapi.ResumePolicy(agent.ResumePolicy), OnLive: launchapi.OnLiveKeep,
			Execution: &launchapi.ExecutionOptionsV1{RequireWake: true, Wake: launchapi.WakeOptionsV1{Mode: launchapi.WakeEnabled}}}
		if agent.Worktree != nil {
			participant.Worktree = &launchapi.WorktreeV1{Path: agent.Worktree.Path, Base: agent.Worktree.Base}
		} else {
			participant.Cwd = &launchapi.WorkingDirectoryV1{Kind: launchapi.WorkingDirectoryRelative, Path: "."}
		}
		participants = append(participants, participant)
	}
	request := launchapi.PrepareRequestV1{RequestVersion: launchapi.RequestVersionV1,
		Target: launchapi.TargetV1{ProjectRoot: project, BaseRoot: base, SessionRoot: rootPath, Session: "demo"}, Launcher: launch.LauncherGhostty, AMQExecutable: launchAMQPath(),
		Intent: launchapi.LaunchIntentV1{IntentVersion: launchapi.IntentVersionV1, Participants: participants}}
	return ghosttyJoinFixture{project: project, rootPath: rootPath, root: root, binding: binding, request: request, modePath: modePath, splitLog: splitLog}
}

func writeGhosttyJoinTicket(t *testing.T, root *fsq.DeliveryRoot, handle, project string) {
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

func ghosttyJoinApplyRequest(prepare launchapi.PrepareRequestV1, prepared launchapi.PrepareResultV1, trust bool) launchapi.ApplyRequestV1 {
	request := launchapi.ApplyRequestV1{RequestVersion: launchapi.RequestVersionV1, Prepare: prepare, SubjectSchema: prepared.SubjectSchema, SubjectDigest: prepared.SubjectDigest, Decisions: []launchapi.DecisionV1{}}
	if trust {
		for _, action := range prepared.RequiredActions {
			if action.Kind == launchapi.RequiredActionTrustConfirmation {
				request.Decisions = append(request.Decisions, launchapi.DecisionV1{ActionID: action.ActionID, Choice: launchapi.DecisionTrustExactSubject})
			}
		}
	}
	return request
}

func (fixture ghosttyJoinFixture) setMode(t *testing.T, mode string) {
	t.Helper()
	if err := os.WriteFile(fixture.modePath, []byte(mode), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (fixture ghosttyJoinFixture) assertNoJoinWrites(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(launch.JournalPath(fixture.rootPath)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("join journal exists: %v", err)
	}
	if _, err := launch.LoadExecutionTicket(fixture.root, "demo-2"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("new execution ticket exists: %v", err)
	}
	data, err := os.ReadFile(fixture.splitLog)
	if err == nil && len(bytes.TrimSpace(data)) != 0 || err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("split log = %q, %v", data, err)
	}
	binding, err := launch.LoadBinding(fixture.root)
	if err != nil || len(binding.Resources.Resources) != len(fixture.binding.Resources.Resources) {
		t.Fatalf("binding changed: %+v, %v", binding, err)
	}
}

func TestLaunchGhosttyJoinRealPrepareApply(t *testing.T) {
	fixture := newGhosttyJoinFixture(t)
	prepared, err := launchapi.Prepare(context.Background(), fixture.request)
	if err != nil {
		t.Fatal(err)
	}
	if len(prepared.RequiredActions) != 1 || prepared.RequiredActions[0].Kind != launchapi.RequiredActionTrustConfirmation {
		t.Fatalf("Prepare actions = %+v", prepared.RequiredActions)
	}
	fixture.assertNoJoinWrites(t)
	withoutTrust, err := launchapi.ApplyWithPreflight(context.Background(), ghosttyJoinApplyRequest(fixture.request, prepared, false), nil)
	if err != nil || withoutTrust.Outcome == launch.ApplyOutcomeApplied {
		t.Fatalf("Apply without trust = %+v, %v", withoutTrust, err)
	}
	fixture.assertNoJoinWrites(t)
	applied, err := launchapi.ApplyWithPreflight(context.Background(), ghosttyJoinApplyRequest(fixture.request, prepared, true), nil)
	if err != nil || applied.Outcome != launch.ApplyOutcomeApplied {
		t.Fatalf("Apply = %+v, %v", applied, err)
	}
	after, err := launch.LoadBinding(fixture.root)
	if err != nil || len(after.Resources.Resources) != len(fixture.binding.Resources.Resources)+1 {
		t.Fatalf("joined binding = %+v, %v", after, err)
	}
	if info, err := os.Stat(filepath.Join(fixture.project, ".worktrees", "demo-coder-2")); err != nil || !info.IsDir() {
		t.Fatalf("new worktree: %v", err)
	}
}

func TestLaunchGhosttyJoinRetryDoesNotSplitAgain(t *testing.T) {
	fixture := newGhosttyJoinFixture(t)
	prepared, err := launchapi.Prepare(context.Background(), fixture.request)
	if err != nil {
		t.Fatal(err)
	}
	request := ghosttyJoinApplyRequest(fixture.request, prepared, true)
	fixture.setMode(t, "crash_after_split")
	first, err := launchapi.ApplyWithPreflight(context.Background(), request, nil)
	if err != nil || first.Outcome == launch.ApplyOutcomeApplied {
		t.Fatalf("crashed Apply = %+v, %v", first, err)
	}
	journal, err := launch.LoadJournal(fixture.root)
	if err != nil || len(journal.Plan.Agents) != 1 || len(journal.Agents) != 1 {
		t.Fatalf("crashed join journal = %+v, %v", journal, err)
	}
	ticket, err := launch.LoadExecutionTicket(fixture.root, "demo-2")
	if err != nil {
		t.Fatal(err)
	}
	ticket.State = launch.ExecutionAcknowledged
	ticket.Reason = "child_spawn_acknowledged"
	lease, err := launch.AcquireLease(fixture.root, fixture.binding.LaunchNonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("demo-2"); err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteExecutionTicket(fixture.root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	fixture.setMode(t, "live")
	retryPrepared, err := launchapi.Prepare(context.Background(), fixture.request)
	if err != nil {
		t.Fatal(err)
	}
	second, err := launchapi.ApplyWithPreflight(context.Background(), ghosttyJoinApplyRequest(fixture.request, retryPrepared, true), nil)
	if err != nil || second.Outcome != launch.ApplyOutcomeApplied {
		t.Fatalf("retry Apply = %+v, %v", second, err)
	}
	data, err := os.ReadFile(fixture.splitLog)
	if err != nil || len(strings.Split(strings.TrimSpace(string(data)), "\n")) != 1 {
		t.Fatalf("split calls = %q, %v", data, err)
	}
}

func TestLaunchGhosttyJoinDeadLayoutWritesNothing(t *testing.T) {
	for _, tc := range []struct {
		name, mode string
		apply      bool
	}{
		{name: "window_gone_dry_run", mode: "window_gone"},
		{name: "terminals_gone_dry_run", mode: "terminals_gone"},
		{name: "new_generation_dry_run", mode: "new_generation"},
		{name: "window_gone_apply", mode: "window_gone", apply: true},
		{name: "terminals_gone_apply", mode: "terminals_gone", apply: true},
		{name: "new_generation_apply", mode: "new_generation", apply: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newGhosttyJoinFixture(t)
			fixture.setMode(t, tc.mode)
			prepared, err := launchapi.Prepare(context.Background(), fixture.request)
			if err != nil {
				t.Fatal(err)
			}
			if tc.apply {
				result, err := launchapi.ApplyWithPreflight(context.Background(), ghosttyJoinApplyRequest(fixture.request, prepared, true), nil)
				if err != nil || result.Outcome == launch.ApplyOutcomeApplied {
					t.Fatalf("dead-layout Apply = %+v, %v", result, err)
				}
			} else if prepared.Outcome == launchapi.PrepareOutcomeReady {
				t.Fatalf("dead-layout Prepare = %+v", prepared)
			}
			fixture.assertNoJoinWrites(t)
		})
	}
}
