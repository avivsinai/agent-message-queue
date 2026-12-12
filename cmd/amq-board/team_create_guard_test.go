package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

func teamGuardTreeDigest(t *testing.T, root string) string {
	t.Helper()
	hash := sha256.New()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(hash, "%s|%s\n", rel, info.Mode())
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			_, _ = hash.Write(data)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", hash.Sum(nil))
}

func TestTeamCreateAgentEnvironmentGets403WithoutWrites(t *testing.T) {
	for _, marker := range []string{"AM_ME", sessionguard.ClaudeSessionEnv, sessionguard.ClaudeHostSessionEnv, sessionguard.ClaudeChildSessionEnv, sessionguard.AIAgentEnv, sessionguard.CodexThreadEnv, sessionguard.ClaudeEnv, sessionguard.PiSessionEnv, sessionguard.ManagedSessionEnv, "AM_ROOT"} {
		t.Run(marker, func(t *testing.T) {
			f := newTeamCreateTestEnvWithMode(t, "")
			value := "agent-session"
			if marker == "AM_ROOT" {
				value = filepath.Dir(f.base)
			}
			t.Setenv(marker, value)
			home, err := os.UserHomeDir()
			if err != nil {
				t.Fatal(err)
			}
			beforeBase, beforeHome := teamGuardTreeDigest(t, f.base), teamGuardTreeDigest(t, home)
			operations := newTeamTestOperations(t, f.base, false, &f.applyCall)
			live := board.Live{WriteToken: "fixture-write", Submit: func(ctx context.Context, q board.AnswerRequest) board.AnswerResult {
				return submitTeamCreate(ctx, f.store, f.env, f.state, q, operations, func(context.Context) bool { return true })
			}}
			const host = "127.0.0.1:8080"
			body, err := json.Marshal(map[string]string{"action": f.answer.Action, "action_id": f.answer.ActionID, "payload": f.answer.Payload})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "http://"+host+"/read/actions", bytes.NewReader(body))
			req.Header.Set("Origin", "http://"+host)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-AMQ-Write-Token", live.WriteToken)
			response := httptest.NewRecorder()
			live.Handler("read", host).ServeHTTP(response, req)
			if response.Code != http.StatusForbidden {
				t.Fatalf("agent marker HTTP status = %d, body=%s", response.Code, response.Body.String())
			}
			var result board.AnswerResult
			if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if result.Outcome != "owner_proof_refused" || result.ID != "" {
				t.Fatalf("agent marker result = %+v", result)
			}
			if _, found, err := f.store.LookupOwnerAction(f.answer); err != nil || found {
				t.Fatalf("agent marker reserved an action: found=%t, error=%v", found, err)
			}
			if _, err := os.Stat(filepath.Join(f.base, f.request.Name)); !os.IsNotExist(err) {
				t.Fatalf("agent marker created a session: %v", err)
			}
			if f.applyCall != 0 {
				t.Fatalf("agent marker launched %d times", f.applyCall)
			}
			afterBase, afterHome := teamGuardTreeDigest(t, f.base), teamGuardTreeDigest(t, home)
			if beforeBase != afterBase || beforeHome != afterHome {
				t.Fatalf("agent marker changed files\nbase before=%s after=%s\nHOME before=%s after=%s", beforeBase, afterBase, beforeHome, afterHome)
			}
		})
	}
}
