package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
	"github.com/creack/pty"
	"golang.org/x/term"
)

// Run the installed submit receiver and use a private tty for both the
// simulated editor and the wake. The clock advances past the quiet window
// without sleeping or touching the user's terminal.
func guardedClaudeDoorbell(t *testing.T) (h *wakeHoldHarness, read func(string), quietWaits *int) {
	return guardedClaudeDoorbellMode(t, true, wakeInjectModeRaw)
}

func guardedClaudeDoorbellMode(t *testing.T, hooked bool, mode string) (h *wakeHoldHarness, read func(string), quietWaits *int) {
	return doorbellOnPrivateTTY(t, hooked, mode, true, "claude")
}

func waitForWakeOwnArrivals(t *testing.T, cfg *wakeConfig) {
	t.Helper()
	// A fast reader can consume the bytes before kqueue reports them. Model
	// the production ownership-window expiry before injecting user keys.
	if !cfg.inputGuard.draftSensorRunning.Load() || cfg.inputGuard.stopArrivals == nil {
		cfg.inputGuard.ownBytes.Store(0)
		return
	}
	deadline := time.Now().Add(wakeOwnArrivalWindow + 25*time.Millisecond)
	for cfg.inputGuard.ownBytes.Load() > 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	cfg.inputGuard.ownBytes.Store(0)
}

