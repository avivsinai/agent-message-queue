//go:build darwin || linux

package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

// Another terminal's Claude trust record is shared state, not evidence that
// this terminal's startup screen closed. The hold has no hook or age limit.
func TestClaudeStartupRecordDoesNotReleaseNoHookHold(t *testing.T) {
	h, _, real, marker := newCodexTrustDialogHarness(t)
	configDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", configDir)
	raw := []byte(`{"schema":1,"event":"Startup","harness":"claude","cwd":"` + real + `","opened_at":"x"}` + "\n")
	if err := os.WriteFile(marker, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	opened := h.now.Add(-wakeDialogQuietHold - time.Minute)
	if err := os.Chtimes(marker, opened, opened); err != nil {
		t.Fatal(err)
	}
	trusted := `{"projects":{"` + real + `":{"hasTrustDialogAccepted":true}}}`
	if err := os.WriteFile(filepath.Join(configDir, ".claude.json"), []byte(trusted), 0o600); err != nil {
		t.Fatal(err)
	}
	h.send("a", format.PriorityUrgent)
	h.scan(h.cfg)
	if len(h.injected) != 0 {
		t.Fatalf("typed %q after another terminal recorded trust", h.injected)
	}
	if got, err := os.ReadFile(marker); err != nil || string(got) != string(raw) {
		t.Fatalf("Startup marker = %q, %v; want the original hold", got, err)
	}
	hold := inspectWakeHolds(h.root, "codex", h.now, recipientHoldView).startup
	if hold == nil || !strings.Contains(hold.Remedy, "close-startup") || strings.Contains(hold.Remedy, "install-dialog-hook") {
		t.Fatalf("legacy hold remedy = %#v, want the explicit close command without hook installation", hold)
	}
}

func fakeVersionBinaryForTest(t *testing.T, name, output string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf '%s\\n' '"+output+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeStartupSignalForTest(t *testing.T, h *wakeHoldHarness, provider, nonce string, marker wakeDialogMarker) string {
	t.Helper()
	kind := launch.DynamicArgClaudeStartupSettings
	if provider == launch.PiProvider {
		kind = launch.DynamicArgPiStartupExtension
	}
	ticket := launch.ExecutionTicket{Handle: "codex", LaunchNonce: nonce, Provider: provider,
		DynamicArgv: []launch.DynamicArg{{Kind: kind}}}
	paths, err := writeStartupSignalFiles(ticket, h.root, "codex", marker)
	if err != nil {
		t.Fatal(err)
	}
	return paths[0]
}

// #2733: Launch is the provider itself after exec, so its exact death closes
// the hold. Cleanup removes only that provider and launch's signal file.
func TestStartupProviderExitReleasesHoldAndSignal(t *testing.T) {
	h, _, real, markerPath := newCodexTrustDialogHarness(t)
	stale := launch.LocalHolder(99999999, "1", "")
	held := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: launch.ClaudeProvider, Cwd: real,
		OpenedAt: h.now.Format(time.RFC3339Nano), PromptID: "token", SignalNonce: "72727272-7272-4272-8272-727272727272", Launch: &stale}
	raw, _ := json.Marshal(held)
	if err := os.WriteFile(markerPath, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	claudeSignal := writeStartupSignalForTest(t, h, launch.ClaudeProvider, held.SignalNonce, held)
	piSignal := writeStartupSignalForTest(t, h, launch.PiProvider, held.SignalNonce, held)
	defer removeStartupSignalFiles([]string{claudeSignal, piSignal})
	h.send("a", format.PriorityUrgent)
	h.scan(h.cfg)
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("exited provider left Startup marker: %v", err)
	}
	if _, err := os.Stat(claudeSignal); !os.IsNotExist(err) {
		t.Fatalf("exited provider left its signal: %v", err)
	}
	if _, err := os.Stat(piSignal); err != nil {
		t.Fatalf("cleanup removed another provider's signal: %v", err)
	}
}

