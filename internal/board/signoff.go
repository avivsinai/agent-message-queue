package board

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/passkey"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
)

const (
	signoffLifetime = 60 * time.Second
	signoffMaxLive  = 16

	// SignoffIPv4OnlyReason is the shared card and route refusal of a serve
	// that could not prove that it holds every localhost address of its port.
	SignoffIPv4OnlyReason = "signed answers are not available: the board could not take the IPv6 localhost address of its port; restart the board service, or answer in the terminal or on the phone"
)

// SignoffChallenge returns the WebAuthn bytes that bind one answer and nonce.
// Length prefixes keep every field unambiguous. The action digest also binds
// the queue, current question, route, options, and one-way mark. No signed
// byte names a credential: the browser chooses the key.
func SignoffChallenge(item, option, bodyDigest, nonce string) []byte {
	hash := sha256.New()
	_, _ = hash.Write([]byte("amq-board/signoff-v1\x00"))
	for _, field := range []string{nonce, item, option, bodyDigest} {
		_ = binary.Write(hash, binary.BigEndian, uint32(len(field)))
		_, _ = hash.Write([]byte(field))
	}
	return hash.Sum(nil)
}

// signoffDigestDocument is internal hashing input, never a public face.
type signoffDigestDocument struct {
	Request  AnswerRequest
	Question QuestionPlan
	Door     string
	Options  []OwnerOption
}

type signoffDisplayedDocument struct {
	Item        string
	Title       string
	Body        string
	BodyCut     bool
	Summary     string
	Recommended string
	Why         string
	LookFor     string
	IfLater     string
	Links       []format.Link
	Question    QuestionPlan
	Door        string
	Options     []OwnerOption
}

// displayedQuestionDigest binds the question text and guidance the page
// renders, plus its identity, plan, door and options. Thread messages, sender
// label, reply-by, blocking and effort stay outside: a signature answers the
// question, not the changing conversation or triage metadata.
func displayedQuestionDigest(item OwnerItem, plan QuestionPlan) string {
	itemID := item.ID
	if item.messageKey != "" {
		itemID = item.messageKey
	}
	raw, err := json.Marshal(signoffDisplayedDocument{
		Item: itemID, Title: item.Title, Body: item.Body, BodyCut: item.BodyCut,
		Summary: item.Summary, Recommended: item.Recommended, Why: item.Why,
		LookFor: item.LookFor, IfLater: item.IfLater, Links: item.Links,
		Question: plan, Door: item.Door, Options: item.Options,
	})
	if err != nil {
		return ""
	}
	return "sha256:" + hex.EncodeToString(sum256(raw))
}

// bindDisplayedQuestionDigests captures the raw question before pageOwnerItems
// replaces private project folders with display labels. The page carries this
// digest instead of hashing the masked text a second time.
func bindDisplayedQuestionDigests(items []OwnerItem) []OwnerItem {
	items = slices.Clone(items)
	for index := range items {
		item := &items[index]
		if item.Door == DoorOneWay && item.question != nil {
			item.displayedDigest = displayedQuestionDigest(*item, *item.question)
		}
	}
	return items
}

// OneWayAnswerDigest binds the current question snapshot to the requested
// answer. oneWay is false for every ordinary two-way answer.
func OneWayAnswerDigest(q AnswerRequest, inbox Inbox, rootID string) (digest string, oneWay bool, err error) {
	if q.Action != "answer" {
		return "", false, nil
	}
	// Clip so append never writes into the shared live model's array.
	items := slices.Clip(inbox.Items)
	if inbox.Older != nil {
		items = append(items, inbox.Older.Owner...)
	}
	var match *OwnerItem
	for index := range items {
		item := &items[index]
		if item.ID != q.Item && item.messageKey != q.Item {
			continue
		}
		if match != nil {
			return "", false, errors.New("item is not a unique open owner question")
		}
		match = item
	}
	if match == nil || match.Door != DoorOneWay || match.question == nil {
		return "", false, nil
	}
	if (q.Option == "") == (q.Text == "") {
		return "", true, errors.New("one-way answers require one named option or exact free text")
	}
	if rootID == "" {
		return "", true, errors.New("the board does not know its queue; restart the board")
	}
	plan, selected, err := q.Select(inbox)
	if err == nil && q.Option != "" && selected != q.Option {
		err = errors.New("answer does not match the current options")
	}
	if err == nil && q.Text != "" && selected != q.Text {
		err = errors.New("answer text changed")
	}
	if err != nil {
		return "", true, err
	}
	if match.messageKey != "" {
		q.Item = match.messageKey
	}
	if q.Expect != "" && subtle.ConstantTimeCompare([]byte(q.Expect), []byte(displayedQuestionDigest(*match, plan))) != 1 {
		return "", true, errors.New("the question changed after it was displayed; reload the page")
	}
	raw, err := json.Marshal(signoffDigestDocument{Request: q, Question: plan, Door: match.Door, Options: match.Options})
	if err != nil {
		return "", true, errors.New("one-way answer could not be encoded")
	}
	return signoffRootDigest(rootID, raw), true, nil
}

