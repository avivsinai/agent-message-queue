package launch

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/hookfile"
)

// Review finding: PR 2815 review found that Codex accepted seat status with
// no installed reporter and gave no reason.
func TestCodexPlanWarnsWhenSeatStatusHooksMissing(t *testing.T) {
	project, executable := testExecutable(t, CodexProvider)
	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)
	request := planRequest(project, CodexProvider)
	request.EnvOverlay["AMQ_SEAT_STATUS"] = "1"
	adapter := NewCodexAdapter(executable)
	const want = "seat status disabled: Codex co-op UserPromptSubmit and Stop hooks are not installed in $CODEX_HOME/hooks.json; run amq coop install-hooks --harness codex"

	fresh, err := adapter.PlanFresh(request)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.SeatStatusWarning != want {
		t.Fatalf("fresh warning = %q, want %q", fresh.SeatStatusWarning, want)
	}
	resume, err := adapter.PlanResume(ResumeRequest{
		PlanRequest: request, Conversation: ConversationIdentity{Provider: CodexProvider, ID: testConversationID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resume.SeatStatusWarning != want {
		t.Fatalf("resume warning = %q, want %q", resume.SeatStatusWarning, want)
	}

	path := filepath.Join(codexHome, "hooks.json")
	_, err = hookfile.InstallCommandHooksAt(path, []hookfile.CommandHook{
		{Event: "UserPromptSubmit", Marker: "AMQ_COOP_HOOK=1 ", Command: "AMQ_COOP_HOOK=1 amq --no-update-check coop hook codex-prompt"},
		{Event: "Stop", Marker: "AMQ_COOP_STOP_HOOK=1 ", Command: "AMQ_COOP_STOP_HOOK=1 amq --no-update-check coop hook codex-stop"},
	})
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	installed, err := adapter.PlanFresh(request)
	if err != nil {
		t.Fatal(err)
	}
	if installed.SeatStatusWarning != "" {
		t.Fatalf("installed warning = %q", installed.SeatStatusWarning)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, before) {
		t.Fatal("planning changed hooks.json")
	}
}
