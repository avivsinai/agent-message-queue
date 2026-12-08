package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/presence"
)

func TestClaudeSeatStatusTracksBackgroundWork(t *testing.T) {
	clearSendMailboxTestEnv(t)
	root := filepath.Join(t.TempDir(), "queue")
	if err := runInit([]string{"--root", root, "--agents", "alpha"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envMe, "alpha")
	t.Setenv(envRoot, root)

	// Captured Claude Stop input contains these common fields and task
	// entries. Values are generic; background_tasks holds work in flight.
	stopWithWork := `{"session_id":"session-1","transcript_path":"/workspace/session.jsonl","cwd":"/workspace","permission_mode":"default","prompt_id":"prompt-1","effort":"medium","hook_event_name":"Stop","stop_hook_active":false,"last_assistant_message":"Working","background_tasks":[{"id":"task-1","type":"subagent","status":"running","description":"Review the change","agent_type":"general-purpose"},{"id":"task-2","type":"shell","status":"running","description":"Run tests","command":"make test"}],"session_crons":[]}`
	for _, step := range []struct {
		name, payload, want string
	}{
		{"background stop", stopWithWork, "running"},
		{"idle notification keeps background evidence", `{"hook_event_name":"Notification","notification_type":"idle_prompt","message":"Idle"}`, "running"},
		{"failure keeps background evidence", `{"hook_event_name":"StopFailure","error":"API unavailable"}`, "running"},
		{"new prompt", `{"hook_event_name":"UserPromptSubmit","prompt":"Continue"}`, "running"},
		{"empty stop", `{"hook_event_name":"Stop","stop_hook_active":false,"background_tasks":[],"session_crons":[]}`, "idle"},
	} {
		t.Run(step.name, func(t *testing.T) {
			if err := writeClaudeSeatStatus(strings.NewReader(step.payload)); err != nil {
				t.Fatal(err)
			}
			got, err := presence.Read(root, "alpha")
			if err != nil || got.Status != step.want {
				t.Fatalf("presence = %+v, err=%v; want %s", got, err, step.want)
			}
			_, markerErr := os.Stat(seatBackgroundPath(root, "alpha"))
			wantMarker := step.name != "new prompt" && step.name != "empty stop"
			if (markerErr == nil) != wantMarker {
				t.Fatalf("background marker err=%v, want present=%v", markerErr, wantMarker)
			}
		})
	}
}

func TestCoopSeatStatusInstallIsOptIn(t *testing.T) {
	home := t.TempDir()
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
