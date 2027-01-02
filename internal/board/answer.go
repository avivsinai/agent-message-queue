package board

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/passkey"
	"github.com/avivsinai/agent-message-queue/internal/reviewaudit"
)

const (
	ActionSendHandle         = "send.handle"
	ActionChangeModel        = "model.change.request"
	ActionChangeModelExecute = "model.change.execute"
	ActionRemoveCoder        = "team.coder.remove.request"
	ActionCloseSession       = "close.session"
	ActionResumeSession      = "resume.session"
	ActionGateDeny           = "gate.deny"
	ActionDialogAnswer       = "dialog.answer"
	ActionPermlearnBlock     = "permlearn.block"
	ActionPermlearnWrite     = "permlearn.write"
	ActionStartAway          = "away.start"
	ActionReturnAway         = "away.return"

	ActionInstructionAccept = "instruction.accept"
	ActionInstructionDone   = "instruction.done"
	ActionInstructionDrop   = "instruction.drop"
	ActionInstructionAgain  = "instruction.again"
)

func validGateRequestID(id string) bool {
	if len(id) != len("g-")+32 || !strings.HasPrefix(id, "g-") {
		return false
	}
	_, err := hex.DecodeString(id[2:])
	return err == nil && id[2:] == strings.ToLower(id[2:])
}

// ErrQuestionClosed refuses an answer to an item that is not open in the
// Inbox: it was answered or closed after the page was drawn.
var ErrQuestionClosed = errors.New("question is no longer open")

// QuestionClosed is ErrQuestionClosed in its own words.
func QuestionClosed(reason string) error { return questionClosed(reason) }

type questionClosed string

func (e questionClosed) Error() string      { return string(e) }
func (questionClosed) Is(target error) bool { return target == ErrQuestionClosed }

// ErrQuestionChanged refuses an answer to a question that is open and is no
// longer what the page showed: its words or its options changed after the
// page was drawn.
var ErrQuestionChanged = errors.New("the question changed")

// QuestionChanged is ErrQuestionChanged in its own words.
func QuestionChanged(reason string) error { return questionChanged(reason) }

type questionChanged string

func (e questionChanged) Error() string      { return string(e) }
func (questionChanged) Is(target error) bool { return target == ErrQuestionChanged }

// RefusedAnswer is the result of an answer that the board refused before it
// wrote anything. Two refusals name their outcome, because the same answer
// must not be offered again: a closed question would be answered twice, and
// a changed question cannot match until the owner reads the page again.
func RefusedAnswer(err error) AnswerResult {
	result := AnswerResult{Reason: err.Error()}
	switch {
	case errors.Is(err, ErrQuestionClosed):
		result.Outcome = "closed"
	case errors.Is(err, ErrQuestionChanged):
		result.Outcome = "changed"
	}
	return result
}

func validSHA256Digest(digest string) bool {
	return boardcontract.ValidSHA256Digest(digest)
}

type AnswerRequest struct {
	Action, Item, Option, Text                  string
	ActionID, Session, Handle, Kind, Generation string
	Model, CurrentModel                         string
	Reason, Disposition, PR, Expect             string
	AudienceRole, AudienceSession               string
	Context                                     json.RawMessage `json:",omitempty"`
	Labels                                      []string        `json:",omitempty"`
	// Payload is strict action-owned JSON, never provider argv or a path.
	Payload string
	// Signoff fields are server-only proof bindings. Browser decoding and
	// JSON marshaling cannot set or expose them.
	signoffDigest     string
	signoffCredential string
	signoffDeadline   time.Time
	signoffGuard      func(context.Context) error
	boardApproval     *passkey.BoardSignoff

	signoffKeyName, signoffKeyFingerprint string
	signoffFullKeyFingerprint             string
	signoffAssertion                      *launch.SavedAssertion
}

