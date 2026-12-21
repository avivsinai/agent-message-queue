//go:build darwin || linux

package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

func TestCodexSeatStatusPromptAndStop(t *testing.T) {
	const thread = "019a1166-dd8e-77c0-bc3b-a4b7e24e91f1"
	root := prepareCodexSeatStatus(t, thread)
	var out bytes.Buffer
	prompt := fmt.Sprintf(`{"session_id":%q,"hook_event_name":"UserPromptSubmit","prompt":"hello"}`, thread)
	if err := runCoopPromptCodex(strings.NewReader(prompt), &out); err != nil {
		t.Fatal(err)
	}
	got, err := presence.Read(root, "codex")
	if err != nil || got.HookActivity == nil || got.HookActivity.State != "running" || got.HookActivity.SessionID != codexSeatStatusFence(thread) {
		t.Fatalf("prompt activity = %+v, err=%v", got.HookActivity, err)
	}
	stop := fmt.Sprintf(`{"session_id":%q,"hook_event_name":"Stop"}`, thread)
	if err := runCoopStopCodex(strings.NewReader(stop), &out); err != nil {
		t.Fatal(err)
	}
	got, err = presence.Read(root, "codex")
	if err != nil || got.HookActivity == nil || got.HookActivity.State != "idle" || got.HookActivity.SessionID != codexSeatStatusFence(thread) {
		t.Fatalf("Stop activity = %+v, err=%v", got.HookActivity, err)
	}
}

// Review finding: PR 2815 review found that a valid wake lock without
// ResumeOwner suppressed all Codex activity reports. Only the real wake PID's
// amq executable identity is stubbed because child processes are forbidden;
// wake-lock rows cover that check.
func TestCodexSeatStatusOwnerlessWakeLock(t *testing.T) {
	const thread = "019a1166-dd8e-77c0-bc3b-a4b7e24e91f1"
	root := prepareCodexSeatStatus(t, thread)
	ancestors := wakeDialogAncestors()
	host := wakeDialogHookHost(os.Getppid())
	if host == nil || len(ancestors) < 2 || ancestors[0] != *host {
		t.Fatal("no proven Codex hook shell and runner")
	}
	runner := ancestors[1]
	runnerProcess := inspectWakeProcess(runner.PID)
	if !runnerProcess.Running || runnerProcess.StartToken != runner.ProcessStart {
		t.Fatalf("runner inspection = %+v, ancestor = %+v", runnerProcess, runner)
	}
	lock, err := newWakeLock(root, "codex", wakeLockAcquireOptions{})
	if err != nil {
		t.Fatal(err)
	}
	lock.PID = runner.PID
	lock.ProcessStart = runnerProcess.StartToken
	lock.BootID = runnerProcess.BootID
	lock.Executable = "amq"
	lock.Args = []string{"amq", "wake", "--root", root, "--me", "codex"}
	lock.ResumeOwner = nil
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		process := inspectWakeProcessPlatform(pid)
		if pid == runner.PID {
			process.Executable = lock.Executable
			process.Args = lock.Args
		}
		return process
	})
	writeWakeLockForTest(t, root, "codex", lock)
	if inspection := inspectWakeLock(root, "codex"); inspection.Status != wakeLockValid || inspection.Lock.ResumeOwner != nil {
		t.Fatalf("ownerless wake inspection = %+v", inspection)
	}
	var out bytes.Buffer
	prompt := fmt.Sprintf(`{"session_id":%q,"hook_event_name":"UserPromptSubmit","prompt":"hello"}`, thread)
	if err := runCoopPromptCodex(strings.NewReader(prompt), &out); err != nil {
		t.Fatal(err)
	}
	got, err := presence.Read(root, "codex")
	if err != nil || got.HookActivity == nil || got.HookActivity.State != "running" || got.HookActivity.SessionID != codexSeatStatusFence(thread) {
		t.Fatalf("ownerless wake activity = %+v, err=%v", got.HookActivity, err)
	}
}

// Codex dispatches SubagentStop only to SubagentStop handlers. These direct
// calls are guard coverage for the child markers, not Stop-hook dispatch.
func TestCodexChildHooksDoNotTakeOverSeatStatus(t *testing.T) {
	const thread = "019a1166-dd8e-77c0-bc3b-a4b7e24e91f1"
	const child = "019a1166-dd8e-77c0-bc3b-a4b7e24e91f3"
	root := prepareCodexSeatStatus(t, thread)
	t.Setenv(envRoot, root)
	t.Setenv(envMe, "codex")
	var out bytes.Buffer
	mainPrompt := fmt.Sprintf(`{"session_id":%q,"hook_event_name":"UserPromptSubmit","prompt":"main"}`, thread)
	if err := runCoopPromptCodex(strings.NewReader(mainPrompt), &out); err != nil {
		t.Fatal(err)
	}
	childPrompt := fmt.Sprintf(`{"session_id":%q,"hook_event_name":"UserPromptSubmit","prompt":"child","agent_id":"child-agent","agent_type":"child"}`, child)
	if err := runCoopPromptCodex(strings.NewReader(childPrompt), &out); err != nil {
		t.Fatal(err)
	}
	childStop := fmt.Sprintf(`{"session_id":%q,"turn_id":"turn-child","transcript_path":"/tmp/main.jsonl","agent_transcript_path":"/tmp/child.jsonl","workspace_roots":null,"cwd":"/tmp","hook_event_name":"SubagentStop","model":"test-model","permission_mode":"default","stop_hook_active":false,"agent_id":"child-agent","agent_type":"child","last_assistant_message":null}`, thread)
	if err := runCoopStopCodex(strings.NewReader(childStop), &out); err != nil {
		t.Fatal(err)
	}
	got, err := presence.Read(root, "codex")
	if err != nil || got.HookActivity == nil || got.HookActivity.State != "running" || got.HookActivity.SessionID != codexSeatStatusFence(thread) {
		t.Fatalf("child Stop activity = %+v, err=%v", got.HookActivity, err)
	}
	mainStop := fmt.Sprintf(`{"session_id":%q,"hook_event_name":"Stop"}`, thread)
	if err := runCoopStopCodex(strings.NewReader(mainStop), &out); err != nil {
		t.Fatal(err)
	}
	got, err = presence.Read(root, "codex")
	if err != nil || got.HookActivity == nil || got.HookActivity.State != "idle" || got.HookActivity.SessionID != codexSeatStatusFence(thread) {
		t.Fatalf("main Stop after child hooks = %+v, err=%v", got.HookActivity, err)
	}
}
