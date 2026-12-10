package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func abortRealTeam(t *testing.T, f teamRealCLIFixture, q board.AnswerRequest, operations teamCreateOperations) board.AnswerResult {
	t.Helper()
	result := submitTeamCreate(t.Context(), f.store, f.env, f.state, q, operations, func(context.Context) bool { return true })
	if len(result.Choices) != 1 {
		t.Fatalf("team choices = %+v", result)
	}
	q.Item = result.Choices[0].ActionID
	q.Option = "abort"
	return submitTeamCreate(t.Context(), f.store, f.env, f.state, q, operations, func(context.Context) bool { return true })
}

func TestTeamCreateAbortRollsBackAndAllowsAnotherTeam(t *testing.T) {
	f, q, request, _ := realTeamRecoveryFixture(t)
	result := abortRealTeam(t, f, q, newTeamTestOperations(t, f.base, true, new(int)))
	if result.OK || !strings.Contains(result.Reason, "Nothing is left in example") {
		t.Fatalf("Abort = %+v", result)
	}
	for _, name := range teamDeclarationPaths {
		if _, err := os.Stat(filepath.Join(f.projects["example"], filepath.FromSlash(name))); !os.IsNotExist(err) {
			t.Errorf("Abort left %s: %v", name, err)
		}
	}
	request.Name = "delta"
	q = board.AnswerRequest{Action: board.ActionTeamCreate,
		ActionID: fmt.Sprintf("A-%08x-%012x", time.Now().Unix()/60, 2), Payload: string(mustTeamProofJSON(t, request))}
	result = submitTeamCreate(t.Context(), f.store, f.env, f.state, q, newTeamTestOperations(t, f.base, false, new(int)), func(context.Context) bool { return true })
	if result.ID == "" || result.Recipient != "delta-lead" {
		t.Fatalf("Start after Abort = %+v", result)
	}
}

func TestTeamCreateAbortPreservesChangedAndPreexistingAMQRC(t *testing.T) {
	for _, preexisting := range []bool{false, true} {
		t.Run(fmt.Sprintf("preexisting=%t", preexisting), func(t *testing.T) {
			f, q, request, _ := realTeamRecoveryFixture(t)
			path := filepath.Join(f.projects["example"], ".amqrc")
			var original []byte
			if preexisting {
				original = []byte(fmt.Sprintf("{\n  \"root\": %q\n}\n", filepath.Join(f.base, request.Name)))
				if err := os.WriteFile(path, original, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			result := submitTeamCreate(t.Context(), f.store, f.env, f.state, q, newTeamTestOperations(t, f.base, true, new(int)), func(context.Context) bool { return true })
			if len(result.Choices) != 1 {
				t.Fatalf("team choices = %+v", result)
			}
			if !preexisting {
				var err error
				original, err = os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				original = append(original, '\n')
				if err := os.WriteFile(path, original, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			q.Item = result.Choices[0].ActionID
			q.Option = "abort"
			result = submitTeamCreate(t.Context(), f.store, f.env, f.state, q, newTeamTestOperations(t, f.base, true, new(int)), func(context.Context) bool { return true })
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(after, original) || !strings.Contains(result.Reason, ".amqrc") {
				t.Fatalf("preserved .amqrc = %q, want %q, error=%v, Abort=%+v", after, original, err, result)
			}
			for _, name := range teamDeclarationPaths[1:] {
				if _, err := os.Stat(filepath.Join(f.projects["example"], filepath.FromSlash(name))); !os.IsNotExist(err) {
					t.Errorf("Abort left %s: %v", name, err)
				}
			}
		})
	}
}
