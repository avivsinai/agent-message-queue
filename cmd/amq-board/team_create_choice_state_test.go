package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

// Regression for review T1/T2: choice authorization happens before every stage.
func TestTeamCreateChoiceStateMatrix(t *testing.T) {
	states := []string{
		board.OwnerActionPending, teamSessionCreating, teamSessionCreated, teamSetupPreview,
		teamSetupApplying, teamSetupApplied, teamLaunchPrepared, teamLaunchAborting,
		teamLaunchApplying, teamApplied, teamMissionSending, teamMissionSent, teamComplete, teamRefused,
	}
	choices := []string{"accept_degraded", "abort", "deny", "trust_exact_subject", "future_unknown"}
	for _, state := range states {
		for _, choice := range choices {
			t.Run(state+"/"+choice, func(t *testing.T) {
				f := newTeamCreateTestEnvWithMode(t, "")
				if _, found, err := f.store.ReserveOwnerAction(f.answer, state); err != nil || found {
					t.Fatalf("reserve %s: found=%t error=%v", state, found, err)
				}
				before, found, err := f.store.LookupOwnerAction(f.answer)
				if err != nil || !found {
					t.Fatalf("saved %s: found=%t error=%v", state, found, err)
				}
				evidencePath := filepath.Join(f.evidence, "calls.ndjson")
				beforeEvidence, err := os.ReadFile(evidencePath)
				if err != nil {
					t.Fatal(err)
				}
				operations := newTeamTestOperationsForRecovery(t, f.base, true, &f.applyCall, true)
				f.plan.Launcher = "tmux"
				answer := f.answer
				answer.Item = "launch-choice"
				answer.Option = choice
				if state == teamLaunchPrepared || state == teamLaunchAborting {
					request, err := teamPrepareRequest(f.plan, f.store, f.env)
					if err != nil {
						t.Fatal(err)
					}
					prepared, err := operations.prepare(t.Context(), request)
					if err != nil {
						t.Fatal(err)
					}
					preparedChoices, _, err := teamLaunchChoices(prepared)
					if err != nil || len(preparedChoices) != 1 {
						t.Fatalf("prepared choices = %+v, error=%v", preparedChoices, err)
					}
					f.plan.SubjectDigest = prepared.SubjectDigest
					f.plan.Choices = preparedChoices
					answer.Item = preparedChoices[0].ActionID
				}
				result := continueTeamCreate(t.Context(), f.store, f.env, before, answer, f.plan, operations)
				after, _, _ := f.store.LookupOwnerAction(answer)
				allowed := state == teamLaunchPrepared && (choice == "accept_degraded" || choice == "abort") || state == teamLaunchAborting && choice == "abort"
				if !allowed {
					afterEvidence, readErr := os.ReadFile(evidencePath)
					if result.Reason == "" || !reflect.DeepEqual(after, before) || f.applyCall != 0 || readErr != nil || !bytes.Equal(afterEvidence, beforeEvidence) {
						t.Fatalf("refusal wrote: result=%+v before=%+v after=%+v applies=%d evidence changed=%t read=%v", result, before, after, f.applyCall, !bytes.Equal(afterEvidence, beforeEvidence), readErr)
					}
					return
				}
				if choice == "accept_degraded" && f.applyCall != 1 {
					t.Fatalf("allowed choice did not apply: %+v, applies=%d", result, f.applyCall)
				}
				if choice == "abort" && (after.State != teamRefused || !after.Terminal) {
					t.Fatalf("allowed Abort state = %+v, result=%+v", after, result)
				}
			})
		}
	}
}
