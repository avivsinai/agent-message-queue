//go:build darwin || linux

package cli

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/launch"
)

const startupSignalTestSession = "01999999-9999-7999-8999-999999999998"

func TestStartupSignalFilesStayLaunchLocal(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "claude-config"))
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	marker := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: "claude", Kind: "bypass", OpenedAt: "2026-12-17T14:00:00Z", PromptID: "launch-token", SessionID: startupSignalTestSession, Launch: &holder}
	for _, provider := range []string{launch.ClaudeProvider, launch.PiProvider} {
		t.Run(provider, func(t *testing.T) {
			kind := launch.DynamicArgClaudeStartupSettings
			if provider == launch.PiProvider {
				kind = launch.DynamicArgPiStartupExtension
				marker.Harness = launch.PiProvider
			}
			ticket := launch.ExecutionTicket{Handle: "codex", LaunchNonce: "72727272-7272-4272-8272-727272727272", Provider: provider,
				AMQExecutable: "/opt/amq", DynamicArgv: []launch.DynamicArg{{Kind: kind}}}
			paths, err := writeStartupSignalFiles(ticket, "/queue/root", "codex", marker)
			if err != nil {
				t.Fatal(err)
			}
			defer removeStartupSignalFiles(paths)
			if len(paths) != 1 || !strings.HasPrefix(paths[0], home) {
				t.Fatalf("signal paths = %v, want scratch HOME", paths)
			}
			info, err := os.Stat(paths[0])
			if err != nil || info.Mode().Perm() != 0o600 {
				t.Fatalf("signal file mode = %v, %v", info.Mode(), err)
			}
			raw, err := os.ReadFile(paths[0])
			if err != nil {
				t.Fatal(err)
			}
			text := string(raw)
			if !strings.Contains(text, marker.PromptID) || !strings.Contains(text, marker.SessionID) {
				t.Fatalf("signal is not launch/session bound: %s", text)
			}
			if provider == launch.ClaudeProvider {
				if !strings.Contains(text, "UserPromptSubmit") || strings.Contains(text, "SessionStart") {
					t.Fatalf("Claude signal events = %s", text)
				}
			} else if !strings.Contains(text, "turn_start") || strings.Contains(text, "project_trust") {
				t.Fatalf("Pi signal events = %s", text)
			}
		})
	}
}

func TestStartupSignalFileRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("signal"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "settings.json")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if err := writeLaunchPrivateFile(path, []byte("signal")); err == nil {
		t.Fatal("symlink signal file passed the launch-local guard")
	}
}