func TestStartupEvidenceFallbackReleasesLiveProvider(t *testing.T) {
	h, _, real, markerPath := newCodexTrustDialogHarness(t)
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	opened := h.now.Add(-startupEvidenceFallback - time.Second)
	held := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: launch.ClaudeProvider, Cwd: real,
		OpenedAt: opened.Format(time.RFC3339Nano), PromptID: "token", SignalNonce: "72727272-7272-4272-8272-727272727272", Launch: &holder}
	raw, _ := json.Marshal(held)
	if err := os.WriteFile(markerPath, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(markerPath, opened, opened); err != nil {
		t.Fatal(err)
	}
	signal := writeStartupSignalForTest(t, h, launch.ClaudeProvider, held.SignalNonce, held)
	defer removeStartupSignalFiles([]string{signal})
	warning := inspectWakeHolds(h.root, "codex", h.now, recipientHoldView).startup
	if warning == nil || !strings.Contains(warning.senderWarning, "120 seconds") {
		t.Fatalf("fallback doctor warning = %#v", warning)
	}
	h.send("a", format.PriorityUrgent)
	_, stderr, err := captureEnvOutput(t, func() error { h.scan(h.cfg); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr, "120s") {
		t.Fatalf("fallback wake log = %q", stderr)
	}
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("fallback left Startup marker: %v", err)
	}
	if _, err := os.Stat(signal); !os.IsNotExist(err) {
		t.Fatalf("fallback left signal: %v", err)
	}
}

func readStartupMarkerForTest(t *testing.T, path string) wakeDialogMarker {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read Startup marker: %v", err)
	}
	var marker wakeDialogMarker
	if err := json.Unmarshal(raw, &marker); err != nil {
		t.Fatalf("decode Startup marker: %v", err)
	}
	if marker.Schema != 1 || marker.Event != wakeDialogStartupEvent || marker.OpenedAt == "" {
		t.Fatalf("invalid Startup marker: %#v", marker)
	}
	return marker
}

