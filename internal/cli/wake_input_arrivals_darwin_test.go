//go:build darwin

package cli

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

type injectedDraftSensor struct {
	t        *testing.T
	cfg      *wakeConfig
	now      time.Time
	lastRead time.Time
	submitAt time.Time
}

func newInjectedDraftSensor(t *testing.T) *injectedDraftSensor {
	h := &injectedDraftSensor{t: t, now: time.Unix(1_800_000_000, 0)}
	h.lastRead = h.now.Add(-time.Second)
	h.submitAt = h.now.Add(-time.Second)
	guard := &wakeInputGuard{}
	guard.draftSensor.Store(true)
	guard.installation = func() string { return properInputGuard("claude") }
	guard.submitTime = func() time.Time { return h.submitAt }
	guard.sample = func() (ttyInputState, error) {
		return ttyInputState{hasLastRead: true, lastRead: h.lastRead}, nil
	}
	h.cfg = &wakeConfig{
		injectMode: wakeInjectModeRaw, settings: defaultWakeSettings(), inputGuard: guard,
		publishedChannel: wakeChannelTyped,
		doorbellNow:      func() time.Time { return h.now },
	}
	h.cfg.settings.inputGuard = true
	return h
}

func (h *injectedDraftSensor) expectRelease(want time.Time) {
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
	for _, test := range []struct {
		name     string
		arrivals []int
	}{
		{name: "focus in", arrivals: []int{3}},
		{name: "focus out", arrivals: []int{3}},
		{name: "X10 mouse", arrivals: []int{6}},
		{name: "DA1 answer", arrivals: []int{7}},
		{name: "three SGR reports while paused", arrivals: []int{36}},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newInjectedDraftSensor(t)
			for _, count := range test.arrivals {
				h.cfg.inputGuard.recordInputArrival(count, h.now)
			}
			h.now = h.lastRead
			h.expectRelease(h.lastRead.Add(30 * time.Second))
			if got := h.cfg.inputGuard.lastKeyAtTime(); !got.IsZero() {
				t.Fatalf("report set lastKeyAt = %s", got)
			}
		})
	}
}

func TestWakeDraftSensorASCIIDraftWaitsFiveMinutes(t *testing.T) {
	h := newInjectedDraftSensor(t)
	h.cfg.publishedChannel = wakeChannelHook
	for range "fix the" {
		h.cfg.inputGuard.recordInputArrival(1, h.now)
		h.now = h.now.Add(150 * time.Millisecond)
		h.lastRead = h.now
	}
	keyAt := h.cfg.inputGuard.lastKeyAtTime()
	if keyAt.IsZero() {
		t.Fatal("ASCII keys did not set lastKeyAt")
	}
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
	h := newInjectedDraftSensor(t)
	h.cfg.inputGuard.recordInputArrival(1, h.now)
	keyAt := h.cfg.inputGuard.lastKeyAtTime()
	h.now = keyAt.Add(2 * time.Minute)
	h.lastRead = h.now
	h.cfg.inputGuard.recordInputArrival(3, h.now)
	h.expectRelease(keyAt.Add(5 * time.Minute))
}

func TestWakeDraftSensorHebrewWaitsFiveMinutes(t *testing.T) {
	h := newInjectedDraftSensor(t)
	h.cfg.inputGuard.recordInputArrival(2, h.now)
	keyAt := h.cfg.inputGuard.lastKeyAtTime()
	if keyAt.IsZero() {
		t.Fatal("Hebrew key did not set lastKeyAt")
	}
	h.now = keyAt
	h.expectRelease(keyAt.Add(5 * time.Minute))
}

func TestWakeDraftSensorSubmitAfterDraftUsesInputStaleFor(t *testing.T) {
	h := newInjectedDraftSensor(t)
	h.cfg.inputGuard.recordInputArrival(1, h.now)
	keyAt := h.cfg.inputGuard.lastKeyAtTime()
	h.submitAt = keyAt.Add(10 * time.Second)
	h.now = h.submitAt
	h.expectRelease(h.lastRead.Add(30 * time.Second))
}

