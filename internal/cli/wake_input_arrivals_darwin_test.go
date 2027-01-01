//go:build darwin

package cli

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/creack/pty"
)

type wakeInputGuardCloser interface {
	Close() error
}

type wakeInputKeySensor interface {
	lastKeyAtTime() time.Time
}

type wakeDraftSensorFailure interface {
	draftSensorFailed() bool
}

type wakeDraftSensorHarness struct {
	*wakeHoldHarness
	master   *os.File
	submitAt time.Time
}

func newWakeDraftSensorHarness(t *testing.T, closeStdin bool) *wakeDraftSensorHarness {
	t.Helper()
	base := newWakeHoldHarness(t, wakeHoldPolicy{})
	h := &wakeDraftSensorHarness{wakeHoldHarness: base}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("AM_ME", "codex")
	t.Setenv("AM_ROOT", h.root)
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	h.master = master
	oldStdin := os.Stdin
	os.Stdin = slave
	logPath := filepath.Join(home, "reader.jsonl")
	stopPath := filepath.Join(home, "stop")
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, "-test.run=^TestWakeInputGuardEditor$")
	cmd.Env = append(os.Environ(), wakeInputGuardEditorEnv+"=1", wakeInputGuardEditorLog+"="+logPath)
	cmd.Stdin = slave
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if h.cfg != nil && h.cfg.inputGuard != nil {
			if closer, ok := any(h.cfg.inputGuard).(wakeInputGuardCloser); ok {
				_ = closer.Close()
			}
		}
		_ = os.WriteFile(stopPath, []byte("stop"), 0o600)
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
		_ = master.Close()
		_ = slave.Close()
		os.Stdin = oldStdin
	})
	waitForWakeDraftSensorReader(t, logPath)
	if _, err := io.WriteString(master, "x"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(25 * time.Millisecond)
	parents := launch.Ancestors()
	if len(parents) == 0 {
		t.Fatal("missing hook host")
	}
	host := parents[0]
	dir, err := openExistingWakeAgentDir(h.root, "codex")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dir.Close() })
	start := wakeStart{flags: newWakeStartFlags(), root: h.root, me: "codex", harness: "claude", injectMode: wakeInjectModeRaw,
		flagSettings: defaultWakeSettings(), activeAgentDir: dir,
		requestedOwner: &wakeOwner{PID: host.PID, ProcessStart: host.ProcessStart, BootID: host.BootID},
		currentWake:    wakeLockInspection{Exists: true, Root: canonicalWakeRoot(h.root), Agent: "codex", Lock: wakeLock{PID: os.Getpid(), Root: canonicalWakeRoot(h.root), Agent: "codex", TTY: slave.Name(), WakeMode: wakeInjectModeRaw, Generation: "sensor-generation", ProcessStart: "sensor-start", BootID: "sensor-boot", Executable: "amq"}}}
	writeWakeLockForTest(t, h.root, "codex", start.currentWake.Lock)
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		return wakeProcessInfo{PID: pid, Running: true, StartToken: "sensor-start", BootID: "sensor-boot", Executable: "amq", Args: []string{"amq", "wake", "--root", h.root, "--me", "codex"}}
	})
	if closeStdin {
		if err := slave.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := start.loadStartupSettings(); err != nil {
		t.Fatal(err)
	}
	cfg := start.newLoopConfig()
	cfg.injectMode = wakeInjectModeRaw
	cfg.settings.inputGuard = true
	h.cfg = &cfg
	h.now = time.Now().Add(3 * time.Second)
	h.submitAt = time.Now()
	cfg.doorbellNow = func() time.Time { return h.now }
	cfg.inputGuard.installation = func() string { return properInputGuard("claude") }
	cfg.inputGuard.submitTime = func() time.Time { return h.submitAt }
	cfg.attentionIsTTY = func() bool { return false }
	cfg.terminalWrite = checkedTerminalWriter(func(text string) error {
		if _, err := io.WriteString(master, text); err != nil {
			return err
		}
		h.injected = append(h.injected, text)
		return nil
	})
	return h
}

func waitForWakeDraftSensorReader(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil && strings.Contains(string(data), `"kind":"ready"`) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("separate terminal reader did not start")
}

func (h *wakeDraftSensorHarness) write(input string) {
	h.t.Helper()
	if _, err := io.WriteString(h.master, input); err != nil {
		h.t.Fatal(err)
	}
	time.Sleep(25 * time.Millisecond)
}