func doorbellOnPrivateTTY(t *testing.T, hooked bool, mode string, guard bool, hookHarness ...string) (h *wakeHoldHarness, read func(string), quietWaits *int) {
	t.Helper()
	seatHarness := "claude"
	if len(hookHarness) > 0 {
		seatHarness = hookHarness[0]
	}
	h = newWakeHoldHarness(t, wakeHoldPolicy{})
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("AM_ME", "codex")
	t.Setenv("AM_ROOT", h.root)
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if hooked {
		if seatHarness == "cursor" {
			if err := os.Mkdir(filepath.Join(home, ".cursor"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := installCursorDialogHook(bin, false); err != nil {
				t.Fatal(err)
			}
		} else if err := claude.InstallCommandHooks(home, dialogguard.ClaudeHooks(bin, []string{"UserPromptSubmit"})); err != nil {
			t.Fatal(err)
		}
	}
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	oldStdin := os.Stdin
	os.Stdin = slave
	t.Cleanup(func() { os.Stdin = oldStdin; _ = master.Close(); _ = slave.Close() })
	var pasteRead, pasteWrite *os.File
	pastePending := 0
	if mode == wakeInjectModePaste {
		pasteRead, pasteWrite, err = os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		os.Stdin = pasteRead
		t.Cleanup(func() { _ = pasteRead.Close(); _ = pasteWrite.Close() })
	}
	if _, err := term.MakeRaw(int(slave.Fd())); err != nil {
		t.Fatal(err)
	}
	read = func(input string) {
		t.Helper()
		if _, err := io.WriteString(master, input); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, len(input))
		if _, err := io.ReadFull(slave, buf); err != nil || string(buf) != input {
			t.Fatalf("private tty read = %q, %v", buf, err)
		}
	}
	read("x")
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
	flagSettings := defaultWakeSettings()
	flagSettings.inputGuard = guard
	var explicitSettings []string
	if guard {
		explicitSettings = []string{"input_guard"}
	}
	start := wakeStart{flags: newWakeStartFlags(), root: h.root, me: "codex", harness: seatHarness, injectMode: mode,
		flagSettings: flagSettings, explicitSettings: explicitSettings, activeAgentDir: dir,
		requestedOwner: &wakeOwner{PID: host.PID, ProcessStart: host.ProcessStart, BootID: host.BootID},
		currentWake:    wakeLockInspection{Lock: wakeLock{PID: os.Getpid(), TTY: slave.Name(), WakeMode: mode}}}
	writeWakeLockForTest(t, h.root, "codex", start.currentWake.Lock)
	if err := start.loadStartupSettings(); err != nil {
		t.Fatal(err)
	}
	cfg := start.newLoopConfig()
	cfg.injectMode = mode
	cfg.settings.inputGuard = guard
	h.cfg = &cfg
	h.now = time.Now().Add(3 * time.Second)
	cfg.doorbellNow = func() time.Time { return h.now }
	if mode == wakeInjectModePaste {
		cfg.terminalWrite = checkedTerminalWriter(func(s string) error {
			if _, err := pasteWrite.WriteString(s); err != nil {
				return err
			}
			pastePending += len(s)
			h.injected = append(h.injected, s)
			waitForWakeOwnArrivals(t, &cfg)
			return nil
		})
		editorRead := read
		cfg.inputGuard.sample = func() (ttyInputState, error) {
			input := make([]byte, pastePending)
			if _, err := io.ReadFull(pasteRead, input); err != nil {
				return ttyInputState{}, err
			}
			pastePending = 0
			editorRead(string(input))
			return sampleTTYInputState(slave.Fd(), slave.Fd())
		}
	} else {
		cfg.terminalWrite = checkedTerminalWriter(func(s string) error {
			read(s)
			h.injected = append(h.injected, s)
			waitForWakeOwnArrivals(t, &cfg)
			return nil
		})
	}
	cfg.attentionIsTTY = func() bool { return false }
	if hooked {
		args := []string{"--host-pid", strconv.Itoa(host.PID)}
		input := ""
		if seatHarness == "cursor" {
			args = append(args, "--harness", "cursor", cursorDialogHookVerb("beforeSubmitPrompt"))
			input = `{"hook_event_name":"beforeSubmitPrompt","conversation_id":"cursor-local"}`
		} else {
			args = append(args, dialogguard.ClaudeHookVerb("UserPromptSubmit"))
			input = `{"hook_event_name":"UserPromptSubmit","session_id":"local"}`
		}
		if err := runWakeDialog(args, strings.NewReader(input)); err != nil {
			t.Fatal(err)
		}
	}

	quietWaits = new(int)
	oldQuiet := waitForWakeInputQuiet
	t.Cleanup(func() { waitForWakeInputQuiet = oldQuiet })
	waitForWakeInputQuiet = func(cfg *wakeConfig) bool {
		now := h.now
		ok, _, err := waitForInputQuiet(func() (ttyInputState, error) { return sampleTTYInputState(slave.Fd(), slave.Fd()) },
			func() time.Time { return now }, func(delay time.Duration, _ ttyInputState, _ string) { *quietWaits++; now = now.Add(delay) },
			cfg.settings.inputQuietFor, cfg.settings.inputMaxHold, cfg.settings.inputPollInterval)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	return h, read, quietWaits
}

func TestWakeSubmitStampHooks(t *testing.T) {
	const thread = "01a165af-5f6d-7270-bb60-671490b46ea1"
	tests := []struct {
		name, harness, mode, session string
		agentType                    string
		ownIdentity, wantStamp       bool
	}{
		{name: "Claude own seat", harness: "claude", mode: wakeInjectModeRaw, session: "local", ownIdentity: true, wantStamp: true},
		// Review finding: a Claude seat started with --agent names that agent in its own prompts.
		{name: "Claude own seat with --agent", harness: "claude", mode: wakeInjectModeRaw, session: "local", agentType: "reviewer", ownIdentity: true, wantStamp: true},
		{name: "Cursor own seat", harness: "cursor", mode: wakeInjectModeRaw, session: "cursor-local", ownIdentity: true, wantStamp: true},
		// Review finding: Codex ran UserPromptSubmit through close without recording the submit.
		{name: "Codex own seat", harness: "codex", mode: wakeInjectModeRaw, session: thread, ownIdentity: true, wantStamp: true},
		{name: "Codex missing AM_ME with explicit me", harness: "codex", mode: wakeInjectModeRaw, session: thread},
		{name: "Codex missing session id", harness: "codex", mode: wakeInjectModeRaw, ownIdentity: true},
		{name: "Codex paste mode", harness: "codex", mode: wakeInjectModePaste, session: thread, ownIdentity: true},
		// Review finding: Codex marks a child with agent_type even when agent_id is absent.
		{name: "Codex child agent type", harness: "codex", mode: wakeInjectModeRaw, session: thread, agentType: "child", ownIdentity: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h, _, _ := doorbellOnPrivateTTY(t, false, tc.mode, false, tc.harness)
			t.Setenv("CODEX_HOME", t.TempDir())
			if !tc.ownIdentity {
				setOptionalEnv(t, envMe, "", false)
			}
			host := launch.Ancestors()[0]
			args := []string{"--host-pid", strconv.Itoa(host.PID), "--root", h.root, "--me", "codex"}
			input := fmt.Sprintf(`{"hook_event_name":"UserPromptSubmit","session_id":%q}`, tc.session)
			if tc.agentType != "" {
				input = fmt.Sprintf(`{"hook_event_name":"UserPromptSubmit","session_id":%q,"agent_type":%q}`, tc.session, tc.agentType)
			}
			switch tc.harness {
			case "codex":
				args = append(args, "--harness", "codex", "submit")
			case "cursor":
				args = append(args, "--harness", "cursor", "submit")
				input = fmt.Sprintf(`{"hook_event_name":"beforeSubmitPrompt","conversation_id":%q}`, tc.session)
			default:
				args = append(args, "submit")
			}
			if err := runWakeDialog(args, strings.NewReader(input)); err != nil {
				t.Fatal(err)
			}
			_, err := os.Stat(filepath.Join(fsq.AgentBase(h.root, "codex"), wakeSubmitFile))
			if tc.wantStamp && err != nil {
				t.Fatalf("submit stamp: %v", err)
			}
			if !tc.wantStamp && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected submit stamp: %v", err)
			}
		})
	}
	t.Run("Codex installed prompt hook without marker", func(t *testing.T) {
		h, _, _ := doorbellOnPrivateTTY(t, false, wakeInjectModeRaw, false, "codex")
		t.Setenv("CODEX_HOME", t.TempDir())
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		binDir := t.TempDir()
		fakeAMQ := filepath.Join(binDir, "amq")
		script := "#!/bin/sh\nexec " + hookfile.ShellQuote(executable) + ` "$@"` + "\n"
		if err := os.WriteFile(fakeAMQ, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		store, err := codexDialogStore()
		if err != nil {
			t.Fatal(err)
		}
		var command string
		for _, hook := range codexDialogHooks(fakeAMQ, store) {
			if hook.Event == "UserPromptSubmit" {
				command = hook.Command
			}
		}
		cmd := exec.Command("/bin/sh", "-c", command)
		cmd.Env = append(os.Environ(), "PATH="+binDir+":/usr/bin:/bin", cliHelperEnv+"=1", "AMQ_NO_UPDATE_CHECK=1")
		cmd.Stdin = strings.NewReader(`{"hook_event_name":"UserPromptSubmit","session_id":"01a165af-5f6d-7270-bb60-671490b46ea1"}`)
		if out, err := cmd.CombinedOutput(); err != nil || len(out) != 0 {
			t.Fatalf("installed prompt hook: err=%v output=%q", err, out)
		}
		if _, err := os.Stat(filepath.Join(fsq.AgentBase(h.root, "codex"), wakeSubmitFile)); err != nil {
			t.Fatalf("installed prompt hook stamp: %v", err)
		}
	})
}

// agent-message-queue-fsmt: a pause in a draft let the old quiet timer type a doorbell into it.
func TestWakeHoldsDoorbellAfterInputSinceSubmit(t *testing.T) {
	h, read, _ := guardedClaudeDoorbell(t)
	readKeysForTest(read, "draft")
	h.send("pending", "normal")
	notice := captureWakeStderr(t, func() { h.scan(h.cfg) })
	if len(h.injected) != 0 || notice == "" || !h.cfg.lastAttemptTransientAttention {
		t.Fatalf("after draft: wrote %q, transient notice %q", h.injected, notice)
	}
}

type wakeInputHoldPresenceFixture struct {
	InputHold      string `json:"input_hold"`
	InputHoldUntil string `json:"input_hold_until"`
}

func readWakeInputHoldPresenceFixture(t *testing.T, h *wakeHoldHarness) (wakeInputHoldPresenceFixture, time.Time) {
	t.Helper()
	path := filepath.Join(h.root, "agents", "codex", "presence.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record wakeInputHoldPresenceFixture
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return record, info.ModTime()
}

func writeEmptyInputHoldPresenceFixture(t *testing.T, h *wakeHoldHarness) {
	t.Helper()
	path := filepath.Join(h.root, "agents", "codex", "presence.json")
	if err := os.WriteFile(path, []byte(`{"schema":1,"handle":"codex","status":"active","last_seen":"2027-01-01T00:00:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readKeysForTest(read func(string), text string) {
	for _, b := range []byte(text) {
		read(string(b))
	}
}

func newDraftInputHoldPresenceTest(t *testing.T) *wakeHoldHarness {
	t.Helper()
	h, read, _ := guardedClaudeDoorbell(t)
	readKeysForTest(read, "draft")
	h.cfg.inputGuard.draftSensorRunning.Store(true)
	submittedAt := time.Now().Add(-10 * time.Second)
	h.cfg.inputGuard.lastSubmit = submittedAt
	h.cfg.inputGuard.submitTime = func() time.Time { return submittedAt }
	h.cfg.inputGuard.lastKeyAt.Store(time.Now().UnixNano())
	writeEmptyInputHoldPresenceFixture(t, h)
	h.send("pending", "normal")
	h.scan(h.cfg)
	return h
}

// Review finding: an active input hold was only in memory, so the owner could not see its kind or release time.
func TestWakeInputHoldPresenceRecordsDraftAndRead(t *testing.T) {
	for _, kind := range []string{"draft", "read"} {
		t.Run(kind, func(t *testing.T) {
			var h *wakeHoldHarness
			if kind == "draft" {
				h = newDraftInputHoldPresenceTest(t)
			} else {
				h, _, _ = guardedClaudeDoorbell(t)
				readAt := h.now.Add(-10 * time.Second)
				submitAt := h.now
				h.cfg.inputGuard.lastSubmit = time.Time{}
				h.cfg.inputGuard.submitTime = func() time.Time { return submitAt }
				h.cfg.inputGuard.sample = func() (ttyInputState, error) {
					return ttyInputState{hasLastRead: true, lastRead: readAt}, nil
				}
				writeEmptyInputHoldPresenceFixture(t, h)
				h.send("pending", "normal")
				h.scan(h.cfg)
			}
			if h.cfg.inputGuard.staleAt.IsZero() {
				t.Fatal("test setup did not hold the doorbell")
			}
			record, _ := readWakeInputHoldPresenceFixture(t, h)
			wantUntil := h.cfg.inputGuard.staleAt.UTC().Format(time.RFC3339Nano)
			if record.InputHold != kind || record.InputHoldUntil != wantUntil {
				t.Fatalf("presence input hold = %q until %q, want %q until %q", record.InputHold, record.InputHoldUntil, kind, wantUntil)
			}
		})
	}
}

func TestWakeInputHoldPresenceDoesNotRewriteSameRelease(t *testing.T) {
	h := newDraftInputHoldPresenceTest(t)
	record, before := readWakeInputHoldPresenceFixture(t, h)
	if record.InputHold == "" {
		t.Fatal("test setup did not persist the input hold")
	}
	h.advance(time.Second)
	h.scan(h.cfg)
	_, after := readWakeInputHoldPresenceFixture(t, h)
	if !after.Equal(before) {
		t.Fatalf("unchanged input hold rewrote presence.json: %s -> %s", before, after)
	}
}

func TestWakeInputHoldPresenceClearsAfterDoorbell(t *testing.T) {
	h := newDraftInputHoldPresenceTest(t)
	record, _ := readWakeInputHoldPresenceFixture(t, h)
	if record.InputHold == "" {
		t.Fatal("test setup did not persist the input hold")
	}
	h.advance(h.cfg.inputGuard.staleAt.Sub(h.now) + time.Second)
	h.scan(h.cfg)
	if len(h.injected) == 0 {
		t.Fatal("the stale hold did not release the doorbell")
	}
	record, _ = readWakeInputHoldPresenceFixture(t, h)
	if record.InputHold != "" || record.InputHoldUntil != "" {
		t.Fatalf("sent doorbell left input hold %q until %q", record.InputHold, record.InputHoldUntil)
	}
}

// Review finding: mail read in another terminal cleared the cohort but left its input hold visible.
func TestWakeInputHoldPresenceClearsWhenMailDrains(t *testing.T) {
	h := newDraftInputHoldPresenceTest(t)
	record, _ := readWakeInputHoldPresenceFixture(t, h)
	if record.InputHold == "" {
		t.Fatal("test setup did not persist the input hold")
	}
	h.drain()
	h.scan(h.cfg)
	record, _ = readWakeInputHoldPresenceFixture(t, h)
	if record.InputHold != "" || record.InputHoldUntil != "" {
		t.Fatalf("drained mail left input hold %q until %q", record.InputHold, record.InputHoldUntil)
	}
}

// agent-message-queue-1l1c: a queued or system item runs the same submit hook
// as an owner's Enter, so a submit stamp newer than the last read never proves
// the editor is empty. A draft read before that delivery must hold the
// doorbell, not read as a clean submit that types into the draft.
func TestInputDecisionDraftBeforeNewerSubmitIsUnknown(t *testing.T) {
	base := time.Now()
	draftRead := base.Add(-2 * time.Second) // the owner read a draft into the editor
	queuedSubmit := base.Add(-time.Second)  // a queue/system delivery stamped later
	for _, tc := range []struct {
		name     string
		staleFor time.Duration
		want     wakeInputDecision
	}{
		{name: "within stale interval defers", staleFor: 30 * time.Second, want: inputUnknown},
		{name: "past stale interval still types as stale", staleFor: time.Second, want: inputStale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := base
			cfg := wakeConfig{
				injectMode: wakeInjectModeRaw,
				settings:   defaultWakeSettings(),
			}
			cfg.settings.inputGuard = true
			cfg.settings.inputStaleFor = tc.staleFor
			cfg.doorbellNow = func() time.Time { return now }
			cfg.inputGuard = &wakeInputGuard{
				installation: func() string { return inputGuardProper },
				submitTime:   func() time.Time { return queuedSubmit },
				sample: func() (ttyInputState, error) {
					return ttyInputState{hasLastRead: true, lastRead: draftRead}, nil
				},
			}
			// The guard is armed by the submit stamp; there is no own write.
			got := cfg.inputDecision(false, inputGuardProper)
			if got != tc.want {
				t.Fatalf("inputDecision = %q, want %q (a newer submit stamp must not read as a clean submit)", got, tc.want)
			}
		})
	}
}

// Review finding: a clock step back made a user's earlier read look clean and
// typed a doorbell into the draft (PR 3209 review).
func TestClockStepBackDoesNotTypeDoorbellIntoDraft(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	ownRead := h.now
	userRead := ownRead.Add(-3 * time.Second)
	h.now = ownRead.Add(time.Second)
	h.cfg.settings = defaultWakeSettings()
	h.cfg.settings.inputGuard = true
	h.cfg.inputGuard = &wakeInputGuard{
		lastOwnRead:  ownRead,
		installation: func() string { return inputGuardProper },
		submitTime:   func() time.Time { return time.Time{} },
		sample: func() (ttyInputState, error) {
			return ttyInputState{hasLastRead: true, lastRead: userRead}, nil
		},
	}
	h.send("pending", "normal")
	h.scan(h.cfg)
	if len(h.injected) != 0 {
		t.Fatalf("clock step back typed %q into the user's draft", h.injected)
	}
}

// Review finding: a future terminal read held an idle seat until the wall
// clock caught up instead of using input_stale_for (PR 3233 review).
func TestFutureReadReleasesFromFirstObservation(t *testing.T) {
	for _, tc := range []struct {
		name       string
		userBefore bool
		want       []time.Duration
	}{
		{name: "our read is last releases immediately", want: []time.Duration{0}},
		{name: "user read before the step releases after input stale time", userBefore: true, want: []time.Duration{0, 5 * time.Second, 15 * time.Second, 30 * time.Second}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newWakeHoldHarness(t, wakeHoldPolicy{})
			base := h.now
			ownRead := base.Add(time.Hour)
			lastRead := ownRead
			if tc.userBefore {
				lastRead = ownRead.Add(-time.Second)
			}
			h.cfg.settings = defaultWakeSettings()
			h.cfg.settings.inputGuard = true
			h.cfg.settings.inputStaleFor = 30 * time.Second
			h.cfg.inputGuard = &wakeInputGuard{
				lastOwnRead:  ownRead,
				installation: func() string { return inputGuardProper },
				submitTime:   func() time.Time { return time.Time{} },
				sample: func() (ttyInputState, error) {
					return ttyInputState{hasLastRead: true, lastRead: lastRead}, nil
				},
			}
			var writes []string
			h.cfg.terminalWrite = func(chunk string, before func() error) error {
				if err := before(); err != nil {
					return err
				}
				h.injected = append(h.injected, chunk)
				writes = append(writes, chunk)
				lastRead = h.now
				return nil
			}
			h.send("pending", "normal")
			attempts, rang := followDoorbell(h, base, 2*time.Hour)
			if !rang || !slices.Equal(attempts, tc.want) {
				t.Fatalf("doorbell attempts=%v, rang=%v; want %v", attempts, rang, tc.want)
			}
			enters := 0
			for _, write := range writes {
				if write == "\r" {
					enters++
				}
			}
			if enters != 1 {
				t.Fatalf("writes=%q, want exactly one Enter after the doorbell text", writes)
			}
		})
	}
}

// The observed release clock belongs to one future stamp only.
func TestFutureReadTimerResetsWithStampAndClock(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	base := h.now
	ownRead := base.Add(-2 * time.Second)
	lastRead := base.Add(time.Hour)
	h.cfg.settings = defaultWakeSettings()
	h.cfg.settings.inputGuard = true
	h.cfg.settings.inputStaleFor = 30 * time.Second
	h.cfg.inputGuard = &wakeInputGuard{
		lastOwnRead:  ownRead,
		installation: func() string { return inputGuardProper },
		submitTime:   func() time.Time { return time.Time{} },
		sample: func() (ttyInputState, error) {
			return ttyInputState{hasLastRead: true, lastRead: lastRead}, nil
		},
	}
	if got := h.cfg.inputDecision(false, inputGuardProper); got != inputUnknown || !h.cfg.inputGuard.futureSince.Equal(base) {
		t.Fatalf("first future read: decision=%q since=%s", got, h.cfg.inputGuard.futureSince)
	}
	h.now = base.Add(10 * time.Second)
	if got := h.cfg.inputDecision(false, inputGuardProper); got != inputUnknown || !h.cfg.inputGuard.futureSince.Equal(base) {
		t.Fatalf("unchanged future read: decision=%q since=%s", got, h.cfg.inputGuard.futureSince)
	}
	lastRead = base.Add(2 * time.Hour)
	if got := h.cfg.inputDecision(false, inputGuardProper); got != inputUnknown || !h.cfg.inputGuard.futureSince.Equal(h.now) {
		t.Fatalf("changed future read: decision=%q since=%s, want reset to %s", got, h.cfg.inputGuard.futureSince, h.now)
	}
	h.now = base.Add(20 * time.Second)
	lastRead = h.now.Add(-time.Second)
	if got := h.cfg.inputDecision(false, inputGuardProper); got != inputUnknown || !h.cfg.inputGuard.futureRead.IsZero() || !h.cfg.inputGuard.futureSince.IsZero() {
		t.Fatalf("past read: decision=%q futureRead=%s since=%s, want cleared", got, h.cfg.inputGuard.futureRead, h.cfg.inputGuard.futureSince)
	}
	lastRead = base.Add(2 * time.Hour)
	if got := h.cfg.inputDecision(false, inputGuardProper); got != inputUnknown || !h.cfg.inputGuard.futureSince.Equal(h.now) {
		t.Fatalf("new future occurrence: decision=%q since=%s, want %s", got, h.cfg.inputGuard.futureSince, h.now)
	}
	ownRead = base.Add(3 * time.Hour)
	h.cfg.inputGuard.lastOwnRead = ownRead
	lastRead = ownRead
	if got := h.cfg.inputDecision(false, inputGuardProper); got != inputCleanOwn || !h.cfg.inputGuard.futureRead.IsZero() || !h.cfg.inputGuard.futureSince.IsZero() {
		t.Fatalf("own future read: decision=%q futureRead=%s since=%s, want clean and cleared", got, h.cfg.inputGuard.futureRead, h.cfg.inputGuard.futureSince)
	}
}

// Queued terminal input blocks clean-own and future-read release decisions.
func TestQueuedBytesHoldDoorbellAndEnter(t *testing.T) {
	base := time.Unix(1_800_000_000, 0)
	for _, tc := range []struct {
		name                  string
		ownOffset, readOffset time.Duration
	}{
		{name: "own past read", ownOffset: -time.Second, readOffset: -time.Second},
		{name: "own future read", ownOffset: time.Hour, readOffset: time.Hour},
		{name: "user future read", ownOffset: time.Hour, readOffset: time.Hour - time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newWakeHoldHarness(t, wakeHoldPolicy{})
			h.now = base
			h.cfg.settings = defaultWakeSettings()
			h.cfg.settings.inputGuard = true
			h.cfg.settings.inputStaleFor = 30 * time.Second
			h.cfg.inputGuard = &wakeInputGuard{
				lastOwnRead:  base.Add(tc.ownOffset),
				installation: func() string { return inputGuardProper },
				submitTime:   func() time.Time { return time.Time{} },
				sample: func() (ttyInputState, error) {
					return ttyInputState{hasLastRead: true, lastRead: base.Add(tc.readOffset), pendingBytes: 3}, nil
				},
			}
			h.send("pending", "normal")
			attempts, rang := followDoorbell(h, base, 2*time.Hour)
			if rang {
				t.Errorf("queued input rang at %v, want no doorbell within 2h", attempts[len(attempts)-1])
			}

			h.injected = nil
			h.cfg.inputDelivery = wakeInputDeliveryState{
				phase: wakeInputPrimarySubmitPending, mode: wakeInjectModeRaw,
				payload: ": AMQ doorbell test", guardInput: true,
			}
			h.cfg.inputGuard.lastOwnRead = base.Add(tc.ownOffset)
			h.cfg.beginInputAttempt()
			accepted, err := resumeWakeInputDelivery(h.cfg)
			if accepted || !errors.Is(err, errWakeInputHeld) || len(h.injected) != 0 {
				t.Fatalf("retained Enter with queued bytes: accepted=%v err=%v writes=%q, want held", accepted, err, h.injected)
			}
		})
	}
}

// A future read stamp is valid evidence of a draft, so the full doorbell holds.
func TestFutureDraftReadDoesNotTypeDoorbell(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	ownRead := h.now.Add(-2 * time.Second)
	userRead := h.now.Add(2 * time.Second)
	h.cfg.settings = defaultWakeSettings()
	h.cfg.settings.inputGuard = true
	h.cfg.inputGuard = &wakeInputGuard{
		lastOwnRead:  ownRead,
		installation: func() string { return inputGuardProper },
		submitTime:   func() time.Time { return time.Time{} },
		sample: func() (ttyInputState, error) {
			return ttyInputState{hasLastRead: true, lastRead: userRead}, nil
		},
	}
	h.send("pending", "normal")
	h.scan(h.cfg)
	if len(h.injected) != 0 {
		t.Fatalf("future draft read typed %q into the draft", h.injected)
	}
}

// Review finding: a retained Enter could be sent after user input when a
// clock step back reordered its read timestamp (PR 3209 review).
func TestResumeWakeInputDeliveryClockStepHoldsEnter(t *testing.T) {
	base := time.Unix(1_800_000_000, 0)
	for _, tc := range []struct {
		name         string
		now, ownRead time.Time
		userRead     time.Time
	}{
		{
			name: "user key after clock step back",
			now:  base.Add(time.Second), ownRead: base,
			userRead: base.Add(-3 * time.Second),
		},
		{
			name: "draft read has future timestamp",
			now:  base, ownRead: base.Add(-2 * time.Second),
			userRead: base.Add(2 * time.Second),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newWakeHoldHarness(t, wakeHoldPolicy{})
			h.now = tc.now
			h.cfg.settings = defaultWakeSettings()
			h.cfg.settings.inputGuard = true
			h.cfg.inputGuard = &wakeInputGuard{
				lastOwnRead:  tc.ownRead,
				installation: func() string { return inputGuardProper },
				submitTime:   func() time.Time { return time.Time{} },
				sample: func() (ttyInputState, error) {
					return ttyInputState{hasLastRead: true, lastRead: tc.userRead}, nil
				},
			}
			h.cfg.inputDelivery = wakeInputDeliveryState{
				phase: wakeInputPrimarySubmitPending, mode: wakeInjectModeRaw,
				payload: ": AMQ doorbell test", guardInput: true,
			}
			h.cfg.beginInputAttempt()
			accepted, err := resumeWakeInputDelivery(h.cfg)
			if accepted || !errors.Is(err, errWakeInputHeld) || len(h.injected) != 0 {
				t.Fatalf("retained Enter: accepted=%v err=%v writes=%q, want held with no write", accepted, err, h.injected)
			}
		})
	}
}

// agent-message-queue-1l1c live check 2 (0.276.0): on a seat whose doorbell is
// the harness hook, the hook delivers the mail at the turn end or while idle,
// so the wake does not need to type over a half-typed line after input_stale_for.
// A hook seat waits at least five minutes before the stale release; a typed
// seat keeps the setting as the release time.
func TestInputDecisionHookChannelHoldsDraftFiveMinutes(t *testing.T) {
	base := time.Now()
	for _, tc := range []struct {
		name    string
		channel wakeChannel
		age     time.Duration
		want    wakeInputDecision
	}{
		{name: "hook, 1 minute old holds", channel: wakeChannelHook, age: time.Minute, want: inputUnknown},
		{name: "hook, past five minutes releases", channel: wakeChannelHook, age: 5*time.Minute + time.Second, want: inputStale},
		{name: "typed, 1 minute old releases", channel: wakeChannelTyped, age: time.Minute, want: inputStale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := base
			cfg := wakeConfig{
				injectMode:       wakeInjectModeRaw,
				settings:         defaultWakeSettings(),
				publishedChannel: tc.channel,
			}
			cfg.settings.inputGuard = true
			cfg.settings.inputStaleFor = 30 * time.Second
			cfg.doorbellNow = func() time.Time { return now }
			cfg.inputGuard = &wakeInputGuard{
				installation: func() string { return inputGuardProper },
				submitTime:   func() time.Time { return now.Add(-time.Second) },
				sample: func() (ttyInputState, error) {
					return ttyInputState{hasLastRead: true, lastRead: now.Add(-tc.age)}, nil
				},
			}
			got := cfg.inputDecision(false, inputGuardProper)
			if got != tc.want {
				t.Fatalf("inputDecision = %q, want %q (channel %q, draft %s old)", got, tc.want, tc.channel, tc.age)
			}
		})
	}
}

// Without a sensed key, a terminal read releases after input_stale_for.
func TestInputDecisionLikelyDraftRelease(t *testing.T) {
	base := time.Now()
	for _, tc := range []struct {
		name               string
		status             string
		staleFor           time.Duration
		readAge, submitAge time.Duration
		ownAge             time.Duration
		clockBack          time.Duration
		want               wakeInputDecision
	}{
		{name: "hooked read after submit without key releases at 30 seconds", status: inputGuardProper, staleFor: 30 * time.Second, readAge: 30 * time.Second, submitAge: 31 * time.Second, ownAge: 10 * time.Minute, want: inputStale},
		{name: "hooked read after submit releases at five minutes", status: inputGuardProper, staleFor: 30 * time.Second, readAge: 5 * time.Minute, submitAge: 5*time.Minute + time.Second, ownAge: 10 * time.Minute, want: inputStale},
		{name: "ten minute setting holds a likely draft at five minutes", status: inputGuardProper, staleFor: 10 * time.Minute, readAge: 5 * time.Minute, submitAge: 5*time.Minute + time.Second, ownAge: 20 * time.Minute, want: inputUnknown},
		{name: "ten minute setting releases a likely draft at ten minutes", status: inputGuardProper, staleFor: 10 * time.Minute, readAge: 10 * time.Minute, submitAge: 10*time.Minute + time.Second, ownAge: 20 * time.Minute, want: inputStale},
		{name: "hooked read at submit keeps 30 second release", status: inputGuardProper, staleFor: 30 * time.Second, readAge: 30 * time.Second, submitAge: 30 * time.Second, ownAge: 10 * time.Minute, want: inputStale},
		{name: "hooked read before submit keeps 30 second release", status: inputGuardProper, staleFor: 30 * time.Second, readAge: 30 * time.Second, submitAge: 29 * time.Second, ownAge: 10 * time.Minute, want: inputStale},
		{name: "plain non-own read releases at 30 seconds", status: inputGuardPlain, staleFor: 30 * time.Second, readAge: 30 * time.Second, ownAge: 10 * time.Minute, want: inputStale},
		{name: "plain non-own read releases at five minutes", status: inputGuardPlain, staleFor: 30 * time.Second, readAge: 5 * time.Minute, ownAge: 10 * time.Minute, want: inputStale},
		{name: "hooked zero stale time never releases", status: inputGuardProper, readAge: 24 * time.Hour, submitAge: 24*time.Hour + time.Second, ownAge: 48 * time.Hour, want: inputUnknown},
		{name: "plain zero stale time never releases", status: inputGuardPlain, readAge: 24 * time.Hour, ownAge: 48 * time.Hour, want: inputUnknown},
		{name: "own read after submit releases immediately", status: inputGuardProper, staleFor: 30 * time.Second, readAge: 30 * time.Second, submitAge: 31 * time.Second, ownAge: 30 * time.Second, want: inputCleanOwn},
		// Review finding: a clock step back made a pre-submit read look like a post-submit read.
		{name: "clock step after submit keeps the 30 second read release", status: inputGuardProper, staleFor: 30 * time.Second, readAge: time.Minute, ownAge: 10 * time.Minute, clockBack: 10 * time.Second, want: inputStale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := base
			submitAt := now.Add(-tc.submitAge)
			lastRead := now.Add(-tc.readAge)
			cfg := wakeConfig{injectMode: wakeInjectModeRaw, settings: defaultWakeSettings()}
			cfg.settings.inputGuard = true
			cfg.settings.inputStaleFor = tc.staleFor
			cfg.doorbellNow = func() time.Time { return now }
			cfg.inputGuard = &wakeInputGuard{
				lastOwnRead:  now.Add(-tc.ownAge),
				installation: func() string { return tc.status },
				submitTime:   func() time.Time { return submitAt },
				sample: func() (ttyInputState, error) {
					return ttyInputState{hasLastRead: true, lastRead: lastRead}, nil
				},
			}
			if tc.clockBack > 0 {
				if !cfg.observeSubmit(tc.status) {
					t.Fatal("submit did not arm the guard before the clock step")
				}
				now = now.Add(-tc.clockBack)
			}
			if got := cfg.inputDecision(false, tc.status); got != tc.want {
				t.Fatalf("inputDecision = %q, want %q", got, tc.want)
			}
		})
	}
}

// The input-guard brief for sy9c could not distinguish a held pass from a typed doorbell.
func TestDoorbellResultsRecordGuardHoldAndStaleRelease(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	submittedAt := h.now.Add(-2 * time.Second)
	lastRead := h.now.Add(-time.Second)
	h.cfg.settings = defaultWakeSettings()
	h.cfg.settings.inputGuard = true
	h.cfg.inputGuard = &wakeInputGuard{
		installation: func() string { return "proper (claude)" },
		submitTime:   func() time.Time { return submittedAt },
		// The terminal's original read timestamp is fixed. The submit happened
		// earlier still, so the held pass does not classify it as a clean submit.
		sample: func() (ttyInputState, error) {
			return ttyInputState{hasLastRead: true, lastRead: lastRead}, nil
		},
	}
	if !h.cfg.hasCurrentSubmit() {
		t.Fatal("submission did not arm the deterministic input sample")
	}
	h.send("pending", "normal")
	h.scan(h.cfg)
	h.advance(hookStaleReleaseTime)
	h.scan(h.cfg)

	attempts := listNotificationAttemptsForTest(t, h.root, "pending")
	if len(attempts) != 2 {
		t.Fatalf("got %d attempts, want the hold and release", len(attempts))
	}
	for i, decision := range []string{"unknown", "stale"} {
		result := attempts[i].Result
		if result == nil || result.Outcome != "written" || result.InputGuard != "proper (claude)" || result.InputDecision != decision {
			t.Fatalf("pass %d result = %+v, want written with proper (claude) and %s", i+1, result, decision)
		}
	}
}

// heldByReadsHarness is a guarded seat with a 30 s stale time whose
// terminal is read at t0 plus each offset in reads, where t0 is the start.
func heldByReadsHarness(t *testing.T, reads func(since time.Duration) time.Duration) (h *wakeHoldHarness, t0 time.Time) {
	t.Helper()
	h = newWakeHoldHarness(t, wakeHoldPolicy{})
	t0 = h.now
	submittedAt := t0.Add(-2 * time.Second)
	h.cfg.settings = defaultWakeSettings()
	h.cfg.settings.inputGuard = true
	h.cfg.settings.inputStaleFor = 30 * time.Second
	h.cfg.inputGuard = &wakeInputGuard{
		installation: func() string { return inputGuardProper },
		submitTime:   func() time.Time { return submittedAt },
		sample: func() (ttyInputState, error) {
			return ttyInputState{hasLastRead: true, lastRead: t0.Add(reads(h.now.Sub(t0)))}, nil
		},
	}
	if !h.cfg.hasCurrentSubmit() {
		t.Fatal("submission did not arm the input sample")
	}
	return h, t0
}

// followDoorbell scans at each doorbell deadline until a doorbell is typed
// or the time passes until, and returns the attempt times since t0.
// heldByDraftKeysHarness adds the key arrivals that make each advancing
// read a draft. Other terminal reports keep the ordinary read release.
func heldByDraftKeysHarness(t *testing.T, reads func(since time.Duration) time.Duration) (h *wakeHoldHarness, t0 time.Time) {
	t.Helper()
	h, t0 = heldByReadsHarness(t, reads)
	h.cfg.inputGuard.draftSensorRunning.Store(true)
	submittedAt := t0.Add(-2 * time.Second)
	var lastOffset time.Duration
	var haveKey bool
	sample := h.cfg.inputGuard.sample
	h.cfg.inputGuard.sample = func() (ttyInputState, error) {
		offset := reads(h.now.Sub(t0))
		keyAt := t0.Add(offset)
		if keyAt.After(submittedAt) && (!haveKey || offset != lastOffset) {
			h.cfg.inputGuard.lastKeyAt.Store(keyAt.UnixNano())
			lastOffset, haveKey = offset, true
		}
		return sample()
	}
	return h, t0
}

func followDoorbell(h *wakeHoldHarness, t0 time.Time, until time.Duration) (attempts []time.Duration, rang bool) {
	h.t.Helper()
	for h.now.Sub(t0) <= until {
		attempts = append(attempts, h.now.Sub(t0))
		h.scan(h.cfg)
		if h.rings() > 0 {
			return attempts, true
		}
		next := h.deadline()
		if !next.After(h.now) {
			h.t.Fatalf("the attempt after %v is not later (attempts at %v)", h.now.Sub(t0), attempts)
		}
		h.now = next
	}
	return attempts, false
}

// A read that is not typing, such as the focus report of a terminal tab
// switch, held the doorbell until the next doubled step of the retry ladder:
// 35 s after one read with a 30 s stale time, and up to 80 s late after a
// later read. The held doorbell now retries when the last read turns stale.
func TestHeldDoorbellRetriesWhenTheReadTurnsStale(t *testing.T) {
	for _, test := range []struct {
		name    string
		reads   []time.Duration
		ownRead bool
		want    []time.Duration
	}{
		{name: "a later read after the submit and own read", reads: []time.Duration{0, 20 * time.Second}, want: []time.Duration{0, 5 * time.Second, 15 * time.Second, 35 * time.Second, 75 * time.Second, 155 * time.Second, 275 * time.Second, 5*time.Minute + 20*time.Second}},
		{name: "the wake own read", reads: []time.Duration{0}, ownRead: true, want: []time.Duration{0}},
	} {
		t.Run(test.name, func(t *testing.T) {
			h, t0 := heldByDraftKeysHarness(t, func(since time.Duration) time.Duration {
				last := time.Duration(0)
				for _, read := range test.reads {
					if read <= since {
						last = read
					}
				}
				return last
			})
			h.cfg.inputGuard.lastOwnRead = t0.Add(-time.Minute)
			if test.ownRead {
				h.cfg.inputGuard.lastOwnRead = t0
			}
			h.send("pending", "normal")
			attempts, rang := followDoorbell(h, t0, 6*time.Minute)
			if !rang || !slices.Equal(attempts, test.want) {
				t.Fatalf("attempts at %v, rang %t; want %v and the doorbell typed at the last", attempts, rang, test.want)
			}
		})
	}
}

// Real typing still defers the doorbell: the terminal is read every second
// for three minutes, then not at all. Through the real input decision and
// retry schedule, no try types while the reads come, and the doorbell is
// typed only when the reads have stopped for the likely-draft time (5m), at
// most one first retry step (5 s) later.
func TestRealTypingDefersTheDoorbellUntilReadsStopForTheStaleTime(t *testing.T) {
	stop := 3 * time.Minute
	h, t0 := heldByDraftKeysHarness(t, func(since time.Duration) time.Duration { return min(since-time.Second, stop) })
	h.send("pending", "normal")
	attempts, rang := followDoorbell(h, t0, 10*time.Minute)
	stale := stop + hookStaleReleaseTime
	if typed := attempts[len(attempts)-1]; !rang || typed < stale || typed > stale+wakeDoorbellRetryBase {
		t.Fatalf("attempts at %v, rang %t; want the doorbell typed from %v, when the reads have stopped for the stale time, to 5 s later", attempts, rang, stale)
	}
	if held := attempts[:len(attempts)-1]; len(held) < 5 || held[len(held)-1] >= stale {
		t.Fatalf("held attempts at %v; want several while the reads come and none at or after %v", held, stale)
	}
}

// A hook-doorbell seat releases a held doorbell after 5 minutes, also when
// input_stale_for is shorter. The early retry uses that release time: one
// read at 0 s keeps the retry ladder, and the doorbell is typed at 5 min,
// not at the ladder step after it (6 min 35 s).
func TestHookSeatRetriesAtItsFiveMinuteReleaseTime(t *testing.T) {
	h, t0 := heldByDraftKeysHarness(t, func(time.Duration) time.Duration { return 0 })
	h.cfg.publishedChannel = wakeChannelHook
	h.send("pending", "normal")
	attempts, rang := followDoorbell(h, t0, 10*time.Minute)
	want := []time.Duration{0, 5 * time.Second, 15 * time.Second, 35 * time.Second, 75 * time.Second, 155 * time.Second, 275 * time.Second, hookStaleReleaseTime}
	if !rang || !slices.Equal(attempts, want) {
		t.Fatalf("attempts at %v, rang %t; want %v and the doorbell typed at the last", attempts, rang, want)
	}
}

// A try held by queued unread bytes is not held by a read, so it keeps the
// retry ladder. The stale time of the read that held the try before must
// not carry over: in the past by then, it would make every try due at once.
func TestQueuedBytesAfterAReadHoldKeepTheRetryLadder(t *testing.T) {
	h, t0 := heldByReadsHarness(t, func(time.Duration) time.Duration { return 0 })
	h.cfg.inputGuard.submitTime = func() time.Time { return t0 }
	sample := h.cfg.inputGuard.sample
	h.cfg.inputGuard.sample = func() (ttyInputState, error) {
		state, err := sample()
		if h.now.Sub(t0) >= 30*time.Second {
			state.pendingBytes = 3 // unread bytes wait in the terminal
		}
		return state, err
	}
	h.send("pending", "normal")
	attempts, rang := followDoorbell(h, t0, 3*time.Minute)
	if want := []time.Duration{0, 5 * time.Second, 15 * time.Second, 30 * time.Second, 70 * time.Second, 150 * time.Second}; rang || !slices.Equal(attempts, want) {
		t.Fatalf("attempts at %v, rang %t; want %v and nothing typed", attempts, rang, want)
	}
}

// With a short release time, the early retry still waits at least the
// first retry step: a read every half second for a minute, with
// input_stale_for 2 s, gives one held try every 5 s, not one per read.
// Each try writes an attempt record.
func TestShortStaleTimeRetriesAtMostEveryFiveSeconds(t *testing.T) {
	h, t0 := heldByReadsHarness(t, func(since time.Duration) time.Duration { return since.Truncate(500 * time.Millisecond) })
	h.cfg.inputGuard.submitTime = func() time.Time { return h.now }
	h.cfg.settings.inputStaleFor = 2 * time.Second
	h.send("pending", "normal")
	attempts, rang := followDoorbell(h, t0, time.Minute)
	if rang || len(attempts) != 13 {
		t.Fatalf("a minute of typing: %d tries at %v, rang %t; want 13, one every 5 s, and nothing typed", len(attempts), attempts, rang)
	}
	for i := 1; i < len(attempts); i++ {
		if attempts[i]-attempts[i-1] < wakeDoorbellRetryBase {
			t.Fatalf("tries at %v: two come less than 5 s apart", attempts)
		}
	}
}

// ownWritesRead makes the reader take each wake write at once: the
// terminal's read time becomes the write's time, and own holds its offset
// since t0.
func ownWritesRead(h *wakeHoldHarness, t0 *time.Time, own *time.Duration) {
	h.cfg.terminalWrite = checkedTerminalWriter(func(text string) error {
		h.injected = append(h.injected, text)
		*own = h.now.Sub(*t0)
		return nil
	})
}

// noBareEnter fails when an Enter is written with no doorbell text since
// the Enter before it.
func noBareEnter(t *testing.T, writes []string) {
	t.Helper()
	text := false
	for _, write := range writes {
		switch {
		case write == "\r" && !text:
			t.Fatalf("a bare Enter was written: %q", writes)
		case write == "\r":
			text = false
		case strings.Contains(write, coopWakeDoorbell):
			text = true
		}
	}
}

// With a usable terminal sample, the guard never releases a held bare
// Enter on a timer, also when a held doorbell retries at the time a read
// turns stale. Here the doorbell was typed, the mail stays unread, and an
// owner read comes 25 s later. The reminder that retries when that read
// turns stale is the full doorbell: its text and the Enter, never the Enter
// alone. (A seat whose sample fails keeps the plain wake's Enter.)
func TestReminderAtTheStaleTimeIsTheFullDoorbellWithAUsableSample(t *testing.T) {
	var t0 time.Time
	own, ownerRead := -time.Minute, 25*time.Second
	h, t0 := heldByDraftKeysHarness(t, func(since time.Duration) time.Duration {
		if since >= ownerRead {
			return max(own, ownerRead)
		}
		return own
	})
	ownWritesRead(h, &t0, &own)
	h.send("pending", "normal")
	h.scan(h.cfg)
	noBareEnter(t, h.injected)
	if h.rings() != 1 {
		t.Fatal("the first doorbell was not typed")
	}
	var attempts []time.Duration
	for len(h.injected) == 0 && h.now.Sub(t0) < 6*time.Minute {
		h.now = h.deadline()
		attempts = append(attempts, h.now.Sub(t0))
		h.scan(h.cfg)
	}
	noBareEnter(t, h.injected)
	stale := ownerRead + hookStaleReleaseTime
	if attempts[len(attempts)-1] != stale || h.rings() != 1 {
		t.Fatalf("reminder attempts at %v; want the full doorbell at %v, when the owner read turns stale", attempts, stale)
	}
}

// Review of PR 3233: after the clock was set back 1 h, the reminder came
// 1 h late, because its wait ran from the wake's own read stamp. A step back
// is a stamp that is 1 h ahead of the clock: the wake's timers do not move.
func TestReminderKeepsItsTimeWhenTheClockIsSetBack(t *testing.T) {
	own := -time.Minute
	h, t0 := heldByReadsHarness(t, func(time.Duration) time.Duration { return own })
	ownWritesRead(h, &t0, &own)
	h.send("pending", "normal")
	h.scan(h.cfg)
	if h.rings() != 1 {
		t.Fatal("the first doorbell was not typed")
	}
	h.injected = nil
	own += time.Hour
	h.cfg.inputGuard.lastOwnRead = h.cfg.inputGuard.lastOwnRead.Add(time.Hour)
	h.now = h.deadline()
	seen := h.now
	attempts, rang := followDoorbell(h, seen, 2*time.Hour)
	if got := attempts[len(attempts)-1]; !rang || got != h.cfg.settings.inputStaleFor {
		t.Fatalf("reminder rang=%t %v after the wake first saw the step, want %v", rang, got, h.cfg.settings.inputStaleFor)
	}
	noBareEnter(t, h.injected)
}

func TestClaudePasteSubmitStaysPlain(t *testing.T) {
	// agent-message-queue-nkky review: only Cursor gained paste-mode submit
	// support. Keep the established raw-only Claude Code contract explicit.
	h, _, _ := doorbellOnPrivateTTY(t, true, wakeInjectModePaste, true, "claude")
	if got := h.cfg.inputGuard.status(h.cfg.settings); got != inputGuardPlain || h.cfg.hasCurrentSubmit() {
		t.Fatalf("Claude paste installation = %q, submit fact = %t; want plain and false", got, h.cfg.hasCurrentSubmit())
	}
}

func TestWakeCursorSubmitFactTypesAfterStaleAndHoldsDraft(t *testing.T) {
	// agent-message-queue-nkky: Cursor's beforeSubmitPrompt arrives with
	// conversation_id, in the paste-mode seat, and provides the same submit
	// fact the already covered raw Claude Code hook does. The stamp only arms
	// the guard: it no longer proves an empty editor, so the doorbell types
	// after the stale interval, not promptly.
	h, read, waits := doorbellOnPrivateTTY(t, true, wakeInjectModePaste, true, "cursor")
	if got := h.cfg.inputGuard.status(h.cfg.settings); got != properInputGuard("cursor") {
		t.Fatalf("Cursor installation status = %q, want proper (cursor)", got)
	}
	h.send("pending", "normal")
	h.scan(h.cfg)
	if len(h.injected) != 0 {
		t.Fatalf("typed %q on a Cursor submit stamp alone before the stale interval", h.injected)
	}
	h.advance(30 * time.Second)
	h.scan(h.cfg)
	if !slices.Equal(h.injected, []string{coopWakeDoorbell, "\r"}) || *waits != 0 {
		t.Fatalf("after the stale interval: wrote %q with %d quiet waits", h.injected, *waits)
	}
	h.cfg.inputDelivery.reset()
	h.injected = nil
	readKeysForTest(read, "partial draft")
	h.send("draft-pending", "normal")
	h.scan(h.cfg)
	if len(h.injected) != 0 {
		t.Fatalf("typed %q after text was entered since the Cursor submit", h.injected)
	}
}

// agent-message-queue-fsmt: an unchanged cohort sent bare Enter into a draft edited after the first ring.
func TestNotifyNewMessagesReminderAfterInputSincePresentation(t *testing.T) {
	// The first ring now needs an own write, not a submit stamp, so use the
	// plain guard: its first delivery goes through the quiet window and records
	// an own write without advancing the fake clock past the real read time.
	h, read, _ := guardedClaudeDoorbellMode(t, false, wakeInjectModeRaw)
	h.send("pending", "normal")
	h.scan(h.cfg)
	if !slices.Equal(h.injected, []string{coopWakeDoorbell, "\r"}) {
		t.Fatalf("initial ring = %q", h.injected)
	}
	h.injected = nil
	readKeysForTest(read, "draft")
	// A draft edited after the first ring holds the reminder at the retry
	// deadline; it releases only once the draft is stale.
	h.now = h.deadline()
	h.scan(h.cfg)
	if len(h.injected) != 0 {
		t.Fatalf("reminder wrote %q into the edited prompt", h.injected)
	}
	h.advance(30 * time.Second)
	h.scan(h.cfg)
	if !slices.Equal(h.injected, []string{coopWakeDoorbell, "\r"}) {
		t.Fatalf("stale reminder = %q, want full doorbell", h.injected)
	}
}

func TestWakeTypesCleanAndStaleDoorbells(t *testing.T) {
	for _, stale := range []bool{false, true} {
		t.Run(fmt.Sprintf("stale=%t", stale), func(t *testing.T) {
			h, read, waits := guardedClaudeDoorbell(t)
			releaseAfter := 30 * time.Second
			if stale {
				readKeysForTest(read, "draft")
				submittedAt := time.Now().Add(-10 * time.Second)
				h.cfg.inputGuard.lastSubmit = submittedAt
				h.cfg.inputGuard.submitTime = func() time.Time { return submittedAt }
				h.cfg.inputGuard.lastKeyAt.Store(time.Now().UnixNano())
				h.advance(30 * time.Second)
				releaseAfter = hookStaleReleaseTime
			}
			h.send("pending", "normal")
			// A submit stamp alone no longer proves an empty editor. A read
			// after that stamp waits five minutes even after 30 seconds.
			h.scan(h.cfg)
			if len(h.injected) != 0 {
				t.Fatalf("typed %q before the release time", h.injected)
			}
			h.advance(releaseAfter)
			h.scan(h.cfg)
			if !slices.Equal(h.injected, []string{coopWakeDoorbell, "\r"}) || *waits != 0 {
				t.Fatalf("wrote %q with %d quiet waits", h.injected, *waits)
			}
		})
	}
}

// agent-message-queue-fsmt: a plain seat sent bare Enter into a draft after its own ring.
func TestPlainDoorbellReminderAfterInputIsNotBareEnter(t *testing.T) {
	h, read, _ := guardedClaudeDoorbellMode(t, false, wakeInjectModeRaw)
	h.send("pending", "normal")
	h.scan(h.cfg)
	if !slices.Equal(h.injected, []string{coopWakeDoorbell, "\r"}) {
		t.Fatalf("initial ring = %q", h.injected)
	}
	h.injected = nil
	readKeysForTest(read, "draft")
	h.now = h.deadline()
	h.scan(h.cfg)
	if len(h.injected) != 0 {
		t.Fatalf("input was read: reminder wrote %q", h.injected)
	}
	h.advance(30 * time.Second)
	h.scan(h.cfg)
	if !slices.Equal(h.injected, []string{coopWakeDoorbell, "\r"}) {
		t.Fatalf("stale reminder = %q, want full doorbell", h.injected)
	}
}

func TestPlainDoorbellNeedsNoQuietWaitAfterOwnWrite(t *testing.T) {
	for _, mode := range []string{wakeInjectModeRaw, wakeInjectModePaste} {
		t.Run(mode, func(t *testing.T) {
			h, _, waits := guardedClaudeDoorbellMode(t, false, mode)
			if mode == wakeInjectModeRaw {
				// agent-message-queue-fsmt live run on v0.159.0: the reader marked
				// its read after the wake's first empty-queue sample.
				firstEmpty := h.now.Add(-time.Second)
				readAt := firstEmpty
				h.cfg.inputGuard.sample = func() (ttyInputState, error) {
					sample := ttyInputState{hasLastRead: true, lastRead: readAt}
					if len(h.injected) == 2 { // the initial doorbell's Enter
						readAt = firstEmpty.Add(142 * time.Microsecond)
					}
					return sample, nil
				}
			}
			h.send("pending", "normal")
			h.scan(h.cfg)
			h.send("second", "normal")
			h.injected = nil
			*waits = 0
			h.now = h.deadline()
			h.scan(h.cfg)
			want := []string{coopWakeDoorbell, "\r"}
			if !slices.Equal(h.injected, want) || *waits != 0 {
				t.Fatalf("second ring = %q with %d quiet waits, want %q and none", h.injected, *waits, want)
			}
		})
	}
}

// agent-message-queue-fsmt live run on v0.159.0: a held Enter was sent when
// the input became stale and submitted the user's draft alone.
func TestStaleInputAfterDoorbellTextRetriesWithFullDoorbell(t *testing.T) {
	h, read, _ := guardedClaudeDoorbell(t)
	rawInjectSleep = func(delay time.Duration) {
		if delay == rawInjectSettleDelay {
			readKeysForTest(read, "draft")
			rawInjectSleep = func(time.Duration) {}
		}
	}
	h.send("pending", "normal")
	// A submit stamp alone no longer types promptly; advance past the stale
	// interval so the doorbell types, and the settle-interval draft still
	// holds its Enter.
	h.advance(h.cfg.settings.inputStaleFor + time.Second)
	h.scan(h.cfg)
	if !slices.Equal(h.injected, []string{coopWakeDoorbell}) {
		t.Fatalf("input before the draft aged = %q", h.injected)
	}
	h.injected = nil
	h.advance(hookStaleReleaseTime + time.Second)
	h.scan(h.cfg)
	if !slices.Equal(h.injected, []string{coopWakeDoorbell, "\r"}) {
		t.Fatalf("input after the draft aged = %q, want the full doorbell and submit", h.injected)
	}
}

// agent-message-queue-fsmt review: a seat whose terminal cannot be sampled
// has no fact about its input, so the Enter of its doorbell is still sent.
func TestDoorbellSubmitsWhenTheTerminalCannotBeSampled(t *testing.T) {
	h, _, _ := guardedClaudeDoorbellMode(t, false, wakeInjectModeRaw)
	h.cfg.inputGuard.sample = func() (ttyInputState, error) { return ttyInputState{}, os.ErrInvalid }
	h.send("pending", "normal")
	h.scan(h.cfg)
	if !slices.Equal(h.injected, []string{coopWakeDoorbell, "\r", "\r"}) {
		t.Fatalf("wrote %q, want the doorbell and its Enter", h.injected)
	}
}

// With a real submit hook, an unreadable sample keeps the plain quiet-wait path.
func TestHookedDoorbellSubmitsWhenTheTerminalCannotBeSampled(t *testing.T) {
	h, _, quietWaits := guardedClaudeDoorbell(t)
	h.cfg.inputGuard.sample = func() (ttyInputState, error) { return ttyInputState{}, os.ErrInvalid }
	h.send("pending", "normal")
	h.scan(h.cfg)
	if !reflect.DeepEqual(h.injected, []string{coopWakeDoorbell, "\r", "\r"}) || *quietWaits == 0 {
		t.Fatalf("wrote %q with %d quiet waits, want the plain doorbell after a quiet wait", h.injected, *quietWaits)
	}
}

// With the input guard off, which is the default, the wake keeps its earlier
// behavior: a reminder for an unread cohort is a bare Enter.
func TestInputGuardOffKeepsTheEarlierReminder(t *testing.T) {
	h, read, _ := doorbellOnPrivateTTY(t, false, wakeInjectModeRaw, false)
	h.send("pending", "normal")
	h.scan(h.cfg)
	read("xyz")
	h.injected = nil
	h.now = h.deadline()
	h.scan(h.cfg)
	if !slices.Equal(h.injected, []string{"\r", "\r"}) {
		t.Fatalf("reminder with the guard off wrote %q, want the earlier bare Enter", h.injected)
	}
}

// agent-message-queue-fsmt review: with a paste still queued in the terminal,
// the wake sent its Enter anyway.
func TestQueuedPasteHoldsTheEnter(t *testing.T) {
	h, _, _ := guardedClaudeDoorbellMode(t, false, wakeInjectModePaste)
	h.cfg.inputGuard.sample = func() (ttyInputState, error) {
		return ttyInputState{pendingBytes: 1, hasLastRead: true, lastRead: h.now.Add(-time.Minute)}, nil
	}
	h.send("pending", "normal")
	h.scan(h.cfg)
	if !slices.Equal(h.injected, []string{coopWakeDoorbell}) {
		t.Fatalf("wrote %q, want the doorbell text and no Enter", h.injected)
	}
}

// agent-message-queue-h7o7, real-pty runs: keys read 0.4 to 1.3 ms after the
// wake's Enter count as the wake's own write. The rescue Enter 150 ms later
// submitted them alone, and without it the bare reminder did 5 s later.
func TestKeysReadInsideTheSettleIntervalAreNotSubmittedAlone(t *testing.T) {
	h, read, _ := guardedClaudeDoorbellMode(t, false, wakeInjectModeRaw)
	settle := rawInjectSleep
	typed := false
	rawInjectSleep = func(delay time.Duration) {
		// The person's keys are read inside the settle interval after the
		// Enter, so the wake's own read time covers them (1.3 ms in the run).
		if delay == rawInjectDrainPollInterval && len(h.injected) == 2 && !typed {
			typed = true
			read("xyz")
		}
	}
	t.Cleanup(func() { rawInjectSleep = settle })
	h.send("pending", "normal")
	h.scan(h.cfg)
	if !slices.Equal(h.injected, []string{coopWakeDoorbell, "\r"}) {
		t.Fatalf("wrote %q, want the doorbell and one Enter", h.injected)
	}
	h.injected = nil
	h.now = h.deadline()
	h.scan(h.cfg)
	if len(h.injected) != 0 {
		t.Fatalf("reminder for the unread mail wrote %q, want nothing before the stale time", h.injected)
	}
	h.advance(h.cfg.settings.inputStaleFor)
	h.scan(h.cfg)
	if !slices.Equal(h.injected, []string{coopWakeDoorbell, "\r"}) {
		t.Fatalf("after the stale time wrote %q, want the full doorbell", h.injected)
	}
	// Review of agent-message-queue-h7o7: a busy agent got each further
	// reminder as one more message.
	h.injected = nil
	h.advance(10 * h.cfg.settings.inputStaleFor)
	h.scan(h.cfg)
	if len(h.injected) != 0 {
		t.Fatalf("a second reminder wrote %q, want one reminder for a cohort", h.injected)
	}
}

// Review of agent-message-queue-h7o7: a held reminder kept the deadline of
// the input_stale_for value it started with.
func TestHeldReminderFollowsAChangedStaleTime(t *testing.T) {
	h, _, _ := guardedClaudeDoorbellMode(t, false, wakeInjectModeRaw)
	h.send("pending", "normal")
	h.scan(h.cfg)
	h.injected = nil
	h.now = h.deadline()
	h.scan(h.cfg)
	if len(h.injected) != 0 {
		t.Fatalf("reminder inside the stale time wrote %q", h.injected)
	}
	h.cfg.settings.inputStaleFor = time.Second
	h.advance(6 * time.Second)
	h.scan(h.cfg)
	if !slices.Equal(h.injected, []string{coopWakeDoorbell, "\r"}) {
		t.Fatalf("after the stale time became 1s wrote %q, want the full doorbell", h.injected)
	}
}

// Review finding: the editor can mark its read after the input queue empties;
// wait one poll before the final sample (PR 3209 review).
func TestGuardOffFullDoorbellReadFact(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		laterKey   bool
	}{
		{name: "no later key", want: "clean_own"},
		{name: "one later key", want: "changed", laterKey: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newWakeHoldHarness(t, wakeHoldPolicy{})
			plainCalls, samples := 0, 0
			stubRawInputDrained(t, func(time.Duration, time.Duration) (time.Duration, bool, error) {
				plainCalls++
				return 0, true, nil
			})
			var slept []time.Duration
			lastRead := h.now.Add(-time.Minute)
			markedRead := time.Time{}
			oldSleep := rawInjectSleep
			rawInjectSleep = func(delay time.Duration) {
				slept = append(slept, delay)
				h.now = h.now.Add(delay)
			}
			t.Cleanup(func() { rawInjectSleep = oldSleep })
			h.cfg.inputGuard = &wakeInputGuard{sample: func() (ttyInputState, error) {
				samples++
				if !markedRead.IsZero() && !markedRead.After(h.now) {
					lastRead = markedRead
				}
				return ttyInputState{hasLastRead: true, lastRead: lastRead}, nil
			}}
			h.cfg.terminalWrite = func(chunk string, before func() error) error {
				if err := before(); err != nil {
					return err
				}
				h.injected = append(h.injected, chunk)
				// The input queue is empty now; the editor marks its read 5 ms later.
				markedRead = h.now.Add(5 * time.Millisecond)
				return nil
			}
			h.cfg.beginInputAttempt()
			accepted, err := injectTerminalNotification(h.cfg, wakeInjectModeRaw, ": AMQ doorbell test", false, true)
			if !accepted || err != nil {
				t.Fatalf("delivery: accepted=%v err=%v writes=%q", accepted, err, h.injected)
			}
			if samples != 1 {
				t.Fatalf("samples after complete delivery=%d, want one final sample", samples)
			}
			// Let the final write's delayed read become visible to the health check.
			h.now = h.now.Add(5 * time.Millisecond)
			if tc.laterKey {
				h.now = h.now.Add(time.Millisecond)
				markedRead = h.now
			}
			if got := h.cfg.inputReadFact(); got != tc.want {
				t.Fatalf("fact=%q, want %q; writes=%q ownRead=%s lastRead=%s", got, tc.want, h.injected, h.cfg.inputGuard.factOwnRead, lastRead)
			}
			if plainCalls == 0 || !reflect.DeepEqual(slept, []time.Duration{rawInjectSettleDelay, rawInjectSettleDelay, rawInjectDrainPollInterval}) {
				t.Fatalf("plain drains=%d sleeps=%v, want two settle waits and one final read wait", plainCalls, slept)
			}
		})
	}
}

// Review finding: health sampling must not add another drain wait or sleep.
func TestInputReadFactPendingNeedsNoSleep(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	lastRead := h.now.Add(-time.Second)
	samples := 0
	h.cfg.inputGuard = &wakeInputGuard{factOwnRead: lastRead, sample: func() (ttyInputState, error) {
		samples++
		return ttyInputState{hasLastRead: true, lastRead: lastRead, pendingBytes: 1}, nil
	}}
	slept := stubRawInjectSleep(t)
	if got := h.cfg.inputReadFact(); got != "changed" || samples != 1 || len(*slept) != 0 {
		t.Fatalf("fact=%q samples=%d sleeps=%v", got, samples, *slept)
	}
}

// Review finding: a resumed delivery that wrote no primary Enter recorded a
// user's draft as AMQ's own read (PR 3209 review).
func TestNotifyNewMessagesResumedRescueDoesNotSampleDraft(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	lastRead := h.now.Add(-time.Minute)
	h.cfg.inputGuard = &wakeInputGuard{sample: func() (ttyInputState, error) {
		return ttyInputState{hasLastRead: true, lastRead: lastRead}, nil
	}}
	h.cfg.terminalWrite = func(chunk string, before func() error) error {
		if err := before(); err != nil {
			return err
		}
		h.injected = append(h.injected, chunk)
		return nil
	}
	drains := 0
	stubRawInputDrained(t, func(time.Duration, time.Duration) (time.Duration, bool, error) {
		drains++
		return 0, drains != 3, nil // retain the rescue Enter after its write
	})
	h.send("first", "normal")
	h.scan(h.cfg)
	if h.cfg.inputDelivery.phase != wakeInputRawRescueQueued {
		t.Fatalf("delivery phase=%v, want rescue queued", h.cfg.inputDelivery.phase)
	}
	if got := h.cfg.inputReadFact(); got != "unknown" {
		t.Fatalf("pending delivery fact=%q, want unknown", got)
	}

	// The harness reads the retained Enter, then the user reads in a draft.
	h.now = h.now.Add(time.Second)
	lastRead = h.now
	h.send("second", "normal")
	h.now = h.deadline()
	lastRead = h.now
	h.scan(h.cfg)
	if got := h.cfg.inputReadFact(); got != "unknown" {
		t.Fatalf("resumed empty delivery fact=%q, want unknown; writes=%q", got, h.injected)
	}
}

// Review finding: a clock set back made a later user read look equal to or
// older than AMQ's own read (PR 3209 review).
func TestInputReadFactClockSetBack(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	ownRead := h.now
	userRead := ownRead.Add(-3 * time.Second)
	h.cfg.inputGuard = &wakeInputGuard{
		factOwnRead: ownRead,
		sample: func() (ttyInputState, error) {
			return ttyInputState{hasLastRead: true, lastRead: userRead}, nil
		},
	}
	if got := h.cfg.inputReadFact(); got != "changed" {
		t.Fatalf("fact after clock rollback=%q, want changed", got)
	}
}

func TestInterruptKeyReadFact(t *testing.T) {
	t.Run("interrupt key only keeps no own write", func(t *testing.T) {
		h, _ := newReadFactDeliveryHarness(t)
		wrote, err := writeTerminalChunk(h.cfg, "\x03", wakeTerminalWriteInterrupt)
		if !wrote || err != nil {
			t.Fatalf("interrupt: wrote=%v err=%v", wrote, err)
		}
		if got := h.cfg.inputReadFact(); got != "no_own_write" {
			t.Fatalf("interrupt-only fact=%q, want no_own_write", got)
		}
	})

	t.Run("interrupt after doorbell is changed", func(t *testing.T) {
		h, _ := newReadFactDeliveryHarness(t)
		h.cfg.beginInputAttempt()
		accepted, err := injectTerminalNotification(h.cfg, wakeInjectModeRaw, ": AMQ doorbell test", false, true)
		if !accepted || err != nil {
			t.Fatalf("doorbell: accepted=%v err=%v", accepted, err)
		}
		h.now = h.now.Add(time.Millisecond)
		wrote, err := writeTerminalChunk(h.cfg, "\x03", wakeTerminalWriteInterrupt)
		if !wrote || err != nil {
			t.Fatalf("interrupt: wrote=%v err=%v", wrote, err)
		}
		if got := h.cfg.inputReadFact(); got != "changed" {
			t.Fatalf("doorbell-then-interrupt fact=%q, want changed", got)
		}
	})
}

func newReadFactDeliveryHarness(t *testing.T) (*wakeHoldHarness, *time.Time) {
	t.Helper()
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	stubRawInputDrained(t, func(time.Duration, time.Duration) (time.Duration, bool, error) {
		return 0, true, nil
	})
	oldSleep := rawInjectSleep
	rawInjectSleep = func(delay time.Duration) { h.now = h.now.Add(delay) }
	t.Cleanup(func() { rawInjectSleep = oldSleep })
	lastRead := h.now.Add(-time.Minute)
	h.cfg.inputGuard = &wakeInputGuard{sample: func() (ttyInputState, error) {
		return ttyInputState{hasLastRead: true, lastRead: lastRead}, nil
	}}
	h.cfg.terminalWrite = func(chunk string, before func() error) error {
		if err := before(); err != nil {
			return err
		}
		h.injected = append(h.injected, chunk)
		lastRead = h.now
		return nil
	}
	return h, &lastRead
}

// Review finding: a bare-Enter reminder also needs a read after its own write.
func TestGuardOffReminderReadFact(t *testing.T) {
	h, lastRead := newReadFactDeliveryHarness(t)
	h.cfg.beginInputAttempt()
	if accepted, err := injectTerminalNotification(h.cfg, wakeInjectModeRaw, ": AMQ doorbell test", false, true); !accepted || err != nil {
		t.Fatalf("doorbell: accepted=%v err=%v", accepted, err)
	}
	if got := h.cfg.inputReadFact(); got != "clean_own" {
		t.Fatalf("doorbell fact=%q", got)
	}
	if accepted, err := injectTerminalSubmitOnly(h.cfg, wakeInjectModeRaw, false); !accepted || err != nil {
		t.Fatalf("reminder: accepted=%v err=%v", accepted, err)
	}
	if got := h.cfg.inputReadFact(); got != "clean_own" {
		t.Fatalf("reminder fact=%q", got)
	}
	h.now = h.now.Add(time.Millisecond)
	*lastRead = h.now
	if got := h.cfg.inputReadFact(); got != "changed" {
		t.Fatalf("later key fact=%q", got)
	}
}

// Review finding: an incomplete delivery cannot report a clean editor.
func TestInputReadFactPendingDelivery(t *testing.T) {
	h, _ := newReadFactDeliveryHarness(t)
	stubRawInputDrained(t, func(time.Duration, time.Duration) (time.Duration, bool, error) {
		return 0, false, nil
	})
	h.cfg.beginInputAttempt()
	accepted, err := injectTerminalNotification(h.cfg, wakeInjectModeRaw, ": AMQ doorbell test", false, true)
	if accepted || err != nil || !h.cfg.inputDelivery.pending() {
		t.Fatalf("pending delivery: accepted=%v err=%v state=%+v", accepted, err, h.cfg.inputDelivery)
	}
	if got := h.cfg.inputReadFact(); got != "unknown" {
		t.Fatalf("pending fact=%q", got)
	}
}

// Review finding: an unsampled stale rescue cannot report a clean editor.
func TestInputReadFactStaleRescue(t *testing.T) {
	h, _ := newReadFactDeliveryHarness(t)
	write := h.cfg.terminalWrite
	enters := 0
	h.cfg.terminalWrite = func(chunk string, before func() error) error {
		if chunk == "\r" {
			enters++
			if enters == 2 {
				if err := before(); err != nil {
					return err
				}
				return errWakeDoorbellStale
			}
		}
		return write(chunk, before)
	}
	h.cfg.beginInputAttempt()
	accepted, err := injectTerminalNotification(h.cfg, wakeInjectModeRaw, ": AMQ doorbell test", false, true)
	if !accepted || !errors.Is(err, errWakeRescueSkipped) {
		t.Fatalf("stale rescue: accepted=%v err=%v", accepted, err)
	}
	if got := h.cfg.inputReadFact(); got != "unknown" {
		t.Fatalf("stale-rescue fact=%q", got)
	}
}

// Review finding: read reporting must not change the input guard's decisions.
func TestGuardDecisionsDoNotUseReadFact(t *testing.T) {
	// A held first Enter still samples on the base tick when no new read fact
	// has been recorded yet.
	armed := newWakeHoldHarness(t, wakeHoldPolicy{})
	armed.cfg.settings.inputGuard = true
	armed.cfg.settings.deferWhileInput = true
	armed.cfg.settings.inputMaxHold = time.Minute
	armedSamples := 0
	armed.cfg.inputGuard = &wakeInputGuard{
		lastOwnRead: armed.now.Add(-time.Second),
		sample: func() (ttyInputState, error) {
			armedSamples++
			return ttyInputState{}, nil
		},
		submitTime:   func() time.Time { return time.Time{} },
		installation: func() string { return properInputGuard("claude") },
	}
	armed.cfg.observeArmedInput()
	if armedSamples != 1 {
		t.Fatalf("held first Enter tick samples=%d, want 1", armedSamples)
	}

	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	lastRead := h.now.Add(-time.Second)
	h.cfg.inputGuard = &wakeInputGuard{
		sample:       func() (ttyInputState, error) { return ttyInputState{hasLastRead: true, lastRead: lastRead}, nil },
		submitTime:   func() time.Time { return time.Time{} },
		installation: func() string { return properInputGuard("claude") },
	}
	h.cfg.sampleOwnRead()
	h.cfg.settings.inputGuard = true
	h.cfg.settings.deferWhileInput = true
	h.cfg.settings.inputMaxHold = time.Minute
	if got := h.cfg.inputDecision(true, properInputGuard("claude")); got != inputUnknown {
		t.Fatalf("owed Enter decision=%q, want base unknown", got)
	}
	if got := h.cfg.inputDecision(false, properInputGuard("claude")); got != inputPlain {
		t.Fatalf("full doorbell decision=%q, want base plain", got)
	}
	if wait, held := h.cfg.reminderHold(h.now); held || wait != 0 {
		t.Fatalf("reminderHold=(%s,%v), want base (0,false)", wait, held)
	}
}

func TestInputReadFactStates(t *testing.T) {
	h := newWakeHoldHarness(t, wakeHoldPolicy{})
	lastRead := h.now.Add(-time.Second)
	h.cfg.inputGuard = &wakeInputGuard{sample: func() (ttyInputState, error) {
		return ttyInputState{hasLastRead: true, lastRead: lastRead}, nil
	}}
	if got := h.cfg.inputReadFact(); got != "no_own_write" {
		t.Fatalf("no-write fact=%q", got)
	}
	h.cfg.inputGuard.factOwnRead = lastRead
	if got := h.cfg.inputReadFact(); got != "clean_own" {
		t.Fatalf("clean fact=%q", got)
	}
	h.cfg.inputGuard.sample = func() (ttyInputState, error) {
		return ttyInputState{hasLastRead: true, lastRead: lastRead.Add(time.Second)}, nil
	}
	if got := h.cfg.inputReadFact(); got != "changed" {
		t.Fatalf("changed fact=%q", got)
	}
	h.cfg.inputGuard.sample = func() (ttyInputState, error) {
		return ttyInputState{}, fmt.Errorf("unreadable")
	}
	if got := h.cfg.inputReadFact(); got != "unknown" {
		t.Fatalf("unknown fact=%q", got)
	}
	if got := h.cfg.inputReadFactForOS("linux"); got != "unavailable" {
		t.Fatalf("linux fact=%q", got)
	}
	h.cfg.inputGuard = nil
	if got := h.cfg.inputReadFact(); got != "unavailable" {
		t.Fatalf("unavailable fact=%q", got)
	}
	decision := wakeCheckDecision{Wake: wakeCheckWakeDecision{ReadFact: "changed"}}
	if got := renderWakeCheckV1(decision).InputReadFact; got != "changed" {
		t.Fatalf("schema v1 fact=%q", got)
	}
	if got := renderWakeCheckV2(decision).Wake.ReadFact; got != "changed" {
		t.Fatalf("schema v2 fact=%q", got)
	}
}