func TestWakeDraftSensorWithoutSubmitUsesInputStaleFor(t *testing.T) {
	h := newInjectedDraftSensor(t)
	h.submitAt = time.Time{}
	h.cfg.inputGuard.lastOwnRead = h.lastRead.Add(-time.Minute)
	h.cfg.inputGuard.recordInputArrival(1, h.now)
	h.now = h.lastRead
	h.expectRelease(h.lastRead.Add(30 * time.Second))
}

func TestWakeDraftSensorOffUsesInputStaleFor(t *testing.T) {
	h := newInjectedDraftSensor(t)
	h.cfg.inputGuard.draftSensor.Store(false)
	h.cfg.inputGuard.draftSensorOff.Store(true)
	h.cfg.inputGuard.recordInputArrival(1, h.now)
	h.now = h.lastRead
	h.expectRelease(h.lastRead.Add(30 * time.Second))
	if !h.cfg.inputGuard.draftSensorFailed() {
		t.Fatal("stopped sensor did not report itself off")
	}
}

func TestWakeDraftSensorIgnoresOwnDoorbellBytes(t *testing.T) {
	h := newInjectedDraftSensor(t)
	h.cfg.inputGuard.ownBytes.Add(67)
	h.cfg.inputGuard.ownBytesUntil.Store(h.now.Add(time.Second).UnixNano())
	h.cfg.inputGuard.ownWrite.Store(true)
	h.cfg.inputGuard.recordInputArrival(67, h.now)
	h.cfg.inputGuard.ownBytes.Add(1)
	h.cfg.inputGuard.recordInputArrival(1, h.now)
	h.cfg.inputGuard.ownWrite.Store(false)
	if got := h.cfg.inputGuard.lastKeyAtTime(); !got.IsZero() {
		t.Fatalf("own doorbell set lastKeyAt = %s", got)
	}
	h.cfg.inputGuard.recordInputArrival(3, h.now)
	h.now = h.lastRead
	h.expectRelease(h.lastRead.Add(30 * time.Second))
}

