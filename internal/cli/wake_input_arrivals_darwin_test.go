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
	"strconv"
	"strings"
	"sync"
	"syscall"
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
	guard.draftSensorRunning.Store(true)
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
	h.now = h.lastRead
	h.expectRelease(h.lastRead.Add(hookStaleReleaseTime))
}

// Review finding: a key recorded before a wall-clock step back held mail for more than an hour.
func TestWakeDraftSensorFutureKeyUsesFirstObservation(t *testing.T) {
	h := newInjectedDraftSensor(t)
	h.cfg.inputGuard.recordInputArrival(1, h.now)
	h.now = h.now.Add(-time.Hour)
	h.submitAt = h.now.Add(-2 * time.Second)
	h.lastRead = h.now
	want := h.now.Add(hookStaleReleaseTime)
	h.expectRelease(want)
	if h.cfg.inputGuard.staleKind != "draft" {
		t.Fatalf("input hold kind = %q, want draft", h.cfg.inputGuard.staleKind)
	}
}

// Review finding: a delayed Enter arrival after its submit stamp looked like a new draft key.
func TestWakeDraftSensorDelayedSubmitEnterKeepsOrdinaryRelease(t *testing.T) {
	h := newInjectedDraftSensor(t)
	submittedAt := h.now
	h.submitAt = submittedAt
	h.lastRead = submittedAt

	// The Enter was read before the submit hook, but the watcher is scheduled
	// only after the hook has written its stamp.
	h.now = submittedAt.Add(time.Second)
	h.cfg.inputGuard.recordInputArrival(1, h.now)
	h.expectRelease(h.lastRead.Add(30 * time.Second))
}

// Review finding: a later submit left the old draft deadline and presence release in place.
func TestWakeDraftSensorLaterSubmitRetimesScheduledDraftHold(t *testing.T) {
	var lastReadOffset time.Duration
	h, t0 := heldByDraftKeysHarness(t, func(time.Duration) time.Duration {
		return lastReadOffset
	})
	dir, err := openExistingWakeAgentDir(h.root, "codex")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	h.cfg.recordDoorbellStatus = func(parked bool, attempts uint, kind, until string) error {
		return setWakeDoorbellStatusInDir(dir, "codex", parked, attempts, kind, until)
	}
	h.send("pending", "normal")
	_, rang := followDoorbell(h, t0, 155*time.Second)
	if rang {
		t.Fatal("draft doorbell rang before its release")
	}
	if got := h.deadline(); !got.Equal(t0.Add(275 * time.Second)) {
		t.Fatalf("test setup deadline = %s, want t0+275s", got)
	}

	lastReadOffset = 160 * time.Second
	submittedAt := t0.Add(lastReadOffset)
	h.cfg.inputGuard.submitTime = func() time.Time { return submittedAt }
	h.now = submittedAt.Add(2 * time.Second)
	h.cfg.observeArmedInput()

	wantRelease := submittedAt.Add(30 * time.Second)
	if got := h.deadline(); !got.Equal(wantRelease) {
		t.Fatalf("deadline after later submit = %s, want ordinary read release %s", got, wantRelease)
	}
	record, _ := readWakeInputHoldPresenceFixture(t, h)
	if record.InputHold != "read" || record.InputHoldUntil != wantRelease.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("presence after later submit = %q until %q, want read until %s",
			record.InputHold, record.InputHoldUntil, wantRelease)
	}
	args := []string{"amq", "wake", "--root", h.root, "--me", "codex"}
	writeWakeLockForTest(t, h.root, "codex", wakeLock{
		PID: 4242, ProcessStart: "verified-start", BootID: "verified-boot", Executable: "amq",
		Generation: "retime-generation", Args: args,
	})
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		return wakeProcessInfo{PID: pid, Running: true, StartToken: "verified-start", BootID: "verified-boot",
			Executable: "/usr/local/bin/amq", Args: args}
	})
	output, err := captureEnvStdout(t, func() error {
		return runWakeCheck([]string{"--root", h.root, "--me", "codex"})
	})
	if err != nil {
		t.Fatal(err)
	}
	wantLine := "input hold: recent terminal input until " + wantRelease.UTC().Format("15:04:05") + " UTC"
	if !strings.Contains(output, wantLine) {
		t.Fatalf("wake check lacks retimed release %q:\n%s", wantLine, output)
	}
}

