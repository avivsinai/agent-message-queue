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
	if len(ancestors) < 2 {
		t.Fatal("no proven hook host and provider")
	}
	raw, err := json.Marshal(seatHostOwner{Root: root, Handle: "codex", Holder: ancestors[1]})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(envSeatHostOwner, string(raw))
	t.Setenv("AMQ_SEAT_STATUS", "1")
	return root
}

func stubCodexSeatStatusProcessShape(t *testing.T, provider string, nodeLauncher bool, nodeArgs []string) {
	t.Helper()
	ancestors := wakeDialogAncestors()
	if len(ancestors) < 3 {
		t.Skip("test needs a provider and launcher above the hook shell")
	}
	nodeBinary := filepath.Join(t.TempDir(), "node")
	if err := os.WriteFile(nodeBinary, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	oldInspect := inspectCodexNamingProcess
	t.Cleanup(func() { inspectCodexNamingProcess = oldInspect })
	inspectCodexNamingProcess = func(pid int) wakeProcessInfo {
		for i := 1; i <= 2; i++ {
			holder := ancestors[i]
			if pid != holder.PID {
				continue
			}
			executable := provider
			var args []string
			if i == 2 && nodeLauncher {
				executable, args = nodeBinary, nodeArgs
			}
			return wakeProcessInfo{PID: pid, Running: true, StartToken: holder.ProcessStart, BootID: holder.BootID,
				ExecutablePath: executable, Args: args}
		}
		return wakeProcessInfo{PID: pid}
	}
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

// Review finding: PR #2815 review found that ownerless wake proof must accept
// a wake only at the native provider.
func TestCodexSeatStatusOwnerlessWakeLock(t *testing.T) {
	for _, tc := range []struct {
		name             string
		wakeOutsideOwner bool
		wantRefusal      bool
	}{
		{name: "native provider"},
		{name: "wake outside native provider", wakeOutsideOwner: true, wantRefusal: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const thread = "019a1166-dd8e-77c0-bc3b-a4b7e24e91f1"
			root := prepareCodexSeatStatus(t, thread)
			ancestors := wakeDialogAncestors()
			host := wakeDialogHookHost(os.Getppid())
			if host == nil || len(ancestors) < 2 || ancestors[0] != *host {
				t.Fatal("no proven Codex hook shell and provider")
			}
			owner := ancestors[1]
			wakeOwner := owner
			if tc.wakeOutsideOwner {
				wakeOwner = launch.HolderIdentity{PID: 1}
			}
			ownerProcess := inspectWakeProcess(wakeOwner.PID)
			if tc.wakeOutsideOwner {
				wakeOwner.ProcessStart, wakeOwner.BootID = ownerProcess.StartToken, ownerProcess.BootID
			}
			if !ownerProcess.Running || ownerProcess.StartToken != wakeOwner.ProcessStart {
				t.Fatalf("wake inspection = %+v, ancestor = %+v", ownerProcess, wakeOwner)
			}
			lock, err := newWakeLock(root, "codex", wakeLockAcquireOptions{})
			if err != nil {
				t.Fatal(err)
			}
			lock.PID = wakeOwner.PID
			lock.ProcessStart = ownerProcess.StartToken
			lock.BootID = ownerProcess.BootID
			lock.Executable = "amq"
			lock.Args = []string{"amq", "wake", "--root", root, "--me", "codex"}
			lock.ResumeOwner = nil
			stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
				process := inspectWakeProcessPlatform(pid)
				if pid == wakeOwner.PID {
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
			if tc.wantRefusal {
				if got.HookActivity != nil || err != nil && !os.IsNotExist(err) {
					t.Fatalf("wake outside the owner wrote activity = %+v, err=%v", got.HookActivity, err)
				}
				return
			}
			if err != nil || got.HookActivity == nil || got.HookActivity.State != "running" || got.HookActivity.SessionID != codexSeatStatusFence(thread) {
				t.Fatalf("ownerless wake activity = %+v, err=%v", got.HookActivity, err)
			}
		})
	}
}

// Review finding: PR #2815 review found that a nested Codex inherited the
// seat's authority. Older Node launchers spawn Codex as a child, so they do
// not prove the hook shell's parent.
func TestCodexSeatStatusRefusesUnprovenProcessChain(t *testing.T) {
	for _, tc := range []struct {
		name         string
		nodeLauncher bool
	}{
		{name: "nested Codex"},
		{name: "older Node launcher", nodeLauncher: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const mainThread = "019a1166-dd8e-77c0-bc3b-a4b7e24e91f1"
			const nestedThread = "019a1166-dd8e-77c0-bc3b-a4b7e24e91f3"
			root := prepareCodexSeatStatus(t, mainThread)
			ancestors := wakeDialogAncestors()
			if len(ancestors) < 3 {
				t.Skip("test needs a trusted holder two levels above the hook shell")
			}
			provider, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			var nodeArgs []string
			if tc.nodeLauncher {
				packageRoot := t.TempDir()
				provider = filepath.Join(packageRoot, "vendor", "test-triple", "bin", "codex")
				launcher := filepath.Join(packageRoot, "bin", "codex.js")
				for _, path := range []string{provider, launcher} {
					if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o700); err != nil {
						t.Fatal(err)
					}
				}
				nodeArgs = []string{"node", launcher}
			}
			stubCodexSeatStatusProcessShape(t, provider, tc.nodeLauncher, nodeArgs)
			raw, err := json.Marshal(seatHostOwner{Root: root, Handle: "codex", Holder: ancestors[2]})
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv(envSeatHostOwner, string(raw))
			t.Setenv(envRoot, root)
			t.Setenv(envMe, "codex")
			var out bytes.Buffer
			prompt := fmt.Sprintf(`{"session_id":%q,"hook_event_name":"UserPromptSubmit","prompt":"nested"}`, nestedThread)
			if err := runCoopPromptCodex(strings.NewReader(prompt), &out); err != nil {
				t.Fatal(err)
			}
			got, err := presence.Read(root, "codex")
			if got.HookActivity != nil || err != nil && !os.IsNotExist(err) {
				t.Fatalf("unproven process chain wrote activity = %+v, err=%v", got.HookActivity, err)
			}
		})
	}
}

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
	mainStop := fmt.Sprintf(`{"session_id":%q,"hook_event_name":"Stop"}`, thread)
	if err := runCoopStopCodex(strings.NewReader(mainStop), &out); err != nil {
		t.Fatal(err)
	}
	got, err := presence.Read(root, "codex")
	if err != nil || got.HookActivity == nil || got.HookActivity.State != "idle" || got.HookActivity.SessionID != codexSeatStatusFence(thread) {
		t.Fatalf("main Stop after child hooks = %+v, err=%v", got.HookActivity, err)
	}
}