// signoffRootDigest binds an action to its queue, so a signature made for one
// project is refused in another.
func signoffRootDigest(rootID string, action []byte) string {
	bound := binary.BigEndian.AppendUint32(nil, uint32(len(rootID)))
	bound = append(append(bound, rootID...), action...)
	return hex.EncodeToString(sum256(bound))
}

func sum256(raw []byte) []byte {
	sum := sha256.Sum256(raw)
	return sum[:]
}

type DialogSignoffBinding struct {
	Digest, RequestID, ToolCallID, DialogID string
	OptionLabel, ToolDigest, RouteRootID    string
	RouteScope                              actiongate.RootScope
}

// DialogSignoffBinder derives one signed dialog binding from server state.
type DialogSignoffBinder func(model Model, q AnswerRequest) (DialogSignoffBinding, error)

type dialogSignoffDigestDocument struct {
	Request AnswerRequest
	Binding DialogSignoffBinding
}

// DialogAnswerBinding binds the exact gate request, dialog, option and route.
func DialogAnswerBinding(q AnswerRequest, selected InboxDialog, toolDigest string) (DialogSignoffBinding, error) {
	binding := DialogSignoffBinding{RequestID: selected.ApprovalRequest, ToolCallID: selected.ToolCallID,
		DialogID: selected.ID, OptionLabel: selected.ApprovalLabel, ToolDigest: toolDigest}
	if selected.ApprovalRoute != nil {
		binding.RouteRootID, binding.RouteScope = selected.ApprovalRoute.RootID, selected.ApprovalRoute.Scope
	}
	if q.Action != ActionDialogAnswer || q.Text != "" || q.Expect != selected.Digest ||
		q.Option == "" || q.Option != selected.ApprovalOption || binding.OptionLabel == "" || selected.ApprovalTool == "" || selected.ApprovalText == "" || binding.RequestID == "" || binding.ToolCallID == "" ||
		binding.RouteRootID == "" || len(toolDigest) != 64 {
		return DialogSignoffBinding{}, errors.New("dialog approval identity changed; refresh the board")
	}
	if decoded, err := hex.DecodeString(toolDigest); err != nil || len(decoded) != 32 || toolDigest != strings.ToLower(toolDigest) {
		return DialogSignoffBinding{}, errors.New("dialog approval identity changed; refresh the board")
	}
	raw, err := json.Marshal(dialogSignoffDigestDocument{Request: q, Binding: binding})
	if err != nil {
		return DialogSignoffBinding{}, errors.New("dialog approval could not be encoded")
	}
	binding.Digest = hex.EncodeToString(sum256(raw))
	return binding, nil
}

type signoffEntry struct {
	digest    string
	challenge []byte
	issuedAt  time.Time
}

// SignoffKeys reads the registered passkeys of one page host.
type SignoffKeys func(host string) ([]passkey.Registered, error)

type signoffState struct {
	keys    SignoffKeys
	entries map[string]signoffEntry
}

// SetSignoffKeys installs the key reader. Every challenge and every signature
// reads the keys again, so a new key works and a removed key stops at once.
func (l *Live) SetSignoffKeys(read SignoffKeys) { l.signoff.keys = read }

// signoffKeys returns the keys that can sign on the page origin, or one next
// step.
func (l *Live) signoffKeys(origin string, logReadError bool) ([]passkey.Registered, string, error) {
	host := signoffHost(origin)
	if l.signoff.keys == nil {
		return nil, "passkey unavailable; update the board", nil
	}
	keys, err := l.signoff.keys(host)
	if err != nil {
		if logReadError && l.Logf != nil {
			l.Logf("%v", err)
		}
		return nil, "the passkey file could not be read; run `amq-board passkey status` in your terminal", err
	}
	if len(keys) == 0 {
		add := "amq-board passkey add"
		if l.ProxyOrigin != "" && origin == l.ProxyOrigin {
			add += " --address " + origin
		}
		return nil, "no passkey is registered for " + host + "; run `" + add + "` in your terminal, then answer again", nil
	}
	return keys, "", nil
}