// SetSignoffProof attaches the consumed challenge's action and credential.
func (q *AnswerRequest) SetSignoffProof(digest, credential string) {
	q.signoffDigest, q.signoffCredential = digest, credential
}

// SetSignoffKey names the registered key that signed.
func (q *AnswerRequest) SetSignoffKey(key passkey.Registered) {
	q.signoffKeyName, q.signoffKeyFingerprint = key.Name, key.ShortFingerprint()
	q.signoffFullKeyFingerprint, _ = passkey.Fingerprint(key.Key())
}

// SignoffKey returns the name and the short fingerprint that a record of this
// answer keeps.
func (q AnswerRequest) SignoffKey() (name, fingerprint string) {
	return q.signoffKeyName, q.signoffKeyFingerprint
}

// SignoffKeyFingerprint returns the full public-key fingerprint for durable
// approval evidence. SignoffKey keeps the short form for logs.
func (q AnswerRequest) SignoffKeyFingerprint() string {
	return q.signoffFullKeyFingerprint
}

// SetSignoffAssertion carries verified public WebAuthn evidence inside the
// server request. Browser decoding and JSON marshaling cannot set or expose it.
func (q *AnswerRequest) SetSignoffAssertion(assertion launch.SavedAssertion) {
	q.signoffAssertion = &assertion
}

// SignoffAssertion returns a copy of the verified public WebAuthn evidence.
func (q AnswerRequest) SignoffAssertion() (launch.SavedAssertion, bool) {
	if q.signoffAssertion == nil {
		return launch.SavedAssertion{}, false
	}
	return *q.signoffAssertion, true
}

// ResumeGrant returns durable resume evidence only for a verified team
// approval. The caller fills the dry-run digest and creation time after Apply.
func (q AnswerRequest) ResumeGrant(session string) (launch.ResumeGrant, bool) {
	digest, credential := q.SignoffProof()
	assertion, ok := q.SignoffAssertion()
	if q.Action != ActionTeamCreate || q.Option != TeamRequestApprove && q.Option != TeamRequestCheckAgain || assertion.Option != q.Option ||
		digest == "" || credential == "" || q.SignoffKeyFingerprint() == "" || !ok {
		return launch.ResumeGrant{}, false
	}
	return launch.ResumeGrant{Session: session, ActionID: q.ActionID, SignedDigest: digest, CredentialID: credential,
		KeyFingerprint: q.SignoffKeyFingerprint(), Assertion: assertion}, true
}

// SignoffProof returns the server-only proof bindings.
func (q AnswerRequest) SignoffProof() (digest, credential string) {
	return q.signoffDigest, q.signoffCredential
}

// SetSignoffDeadline carries the signature's expiry into final dispatch.
func (q *AnswerRequest) SetSignoffDeadline(deadline time.Time) {
	q.signoffDeadline = deadline
}

// ErrSignoffDeadline identifies a signed answer whose challenge expired.
var ErrSignoffDeadline = errors.New("passkey challenge expired; answer again and confirm within 60 seconds")

// CheckSignoffDeadline refuses dispatch at or after that expiry.
func (q AnswerRequest) CheckSignoffDeadline(now time.Time) error {
	if !q.signoffDeadline.IsZero() && !now.Before(q.signoffDeadline) {
		return ErrSignoffDeadline
	}
	return nil
}

// SetSignoffGuard attaches the server-only final key recheck.
func (q *AnswerRequest) SetSignoffGuard(guard func(context.Context) error) {
	q.signoffGuard = guard
}

// CheckSignoffGuard runs the final key recheck inside the owner answer lock.
func (q AnswerRequest) CheckSignoffGuard(ctx context.Context) error {
	if q.signoffGuard == nil {
		return nil
	}
	return q.signoffGuard(ctx)
}

// SetBoardApproval attaches verified approval proof.
func (q *AnswerRequest) SetBoardApproval(proof passkey.BoardSignoff) {
	q.boardApproval = &proof
}

