//go:build darwin || linux

package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/creack/pty"
)

const startupSignalTestSession = "01999999-9999-7999-8999-999999999998"

// Owner boundary: signals stay in scratch launch state, never user settings.
func TestStartupSignalFilesStayLaunchLocal(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("AppData", t.TempDir())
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

// Pre-merge mutant probe: substring checks missed broken hook commands.
func TestWrittenStartupSignalsCloseMarker(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, provider := range []string{launch.ClaudeProvider, launch.PiProvider} {
		t.Run(provider, func(t *testing.T) {
			h, _, real, markerPath := newCodexTrustDialogHarness(t)
			t.Setenv("HOME", t.TempDir())
			t.Setenv("XDG_STATE_HOME", t.TempDir())
			t.Setenv("AppData", t.TempDir())
			holder, err := launch.HolderOf(os.Getpid())
			if err != nil {
				t.Fatal(err)
			}
			marker := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: provider, Cwd: real, Kind: "bypass",
				OpenedAt: "2026-12-17T14:00:00Z", PromptID: "launch-token", SessionID: startupSignalTestSession, Launch: &holder}
			raw, _ := json.Marshal(marker)
			if err := os.WriteFile(markerPath, append(raw, '\n'), 0o600); err != nil {
				t.Fatal(err)
			}
			kind := launch.DynamicArgClaudeStartupSettings
			if provider == launch.PiProvider {
				kind = launch.DynamicArgPiStartupExtension
			}
			ticket := launch.ExecutionTicket{Handle: "codex", LaunchNonce: "72727272-7272-4272-8272-727272727272", Provider: provider,
				AMQExecutable: binary, DynamicArgv: []launch.DynamicArg{{Kind: kind}}}
			paths, err := writeStartupSignalFiles(ticket, h.root, "codex", marker)
			if err != nil {
				t.Fatal(err)
			}
			defer removeStartupSignalFiles(paths)
			var command *exec.Cmd
			if provider == launch.ClaudeProvider {
				var settings struct {
					Hooks struct {
						UserPromptSubmit []struct {
							Hooks []struct {
								Command string `json:"command"`
							} `json:"hooks"`
						} `json:"UserPromptSubmit"`
					} `json:"hooks"`
				}
				raw, err := os.ReadFile(paths[0])
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(raw, &settings); err != nil {
					t.Fatal(err)
				}
				command = exec.Command("/bin/sh", "-c", settings.Hooks.UserPromptSubmit[0].Hooks[0].Command)
			} else {
				script := `import { pathToFileURL } from "node:url"; import fs from "node:fs"; const mod = await import(pathToFileURL(process.argv[1]).href); let turn; mod.default({ on: (event, callback) => { if (event === "turn_start") turn = callback; } }); if (!turn) throw new Error("turn_start listener missing"); turn(); const deadline = Date.now() + 2000; while (fs.existsSync(process.argv[2])) { if (Date.now() > deadline) throw new Error("Startup marker remains"); await new Promise((resolve) => setTimeout(resolve, 20)); }`
				command = exec.Command("node", "--experimental-strip-types", "--input-type=module", "--eval", script, paths[0], markerPath)
			}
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
		})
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
	provider := filepath.Join(binDir, "claude")
	amq := filepath.Join(binDir, "amq")
	for _, path := range []string{provider, amq} {
		if err := os.WriteFile(path, []byte("executable"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	const digest = "sha256:333c04dd151a2a6831c039cb9a651df29198be8a04e16ce861d4b6a34a11c954"
	nonce := "72727272-7272-4272-8272-727272727272"
	plan, err := launch.NewClaudeAdapter(provider).PlanFresh(launch.PlanRequest{Handle: "claude", LaunchNonce: nonce,
		ProjectRoot: project, SessionRoot: session, Cwd: cwd, AMQExecutable: amq, ResumePolicy: launch.ResumeEnabled,
		InitialInput: &launch.InitialInputRequest{Kind: launch.InitialInputArgument, Value: "bootstrap", SHA256: digest}})
	if err != nil {
		t.Fatal(err)
	}
	ticket, err := launch.NewExecutionTicket(launch.ExecutionTicketRequest{Handle: "claude", LaunchNonce: nonce,
		Mode: plan.AdapterMode, Provider: launch.ClaudeProvider, ConversationID: plan.ConversationID,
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

// #2713 merge review: the reader resolved argv before the writer created
// the signal file, so every held launch lost its automatic release.
func TestHeldClaudeLaunchExecWritesSignalBeforeResolve(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("AppData", t.TempDir())
	project := t.TempDir()
	session := filepath.Join(project, "session")
	if err := fsq.EnsureRootDirs(session); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(session, "claude"); err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	provider := filepath.Join(t.TempDir(), "claude")
	record := filepath.Join(project, "argv")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$STARTUP_RECORD\"\nif test -f \"$EXPECTED_SIGNAL\"; then printf 'exists\\n' >> \"$STARTUP_RECORD\"; fi\n"
	if err := os.WriteFile(provider, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	nonce := "72727272-7272-4272-8272-727272727272"
	plan, err := launch.NewClaudeAdapter(provider).PlanFresh(launch.PlanRequest{Handle: "claude", LaunchNonce: nonce,
		ProjectRoot: project, SessionRoot: session, Cwd: project, AMQExecutable: binary, ResumePolicy: launch.ResumeEnabled})
	if err != nil {
		t.Fatal(err)
	}
	ticket, err := launch.NewExecutionTicket(launch.ExecutionTicketRequest{Handle: "claude", LaunchNonce: nonce,
		Mode: plan.AdapterMode, Provider: launch.ClaudeProvider, ConversationID: plan.ConversationID,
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
	if err := lease.LockHandles("claude"); err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteExecutionTicket(root, lease, ticket); err != nil {
		t.Fatal(err)
	}
	if err := launch.WriteConversation(root, lease, launch.ConversationRecord{Version: launch.ConversationVersion,
		Handle: "claude", State: launch.CapturePending, LaunchNonce: nonce}); err != nil {
		t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		t.Fatal(err)
	}
	_ = root.Close()
	marker := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: "claude", Cwd: project, Kind: "bypass",
		OpenedAt: time.Now().UTC().Format(time.RFC3339Nano), PromptID: "launch-token"}
	raw, _ := json.Marshal(marker)
	markerPath := filepath.Join(session, "agents", "claude", ".wake.dialog")
	if err := os.WriteFile(markerPath, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	path, err := launch.StartupSignalPath(ticket, launch.DynamicArgClaudeStartupSettings)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"__launch-exec", "--root", session, "--handle", "claude", "--nonce", nonce, "--target", provider, "--"}
	args = append(args, plan.Argv...)
	command := exec.Command(binary, args...)
	command.Dir = project
	command.Env = append(os.Environ(), cliHelperEnv+"=1", "AMQ_NO_UPDATE_CHECK=1", "AMQ_LAUNCH_STARTUP_MARKER_ONLY=1",
		"AM_ROOT="+session, "AM_ME=claude", "STARTUP_RECORD="+record, "EXPECTED_SIGNAL="+path, "LANG=C")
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
	waitErr := command.Wait()
	_ = terminal.Close()
	<-copyDone
	if waitErr != nil {
		t.Fatalf("held __launch-exec: %v\n%s", waitErr, output.Bytes())
	}
	argv, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(argv)), "\n")
	found := false
	for i, line := range lines {
		if line == "--settings" && i+1 < len(lines) && lines[i+1] == path {
			found = true
		}
	}
	if !found || lines[len(lines)-1] != "exists" {
		t.Fatalf("provider argv/file = %q, want --settings %s and an existing file", argv, path)
	}
}

// Pre-merge probe: a 0755 fixture hid the symlink guard; use a real 0700 dir.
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

// Launch-isolation rule: wrong tokens and sessions must retain the hold.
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

// Launch process check: the outer launcher exits; the relay remains the parent.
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

// Fresh-launch check: placeholders are not provider session IDs.
func TestStartupProviderSessionIgnoresPlanPlaceholders(t *testing.T) {
	for _, id := range []string{"${conversation_id}", "__AMQ_CONVERSATION__"} {
		if got := startupProviderSessionID([]string{"claude", "--session-id", id}); got != "" {
			t.Fatalf("placeholder %q became session %q", id, got)
		}
	}
}

// Owner doorbell rule: another Startup or unreadable evidence keeps the pipe held.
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

// agy startup-state check: idle, auth, permission, done, and unknown cannot release.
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

// Codex source check: real Codex writes task_started with turn_attribution.
func TestCodexRolloutTurnEvidence(t *testing.T) {
	openedAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout-2026-12-17T14-00-00-"+startupSignalTestSession+".jsonl")
	meta := `{"timestamp":"` + openedAt.Format(time.RFC3339Nano) + `","type":"session_meta","payload":{"id":"` + startupSignalTestSession + `","thread_source":"user","source":"cli"}}`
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

// Rollout read-bound check: repeated whole-file scans and long lines blocked release.
func TestCodexRolloutScanResumesAndSkipsOversizedLines(t *testing.T) {
	openedAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	path := filepath.Join(t.TempDir(), "rollout-2026-12-17T14-00-00-"+startupSignalTestSession+".jsonl")
	meta := `{"timestamp":"` + openedAt.Format(time.RFC3339Nano) + `","type":"session_meta","payload":{"id":"` + startupSignalTestSession + `","thread_source":"user"}}`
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

// Descriptor identity check: use real descriptors and process identity, not fake seams.
func TestCodexEmbeddedTurnEvidenceUsesRealProcessInputs(t *testing.T) {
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
		OpenedAt: openedAt.Format(time.RFC3339Nano), Launch: &holder}
	wrongHolder := holder
	wrongHolder.ProcessStart = "not-the-live-process"
	wrongMarker := marker
	wrongMarker.Launch = &wrongHolder
	if codexEmbeddedTurnStarted(wrongMarker) {
		t.Fatal("a stale launch holder released Startup")
	}
	if !codexEmbeddedTurnStarted(marker) {
		locatedPath, identity, locateErr := codexEmbeddedRollout(marker)
		state := codexTurnScanForMarker(marker)
		t.Fatalf("the real launch-owned descriptor did not release Startup: locate=%s %#v %v state=%+v", locatedPath, identity, locateErr, state)
	}
	marker.Launch = nil
	if codexEmbeddedTurnStarted(marker) {
		t.Fatal("shared-client evidence released without a launch")
	}
}