// signoffKey returns the registered key that the browser chose.
func (l *Live) signoffKey(origin, credentialID string, logReadError bool) (passkey.Registered, string, error) {
	keys, refused, readErr := l.signoffKeys(origin, logReadError)
	if refused != "" {
		return passkey.Registered{}, refused, readErr
	}
	for _, key := range keys {
		if key.CredentialID == credentialID {
			return key, "", nil
		}
	}
	return passkey.Registered{}, "this passkey is not registered for " + signoffHost(origin) + "; run `amq-board passkey list` in your terminal", nil
}

// signoffHost is the relying party of a page origin: its host name without
// the port.
func signoffHost(origin string) string {
	parsed, err := url.Parse(origin)
	if err != nil {
		return ""
	}
	return parsed.Hostname()
}

// signoffWire carries public action identifiers and request-only WebAuthn
// assertion data. Assertions and signatures are never journaled or published.
type signoffWire struct {
	Action        string
	ActionID      string
	Item          string
	Option        string
	Text          string
	Expect        string
	Nonce         string
	CredentialID  string
	ClientData    string
	Authenticator string
	Signature     string
}

func (wire *signoffWire) UnmarshalJSON(raw []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	opening, err := decoder.Token()
	if err != nil || opening != json.Delim('{') {
		return errors.New("signoff answer must be an object")
	}
	seen := map[string]bool{}
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] {
			return errors.New("signoff answer has a duplicate or invalid field")
		}
		seen[key] = true
		var value string
		if err := decoder.Decode(&value); err != nil {
			return errors.New("signoff answer fields must be strings")
		}
		switch key {
		case "action":
			wire.Action = value
		case "item":
			wire.Item = value
		case "action_id":
			wire.ActionID = value
		case "option":
			wire.Option = value
		case "text":
			wire.Text = value
		case "expect":
			wire.Expect = value
		case "nonce":
			wire.Nonce = value
		case "credential_id":
			wire.CredentialID = value
		case "client_data_json":
			wire.ClientData = value
		case "authenticator_data":
			wire.Authenticator = value
		case "signature":
			wire.Signature = value
		default:
			return fmt.Errorf("unknown signoff field %q", key)
		}
	}
	closing, err := decoder.Token()
	if err != nil || closing != json.Delim('}') {
		return errors.New("signoff answer is not closed")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("signoff answer has trailing data")
	}
	return nil
}

func (wire signoffWire) request() AnswerRequest {
	return AnswerRequest{Action: wire.Action, ActionID: wire.ActionID, Item: wire.Item, Option: wire.Option, Text: wire.Text, Expect: wire.Expect}
}

// decodeSignoff applies the ordinary answer route's body and text limits; the
// signed POST also carries the assertion fields. It returns a refusal reason.
func decodeSignoff(w http.ResponseWriter, r *http.Request, invalid string) (signoffWire, string) {
	var wire signoffWire
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, answerRequestMaxBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil {
		return signoffWire{}, invalid
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return signoffWire{}, invalid
	}
	switch wire.Action {
	case "answer":
		if wire.Item == "" || (wire.Option == "") == (wire.Text == "") || (wire.Expect != "" && !validSHA256Digest(wire.Expect)) {
			return signoffWire{}, invalid
		}
	case ActionPermlearnWrite:
		if wire.Item == "" || wire.Option == "" || wire.Text != "" || wire.Expect != "" {
			return signoffWire{}, invalid
		}
	case ActionDialogAnswer:
		if wire.Item == "" || wire.Option == "" || wire.Text != "" || !validSHA256Digest(wire.Expect) {
			return signoffWire{}, invalid
		}
	case ActionTeamCreate:
		if !validOwnerActionID(wire.ActionID) || wire.Item != wire.ActionID ||
			wire.Option != TeamRequestApprove && wire.Option != TeamRequestDecline || wire.Text != "" || !validSHA256Digest(wire.Expect) {
			return signoffWire{}, invalid
		}
	default:
		return signoffWire{}, invalid
	}
	if len(wire.Text) > answerTextMaxBytes {
		return signoffWire{}, "the answer is over " + answerTextLimit
	}
	return wire, ""
}

