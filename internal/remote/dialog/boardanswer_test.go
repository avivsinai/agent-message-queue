package dialog_test

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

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
	if req.Kind == "" {
		req.Kind = dialog.HistoryKindQuestion
	}
	if len(req.Options) == 0 {
		req.Options = []dialog.Option{{N: 1, Label: "Yes"}, {N: 2, Label: "No", Deny: true}}
	}
	if err := dialog.Open(dir, req); err != nil {
		t.Fatal(err)
	}
	return req.ID
}

func requireNoBoardAnswer(t *testing.T, dir, id string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, "answers", id+".json")); !os.IsNotExist(err) {
		t.Fatalf("answer file exists after refusal: %v", err)
	}
}

func TestWriteBoardAnswerRecordsOrdinaryChoices(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind string
		pick int
	}{
		{name: "ordinary question no", kind: dialog.HistoryKindQuestion, pick: 2},
		{name: "ordinary permission deny", kind: dialog.HistoryKindPermission, pick: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			id := openBoardAnswerDialog(t, dir, dialog.Request{Kind: tc.kind})
			now := time.Now().UTC()
			err := dialog.WriteBoardAnswer(dir, boardRequestDigest(t, dir, id), dialog.Answer{ID: id, Option: tc.pick}, now)
			if err != nil {
				t.Fatal(err)
			}
			_, _, answer, _, err := dialog.Lookup(dir, id)
			if err != nil || answer == nil || answer.Option != tc.pick || answer.By != dialog.ByBoard || !answer.At.Equal(now) {
				t.Fatalf("answer = %+v, %v; want option %d by board at %s", answer, err, tc.pick, now)
			}
		})
	}
}

func TestWriteBoardAnswerRecordsFreeText(t *testing.T) {
	dir := t.TempDir()
	id := openBoardAnswerDialog(t, dir, dialog.Request{FreeText: true})
	now := time.Now().UTC()
	if err := dialog.WriteBoardAnswer(dir, boardRequestDigest(t, dir, id), dialog.Answer{ID: id, Text: "Use SQLite"}, now); err != nil {
		t.Fatal(err)
	}
	_, _, answer, _, err := dialog.Lookup(dir, id)
	if err != nil || answer == nil || answer.Text != "Use SQLite" || answer.Option != 0 {
		t.Fatalf("answer = %+v, %v; want free text", answer, err)
	}
}

// Board review: approval and every one-way answer fail by type before exclusive create.
func TestWriteBoardAnswerRefusesApprovalAndOneWayByType(t *testing.T) {
	for _, tc := range []struct {
		name string
		req  dialog.Request
		pick int
		text string
	}{
		{name: "permission allow", req: dialog.Request{Kind: dialog.HistoryKindPermission, Options: []dialog.Option{{N: 1, Label: "Allow once", Value: "allow", Scope: dialog.ScopeOnce}, {N: 2, Label: "Deny", Deny: true, Scope: dialog.ScopeOnce}}}, pick: 1},
		{name: "gate one-way deny", req: dialog.Request{ApprovalRequest: "g-0123456789abcdef0123456789abcdef", ToolCallID: "call-1"}, pick: 2},
		{name: "external one-way allow", req: dialog.Request{ApprovalRequest: "g-0123456789abcdef0123456789abcdef"}, pick: 1},
		{name: "permission free text", req: dialog.Request{Kind: dialog.HistoryKindPermission, FreeText: true}, text: "allow"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			id := openBoardAnswerDialog(t, dir, tc.req)
			err := dialog.WriteBoardAnswer(dir, boardRequestDigest(t, dir, id), dialog.Answer{ID: id, Option: tc.pick, Text: tc.text}, time.Now().UTC())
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
		id := openBoardAnswerDialog(t, dir, dialog.Request{})
		err := dialog.WriteBoardAnswer(dir, dialog.RequestDigest([]byte("stale")), dialog.Answer{ID: id, Option: 1}, time.Now().UTC())
		if !errors.Is(err, dialog.ErrBoardDialogChanged) {
			t.Fatalf("stale digest = %v; want changed", err)
		}
		requireNoBoardAnswer(t, dir, id)
	})
	t.Run("unknown option", func(t *testing.T) {
		dir := t.TempDir()
		id := openBoardAnswerDialog(t, dir, dialog.Request{})
		err := dialog.WriteBoardAnswer(dir, boardRequestDigest(t, dir, id), dialog.Answer{ID: id, Option: 99}, time.Now().UTC())
		if !errors.Is(err, dialog.ErrBoardNoSuchChoice) {
			t.Fatalf("unknown option = %v; want no such choice", err)
		}
		requireNoBoardAnswer(t, dir, id)
	})
	t.Run("dead waiting pid", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows dialog liveness remains seam-driven")
		}
		dir := t.TempDir()
		id := openBoardAnswerDialog(t, dir, dialog.Request{PID: 1 << 30})
		err := dialog.WriteBoardAnswer(dir, boardRequestDigest(t, dir, id), dialog.Answer{ID: id, Option: 1}, time.Now().UTC())
		if !errors.Is(err, dialog.ErrBoardDialogGone) {
			t.Fatalf("dead PID = %v; want gone", err)
		}
		requireNoBoardAnswer(t, dir, id)
	})
	t.Run("existing answer", func(t *testing.T) {
		dir := t.TempDir()
		id := openBoardAnswerDialog(t, dir, dialog.Request{})
		digest := boardRequestDigest(t, dir, id)
		if _, err := dialog.WriteAnswer(dir, dialog.Answer{ID: id, Option: 1, By: dialog.ByBuzz}); err != nil {
			t.Fatal(err)
		}
		err := dialog.WriteBoardAnswer(dir, digest, dialog.Answer{ID: id, Option: 2}, time.Now().UTC())
		if !errors.Is(err, dialog.ErrBoardAnswered) {
			t.Fatalf("existing answer = %v; want answered", err)
		}
		_, _, answer, _, _ := dialog.Lookup(dir, id)
		if answer == nil || answer.Option != 1 || answer.By != dialog.ByBuzz {
			t.Fatalf("first answer changed: %+v", answer)
		}
	})
	t.Run("existing resolution", func(t *testing.T) {
		dir := t.TempDir()
		id := openBoardAnswerDialog(t, dir, dialog.Request{})
		digest := boardRequestDigest(t, dir, id)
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

func TestWriteBoardAnswerConcurrentFirstAnswerWins(t *testing.T) {
	dir := t.TempDir()
	id := openBoardAnswerDialog(t, dir, dialog.Request{})
	digest := boardRequestDigest(t, dir, id)
	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for pick := 1; pick <= 2; pick++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- dialog.WriteBoardAnswer(dir, digest, dialog.Answer{ID: id, Option: pick}, time.Now().UTC())
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	success, answered := 0, 0
	for err := range errs {
		switch {
		case err == nil:
			success++
		case errors.Is(err, dialog.ErrBoardAnswered):
			answered++
		default:
			t.Fatalf("concurrent write = %v", err)
		}
	}
	if success != 1 || answered != 1 {
		t.Fatalf("success=%d answered=%d; want one each", success, answered)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "answers"))
	if err != nil || len(entries) != 1 || entries[0].Name() != id+".json" {
		t.Fatalf("answers = %+v, %v; want exactly one answer", entries, err)
	}
}