func TestStartupSignalCloseRequiresExactLaunch(t *testing.T) {
	h, _, real, markerPath := newCodexTrustDialogHarness(t)
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	held := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: "claude", Cwd: real, Kind: "bypass",
		OpenedAt: "2026-12-17T14:00:00Z", PromptID: "right-token", SessionID: startupSignalTestSession, Launch: &holder}
	raw, _ := json.Marshal(held)
	if err := os.WriteFile(markerPath, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	wrong := held
	wrong.PromptID = "wrong-token"
	if err := runWakeDialog(startupSignalCloseArgs(h.root, "codex", wrong), startupCloseStdin{}); err != nil {
		t.Fatal(err)
	}
	if got := readStartupMarkerForTest(t, markerPath); got.PromptID != held.PromptID {
		t.Fatalf("wrong token closed marker: %#v", got)
	}
	wrong = held
	wrong.SessionID = "01999999-9999-7999-8999-999999999999"
	if err := runWakeDialog(startupSignalCloseArgs(h.root, "codex", wrong), startupCloseStdin{}); err != nil {
		t.Fatal(err)
	}
	if got := readStartupMarkerForTest(t, markerPath); got.SessionID != held.SessionID {
		t.Fatalf("wrong session closed marker: %#v", got)
	}
	if err := runWakeDialog(startupSignalCloseArgs(h.root, "codex", held), startupCloseStdin{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("exact launch close left marker: %v", err)
	}
}

func TestBindStartupConversationUsesRelayProcess(t *testing.T) {
	h, _, real, markerPath := newCodexTrustDialogHarness(t)
	marker := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: "claude", Cwd: real,
		Kind: "bypass", OpenedAt: "2026-12-17T14:00:00Z", Launch: &launch.HolderIdentity{PID: 1, ProcessStart: "outer"}}
	raw, _ := json.Marshal(marker)
	if err := os.WriteFile(markerPath, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	bound, err := bindStartupConversation(h.root, "codex", marker, startupSignalTestSession)
	if err != nil {
		t.Fatal(err)
	}
	if bound.Launch == nil || bound.Launch.PID != os.Getpid() || bound.SessionID != startupSignalTestSession {
		t.Fatalf("bound marker = %#v", bound)
	}
	if got := readStartupMarkerForTest(t, markerPath); got.Launch == nil || got.Launch.PID != os.Getpid() {
		t.Fatalf("persisted launch = %#v", got.Launch)
	}
}

func TestStartupProviderSessionIgnoresPlanPlaceholders(t *testing.T) {
	for _, id := range []string{"${conversation_id}", "__AMQ_CONVERSATION__"} {
		if got := startupProviderSessionID([]string{"claude", "--session-id", id}); got != "" {
			t.Fatalf("placeholder %q became session %q", id, got)
		}
	}
}

func TestStartupHoldPipeClosesOnlyAfterMarkerRelease(t *testing.T) {
	h, _, real, markerPath := newCodexTrustDialogHarness(t)
	held := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: "pi", Cwd: real, OpenedAt: "2026-12-17T14:00:00Z"}
	raw, _ := json.Marshal(held)
	if err := os.WriteFile(markerPath, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	readEnd, hold, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = readEnd.Close() }()
	watcher, err := watchStartupHold(h.root, "codex", held, hold)
	if err != nil {
		t.Fatal(err)
	}
	defer watcher.Close()
	readResult := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, readEnd)
		readResult <- err
	}()
	select {
	case err := <-readResult:
		t.Fatalf("pipe released with Startup present: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	if err := runWakeDialog(startupCloseArgs(h.root, "codex", held), startupCloseStdin{}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-readResult:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("pipe did not close after exact Startup removal")
	}
}

func TestAgyOnlyWorkingReleasesStartup(t *testing.T) {
	h, _, real, markerPath := newCodexTrustDialogHarness(t)
	held := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: "agy", Cwd: real, Kind: "bypass", OpenedAt: "2026-12-17T14:00:00Z"}
	raw, _ := json.Marshal(held)
	if err := os.WriteFile(markerPath, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	sink, err := newAgyDialogSink(h.root, "codex", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sink.Close() }()
	for _, state := range []struct{ state, kind string }{{"idle", ""}, {"blocked", "auth"}, {"blocked", "permission"}, {"blocked", "future"}, {"done", ""}} {
		sink.onState(state.state, state.kind)
		if got := readStartupMarkerForTest(t, markerPath); got.OpenedAt != held.OpenedAt {
			t.Fatalf("%s/%s released Startup: %#v", state.state, state.kind, got)
		}
	}
	sink.startupKind = "other-kind"
	sink.onState("working", "")
	if got := readStartupMarkerForTest(t, markerPath); got.Kind != held.Kind {
		t.Fatalf("working released a different Startup kind: %#v", got)
	}
	sink.startupKind = held.Kind
	sink.onState("working", "")
	raw, err = os.ReadFile(markerPath)
	if err != nil {
		t.Fatal(err)
	}
	var marker wakeDialogMarker
	if json.Unmarshal(raw, &marker) != nil || !agyTurnMarker(marker) {
		t.Fatalf("working marker = %s", raw)
	}
}

