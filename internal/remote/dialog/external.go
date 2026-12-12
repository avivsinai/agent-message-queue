package dialog

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"fiatjaf.com/nostr"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/remote/buzzevent"
)

var approvalRequestRe = regexp.MustCompile(`^g-[0-9a-f]{32}$`)
var externalAttemptRe = regexp.MustCompile(`^a-[0-9a-f]{32}$`)

const externalClockSkew = 60 * time.Second
const maxExternalRefusals = 64
const maxExternalAnswerNoticeAttempts = 8

// External reports whether req carries an actiongate external-approval ID.
func External(req Request) bool { return req.ApprovalRequest != "" }

// ExternalCommandText builds the complete owner-visible signed command.
func ExternalCommandText(req Request, action string) string {
	return "allow " + req.ApprovalRequest + " " + req.ID + " once\n" + action
}

// ExternalCommand returns the valid signed command carried by req.Text. The
// first line binds request, dialog, and scope; every following byte is action.
func ExternalCommand(req Request) string {
	prefix := "allow " + req.ApprovalRequest + " " + req.ID + " once\n"
	if !strings.HasPrefix(req.Text, prefix) || len(req.Text) == len(prefix) {
		return ""
	}
	return req.Text
}

// ParseExternalApproval maps the exact signed command to one allow-once option.
func ParseExternalApproval(req Request, text string) (Option, error) {
	if !approvalRequestRe.MatchString(req.ApprovalRequest) || ExternalCommand(req) == "" || text != ExternalCommand(req) {
		return Option{}, fmt.Errorf("answer is not the exact external allow-once command")
	}
	var selected Option
	for _, option := range req.Options {
		if option.Scope != ScopeOnce || option.Deny || option.Value != "allow" {
			continue
		}
		if selected.N != 0 {
			return Option{}, fmt.Errorf("external dialog has ambiguous allow-once options")
		}
		selected = option
	}
	if selected.N == 0 || selected.Label == "" {
		return Option{}, fmt.Errorf("external dialog has no allow-once option")
	}
	return selected, nil
}

// ExternalDeny maps an answer to one once-scoped denial. Denial needs no
// signature because it grants nothing.
func ExternalDeny(req Request, answer Answer) (Option, bool) {
	if answer.ID != req.ID {
		return Option{}, false
	}
	var selected Option
	for _, option := range req.Options {
		if option.Scope != ScopeOnce || !option.Deny {
			continue
		}
		if selected.N != 0 {
			return Option{}, false
		}
		selected = option
	}
	return selected, selected.N != 0 && answer.Option == selected.N
}

// ReplyRefs returns the NIP-10 root/reply event IDs of evt. Mention tags never
// select a dialog.
func ReplyRefs(evt nostr.Event) (refs []string, tagged bool) {
	var es []nostr.Tag
	marked := false
	for _, tag := range evt.Tags {
		if len(tag) >= 2 && tag[0] == "e" {
			es = append(es, tag)
			marked = marked || len(tag) >= 4 && tag[3] != ""
		}
	}
	for i, tag := range es {
		reply := len(tag) >= 4 && (tag[3] == "root" || tag[3] == "reply")
		if !marked {
			reply = i == 0 || i == len(es)-1
		}
		if reply && eventRe.MatchString(tag[1]) && !slices.Contains(refs, tag[1]) {
			refs = append(refs, tag[1])
		}
	}
	return refs, len(es) != 0
}

// VerifyExternalProof verifies the complete signed dialog answer independently
// of the machine agent. Pairing-owner verification is a separate caller step.
func VerifyExternalProof(dir string, req Request, answer Answer, resolved *Resolved, now time.Time) (nostr.Event, Option, error) {
	var empty nostr.Event
	if !External(req) || answer.ID != req.ID || answer.By != ByBuzz || len(answer.SignedEvent) == 0 || len(answer.SignedEvent) > 64<<10 {
		return empty, Option{}, fmt.Errorf("external answer has no bounded signed Buzz event")
	}
	var evt nostr.Event
	if err := json.Unmarshal(answer.SignedEvent, &evt); err != nil {
		return empty, Option{}, fmt.Errorf("external signed event is invalid")
	}
	if evt.ID.Hex() != answer.Event || !eventRe.MatchString(answer.PostEvent) {
		return empty, Option{}, fmt.Errorf("external answer event identity does not match")
	}
	if err := buzzevent.Verify(evt, answer.Channel); err != nil {
		return empty, Option{}, fmt.Errorf("external Buzz event: %w", err)
	}
	option, err := ParseExternalApproval(req, buzzevent.DropMentions(evt.Content))
	if err != nil || answer.Option != option.N {
		return empty, Option{}, fmt.Errorf("external answer does not select allow once")
	}
	refs, tagged := ReplyRefs(evt)
	if !tagged || !slices.Contains(refs, answer.PostEvent) {
		return empty, Option{}, fmt.Errorf("external answer does not reply to the dialog post")
	}
	created, received := evt.CreatedAt.Time(), answer.ReceivedAt
	if req.OpenedAt.IsZero() || req.ExpiresAt.IsZero() || !req.ExpiresAt.After(req.OpenedAt) ||
		created.Before(req.OpenedAt.Add(-externalClockSkew)) || created.After(req.ExpiresAt) ||
		received.IsZero() || received.Before(req.OpenedAt.Add(-externalClockSkew)) || received.After(req.ExpiresAt) ||
		received.Before(created.Add(-externalClockSkew)) || now.Before(received) || !now.Before(req.ExpiresAt) {
		return empty, Option{}, fmt.Errorf("external answer is outside the dialog lifetime")
	}
	if resolved != nil && (resolved.ID != req.ID || resolved.By != ByBuzz || resolved.Outcome != OutcomeAllowed ||
		resolved.Label != option.Label || !resolved.At.Equal(received)) {
		return empty, Option{}, fmt.Errorf("external dialog resolution does not match its proof")
	}
	bound, err := BindEvent(dir, evt.ID.Hex(), req.ID)
	if err != nil || bound != req.ID {
		return empty, Option{}, fmt.Errorf("external event is bound to another dialog")
	}
	return evt, option, nil
}

