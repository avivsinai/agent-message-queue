//go:build darwin || linux

package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/codexidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/presence"
)

func prepareCodexSeatStatus(t *testing.T, thread string) string {
	t.Helper()
	joinCodexThread(t, thread)
	root := absPath(filepath.Join(defaultCoopRoot, defaultSessionName))
	ancestors := launch.Ancestors()
	if len(ancestors) == 0 {
		t.Fatal("no proven hook host")
	}
	raw, err := json.Marshal(seatHostOwner{Root: root, Handle: "codex", Holder: ancestors[0]})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(envSeatHostOwner, string(raw))
	t.Setenv("AMQ_SEAT_STATUS", "1")
	return root
}

func TestCodexPromptSeatStatusUsesRealProcessProof(t *testing.T) {
	const thread = "019a1166-dd8e-77c0-bc3b-a4b7e24e91f1"
	root := prepareCodexSeatStatus(t, thread)
	var out bytes.Buffer
	input := fmt.Sprintf(`{"session_id":%q,"hook_event_name":"UserPromptSubmit","prompt":"hello"}`, thread)
	if err := runCoopPromptCodex(strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	got, err := presence.Read(root, "codex")
	if err != nil || got.HookActivity == nil || got.HookActivity.State != "running" || got.HookActivity.SessionID == "" || got.HookActivity.SessionID == thread {
		t.Fatalf("prompt activity = %+v, err=%v", got.HookActivity, err)
	}
}

// Review finding: Codex seat status review found that a child prompt replaced
// the main thread fence, so the main Stop could not clear the running state.
func TestCodexChildPromptDoesNotTakeOverSeatStatus(t *testing.T) {
	for _, tc := range []struct{ name, marker string }{
		{name: "agent id", marker: `"agent_id":"child-agent"`},
		{name: "agent type", marker: `"agent_type":"child"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const thread = "019a1166-dd8e-77c0-bc3b-a4b7e24e91f1"
			const child = "019a1166-dd8e-77c0-bc3b-a4b7e24e91f3"
			root := prepareCodexSeatStatus(t, thread)
			// A managed launch carries its own identity; an unbound child thread may
			// therefore reach the same seat without taking over the main binding.
			t.Setenv(envRoot, root)
			t.Setenv(envMe, "codex")
			var out bytes.Buffer
			for _, input := range []string{
				fmt.Sprintf(`{"session_id":%q,"hook_event_name":"UserPromptSubmit","prompt":"main"}`, thread),
				fmt.Sprintf(`{"session_id":%q,"hook_event_name":"UserPromptSubmit","prompt":"child",%s}`, child, tc.marker),
				fmt.Sprintf(`{"session_id":%q,"hook_event_name":"Stop"}`, thread),
			} {
				var err error
				if strings.Contains(input, `"Stop"`) {
					err = runCoopStopCodex(strings.NewReader(input), &out)
				} else {
					err = runCoopPromptCodex(strings.NewReader(input), &out)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			got, err := presence.Read(root, "codex")
			if err != nil || got.HookActivity == nil || got.HookActivity.State != "idle" || got.HookActivity.SessionID != codexSeatStatusFence(thread) {
				t.Fatalf("main Stop after child prompt = %+v, err=%v", got.HookActivity, err)
			}
		})
	}
}

func TestCodexStopSeatStatusUsesRealProcessProof(t *testing.T) {
	const thread = "019a1166-dd8e-77c0-bc3b-a4b7e24e91f1"
	root := prepareCodexSeatStatus(t, thread)
	var out bytes.Buffer
	prompt := fmt.Sprintf(`{"session_id":%q,"hook_event_name":"UserPromptSubmit","prompt":"hello"}`, thread)
	if err := runCoopPromptCodex(strings.NewReader(prompt), &out); err != nil {
		t.Fatal(err)
	}
	input := fmt.Sprintf(`{"session_id":%q,"hook_event_name":"Stop"}`, thread)
	if err := runCoopStopCodex(strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	got, err := presence.Read(root, "codex")
	if err != nil || got.HookActivity == nil || got.HookActivity.State != "idle" || got.HookActivity.SessionID == "" || got.HookActivity.SessionID == thread {
		t.Fatalf("stop activity = %+v, err=%v", got.HookActivity, err)
	}
}

// Review finding: Codex seat status review found no live-wake row for the
// ResumeOwner proof and the Stop doorbell return that follows the idle write.
func TestCodexStopSeatStatusWithLiveWake(t *testing.T) {
	const thread = "019a1166-dd8e-77c0-bc3b-a4b7e24e91f1"
	root := prepareCodexSeatStatus(t, thread)
	var out bytes.Buffer
	prompt := fmt.Sprintf(`{"session_id":%q,"hook_event_name":"UserPromptSubmit","prompt":"hello"}`, thread)
	if err := runCoopPromptCodex(strings.NewReader(prompt), &out); err != nil {
		t.Fatal(err)
	}
	before, err := presence.Read(root, "codex")
	if err != nil || before.HookActivity == nil || before.HookActivity.State != "running" {
		t.Fatalf("live-wake prompt did not write running: %+v, err=%v", before.HookActivity, err)
	}
	helperDir := t.TempDir()
	helperSource := filepath.Join(helperDir, "main.go")
	if err := os.WriteFile(helperSource, []byte("package main\nimport \"time\"\nfunc main() { time.Sleep(time.Minute) }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	helperBin := filepath.Join(helperDir, "amq")
	if output, err := exec.Command("go", "build", "-o", helperBin, helperSource).CombinedOutput(); err != nil {
		t.Fatalf("build fake wake process: %v output=%q", err, output)
	}
	wakeCmd := exec.Command(helperBin, "wake")
	if err := wakeCmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = wakeCmd.Process.Kill()
		_ = wakeCmd.Wait()
	})
	realProcess := inspectWakeProcess(wakeCmd.Process.Pid)
	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	sessionID, err := getWakeProcessSID(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	owner := wakeOwner{PID: self.PID, ProcessStart: self.ProcessStart, BootID: self.BootID, SessionID: sessionID}
	evidence, err := captureWakeImageEvidence(helperBin, "0.50.2")
	if err != nil {
		t.Fatal(err)
	}
	lock, err := newWakeLock(root, "codex", wakeLockAcquireOptions{
		wakeMode: wakeInjectModeRaw, resumeEligible: true, requestedOwner: &owner, resumeImageEvidence: &evidence,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Bind the production-built lock to the fake sleeping amq wake process.
	lock.PID = realProcess.PID
	lock.ProcessStart = realProcess.StartToken
	lock.BootID = realProcess.BootID
	lock.Executable = realProcess.Executable
	lock.Args = realProcess.Args
	if lock.Generation == "" || lock.ResumeSchema != wakeResumeSchemaV2 || lock.RunningImageEvidence == nil {
		t.Fatalf("production lock lacks resume metadata: %+v", lock)
	}
	writeWakeLockForTest(t, root, "codex", lock)
	if inspection := inspectWakeLock(root, "codex"); inspection.Status != wakeLockValid || !inspection.IdentityConfirmed || !inspection.Process.Running {
		t.Fatalf("wake lock is not live: %+v", inspection)
	}
	if doorbell := readSeatDoorbell(root, "codex"); doorbell.ringer == doorbellNone {
		t.Fatalf("live wake has no doorbell for the early-return row: %+v", doorbell)
	}
	hostOwner, err := json.Marshal(seatHostOwner{Root: root, Handle: "codex", Holder: self})
	if err != nil {
		t.Fatal(err)
	}
	bin := buildAdoptionSmokeAMQ(t)
	threads := codexidentity.ThreadsDir(os.Getenv("HOME"))
	cmd := exec.Command("/bin/sh", "-c", codexCoopStopCommand(bin, threads))
	cmd.Env = []string{
		"PATH=/usr/bin:/bin", "HOME=" + os.Getenv("HOME"), "CODEX_HOME=" + os.Getenv("CODEX_HOME"),
		"AM_ROOT=" + root, "AM_ME=codex", "AMQ_SEAT_STATUS=1",
		"AMQ_SEAT_HOST_OWNER=" + string(hostOwner), "AMQ_NO_UPDATE_CHECK=1",
	}
	cmd.Stdin = strings.NewReader(fmt.Sprintf(`{"session_id":%q,"hook_event_name":"Stop"}`, thread))
	output, stopErr := cmd.CombinedOutput()
	if stopErr != nil {
		t.Fatalf("installed live-wake Stop: %v output=%q", stopErr, output)
	}
	got, err := presence.Read(root, "codex")
	if err != nil || got.HookActivity == nil || got.HookActivity.State != "idle" || got.HookActivity.SessionID != codexSeatStatusFence(thread) {
		t.Fatalf("live-wake Stop = %+v, err=%v", got.HookActivity, err)
	}
}

func TestCodexSeatStatusRequiresOptIn(t *testing.T) {
	const thread = "019a1166-dd8e-77c0-bc3b-a4b7e24e91f1"
	root := prepareCodexSeatStatus(t, thread)
	t.Setenv("AMQ_SEAT_STATUS", "0")
	var out bytes.Buffer
	input := fmt.Sprintf(`{"session_id":%q,"hook_event_name":"UserPromptSubmit","prompt":"hello"}`, thread)
	if err := runCoopPromptCodex(strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	if _, err := presence.Read(root, "codex"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("opt-out wrote presence: %v", err)
	}
}

func TestCodexSeatStatusRefusesMismatchedThread(t *testing.T) {
	const thread = "019a1166-dd8e-77c0-bc3b-a4b7e24e91f1"
	root := prepareCodexSeatStatus(t, thread)
	t.Setenv(envRoot, root)
	t.Setenv(envMe, "claude")
	var out bytes.Buffer
	input := fmt.Sprintf(`{"session_id":%q,"hook_event_name":"UserPromptSubmit","prompt":"hello"}`, thread)
	if err := runCoopPromptCodex(strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	for _, handle := range []string{"codex", "claude"} {
		if _, err := presence.Read(root, handle); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("mismatched thread wrote %s presence: %v", handle, err)
		}
	}
}

// Review finding: Codex seat status review found that direct receiver rows put
// the holder at the wrong process depth and could not catch a swapped proof.
func TestCodexSeatStatusInstalledCommandsClearFinished(t *testing.T) {
	const thread = "019a1166-dd8e-77c0-bc3b-a4b7e24e91f1"
	joinCodexThread(t, thread)
	root := absPath(filepath.Join(defaultCoopRoot, defaultSessionName))
	if _, err := presence.SetStatus(root, "codex", "finished", "handed off"); err != nil {
		t.Fatal(err)
	}
	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	owner, err := json.Marshal(seatHostOwner{Root: root, Handle: "codex", Holder: self})
	if err != nil {
		t.Fatal(err)
	}
	bin := buildAdoptionSmokeAMQ(t)
	threads := codexidentity.ThreadsDir(os.Getenv("HOME"))
	env := []string{
		"PATH=/usr/bin:/bin", "HOME=" + os.Getenv("HOME"), "CODEX_HOME=" + os.Getenv("CODEX_HOME"),
		"AM_ROOT=" + root, "AM_ME=codex", "AMQ_SEAT_STATUS=1",
		"AMQ_SEAT_HOST_OWNER=" + string(owner), "AMQ_NO_UPDATE_CHECK=1",
	}
	run := func(command, input string) {
		t.Helper()
		cmd := exec.Command("/bin/sh", "-c", command)
		cmd.Env = env
		cmd.Stdin = strings.NewReader(input)
		var stdout, stderr strings.Builder
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("installed hook: %v stderr=%q", err, stderr.String())
		}
	}
	run(codexCoopPromptCommand(bin, threads), fmt.Sprintf(`{"session_id":%q,"hook_event_name":"UserPromptSubmit","prompt":"hello"}`, thread))
	got, err := presence.Read(root, "codex")
	if err != nil || got.Status != "active" || got.HookActivity == nil || got.HookActivity.State != "running" || got.HookActivity.SessionID != codexSeatStatusFence(thread) {
		t.Fatalf("installed prompt = %+v, err=%v", got.HookActivity, err)
	}
	run(codexCoopStopCommand(bin, threads), fmt.Sprintf(`{"session_id":%q,"hook_event_name":"Stop"}`, thread))
	got, err = presence.Read(root, "codex")
	if err != nil || got.HookActivity == nil || got.HookActivity.State != "idle" || got.HookActivity.SessionID != codexSeatStatusFence(thread) {
		t.Fatalf("installed Stop = %+v, err=%v", got.HookActivity, err)
	}
}
