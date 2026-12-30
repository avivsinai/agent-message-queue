package source_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/board/source"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type questionRunner string

func (r questionRunner) Run(context.Context, string, []string) ([]byte, error) {
	return []byte(r), nil
}

func (r questionRunner) RunLimited(_ context.Context, _ string, _ []string, _ int) ([]byte, error) {
	return []byte(r), nil
}

// agent-message-queue-hy99: old unresolved mail from an asker made every
// newer owner question unanswerable even though unresolved rows cannot close it.
func TestCheckQuestionOpenIgnoresOnlyUnresolvedRowsOlderThanTheQuestion(t *testing.T) {
	const (
		openerID = "2026-12-30T12-00-00.000Z_pid10_00000001"
		base     = "/base"
	)
	for _, tc := range []struct {
		name    string
		missing thread.Unresolved
		wantErr bool
	}{
		{
			name: "old unresolved message from the asker does not refuse the answer",
			missing: thread.Unresolved{
				ID: "2026-12-29T12-00-00.000Z_pid11_00000002", Session: "s1", From: "asker", MissingRef: "gone",
			},
		},
		{
			name: "new unresolved message from the owner still refuses the answer",
			missing: thread.Unresolved{
				ID: "2026-12-30T12-00-01.000Z_pid12_00000003", Session: "s2", From: "user", MissingRef: "gone",
			},
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := json.Marshal(map[string]any{
				"schema":    source.ThreadOpenSchema,
				"base_root": base,
				"sessions":  []string{"s2"},
				"obligations": []any{map[string]any{
					"key":               "question-key",
					"thread":            "p2p/s1:asker__s2:user",
					"opener":            map[string]any{"id": openerID, "kind": "question"},
					"owed_by":           map[string]any{"handle": "user", "session": "s2"},
					"owed_by_kind":      "human",
					"reply_destination": map[string]any{"handle": "asker", "session": "s1"},
				}},
				"coverage": map[string]any{
					"skipped":            []any{},
					"unresolved_lineage": []thread.Unresolved{tc.missing},
					"ambiguous":          []any{},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			plan := board.QuestionPlan{Obligation: board.ObligationFacts{
				OpenerID: openerID, Thread: "p2p/s1:asker__s2:user", OwnerSession: "s2",
				Destination: &board.Destination{Handle: "asker", Session: "s1"},
			}}
			err = source.CheckQuestionOpen(context.Background(), board.Env{Run: questionRunner(data)}, base, plan)
			if tc.wantErr && (err == nil || err.Error() != "the question's current state could not be verified") {
				t.Fatalf("CheckQuestionOpen() error = %v, want unverified", err)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("CheckQuestionOpen() error = %v, want open", err)
			}
		})
	}
}
