//go:build darwin || linux

package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/presence"
)

// Regression: the flag follows seat-status; the receiver must parse it there
// or the exact installed command drops every event under || true.
func TestClaudeSeatStatusInstalledCommandClearsFinished(t *testing.T) {
	clearSendMailboxTestEnv(t)
	root := filepath.Join(t.TempDir(), "queue")
	if err := runInit([]string{"--root", root, "--agents", "alpha"}); err != nil {
		t.Fatal(err)
	}
	if _, err := presence.SetStatus(root, "alpha", "finished", "handed off"); err != nil {
		t.Fatal(err)
	}
	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	owner, err := json.Marshal(seatHostOwner{Root: root, Handle: "alpha", Holder: self})
	if err != nil {
		t.Fatal(err)
	}
	bin := buildAdoptionSmokeAMQ(t)
	var command string
	for _, hook := range coopSeatStatusHooks(bin, filepath.Join(t.TempDir(), "sessions"), dialogguard.ClaudeVersion{2, 1, 78}, true) {
		if hook.Event == "UserPromptSubmit" {
			command = hook.Command
		}
	}
	if command == "" {
		t.Fatal("UserPromptSubmit hook not installed")
	}
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Env = []string{
		"PATH=/usr/bin:/bin", "HOME=" + t.TempDir(), "AM_ME=alpha", "AM_ROOT=" + root,
		"AMQ_SEAT_HOST_OWNER=" + string(owner), "AMQ_NO_UPDATE_CHECK=1",
	}
	cmd.Stdin = strings.NewReader(`{"hook_event_name":"UserPromptSubmit","session_id":"native-session"}`)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("installed hook: %v (stderr=%s)", err, stderr.String())
	}
	if stdout.String() != "" {
		t.Fatalf("hook wrote model-bound stdout: %q", stdout.String())
	}
	got, err := presence.Read(root, "alpha")
	if err != nil || got.Status != "active" || got.HookActivity == nil || got.HookActivity.State != "running" {
		t.Fatalf("installed hook did not clear finished and write running: %+v, err=%v (stderr=%s)", got, err, stderr.String())
	}
	if got.HookActivity.SessionID != "09aa9bd0a535081cdf7b270699373cf6" {
		t.Fatalf("session fence = %q", got.HookActivity.SessionID)
	}

	before, err := os.ReadFile(filepath.Join(root, "agents", "alpha", "presence.json"))
	if err != nil {
		t.Fatal(err)
	}
	unknown := strings.Replace(command, `--host-pid "$PPID"`, `--host-pid "$PPID" --bogus 1`, 1)
	cmd = exec.Command("/bin/sh", "-c", unknown)
	cmd.Env = []string{
		"PATH=/usr/bin:/bin", "HOME=" + t.TempDir(), "AM_ME=alpha", "AM_ROOT=" + root,
		"AMQ_SEAT_HOST_OWNER=" + string(owner), "AMQ_NO_UPDATE_CHECK=1",
	}
	cmd.Stdin = strings.NewReader(`{"hook_event_name":"UserPromptSubmit","session_id":"native-session"}`)
	stdout.Reset()
	stderr.Reset()
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("unknown future flag: %v", err)
	}
	if stdout.String() != "" {
		t.Fatalf("unknown future flag wrote model-bound stdout: %q", stdout.String())
	}
	after, err := os.ReadFile(filepath.Join(root, "agents", "alpha", "presence.json"))
	if err != nil || !bytes.Equal(after, before) {
		t.Fatalf("unknown future flag changed presence (err=%v)", err)
	}
}
