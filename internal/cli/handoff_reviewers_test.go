package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestHandoffSelectsFreeAllowedReviewerAndReusesIt(t *testing.T) {
	root := filepath.Join(t.TempDir(), "queue")
	publishReviewerBoard(t, root, false)
	args := []string{"--root", root, "--me", "builder", "--id", "assignment", "--commit", strings.Repeat("a", 40), "--body", "ready"}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStderr := os.Stderr
	os.Stderr = w
	err = runHandoff(args)
	_ = w.Close()
	os.Stderr = oldStderr
	var stderr bytes.Buffer
	_, _ = stderr.ReadFrom(r)
	if err != nil {
		t.Fatalf("automatic handoff: %v; %s", err, stderr.String())
	}
	for _, want := range []string{"Selected reviewer codex-lead: 0 open review obligations", "agy: 1 open review obligations", "builder: builder", "claude: work requester", "codex: blocking dialog"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr lacks %q: %s", want, stderr.String())
		}
	}
	msgs := sentMessages(t, root, "builder")
	if len(msgs) != 1 || len(msgs[0].To) != 1 || msgs[0].To[0] != "codex-lead" || msgs[0].Kind != format.KindReviewRequest {
		t.Fatalf("selected outgoing review = %+v", msgs)
	}

	// A retry keeps the delivered reviewer even when its later capacity is bad.
	if err := os.RemoveAll(filepath.Join(root, "extensions", "board")); err != nil {
		t.Fatal(err)
	}
	if err := runHandoff(args); err != nil {
		t.Fatalf("retry with no current board: %v", err)
	}
	if got := sentMessages(t, root, "builder"); len(got) != 1 {
		t.Fatalf("retry sent another review: %+v", got)
	}
}

func TestHandoffRefusesWhenEveryAllowedReviewerIsExcluded(t *testing.T) {
	root := filepath.Join(t.TempDir(), "queue")
	publishReviewerBoard(t, root, false)
	args := []string{"--root", root, "--me", "builder", "--id", "assignment", "--commit", strings.Repeat("a", 40), "--body", "ready"}
	writeTestContext(t, root, `{"dispatch":{"reviewers":["builder","claude","codex"]}}`)
	stderr, err := captureHandoffStderr(t, args)
	if code := GetExitCode(err); code != ExitActionRequired {
		t.Fatalf("all-excluded error = %v (exit %d)", err, code)
	}
	for _, want := range []string{"builder: builder", "claude: work requester", "codex: blocking dialog"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q: %s", want, stderr)
		}
	}
	if got := len(sentMessages(t, root, "builder")); got != 0 {
		t.Fatalf("refusal wrote %d reviews", got)
	}
}

func TestHandoffReviewerPoolRefusalsAndCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name    string
		config  string
		prepare func(*testing.T, string)
		want    string
	}{
		{name: "empty pool", config: `{"dispatch":{"reviewers":[]}}`, want: "dispatch.reviewers is empty"},
		{name: "malformed pool", config: `{"dispatch":{"reviewers":"agy"}}`, want: "dispatch.reviewers"},
		{name: "missing board", prepare: func(t *testing.T, root string) {
			if err := os.RemoveAll(filepath.Join(root, "extensions", "board")); err != nil {
				t.Fatal(err)
			}
		}, want: "board"},
		{name: "stale board", want: "stale"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "queue")
			publishReviewerBoard(t, root, tc.name == "stale board")
			if tc.config != "" {
				writeTestContext(t, root, tc.config)
			}
			if tc.prepare != nil {
				tc.prepare(t, root)
			}
			_, err := captureHandoffStderr(t, []string{"--root", root, "--me", "builder", "--id", "assignment", "--commit", strings.Repeat("a", 40), "--body", "ready"})
			if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v (exit %d), want %q", err, GetExitCode(err), tc.want)
			}
			if got := len(sentMessages(t, root, "builder")); got != 0 {
				t.Fatalf("refusal wrote %d reviews", got)
			}
		})
	}

	t.Run("explicit blocked reviewer only warns", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "queue")
		publishReviewerBoard(t, root, false)
		stderr, err := captureHandoffStderr(t, []string{"--root", root, "--me", "builder", "--id", "assignment", "--to", "codex", "--commit", strings.Repeat("a", 40), "--body", "ready"})
		if err != nil || !strings.Contains(stderr, "reviewer capacity warning: codex: blocking dialog") {
			t.Fatalf("explicit handoff = %v; stderr = %s", err, stderr)
		}
		if got := sentMessages(t, root, "builder"); len(got) != 1 || got[0].To[0] != "codex" {
			t.Fatalf("explicit target review = %+v", got)
		}
	})

	t.Run("explicit target outside pool", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "queue")
		publishReviewerBoard(t, root, false)
		_, err := captureHandoffStderr(t, []string{"--root", root, "--me", "builder", "--id", "assignment", "--to", "outsider", "--commit", strings.Repeat("a", 40), "--body", "ready"})
		if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "outside dispatch.reviewers") {
			t.Fatalf("outside-pool error = %v", err)
		}
	})
}