// #2733: a Startup hold requires provider-generated release evidence.
func TestStartupEvidenceAvailable(t *testing.T) {
	id := "01999999-9999-7999-8999-999999999999"
	piBinary := fakeVersionBinaryForTest(t, "pi", "1.8.0")
	oldPiBinary := fakeVersionBinaryForTest(t, "pi", "1.7.0")
	codexBinary := fakeVersionBinaryForTest(t, "codex", "codex-cli 0.178.0")
	oldCodexBinary := fakeVersionBinaryForTest(t, "codex", "codex-cli 0.167.0")
	for _, test := range []struct {
		name, binary string
		args         []string
		managed      bool
		want         bool
	}{
		{name: "managed Claude", binary: "/usr/local/bin/claude", managed: true, want: true},
		{name: "hand Claude identity", binary: "/usr/local/bin/claude", args: []string{"--session-id", id}, want: true},
		{name: "hand Claude missing identity", binary: "/usr/local/bin/claude"},
		{name: "print", binary: "/usr/local/bin/claude", args: []string{"--print", "--session-id", id}},
		{name: "hand settings override", binary: "/usr/local/bin/claude", args: []string{"--session-id", id, "--settings", "other.json"}},
		{name: "hooks disabled by argv", binary: "/usr/local/bin/claude", args: []string{"--no-hooks"}, managed: true},
		{name: "Pi identity", binary: piBinary, args: []string{"--session-id", id}, want: true},
		{name: "Pi missing identity", binary: piBinary},
		{name: "Pi extensions disabled", binary: piBinary, args: []string{"--no-extensions"}, managed: true},
		{name: "Pi before source proof", binary: oldPiBinary, args: []string{"--session-id", id}},
		{name: "embedded Codex", binary: codexBinary, want: true},
		{name: "Codex before source proof", binary: oldCodexBinary},
		{name: "Codex unknown version", binary: "/usr/local/bin/codex"},
		{name: "Codex noninteractive", binary: codexBinary, args: []string{"exec", "help"}},
		{name: "agy", binary: "/usr/local/bin/agy", args: []string{"--dangerously-skip-permissions"}, managed: true},
		{name: "Cursor", binary: "/usr/local/bin/cursor-agent", managed: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := startupEvidenceAvailable(test.binary, test.args, test.managed); got != test.want {
				t.Fatalf("startupEvidenceAvailable() = %v, want %v", got, test.want)
			}
		})
	}
	configDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", configDir)
	if err := os.WriteFile(filepath.Join(configDir, "settings.json"), []byte(`{"disableAllHooks":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if startupEvidenceAvailable("/usr/local/bin/claude", nil, true) {
		t.Fatal("disableAllHooks admitted a Startup hold")
	}
}

func TestReadOnlyStartupViewsDoNotInspectCodexProcesses(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS uses lsof for launch-owned rollout discovery")
	}
	h, _, real, markerPath := newCodexTrustDialogHarness(t)
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	held := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: launch.CodexProvider, Cwd: real,
		SessionID: "01999999-9999-7999-8999-999999999999", OpenedAt: h.now.Format(time.RFC3339Nano), RolloutEvidence: true, Launch: &holder}
	raw, _ := json.Marshal(held)
	if err := os.WriteFile(markerPath, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	tools := t.TempDir()
	called := filepath.Join(tools, "called")
	lsof := filepath.Join(tools, "lsof")
	script := "#!/bin/sh\nprintf called > '" + called + "'\nexit 1\n"
	if err := os.WriteFile(lsof, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", tools)
	for _, view := range []wakeHoldView{recipientHoldView, senderHoldView} {
		if hold := inspectWakeHolds(h.root, "codex", h.now, view).startup; hold == nil {
			t.Fatalf("read-only view %v dropped stored hold", view)
		}
	}
	if _, err := os.Stat(called); !os.IsNotExist(err) {
		t.Fatalf("read-only views invoked lsof: %v", err)
	}
}

func TestLaunchCloseCleansStartupSignals(t *testing.T) {
	h, _, real, markerPath := newCodexTrustDialogHarness(t)
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	held := wakeDialogMarker{Schema: 1, Event: wakeDialogStartupEvent, Harness: launch.ClaudeProvider, Cwd: real,
		OpenedAt: h.now.Format(time.RFC3339Nano), PromptID: "token", SignalNonce: "72727272-7272-4272-8272-727272727272", Launch: &holder}
	raw, _ := json.Marshal(held)
	if err := os.WriteFile(markerPath, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	signal := writeStartupSignalForTest(t, h, launch.ClaudeProvider, held.SignalNonce, held)
	defer removeStartupSignalFiles([]string{signal})
	if err := cleanupClosedStartupSignals(h.root, []launch.LayoutCloseTarget{{Handle: "codex"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("launch close left Startup marker: %v", err)
	}
	if _, err := os.Stat(signal); !os.IsNotExist(err) {
		t.Fatalf("launch close left signal: %v", err)
	}
}

func TestManagedClaudeUnknownTrustStartsWithHold(t *testing.T) {
	h, _, _, marker := newCodexTrustDialogHarness(t)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	_, stderr, err := captureEnvOutput(t, func() error {
		return syncManagedStartupDialogMarker(h.root, "codex", "/usr/local/bin/claude", nil, false)
	})
	if err != nil {
		t.Fatalf("managed Claude unknown-trust start: %v", err)
	}
	held := readStartupMarkerForTest(t, marker)
	if held.Harness != "claude" {
		t.Fatalf("Startup marker = %#v", held)
	}
	if !strings.Contains(stderr, "close-startup") || !strings.Contains(stderr, held.OpenedAt) || !strings.Contains(stderr, "--root") {
		t.Fatalf("managed startup remedy = %q, marker = %#v", stderr, held)
	}
}

// Pi launch-local signals need a matching managed Startup hold.
func TestManagedPiUnknownTrustStartsWithHold(t *testing.T) {
	h, _, _, marker := newCodexTrustDialogHarness(t)
	binary := fakeVersionBinaryForTest(t, "pi", "1.8.0")
	_, stderr, err := captureEnvOutput(t, func() error {
		return syncManagedStartupDialogMarker(h.root, "codex", binary, nil, false)
	})
	if err != nil {
		t.Fatalf("managed Pi unknown-trust start: %v", err)
	}
	held := readStartupMarkerForTest(t, marker)
	if held.Harness != "pi" || !strings.Contains(stderr, "close-startup") {
		t.Fatalf("Pi Startup marker = %#v, remedy = %q", held, stderr)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := syncManagedStartupDialogMarker(h.root, "codex", binary, []string{"--approve"}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("approved Pi start kept a Startup hold: %v", err)
	}
}

func TestManagedCodexUnknownTrustStartsWithHold(t *testing.T) {
	h, config, _, marker := newCodexTrustDialogHarness(t)
	bin := fakeCodexForTest(t, filepath.Dir(config), "0.178.0", nil, `{"id":3,"result":{"requirements":null}}`, "")
	cache := fmt.Sprintf(`{"latest_version":"0.178.0","last_checked_at":%q,"dismissed_version":null}`, time.Now().UTC().Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(filepath.Dir(config), codexVersionFile), []byte(cache), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte("invalid = [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err := captureEnvOutput(t, func() error {
		return syncManagedStartupDialogMarker(h.root, "codex", bin, []string{"-c", "check_for_update_on_startup=false"}, false)
	})
	if err != nil {
		t.Fatalf("managed Codex unknown-trust start: %v", err)
	}
	held := readStartupMarkerForTest(t, marker)
	if held.Harness != "codex" {
		t.Fatalf("Codex unknown-trust Startup marker = %#v", held)
	}
}

func TestManagedClaudeBypassStartsWithHold(t *testing.T) {
	h, _, real, marker := newCodexTrustDialogHarness(t)
	configDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", configDir)
	trusted := `{"projects":{"` + real + `":{"hasTrustDialogAccepted":true}}}`
	if err := os.WriteFile(filepath.Join(configDir, ".claude.json"), []byte(trusted), 0o600); err != nil {
		t.Fatal(err)
	}
	_, stderr, err := captureEnvOutput(t, func() error {
		return syncManagedStartupDialogMarker(h.root, "codex", "/usr/local/bin/claude", []string{"--dangerously-skip-permissions"}, false)
	})
	if err != nil {
		t.Fatalf("managed Claude bypass start: %v", err)
	}
	held := readStartupMarkerForTest(t, marker)
	if held.Kind != "bypass" {
		t.Fatalf("bypass Startup marker = %#v, want kind bypass", held)
	}
	if !strings.Contains(stderr, "close-startup") || strings.Contains(stderr, "managed_startup_bypass") {
		t.Fatalf("managed bypass remedy = %q", stderr)
	}
}

func TestManagedClaudeLinkedWorktreeStartsWithHold(t *testing.T) {
	h, _, real, marker := newCodexTrustDialogHarness(t)
	configDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", configDir)
	trusted := `{"projects":{"` + real + `":{"hasTrustDialogAccepted":true}}}`
	if err := os.WriteFile(filepath.Join(configDir, ".claude.json"), []byte(trusted), 0o600); err != nil {
		t.Fatal(err)
	}
	worktree := filepath.Join(real, ".worktrees", "coder")
	if err := os.MkdirAll(worktree, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktree, ".git"), []byte("gitdir: "+filepath.Join(real, ".git", "worktrees", "coder")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(worktree); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldWD) })
	_, _, err = captureEnvOutput(t, func() error {
		return syncManagedStartupDialogMarker(h.root, "codex", "/usr/local/bin/claude", nil, false)
	})
	if err != nil {
		t.Fatalf("managed linked-worktree start: %v", err)
	}
	held := readStartupMarkerForTest(t, marker)
	if held.Cwd != worktree {
		t.Fatalf("linked-worktree Startup marker = %#v", held)
	}
}

func TestManagedCodexEmbeddedResumeStartsWithHold(t *testing.T) {
	h, _, _, marker := newCodexTrustDialogHarness(t)
	_, _, err := captureEnvOutput(t, func() error {
		return syncManagedStartupDialogMarker(h.root, "codex", "/usr/local/bin/codex", []string{"resume", "01999999-9999-7999-8999-999999999999"}, false)
	})
	if err != nil {
		t.Fatalf("managed embedded Codex resume: %v", err)
	}
	held := readStartupMarkerForTest(t, marker)
	if held.Kind != wakeStartupKindResumeDir {
		t.Fatalf("resume Startup marker = %#v", held)
	}
}

func TestManagedCursorWithoutStartupEvidenceUsesPlainDelivery(t *testing.T) {
	h, _, _, marker := newCodexTrustDialogHarness(t)
	_, _, err := captureEnvOutput(t, func() error {
		return syncManagedStartupDialogMarker(h.root, "codex", "/usr/local/bin/cursor-agent", nil, false)
	})
	if err != nil {
		t.Fatalf("managed Cursor start: %v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("Cursor without startup evidence left a hold: %v", err)
	}
}

func TestManagedClaudeTrustedStartupClearsOldHold(t *testing.T) {
	h, _, real, marker := newCodexTrustDialogHarness(t)
	configDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", configDir)
	trusted := `{"projects":{"` + real + `":{"hasTrustDialogAccepted":true}}}`
	if err := os.WriteFile(filepath.Join(configDir, ".claude.json"), []byte(trusted), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte(`{"schema":1,"event":"Startup","harness":"claude","cwd":"`+real+`","opened_at":"x"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, stderr, err := captureEnvOutput(t, func() error {
		return syncManagedStartupDialogMarker(h.root, "codex", "/usr/local/bin/claude", nil, false)
	})
	if err != nil {
		t.Fatalf("managed Claude trusted start: %v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("old Startup marker after trusted start = %v, want none", err)
	}
	if !strings.Contains(stderr, "dialog guard: plain\n") {
		t.Fatalf("trusted managed start stderr = %q, want plain delivery", stderr)
	}
}

func TestManagedUnclearStartupExecsWithHold(t *testing.T) {
	h, _, real, marker := newCodexTrustDialogHarness(t)
	if err := os.Remove(filepath.Join(real, ".git")); err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nprintf 'codex-cli 0.178.0\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	execCalls := 0
	oldExec := coopExecProcess
	coopExecProcess = func(string, []string, []string) error {
		execCalls++
		return nil
	}
	t.Cleanup(func() { coopExecProcess = oldExec })
	session, rawRoot := "", h.root
	cleanupCalls := 0
	c := &coopExecRun{
		managedLaunchNonce: "72727272-7272-4272-8272-727272727272",
		rootFlag:           &rawRoot, sessionFlag: &session,
		root: h.root, agentHandle: "codex", binaryPath: fake, cmdName: fake,
		agentArgs: []string{"-c", "check_for_update_on_startup=false"},
		baseEnv:   os.Environ(), wakeOwned: true,
		cleanupWakeHelper: func(bool) error { cleanupCalls++; return nil },
	}
	_, stderr, err := captureEnvOutput(t, c.execAgent)
	if err == nil || !strings.Contains(err.Error(), "exec returned without replacing process") {
		t.Fatalf("managed start error = %v, want the fake exec boundary", err)
	}
	if execCalls != 1 || cleanupCalls != 1 {
		t.Fatalf("exec calls = %d, wake cleanup calls = %d; want 1 and 1", execCalls, cleanupCalls)
	}
	held := readStartupMarkerForTest(t, marker)
	if !strings.Contains(stderr, "close-startup") || !strings.Contains(stderr, held.OpenedAt) {
		t.Fatalf("managed startup remedy = %q, marker = %#v", stderr, held)
	}
	h.now, err = time.Parse(time.RFC3339Nano, held.OpenedAt)
	if err != nil {
		t.Fatal(err)
	}
	h.send("a", format.PriorityUrgent)
	h.scan(h.cfg)
	if len(h.injected) != 0 {
		t.Fatalf("typed %q into the held startup screen", h.injected)
	}
}