// BoardApproval returns server-only proof; browser fields cannot construct it.
func (q AnswerRequest) BoardApproval() (passkey.BoardSignoff, bool) {
	if q.boardApproval == nil {
		return passkey.BoardSignoff{}, false
	}
	return *q.boardApproval, true
}

// AnswerResult is an action's answer to the page and its saved result in an
// owner-action record. Assignee, Tracker and BusClosed are read only:
// released boards wrote them into work dispatch records, which the strict
// record reader must still decode. Nothing writes them now.
type AnswerResult struct {
	Recipient            string             `json:"recipient,omitempty"`
	Session              string             `json:"session,omitempty"`
	ID                   string             `json:"id,omitempty"`
	Thread               string             `json:"thread,omitempty"`
	ActionID             string             `json:"action_id,omitempty"`
	Reason               string             `json:"reason,omitempty"`
	Outcome              string             `json:"outcome,omitempty"`
	Retry                bool               `json:"retry,omitempty"`
	Channel              string             `json:"channel,omitempty"`
	DeviationID          string             `json:"deviation_id,omitempty"`
	CheckThread          string             `json:"check_thread,omitempty"`
	Replayed             bool               `json:"replayed,omitempty"`
	Indeterminate        bool               `json:"indeterminate,omitempty"`
	Item                 string             `json:"item,omitempty"`
	Assignee             string             `json:"assignee,omitempty"`
	Tracker              string             `json:"tracker,omitempty"`
	BusClosed            bool               `json:"bus_closed,omitempty"`
	OK                   bool               `json:"ok,omitempty"`
	Choices              []TeamCreateChoice `json:"choices,omitempty"`
	Payload              json.RawMessage    `json:"payload,omitempty"`
	LogStep              string             `json:"-"`
	LogCause             string             `json:"-"`
	forbidden            bool
	ownerIdentityRefusal bool
}

// OutcomeChoiceSaved marks a result that came after the owner's choice was
// recorded and before the work was finished. Something was saved, so the
// result is not "nothing was sent"; Retry says that the same request, sent
// again, can finish the work.
const OutcomeChoiceSaved = "choice_saved"

// answerStatus is the HTTP status of an answer result, on every route that
// returns one. An unknown result comes first: a page reads a 4xx as "not
// sent", and that is false when the board may have saved or sent something.
func answerStatus(result AnswerResult) int {
	switch {
	case result.Indeterminate || result.CheckThread != "":
		return http.StatusBadGateway
	case result.forbidden || result.Outcome == "owner_proof_refused":
		return http.StatusForbidden
	case !result.OK && result.ID == "":
		return http.StatusConflict
	}
	return http.StatusOK
}

// MarkOwnerIdentityRefusal selects HTTP 403 without exposing internal roots
// or adding a client-visible JSON field.
func (r *AnswerResult) MarkOwnerIdentityRefusal() {
	r.forbidden, r.ownerIdentityRefusal = true, true
}

// MarkForbidden selects HTTP 403 for an action that needs stronger owner proof.
func (r *AnswerResult) MarkForbidden() {
	r.forbidden = true
}

func validOwnerActionID(id string) bool {
	// The first eight hex digits are the owner's creation minute. The
	// remaining twelve are random; one id never survives journal expiry.
	return boardcontract.ValidOwnerActionID(id)
}

