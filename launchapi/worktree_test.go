package launchapi

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestLaunchIntentWorktreeSelectsTheWorkingDirectory(t *testing.T) {
	intent := LaunchIntentV1{IntentVersion: IntentVersionV1, Participants: []ParticipantV1{{
		Handle: "coder", Runnable: true, Executable: "claude", ResumePolicy: ResumePolicyFresh,
		Execution: &ExecutionOptionsV1{Wake: WakeOptionsV1{Mode: WakeEnabled}},
		Worktree:  &WorktreeV1{Path: ".worktrees/coder", Base: "HEAD"},
	}}}
	raw, err := MarshalLaunchIntentV1(intent)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(`"cwd"`)) {
		t.Fatalf("worktree also emitted cwd: %s", raw)
	}
	decoded, err := DecodeLaunchIntentV1(raw)
	if err != nil {
		t.Fatal(err)
	}
	participant := decoded.Participants[0]
	if participant.Worktree == nil || participant.Worktree.Path != ".worktrees/coder" {
		t.Fatalf("decoded worktree = %+v", participant.Worktree)
	}
	internal := toInternalWorktree(participant.Worktree)
	if internal == nil || internal.Path != participant.Worktree.Path || internal.Base != "HEAD" {
		t.Fatalf("internal worktree declaration = %+v", internal)
	}
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(fields["participants"]), `"cwd"`) {
		t.Fatalf("serialized participant contains a second working directory: %s", fields["participants"])
	}
}