// SetSignoffUnavailable removes page answer controls from one-way cards and
// signed dialog approvals, and leaves terminal actions beside the visible reason.
func SetSignoffUnavailable(model *Model, reason string) {
	// The serve cache hands out its model by value: write only to copies.
	refuse := func(items []OwnerItem) []OwnerItem {
		items = slices.Clone(items)
		for index := range items {
			if items[index].Door == DoorOneWay && items[index].question != nil {
				items[index].signoffUnavailable = true
				items[index].NoAnswer = reason
			}
			if items[index].dialog != nil && items[index].dialog.Permission && items[index].dialog.ApprovalOption != "" {
				route := *items[index].dialog
				approvalOption := route.ApprovalOption
				options := slices.Clone(items[index].Options)
				optionNumbers := slices.Clone(route.OptionNumbers)
				route.ApprovalOption = ""
				if len(options) != len(optionNumbers) {
					options, optionNumbers = nil, nil
				} else {
					for i := len(options) - 1; i >= 0; i-- {
						if strconv.Itoa(optionNumbers[i]) == approvalOption {
							options = slices.Delete(options, i, i+1)
							optionNumbers = slices.Delete(optionNumbers, i, i+1)
						}
					}
				}
				items[index].Options = options
				route.OptionNumbers = optionNumbers
				items[index].dialog = &route
				items[index].NoAnswer = reason
			}
			if items[index].permissionLearning {
				items[index].Options = slices.DeleteFunc(slices.Clone(items[index].Options), func(option OwnerOption) bool {
					return option.Label == permlearn.WriteDecisionLabel()
				})
			}
		}
		return items
	}
	model.Inbox.Items = refuse(model.Inbox.Items)
	if model.Inbox.Older != nil {
		older := *model.Inbox.Older
		older.Owner = refuse(older.Owner)
		model.Inbox.Older = &older
	}
}

// signoffAuthorized accepts a signed-answer request only from a page on origin,
// which is the localhost address of this board's listener or its ProxyOrigin.
func (l *Live) signoffAuthorized(w http.ResponseWriter, r *http.Request, origin string) bool {
	parsed, err := url.Parse(origin)
	if err == nil && parsed.Hostname() == "127.0.0.1" {
		writeSignoffError(w, http.StatusForbidden, SignoffIPv4OnlyReason)
		return false
	}
	proxied := l.ProxyOrigin != "" && origin == l.ProxyOrigin
	if err != nil || (!proxied && (parsed.Hostname() != "localhost" || parsed.Port() == "")) || r.Host != parsed.Host ||
		len(r.Header.Values("Origin")) != 1 || r.Header.Get("Origin") != origin ||
		len(r.Header.Values("X-AMQ-Write-Token")) != 1 || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-AMQ-Write-Token")), []byte(l.WriteToken)) != 1 {
		writeSignoffError(w, http.StatusForbidden, "page authority expired or invalid")
		return false
	}
	return true
}

func writeSignoffError(w http.ResponseWriter, status int, reason string) {
	writeSignoffResult(w, status, AnswerResult{Reason: reason})
}

func writeSignoffResult(w http.ResponseWriter, status int, result AnswerResult) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(result)
}

func (l *Live) signoffDigest(ctx context.Context, q AnswerRequest) (DialogSignoffBinding, error) {
	if q.Action == ActionTeamCreate {
		if l.TeamCreateDigest == nil {
			return DialogSignoffBinding{}, errors.New("team request signoff is unavailable")
		}
		digest, err := l.TeamCreateDigest(ctx, q)
		return DialogSignoffBinding{Digest: digest}, err
	}
	if q.Action == ActionPermlearnWrite {
		if l.PermlearnDigest == nil {
			return DialogSignoffBinding{}, errors.New("permission write signoff is unavailable")
		}
		digest, err := l.PermlearnDigest(ctx, q)
		return DialogSignoffBinding{Digest: digest}, err
	}
	l.mu.Lock()
	model := l.model
	l.mu.Unlock()
	if q.Action == ActionDialogAnswer {
		if l.DialogSignoff == nil {
			return DialogSignoffBinding{}, errors.New("dialog approval state is unavailable; update the board")
		}
		return l.DialogSignoff(model, q)
	}
	digest, oneWay, err := OneWayAnswerDigest(q, model.Inbox, l.RootID)
	if err != nil {
		return DialogSignoffBinding{}, err
	}
	if !oneWay {
		if _, _, err := q.Select(model.Inbox); errors.Is(err, ErrQuestionClosed) {
			return DialogSignoffBinding{}, err
		}
		return DialogSignoffBinding{}, errors.New("this answer is not a one-way door")
	}
	if !validSHA256Digest(q.Expect) {
		return DialogSignoffBinding{}, errors.New("reload the page before signing this answer")
	}
	return DialogSignoffBinding{Digest: digest}, nil
}