// Select resolves only projected, owner-addressed questions. A separate
// send.handle action accepts a base or published child-session roster handle, todo or question, and
// literal stdin text. Other card actions and client argv authorize no delivery.
func (q AnswerRequest) Select(inbox Inbox) (QuestionPlan, string, error) {
	if q.Action == "overrule" {
		return q.selectOverrule(inbox)
	}
	var match *OwnerItem
	items := slices.Clip(inbox.Items)
	if inbox.Older != nil {
		items = append(items, inbox.Older.Owner...)
	}
	for i := range items {
		item := &items[i]
		if item.ID != q.Item && item.messageKey != q.Item {
			continue
		}
		if match != nil || item.question == nil {
			return QuestionPlan{}, "", errors.New("item is not a unique open owner question")
		}
		match = item
	}
	if match == nil {
		return QuestionPlan{}, "", ErrQuestionClosed
	}
	if match.Audit != nil {
		return q.selectReviewAudit(*match)
	}
	if match.question.IsReview() {
		body, err := q.reviewAnswerBody()
		if err != nil {
			return QuestionPlan{}, "", err
		}
		return *match.question, body, nil
	}
	if q.Disposition == "acknowledge" && (q.Option != "" || q.Text != ownerAcknowledgeText || len(q.Context) != 0) {
		return QuestionPlan{}, "", errors.New("acknowledgement does not match the existing status reply")
	}
	if q.Option != "" && q.Text != "" {
		return QuestionPlan{}, "", errors.New("answer does not match the current options")
	}
	if q.Text != "" {
		return *match.question, q.Text, nil
	}
	for _, option := range match.Options {
		if option.Label == q.Option {
			return *match.question, option.Label, nil
		}
	}
	return QuestionPlan{}, "", QuestionChanged("answer does not match the current options")
}

// The two review answers the page offers besides the owner's own words.
const (
	reviewApprove        = "Approve"
	reviewRequestChanges = "Request changes"
)

// reviewAnswerBody is the body of a page answer to a review request. Approve
// and Request changes open with the verdict words the review radar reads;
// Request changes needs the owner's words. Own words go as written.
func (q AnswerRequest) reviewAnswerBody() (string, error) {
	if q.Disposition != "" || len(q.Context) != 0 {
		return "", errors.New("a review takes Approve, Request changes or your own words")
	}
	switch q.Option {
	case reviewApprove:
		if q.Text != "" {
			return "", errors.New("the Approve answer takes no other words")
		}
		return "Go\nApproved.", nil
	case reviewRequestChanges:
		if strings.TrimSpace(q.Text) == "" {
			return "", errors.New("the Request changes answer needs your words")
		}
		return "Changes requested\n" + q.Text, nil
	case "":
		if strings.TrimSpace(q.Text) == "" {
			return "", errors.New("enter an answer")
		}
		return q.Text, nil
	}
	return "", errors.New("answer does not match the current options")
}

// selectReviewAudit requires one complete a1 batch decision or an explicit
// decline. Client text and alternate options cannot change the reply's shape.
func (q AnswerRequest) selectReviewAudit(item OwnerItem) (QuestionPlan, string, error) {
	if item.Audit == nil || item.Audit.review == nil {
		return QuestionPlan{}, "", errors.New("audit review is unavailable in this session")
	}
	if q.Disposition == "declined" {
		if q.Option != "" || q.Text != "" || len(q.Context) != 0 {
			return QuestionPlan{}, "", errors.New("decline accepts no other answer")
		}
		return *item.question, "Declined this review audit.", nil
	}
	if q.Disposition != "" || q.Option != "" || q.Text != "" {
		return QuestionPlan{}, "", errors.New("an audit accepts one batch decision or a decline")
	}
	var context map[string]any
	if err := json.Unmarshal(q.Context, &context); err != nil || context == nil {
		return QuestionPlan{}, "", errors.New("audit decision must be a JSON object")
	}
	decision, err := reviewaudit.ParseDecision(context)
	if err != nil || decision.Task != item.Audit.Task || decision.ReviewedEvent != item.Audit.ReviewedEvent || len(decision.Dispositions) != len(item.Audit.Findings) {
		return QuestionPlan{}, "", errors.New("audit decision does not match the current batch")
	}
	chosen := map[int]string{}
	for _, finding := range item.Audit.Findings {
		chosen[finding.Index] = ""
	}
	for _, disposition := range decision.Dispositions {
		if _, ok := chosen[disposition.Index]; !ok {
			return QuestionPlan{}, "", errors.New("audit decision names an unknown finding index")
		}
		chosen[disposition.Index] = disposition.Disposition
	}
	for _, disposition := range chosen {
		if disposition == "" {
			return QuestionPlan{}, "", errors.New("audit decision requires every sampled finding")
		}
	}
	// Never forward request context: parsed fields alone form the owner record.
	canonical, err := json.Marshal(map[string]any{
		"event": reviewaudit.DecisionEvent, "version": 1,
		"task": decision.Task, "reviewed_event": decision.ReviewedEvent,
		"dispositions": decision.Dispositions,
	})
	if err != nil {
		return QuestionPlan{}, "", errors.New("audit decision could not be encoded")
	}
	item.question.DecisionContext = canonical
	return *item.question, "Owner review dispositions.", nil
}

