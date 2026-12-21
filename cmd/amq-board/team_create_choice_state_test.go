package main

import (
	"bytes"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

// Regression for review T1/T2: choice authorization happens before every stage.
func testTeamCreateChoiceStateMatrix(t *testing.T, group string) {
	states := []string{
		board.OwnerActionPending, teamSessionCreating, teamSessionCreated, teamSetupPreview,
		teamSetupApplying, teamSetupApplied, teamLaunchPrepared, teamLaunchAborting,
		teamLaunchApplying, teamApplied, teamMissionSending, teamMissionSent, teamComplete, teamRefused,
	}
	choices := []string{"accept_degraded", "abort", "deny", "trust_exact_subject", "future_unknown"}
	selected := map[string]bool{}
	for _, state := range strings.Split(group, ",") {
		selected[state] = true
	}
	for _, state := range states {
		if len(selected) > 0 && !selected[state] {
			continue
		}
		f := newTeamCreateTestEnvWithMode(t, "")
		for _, choice := range choices {
			t.Run(state+"/"+choice, func(t *testing.T) {
				answer := f.answer
				actionID := fnv.New64a()
				_, _ = actionID.Write([]byte(state + "/" + choice))
				answer.ActionID = fmt.Sprintf("A-%08x-%012x", time.Now().Unix()/60, actionID.Sum64()&0xffffffffffff)
				answer.Item = "launch-choice"
				answer.Option = choice
				if _, found, err := f.store.ReserveOwnerAction(answer, state); err != nil || found {
					t.Fatalf("reserve %s: found=%t error=%v", state, found, err)
				}
				before, found, err := f.store.LookupOwnerAction(answer)
				if err != nil || !found {
					t.Fatalf("saved %s: found=%t error=%v", state, found, err)
				}
				evidencePath := filepath.Join(f.evidence, "calls.ndjson")
				beforeEvidence, err := os.ReadFile(evidencePath)
				if err != nil {
					t.Fatal(err)
				}
				operations := newTeamTestOperations(t, f.base, true, &f.applyCall)
				f.plan.Launcher = "tmux"
				if state == teamLaunchPrepared || state == teamLaunchAborting {
					request, err := teamPrepareRequest(f.plan, f.store, f.env)
					if err != nil {
						t.Fatal(err)
					}
					prepared, err := operations.prepare(t.Context(), request)
					if err != nil {
						t.Fatal(err)
					}
					preparedChoices, err := teamLaunchChoices(prepared)
					if err != nil || len(preparedChoices) != 1 {
						t.Fatalf("prepared choices = %+v, error=%v", preparedChoices, err)
					}
					f.plan.SubjectDigest = prepared.SubjectDigest
					f.plan.Choices = preparedChoices
					answer.Item = preparedChoices[0].ActionID
				}
				applyCallsBefore := f.applyCall
				result := continueTeamCreate(t.Context(), f.store, f.env, before, answer, f.plan, operations)
				after, _, _ := f.store.LookupOwnerAction(answer)
				allowed := state == teamLaunchPrepared && (choice == "accept_degraded" || choice == "abort") || state == teamLaunchAborting && choice == "abort"
				if !allowed {
					afterEvidence, readErr := os.ReadFile(evidencePath)
					if result.Reason == "" || !reflect.DeepEqual(after, before) || f.applyCall != applyCallsBefore || readErr != nil || !bytes.Equal(afterEvidence, beforeEvidence) {
						t.Fatalf("refusal wrote: result=%+v before=%+v after=%+v applies=%d evidence changed=%t read=%v", result, before, after, f.applyCall-applyCallsBefore, !bytes.Equal(afterEvidence, beforeEvidence), readErr)
					}
					return
				}
				if choice == "accept_degraded" && f.applyCall != applyCallsBefore+1 {
					t.Fatalf("allowed choice did not apply: %+v, applies=%d", result, f.applyCall-applyCallsBefore)
				}
				if choice == "abort" && (after.State != teamRefused || !after.Terminal) {
					t.Fatalf("allowed Abort state = %+v, result=%+v", after, result)
				}
			})
		}
	}
}

func TestTeamCreateChoiceStateMatrixEarly(t *testing.T) {
	testTeamCreateChoiceStateMatrix(t, "pending,session-create,session-created,setup-preview,setup-apply")
}

func TestTeamCreateChoiceStateMatrixSetup(t *testing.T) {
	testTeamCreateChoiceStateMatrix(t, "setup-applied,launch-prepared,launch-aborting,launch-apply")
}

func TestTeamCreateChoiceStateMatrixCompletion(t *testing.T) {
	testTeamCreateChoiceStateMatrix(t, "applied,mission-sending,mission-sent,complete,refused")
}
