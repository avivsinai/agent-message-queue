//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/creack/pty"
)

const startupSignalTestSession = "01999999-9999-7999-8999-999999999998"

// Signals stay in launch-local state, never user settings.
func TestStartupSignalFilesStayLaunchLocal(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("AppData", t.TempDir())
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	marker := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: launch.PiProvider, Kind: "trust", OpenedAt: "2026-12-17T14:00:00Z", PromptID: "launch-token", SessionID: startupSignalTestSession, Launch: &holder}
	ticket := launch.ExecutionTicket{Handle: "codex", LaunchNonce: "72727272-7272-4272-8272-727272727272", Provider: launch.PiProvider,
		AMQExecutable: "/opt/amq", DynamicArgv: []launch.DynamicArg{{Kind: launch.DynamicArgPiStartupExtension}}}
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
	if !strings.Contains(text, "session_start") || !strings.Contains(text, "turn_start") || strings.Contains(text, "project_trust") {
		t.Fatalf("Pi signal events = %s", text)
	}
}

// Execute the generated extension, not only its command substrings.
func TestWrittenStartupSignalsCloseMarker(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is required to execute the written Pi extension")
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h, _, real, markerPath := newCodexTrustDialogHarness(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("AppData", t.TempDir())
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	marker := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: launch.PiProvider, Cwd: real, Kind: "trust",
		OpenedAt: "2026-12-17T14:00:00Z", PromptID: "launch-token", SessionID: startupSignalTestSession, Launch: &holder}
	raw, _ := json.Marshal(marker)
	if err := os.WriteFile(markerPath, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	ticket := launch.ExecutionTicket{Handle: "codex", LaunchNonce: "72727272-7272-4272-8272-727272727272", Provider: launch.PiProvider,
		AMQExecutable: binary, DynamicArgv: []launch.DynamicArg{{Kind: launch.DynamicArgPiStartupExtension}}}
	paths, err := writeStartupSignalFiles(ticket, h.root, "codex", marker)
	if err != nil {
		t.Fatal(err)
	}
	defer removeStartupSignalFiles(paths)
	script := `import { pathToFileURL } from "node:url"; import fs from "node:fs"; const mod = await import(pathToFileURL(process.argv[1]).href); let session, turn; mod.default({ on: (event, callback) => { if (event === "session_start") session = callback; if (event === "turn_start") turn = callback; } }); if (!session || !turn) throw new Error("startup listeners missing"); session({reason: "reload"}); await new Promise((resolve) => setTimeout(resolve, 50)); if (!fs.existsSync(process.argv[2])) throw new Error("reload released Startup"); session({reason: "startup"}); const deadline = Date.now() + 2000; while (fs.existsSync(process.argv[2])) { if (Date.now() > deadline) throw new Error("Startup marker remains"); await new Promise((resolve) => setTimeout(resolve, 20)); }`
	command := exec.Command("node", "--experimental-strip-types", "--input-type=module", "--eval", script, paths[0], markerPath)
	command.Env = append(os.Environ(), cliHelperEnv+"=1", "AMQ_NO_UPDATE_CHECK=1", "AM_ROOT="+h.root, "AM_ME=codex")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("run written signal: %v\n%s", err, output)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(markerPath); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("written signal left the Startup marker")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// #2713 integration: non-held launches drop the pair without moving input.
func TestDropStartupSignalSlotsKeepsInitialInputLast(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("AppData", t.TempDir())
	project := t.TempDir()
	session := filepath.Join(project, "session")
	cwd := filepath.Join(project, "work")
	if err := os.MkdirAll(filepath.Join(session, "agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	provider := filepath.Join(binDir, "pi")
	amq := filepath.Join(binDir, "amq")
	for _, path := range []string{provider, amq} {
		if err := os.WriteFile(path, []byte("executable"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	const digest = "sha256:333c04dd151a2a6831c039cb9a651df29198be8a04e16ce861d4b6a34a11c954"
	nonce := "72727272-7272-4272-8272-727272727272"
	plan, err := launch.NewPiAdapter(provider).PlanFresh(launch.PlanRequest{Handle: "pi", LaunchNonce: nonce,
		ProjectRoot: project, SessionRoot: session, Cwd: cwd, AMQExecutable: amq, ResumePolicy: launch.ResumeEnabled,
		InitialInput: &launch.InitialInputRequest{Kind: launch.InitialInputArgument, Value: "bootstrap", SHA256: digest}})
	if err != nil {
		t.Fatal(err)
	}
	ticket, err := launch.NewExecutionTicket(launch.ExecutionTicketRequest{Handle: "pi", LaunchNonce: nonce,
		Mode: plan.AdapterMode, Provider: launch.PiProvider, ConversationID: plan.ConversationID,
		ProjectRoot: project, SessionRoot: session, Cwd: cwd, ProviderExecutable: provider, AMQExecutable: amq,
		TargetArgv: plan.Argv, DynamicArgv: plan.DynamicArgv, InitialInput: plan.InitialInput, TargetEnv: map[string]string{"LANG": "C"}})
	if err != nil {
		t.Fatal(err)
	}
	ticket = dropStartupSignalSlots(ticket)
	resolved, err := launch.ResolveExecutionArgv(ticket, []string{"LANG=C"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{provider, "--session-id", plan.ConversationID, "bootstrap"}
	if strings.Join(resolved, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("non-held argv = %v, want %v", resolved, want)
	}
}

func runHeldPiLaunchExecForTest(t *testing.T, version string, markerSession ...string) (string, string, string) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("AppData", t.TempDir())
	project := t.TempDir()
	session := filepath.Join(project, "session")
	if err := fsq.EnsureRootDirs(session); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(session, "pi"); err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	provider := filepath.Join(t.TempDir(), "pi")
	record := filepath.Join(project, "argv")
	script := "#!/bin/sh\nif test \"$1\" = --version; then printf '" + version + "\\n'; exit 0; fi\nprintf '%s\\n' \"$@\" > \"$STARTUP_RECORD\"\nif test -f \"$EXPECTED_SIGNAL\"; then printf 'exists\\n' >> \"$STARTUP_RECORD\"; fi\n"
	if err := os.WriteFile(provider, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	nonce := "72727272-7272-4272-8272-727272727272"
	plan, err := launch.NewPiAdapter(provider).PlanFresh(launch.PlanRequest{Handle: "pi", LaunchNonce: nonce,
		ProjectRoot: project, SessionRoot: session, Cwd: project, AMQExecutable: binary, ResumePolicy: launch.ResumeEnabled})
	if err != nil {
		t.Fatal(err)
	}
	ticket, err := launch.NewExecutionTicket(launch.ExecutionTicketRequest{Handle: "pi", LaunchNonce: nonce,
		Mode: plan.AdapterMode, Provider: launch.PiProvider, ConversationID: plan.ConversationID,
		ProjectRoot: project, SessionRoot: session, Cwd: project, ProviderExecutable: provider, AMQExecutable: binary,
		TargetArgv: plan.Argv, DynamicArgv: plan.DynamicArgv, TargetEnv: map[string]string{"LANG": "C"}})
	if err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(session)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(session, identity)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := launch.AcquireLease(root, nonce)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.LockHandles("pi"); err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteExecutionTicket(root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteConversation(root, lease, launch.ConversationRecord{Version: launch.ConversationVersion,
		Handle: "pi", State: launch.CapturePending, LaunchNonce: nonce}); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	_ = root.Close()
	marker := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: launch.PiProvider, Cwd: project, Kind: "trust",
		OpenedAt: time.Now().UTC().Format(time.RFC3339Nano), PromptID: "launch-token"}
	if len(markerSession) > 0 {
		marker.SessionID = markerSession[0]
	}
	raw, _ := json.Marshal(marker)
	markerPath := filepath.Join(session, "agents", "pi", ".wake.dialog")
	if err := os.WriteFile(markerPath, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	path, err := launch.StartupSignalPath(ticket, launch.DynamicArgPiStartupExtension)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"__launch-exec", "--root", session, "--handle", "pi", "--nonce", nonce, "--target", provider, "--"}
	args = append(args, plan.Argv...)
	command := exec.Command(binary, args...)
	command.Dir = project
	command.Env = append(os.Environ(), cliHelperEnv+"=1", "AMQ_NO_UPDATE_CHECK=1",
		"AM_ROOT="+session, "AM_ME=pi", "STARTUP_RECORD="+record, "EXPECTED_SIGNAL="+path, "LANG=C")
	terminal, err := pty.Start(command)
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	copyDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(&output, terminal)
		close(copyDone)
	}()
	waitDone := make(chan error, 1)
	go func() { waitDone <- command.Wait() }()
	var waitErr error
	timedOut := false
	select {
	case waitErr = <-waitDone:
	case <-time.After(30 * time.Second):
		timedOut = true
		_ = command.Process.Kill()
		<-waitDone
	}
	_ = terminal.Close()
	select {
	case <-copyDone:
	case <-time.After(5 * time.Second):
		t.Fatal("provider output copy did not stop")
	}
	if timedOut {
		t.Fatalf("held __launch-exec exceeded 30s\n%s", output.Bytes())
	}
	if waitErr != nil {
		t.Fatalf("held __launch-exec: %v\n%s", waitErr, output.Bytes())
	}
	return record, markerPath, path
}

// The provider must see its launch-local signal file after argv resolution.
func TestHeldPiLaunchExecWritesSignalBeforeResolve(t *testing.T) {
	record, _, path := runHeldPiLaunchExecForTest(t, "1.8.0")
	argv, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(argv)), "\n")
	found := false
	for i, line := range lines {
		if line == "--extension" && i+1 < len(lines) && lines[i+1] == path {
			found = true
		}
	}
	if !found || lines[len(lines)-1] != "exists" {
		t.Fatalf("provider argv/file = %q, want --extension %s and an existing file", argv, path)
	}
}

func TestLaunchExecDropsHoldWhenPiEvidenceUnavailable(t *testing.T) {
	_, markerPath, _ := runHeldPiLaunchExecForTest(t, "unknown")
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("unavailable Pi evidence left the Startup marker: %v", err)
	}
}

func TestLaunchExecDropsHoldWhenSignalSetupFails(t *testing.T) {
	_, markerPath, _ := runHeldPiLaunchExecForTest(t, "1.8.0", "01999999-9999-7999-8999-999999999999")
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("failed signal setup left the Startup marker: %v", err)
	}
}

// The launch-private directory guard requires a real 0700 directory.
func TestStartupSignalFileRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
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

// Wrong tokens and sessions must retain the hold.
func TestStartupSignalCloseRequiresExactLaunch(t *testing.T) {
	h, _, real, markerPath := newCodexTrustDialogHarness(t)
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	held := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: launch.PiProvider, Cwd: real, Kind: "trust",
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
	child := exec.Command("/bin/sh", "-c", "sleep 30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = child.Process.Kill()
		_, _ = child.Process.Wait()
	}()
	childHolder, err := launch.HolderOf(child.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	wrong = held
	wrong.Launch = &childHolder
	raw, _ = json.Marshal(wrong)
	if err := os.WriteFile(markerPath, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runWakeDialog(startupSignalCloseArgs(h.root, "codex", wrong), startupCloseStdin{}); err != nil {
		t.Fatal(err)
	}
	if got := readStartupMarkerForTest(t, markerPath); got.Launch == nil || got.Launch.PID != childHolder.PID {
		t.Fatalf("a provider token from outside the launch ancestry closed the marker: %#v", got)
	}
	raw, _ = json.Marshal(held)
	if err := os.WriteFile(markerPath, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runWakeDialog(startupSignalCloseArgs(h.root, "codex", held), startupCloseStdin{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("exact launch close left marker: %v", err)
	}
}

// The managed wrapper keeps the launch PID through the provider exec.
func TestBindStartupConversationUsesManagedWrapperProcess(t *testing.T) {
	h, _, real, markerPath := newCodexTrustDialogHarness(t)
	marker := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: launch.PiProvider, Cwd: real,
		Kind: "trust", OpenedAt: "2026-12-17T14:00:00Z", Launch: &launch.HolderIdentity{PID: 1, ProcessStart: "outer"}}
	raw, _ := json.Marshal(marker)
	if err := os.WriteFile(markerPath, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	bound, err := bindStartupConversation(h.root, "codex", marker, startupSignalTestSession, "72727272-7272-4272-8272-727272727272")
	if err != nil {
		t.Fatal(err)
	}
	if bound.Launch == nil || bound.Launch.PID != os.Getpid() || bound.SessionID != startupSignalTestSession || bound.SignalNonce != "72727272-7272-4272-8272-727272727272" {
		t.Fatalf("bound marker = %#v", bound)
	}
	if got := readStartupMarkerForTest(t, markerPath); got.Launch == nil || got.Launch.PID != os.Getpid() {
		t.Fatalf("persisted launch = %#v", got.Launch)
	}
}

// Plan placeholders are not provider session IDs.
func TestStartupProviderSessionIgnoresPlanPlaceholders(t *testing.T) {
	for _, id := range []string{"${conversation_id}", "__AMQ_CONVERSATION__"} {
		if got := startupProviderSessionID([]string{"pi", "--session-id", id}); got != "" {
			t.Fatalf("placeholder %q became session %q", id, got)
		}
	}
}

// Codex 0.178.0 writes session_meta during session construction, before a turn.
func TestCodexSessionMetaReleasesWithoutTurn(t *testing.T) {
	openedAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	path := filepath.Join(t.TempDir(), "rollout-2026-12-17T14-00-00-"+startupSignalTestSession+".jsonl")
	meta := `{"timestamp":"` + openedAt.Format(time.RFC3339Nano) + `","type":"session_meta","payload":{"id":"` + startupSignalTestSession + `","thread_source":"user","source":"cli"}}`
	if err := os.WriteFile(path, []byte(meta+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	identity, err := fileIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	state := &codexTurnScan{first: true}
	if !scanCodexTurn(state, path, identity, startupSignalTestSession, openedAt) {
		t.Fatal("session_meta without a turn did not release Startup")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if !scanCodexTurn(state, path, identity, startupSignalTestSession, openedAt) {
		t.Fatal("final session_meta evidence performed another file read")
	}
}

// A root task_started remains valid when an older rollout has no new metadata.
func TestCodexRolloutTurnEvidence(t *testing.T) {
	openedAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout-2026-12-17T14-00-00-"+startupSignalTestSession+".jsonl")
	meta := `{"timestamp":"` + openedAt.Add(-time.Second).Format(time.RFC3339Nano) + `","type":"session_meta","payload":{"id":"` + startupSignalTestSession + `","thread_source":"user","source":"cli"}}`
	turn := `{"timestamp":"` + openedAt.Add(time.Second).Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"task_started","turn_id":"turn-1","turn_attribution":{"root_turn_id":"turn-1","turn_trigger":"user"}}}`
	if err := os.WriteFile(path, []byte(meta+"\n"+turn+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	identity, err := fileIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	wrongIdentity := &codexTurnScan{first: true}
	if scanCodexTurn(wrongIdentity, path, codexFileIdentity{}, startupSignalTestSession, openedAt) {
		t.Fatal("a different rollout identity passed")
	}
	state := &codexTurnScan{first: true}
	if !scanCodexTurn(state, path, identity, startupSignalTestSession, openedAt) {
		t.Fatal("real root task_started did not prove the first turn")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if !scanCodexTurn(state, path, identity, startupSignalTestSession, openedAt) {
		t.Fatal("final evidence performed another file read")
	}
	for _, test := range []struct{ name, meta, turn string }{
		{"wrong thread", strings.Replace(meta, startupSignalTestSession, "01999999-9999-7999-8999-999999999999", 1), turn},
		{"subagent", strings.Replace(meta, `"user"`, `"subagent"`, 1), turn},
		{"non-root turn", meta, strings.Replace(turn, `"root_turn_id":"turn-1"`, `"root_turn_id":"root"`, 1)},
		{"missing time", meta, `{"type":"event_msg","payload":{"type":"task_started","turn_id":"turn-1","turn_attribution":{"root_turn_id":"turn-1"}}}`},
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
			if scanCodexTurn(&codexTurnScan{first: true}, candidate, candidateIdentity, startupSignalTestSession, openedAt) {
				t.Fatal("invalid rollout released Startup")
			}
		})
	}
}

func TestCodexLaterSessionMetaMustMatchLaunch(t *testing.T) {
	openedAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	path := filepath.Join(t.TempDir(), "rollout-2026-12-17T14-00-00-"+startupSignalTestSession+".jsonl")
	first := `{"timestamp":"` + openedAt.Add(-time.Second).Format(time.RFC3339Nano) + `","type":"session_meta","payload":{"id":"` + startupSignalTestSession + `","thread_source":"user"}}`
	wrongRelease := `{"timestamp":"` + openedAt.Format(time.RFC3339Nano) + `","type":"session_meta","payload":{"id":"01999999-9999-7999-8999-999999999999","thread_source":"user"}}`
	if err := os.WriteFile(path, []byte(first+"\n"+wrongRelease+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	identity, err := fileIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	if scanCodexTurn(&codexTurnScan{first: true}, path, identity, startupSignalTestSession, openedAt) {
		t.Fatal("a later session_meta for another thread released Startup")
	}
}

// Rollout read-bound check: repeated whole-file scans and long lines blocked release.
func TestCodexRolloutScanResumesAndSkipsOversizedLines(t *testing.T) {
	openedAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	path := filepath.Join(t.TempDir(), "rollout-2026-12-17T14-00-00-"+startupSignalTestSession+".jsonl")
	meta := `{"timestamp":"` + openedAt.Add(-time.Second).Format(time.RFC3339Nano) + `","type":"session_meta","payload":{"id":"` + startupSignalTestSession + `","thread_source":"user"}}`
	turn := `{"timestamp":"` + openedAt.Add(time.Second).Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"task_started","turn_id":"turn-1","turn_attribution":{"root_turn_id":"turn-1"}}}`
	large := `{"timestamp":"` + openedAt.Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"other","text":"` + strings.Repeat("x", codexTurnPendingLimit+1) + `"}}`
	if err := os.WriteFile(path, []byte(meta+"\n"+large+"\n"+turn[:len(turn)/2]), 0o600); err != nil {
		t.Fatal(err)
	}
	identity, err := fileIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	state := &codexTurnScan{first: true}
	if scanCodexTurn(state, path, identity, startupSignalTestSession, openedAt) {
		t.Fatal("partial task_started line released Startup")
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(turn[len(turn)/2:] + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if !scanCodexTurn(state, path, identity, startupSignalTestSession, openedAt) {
		t.Fatal("resumed scan did not skip the oversized line and find task_started")
	}
}

// Use real descriptors and process identity for rollout evidence.
// The dedicated launch root keeps the descendant scan within this fixture's own children.
func TestCodexEmbeddedTurnEvidenceUsesRealProcessInputs(t *testing.T) {
	if runtime.GOOS == "darwin" {
		if _, err := exec.LookPath("lsof"); err != nil {
			t.Skip("lsof is required to inspect the real Codex descriptor")
		}
	}
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	openedAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	path := filepath.Join(t.TempDir(), "rollout-2026-12-17T14-00-00-"+startupSignalTestSession+".jsonl")
	meta := `{"timestamp":"` + openedAt.Format(time.RFC3339Nano) + `","type":"session_meta","payload":{"id":"` + startupSignalTestSession + `","thread_source":"user"}}`
	turn := `{"timestamp":"` + openedAt.Add(time.Second).Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"task_started","turn_id":"turn-1","turn_attribution":{"root_turn_id":"turn-1"}}}`
	if err := os.WriteFile(path, []byte(meta+"\n"+turn+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	marker := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: "codex", SessionID: startupSignalTestSession,
		OpenedAt: openedAt.Format(time.RFC3339Nano), RolloutEvidence: true, Launch: &holder}
	wrongHolder := holder
	wrongHolder.ProcessStart = "not-the-live-process"
	wrongMarker := marker
	wrongMarker.Launch = &wrongHolder
	if codexEmbeddedStartupReady(wrongMarker) {
		t.Fatal("a stale launch holder released Startup")
	}
	if !codexEmbeddedStartupReady(marker) {
		locatedPath, identity, locateErr := codexEmbeddedRollout(marker)
		state := codexTurnScanForMarker(marker)
		t.Fatalf("the real launch-owned descriptor did not release Startup: locate=%s %#v %v state=%+v", locatedPath, identity, locateErr, state)
	}
	fresh := marker
	fresh.SessionID = ""
	if !codexEmbeddedStartupReady(fresh) {
		t.Fatalf("fresh launch did not bind its rollout session_meta: %+v", codexTurnScanForMarker(fresh))
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	func() {
		fixture := t.TempDir()
		pidFile := filepath.Join(fixture, "child.pid")
		readyFile := filepath.Join(fixture, "ready")
		root := exec.Command("/bin/sh", "-c", `trap 'kill "$child" 2>/dev/null; wait "$child" 2>/dev/null' TERM INT EXIT
			/bin/sh -c 'exec 3<"$1"; echo ready > "$2"; exec sleep 30 <&3' sh "$1" "$2" &
			child=$!
			echo "$child" > "$3"
			wait "$child"`, "sh", path, readyFile, pidFile)
		var rootStderr bytes.Buffer
		root.Stderr = &rootStderr
		if err := root.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = root.Process.Signal(syscall.SIGTERM)
			_, _ = root.Process.Wait()
		}()
		deadline := time.Now().Add(5 * time.Second)
		for {
			rawPID, _ := os.ReadFile(pidFile)
			ready, _ := os.ReadFile(readyFile)
			childPID, pidErr := strconv.Atoi(strings.TrimSpace(string(rawPID)))
			if pidErr == nil && childPID > 0 && string(ready) == "ready\n" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("descendant fixture was not ready: pid=%q ready=%q stderr=%q", rawPID, ready, rootStderr.String())
			}
			time.Sleep(10 * time.Millisecond)
		}
		parentHolder, err := launch.HolderOf(root.Process.Pid)
		if err != nil {
			t.Fatal(err)
		}
		descendant := marker
		descendant.Launch = &parentHolder
		if !codexEmbeddedStartupReady(descendant) {
			locatedPath, identity, locateErr := codexEmbeddedRollout(descendant)
			t.Fatalf("a rollout held by the launch PID's descendant did not release Startup: locate=%s %#v %v state=%+v", locatedPath, identity, locateErr, codexTurnScanForMarker(descendant))
		}
	}()
	file, err = os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "darwin" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		other, err := codexDarwinOtherRolloutHolder(ctx, path, map[int]bool{})
		if err != nil || !other {
			t.Fatalf("unowned rollout holder = %v, %v; want refusal", other, err)
		}
		other, err = codexDarwinOtherRolloutHolder(ctx, path, map[int]bool{os.Getpid(): true})
		if err != nil || other {
			t.Fatalf("launch-owned rollout holder = %v, %v; want acceptance", other, err)
		}
	}
	marker.Launch = nil
	if codexEmbeddedStartupReady(marker) {
		t.Fatal("shared-client evidence released without a launch")
	}
}

func TestCodexEmbeddedStartupIgnoresUnreadableDescendant(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("non-dumpable process descriptor permissions require Linux /proc")
	}
	if os.Geteuid() == 0 {
		t.Skip("root can read a non-dumpable child's descriptors, so permission denial is unavailable")
	}
	openedAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	path := filepath.Join(t.TempDir(), "rollout-2026-12-17T14-00-00-"+startupSignalTestSession+".jsonl")
	meta := `{"timestamp":"` + openedAt.Format(time.RFC3339Nano) + `","type":"session_meta","payload":{"id":"` + startupSignalTestSession + `","thread_source":"user"}}`
	turn := `{"timestamp":"` + openedAt.Add(time.Second).Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"task_started","turn_id":"turn-1","turn_attribution":{"root_turn_id":"turn-1"}}}`
	if err := os.WriteFile(path, []byte(meta+"\n"+turn+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	marker := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: launch.CodexProvider,
		SessionID: startupSignalTestSession, OpenedAt: openedAt.Format(time.RFC3339Nano), RolloutEvidence: true}
	fixture := t.TempDir()
	pidFile := filepath.Join(fixture, "child.pid")
	readyFile := filepath.Join(fixture, "ready")
	helperReady := filepath.Join(fixture, "helper-ready")
	helperStderr := filepath.Join(fixture, "helper-stderr")
	blockedPIDFile := filepath.Join(fixture, "blocked.pid")
	script := `trap 'kill "$rolloutChild" "$blockedChild" 2>/dev/null; wait "$rolloutChild" "$blockedChild" 2>/dev/null' TERM INT EXIT
		/bin/sh -c 'exec 3<"$1"; echo ready > "$2"; exec sleep 30 <&3' sh "$1" "$2" &
		rolloutChild=$!
		echo "$rolloutChild" > "$3"
		AMQ_TEST_CODEX_NONDUMPABLE=1 "$4" -test.run='^TestCodexNonDumpableStartupHelper$' > "$5" 2> "$6" &
		blockedChild=$!
		echo "$blockedChild" > "$7"
		wait "$rolloutChild"`
	root := exec.Command("/bin/sh", "-c", script, "sh", path, readyFile, pidFile, os.Args[0], helperReady, helperStderr, blockedPIDFile)
	var rootStderr bytes.Buffer
	root.Stderr = &rootStderr
	if err := root.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = root.Process.Signal(syscall.SIGTERM)
		_, _ = root.Process.Wait()
	}()
	var childPID, blockedPID int
	deadline := time.Now().Add(5 * time.Second)
	for {
		rawPID, _ := os.ReadFile(pidFile)
		ready, _ := os.ReadFile(readyFile)
		blockedRaw, _ := os.ReadFile(blockedPIDFile)
		blockedReady, _ := os.ReadFile(helperReady)
		var pidErr, blockedErr error
		childPID, pidErr = strconv.Atoi(strings.TrimSpace(string(rawPID)))
		blockedPID, blockedErr = strconv.Atoi(strings.TrimSpace(string(blockedRaw)))
		if pidErr == nil && blockedErr == nil && childPID > 0 && blockedPID > 0 && string(ready) == "ready\n" && string(blockedReady) == "ready\n" {
			break
		}
		if time.Now().After(deadline) {
			helperError, _ := os.ReadFile(helperStderr)
			t.Fatalf("descendant fixture was not ready: pid=%q ready=%q helper-ready=%q stderr=%q helper-stderr=%q", rawPID, ready, blockedReady, rootStderr.String(), helperError)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.ReadDir(filepath.Join("/proc", strconv.Itoa(blockedPID), "fd")); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("non-dumpable helper descriptor error = %v, want permission denied", err)
	}
	parentHolder, err := launch.HolderOf(root.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	parents := map[int]int{root.Process.Pid: os.Getpid(), childPID: root.Process.Pid, blockedPID: root.Process.Pid}
	oldParents := codexProcessParentsForDiscovery
	t.Cleanup(func() { codexProcessParentsForDiscovery = oldParents })
	codexProcessParentsForDiscovery = func(context.Context) (map[int]int, error) {
		return parents, nil
	}
	descendant := marker
	descendant.Launch = &parentHolder
	if !codexEmbeddedStartupReady(descendant) {
		locatedPath, identity, locateErr := codexEmbeddedRollout(descendant)
		t.Fatalf("a rollout held by the launch PID's descendant did not release Startup: locate=%s %#v %v", locatedPath, identity, locateErr)
	}
}

// Review finding: a rollout held by another process could release this launch's Startup hold.
func TestCodexEmbeddedRolloutRefusesAnotherHolder(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the other-holder check uses lsof on macOS")
	}
	if _, err := exec.LookPath("lsof"); err != nil {
		t.Skip("lsof is required to inspect rollout holders")
	}
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	openedAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	path := filepath.Join(t.TempDir(), "rollout-2026-12-17T14-00-00-"+startupSignalTestSession+".jsonl")
	meta := `{"timestamp":"` + openedAt.Format(time.RFC3339Nano) + `","type":"session_meta","payload":{"id":"` + startupSignalTestSession + `","thread_source":"user"}}`
	if err := os.WriteFile(path, []byte(meta+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	marker := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: launch.CodexProvider,
		SessionID: startupSignalTestSession, OpenedAt: openedAt.Format(time.RFC3339Nano), RolloutEvidence: true, Launch: &holder}
	pidFile := filepath.Join(t.TempDir(), "other-holder.pid")
	holderCmd := exec.Command("/bin/sh", "-c", `sleep 30 < "$1" >/dev/null 2>&1 & echo $! > "$2"`, "sh", path, pidFile)
	if err := holderCmd.Run(); err != nil {
		t.Fatal(err)
	}
	rawPID, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	otherPID, err := strconv.Atoi(strings.TrimSpace(string(rawPID)))
	if err != nil {
		t.Fatal(err)
	}
	otherProcess, err := os.FindProcess(otherPID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = otherProcess.Kill() }()
	if _, _, err := codexEmbeddedRollout(marker); !errors.Is(err, errCodexThreadNotReady) {
		t.Fatalf("another rollout holder produced error %v, want %v", err, errCodexThreadNotReady)
	}
}