func (l *Live) handleSignoffChallenge(w http.ResponseWriter, r *http.Request, origin string) {
	if r.Method != http.MethodPost || !l.signoffAuthorized(w, r, origin) {
		if r.Method != http.MethodPost {
			writeSignoffError(w, http.StatusMethodNotAllowed, "use POST")
		}
		return
	}
	wire, refused := decodeSignoff(w, r, "invalid one-way answer")
	if refused != "" {
		writeSignoffError(w, http.StatusBadRequest, refused)
		return
	}
	keys, refused, _ := l.signoffKeys(origin, true)
	if refused != "" {
		writeSignoffError(w, http.StatusForbidden, refused)
		return
	}
	binding, err := l.signoffDigest(r.Context(), wire.request())
	if err != nil {
		writeSignoffError(w, http.StatusConflict, err.Error())
		return
	}
	nonceRaw := make([]byte, 32)
	if _, err := rand.Read(nonceRaw); err != nil {
		writeSignoffError(w, http.StatusInternalServerError, "could not create a challenge")
		return
	}
	nonce := hex.EncodeToString(nonceRaw)
	now := l.Now()
	l.signoffMu.Lock()
	defer l.signoffMu.Unlock()
	l.sweepSignoff(now)
	if len(l.signoff.entries) >= signoffMaxLive {
		writeSignoffError(w, http.StatusTooManyRequests, "too many live passkey challenges; finish one or wait for expiry")
		return
	}
	challenge := SignoffChallenge(wire.Item, wire.Option, binding.Digest, nonce)
	if l.signoff.entries == nil {
		l.signoff.entries = map[string]signoffEntry{}
	}
	l.signoff.entries[nonce] = signoffEntry{digest: binding.Digest, challenge: challenge, issuedAt: now}
	// Public, non-secret WebAuthn inputs. Assertions and signatures never
	// enter the journal, model, or challenge response.
	ids := make([]string, len(keys))
	for index, key := range keys {
		ids[index] = key.CredentialID
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"nonce": nonce, "challenge": base64.RawURLEncoding.EncodeToString(challenge),
		"credential_ids": ids, "rp_id": signoffHost(origin),
		// A page that stays open across a board update runs the script of the
		// earlier release, which reads only this field.
		"credential_id": ids[0],
	})
}

func (l *Live) sweepSignoff(now time.Time) {
	for nonce, entry := range l.signoff.entries {
		if !now.Before(entry.issuedAt.Add(signoffLifetime)) {
			delete(l.signoff.entries, nonce)
		}
	}
}

// takeSignoff consumes a nonce: only the first signed POST gets its entry.
func (l *Live) takeSignoff(nonce string) (signoffEntry, bool) {
	l.signoffMu.Lock()
	defer l.signoffMu.Unlock()
	entry, ok := l.signoff.entries[nonce]
	delete(l.signoff.entries, nonce)
	return entry, ok
}

// verifySignoff checks the assertion of a consumed challenge against the key
// that the browser chose. A dialog answer also returns its approval proof.
func verifySignoff(wire signoffWire, entry signoffEntry, key passkey.Key, binding DialogSignoffBinding, originOK func(string) bool, now time.Time) (*passkey.BoardSignoff, error) {
	if !now.Before(entry.issuedAt.Add(signoffLifetime)) {
		return nil, errors.New("passkey challenge expired")
	}
	if subtle.ConstantTimeCompare([]byte(entry.digest), []byte(binding.Digest)) != 1 {
		return nil, errors.New("the one-way answer changed after the challenge")
	}
	failed := errors.New("passkey verification failed; use the terminal or phone answer path")
	if wire.Action == ActionDialogAnswer {
		proof, err := passkey.VerifyBoardSignoff(key, entry.challenge, originOK, wire.Authenticator, wire.ClientData, wire.Signature,
			binding.RequestID, binding.ToolCallID, binding.Digest, binding.Digest, binding.ToolDigest)
		if err != nil {
			return nil, failed
		}
		return &proof, nil
	}
	if err := passkey.VerifyAssertion(key, entry.challenge, originOK, wire.Authenticator, wire.ClientData, wire.Signature); err != nil {
		return nil, failed
	}
	return nil, nil
}

