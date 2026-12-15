package dialog

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

var (
	// ErrBoardDialogGone means no live open dialog can accept this answer.
	ErrBoardDialogGone = errors.New("the dialog is not open for a board answer")
	// ErrBoardAnswered means an answer already won the exclusive create.
	ErrBoardAnswered = errors.New("an answer exists already")
	// ErrBoardDialogChanged means the request differs from the rendered digest.
	ErrBoardDialogChanged = errors.New("the dialog changed since the board rendered it")
	// ErrBoardNoSuchChoice means the selected option or free text is invalid.
	ErrBoardNoSuchChoice = errors.New("the board answer is not a dialog choice")
	// ErrBoardApprovalRequired means signed proof, not this ordinary seam, must carry the answer.
	ErrBoardApprovalRequired = errors.New("this dialog answer requires signed owner approval")
)

// RequestDigest binds a board control to the exact request bytes it rendered.
func RequestDigest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// WriteBoardAnswer is the only ordinary board-answer seam. The request read,
// phase checks, digest comparison, option validation, and exclusive create all
// use the same pinned dialog directory. Permission Allow and every gate or
// external one-way answer require the signed approval path, never this file.
func WriteBoardAnswer(dir, requestDigest string, answer Answer, now time.Time) error {
	if !idRe.MatchString(answer.ID) {
		return fmt.Errorf("invalid dialog id: %w", ErrBoardDialogGone)
	}
	dialogRoot, closeStore, err := openPinnedChild(filepath.Dir(dir), filepath.Base(dir))
	if err != nil {
		return fmt.Errorf("dialog directory: %w", ErrBoardDialogGone)
	}
	defer closeStore()
	defer func() { _ = dialogRoot.Close() }()
	answers, err := dialogRoot.OpenDirectChild("answers")
	if err != nil {
		return fmt.Errorf("answers directory: %w", ErrBoardDialogGone)
	}
	defer func() { _ = answers.Close() }()

	var resolved Resolved
	if found, err := readIDFile(dialogRoot, "resolved", answer.ID, &resolved); err != nil || found {
		return fmt.Errorf("dialog is resolved or unreadable: %w", ErrBoardDialogGone)
	}
	var existing Answer
	if found, err := readIDFile(answers, ".", answer.ID, &existing); err != nil {
		return fmt.Errorf("existing answer is unreadable: %w", ErrBoardDialogGone)
	} else if found {
		return fmt.Errorf("dialog %s: %w", answer.ID, ErrBoardAnswered)
	}
	file, info, err := dialogRoot.OpenRegularNoFollow(filepath.Join("requests", answer.ID+".json"))
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("request is gone: %w", ErrBoardDialogGone)
	}
	if err != nil {
		return fmt.Errorf("request is unreadable: %w", ErrBoardDialogGone)
	}
	defer func() { _ = file.Close() }()
	if info.Size() <= 0 || info.Size() > maxFileBytes {
		return fmt.Errorf("request size is invalid: %w", ErrBoardDialogGone)
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxFileBytes+1))
	if err != nil || len(raw) == 0 || len(raw) > maxFileBytes {
		return fmt.Errorf("request is unreadable: %w", ErrBoardDialogGone)
	}
	var req Request
	if json.Unmarshal(raw, &req) != nil || req.ID != answer.ID {
		return fmt.Errorf("request is invalid: %w", ErrBoardDialogChanged)
	}
	if RequestDigest(raw) != requestDigest {
		return fmt.Errorf("request digest differs: %w", ErrBoardDialogChanged)
	}
	if now.IsZero() || req.PID > 0 && !boardPIDAlive(req.PID) || !req.ExpiresAt.IsZero() && !now.Before(req.ExpiresAt) {
		return fmt.Errorf("waiting seam is gone: %w", ErrBoardDialogGone)
	}
	if External(req) || req.ToolCallID != "" {
		return fmt.Errorf("gate or external dialog: %w", ErrBoardApprovalRequired)
	}

	selected := Answer{ID: answer.ID, By: ByBoard, At: now.UTC()}
	switch {
	case answer.Option != 0 && answer.Text == "":
		var chosen *Option
		for i := range req.Options {
			if req.Options[i].N != answer.Option {
				continue
			}
			if chosen != nil {
				return fmt.Errorf("duplicate option number: %w", ErrBoardNoSuchChoice)
			}
			chosen = &req.Options[i]
		}
		if chosen == nil {
			return fmt.Errorf("option %d: %w", answer.Option, ErrBoardNoSuchChoice)
		}
		if req.Kind != HistoryKindQuestion && (req.Kind != HistoryKindPermission || !chosen.Deny) {
			return fmt.Errorf("approval-type option: %w", ErrBoardApprovalRequired)
		}
		selected.Option = chosen.N
	case answer.Option == 0 && req.FreeText:
		if req.Kind != HistoryKindQuestion {
			return fmt.Errorf("non-question free text: %w", ErrBoardApprovalRequired)
		}
		if len(answer.Text) > 64<<10 {
			return fmt.Errorf("free text exceeds 64 KiB: %w", ErrBoardNoSuchChoice)
		}
		text := strings.TrimSpace(answer.Text)
		if text == "" || !utf8.ValidString(text) || strings.ContainsFunc(text, func(r rune) bool {
			return r != '\n' && r != '\t' && (format.IsControl(r) || format.IsBidiControl(r))
		}) {
			return fmt.Errorf("invalid free text: %w", ErrBoardNoSuchChoice)
		}
		selected.Text = text
	default:
		return fmt.Errorf("answer shape: %w", ErrBoardNoSuchChoice)
	}
	encoded, err := json.Marshal(selected)
	if err != nil {
		return err
	}
	if err := answers.WriteFileWholeExclusive(".", answer.ID+".json", encoded, 0o600); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("dialog %s: %w", answer.ID, ErrBoardAnswered)
		}
		return err
	}
	return dialogRoot.SyncDir(".")
}
