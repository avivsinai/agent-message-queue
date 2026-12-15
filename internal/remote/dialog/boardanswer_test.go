package dialog_test

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
)

func boardRequestDigest(t *testing.T, dir, id string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "requests", id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return dialog.RequestDigest(raw)
}

func openBoardAnswerDialog(t *testing.T, dir string, req dialog.Request) string {
	t.Helper()
	for _, sub := range []string{"requests", "answers", "resolved"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if req.ID == "" {
		req.ID = dialog.NewID()
	}
	if req.OpenedAt.IsZero() {
		req.OpenedAt = time.Now().UTC()
	}
	if req.Harness == "" {
		req.Harness = "claude"
	}
	if req.Text == "" {
		req.Text = "Choose"
	}
	if req.Kind == dialog.HistoryKindPermission && req.Tool == "" {
		req.Tool = "Bash"
	}
	if req.Session == "" {
		req.Session = "native-session"
	}
	t.Setenv(binding.EnvPath, filepath.Join(dir, "binding.json"))
	name := filepath.Base(dir)
	if err := binding.WriteNamed(binding.Binding{Name: name, Root: dir, Target: req.Harness + ":target", Harness: req.Harness, NativeSession: req.Session, BoundAt: "2026-12-15T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if len(req.Options) == 0 {
		if req.Kind == dialog.HistoryKindPermission {
			req.Options = []dialog.Option{{N: 1, Label: "Allow once", Scope: dialog.ScopeOnce}, {N: 2, Label: "Deny", Deny: true, Scope: dialog.ScopeOnce}}
		} else {
			req.Options = []dialog.Option{{N: 1, Label: "Yes"}, {N: 2, Label: "No"}}
		}
	}
	if err := dialog.Open(dir, req); err != nil {
		t.Fatal(err)
	}
	return req.ID
}

func boardBindingForTest(t *testing.T, dir string) dialog.BoardBinding {
	t.Helper()
	proof, _, err := dialog.ReadBoardBinding(filepath.Base(dir))
	if err != nil {
		t.Fatal(err)
	}
	return proof
}

func boardActionDigestForTest(t *testing.T, dir, id string) string {
	t.Helper()
	return dialog.BoardActionDigest(boardRequestDigest(t, dir, id), boardBindingForTest(t, dir))
}

func requireNoBoardAnswer(t *testing.T, dir, id string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, "answers", id+".json")); !os.IsNotExist(err) {
		t.Fatalf("answer file exists after refusal: %v", err)
	}
}

func TestWriteBoardAnswerRecordsOrdinaryChoices(t *testing.T) {
	for _, tc := range []struct {
		name     string
		kind     string
		freeText bool
		pick     int
		text     string
	}{
		{name: "ordinary question no", kind: dialog.HistoryKindQuestion, pick: 2},
		{name: "ordinary permission deny", kind: dialog.HistoryKindPermission, pick: 2},
		{name: "ordinary free text", kind: dialog.HistoryKindQuestion, freeText: true, text: "Use SQLite"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			id := openBoardAnswerDialog(t, dir, dialog.Request{Kind: tc.kind, FreeText: tc.freeText || tc.kind == dialog.HistoryKindQuestion, QuestionCount: 1})
			now := time.Now().UTC()
			err := dialog.WriteBoardAnswer(dir, boardActionDigestForTest(t, dir, id), dialog.Answer{ID: id, Option: tc.pick, Text: tc.text}, now)
			if err != nil {
				t.Fatal(err)
			}
			_, _, answer, _, err := dialog.Lookup(dir, id)
			if err != nil || answer == nil || answer.Option != tc.pick || answer.Text != tc.text || answer.By != dialog.ByBoard || !answer.At.Equal(now) {
				t.Fatalf("answer = %+v, %v; want option %d text %q by board at %s", answer, err, tc.pick, tc.text, now)
			}
		})
	}
}

func TestBoardActionDigestBindsExactIdentity(t *testing.T) {
	route := dialog.BoardBinding{RootID: "root", Target: "target", Incarnation: "incarnation"}
	base := dialog.BoardActionDigest("request", route)
	for _, changed := range []string{
		dialog.BoardActionDigest("other-request", route),
		dialog.BoardActionDigest("request", dialog.BoardBinding{RootID: "other-root", Target: "target", Incarnation: "incarnation"}),
		dialog.BoardActionDigest("request", dialog.BoardBinding{RootID: "root", Target: "other-target", Incarnation: "incarnation"}),
		dialog.BoardActionDigest("request", dialog.BoardBinding{RootID: "root", Target: "target", Incarnation: "other-incarnation"}),
	} {
		if changed == base {
			t.Fatal("different request or binding identity produced the rendered action digest")
		}
	}
}

