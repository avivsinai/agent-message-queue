package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func looseQuestionStopRoot(t *testing.T, enabled bool) string {
	t.Helper()
	clearSendMailboxTestEnv(t)
	base := filepath.Join(t.TempDir(), ".agent-mail")
	root := filepath.Join(base, "collab")
	if err := runInit([]string{"--root", root, "--agents", "claude,codex"}); err != nil {
		t.Fatal(err)
	}
	if enabled {
		path := filepath.Join(root, "meta", "config.json")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var document map[string]any
		if err := json.Unmarshal(raw, &document); err != nil {
			t.Fatal(err)
		}
		document["hooks"] = map[string]any{"loose_owner_question": true}
		raw, err = json.Marshal(document)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(envMe, "claude")
	t.Setenv(envRoot, root)
	t.Setenv(envBaseRoot, base)
	t.Setenv(envSession, "collab")
	return root
}

func callLooseQuestionStop(t *testing.T, message, session string, active bool) string {
	t.Helper()
	input, err := json.Marshal(map[string]any{
		"stop_hook_active": active, "last_assistant_message": message, "session_id": session,
	})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := writeCoopStop(bytes.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func looseQuestionMarkers(t *testing.T, root string) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(root, "agents", "claude", ".loose-owner-question-*.json"))
	if err != nil {
		t.Fatal(err)
	}
	return matches
}

func TestCoopStopLooseOwnerQuestionBlocksOnce(t *testing.T) {
	root := looseQuestionStopRoot(t, true)
	first := callLooseQuestionStop(t, "Should I merge?", "session-a", false)
	if !strings.Contains(first, `"decision":"block"`) || !strings.Contains(first, "options") || !strings.Contains(first, "recommendation") {
		t.Fatalf("first stop = %q; want one AMQ instruction", first)
	}
	if got := looseQuestionMarkers(t, root); len(got) != 1 {
		t.Fatalf("markers = %v; want one", got)
	}
	if second := callLooseQuestionStop(t, "Should I merge?", "session-a", true); second != "" {
		t.Fatalf("second stop = %q; want no loop", second)
	}
	if again := callLooseQuestionStop(t, "Should I merge?", "session-a", true); again != "" {
		t.Fatalf("third stop in the same chain = %q; want no second block", again)
	}
	markers := looseQuestionMarkers(t, root)
	if len(markers) != 1 {
		t.Fatalf("markers after second stop = %v; want one state file", markers)
	}
	var state looseQuestionStopState
	if _, ok := readCoopHookRecord(markers[0], &state); !ok || state.Nudged || state.LastStop == "" {
		t.Fatalf("state after second stop = %+v, %t; want a cleared nudge with a Stop time", state, ok)
	}
	if third := callLooseQuestionStop(t, "Should I merge?", "session-a", false); !strings.Contains(third, `"decision":"block"`) {
		t.Fatalf("later turn = %q; want a fresh one-shot guard", third)
	}
}

func TestCoopStopLooseOwnerQuestionIsOptIn(t *testing.T) {
	root := looseQuestionStopRoot(t, false)
	if got := callLooseQuestionStop(t, "Should I merge?", "session-a", false); got != "" {
		t.Fatalf("default stop = %q; want unchanged behavior", got)
	}
	if got := looseQuestionMarkers(t, root); len(got) != 0 {
		t.Fatalf("default created markers = %v", got)
	}
}

func TestCoopStopLooseOwnerQuestionKeepsFalsePositivesLow(t *testing.T) {
	tests := []struct {
		name, message string
		block         bool
	}{
		{name: "statement", message: "The merge is complete."},
		{name: "courtesy", message: "Anything else?"},
		{name: "courtesy offer", message: "Can I help with anything else?"},
		{name: "not owner directed", message: "Is the sky blue?"},
		{name: "question is not final", message: "Should I merge?\n\nCI is green."},
		{name: "code", message: "```text\nShould I merge?\n```"},
		{name: "final sentence", message: "CI is green. Should I merge?", block: true},
		{name: "question label", message: "Question: should I merge?", block: true},
		{name: "trailing blank line", message: "Should I merge?\n\n", block: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			looseQuestionStopRoot(t, true)
			if got := callLooseQuestionStop(t, tc.message, "session-a", false); strings.Contains(got, `"decision":"block"`) != tc.block {
				t.Fatalf("stop = %q; want block=%t", got, tc.block)
			}
		})
	}
}