func captureHandoffStderr(t *testing.T, args []string) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	runErr := runHandoff(args)
	_ = w.Close()
	os.Stderr = old
	var out bytes.Buffer
	_, _ = out.ReadFrom(r)
	return out.String(), runErr
}

func writeTestContext(t *testing.T, root, raw string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
}

func publishReviewerBoard(t *testing.T, root string, stale bool) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	if err := os.MkdirAll(filepath.Join(root, "meta"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{"builder", "claude", "codex-lead", "codex", "agy"} {
		if err := fsq.EnsureAgentDirs(root, agent); err != nil {
			t.Fatal(err)
		}
	}
	writeTestContext(t, root, `{"dispatch":{"reviewers":["builder","claude","codex-lead","codex","agy"]}}`)
	writeQueuedTestMessage(t, root, thread.Entry{ID: "assignment", From: "claude", To: []string{"builder"}, Thread: "work/example", Kind: "todo", Created: now.Add(-time.Minute).Format(time.RFC3339Nano), Context: map[string]any{"bead": "example"}})
	writeQueuedTestMessage(t, root, thread.Entry{ID: "existing-review", From: "builder", To: []string{"agy"}, Thread: "work/other", Kind: "review_request", Created: now.Add(-time.Minute).Format(time.RFC3339Nano), Context: map[string]any{"commit": strings.Repeat("b", 40), "bead": "other"}})
	identity, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(t.TempDir(), "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".amq", "board-host-id"), []byte("0123456789abcdef0123456789abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(root, identity, "0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	initial, err := store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	roster := make([]board.RosterEntry, 0, 5)
	for _, handle := range []string{"builder", "claude", "codex-lead", "codex", "agy"} {
		entry := board.RosterEntry{Session: sessionRootName(root), Handle: handle, ValidHandle: true, Counted: true, PresenceSource: "notifier_live", LastReadAt: now}
		if handle == "codex" {
			entry.Dialog = &board.RosterDialog{State: "open", What: "permission"}
		}
		roster = append(roster, entry)
	}
	observedAt := now
	if stale {
		observedAt = now.Add(-board.FreshnessWindow(board.DefaultConfig()) - time.Hour)
	}
	acquisition := board.Acquisition{ProjectID: initial.ProjectID, Input: board.Input{Dir: root, Now: now, Config: board.DefaultConfig(), Results: []board.NamedResult{{Name: "amq", Result: board.Result{Status: board.StatusOK, ObservedAt: observedAt, AMQ: &board.AMQContext{Sessions: []board.SessionInfo{{Name: sessionRootName(root), Path: root}}}, Roster: roster}}}}}
	for _, id := range []string{"assignment", "existing-review"} {
		raw, err := os.ReadFile(filepath.Join(root, "agents", map[string]string{"assignment": "builder", "existing-review": "agy"}[id], "inbox", "new", id+".md"))
		if err != nil {
			t.Fatal(err)
		}
		message, err := format.ParseMessage(raw)
		if err != nil {
			t.Fatal(err)
		}
		entry := headerTestEntry(message.Header, message.Body)
		evidence, err := json.Marshal(entry)
		digest := sha256.Sum256(evidence)
		acquisition.Messages = append(acquisition.Messages, board.MessageFromEntry(root, root, sessionRootName(root), entry, hex.EncodeToString(digest[:])))
		if err != nil {
			t.Fatal(err)
		}
		acquisition.Evidence = append(acquisition.Evidence, evidence)
	}
	if err := store.Commit(t.Context(), acquisition); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
}

func headerTestEntry(hdr format.Header, body string) thread.Entry {
	return thread.Entry{ID: hdr.ID, Thread: hdr.Thread, From: hdr.From, To: hdr.To, Subject: hdr.Subject, Kind: hdr.Kind, Body: body, Created: hdr.Created, Context: hdr.Context}
}

func writeQueuedTestMessage(t *testing.T, root string, entry thread.Entry) {
	t.Helper()
	raw, err := (format.Message{Header: format.Header{ID: entry.ID, From: entry.From, To: entry.To, Thread: entry.Thread, Kind: entry.Kind, Created: entry.Created, Context: entry.Context}, Body: entry.Body}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "agents", entry.To[0], "inbox", "new", entry.ID+".md")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func sentMessages(t *testing.T, root, agent string) []format.Header {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(root, "agents", agent, "outbox", "sent", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	var out []format.Header
	for _, path := range matches {
		hdr, err := format.ReadHeaderFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Kind == format.KindReviewRequest {
			out = append(out, hdr)
		}
	}
	return out
}

func sessionRootName(root string) string {
	return ""
}
