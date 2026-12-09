package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/dialogguard"
	"github.com/avivsinai/agent-message-queue/internal/presence"
)

func TestClaudeHookActivityTracksOptionalBackgroundWork(t *testing.T) {
	clearSendMailboxTestEnv(t)
	root := filepath.Join(t.TempDir(), "queue")
	if err := runInit([]string{"--root", root, "--agents", "alpha"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envMe, "alpha")
	t.Setenv(envRoot, root)
	if _, err := presence.SetStatus(root, "alpha", "busy", "manual note"); err != nil {
		t.Fatal(err)
	}

	stopWithWork := `{"session_id":"session-1","hook_event_name":"Stop","background_tasks":[{"id":"task-1","type":"subagent"},{"id":"task-2","type":"shell"}]}`
	for _, step := range []struct {
		name, payload, want string
		background          bool
	}{
		{"background stop", stopWithWork, "running", true},
		// An idle prompt with known background work adds no state transition.
		{"idle notification skips known work", `{"hook_event_name":"Notification","notification_type":"idle_prompt","session_id":"session-1"}`, "running", true},
		{"failure keeps background evidence", `{"hook_event_name":"StopFailure","error":"API unavailable","session_id":"session-1"}`, "running", true},
		{"subagent stop ignored", `{"hook_event_name":"Stop","agent_id":"task-1","background_tasks":[],"session_id":"session-1"}`, "running", true},
		// Missing task evidence cannot idle a session with known background work.
		{"absent tasks preserve running work", `{"hook_event_name":"Stop","session_id":"session-1"}`, "running", true},
		{"null tasks preserve running work", `{"hook_event_name":"Stop","background_tasks":null,"session_id":"session-1"}`, "running", true},
		{"new prompt clears work", `{"hook_event_name":"UserPromptSubmit","prompt":"Continue","session_id":"session-1"}`, "running", false},
		{"empty stop", `{"hook_event_name":"Stop","background_tasks":[],"session_id":"session-1"}`, "idle", false},
		{"prompt without later stop", `{"hook_event_name":"UserPromptSubmit","session_id":"session-1"}`, "running", false},
		{"idle notification without background", `{"hook_event_name":"Notification","notification_type":"idle_prompt","session_id":"session-1"}`, "idle", false},
	} {
		t.Run(step.name, func(t *testing.T) {
			if err := writeClaudeSeatStatus(strings.NewReader(step.payload)); err != nil {
				t.Fatal(err)
			}
			got, err := presence.Read(root, "alpha")
			activity := got.HookActivity
			if err != nil || activity == nil || activity.State != step.want || activity.BackgroundActive != step.background {
				t.Fatalf("activity = %+v, err=%v; want state=%s background=%v", activity, err, step.want, step.background)
			}
			if got.Status != "busy" || got.Note != "manual note" {
				t.Fatalf("hook changed manual presence: %+v", got)
			}
		})
	}
}

// Ending and notification events from a previous Claude session must not
// replace the activity of the session that has since taken over the seat.
func TestClaudeHookActivityIgnoresPreviousSessionEndings(t *testing.T) {
	clearSendMailboxTestEnv(t)
	root := filepath.Join(t.TempDir(), "queue")
	if err := runInit([]string{"--root", root, "--agents", "alpha"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envMe, "alpha")
	t.Setenv(envRoot, root)
	for _, event := range []string{
		`{"hook_event_name":"Stop","session_id":"session-a"}`,
		`{"hook_event_name":"StopFailure","session_id":"session-a"}`,
		`{"hook_event_name":"Notification","notification_type":"idle_prompt","session_id":"session-a"}`,
	} {
		for _, setup := range []string{
			`{"hook_event_name":"UserPromptSubmit","session_id":"session-a"}`,
			`{"hook_event_name":"Stop","session_id":"session-a","background_tasks":[{}]}`,
			`{"hook_event_name":"SessionStart","session_id":"session-b"}`,
			event,
		} {
			if err := writeClaudeSeatStatus(strings.NewReader(setup)); err != nil {
				t.Fatal(err)
			}
		}
		got, err := presence.Read(root, "alpha")
		activity := got.HookActivity
		if err != nil || activity == nil || activity.State != "idle" || activity.SessionID != "session-b" || activity.BackgroundActive {
			t.Fatalf("previous session event %s replaced current activity: %+v (err=%v)", event, activity, err)
		}
	}
}

func fakeClaudeSeatStatusVersion(t *testing.T, version string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\necho '" + version + " (Claude Code)'\n"
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
}

func TestCoopSeatStatusInstallIsOptIn(t *testing.T) {
	home := t.TempDir()
	fakeClaudeSeatStatusVersion(t, "2.1.339")
	t.Setenv("HOME", home)
	project := t.TempDir()
	t.Chdir(project)
	settings := filepath.Join(home, ".claude", "settings.json")

	if _, err := captureStdout(t, func() error { return runCoopInstallHooks(nil) }); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(before, []byte(coopSeatStatusHookMarker)) || bytes.Contains(before, []byte("Notification")) {
		t.Fatalf("default install added seat-status hooks:\n%s", before)
	}

	out, err := captureStdout(t, func() error { return runCoopInstallHooks([]string{"--seat-status"}) })
	if err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range []string{"SessionStart", "UserPromptSubmit", "Stop", "Notification", "StopFailure"} {
		if !bytes.Contains(after, []byte(`"`+event+`"`)) {
			t.Errorf("seat-status install lacks %s", event)
		}
	}
	if got := bytes.Count(after, []byte(coopSeatStatusHookMarker)); got != 5 {
		t.Errorf("seat-status entries = %d, want 5\n%s", got, out)
	}
	// Every original AMQ command survives verbatim beside the new chain.
	for _, verb := range []string{"session-start", "stop", "prompt", "wait"} {
		needle := []byte("--no-update-check coop hook " + verb)
		if bytes.Count(before, needle) != bytes.Count(after, needle) {
			t.Errorf("default %s command changed", verb)
		}
	}
	if _, err := captureStdout(t, func() error { return runCoopInstallHooks([]string{"--seat-status"}) }); err != nil {
		t.Fatal(err)
	}
	again, err := os.ReadFile(settings)
	if err != nil || !bytes.Equal(again, after) {
		t.Fatalf("second seat-status install changed settings (%v)", err)
	}
}

func TestClaudeHookActivityDoesNotChangeFinished(t *testing.T) {
	clearSendMailboxTestEnv(t)
	root := filepath.Join(t.TempDir(), "queue")
	if err := runInit([]string{"--root", root, "--agents", "alpha"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envMe, "alpha")
	t.Setenv(envRoot, root)
	if _, err := presence.SetStatus(root, "alpha", "finished", "handed off"); err != nil {
		t.Fatal(err)
	}
	if err := writeClaudeSeatStatus(strings.NewReader(`{"hook_event_name":"Stop","background_tasks":[{"id":"task-1"}]}`)); err != nil {
		t.Fatal(err)
	}
	got, err := presence.Read(root, "alpha")
	if err != nil || got.Status != "finished" || got.Note != "handed off" || got.HookActivity == nil || !got.HookActivity.BackgroundActive {
		t.Fatalf("background stop changed manual state: %+v, err=%v", got, err)
	}
}

func TestClaudeSeatStatusDoesNotRecreateDeletedAgent(t *testing.T) {
	clearSendMailboxTestEnv(t)
	root := filepath.Join(t.TempDir(), "queue")
	if err := runInit([]string{"--root", root, "--agents", "alpha"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envMe, "alpha")
	t.Setenv(envRoot, root)
	agentDir := filepath.Join(root, "agents", "alpha")
	if err := os.RemoveAll(agentDir); err != nil {
		t.Fatal(err)
	}
	if err := writeClaudeSeatStatus(strings.NewReader(`{"hook_event_name":"Notification","notification_type":"idle_prompt"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(agentDir); !os.IsNotExist(err) {
		t.Fatalf("deleted agent directory was recreated: %v", err)
	}
}

func TestCoopSeatStatusHooksNeedSupportedClaudeVersion(t *testing.T) {
	store := filepath.Join(t.TempDir(), "sessions")
	for _, tc := range []struct {
		name        string
		version     dialogguard.ClaudeVersion
		known, want bool
	}{
		{name: "supported", version: dialogguard.ClaudeVersion{2, 1, 78}, known: true, want: true},
		{name: "older", version: dialogguard.ClaudeVersion{2, 1, 77}, known: true},
		{name: "unknown", known: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hooks := coopSeatStatusHooks("/bin/amq", store, tc.version, tc.known)
			events := map[string]bool{}
			for _, hook := range hooks {
				events[hook.Event] = true
			}
			if events["Notification"] != tc.want || events["StopFailure"] != tc.want {
				t.Fatalf("optional events = %v, want %v", events, tc.want)
			}
			for _, event := range []string{"SessionStart", "UserPromptSubmit", "Stop"} {
				if !events[event] {
					t.Errorf("base event %s missing", event)
				}
			}
		})
	}
}

func TestCoopSeatStatusPlainInstallRefreshesExistingEntries(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Chdir(t.TempDir())
	fakeClaudeSeatStatusVersion(t, "2.1.339")
	if _, err := captureStdout(t, func() error { return runCoopInstallHooks([]string{"--seat-status"}) }); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(home, ".claude", "settings.json")
	raw, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	current, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(home, "old", "amq")
	raw = []byte(strings.ReplaceAll(string(raw), current, old))
	if err := os.WriteFile(settings, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := captureStdout(t, func() error { return runCoopInstallHooks(nil) }); err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(old)) {
		t.Fatalf("plain reinstall kept old binary:\n%s", raw)
	}
	if got := bytes.Count(raw, []byte(coopSeatStatusHookMarker)); got != 5 {
		t.Fatalf("refreshed seat-status entries = %d, want 5", got)
	}
}

func TestCoopSeatStatusUninstallLeavesCoopHooks(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Chdir(t.TempDir())
	fakeClaudeSeatStatusVersion(t, "2.1.339")
	if _, err := captureStdout(t, func() error { return runCoopInstallHooks([]string{"--seat-status"}) }); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(home, ".claude", "settings.json")
	before, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := captureStdout(t, func() error { return runCoopUninstallHooks([]string{"--seat-status"}) }); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(after, []byte(coopSeatStatusHookMarker)) {
		t.Fatalf("status-only uninstall kept its chain:\n%s", after)
	}
	for _, verb := range []string{"session-start", "stop", "prompt", "wait"} {
		needle := []byte("--no-update-check coop hook " + verb)
		if bytes.Count(before, needle) != bytes.Count(after, needle) {
			t.Errorf("status-only uninstall changed %s", verb)
		}
	}
	if _, err := captureStdout(t, func() error { return runCoopInstallHooks(nil) }); err != nil {
		t.Fatal(err)
	}
	after, err = os.ReadFile(settings)
	if err != nil || bytes.Contains(after, []byte(coopSeatStatusHookMarker)) {
		t.Fatalf("plain reinstall restored opted-out status hooks (%v):\n%s", err, after)
	}
}