func TestCoopStopLooseOwnerQuestionPassesAfterRealAMQSend(t *testing.T) {
	root := looseQuestionStopRoot(t, true)
	if _, err := captureStdout(t, func() error {
		return runSend([]string{"--root", root, "--me", "claude", "--to", "user", "--kind", "question", "--body", "Should I merge? Default: merge."})
	}); err != nil {
		t.Fatal(err)
	}
	if got := callLooseQuestionStop(t, "Should I merge?", "session-a", false); got != "" {
		t.Fatalf("stop after AMQ send = %q; want pass", got)
	}
	if got := callLooseQuestionStop(t, "Should I merge?", "session-a", false); !strings.Contains(got, `"decision":"block"`) {
		t.Fatalf("next stop without a new send = %q; want block", got)
	}
}

func TestCoopStopLooseOwnerQuestionCountsOnlyQuestionsToUser(t *testing.T) {
	for _, tc := range []struct{ to, kind string }{{"user", "status"}, {"codex", "question"}} {
		t.Run(tc.to+"/"+tc.kind, func(t *testing.T) {
			root := looseQuestionStopRoot(t, true)
			if _, err := captureStdout(t, func() error {
				return runSend([]string{"--root", root, "--me", "claude", "--to", tc.to, "--kind", tc.kind, "--body", "Should I merge?"})
			}); err != nil {
				t.Fatal(err)
			}
			if got := callLooseQuestionStop(t, "Should I merge?", "session-a", false); !strings.Contains(got, `"decision":"block"`) {
				t.Fatalf("stop after %s to %s = %q; want block", tc.kind, tc.to, got)
			}
		})
	}
}

func TestCoopStopLooseOwnerQuestionFirstStopIgnoresOldQuestions(t *testing.T) {
	root := looseQuestionStopRoot(t, true)
	created := time.Now().Add(-72 * time.Hour)
	id, err := format.NewMessageID(created)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := format.Message{Header: format.Header{Schema: 1, ID: id, From: "claude", To: []string{"user"}, Thread: "p2p/claude__user", Created: created.UTC().Format(time.RFC3339Nano), Kind: format.KindQuestion}, Body: "Old?"}.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentOutboxSent(root, "claude"), id+".md"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := callLooseQuestionStop(t, "Should I merge?", "session-a", false); !strings.Contains(got, `"decision":"block"`) {
		t.Fatalf("first stop with a 3-day-old question = %q; want block", got)
	}
}

func TestCoopStopLooseOwnerQuestionSkipsSubagentStop(t *testing.T) {
	looseQuestionStopRoot(t, true)
	input := `{"agent_id":"task-1","session_id":"session-a","last_assistant_message":"Should I proceed?"}`
	var out bytes.Buffer
	if err := writeCoopStop(strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "" {
		t.Fatalf("subagent stop = %q; want no block", out.String())
	}
}

func TestCoopStopLooseOwnerQuestionTextClaimDoesNotProveSend(t *testing.T) {
	looseQuestionStopRoot(t, true)
	message := "Sent with amq send --to user --kind question.\nShould I merge?"
	if got := callLooseQuestionStop(t, message, "session-a", false); !strings.Contains(got, `"decision":"block"`) {
		t.Fatalf("text-only filing claim = %q; want block without a sent record", got)
	}
}

func TestCoopStopLooseOwnerQuestionPrunesStaleMarkers(t *testing.T) {
	root := looseQuestionStopRoot(t, true)
	stale := time.Now().Add(-25 * time.Hour)
	for _, session := range []string{"session-a", "session-b"} {
		path := looseQuestionMarkerPath(root, "claude", session, "")
		if err := os.WriteFile(path, []byte(`{"schema":1,"nudged":true}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, stale, stale); err != nil {
			t.Fatal(err)
		}
	}
	if got := callLooseQuestionStop(t, "Should I merge?", "session-a", false); !strings.Contains(got, `"decision":"block"`) {
		t.Fatalf("stop with stale marker = %q; want a fresh block", got)
	}
	if _, err := os.Stat(looseQuestionMarkerPath(root, "claude", "session-b", "")); !os.IsNotExist(err) {
		t.Fatalf("other stale marker still exists: %v", err)
	}
}

func TestCoopStopLooseOwnerQuestionMarkerIsPerSession(t *testing.T) {
	looseQuestionStopRoot(t, true)
	for _, session := range []string{"session-a", "session-b"} {
		if got := callLooseQuestionStop(t, "Do you want me to merge?", session, false); !strings.Contains(got, `"decision":"block"`) {
			t.Fatalf("%s first stop = %q; want block", session, got)
		}
	}
	for _, session := range []string{"session-a", "session-b"} {
		if got := callLooseQuestionStop(t, "Do you want me to merge?", session, false); got != "" {
			t.Fatalf("%s second stop = %q; want pass", session, got)
		}
	}
}
