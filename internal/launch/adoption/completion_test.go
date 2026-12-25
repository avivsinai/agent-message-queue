package adoption

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/sessionlog"
)

// A metadata fold must not commit a proof after the source changes at EOF.
func requireClaudeRefusal(t *testing.T, err error, code string) {
	t.Helper()
	var refusal *launch.NativeConversationRefusalError
	if !errors.As(err, &refusal) || refusal.Code != code {
		t.Fatalf("refusal = %v, want %s", err, code)
	}
}

func TestMetadataProofRefusesFileChangedBeforeEntry(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "source.jsonl")
	if err := os.WriteFile(path, []byte("{\"type\":\"open\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := fsq.StableFileIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, filepath.Join(dir, "old.jsonl")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{\"type\":\"open\"}\n{\"type\":\"done\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	folded := false
	err = foldMetadataTail(context.Background(), path, before, func(state sessionlog.State, raw string) (sessionlog.State, error) {
		folded = true
		if strings.Contains(raw, "open") {
			state.Open = &sessionlog.Turn{ID: "fixture"}
		}
		if strings.Contains(raw, "done") {
			state.Open = nil
			state.Last = &sessionlog.Turn{ID: "fixture", End: sessionlog.EndDone}
		}
		return state, nil
	})
	requireClaudeRefusal(t, err, launch.NativeAdoptionSourceUnreadable)
	if folded {
		t.Fatal("fold read data from a different source file")
	}
}

func TestMetadataProofRefusesCompletionWithoutOpenedTurn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.jsonl")
	if err := os.WriteFile(path, []byte("{\"type\":\"done\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := foldMetadataTail(context.Background(), path, "", func(state sessionlog.State, raw string) (sessionlog.State, error) {
		state.Last = &sessionlog.Turn{ID: "fixture", End: sessionlog.EndDone}
		return state, nil
	})
	requireClaudeRefusal(t, err, launch.NativeAdoptionSourceIncomplete)
}

func TestMetadataProofRefusesFileChangedAtEOF(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.jsonl")
	if err := os.WriteFile(path, []byte("{\"type\":\"open\"}\n{\"type\":\"done\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mutated := false
	err := foldMetadataTail(context.Background(), path, "", func(state sessionlog.State, raw string) (sessionlog.State, error) {
		if strings.Contains(raw, "open") {
			state.Open = &sessionlog.Turn{ID: "fixture"}
		}
		if strings.Contains(raw, "done") {
			state.Open = nil
			state.Last = &sessionlog.Turn{ID: "fixture", End: sessionlog.EndDone}
			if !mutated {
				mutated = true
				file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := file.Write([]byte("{\"type\":\"late\"}\n")); err != nil {
					t.Fatal(err)
				}
				if err := file.Close(); err != nil {
					t.Fatal(err)
				}
			}
		}
		return state, nil
	})
	if !mutated {
		t.Fatal("fixture did not change the source")
	}
	requireClaudeRefusal(t, err, launch.NativeAdoptionSourceUnreadable)
}
