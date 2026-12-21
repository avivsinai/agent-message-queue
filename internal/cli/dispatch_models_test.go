package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/dispatch"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/team"
)

func TestDispatchLandRequiresConfirmedDifferentModel(t *testing.T) {
	for _, tc := range []struct {
		name, reviewer, reason string
		partial                bool
		missingCompanion       bool
	}{
		{"different", "model-b", "", false, false},
		{"same", "model-a", "review_model_same", false, false},
		{"unconfirmed", "", "review_model_unknown", false, false},
		{"partial", "model-b", "review_model_source_unavailable", true, false},
		{"missing_companion", "model-b", "review_model_source_unavailable", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearSendMailboxTestEnv(t)
			t.Setenv("HOME", t.TempDir())
			dir := t.TempDir()
			const builder, reviewer = "alpha-1", "alpha-lead"
			root := sessionRoot(t, dir, "alpha", builder, reviewer)
			base := filepath.Dir(root)
			configureSendTestRoot(t, base, builder, reviewer)
			pinSendSessionForTest(t, base, root, "alpha")
			configPath := filepath.Join(base, "meta", "config.json")
			if err := os.WriteFile(configPath, []byte(`{"agents":["alpha-1","alpha-lead"],"version":1,"dispatch":{"require_different_review_model":true}}`), 0600); err != nil {
				t.Fatal(err)
			}
			created := time.Now().UTC().Add(-time.Hour)
			declared := tc.reviewer
			if declared == "" {
				declared = "model-b"
			}
			record := team.Record{
				Schema: 1, Name: "alpha", Session: "alpha", Repo: dir, State: "open",
				SubjectDigest: "sha256:" + strings.Repeat("a", 64), CreatedUTC: created.Format(time.RFC3339),
				Lead:   team.Seat{Handle: reviewer, Program: "native", Model: declared, Worktree: dir},
				Coders: []team.Seat{{Handle: builder, Program: "native", Model: "model-a", Worktree: dir}},
			}
			if err := team.EnsureRecord(base, record); err != nil {
				t.Fatal(err)
			}
			assign := dispatchResult(t, root, dispatchTool, "assign", "item", "--me", reviewer, "--to", builder, "--body", "Build", "--tracker", "none")
			handoff := runSendJSONForTest(t, "--root", root, "--me", builder, "--to", reviewer, "--thread", assign.Thread,
				"--kind", "review_request", "--context", `{"handoff":{"commit":"`+landingTestHead+`"},"task_ref":"item"}`, "--body", "Review", "--json")
			goReview := runSendJSONForTest(t, "--root", root, "--me", reviewer, "--to", builder, "--thread", assign.Thread,
				"--refs", handoff["id"].(string), "--kind", "review_response", "--body", "GO "+landingTestHead, "--json")
			store := staleBoardStore(t, base)
			if err := store.Init(t.Context()); err != nil {
				t.Fatal(err)
			}
			initial, err := store.Read()
			if err != nil {
				t.Fatal(err)
			}
			home, err := amqhome.EnsureDir()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, "board-host-id"), []byte(store.HostID), 0600); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			result := board.Result{Status: board.StatusOK, ObservedAt: now, AMQ: &board.AMQContext{}}
			var observations []usage.ModelObservation
			for _, seat := range []team.Seat{record.Coders[0], record.Lead} {
				result.AMQ.Conversations = append(result.AMQ.Conversations, board.Conversation{Session: "alpha", Handle: seat.Handle, Provider: "native", ID: seat.Handle, State: "ready"})
				result.Roster = append(result.Roster, board.RosterEntry{Session: "alpha", Handle: seat.Handle, StartedAt: created})
				if seat.Handle == reviewer && tc.reviewer == "" {
					continue
				}
				observations = append(observations, usage.ModelObservation{Session: "alpha", Handle: seat.Handle, Harness: "native", ConversationID: seat.Handle, Model: seat.Model, At: created.Add(time.Minute)})
			}
			if tc.partial {
				result.Coverage.Skipped = 1
			}
			_, err = store.CommitState(t.Context(), board.Acquisition{
				ProjectID: initial.ProjectID,
				Input:     board.Input{Now: now, Results: []board.NamedResult{{Name: "amq", Result: result}}},
				Usage: &board.UsageView{
					Fleet:    []board.Usage{{Window: usage.Window5h, WindowTo: now}},
					Accounts: []board.AccountUsage{{Listed: true}},
				},
				ModelObservations: observations,
			})
			if err != nil {
				t.Fatal(err)
			}
			if tc.missingCompanion {
				t.Setenv("PATH", "")
			}
			forge := landingTestForge{state: "OPEN"}
			out, _, err := captureEnvOutput(t, func() error {
				args := []string{"land", "item", "--me", reviewer, "--root", root, "--pr", "7", "--head", landingTestHead, "--tracker", "none", "--json"}
				return dispatchWithTools(args, forge.run, func(dispatch.DispatchPR) error { return nil })
			})
			var landed dispatch.Result
			if e := json.Unmarshal([]byte(out), &landed); e != nil || landed.Landing == nil {
				t.Fatalf("land: %s, %v", out, err)
			}
			if tc.reason != "" {
				if exitcode.GetExitCode(err) != exitcode.ExitActionRequired || landed.Landing.Reason != tc.reason || forge.state != "OPEN" || landed.BusCommitted {
					t.Fatalf("refusal: %s, %v", out, err)
				}
			} else if err != nil || landed.Landing.Review != goReview["id"] || !landed.Landing.Finished || forge.state != "MERGED" {
				t.Fatalf("land: %s, %v", out, err)
			}
		})
	}
}