// selectOverrule resolves a decided record's option not taken into its
// reply plan. The body opens a todo the decider owes the owner.
func (q AnswerRequest) selectOverrule(inbox Inbox) (QuestionPlan, string, error) {
	var match *DecidedRecord
	for i := range inbox.Decided {
		rec := &inbox.Decided[i]
		if rec.ID != q.Item && rec.messageKey != q.Item {
			continue
		}
		if match != nil || rec.OverrulePlan == nil || rec.Replied != "" {
			return QuestionPlan{}, "", errors.New("item is not a unique open decided record")
		}
		match = rec
	}
	if match == nil {
		return QuestionPlan{}, "", errors.New("the decision left the overrule window or was already answered")
	}
	for _, label := range match.NotTaken {
		if label == q.Option {
			return *match.OverrulePlan, "Overrule: choose " + label, nil
		}
	}
	return QuestionPlan{}, "", errors.New("overrule does not match the options not taken")
}

type SubmitAnswer func(context.Context, AnswerRequest) AnswerResult

// SubmitGateDecision resolves one strict gate.deny envelope through the
// authenticated action-gate store. No browser field supplies
// its actor, session, tool binding, digest or root.
type SubmitGateDecision func(context.Context, AnswerRequest) AnswerResult

// SubmitDialogAnswer resolves one ordinary dialog.answer through the fresh
// projected dialog route and the dialog package's single write seam.
type SubmitDialogAnswer func(context.Context, AnswerRequest) AnswerResult

// answerTextMaxBytes is the UTF-8 byte limit for one interactive answer.
const answerTextMaxBytes = 64 << 10
const ownerAcknowledgeText = "Acknowledged."

// A JSON string can use six bytes for every text byte. The envelope leaves
// ample bounded room for that escaping and the action and item fields.
const answerRequestMaxBytes = 1 << 20

// answerTextLimit names answerTextMaxBytes on a page. Pages show no byte
// counts, so it is plain words; the server still enforces the exact limit.
const answerTextLimit = "the length limit"