func TestWriteBoardAnswerRechecksNativeBinding(t *testing.T) {
	for _, mismatch := range []string{"unreadable", "harness", "session", "incarnation", "whitespace", "target", "root", "expired"} {
		t.Run(mismatch, func(t *testing.T) {
			dir := t.TempDir()
			req := dialog.Request{Harness: "claude", Session: "same-session", Kind: dialog.HistoryKindPermission, Tool: "Bash", Text: "run ls",
				Options: []dialog.Option{{N: 1, Label: "Allow once", Scope: dialog.ScopeOnce}, {N: 2, Label: "Deny", Deny: true, Scope: dialog.ScopeOnce}}}
			if mismatch == "expired" {
				req.ExpiresAt = time.Now().UTC().Add(25 * time.Millisecond)
			}
			id := openBoardAnswerDialog(t, dir, req)
			name := filepath.Base(dir)
			bound, err := binding.ReadNamed(name)
			if err != nil {
				t.Fatal(err)
			}
			if mismatch == "root" {
				bound.Root = t.TempDir()
				if err := binding.WriteNamed(bound); err != nil {
					t.Fatal(err)
				}
			}
			actionDigest := boardActionDigestForTest(t, dir, id)
			switch mismatch {
			case "unreadable":
				path, err := binding.FilePath(name)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			case "harness":
				bound.Harness = "codex"
			case "session":
				bound.NativeSession = "other-session"
			case "incarnation":
				bound.BoundAt = "2027-01-01T00:00:00Z"
			case "whitespace":
				path, err := binding.FilePath(name)
				if err != nil {
					t.Fatal(err)
				}
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, append(raw, '\n'), 0o600); err != nil {
					t.Fatal(err)
				}
			case "target":
				bound.Target = "claude:other-target"
			case "root":
				if err := os.RemoveAll(bound.Root); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(bound.Root, 0o700); err != nil {
					t.Fatal(err)
				}
			case "expired":
				time.Sleep(30 * time.Millisecond)
			}
			if mismatch == "harness" || mismatch == "session" || mismatch == "incarnation" || mismatch == "target" {
				if err := binding.WriteNamed(bound); err != nil {
					t.Fatal(err)
				}
			}
			err = dialog.WriteBoardAnswer(dir, actionDigest, dialog.Answer{ID: id, Option: 2}, time.Now().UTC())
			want := dialog.ErrBoardDialogChanged
			if mismatch == "expired" {
				want = dialog.ErrBoardDialogGone
			}
			if !errors.Is(err, want) {
				t.Fatalf("binding %s error = %v; want %v", mismatch, err, want)
			}
			requireNoBoardAnswer(t, dir, id)
		})
	}
}

func TestWriteBoardAnswerRefusesApprovalAndOneWayByType(t *testing.T) {
	allow := []dialog.Option{{N: 1, Label: "Allow once", Value: "allow", Scope: dialog.ScopeOnce}, {N: 2, Label: "Deny", Deny: true, Scope: dialog.ScopeOnce}}
	for _, tc := range []struct {
		name string
		req  dialog.Request
		pick int
		text string
	}{
		{name: "untyped allow", req: dialog.Request{Options: allow}, pick: 1},
		{name: "permission allow", req: dialog.Request{Kind: dialog.HistoryKindPermission, Options: allow}, pick: 1},
		{name: "gate one-way deny", req: dialog.Request{Kind: dialog.HistoryKindQuestion, ApprovalRequest: "g-0123456789abcdef0123456789abcdef", ToolCallID: "call-1"}, pick: 2},
		{name: "external one-way allow", req: dialog.Request{Kind: dialog.HistoryKindQuestion, ApprovalRequest: "g-0123456789abcdef0123456789abcdef"}, pick: 1},
		{name: "permission free text", req: dialog.Request{Kind: dialog.HistoryKindPermission, FreeText: true}, text: "allow"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			id := openBoardAnswerDialog(t, dir, tc.req)
			err := dialog.WriteBoardAnswer(dir, boardActionDigestForTest(t, dir, id), dialog.Answer{ID: id, Option: tc.pick, Text: tc.text}, time.Now().UTC())
			if !errors.Is(err, dialog.ErrBoardApprovalRequired) {
				t.Fatalf("WriteBoardAnswer = %v; want ErrBoardApprovalRequired", err)
			}
			requireNoBoardAnswer(t, dir, id)
		})
	}
}

