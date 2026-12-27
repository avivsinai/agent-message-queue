package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

// The controller proof replaces only typed launch operations. Queue init,
// session creation, setup, setup apply, and owner delivery use the real CLI.
// No provider or terminal process is started. The action is submitted in
// process, as amq team new does; the served board only supplies public faces.
func realTeamCreateProof(ctx context.Context, t *testing.T, f teamRealCLIFixture) {
	t.Helper()
	f.state.Input.Results[0].Result.AMQ = &board.AMQContext{Sessions: []board.SessionInfo{{Name: "operations"}}}
	f.state.Input.Results[0].Result.Roster = []board.RosterEntry{{Session: "operations", Handle: "dispatch", Role: "coordinator", ValidHandle: true}}
	if err := f.store.Commit(ctx, board.Acquisition{ProjectID: f.state.ProjectID, Input: f.state.Input}); err != nil {
		t.Fatal(err)
	}
	f.state, _ = f.store.ReadContext(ctx)
	startVersion := string(runRealTeamCLI(ctx, t, f, "--version"))
	versionMatches := func(ctx context.Context) bool {
		out, err := f.env.Run.Run(ctx, f.base, []string{"amq", "--version"})
		return err == nil && len(out) > 0 && bytes.Equal(out, []byte(startVersion))
	}
	live := board.Live{
		Ctx: ctx, WriteToken: "fixture-write-authority",
		Submit: func(ctx context.Context, q board.AnswerRequest) board.AnswerResult {
			var selection struct{ Repository string }
			_ = json.Unmarshal([]byte(q.Payload), &selection)
			var result board.AnswerResult
			err := f.store.WithAnswerSnapshot(ctx, func(state board.Snapshot) {
				operations := newTeamTestOperations(t, f.base, selection.Repository == "choice" || selection.Repository == "ui-choice" || selection.Repository == "ui-abort", new(int))
				operations.confirmedTrust = false
				prepare := operations.prepare
				operations.prepare = func(ctx context.Context, request launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, error) {
					prepared, err := prepare(ctx, request)
					if err == nil && request.Target.Session == "alpha-real" {
						prepared.RequiredActions = []launchapi.RequiredActionV1{{ActionID: "sha256:" + strings.Repeat("1", 64),
							Kind: launchapi.RequiredActionTrustConfirmation, ReasonCode: "trust_confirmation_required",
							AllowedDecisions: []launchapi.DecisionChoiceV1{launchapi.DecisionTrustExactSubject, launchapi.DecisionDeny}}}
						prepared.Outcome = teamTestPrepareOutcome(prepared.RequiredActions)
					}
					return prepared, err
				}
				result = submitTeamCreate(ctx, f.store, f.env, state, q, operations, versionMatches)
			})
			if err != nil {
				return board.AnswerResult{Reason: "the published board or action lock is unavailable"}
			}
			return result
		},
		Load: func() (board.FileConfig, []string) { return loadConfig(f.env.Dir) },
		Build: func(ctx context.Context, cfg board.FileConfig) board.Model {
			state, err := f.store.ReadContext(ctx)
			if err != nil {
				t.Fatal(err)
			}
			return state.Project(cfg.Board, f.env.Now(), f.store.ProjectID)
		},
		Now: f.env.Now, Logf: func(string, ...any) {},
	}
	live.Refresh(ctx)
	_, warnings := live.Load()
	if len(warnings) == 0 {
		t.Fatal("fixture needs an independent, unrelated board warning")
	}
	const readToken = "fixture-read-authority"
	ts := httptest.NewUnstartedServer(nil)
	authority := ts.Listener.Addr().String()
	ts.Config.Handler = live.Handler(readToken, authority)
	ts.Start()
	t.Cleanup(ts.Close)
	if ts.URL != "http://"+authority {
		t.Fatalf("unexpected fixture origin %q", ts.URL)
	}
	client := &http.Client{Timeout: 90 * time.Second}
	actionResponses := map[string][]byte{}
	// submit keeps every result as a public face; refused means no message and not OK.
	submit := func(q board.AnswerRequest, wantRefused bool) board.AnswerResult {
		t.Helper()
		result := live.Submit(ctx, q)
		raw, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		if refused := !result.OK && result.ID == ""; refused != wantRefused || result.Indeterminate || result.CheckThread != "" {
			t.Fatalf("%s %s: refused=%t, result=%s", q.Action, q.ActionID, refused, raw)
		}
		actionResponses[fmt.Sprintf("action/%s/%d", q.ActionID, len(actionResponses))] = raw
		if result.ActionID != q.ActionID {
			t.Fatalf("response action mismatch: %s, %+v", q.ActionID, result)
		}
		return result
	}
	start := uint64(time.Now().Unix() / 60)
	makeRequest := func(name, repository string, n uint64) board.AnswerRequest {
		request := board.TeamCreateRequest{SchemaVersion: 1, Name: name, Repository: repository, Mission: "Preserve the exact mission for " + name + ".\nReport the evidence.", Coders: []board.TeamCreateCoder{{Model: "standard"}}}
		payload, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		return board.AnswerRequest{Action: board.ActionTeamCreate, ActionID: fmt.Sprintf("A-%08x-%012x", start, n), Payload: string(payload)}
	}
	first := makeRequest("alpha-real", "example", 1)
	firstResult := submit(first, true)
	if len(firstResult.Choices) != 1 || firstResult.Indeterminate {
		t.Fatalf("real Start choices = %+v", firstResult)
	}
	first.Item, first.Option = firstResult.Choices[0].ActionID, string(launchapi.DecisionTrustExactSubject)
	firstResult = submit(first, false)
	if firstResult.ID == "" || firstResult.Recipient != "alpha-real-lead" || firstResult.Indeterminate {
		t.Fatalf("real trusted Start = %+v", firstResult)
	}
	if replay := submit(first, false); !replay.Replayed || replay.ID != firstResult.ID || replay.Thread != firstResult.Thread {
		t.Fatalf("real replay = %+v, first = %+v", replay, firstResult)
	}
	firstRecord, found, err := f.store.LookupOwnerAction(first)
	if err != nil || !found || !firstRecord.Terminal || firstRecord.State != teamComplete {
		t.Fatalf("real terminal record = %+v, found=%t, err=%v", firstRecord, found, err)
	}
	var firstRequest board.TeamCreateRequest
	if err := json.Unmarshal([]byte(first.Payload), &firstRequest); err != nil {
		t.Fatal(err)
	}
	briefText, briefErr := teamLeadBrief(firstRequest, board.TeamCoordinator{Session: "operations", Handle: "dispatch"})
	if briefErr != nil {
		t.Fatal(briefErr)
	}
	brief, _ := json.Marshal(briefText)
	mission, err := f.env.Run.Run(ctx, f.base, []string{"amq", "read", "--root", filepath.Join(f.base, "alpha-real"), "--me", "alpha-real-lead", "--id", firstResult.ID, "--json"})
	if err != nil || !bytes.Contains(mission, brief[1:len(brief)-1]) {
		t.Fatalf("real Mission read = %s, error=%v", mission, err)
	}

	choice := makeRequest("choice-abort", "choice", 2)
	choiceResult := submit(choice, true)
	if choiceResult.Indeterminate || len(choiceResult.Choices) != 1 {
		t.Fatalf("real required choice = %+v", choiceResult)
	}
	choice.Item = choiceResult.Choices[0].ActionID
	choice.Option = string(launchapi.DecisionAbort)
	aborted := submit(choice, true)
	if aborted.Reason == "" || aborted.Indeterminate || aborted.Replayed {
		t.Fatalf("real abort = %+v", aborted)
	}
	savedAbort, found, err := f.store.LookupOwnerAction(choice)
	if err != nil || !found || !savedAbort.Terminal || savedAbort.State != teamRefused {
		t.Fatalf("saved abort = %+v, found=%t, err=%v", savedAbort, found, err)
	}
	if replay := submit(choice, true); !replay.Replayed || replay.Reason != aborted.Reason {
		t.Fatalf("abort replay = %+v, first=%+v", replay, aborted)
	}

	plan, err := decodeTeamCreatePlan(firstRecord.Payload, firstRequest, f.store)
	if err != nil {
		t.Fatalf("decode the saved private plan: %v", err)
	}
	faces, err := collectTeamCreatePublicFaces(ctx, t, f, client, ts.URL, readToken, &live, actionResponses)
	if err != nil {
		t.Fatal(err)
	}
	assertTeamCreatePublicFaces(t, plan, faces)

	stored, err := team.List(f.base)
	if err != nil || len(stored) != 1 || stored[0].Name != "alpha-real" || stored[0].Lead.Handle != "alpha-real-lead" || len(stored[0].Coders) != 1 || stored[0].Coders[0].Handle != "alpha-real-1" {
		t.Fatalf("real Team records = %+v, err=%v", stored, err)
	}
}

func runRealTeamCLI(ctx context.Context, t *testing.T, f teamRealCLIFixture, args ...string) []byte {
	t.Helper()
	out, err := f.env.Run.Run(ctx, f.base, append([]string{"amq"}, args...))
	if err != nil {
		t.Fatalf("amq %s: %v", strings.Join(args, " "), err)
	}
	return out
}

func mustTeamProofJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestTeamCreateRealCLI(t *testing.T) {
	// Fail inside the real fixture before the package timeout loses the step.
	ctx, cancel := context.WithTimeout(t.Context(), 9*time.Minute)
	t.Cleanup(cancel)
	realTeamCreateProof(ctx, t, newTeamRealCLIFixture(t))
}