func (l *Live) handleAnswer(w http.ResponseWriter, r *http.Request, origin string) {
	w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	w.Header().Set("Content-Type", "application/json")
	write := func(status int, result AnswerResult) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(result)
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		write(http.StatusMethodNotAllowed, AnswerResult{Reason: "use POST"})
		return
	}
	if len(r.Header.Values("Origin")) != 1 || r.Header.Get("Origin") != origin ||
		len(r.Header.Values("X-AMQ-Write-Token")) != 1 || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-AMQ-Write-Token")), []byte(l.WriteToken)) != 1 {
		write(http.StatusForbidden, AnswerResult{Reason: "page authority expired or invalid"})
		return
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" || len(r.Header.Values("Content-Type")) != 1 {
		write(http.StatusUnsupportedMediaType, AnswerResult{Reason: "expected JSON"})
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, answerRequestMaxBytes))
	if err != nil {
		write(http.StatusRequestEntityTooLarge, AnswerResult{Reason: "request exceeds the size limit or could not be read"})
		return
	}
	request, ok := decodeAnswer(raw)
	if !ok {
		write(http.StatusBadRequest, AnswerResult{Reason: "invalid answer request"})
		return
	}
	if len(request.Text) > answerTextMaxBytes {
		what := "the answer"
		switch request.Action {
		case ActionSendHandle:
			what = "the message"
		case ActionChangeModel:
			what = "the note"
		}
		write(http.StatusBadRequest, AnswerResult{Reason: what + " is over " + answerTextLimit})
		return
	}
	result := AnswerResult{Reason: "owner action resolver is unavailable"}
	if request.Action == ActionGateDeny || request.Action == ActionDialogAnswer {
		l.gateMu.Lock()
		if request.Action == ActionGateDeny && l.Gate != nil {
			result = l.Gate(r.Context(), request)
		} else if request.Action == ActionDialogAnswer && l.Dialog != nil {
			result = l.Dialog(r.Context(), request)
		}
		if result.ID != "" && result.Reason == "" && !result.Indeterminate {
			l.mu.Lock()
			l.gateRevision++
			l.mu.Unlock()
		}
		l.gateMu.Unlock()
	} else if l.Submit != nil {
		result = l.Submit(r.Context(), request)
	}
	if (request.Action == ActionChangeModel || request.Action == ActionChangeModelExecute) && result.Indeterminate && l.Logf != nil {
		// The question body and its command error never enter this diagnostic.
		l.Logf("model-change action=%s coder=%s reason=indeterminate-delivery", request.ActionID, request.Handle)
	}
	if request.Action == ActionRemoveCoder && result.Indeterminate && l.Logf != nil {
		l.Logf("coder-removal action=%s coder=%s reason=indeterminate-delivery", request.ActionID, request.Handle)
	}
	if request.Action == ActionSendHandle && result.Indeterminate && l.Logf != nil {
		// Do not log text or command errors: a failed delivery needs a durable
		// owner-visible decision without copying the message into server logs.
		l.Logf("owner-send action=%s recipient=%s reason=indeterminate-delivery", request.ActionID, request.Handle)
	}
	if result.Indeterminate && (request.Action == ActionCloseSession || request.Action == ActionResumeSession) && l.Logf != nil {
		l.Logf("owner-launch action=%s session=%s reason=indeterminate-launch", request.ActionID, request.Session)
	}
	if result.ownerIdentityRefusal && l.Logf != nil {
		l.Logf("owner-proof action=%s op=%s cause=agent-identity", request.ActionID, request.Action)
	}
	write(answerStatus(result), result)
}

func uniqueJSONKeys(raw []byte) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	if !uniqueJSONValue(d, 0) {
		return false
	}
	_, err := d.Token()
	return err == io.EOF
}

func uniqueJSONValue(d *json.Decoder, depth int) bool {
	if depth > 16 {
		return false
	}
	token, err := d.Token()
	if err != nil {
		return false
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return true
	}
	switch delim {
	case '{':
		keys := map[string]bool{}
		for d.More() {
			token, err := d.Token()
			key, ok := token.(string)
			if err != nil || !ok || keys[key] || !uniqueJSONValue(d, depth+1) {
				return false
			}
			keys[key] = true
		}
	case '[':
		for d.More() {
			if !uniqueJSONValue(d, depth+1) {
				return false
			}
		}
	default:
		return false
	}
	end, err := d.Token()
	expected := json.Delim(']')
	if delim == '{' {
		expected = '}'
	}
	return err == nil && end == expected
}

