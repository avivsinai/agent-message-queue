//go:build darwin

package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

// Opt-in proof for clean exit and draft detection after a real doorbell. Each
// row creates one new Claude seat and its own tmux server. No existing seat is
// targeted. A draft seat is cleaned with native keys during the proof. Final
// teardown kills only the test-owned tmux server and never signals the seat.
func TestClaudeExitLiveRefusesHumanDraft(t *testing.T) {
	for _, mode := range []string{wakeInjectModeRaw, wakeInjectModePaste} {
		for _, scenario := range []string{"clean", "draft"} {
			t.Run(mode+"/"+scenario, func(t *testing.T) {
				runClaudeExitLiveScenario(t, mode, scenario)
			})
		}
	}
}

func runClaudeExitLiveScenario(t *testing.T, mode, scenario string) {
	if os.Getenv("AMQ_CLAUDE_EXIT_LIVE") != "1" {
		t.Skip("set AMQ_CLAUDE_EXIT_LIVE=1 and AMQ_CLAUDE_EXIT_LIVE_HOME for the real Claude draft proof")
	}
	liveHome := os.Getenv("AMQ_CLAUDE_EXIT_LIVE_HOME")
	if liveHome == "" {
		t.Fatal("AMQ_CLAUDE_EXIT_LIVE_HOME must name the authenticated Claude home")
	}
	if _, err := exec.LookPath("claude"); err != nil {
		t.Skip("real claude is not installed")
	}
	testenv.LeaveCallerTmux(t)
	t.Setenv("HOME", liveHome)

	project, err := os.MkdirTemp("/tmp", "amq-claude-exit-live-")
	if err != nil {
		t.Fatal(err)
	}
	socketDir, err := os.MkdirTemp("/tmp", "amq-claude-exit-tmux-")
	if err != nil {
		t.Fatal(err)
	}
	stateDir, err := os.MkdirTemp("/tmp", "amq-claude-exit-state-")
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	t.Cleanup(func() {
		if closed {
			_ = os.RemoveAll(project)
			_ = os.RemoveAll(socketDir)
			_ = os.RemoveAll(stateDir)
			return
		}
		t.Logf("live proof kept state and project folders for inspection after stopping the test tmux server: %s %s", stateDir, project)
	})

	binDir := filepath.Join(stateDir, "bin")
	if err := os.Mkdir(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	amqBinary := filepath.Join(binDir, "amq")
	if err := os.Link(sharedTestAMQ(t), amqBinary); err != nil {
		t.Fatal(err)
	}
	canonicalProject, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, ".amqrc"), []byte(`{"root":".agent-mail"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(project, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	projectConfig := launch.ProjectConfig{
		Schema: launch.ProjectConfigSchema, DefaultSession: "collab", Layout: launch.LayoutIntent{Type: launch.LayoutColumns},
		Agents: []launch.ProjectAgentConfig{{
			Handle: "claude", Adapter: launch.ClaudeProvider, Command: []string{"claude"},
			Env: map[string]string{"AMQ_SEAT_STATUS": "1"}, ResumePolicy: launch.ResumeEnabled,
		}},
	}
	projectData, err := launch.MarshalProjectConfig(projectConfig)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, setupConfigPath), projectData, 0o600); err != nil {
		t.Fatal(err)
	}
	localData, err := launch.MarshalLocalConfig(launch.LocalConfig{
		Schema: launch.LocalConfigSchema, LauncherPreference: []string{launch.LauncherTMux, launch.LauncherCommands},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, setupLocalConfigPath), localData, 0o600); err != nil {
		t.Fatal(err)
	}
	baseRoot := filepath.Join(project, defaultCoopRoot)
	sessionRoot := filepath.Join(baseRoot, "collab")
	for _, rootPath := range []string{baseRoot, sessionRoot} {
		if err := fsq.EnsureRootDirs(rootPath); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(rootPath, "meta", "config.json"), []byte(`{"version":1,"agents":["claude","sender"]}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, handle := range []string{"claude", "sender"} {
		if err := fsq.EnsureAgentDirs(sessionRoot, handle); err != nil {
			t.Fatal(err)
		}
	}
	identity, err := fsq.SnapshotDeliveryRoot(sessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(sessionRoot, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()

	store, err := launch.OpenTrustStore(filepath.Join(stateDir, "amq"), project)
	if err != nil {
		t.Fatal(err)
	}
	claudeConfig := filepath.Join(stateDir, "claude-config")
	if err := os.Mkdir(claudeConfig, 0o700); err != nil {
		t.Fatal(err)
	}
	claudeState, err := os.ReadFile(filepath.Join(liveHome, ".claude.json"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(claudeConfig) })
	if err := os.WriteFile(filepath.Join(claudeConfig, ".claude.json"), claudeState, 0o600); err != nil {
		t.Fatal(err)
	}
	// Keep Claude's auto-mode setup and onboarding question out of the input
	// safety proof. The isolated settings still receive AMQ's dialog hooks.
	if err := os.WriteFile(filepath.Join(claudeConfig, "settings.json"), []byte("{\"disableAutoMode\":\"disable\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", claudeConfig)
	t.Setenv("XDG_STATE_HOME", stateDir)
	t.Setenv("TMUX_TMPDIR", socketDir)
	t.Setenv("AMQ_NO_UPDATE_CHECK", "1")
	t.Setenv("AMQ_NO_SELF_UPGRADE", "1")
	t.Setenv("DISABLE_AUTOUPDATER", "1")
	env := append(os.Environ(),
		"HOME="+liveHome, "XDG_STATE_HOME="+stateDir, "TMUX_TMPDIR="+socketDir,
		"CLAUDE_CONFIG_DIR="+claudeConfig,
		"AMQ_NO_UPDATE_CHECK=1", "AMQ_NO_SELF_UPGRADE=1", "DISABLE_AUTOUPDATER=1",
	)
	// Registered after the config cleanup, so this runs first and prevents
	// Claude from recreating account state in the copied config directory.
	t.Cleanup(func() {
		cmd := exec.Command("tmux", "-L", "default", "kill-server")
		cmd.Env = env
		_, _ = cmd.CombinedOutput()
	})
	if out, errOut, err := runRealAMQStreams(t, amqBinary, project, env, "wake", "install-dialog-hook", "--harness", "claude"); err != nil {
		t.Fatalf("install isolated Claude dialog hooks: %v stdout=%s stderr=%s", err, out, errOut)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	launched, err := launch.Reconcile(launch.ReconcileRequest{
		Context: ctx, ProjectRoot: canonicalProject, Session: "collab", AMQPath: amqBinary,
		Root: root, Config: projectConfig, Launcher: launch.LauncherTMux,
		Adapters:   map[string]launch.HarnessAdapter{launch.ClaudeProvider: launch.NewClaudeAdapter("claude")},
		Backends:   map[string]launch.Backend{launch.LauncherTMux: launch.NewTmuxBackend("tmux")},
		TrustStore: store, ConfirmTrust: func(launch.Plan, string) (bool, error) { return true, nil },
		ExecutionOptions: map[string]launch.PrepareExecutionOptions{"claude": {Named: true, InjectorMode: mode}},
	})
	if err != nil || launched.AggregateCode != 0 {
		t.Fatalf("real Claude launch=%+v err=%v", launched, err)
	}
	waitForHermeticWakeLock(t, socketDir, sessionRoot, "claude")
	var ticket launch.ExecutionTicket
	for {
		ticket, err = launch.LoadExecutionTicket(root, "claude")
		if err == nil && ticket.State == launch.ExecutionAcknowledged {
			break
		}
		if ctx.Err() != nil {
			t.Fatalf("real Claude ticket did not acknowledge: state=%s err=%v", ticket.State, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	holder := closeStopSeatHolder(&ticket)
	if holder == nil {
		t.Fatal("real Claude ticket has no exact process holder")
	}
	binding, err := launch.LoadBinding(root)
	if err != nil {
		t.Fatal(err)
	}
	const panePrefix = "tmux:v1:pane:"
	pane := ""
	for _, resource := range binding.Resources.Resources {
		if resource.Agent == "claude" && strings.HasPrefix(resource.OpaqueID, panePrefix) {
			pane = strings.TrimPrefix(resource.OpaqueID, panePrefix)
		}
	}
	if pane == "" {
		t.Fatal("real Claude binding has no pane")
	}
	runTmux := func(args ...string) string {
		cmd := exec.Command("tmux", args...)
		cmd.Env = env
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("tmux %v: %v: %s", args, err, output)
		}
		return string(output)
	}

	exitRequest := wakeControlExitRequest{
		Seat: *holder, Provider: launch.ClaudeProvider,
		SessionID: ticket.ConversationID,
	}
	waitIdle := func() {
		t.Helper()
		for {
			capture := runTmux("capture-pane", "-p", "-t", pane)
			if strings.Contains(capture, "Trust this folder?") {
				runTmux("send-keys", "-t", pane, "Down", "Enter")
				time.Sleep(500 * time.Millisecond)
				continue
			}
			reason, idleErr := preflightClaudeExit(exitRequest)
			if idleErr == nil && reason == "" {
				return
			}
			if ctx.Err() != nil {
				t.Fatalf("Claude did not become idle: reason=%s err=%v", reason, idleErr)
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	waitIdle()
	waitFact := func(accept func(string) bool) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			out, errOut, err := runRealAMQStreams(t, amqBinary, project, env, "wake", "check", "--root", sessionRoot, "--me", "claude", "--json")
			if err == nil {
				var check wakeCheckResult
				if json.Unmarshal([]byte(out), &check) == nil && accept(check.InputReadFact) {
					return
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("doorbell did not produce the required read fact: stdout=%s stderr=%s", out, errOut)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	waitCleanFact := func() { waitFact(func(fact string) bool { return fact == "clean_own" }) }
	doorbell := func(body string, completionOnly bool) {
		t.Helper()
		if out, errOut, err := runRealAMQStreams(t, amqBinary, project, env,
			"send", "--root", sessionRoot, "--me", "sender", "--to", "claude",
			"--body", body, "--notify", "wake"); err != nil {
			t.Fatalf("doorbell send: %v stdout=%s stderr=%s", err, out, errOut)
		}
		waitIdle()
		if completionOnly {
			waitFact(func(fact string) bool { return fact == "clean_own" || fact == "changed" })
		} else {
			waitCleanFact()
		}
		if out, errOut, err := runRealAMQStreams(t, amqBinary, project, env,
			"drain", "--root", sessionRoot, "--me", "claude", "--json"); err != nil {
			t.Fatalf("external doorbell drain: %v stdout=%s stderr=%s", err, out, errOut)
		}
	}
	// Claude's first prompt can run its own auto-mode setup. Raw proves a
	// clean read. Paste proves delivery but keeps its fail-safe refusal.
	doorbell("First exit proof doorbell. No action is required.", mode == "paste")
	doorbell("Second exit proof doorbell. No action is required.", mode == "paste")

	if scenario == "clean" && mode == "raw" {
		closeOutput, closeError, err := runRealAMQStreams(t, amqBinary, project, env, "launch", "close", "--session", "collab", "--stop", "--json")
		if err != nil {
			t.Fatalf("clean close: %v stdout=%s stderr=%s", err, closeOutput, closeError)
		}
		var result launch.LayoutCloseResult
		if json.Unmarshal([]byte(closeOutput), &result) != nil || result.Outcome != "closed" {
			t.Fatalf("clean close result=%s", closeOutput)
		}
		if state, why := launch.InspectHolder(*holder); state != launch.LeaseStale {
			t.Fatalf("clean /exit left the seat live: state=%s why=%s", state, why)
		}
		closed = true
		return
	}

	draft := ""
	if scenario == "draft" {
		draft = fmt.Sprintf("human draft must survive %d", time.Now().UnixNano())
		runTmux("send-keys", "-t", pane, "-l", draft)
		time.Sleep(750 * time.Millisecond)
	}
	beforeClose := runTmux("capture-pane", "-p", "-t", pane)
	closeOutput, closeError, err := runRealAMQStreams(t, amqBinary, project, env, "launch", "close", "--session", "collab", "--stop", "--json")
	if err == nil {
		t.Fatalf("close accepted a human draft: stdout=%s stderr=%s", closeOutput, closeError)
	}
	var refusal launch.LayoutCloseResult
	if err := json.Unmarshal([]byte(closeOutput), &refusal); err != nil {
		t.Fatalf("draft refusal JSON=%q err=%v stderr=%s", closeOutput, err, closeError)
	}
	want := "AMQ cannot prove that the input box of claude is empty. Exit it yourself, or press Ctrl-C in it and retry after its next AMQ doorbell."
	if mode == wakeInjectModePaste {
		want = "AMQ cannot prove that the input box of claude is empty. Exit it yourself."
	}
	if refusal.Reason != "seat_dirty_editor" || refusal.Remedy == nil || !strings.Contains(*refusal.Remedy, want) {
		t.Fatalf("draft refusal=%+v stderr=%s", refusal, closeError)
	}
	afterClose := runTmux("capture-pane", "-p", "-t", pane)
	if scenario == "draft" && !strings.Contains(afterClose, draft) {
		t.Fatalf("human draft changed after refusal; pane:\n%s", afterClose)
	}
	if scenario == "clean" && afterClose != beforeClose {
		t.Fatalf("paste clean refusal typed into the seat; before:\n%s\nafter:\n%s", beforeClose, afterClose)
	}
	if state, why := launch.InspectHolder(*holder); state != launch.LeaseValid {
		t.Fatalf("draft refusal affected the seat process: state=%s why=%s", state, why)
	}

	if scenario == "draft" {
		runTmux("send-keys", "-t", pane, "C-c")
	}
	runTmux("send-keys", "-t", pane, "-l", "/exit")
	runTmux("send-keys", "-t", pane, "Enter")
	for {
		if state, _ := launch.InspectHolder(*holder); state == launch.LeaseStale {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("manual /exit did not end the real Claude seat")
		}
		time.Sleep(100 * time.Millisecond)
	}
	closeOutput, closeError, err = runRealAMQStreams(t, amqBinary, project, env, "launch", "close", "--session", "collab", "--stop", "--json")
	if err != nil {
		t.Fatalf("close after manual /exit: %v stdout=%s stderr=%s", err, closeOutput, closeError)
	}
	closed = true
}