func TestWakeDraftSensorLaterFocusDoesNotExtendDraft(t *testing.T) {
	h := newInjectedDraftSensor(t)
	h.submitAt = h.now.Add(-2 * time.Second)
	h.cfg.inputGuard.recordInputArrival(1, h.now)
	keyAt := h.cfg.inputGuard.lastKeyAtTime()
	h.now = keyAt.Add(2 * time.Minute)
	h.lastRead = h.now
	h.cfg.inputGuard.recordInputArrival(3, h.now)
	h.expectRelease(keyAt.Add(5 * time.Minute))
}

func TestWakeDraftSensorHebrewWaitsFiveMinutes(t *testing.T) {
	h := newInjectedDraftSensor(t)
	h.submitAt = h.now.Add(-2 * time.Second)
	h.cfg.inputGuard.recordInputArrival(2, h.now)
	h.lastRead = h.now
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

// Review finding: a key seen before watcher exit kept a five-minute hold after the sensor died.
func TestWakeDraftSensorOffUsesInputStaleFor(t *testing.T) {
	h := newInjectedDraftSensor(t)
	h.submitAt = h.now.Add(-2 * time.Second)
	h.lastRead = h.now
	h.cfg.inputGuard.recordInputArrival(1, h.now)
	h.cfg.inputGuard.draftSensorRunning.Store(false)
	h.now = h.lastRead
	h.expectRelease(h.lastRead.Add(30 * time.Second))
	if !h.cfg.inputGuard.draftSensorFailed() {
		t.Fatal("stopped sensor did not report itself off")
	}
}

func TestWakeDraftSensorIgnoresOwnDoorbellBytes(t *testing.T) {
	h := newInjectedDraftSensor(t)
	h.cfg.inputGuard.noteOwnDoorbellWrite(67, h.now)
	h.cfg.inputGuard.recordInputArrival(67, h.now)
	h.cfg.inputGuard.noteOwnDoorbellWrite(1, h.now)
	h.cfg.inputGuard.recordInputArrival(1, h.now)
	h.cfg.inputGuard.ownWrite.Store(false)
	if got := h.cfg.inputGuard.lastKeyAtTime(); !got.IsZero() {
		t.Fatalf("own doorbell set lastKeyAt = %s", got)
	}
	h.cfg.inputGuard.recordInputArrival(3, h.now)
	h.now = h.lastRead
	h.expectRelease(h.lastRead.Add(30 * time.Second))
}

// Review finding: an unmarked doorbell Enter was classified as the owner's next key.
func TestWakeDraftSensorOwnWritePathSuppressesDelayedEnter(t *testing.T) {
	h, _, _ := guardedClaudeDoorbell(t)
	if err := h.cfg.inputGuard.Close(); err != nil {
		t.Fatal(err)
	}
	h.advance(30 * time.Second)
	write := h.cfg.terminalWrite
	h.cfg.terminalWrite = func(chunk string, before func() error) error {
		return write(chunk, func() error {
			if err := before(); err != nil {
				return err
			}
			// Model an arrival delivered after the synchronous write flag
			// cleared. Only the recorded byte count can suppress it.
			h.cfg.inputGuard.ownWrite.Store(false)
			h.cfg.inputGuard.recordInputArrival(len(chunk), time.Now())
			return nil
		})
	}
	h.send("pending", "normal")
	h.scan(h.cfg)
	if len(h.injected) == 0 {
		t.Fatal("test setup did not write a doorbell")
	}
	if got := h.cfg.inputGuard.lastKeyAtTime(); !got.IsZero() {
		t.Fatalf("wake's own delayed Enter became a user key at %s", got)
	}
}

// Review finding: sensor startup failed without any diagnostic that named the cause.
func TestWakeDraftSensorStartFailureReportsOff(t *testing.T) {
	root := setupPresenceSourceFixture(t)
	lock := wakeLock{PID: 4242, ProcessStart: "verified-start", BootID: "verified-boot", Executable: "amq", Generation: "sensor-generation",
		Args: []string{"amq", "wake", "--root", root, "--me", "notifier"}}
	writeWakeLockForTest(t, root, "notifier", lock)
	dir, err := openExistingWakeAgentDir(root, "notifier")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	parents := launch.Ancestors()
	if len(parents) == 0 {
		t.Fatal("missing wake owner")
	}
	host := parents[0]
	var guard *wakeInputGuard
	diagnostic := captureWakeStderr(t, func() {
		guard = (&wakeStart{root: root, me: "notifier", harness: "claude", activeAgentDir: dir,
			requestedOwner: &wakeOwner{PID: host.PID, ProcessStart: host.ProcessStart, BootID: host.BootID},
			currentWake: wakeLockInspection{Lock: wakeLock{
				TTY: filepath.Join(root, "missing-tty"), WakeMode: wakeInjectModeRaw,
			}}}).newInputGuard(true)
	})
	if !strings.Contains(diagnostic, "draft sensor off: no such file or directory") || strings.Contains(diagnostic, root) {
		t.Fatalf("start diagnostic = %q, want the errno without a path", diagnostic)
	}
	if !guard.draftSensorFailed() {
		t.Fatal("start failure did not mark the sensor off")
	}
	cfg := wakeConfig{settings: defaultWakeSettings(), inputGuard: guard}
	cfg.settings.inputGuard = true
	cfg.recordSettingsApplied = func(status wakeSettingsAppliedStatus) error {
		return recordWakeSettingsApplied(dir, inspectWakeLock(root, "notifier"), status, time.Second)
	}
	noteWakeSettingsApplied(&cfg, wakeSettingsAppliedStatus{})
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

// Review finding: a kqueue failure was silent, so the owner could not diagnose the stopped sensor.
func TestWakeDraftSensorKeventErrorHasDiagnostic(t *testing.T) {
	guard := &wakeInputGuard{}
	stopping := make(chan struct{})
	done := make(chan struct{})
	diagnostic := captureWakeStderr(t, func() {
		watchWakeInputArrivals(guard, -1, -1, stopping, done)
	})
	if !strings.Contains(diagnostic, "draft sensor off: bad file descriptor") {
		t.Fatalf("kevent diagnostic = %q", diagnostic)
	}
	select {
	case <-done:
	default:
		t.Fatal("watcher did not exit after the kqueue error")
	}
}

// Review finding: Close raced a hangup and failed while the watcher closed the kqueue first.
func TestWakeDraftSensorCloseDuringHangup(t *testing.T) {
	for i := 0; i < 2000; i++ {
		master, slave, err := pty.Open()
		if err != nil {
			t.Fatal(err)
		}
		oldStdin := os.Stdin
		os.Stdin = slave
		guard := &wakeInputGuard{}
		err = startWakeInputArrivals(guard, slave.Name())
		os.Stdin = oldStdin
		if err != nil {
			_ = master.Close()
			_ = slave.Close()
			t.Fatalf("iteration %d: start sensor: %v", i, err)
		}
		if err := master.Close(); err != nil {
			t.Fatal(err)
		}
		if err := guard.Close(); err != nil {
			_ = slave.Close()
			t.Fatalf("iteration %d: Close during hangup: %v", i, err)
		}
		if err := slave.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// Review finding: opening a dead terminal without O_NONBLOCK kept wake startup blocked.
func TestWakeDraftSensorDeadTerminalStartReturns(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	oldStdin := os.Stdin
	os.Stdin = slave
	if err := master.Close(); err != nil {
		t.Fatal(err)
	}
	guard := &wakeInputGuard{}
	started := make(chan struct{})
	go func() {
		guard.startDraftSensor(slave.Name())
		close(started)
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		os.Stdin = oldStdin
		_ = slave.Close()
		t.Fatal("sensor start stayed blocked after the terminal hangup")
	}
	os.Stdin = oldStdin
	defer func() { _ = guard.Close(); _ = slave.Close() }()
	deadline := time.Now().Add(time.Second)
	for !guard.draftSensorFailed() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !guard.draftSensorFailed() {
		t.Fatal("dead terminal did not leave the sensor off")
	}
}

type wakeDraftSensorPTY struct {
	guard    *wakeInputGuard
	master   *os.File
	slave    *os.File
	stop     string
	log      string
	cmd      *exec.Cmd
	done     chan error
	once     sync.Once
	sensorFD int
}

// Review finding: listing /dev/fd with entry stats failed when a concurrent close removed an entry.
func TestWakeSensorTestFDSetToleratesClosedDescriptors(t *testing.T) {
	files := make([]*os.File, 0, 512)
	for i := 0; i < 512; i++ {
		file, err := os.Open("/dev/null")
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
	}
	defer func() {
		for _, file := range files {
			_ = file.Close()
		}
	}()
	stop := make(chan struct{})
	var workers sync.WaitGroup
	for range 16 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for {
				select {
				case <-stop:
					return
				default:
					file, err := os.Open("/dev/null")
					if err == nil {
						_ = file.Close()
					}
				}
			}
		}()
	}
	defer func() { close(stop); workers.Wait() }()
	for i := 0; i < 1000; i++ {
		wakeSensorTestFDSet(t)
	}
}

func wakeSensorTestFDSet(t *testing.T) map[int]bool {
	t.Helper()
	dir, err := os.Open("/dev/fd")
	if err != nil {
		t.Fatal(err)
	}
	names, readErr := dir.Readdirnames(-1)
	closeErr := dir.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	set := make(map[int]bool, len(names))
	for _, name := range names {
		if fd, err := strconv.Atoi(name); err == nil {
			set[fd] = true
		}
	}
	return set
}

func newWakeSensorTTYFD(t *testing.T, tty *os.File) int {
	t.Helper()
	target, err := tty.Stat()
	if err != nil {
		t.Fatal(err)
	}
	for fd := range wakeSensorTestFDSet(t) {
		if fd <= 2 || fd == int(tty.Fd()) {
			continue
		}
		info, err := os.Stat("/dev/fd/" + strconv.Itoa(fd))
		if err == nil && os.SameFile(target, info) {
			return fd
		}
	}
	return -1
}

func newWakeDraftSensorPTY(t *testing.T, sensorEnabled bool) *wakeDraftSensorPTY {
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
	deadline := time.Now().Add(12 * time.Second)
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
	h.guard = start.newInputGuard(sensorEnabled)
	h.sensorFD = newWakeSensorTTYFD(t, slave)
	if sensorEnabled {
		if h.guard.draftSensorFailed() {
			t.Fatal("real pty draft sensor did not start")
		}
		if h.sensorFD < 0 {
			t.Fatal("real pty draft sensor has no second tty descriptor")
		}
	} else {
		if h.sensorFD >= 0 || h.guard.stopArrivals != nil || h.guard.draftSensorRunning.Load() {
			t.Fatalf("guard-off startup allocated a sensor: fd=%d stop=%t active=%t",
				h.sensorFD, h.guard.stopArrivals != nil, h.guard.draftSensorRunning.Load())
		}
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

const wakeDraftSensorNoCTTYHelperEnv = "AMQ_TEST_WAKE_DRAFT_SENSOR_NO_CTTY"
const wakeDraftSensorNoCTTYTTYEnv = "AMQ_TEST_WAKE_DRAFT_SENSOR_NO_CTTY_TTY"

func TestWakeDraftSensorNoCTTYHelper(t *testing.T) {
	if os.Getenv(wakeDraftSensorNoCTTYHelperEnv) != "1" {
		t.Skip("subprocess no-controlling-terminal helper")
	}
	ttyPath := os.Getenv(wakeDraftSensorNoCTTYTTYEnv)
	guard := &wakeInputGuard{}
	if err := startWakeInputArrivals(guard, ttyPath); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = guard.Close() }()
	fd, err := unix.Open("/dev/tty", unix.O_RDWR|unix.O_NOCTTY, 0)
	if err == nil {
		_ = unix.Close(fd)
		t.Fatal("sensor acquired a controlling terminal")
	}
}

// Review finding: the second tty descriptor could acquire a controlling terminal or survive exec.
func TestWakeDraftSensorDescriptorFlags(t *testing.T) {
	h := newWakeDraftSensorPTY(t, true)
	descriptorFlags, err := unix.FcntlInt(uintptr(h.sensorFD), unix.F_GETFD, 0)
	if err != nil {
		t.Fatal(err)
	}
	if descriptorFlags&unix.FD_CLOEXEC == 0 {
		t.Fatalf("second tty descriptor flags = %#x, missing FD_CLOEXEC", descriptorFlags)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, "-test.run=^TestWakeDraftSensorNoCTTYHelper$")
	cmd.Env = append(os.Environ(), wakeDraftSensorNoCTTYHelperEnv+"=1", wakeDraftSensorNoCTTYTTYEnv+"="+h.slave.Name())
	cmd.Stdin = h.slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("no-controlling-terminal helper: %v\n%s", err, output)
	}
}

// Review finding: a default guard-off wake kept a watcher, descriptors, and a locked thread.
func TestWakeDraftSensorGuardOffStartsNoWatcher(t *testing.T) {
	h := newWakeDraftSensorPTY(t, false)
	cfg := wakeConfig{
		settings:   defaultWakeSettings(),
		inputGuard: h.guard,
		settingsSource: func() ([]byte, bool, error) {
			return []byte(`{"schema":1,"settings":{"input_guard":true}}`), true, nil
		},
		diagnosticIsTTY:       func() bool { return false },
		recordSettingsApplied: func(wakeSettingsAppliedStatus) error { return nil },
	}
	cfg.settings.inputGuard = false
	if !cfg.reloadSettings() || !cfg.settings.inputGuard {
		t.Fatal("enabling input_guard did not reload")
	}
	if newWakeSensorTTYFD(t, h.slave) >= 0 ||
		h.guard.stopArrivals != nil || h.guard.draftSensorRunning.Load() || !h.guard.draftSensorFailed() {
		t.Fatal("enabling the guard restarted the sensor before a wake restart")
	}
}

// Review finding: subtracting old kqueue counts turned late terminal reports into one-byte keys.
func TestWakeDraftSensorLateReadReportsKeepTheirSizes(t *testing.T) {
	t.Run("ten then eleven bytes", func(t *testing.T) {
		h := newWakeDraftSensorPTY(t, true)
		h.stopReader()
		if _, err := io.WriteString(h.master, "f"); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(time.Second)
		for h.guard.lastKeyAtTime().IsZero() && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if h.guard.lastKeyAtTime().IsZero() {
			t.Fatal("watcher did not observe the setup key")
		}
		h.guard.lastKeyAt.Store(0)
		if _, err := io.WriteString(h.master, strings.Repeat("m", 10)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
		if _, err := io.WriteString(h.master, "m"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
		if got := h.guard.lastKeyAtTime(); !got.IsZero() {
			t.Fatalf("aggregated reports became a key at %s", got)
		}
	})
	t.Run("late key then focus", func(t *testing.T) {
		h := newWakeDraftSensorPTY(t, true)
		h.stopReader()
		if _, err := io.WriteString(h.master, "f"); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(time.Second)
		for h.guard.lastKeyAtTime().IsZero() && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		keyAt := h.guard.lastKeyAtTime()
		if keyAt.IsZero() {
			t.Fatal("key was not observed")
		}
		time.Sleep(25 * time.Millisecond)
		var one [1]byte
		if _, err := io.ReadFull(h.slave, one[:]); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(h.master, "\x1b[I"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
		if got := h.guard.lastKeyAtTime(); !got.Equal(keyAt) {
			t.Fatalf("focus after a late read moved the key from %s to %s", keyAt, got)
		}
	})
}

// Review finding: terminal hangup left stale sensor state and let Close write into a reused descriptor.
func TestWakeDraftSensorHangupDoesNotWriteForeignFiles(t *testing.T) {
	h := newWakeDraftSensorPTY(t, true)
	h.stopReader()
	var statuses []wakeSettingsAppliedStatus
	cfg := wakeConfig{
		settings:   defaultWakeSettings(),
		inputGuard: h.guard,
		settingsSource: func() ([]byte, bool, error) {
			return []byte(`{"schema":1,"settings":{"input_guard":true}}`), true, nil
		},
		diagnosticIsTTY: func() bool { return false },
		recordSettingsApplied: func(status wakeSettingsAppliedStatus) error {
			statuses = append(statuses, status)
			return nil
		},
	}
	cfg.settings.inputGuard = true
	cfg.reloadSettings()
	if len(statuses) != 1 || statuses[0].draftSensorOff {
		t.Fatalf("initial settings report = %+v", statuses)
	}
	if err := h.master.Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for !h.guard.draftSensorFailed() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !h.guard.draftSensorFailed() {
		t.Fatal("terminal hangup did not stop the watcher")
	}
	deadline = time.Now().Add(2 * time.Second)
	for {
		_, err := unix.FcntlInt(uintptr(h.sensorFD), unix.F_GETFD, 0)
		if errors.Is(err, unix.EBADF) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("second tty descriptor after hangup: err=%v, want EBADF", err)
		}
		time.Sleep(time.Millisecond)
	}
	if cfg.reloadSettings() {
		t.Fatal("unchanged settings unexpectedly reloaded")
	}
	if len(statuses) != 2 || !statuses[1].draftSensorOff {
		t.Fatalf("settings after watcher exit = %+v, want one off report", statuses)
	}
	dir := t.TempDir()
	files := make([]*os.File, 0, 64)
	for i := 0; i < 64; i++ {
		file, err := os.Create(filepath.Join(dir, "probe-"+strconv.Itoa(i)))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
	}
	defer func() {
		for _, file := range files {
			_ = file.Close()
		}
	}()
	if err := h.guard.Close(); err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		data, err := os.ReadFile(file.Name())
		if err != nil {
			t.Fatal(err)
		}
		if len(data) != 0 {
			t.Fatalf("Close wrote %q into unrelated file %s", data, file.Name())
		}
	}
}

const wakeDraftSensorWakeExitHelperEnv = "AMQ_TEST_WAKE_DRAFT_SENSOR_WAKE_EXIT"

func TestWakeDraftSensorWakeExitHelper(t *testing.T) {
	root := os.Getenv(wakeDraftSensorWakeExitHelperEnv)
	if root == "" {
		t.Skip("subprocess wake-exit helper")
	}
	owner, err := encodeWakeOwnerEnv(currentAuthoritativeOwnerForCoopWakeTest(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(envWakeOwner, owner)
	t.Setenv("AMQ_WAKE_NO_SELF_UPGRADE", "1")
	sentinel := errors.New("stop test wake")
	var guard *wakeInputGuard
	err = runWakeWithLoop([]string{
		"--root", root, "--me", "codex", "--harness", "claude",
		"--inject-mode", wakeInjectModeRaw, "--input-guard=true",
		"--interrupt-cmd", "none", "--no-self-upgrade",
	}, func(cfg wakeConfig) error {
		guard = cfg.inputGuard
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("wake exit error = %v, want sentinel", err)
	}
	if guard == nil || guard.stopArrivals != nil || !guard.draftSensorFailed() {
		t.Fatalf("wake exit left the sensor active: guard=%+v", guard)
	}
	if fd := newWakeSensorTTYFD(t, os.Stdin); fd >= 0 {
		t.Fatalf("wake exit left second tty descriptor %d open", fd)
	}
}

// Review finding: wake exit retained the watcher and its second tty descriptor.
func TestWakeDraftSensorWakeExitClosesWatcher(t *testing.T) {
	root := secureTempDirForTest(t)
	if _, err := captureEnvStdout(t, func() error {
		return runInit([]string{"--root", root, "--agents", "codex"})
	}); err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, "-test.run=^TestWakeDraftSensorWakeExitHelper$")
	cmd.Env = append(os.Environ(), wakeDraftSensorWakeExitHelperEnv+"="+root)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	master, err := pty.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	output, _ := io.ReadAll(master)
	_ = master.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("wake-exit helper: %v\n%s", err, output)
	}
}

func TestWakeDraftSensorRealPTYAndTerminalClose(t *testing.T) {
	before := runtime.NumGoroutine()
	h := newWakeDraftSensorPTY(t, true)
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
	deadline = time.Now().Add(2 * time.Second)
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
