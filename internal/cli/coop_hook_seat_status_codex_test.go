//go:build darwin || linux

package cli

import (
	"bytes"
	"encoding/json"
	"errors"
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