func (h *wakeDraftSensorHarness) lastRead() time.Time {
	h.t.Helper()
	state, err := h.cfg.inputGuard.sample()
	if err != nil || !state.hasLastRead || state.lastRead.IsZero() {
		h.t.Fatalf("sample last read = %+v, %v", state, err)
	}
	return state.lastRead
}

func (h *wakeDraftSensorHarness) lastKeyAt() time.Time {
	h.t.Helper()
	sensor, ok := any(h.cfg.inputGuard).(wakeInputKeySensor)
	if !ok {
		h.t.Fatal("wake input guard has no key arrival sensor")
	}
	return sensor.lastKeyAtTime()
}

func (h *wakeDraftSensorHarness) waitKeyAt() time.Time {
	h.t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if at := h.lastKeyAt(); !at.IsZero() {
			return at
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.t.Fatal("key arrival was not observed")
	return time.Time{}
}

func (h *wakeDraftSensorHarness) expectRelease(want time.Time) {
	h.t.Helper()
	if got := h.cfg.inputDecision(false, properInputGuard("claude")); got != inputUnknown {
		h.t.Fatalf("initial decision = %q, want unknown until %s", got, want)
	}
	if !h.cfg.inputGuard.staleAt.Equal(want) {
		h.t.Fatalf("release = %s, want %s", h.cfg.inputGuard.staleAt, want)
	}
	h.now = want.Add(-time.Nanosecond)
	if got := h.cfg.inputDecision(false, properInputGuard("claude")); got != inputUnknown {
		h.t.Fatalf("decision before release = %q, want unknown", got)
	}
	h.now = want
	if got := h.cfg.inputDecision(false, properInputGuard("claude")); got != inputStale {
		h.t.Fatalf("decision at release = %q, want stale", got)
	}
}

func TestWakeDraftSensorReportsUseInputStaleFor(t *testing.T) {
	for _, test := range []struct{ name, input string }{
		{name: "focus in", input: "\x1b[I"},
		{name: "focus out", input: "\x1b[O"},
		{name: "X10 mouse", input: "\x1b[M\x20\x20\x20"},
		{name: "DA1 answer", input: "\x1b[?1;2c"},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newWakeDraftSensorHarness(t, false)
			h.submitAt = time.Now().Add(-time.Second)
			h.write(test.input)
			lastRead := h.lastRead()
			h.now = lastRead
			h.expectRelease(lastRead.Add(30 * time.Second))
		})
	}
}

func TestWakeDraftSensorSGRMotionUsesLastReport(t *testing.T) {
	h := newWakeDraftSensorHarness(t, false)
	h.submitAt = time.Now().Add(-time.Second)
	for i := 0; i < 40; i++ {
		h.write("\x1b[<35;20;40M")
		time.Sleep(16 * time.Millisecond)
	}
	lastRead := h.lastRead()
	h.now = lastRead
	h.expectRelease(lastRead.Add(30 * time.Second))
	if got := h.lastKeyAt(); !got.IsZero() {
		t.Fatalf("mouse motion set lastKeyAt = %s", got)
	}
}

func TestWakeDraftSensorASCIIDraftWaitsFiveMinutes(t *testing.T) {
	h := newWakeDraftSensorHarness(t, false)
	h.submitAt = time.Now().Add(-time.Second)
	for _, b := range []byte("fix the") {
		h.write(string(b))
		time.Sleep(150 * time.Millisecond)
	}
	keyAt := h.waitKeyAt()
	h.now = keyAt.Add(30 * time.Second)
	if got := h.cfg.inputDecision(false, properInputGuard("claude")); got != inputUnknown {
		t.Fatalf("decision at 30s = %q, want unknown", got)
	}
	h.now = keyAt.Add(5*time.Minute - time.Second)
	if got := h.cfg.inputDecision(false, properInputGuard("claude")); got != inputUnknown {
		t.Fatalf("decision at 4m59s = %q, want unknown", got)
	}
	h.now = keyAt
	h.expectRelease(keyAt.Add(5 * time.Minute))
}

