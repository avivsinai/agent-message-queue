//go:build !windows

package launchapi

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	internallaunch "github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestDefaultPrepareAdapterAgy(t *testing.T) {
	adapter := defaultPrepareAdapter(internallaunch.AgyProvider, "agy")
	if adapter == nil || adapter.Name() != internallaunch.AgyProvider {
		t.Fatalf("default agy adapter = %#v", adapter)
	}
}

func TestPrepareApplyAgyParticipant(t *testing.T) {
	fixture := newPublicPrepareFixture(t, false)
	executable := filepath.Join(fixture.root, "agy")
	script := `#!/bin/sh
if [ "$1" = "--version" ]; then echo 1.5.20; exit 0; fi
if [ "$1" = "--help" ]; then echo '--conversation <id> --input-format <format> --output-format <format>'; exit 0; fi
if [ "$1" = "--input-format" ]; then
  echo '{"event":"init","conversation_id":"019c5a10-75d8-7eef-8db7-5ee77f70e7a6","init":{"model":"gemini-3-pro"}}'
  exit 0
fi
exit 0
`
	if err := os.WriteFile(executable, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	fixture.request.Intent.Participants = []ParticipantV1{{
		Handle: "agy-lead", Runnable: true, Executable: executable,
		Args: []string{"--model", "gemini-3-pro"}, ResumePolicy: ResumePolicyFresh,
		Cwd:       &WorkingDirectoryV1{Kind: WorkingDirectoryAbsolute, Path: fixture.siblingCwd},
		Execution: &ExecutionOptionsV1{Wake: WakeOptionsV1{Mode: WakeEnabled}},
	}}
	result, err := Prepare(context.Background(), fixture.request)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome == PrepareOutcomeUnsupported {
		t.Fatalf("agy Prepare unsupported: %+v", result)
	}
	if len(result.Preview.Participants) != 1 || result.Preview.Participants[0].Command == nil {
		t.Fatalf("agy preview = %+v", result.Preview.Participants)
	}
	argv := result.Preview.Participants[0].Command.Argv
	if !slices.Contains(argv, "--conversation") || !slices.Contains(argv, "${conversation_id}") {
		t.Fatalf("agy prepared argv = %v", argv)
	}
	decisions := make([]DecisionV1, 0, len(result.RequiredActions))
	for _, action := range result.RequiredActions {
		if action.Kind != RequiredActionTrustConfirmation {
			t.Fatalf("unexpected agy launch choice: %+v", action)
		}
		decisions = append(decisions, DecisionV1{ActionID: action.ActionID, Choice: DecisionTrustExactSubject})
	}
	applied, err := Apply(context.Background(), ApplyRequestV1{RequestVersion: RequestVersionV1, Prepare: fixture.request,
		SubjectSchema: result.SubjectSchema, SubjectDigest: result.SubjectDigest, Decisions: decisions})
	if err != nil {
		t.Fatal(err)
	}
	if applied.Outcome != "action_required" || applied.ReasonCode != "commands_emitted" || len(applied.Commands) != 1 {
		t.Fatalf("agy Apply result = %+v", applied)
	}
	command := applied.Commands[0].Argv
	for _, want := range []string{executable, "--model", "gemini-3-pro", "--conversation", "__AMQ_CONVERSATION_ID__"} {
		if !slices.Contains(command, want) {
			t.Fatalf("agy emitted command %v lacks %q", command, want)
		}
	}
}