// ExternalRefusal is one denied retry that the owner should see. It contains
// only gate IDs and a sanitized reason, never the raw tool input. Each dialog
// retains at most 64 unpublished notices, oldest first.
type ExternalRefusal struct {
	Request string    `json:"request"`
	Attempt string    `json:"attempt"`
	Reason  string    `json:"reason"`
	At      time.Time `json:"at"`
}

// RecordExternalRefusal persists one notice for the machine agent to publish.
func RecordExternalRefusal(dir string, refusal ExternalRefusal) error {
	if !approvalRequestRe.MatchString(refusal.Request) || !externalAttemptRe.MatchString(refusal.Attempt) || refusal.At.UnixNano() <= 0 {
		return fmt.Errorf("invalid external refusal metadata")
	}
	refusal.Reason = strings.TrimSpace(refusal.Reason)
	if refusal.Reason == "" || len(refusal.Reason) > 500 {
		return fmt.Errorf("invalid external refusal reason")
	}
	raw, err := json.Marshal(refusal)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "refusals")
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(path, externalRefusalName(refusal)), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if os.IsExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	for len(entries) > maxExternalRefusals {
		if err := os.Remove(filepath.Join(path, entries[0].Name())); err != nil {
			return err
		}
		entries = entries[1:]
	}
	return nil
}

func externalRefusalName(refusal ExternalRefusal) string {
	return fmt.Sprintf("%020d-%s.json", refusal.At.UnixNano(), refusal.Attempt)
}

// ExternalRefusals returns unpublished refusal notices in stable order.
func ExternalRefusals(dir, requestID string) ([]ExternalRefusal, error) {
	entries, err := os.ReadDir(filepath.Join(dir, "refusals"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var result []ExternalRefusal
	for _, entry := range entries {
		if !entry.Type().IsRegular() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, "refusals", entry.Name()))
		if err != nil {
			return nil, err
		}
		var refusal ExternalRefusal
		if err := json.Unmarshal(raw, &refusal); err != nil {
			return nil, err
		}
		if refusal.Request == requestID && externalAttemptRe.MatchString(refusal.Attempt) {
			result = append(result, refusal)
		}
	}
	slices.SortFunc(result, func(a, b ExternalRefusal) int { return strings.Compare(a.Attempt, b.Attempt) })
	return result, nil
}

// ClearExternalRefusal removes a notice after its keyed Buzz post is accepted.
func ClearExternalRefusal(dir string, refusal ExternalRefusal) error {
	if !externalAttemptRe.MatchString(refusal.Attempt) || refusal.At.UnixNano() <= 0 {
		return fmt.Errorf("invalid external refusal attempt")
	}
	return os.Remove(filepath.Join(dir, "refusals", externalRefusalName(refusal)))
}

// PendingExternalAnswers returns committed external answers whose keyed retry
// notice still needs delivery. Resolved dialogs remain eligible.
func PendingExternalAnswers(dir string) ([]Answer, error) {
	entries, err := os.ReadDir(filepath.Join(dir, "answers"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var pending []Answer
	for _, entry := range entries {
		if !entry.Type().IsRegular() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		id := strings.TrimSuffix(entry.Name(), ".json")
		var answer Answer
		found, err := readID(dir, "answers", id, &answer)
		if err != nil {
			return nil, err
		}
		if !found || !answer.NoticePending {
			continue
		}
		if answer.NoticeAttempts < 0 || answer.NoticeAttempts >= maxExternalAnswerNoticeAttempts {
			return nil, fmt.Errorf("invalid external answer notice attempts")
		}
		var req Request
		found, err = readID(dir, "requests", id, &req)
		if err != nil {
			return nil, err
		}
		if found && External(req) {
			pending = append(pending, answer)
		}
	}
	slices.SortFunc(pending, func(a, b Answer) int { return strings.Compare(a.ID, b.ID) })
	return pending, nil
}

// FinishExternalAnswerNotice records one delivery attempt without changing
// any owner-proof field. Accepted sends clear the pending flag; failures stop
// after a bounded number of attempts. Callers use one deterministic message
// key, so concurrent retries remain idempotent at the transport.
func FinishExternalAnswerNotice(dir string, answer Answer, delivered bool) error {
	var current Answer
	found, err := readID(dir, "answers", answer.ID, &current)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("external answer is missing")
	}
	left, right := current, answer
	left.NoticePending, left.NoticeAttempts = false, 0
	right.NoticePending, right.NoticeAttempts = false, 0
	if !reflect.DeepEqual(left, right) {
		return fmt.Errorf("external answer proof changed during notice delivery")
	}
	if !current.NoticePending {
		return nil
	}
	if current.NoticeAttempts < 0 || current.NoticeAttempts >= maxExternalAnswerNoticeAttempts {
		return fmt.Errorf("invalid external answer notice attempts")
	}
	current.NoticeAttempts++
	if delivered || current.NoticeAttempts >= maxExternalAnswerNoticeAttempts {
		current.NoticePending = false
	}
	raw, err := json.Marshal(current)
	if err != nil {
		return err
	}
	_, err = fsq.WriteStateFile(dir, filepath.Join("answers", current.ID+".json"), raw, 0o600)
	return err
}