// handleSignoffAnswer verifies one signed answer and delivers it at once: the
// passkey prompt is the owner's confirmation.
func (l *Live) handleSignoffAnswer(w http.ResponseWriter, r *http.Request, origin string) {
	if r.Method != http.MethodPost || !l.signoffAuthorized(w, r, origin) {
		if r.Method != http.MethodPost {
			writeSignoffError(w, http.StatusMethodNotAllowed, "use POST")
		}
		return
	}
	wire, refused := decodeSignoff(w, r, "invalid signed answer")
	if refused == "" && (wire.Nonce == "" || wire.CredentialID == "") {
		refused = "invalid signed answer"
	}
	if refused != "" {
		writeSignoffError(w, http.StatusBadRequest, refused)
		return
	}
	if wire.Action == ActionDialogAnswer && (l.Dialog == nil || l.DialogSignoff == nil) {
		refused = "dialog approval state is unavailable; update the board"
	}
	if wire.Action != ActionDialogAnswer && l.Submit == nil {
		refused = "passkey unavailable; use the terminal or phone answer path"
	}
	if refused != "" {
		writeSignoffError(w, http.StatusForbidden, refused)
		return
	}
	// Consume the nonce before any check that the first POST can change: a
	// repeat must not read as "not sent" when the first one was delivered.
	entry, ok := l.takeSignoff(wire.Nonce)
	if !ok {
		writeSignoffResult(w, http.StatusBadGateway, AnswerResult{Indeterminate: true, Reason: "passkey challenge is unknown or already used; this request sent nothing"})
		return
	}
	key, refused, _ := l.signoffKey(origin, wire.CredentialID, true)
	if refused != "" {
		writeSignoffError(w, http.StatusForbidden, refused)
		return
	}
	binding, err := l.signoffDigest(r.Context(), wire.request())
	if err != nil {
		result := AnswerResult{Reason: err.Error()}
		// The page offers no terminal answer for a closed question: that
		// would answer it twice.
		if errors.Is(err, ErrQuestionClosed) {
			result.Outcome = "closed"
		}
		writeSignoffResult(w, http.StatusConflict, result)
		return
	}
	now := l.Now()
	approval, err := verifySignoff(wire, entry, key.Key(), binding, func(signed string) bool { return signed == origin }, now)
	if err != nil {
		writeSignoffError(w, http.StatusForbidden, err.Error())
		return
	}
	q := wire.request()
	q.SetSignoffProof(binding.Digest, key.CredentialID)
	q.SetSignoffKey(key)
	// The wait for the owner answer lock can outlast the signature's lifetime.
	q.SetSignoffDeadline(entry.issuedAt.Add(signoffLifetime))
	if approval != nil {
		q.SetBoardApproval(*approval)
	}
	q.SetSignoffGuard(func(context.Context) error {
		current, refused, _ := l.signoffKey(origin, key.CredentialID, true)
		if refused == "" && current.Key() != key.Key() {
			refused = "the registered passkey changed; answer again"
		}
		if refused != "" {
			return errors.New(refused)
		}
		return nil
	})
	// The owner has confirmed: a page that closes now does not stop the answer.
	ctx := context.WithoutCancel(r.Context())
	var result AnswerResult
	if wire.Action == ActionDialogAnswer {
		result = l.Dialog(ctx, q)
	} else {
		result = l.Submit(ctx, q)
	}
	if result.ID != "" && !result.Indeterminate && l.Logf != nil {
		name, fingerprint := q.SignoffKey()
		l.Logf("board signoff receipt=%s item_digest=%s option=%s key=%q fingerprint=%s at=%s", result.ID, binding.Digest, q.Option, name, fingerprint, l.Now().UTC().Format(time.RFC3339))
	}
	status := http.StatusOK
	// An unknown result comes first: the page reads each 4xx as "not sent".
	if result.Indeterminate || result.CheckThread != "" {
		status = http.StatusBadGateway
	} else if result.forbidden || result.Outcome == "owner_proof_refused" {
		status = http.StatusForbidden
	} else if !result.OK && result.ID == "" {
		status = http.StatusConflict
	}
	writeSignoffResult(w, status, result)
}