func TestWriteBoardAnswerRechecksRequestAndPhase(t *testing.T) {
	t.Run("stale digest", func(t *testing.T) {
		dir := t.TempDir()
		id := openBoardAnswerDialog(t, dir, dialog.Request{Kind: dialog.HistoryKindQuestion, FreeText: true, QuestionCount: 1})
		err := dialog.WriteBoardAnswer(dir, dialog.RequestDigest([]byte("stale")), dialog.Answer{ID: id, Option: 1}, time.Now().UTC())
		if !errors.Is(err, dialog.ErrBoardDialogChanged) {
			t.Fatalf("stale digest = %v; want changed", err)
		}
		requireNoBoardAnswer(t, dir, id)
	})
	t.Run("pre-upgrade raw digest", func(t *testing.T) {
		dir := t.TempDir()
		id := openBoardAnswerDialog(t, dir, dialog.Request{Kind: dialog.HistoryKindQuestion, FreeText: true, QuestionCount: 1})
		err := dialog.WriteBoardAnswer(dir, boardRequestDigest(t, dir, id), dialog.Answer{ID: id, Option: 1}, time.Now().UTC())
		if !errors.Is(err, dialog.ErrBoardDialogChanged) {
			t.Fatalf("raw digest = %v; want changed", err)
		}
		requireNoBoardAnswer(t, dir, id)
	})
	t.Run("existing resolution", func(t *testing.T) {
		dir := t.TempDir()
		id := openBoardAnswerDialog(t, dir, dialog.Request{Kind: dialog.HistoryKindQuestion, FreeText: true, QuestionCount: 1})
		digest := boardActionDigestForTest(t, dir, id)
		if _, err := dialog.Resolve(dir, dialog.Resolved{ID: id, Outcome: dialog.OutcomeTerminal, By: dialog.ByTerminal}); err != nil {
			t.Fatal(err)
		}
		err := dialog.WriteBoardAnswer(dir, digest, dialog.Answer{ID: id, Option: 1}, time.Now().UTC())
		if !errors.Is(err, dialog.ErrBoardDialogGone) {
			t.Fatalf("resolution = %v; want gone", err)
		}
		requireNoBoardAnswer(t, dir, id)
	})
}

func TestWriteBoardAnswerRefusesInvalidOrClosedAnswers(t *testing.T) {
	for _, tc := range []struct {
		name    string
		req     dialog.Request
		pick    int
		want    error
		prepare func(*testing.T, string, string)
	}{
		{name: "unknown option", req: dialog.Request{Kind: dialog.HistoryKindQuestion, FreeText: true, QuestionCount: 1}, pick: 99, want: dialog.ErrBoardNoSuchChoice},
		{name: "dead waiting pid", req: dialog.Request{Kind: dialog.HistoryKindQuestion, FreeText: true, QuestionCount: 1, PID: 1 << 30}, pick: 1, want: dialog.ErrBoardDialogGone},
		{name: "existing answer", req: dialog.Request{Kind: dialog.HistoryKindQuestion, FreeText: true, QuestionCount: 1}, pick: 2, want: dialog.ErrBoardAnswered,
			prepare: func(t *testing.T, dir, id string) {
				if _, err := dialog.WriteAnswer(dir, dialog.Answer{ID: id, Option: 1, By: dialog.ByBuzz}); err != nil {
					t.Fatal(err)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "dead waiting pid" && runtime.GOOS == "windows" {
				t.Skip("Windows dialog liveness remains seam-driven")
			}
			dir := t.TempDir()
			id := openBoardAnswerDialog(t, dir, tc.req)
			digest := boardActionDigestForTest(t, dir, id)
			if tc.prepare != nil {
				tc.prepare(t, dir, id)
			}
			err := dialog.WriteBoardAnswer(dir, digest, dialog.Answer{ID: id, Option: tc.pick}, time.Now().UTC())
			if !errors.Is(err, tc.want) {
				t.Fatalf("WriteBoardAnswer = %v; want %v", err, tc.want)
			}
			if tc.prepare == nil {
				requireNoBoardAnswer(t, dir, id)
			}
			if tc.prepare != nil {
				_, _, answer, _, _ := dialog.Lookup(dir, id)
				if answer == nil || answer.Option != 1 || answer.By != dialog.ByBuzz {
					t.Fatalf("first answer changed: %+v", answer)
				}
			}
		})
	}
}