// Read exact, unique string fields. The default struct decoder accepts
// duplicate keys, case-insensitive keys and null string values.
func decodeAnswer(raw []byte) (AnswerRequest, bool) {
	if !utf8.Valid(raw) {
		return AnswerRequest{}, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return AnswerRequest{}, false
	}
	fields := map[string]string{}
	var rawContext json.RawMessage
	emptyOptional := false
	for d.More() {
		k, err := d.Token()
		if err != nil {
			return AnswerRequest{}, false
		}
		key, ok := k.(string)
		if !ok {
			return AnswerRequest{}, false
		}
		if _, exists := fields[key]; exists {
			return AnswerRequest{}, false
		}
		fields[key] = "set"
		switch key {
		case "action", "item", "option", "text", "action_id", "session", "handle", "kind", "model", "current_model", "generation", "reason", "disposition", "pr", "expect", "payload", "audience_role", "audience_session", "context":
		default:
			return AnswerRequest{}, false
		}
		if key == "context" {
			if err := d.Decode(&rawContext); err != nil || !uniqueJSONKeys(rawContext) {
				return AnswerRequest{}, false
			}
			continue
		}
		v, err := d.Token()
		value, ok := v.(string)
		if err != nil || !ok || (strings.TrimSpace(value) == "" && key != "text" && key != "current_model") {
			return AnswerRequest{}, false
		}
		fields[key] = value
		emptyOptional = emptyOptional || (strings.TrimSpace(value) == "")
	}
	if t, err := d.Token(); err != nil || t != json.Delim('}') {
		return AnswerRequest{}, false
	}
	if _, err := d.Token(); err != io.EOF {
		return AnswerRequest{}, false
	}
	q := AnswerRequest{Action: fields["action"], Item: fields["item"], Option: fields["option"], Text: fields["text"],
		ActionID: fields["action_id"], Session: fields["session"], Handle: fields["handle"], Kind: fields["kind"], Generation: fields["generation"],
		Model: fields["model"], CurrentModel: fields["current_model"],
		Reason: fields["reason"], Disposition: fields["disposition"], PR: fields["pr"], Expect: fields["expect"], Payload: fields["payload"],
		AudienceRole: fields["audience_role"], AudienceSession: fields["audience_session"], Context: rawContext}
	// Empty text and current alias are meaningful only to a model request.
	// Every legacy request keeps its original non-empty field validation.
	if q.Action != ActionChangeModel && q.Action != ActionChangeModelExecute && emptyOptional {
		return AnswerRequest{}, false
	}
	fieldsBesideIDEmpty := q.Session == "" && q.Handle == "" && q.Kind == "" && q.Generation == "" && q.Model == "" && q.CurrentModel == "" && q.Payload == "" && q.Reason == "" && q.Disposition == "" && q.PR == "" && q.Expect == ""
	standardFieldsEmpty := q.ActionID == "" && fieldsBesideIDEmpty
	awayFieldsEmpty := q.Item == "" && q.Option == "" && q.Text == "" && q.ActionID == "" && q.Session == "" && q.Handle == "" && q.Kind == "" && q.Generation == "" && q.Model == "" && q.CurrentModel == "" && q.Reason == "" && q.Disposition == "" && q.PR == "" && q.Expect == ""
	if q.Action != "answer" && len(q.Context) > 0 {
		return AnswerRequest{}, false
	}
	if q.Action == "add-order" {
		return q, q.Item == "" && q.Option == "" && q.Text != "" && (q.AudienceRole == "" || q.AudienceSession == "") && validOrderAudience(q.AudienceRole) && validOrderAudience(q.AudienceSession) && standardFieldsEmpty
	}
	if q.Action == "change-order" {
		return q, q.Item != "" && q.Option == "" && q.Text != "" && q.AudienceRole == "" && q.AudienceSession == "" && standardFieldsEmpty
	}
	if q.AudienceRole != "" || q.AudienceSession != "" {
		return AnswerRequest{}, false
	}
	switch q.Action {
	case ActionStartAway, ActionReturnAway:
		return q, awayFieldsEmpty && q.Payload != ""
	case ActionDismissMessages, ActionRestoreMessages:
		_, ok := q.MessageKeys()
		return q, ok && len(fields) == 2
	case "withdraw-order":
		return q, q.Item != "" && q.Option == "" && q.Text == "" && q.Disposition == "" && standardFieldsEmpty
	case "answer":
		// Disposition has its own audit-decline validation below.
		answerFieldsEmpty := q.ActionID == "" && q.Session == "" && q.Handle == "" && q.Kind == "" && q.Generation == "" && q.Model == "" && q.CurrentModel == "" && q.Reason == "" && q.PR == "" && q.Expect == ""
		if q.Item == "" || !answerFieldsEmpty {
			return AnswerRequest{}, false
		}
		if q.Disposition == "acknowledge" {
			return q, q.Option == "" && q.Text == ownerAcknowledgeText && len(q.Context) == 0
		}
		if q.Disposition != "" {
			return q, q.Disposition == "declined" && q.Option == "" && q.Text == ""
		}
		if len(q.Context) > 0 {
			return q, q.Option == "" && q.Text == ""
		}
		// Request changes on a review carries the owner's words with it.
		if q.Option == reviewRequestChanges && q.Text != "" {
			return q, true
		}
		return q, (q.Option != "") != (q.Text != "")
	case "overrule":
		// An overrule may carry an action id: the journal then tells a retry
		// of the same click from a second overrule.
		return q, q.Item != "" && (q.ActionID == "" || validOwnerActionID(q.ActionID)) && fieldsBesideIDEmpty && q.Option != "" && q.Text == ""
	case ActionSendHandle:
		return q, validOwnerSendShape(q)
	case ActionChangeModel:
		return q, validModelChangeShape(q)
	case ActionChangeModelExecute:
		return q, validModelChangeExecutionShape(q)
	case ActionRemoveCoder:
		return q, validCoderRemovalShape(q)
	case ActionCloseSession, ActionResumeSession:
		return q, validOwnerLaunchShape(q)
	case ActionPermlearnBlock, ActionPermlearnWrite:
		return q, q.Item != "" && q.Option != "" && q.Text == "" && standardFieldsEmpty && len(q.Context) == 0
	case ActionDialogAnswer:
		if len(fields) != 4 || q.Item == "" || !validSHA256Digest(q.Expect) || (q.Option != "") == (q.Text != "") {
			return AnswerRequest{}, false
		}
		for key := range fields {
			if key != "action" && key != "item" && key != "expect" && key != "option" && key != "text" {
				return AnswerRequest{}, false
			}
		}
		return q, true
	case ActionInstructionAccept:
		return q, ValidateInstructionAccept(q)
	case ActionInstructionDone, ActionInstructionDrop, ActionInstructionAgain:
		return q, q.Payload == "" && ValidateInstructionAction(q)
	case ActionGateDeny:
		// The state, actor/session and exact tool call come from the authorized
		// store. The client selects only denial; agent text and claimed identity
		// or tool binding are never owner evidence.
		if len(fields) != 3 {
			return AnswerRequest{}, false
		}
		for key := range fields {
			if key != "action" && key != "item" && key != "action_id" {
				return AnswerRequest{}, false
			}
		}
		return q, validGateRequestID(q.Item) && validOwnerActionID(q.ActionID)
	default:
		return AnswerRequest{}, false
	}
}

// WithAnswerSnapshot serializes the published check and the caller's canonical
// read and reply across all serving processes for the project.
func (s Store) WithAnswerSnapshot(ctx context.Context, fn func(Snapshot)) error {
	if err := s.validateIdentity(ctx); err != nil {
		return err
	}
	if err := s.safeDirectory(); err != nil {
		return err
	}
	path := filepath.Join(s.Dir, "owner-answer.lock")
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return errors.New("unsafe board answer lock")
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	return lock.WithExclusiveFileLockUntil(path, func() bool { return ctx.Err() != nil }, func() error {
		state, err := s.ReadContext(ctx)
		if err != nil {
			return err
		}
		fn(state)
		return nil
	})
}
