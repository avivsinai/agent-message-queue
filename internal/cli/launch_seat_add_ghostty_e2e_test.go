//go:build darwin

package cli

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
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

func TestLaunchSeatAddRealPrepareApplyGhostty(t *testing.T) {
	project, _ := launchCLIFixture(t, "demo")
	oldBackends := launchBackends
	launchBackends = launch.DefaultBackends
	t.Cleanup(func() { launchBackends = oldBackends })
	for _, args := range [][]string{{"init"}, {"config", "user.email", "test@example.com"}, {"config", "user.name", "Test"}, {"commit", "--allow-empty", "-m", "initial"}} {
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
		Coders: []team.Seat{{Handle: "demo-1", Program: "claude", Model: "old-model", Worktree: project}}, CreatedUTC: "2026-12-09T20:00:00Z"}
	if err := team.EnsureRecord(base, record); err != nil {
		t.Fatal(err)
	}
	rootPath := filepath.Join(base, "demo")
	root := openSeatAddCLIRoot(t, rootPath)
	defer func() { _ = root.Close() }()
	for _, handle := range []string{"demo-lead", "demo-1"} {
		if err := fsq.EnsureAgentDirs(rootPath, handle); err != nil {
			t.Fatal(err)
		}
		writeSeatAddCLIExecutionTicket(t, root, handle, project)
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
	journalCopy := filepath.Join(bin, "journal.json")
	terminals := filepath.Join(bin, "terminals")
	modePath := filepath.Join(bin, "ghostty-mode")
	if err := os.WriteFile(terminals, []byte("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa,bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(modePath, []byte("live"), 0o600); err != nil {
		t.Fatal(err)
	}
	ghosttyScript := fmt.Sprintf(`#!/bin/sh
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
  *"set newTerm to split"*) printf 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa,bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb,cccccccc-cccc-4ccc-8ccc-cccccccccccc\n' > %s; printf 'cccccccc-cccc-4ccc-8ccc-cccccccccccc\n' ;;
  *"input text payload"*) : ;;
  *'send key "enter"'*) cp %s %s ;;

  *"return tty of item 1 of matches"*) printf '/dev/ttys005\n' ;;
  *) printf 'unknown fake ghostty call: %%s\n' "$*" >&2; exit 1 ;;
esac
`, shellQuoteArg(modePath), shellQuoteArg(terminals), shellQuoteArg(terminals), shellQuoteArg(launch.JournalPath(rootPath)), shellQuoteArg(journalCopy))
	if err := os.WriteFile(filepath.Join(bin, "osascript"), []byte(ghosttyScript), 0o700); err != nil {
		t.Fatal(err)
	}
	provider := filepath.Join(bin, "claude")
	if err := os.WriteFile(provider, []byte("#!/bin/sh\ncase \"$1\" in --version) echo '1.0.0 (Claude Code)';; --help) echo '--session-id <uuid> --resume [value]';; esac\n"), 0o700); err != nil {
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
	inspection, err := launch.NewGhosttyBackend().Inspect(launch.InspectRequest{Binding: binding, Root: root})
	if err != nil || inspection.Status != launch.InspectPresent {
		t.Fatalf("initial inspection = %+v, %v", inspection, err)
	}

	oldPrepare, oldApply, oldWake := seatAddPrepare, seatAddApply, seatAddWakeWait
	oldTerminal, oldInput := launchIsTerminal, launchInput
	t.Cleanup(func() {
		seatAddPrepare, seatAddApply, seatAddWakeWait = oldPrepare, oldApply, oldWake
		launchIsTerminal, launchInput = oldTerminal, oldInput
	})
	seatAddPrepare = launchapi.Prepare
	realApply := func(ctx context.Context, request launchapi.ApplyRequestV1, preflight func() error) (launchapi.ApplyResultV1, error) {
		result, err := launchapi.ApplyWithPreflight(ctx, request, preflight)
		if err != nil || result.Outcome != launch.ApplyOutcomeApplied {
			t.Logf("real Apply outcome=%s reason=%s detail=%s observations=%+v err=%v", result.Outcome, result.ReasonCode, result.FailureDetail, result.Observations, err)
		}
		return result, err
	}
	seatAddApply = realApply
	seatAddWakeWait = func(context.Context, string, string, time.Time) (bool, string) { return true, "" }
	launchIsTerminal = func() bool { return true }
	launchInput = func() *bufio.Reader { return bufio.NewReader(strings.NewReader("y\n")) }
	dryRun, err := executeLaunchSeatAdd("demo", rootPath, "new-model", "", 2, true, io.Discard)
	if err != nil || dryRun.Outcome != "planned" || dryRun.Target.Handle != "demo-2" {
		t.Fatalf("real ready dry-run = %+v, %v", dryRun, err)
	}
	result, err := executeLaunchSeatAdd("demo", rootPath, "new-model", "", 2, false, io.Discard)
	if err != nil || result.Outcome != "added" || result.Target.Handle != "demo-2" {
		t.Fatalf("real Ghostty add = %+v, %v", result, err)
	}
	if info, err := os.Stat(filepath.Join(project, ".worktrees", "demo-coder-2")); err != nil || !info.IsDir() {
		t.Fatalf("new worktree: %v", err)
	}
	updated, err := team.ReadRecord(base, "demo")
	if err != nil || len(updated.Coders) != 2 || updated.Coders[1].Handle != "demo-2" {
		t.Fatalf("team record = %+v, %v", updated, err)
	}
	after, err := launch.LoadBinding(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ghosttySeatResource(after, "demo-2"); err != nil {
		t.Fatalf("new binding resource: %v", err)
	}
	if _, err := launch.LoadExecutionTicket(root, "demo-2"); err != nil {
		t.Fatalf("new execution ticket: %v", err)
	}

	journalData, err := os.ReadFile(journalCopy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(launch.JournalPath(rootPath), journalData, 0o600); err != nil {
		t.Fatal(err)
	}
	seatAddPrepare = func(_ context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, error) {
		observations := make([]launchapi.ParticipantObservationV1, 0, len(request.Intent.Participants))
		for _, participant := range request.Intent.Participants {
			resource := "none"
			for _, bound := range after.Resources.Resources {
				if bound.Agent == participant.Handle {
					resource = bound.OpaqueID
				}
			}
			observations = append(observations, launchapi.ParticipantObservationV1{Handle: participant.Handle, Resource: resource})
		}
		return launchapi.PrepareResultV1{Outcome: launchapi.PrepareOutcomeReady, SubjectSchema: launchapi.SubjectSchemaV2,
			SubjectDigest: "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", Observations: observations}, nil
	}
	applyCalled := false
	seatAddApply = func(_ context.Context, request launchapi.ApplyRequestV1, preflight func() error) (launchapi.ApplyResultV1, error) {
		applyCalled = true
		if err := preflight(); err != nil {
			return launchapi.ApplyResultV1{}, err
		}
		lease, err := launch.AcquireLease(root, after.LaunchNonce)
		if err != nil {
			t.Fatal(err)
		}
		journal, err := launch.LoadJournal(root)
		if err != nil {
			t.Fatal(err)
		}
		if err := launch.ClearJournal(root, lease, journal); err != nil {
			t.Fatal(err)
		}
		if err := lease.Release(); err != nil {
			t.Fatal(err)
		}
		return launchapi.ApplyResultV1{Outcome: launch.ApplyOutcomeApplied, SubjectDigest: request.SubjectDigest}, nil
	}
	retry, err := executeLaunchSeatAdd("demo", rootPath, "new-model", "", 2, false, io.Discard)
	if err != nil || !applyCalled || retry.Outcome != "wake_ready" {
		t.Fatalf("journal retry = %+v, applyCalled=%v, %v", retry, applyCalled, err)
	}
	plain, err := executeLaunchSeatAdd("demo", rootPath, "new-model", "", 0, true, io.Discard)
	if err != nil || plain.Outcome != "planned" || plain.Target.Handle != "demo-3" {
		t.Fatalf("plain add after completed coder = %+v, %v", plain, err)
	}

	seatAddPrepare = launchapi.Prepare
	seatAddApply = realApply
	// Avoid unrelated stale-conversation decisions: these rows test only the
	// dead-layout guard before any dry-run, prompt, or Apply mutation.
	deadConfigData, err := os.ReadFile(filepath.Join(project, ".amq", "launch.json"))
	if err != nil {
		t.Fatal(err)
	}
	deadConfig, err := launch.ParseProjectConfig(filepath.Join(project, ".amq", "launch.json"), deadConfigData)
	if err != nil {
		t.Fatal(err)
	}
	for i := range deadConfig.Agents {
		deadConfig.Agents[i].ResumePolicy = launch.ResumeFresh
	}
	deadConfigData, err = launch.MarshalProjectConfig(deadConfig)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, ".amq", "launch.json"), deadConfigData, 0o600); err != nil {
		t.Fatal(err)
	}
	watchedPaths := []string{
		filepath.Join(project, ".amq", "launch.json"),
		filepath.Join(rootPath, "meta", "config.json"),
		filepath.Join(rootPath, "meta", "launch", "binding.json"),
		filepath.Join(base, "extensions", "amq-team", "teams", "demo.json"),
	}
	baseline := make(map[string][]byte, len(watchedPaths))
	for _, path := range watchedPaths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		baseline[path] = data
	}
	for _, tc := range []struct {
		name, mode string
		dryRun     bool
	}{
		{name: "window_gone_dry_run", mode: "window_gone", dryRun: true},
		{name: "terminals_gone_dry_run", mode: "terminals_gone", dryRun: true},
		{name: "new_generation_dry_run", mode: "new_generation", dryRun: true},
		{name: "window_gone_apply", mode: "window_gone"},
		{name: "terminals_gone_apply", mode: "terminals_gone"},
		{name: "new_generation_apply", mode: "new_generation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(func() {
				_ = os.WriteFile(modePath, []byte("live"), 0o600)
				for path, data := range baseline {
					_ = os.WriteFile(path, data, 0o600)
				}
				_ = os.RemoveAll(filepath.Join(rootPath, "agents", "demo-3"))
				_ = os.RemoveAll(filepath.Join(project, ".worktrees", "demo-coder-3"))
				_ = os.Remove(filepath.Join(rootPath, "meta", "launch", "executions", "demo-3.json"))
				_ = os.Remove(filepath.Join(rootPath, "meta", "launch", "conversations", "demo-3.json"))
				_ = os.Remove(launch.JournalPath(rootPath))
			})
			if err := os.WriteFile(modePath, []byte(tc.mode), 0o600); err != nil {
				t.Fatal(err)
			}
			result, err := executeLaunchSeatAdd("demo", rootPath, "third-model", "", 3, tc.dryRun, io.Discard)
			if err == nil || !strings.Contains(err.Error(), "run amq launch first") {
				t.Errorf("dead Ghostty layout = %+v, %v; want launch-first refusal", result, err)
			}
			for path, want := range baseline {
				got, readErr := os.ReadFile(path)
				if readErr != nil || !bytes.Equal(got, want) {
					t.Errorf("dead Ghostty layout changed %s", path)
				}
			}
			for _, path := range []string{filepath.Join(rootPath, "agents", "demo-3"), filepath.Join(project, ".worktrees", "demo-coder-3")} {
				if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
					t.Errorf("dead Ghostty layout created %s", path)
				}
			}
		})
	}
}

func ghosttySeatResource(binding launch.BindingRecord, handle string) (string, string, error) {
	for _, resource := range binding.Resources.Resources {
		if resource.Agent == handle {
			return resource.OpaqueID, strings.TrimPrefix(resource.OpaqueID, "ghostty:v1:terminal:"), nil
		}
	}
	return "", "", fmt.Errorf("%s is not bound", handle)
}