func TestCodexRolloutTurnEvidence(t *testing.T) {
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	openedAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout-2026-12-17T14-00-00-"+startupSignalTestSession+".jsonl")
	meta := `{"type":"session_meta","payload":{"id":"` + startupSignalTestSession + `","thread_source":"user"}}`
	turn := `{"type":"event_msg","payload":{"type":"turn_started","turn_id":"turn-1","root_turn_id":"turn-1","started_at":"` + openedAt.Add(time.Second).Format(time.RFC3339Nano) + `"}}`
	if err := os.WriteFile(path, []byte(meta+"\n"+turn+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	identity, err := fileIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	if codexRolloutHasTurnStarted(path, startupSignalTestSession, openedAt, codexFileIdentity{}) {
		t.Fatal("a different rollout identity passed")
	}
	if !codexRolloutHasTurnStarted(path, startupSignalTestSession, openedAt, identity) {
		t.Fatal("exact root TurnStarted did not prove the first turn")
	}
	for _, test := range []struct{ name, meta, turn string }{
		{"wrong thread", strings.Replace(meta, startupSignalTestSession, "01999999-9999-7999-8999-999999999999", 1), turn},
		{"subagent", strings.Replace(meta, `"user"`, `"subagent"`, 1), turn},
		{"non-root turn", meta, strings.Replace(turn, `"root_turn_id":"turn-1"`, `"root_turn_id":"root"`, 1)},
		{"missing time", meta, `{"type":"event_msg","payload":{"type":"turn_started","turn_id":"turn-1"}}`},
		{"old turn", meta, strings.Replace(turn, openedAt.Add(time.Second).Format(time.RFC3339Nano), openedAt.Add(-time.Second).Format(time.RFC3339Nano), 1)},
	} {
		t.Run(test.name, func(t *testing.T) {
			candidate := filepath.Join(dir, strings.ReplaceAll(test.name, " ", "-")+".jsonl")
			if err := os.WriteFile(candidate, []byte(test.meta+"\n"+test.turn+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			candidateIdentity, err := fileIdentity(candidate)
			if err != nil {
				t.Fatal(err)
			}
			if codexRolloutHasTurnStarted(candidate, startupSignalTestSession, openedAt, candidateIdentity) {
				t.Fatal("invalid rollout released Startup")
			}
		})
	}
	marker := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: "codex", SessionID: startupSignalTestSession,
		OpenedAt: openedAt.Format(time.RFC3339Nano), Launch: &holder}
	parents := map[int]int{os.Getpid(): 0, 4242: os.Getpid(), 4343: 0}
	oldParents, oldOpen, oldInspect := codexTurnProcessParents, codexTurnOpenRollouts, codexTurnInspectProcess
	t.Cleanup(func() {
		codexTurnProcessParents, codexTurnOpenRollouts, codexTurnInspectProcess = oldParents, oldOpen, oldInspect
	})
	codexTurnProcessParents = func(context.Context) (map[int]int, error) { return parents, nil }
	codexTurnOpenRollouts = func(_ context.Context, pid int) ([]codexOpenRollout, error) {
		if pid == 4242 || pid == 4343 {
			return []codexOpenRollout{{HolderPID: pid, Path: path, Identity: identity}}, nil
		}
		return nil, nil
	}
	codexTurnInspectProcess = func(int) wakeProcessInfo { return wakeProcessInfo{Executable: "codex"} }
	if codexEmbeddedTurnStarted(marker) {
		t.Fatal("a second rollout holder outside the launch released Startup")
	}
	codexTurnOpenRollouts = func(_ context.Context, pid int) ([]codexOpenRollout, error) {
		if pid == 4242 {
			return []codexOpenRollout{{HolderPID: pid, Path: path, Identity: identity}}, nil
		}
		return nil, nil
	}
	if !codexEmbeddedTurnStarted(marker) {
		t.Fatal("sole launch holder did not release")
	}
	marker.Launch = nil // daemon/shared-client evidence is never launch-local
	if codexEmbeddedTurnStarted(marker) {
		t.Fatal("daemon-shaped marker released without a launch")
	}
}
