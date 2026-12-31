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
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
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

// BoardAnswerClass is the only ordinary answer shape a board may draw or write.
type BoardAnswerClass uint8

const (
	BoardAnswerTerminal BoardAnswerClass = iota
	BoardAnswerQuestion
	BoardAnswerDeny
)

// ClassifyBoardRequest admits only producer shapes whose answer semantics are
// known. Drawing and writing both call this function so an unseen or ambiguous
// request stays terminal-only at both boundaries.
func ClassifyBoardRequest(req Request) BoardAnswerClass {
	if External(req) || req.ToolCallID != "" || req.ApprovalRequest != "" || req.Text == "" || req.Truncated || !req.ExpiresAt.IsZero() {
		return BoardAnswerTerminal
	}
	class := BoardAnswerTerminal
	switch req.Kind {
	case HistoryKindQuestion:
		switch {
		case req.Harness == "claude" && req.Tool == "":
			class = BoardAnswerQuestion
		case req.Harness == "codex" && req.Tool == "request_user_input":
			class = BoardAnswerQuestion
		}
		if !req.FreeText || req.QuestionCount != 1 {
			return BoardAnswerTerminal
		}
	case HistoryKindPermission:
		switch req.Harness {
		case "claude":
			if req.Tool != "" {
				class = BoardAnswerDeny
			}
		case "codex":
			if req.Tool == "exec" || req.Tool == "apply_patch" || req.Tool == "permissions" {
				class = BoardAnswerDeny
			}
		case "acp":
			class = BoardAnswerDeny
		}
		if req.FreeText {
			return BoardAnswerTerminal
		}
	default:
		return BoardAnswerTerminal
	}
	if class == BoardAnswerTerminal {
		return class
	}
	numbers := map[int]bool{}
	labels := map[string]bool{}
	denies := 0
	for _, option := range req.Options {
		if option.N <= 0 || numbers[option.N] {
			return BoardAnswerTerminal
		}
		numbers[option.N] = true
		if class == BoardAnswerQuestion {
			label := boardDisplayLabel(option.Label)
			if option.Label == "" || label == "" || labels[label] || option.Deny {
				return BoardAnswerTerminal
			}
			labels[label] = true
		} else if option.Deny {
			if option.Scope != ScopeOnce {
				return BoardAnswerTerminal
			}
			denies++
		}
	}
	if class == BoardAnswerDeny && denies != 1 {
		return BoardAnswerTerminal
	}
	return class
}

func boardDisplayLabel(label string) string {
	return strings.Map(func(r rune) rune {
		if format.IsControl(r) || format.IsBidiControl(r) || r == '\u200b' || r == '\u2060' || r == '\ufeff' || r >= 0xe0000 && r <= 0xe007f {
			return '?'
		}
		return r
	}, label)
}

// BoardBinding is the exact private binding identity rendered with an action.
type BoardBinding struct {
	RootID      string
	Target      string
	Incarnation string
}

// BoardActionDigest binds the originally rendered action to its request and
// exact binding. JSON framing prevents ambiguous field concatenation.
func BoardActionDigest(requestDigest string, route BoardBinding) string {
	raw, _ := json.Marshal([5]string{"amq-board-dialog-v1", requestDigest, route.RootID, route.Target, route.Incarnation})
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// ReadBoardBinding returns the binding record and exact identity from one fresh read.
func ReadBoardBinding(name string) (BoardBinding, binding.Binding, error) {
	bound, incarnation, err := binding.ReadNamedIncarnation(name)
	if err != nil {
		return BoardBinding{}, binding.Binding{}, err
	}
	if bound.Root == "" || filepath.Clean(bound.Root) != bound.Root {
		return BoardBinding{}, binding.Binding{}, fmt.Errorf("binding root is not canonical")
	}
	rootID, err := fsq.StableTreeIdentity(bound.Root)
	if err != nil {
		return BoardBinding{}, binding.Binding{}, err
	}
	return BoardBinding{RootID: rootID, Target: bound.Target, Incarnation: incarnation}, bound, nil
}

// BoardServes reports whether bound proves that its session asks req. Drawing
// and writing both call it. A native binding names the exact conversation. A
// mailbox binding is a seat, which keeps its binding across conversations, so
// the proof is the process: the waiting hook runs under the live Claude process
// the binding records. An unknown process state is a refusal.
func BoardServes(bound binding.Binding, req Request) bool {
	if bound.Removed != "" || req.Session == "" || bound.Harness != req.Harness {
		return false
	}
	if !bound.Mailbox() {
		return bound.NativeSession == req.Session
	}
	if bound.Harness != "claude" || bound.Handle == "" {
		return false
	}
	state, _ := bound.Liveness()
	return state == binding.Live && launch.ProcessRunsUnder(req.PID, bound.Holder)
}

// HookGone reports that the hook that waits on req is proven dead, so no answer
// can reach it. A request without a pid is not proof.
func HookGone(req Request) bool { return req.PID > 0 && !boardPIDAlive(req.PID) }

// WriteBoardAnswer is the only ordinary board-answer seam. The request read,
// phase checks, digest comparison, option validation, and exclusive create all
// use the same pinned dialog directory. Permission Allow and every gate or
// external one-way answer require the signed approval path, never this file.
func WriteBoardAnswer(dir, actionDigest string, answer Answer, now time.Time) error {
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
	class := ClassifyBoardRequest(req)
	if class == BoardAnswerTerminal {
		return fmt.Errorf("dialog shape is terminal-only: %w", ErrBoardApprovalRequired)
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
		if class == BoardAnswerDeny && (!chosen.Deny || chosen.Scope != ScopeOnce) {
			return fmt.Errorf("approval-type option: %w", ErrBoardApprovalRequired)
		}
		selected.Option = chosen.N
	case answer.Option == 0 && req.FreeText:
		if class != BoardAnswerQuestion {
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
	if len(encoded) > maxFileBytes {
		return fmt.Errorf("encoded answer exceeds %d bytes: %w", maxFileBytes, ErrBoardNoSuchChoice)
	}
	current, bound, bindingErr := ReadBoardBinding(filepath.Base(dir))
	if bindingErr != nil || BoardActionDigest(RequestDigest(raw), current) != actionDigest || !BoardServes(bound, req) {
		return fmt.Errorf("dialog binding differs or is unavailable: %w", ErrBoardDialogChanged)
	}
	if now.IsZero() || HookGone(req) {
		return fmt.Errorf("waiting seam is gone: %w", ErrBoardDialogGone)
	}
	if err := answers.WriteFileWholeExclusive(".", answer.ID+".json", encoded, 0o600); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("dialog %s: %w", answer.ID, ErrBoardAnswered)
		}
		return err
	}
	return dialogRoot.SyncDir(".")
}