func TestWakeDraftSensorLaterFocusDoesNotExtendDraft(t *testing.T) {
	h := newWakeDraftSensorHarness(t, false)
	h.submitAt = time.Now().Add(-time.Second)
	h.write("f")
	keyAt := h.waitKeyAt()
	h.now = keyAt.Add(2 * time.Minute)
	h.write("\x1b[I")
	h.expectRelease(keyAt.Add(5 * time.Minute))
}

func TestWakeDraftSensorHebrewAndPasteWaitFiveMinutes(t *testing.T) {
	for _, test := range []struct{ name, input string }{
		{name: "Hebrew", input: "א"},
		{name: "42 byte paste", input: "\x1b[200~" + strings.Repeat("x", 30) + "\x1b[201~"},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newWakeDraftSensorHarness(t, false)
			h.submitAt = time.Now().Add(-time.Second)
			h.write(test.input)
			keyAt := h.waitKeyAt()
			h.now = keyAt
			h.expectRelease(keyAt.Add(5 * time.Minute))
		})
	}
}

func TestWakeDraftSensorSubmitAfterDraftUsesInputStaleFor(t *testing.T) {
	h := newWakeDraftSensorHarness(t, false)
	h.submitAt = time.Now().Add(-time.Second)
	h.write("f")
	keyAt := h.waitKeyAt()
	lastRead := h.lastRead()
	h.submitAt = keyAt.Add(10 * time.Second)
	h.now = h.submitAt
	h.expectRelease(lastRead.Add(30 * time.Second))
}

func TestWakeDraftSensorIgnoresOwnDoorbellBytes(t *testing.T) {
	h := newWakeDraftSensorHarness(t, false)
	h.submitAt = time.Now().Add(-time.Second)
	h.now = time.Now().Add(31 * time.Second)
	h.send("pending", "normal")
	h.scan(h.cfg)
	if len(h.injected) == 0 {
		t.Fatal("test setup did not write a doorbell")
	}
	if got := h.lastKeyAt(); !got.IsZero() {
		t.Fatalf("own doorbell set lastKeyAt = %s", got)
	}
	h.write("\x1b[I")
	lastRead := h.lastRead()
	h.now = lastRead
	h.expectRelease(lastRead.Add(30 * time.Second))
}

func TestWakeDraftSensorStopsWithGuard(t *testing.T) {
	before := runtime.NumGoroutine()
	h := newWakeDraftSensorHarness(t, false)
	closer, ok := any(h.cfg.inputGuard).(wakeInputGuardCloser)
	if !ok {
		t.Fatal("wake input guard cannot stop its arrival watcher")
	}
	if err := closer.Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := runtime.NumGoroutine(); got > before {
		stack := make([]byte, 1<<16)
		n := runtime.Stack(stack, true)
		t.Fatalf("goroutines after guard stop = %d, want at most %d:\n%s", got, before, stack[:n])
	}
}

func TestWakeDraftSensorStartFailureKeepsOldRuleAndReportsOff(t *testing.T) {
	h := newWakeDraftSensorHarness(t, true)
	readAt := time.Now()
	h.submitAt = readAt.Add(-time.Second)
	h.now = readAt
	h.cfg.inputGuard.sample = func() (ttyInputState, error) {
		return ttyInputState{hasLastRead: true, lastRead: readAt}, nil
	}
	h.expectRelease(readAt.Add(5 * time.Minute))
	noteWakeSettingsApplied(h.cfg, wakeSettingsAppliedStatus{})
	applied, err := os.ReadFile(filepath.Join(h.root, "agents", "codex", wakeSettingsAppliedFileName))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(applied), `"draft_sensor":"off"`) {
		t.Fatalf("applied settings lack draft sensor failure: %s", applied)
	}
	output, err := captureEnvStdout(t, func() error {
		return runWakeCheck([]string{"--root", h.root, "--me", "codex"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output, "draft sensor off") {
		t.Errorf("wake check lacks draft sensor state:\n%s", output)
	}
	var decoded map[string]any
	jsonOutput, err := captureEnvStdout(t, func() error {
		return runWakeCheck([]string{"--root", h.root, "--me", "codex", "--json"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(jsonOutput), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["draft_sensor"] != "off" {
		t.Errorf("wake check draft_sensor = %#v", decoded["draft_sensor"])
	}
	if failure, ok := any(h.cfg.inputGuard).(wakeDraftSensorFailure); !ok || !failure.draftSensorFailed() {
		t.Error("closed stdin did not report draft sensor failure")
	}
}