func TestWakeDraftSensorStartFailureReportsOff(t *testing.T) {
	root := setupPresenceSourceFixture(t)
	lock := wakeLock{PID: 4242, ProcessStart: "verified-start", BootID: "verified-boot", Executable: "amq", Generation: "sensor-generation",
		Args: []string{"amq", "wake", "--root", root, "--me", "notifier"}}
	writeWakeLockForTest(t, root, "notifier", lock)
	guard := &wakeInputGuard{}
	if err := startWakeInputArrivals(guard, filepath.Join(root, "missing-tty")); err == nil {
		t.Fatal("missing tty started the arrival sensor")
	}
	guard.draftSensorOff.Store(true)
	dir, err := openExistingWakeAgentDir(root, "notifier")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	if err := recordWakeSettingsApplied(dir, inspectWakeLock(root, "notifier"), wakeSettingsAppliedStatus{draftSensorOff: true}, time.Second); err != nil {
		t.Fatal(err)
	}
	output, err := captureEnvStdout(t, func() error {
		return runWakeCheck([]string{"--root", root, "--me", "notifier"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output, "draft sensor off") {
		t.Errorf("wake check lacks draft sensor state:\n%s", output)
	}
	jsonOutput, err := captureEnvStdout(t, func() error {
		return runWakeCheck([]string{"--root", root, "--me", "notifier", "--json"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(jsonOutput), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["draft_sensor"] != "off" {
		t.Errorf("wake check JSON lacks draft sensor state: %s", jsonOutput)
	}
}

type wakeDraftSensorPTY struct {
	guard  *wakeInputGuard
	master *os.File
	slave  *os.File
	stop   string
	log    string
	cmd    *exec.Cmd
	done   chan error
	once   sync.Once
}

func newWakeDraftSensorPTY(t *testing.T) *wakeDraftSensorPTY {
	t.Helper()
	root := secureTempDirForTest(t)
	if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
		t.Fatal(err)
	}
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	oldStdin := os.Stdin
	os.Stdin = slave
	logPath := filepath.Join(t.TempDir(), "reader.jsonl")
	stopPath := filepath.Join(t.TempDir(), "stop")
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
	h := &wakeDraftSensorPTY{master: master, slave: slave, stop: stopPath, log: logPath, cmd: cmd, done: make(chan error, 1)}
	go func() { h.done <- cmd.Wait() }()
	t.Cleanup(func() {
		if h.guard != nil {
			_ = h.guard.Close()
		}
		h.stopReader()
		_ = master.Close()
		_ = slave.Close()
		os.Stdin = oldStdin
	})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(logPath)
		if err == nil && strings.Contains(string(data), `"kind":"ready"`) {
			goto ready
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("separate terminal reader did not start")
ready:
	parents := launch.Ancestors()
	if len(parents) == 0 {
		t.Fatal("missing hook host")
	}
	host := parents[0]
	dir, err := openExistingWakeAgentDir(root, "codex")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	start := wakeStart{root: root, me: "codex", harness: "claude", activeAgentDir: dir,
		requestedOwner: &wakeOwner{PID: host.PID, ProcessStart: host.ProcessStart, BootID: host.BootID},
		currentWake:    wakeLockInspection{Lock: wakeLock{TTY: slave.Name(), WakeMode: wakeInjectModeRaw}}}
	h.guard = start.newInputGuard()
	if h.guard.draftSensorFailed() {
		t.Fatal("real pty draft sensor did not start")
	}
	return h
}

func (h *wakeDraftSensorPTY) stopReader() {
	h.once.Do(func() {
		_ = os.WriteFile(h.stop, []byte("stop"), 0o600)
		select {
		case <-h.done:
		case <-time.After(2 * time.Second):
			_ = h.cmd.Process.Kill()
			<-h.done
		}
	})
}

func TestWakeDraftSensorRealPTYAndTerminalClose(t *testing.T) {
	before := runtime.NumGoroutine()
	h := newWakeDraftSensorPTY(t)
	h.stopReader()
	if _, err := io.WriteString(h.master, "f"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for h.guard.lastKeyAtTime().IsZero() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	keyAt := h.guard.lastKeyAtTime()
	if keyAt.IsZero() {
		data, _ := os.ReadFile(h.log)
		t.Fatalf("real pty key was not observed, sensor off=%t reader=%s", h.guard.draftSensorFailed(), data)
	}
	if _, err := io.WriteString(h.master, "\x1b[I"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(25 * time.Millisecond)
	if got := h.guard.lastKeyAtTime(); !got.Equal(keyAt) {
		t.Fatalf("focus report moved lastKeyAt from %s to %s", keyAt, got)
	}
	h.stopReader()
	cfg := wakeConfig{
		settings:   defaultWakeSettings(),
		inputGuard: h.guard,
		settingsSource: func() ([]byte, bool, error) {
			return []byte(`{"schema":1,"settings":{"input_guard":false}}`), true, nil
		},
		diagnosticIsTTY:       func() bool { return false },
		recordSettingsApplied: func(wakeSettingsAppliedStatus) error { return nil },
	}
	cfg.settings.inputGuard = true
	if !cfg.reloadSettings() || cfg.settings.inputGuard {
		t.Fatal("disabling input_guard did not reload")
	}
	if !h.guard.draftSensorFailed() {
		t.Fatal("closed watcher did not report the draft sensor off")
	}
	if err := h.slave.Close(); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(100 * time.Millisecond)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := runtime.NumGoroutine(); got > before {
		t.Fatalf("goroutines after guard stop = %d, want at most %d", got, before)
	}
	result := make(chan error, 1)
	go func() {
		var one [1]byte
		_, err := h.master.Read(one[:])
		result <- err
	}()
	select {
	case err := <-result:
		if !errors.Is(err, io.EOF) && !errors.Is(err, unix.EIO) {
			t.Fatalf("master after reader and watcher closed: err=%v, want terminal EOF", err)
		}
	case <-time.After(time.Second):
		t.Fatal("master stayed open after reader and watcher closed")
	}
}
