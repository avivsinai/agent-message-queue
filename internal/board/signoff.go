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
	"github.com/avivsinai/agent-message-queue/internal/passkey"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
)

const (
	signoffLifetime = 60 * time.Second
	signoffUndoHold = 15 * time.Second
	signoffMaxLive  = 16

	// SignoffIPv4OnlyReason is the shared card, route, and registration refusal
	// for a serve that has no proven localhost listener.
	SignoffIPv4OnlyReason = "signed answers are not available on this IPv4-only board; restart the board service, or answer in the terminal or on the phone"
)

// SignoffChallenge returns the WebAuthn bytes that bind one answer and nonce.
// Length prefixes keep every field unambiguous. The action digest also binds
// the credential, current question, route, options, and one-way mark.
func SignoffChallenge(item, option, bodyDigest, nonce string) []byte {
	hash := sha256.New()
	_, _ = hash.Write([]byte("amq-board/signoff-v1\x00"))
	for _, field := range []string{nonce, item, option, bodyDigest} {
		_ = binary.Write(hash, binary.BigEndian, uint32(len(field)))
		_, _ = hash.Write([]byte(field))
	}
	return hash.Sum(nil)
}

// TeamCreateSignoffDigest binds one registered credential to the exact
// server-confirmed team creation. Length prefixes keep fields unambiguous.
func TeamCreateSignoffDigest(credentialID, actionID, confirmationDigest string) string {
	hash := sha256.New()
	_, _ = hash.Write([]byte("amq-board/team-create-signoff-v1\x00"))
	for _, field := range []string{credentialID, actionID, confirmationDigest} {
		_ = binary.Write(hash, binary.BigEndian, uint32(len(field)))
		_, _ = hash.Write([]byte(field))
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// signoffDigestDocument is internal hashing input, never a public face.
type signoffDigestDocument struct {
	Request      AnswerRequest
	Question     QuestionPlan
	Door         string
	Options      []OwnerOption
	CredentialID string
}

// OneWayAnswerDigest binds the current question snapshot to the requested
// answer. oneWay is false for every ordinary two-way answer.
func OneWayAnswerDigest(q AnswerRequest, inbox Inbox, credentialID string) (digest string, oneWay bool, err error) {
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
	raw, err := json.Marshal(signoffDigestDocument{Request: q, Question: plan, Door: match.Door, Options: match.Options, CredentialID: credentialID})
	if err != nil {
		return "", true, errors.New("one-way answer could not be encoded")
	}
	return hex.EncodeToString(sum256(raw)), true, nil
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
type DialogSignoffBinder func(model Model, q AnswerRequest, credentialID string) (DialogSignoffBinding, error)

type dialogSignoffDigestDocument struct {
	Request      AnswerRequest
	Binding      DialogSignoffBinding
	CredentialID string
}

// DialogAnswerBinding binds the exact gate request, dialog, option and route.
func DialogAnswerBinding(q AnswerRequest, selected InboxDialog, toolDigest, credentialID string) (DialogSignoffBinding, error) {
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
	raw, err := json.Marshal(dialogSignoffDigestDocument{Request: q, Binding: binding, CredentialID: credentialID})
	if err != nil {
		return DialogSignoffBinding{}, errors.New("dialog approval could not be encoded")
	}
	binding.Digest = hex.EncodeToString(sum256(raw))
	return binding, nil
}

type signoffEntry struct {
	digest     string
	challenge  []byte
	issuedAt   time.Time
	consumedAt time.Time
	verifiedAt time.Time
	key        passkey.Key
	credential string
	approval   *passkey.BoardSignoff
}

type signoffState struct {
	key     *passkey.Key
	current func(context.Context) *passkey.Key
	entries map[string]signoffEntry
}

// SetSignoffKey installs only the registered public key that serve read at
// startup, and current, which reads the registered key again. The
// authenticator retains the private key. A removed or replaced key refuses
// sign-offs until the board restarts.
func (l *Live) SetSignoffKey(key *passkey.Key, current func(context.Context) *passkey.Key) {
	l.signoff.key, l.signoff.current = key, current
}

// signoffKey returns the pinned key only while the store still holds it.
func (l *Live) signoffKey(ctx context.Context) (passkey.Key, string) {
	if l.signoff.key == nil || l.signoff.current == nil {
		return passkey.Key{}, "passkey unavailable; restart the board to use the registered passkey, or use the terminal or phone answer path"
	}
	current := l.signoff.current(ctx)
	if current == nil {
		return passkey.Key{}, "passkey unavailable; restart the board to use the registered passkey, or use the terminal or phone answer path"
	}
	if *current != *l.signoff.key {
		return passkey.Key{}, "the registered passkey changed; restart the board, or use the terminal or phone answer path"
	}
	return *l.signoff.key, ""
}

// signoffWire carries public action identifiers and request-only WebAuthn
// assertion data. Assertions and signatures are never journaled or published.
type signoffWire struct {
	Action        string
	Item          string
	Option        string
	Text          string
	ActionID      string
	Payload       string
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
		case "option":
			wire.Option = value
		case "text":
			wire.Text = value
		case "action_id":
			wire.ActionID = value
		case "payload":
			wire.Payload = value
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
	return AnswerRequest{Action: wire.Action, Item: wire.Item, Option: wire.Option, Text: wire.Text,
		ActionID: wire.ActionID, Payload: wire.Payload, Expect: wire.Expect}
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
		if wire.Item == "" || (wire.Option == "") == (wire.Text == "") || wire.Expect != "" || wire.ActionID != "" || wire.Payload != "" {
			return signoffWire{}, invalid
		}
	case ActionPermlearnWrite:
		if wire.Item == "" || wire.Option == "" || wire.Text != "" || wire.Expect != "" || wire.ActionID != "" || wire.Payload != "" {
			return signoffWire{}, invalid
		}
	case ActionDialogAnswer:
		if wire.Item == "" || wire.Option == "" || wire.Text != "" || !validDialogRequestDigest(wire.Expect) || wire.ActionID != "" || wire.Payload != "" {
			return signoffWire{}, invalid
		}
	case ActionTeamCreate:
		start, err := DecodeTeamCreateBrowserStartPayload(wire.Payload)
		if err != nil || start.ActionID != wire.ActionID || wire.Item != "" || wire.Option != "" || wire.Text != "" || wire.Expect != "" {
			return signoffWire{}, invalid
		}
	default:
		return signoffWire{}, invalid
	}
	if len(wire.Text) > answerTextMaxBytes {
		return signoffWire{}, fmt.Sprintf("the answer is %d bytes; the limit is %s", len(wire.Text), answerTextLimit())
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

func (l *Live) signoffAuthorized(w http.ResponseWriter, r *http.Request, host string) bool {
	parsed, err := url.Parse("http://" + host)
	if err == nil && parsed.Hostname() == "127.0.0.1" {
		writeSignoffError(w, http.StatusForbidden, SignoffIPv4OnlyReason)
		return false
	}
	if err == nil && parsed.Hostname() == "localhost" && loopbackHostAlias(host, r.Host) && r.Header.Get("Origin") == "http://"+r.Host {
		writeSignoffError(w, http.StatusForbidden, "signed answers need the page opened on localhost; change 127.0.0.1 to localhost in the address bar and answer again")
		return false
	}
	if err != nil || parsed.Hostname() != "localhost" || parsed.Port() == "" || r.Host != host ||
		len(r.Header.Values("Origin")) != 1 || r.Header.Get("Origin") != "http://"+host ||
		len(r.Header.Values("X-AMQ-Write-Token")) != 1 || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-AMQ-Write-Token")), []byte(l.WriteToken)) != 1 {
		writeSignoffError(w, http.StatusForbidden, "page authority expired or invalid")
		return false
	}
	return true
}

func writeSignoffError(w http.ResponseWriter, status int, reason string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(AnswerResult{Reason: reason})
}

func (l *Live) signoffDigest(ctx context.Context, q AnswerRequest, credentialID string) (DialogSignoffBinding, error) {
	if q.Action == ActionTeamCreate {
		if l.TeamCreateDigest == nil {
			return DialogSignoffBinding{}, errors.New("team creation signoff is unavailable")
		}
		digest, err := l.TeamCreateDigest(ctx, q, credentialID)
		return DialogSignoffBinding{Digest: digest}, err
	}
	if q.Action == ActionPermlearnWrite {
		if l.PermlearnDigest == nil {
			return DialogSignoffBinding{}, errors.New("permission write signoff is unavailable")
		}
		digest, err := l.PermlearnDigest(ctx, q, credentialID)
		return DialogSignoffBinding{Digest: digest}, err
	}
	l.mu.Lock()
	model := l.model
	l.mu.Unlock()
	if q.Action == ActionDialogAnswer {
		if l.DialogSignoff == nil {
			return DialogSignoffBinding{}, errors.New("dialog approval state is unavailable; update the board")
		}
		return l.DialogSignoff(model, q, credentialID)
	}
	digest, oneWay, err := OneWayAnswerDigest(q, model.Inbox, credentialID)
	if err != nil {
		return DialogSignoffBinding{}, err
	}
	if !oneWay {
		return DialogSignoffBinding{}, errors.New("this answer is not a one-way door")
	}
	return DialogSignoffBinding{Digest: digest}, nil
}

func (l *Live) handleSignoffChallenge(w http.ResponseWriter, r *http.Request, host string) {
	if r.Method != http.MethodPost || !l.signoffAuthorized(w, r, host) {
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
	key, refused := l.signoffKey(r.Context())
	if refused != "" {
		writeSignoffError(w, http.StatusForbidden, refused)
		return
	}
	binding, err := l.signoffDigest(r.Context(), wire.request(), key.CredentialID)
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
	item, option := wire.Item, wire.Option
	if wire.Action == ActionTeamCreate {
		start, err := DecodeTeamCreateBrowserStartPayload(wire.Payload)
		if err != nil {
			writeSignoffError(w, http.StatusBadRequest, "invalid team creation")
			return
		}
		item, option = start.ActionID, start.ConfirmationDigest
	}
	challenge := SignoffChallenge(item, option, binding.Digest, nonce)
	if l.signoff.entries == nil {
		l.signoff.entries = map[string]signoffEntry{}
	}
	l.signoff.entries[nonce] = signoffEntry{digest: binding.Digest, challenge: challenge, issuedAt: now, key: key, credential: key.CredentialID}
	// Public, non-secret WebAuthn inputs. Assertions and signatures never
	// enter the journal, model, or challenge response.
	_ = json.NewEncoder(w).Encode(map[string]string{
		"nonce": nonce, "challenge": base64.RawURLEncoding.EncodeToString(challenge),
		"credential_id": key.CredentialID, "rp_id": key.RPID,
	})
}

func signoffEntryExpiry(entry signoffEntry) time.Time {
	since := entry.issuedAt
	if !entry.consumedAt.IsZero() {
		since = entry.consumedAt
	}
	if !entry.verifiedAt.IsZero() {
		since = entry.verifiedAt
	}
	return since.Add(signoffLifetime)
}

func (l *Live) sweepSignoff(now time.Time) {
	for nonce, entry := range l.signoff.entries {
		if !now.Before(signoffEntryExpiry(entry)) {
			delete(l.signoff.entries, nonce)
		}
	}
}

// beginSignoffVerification consumes the nonce before assertion verification.
// A verified entry remains only to finish its server-enforced Undo hold.
func (l *Live) beginSignoffVerification(nonce, digest string, now time.Time) (signoffEntry, error) {
	l.signoffMu.Lock()
	defer l.signoffMu.Unlock()
	entry, ok := l.signoff.entries[nonce]
	if !ok || !entry.consumedAt.IsZero() {
		return signoffEntry{}, errors.New("passkey challenge is unknown or already used")
	}
	if !now.Before(entry.issuedAt.Add(signoffLifetime)) {
		delete(l.signoff.entries, nonce)
		return signoffEntry{}, errors.New("passkey challenge expired")
	}
	entry.consumedAt = now
	l.signoff.entries[nonce] = entry
	if subtle.ConstantTimeCompare([]byte(entry.digest), []byte(digest)) != 1 {
		delete(l.signoff.entries, nonce)
		return signoffEntry{}, errors.New("the one-way answer changed after the challenge")
	}
	return entry, nil
}

func (l *Live) dropSignoff(nonce string) {
	l.signoffMu.Lock()
	delete(l.signoff.entries, nonce)
	l.signoffMu.Unlock()
}

func (l *Live) markSignoffVerified(nonce string, now time.Time, approval *passkey.BoardSignoff) error {
	l.signoffMu.Lock()
	defer l.signoffMu.Unlock()
	entry, ok := l.signoff.entries[nonce]
	if !ok || entry.consumedAt.IsZero() || !entry.verifiedAt.IsZero() {
		return errors.New("passkey challenge is unknown or already used")
	}
	entry.verifiedAt = now
	entry.approval = approval
	l.signoff.entries[nonce] = entry
	return nil
}

func (l *Live) completeSignoff(nonce, digest string, now time.Time) (signoffEntry, error) {
	l.signoffMu.Lock()
	defer l.signoffMu.Unlock()
	entry, ok := l.signoff.entries[nonce]
	if !ok || entry.consumedAt.IsZero() {
		return signoffEntry{}, errors.New("passkey challenge is unknown or already used")
	}
	if entry.verifiedAt.IsZero() {
		return signoffEntry{}, errors.New("passkey assertion is not verified")
	}
	if subtle.ConstantTimeCompare([]byte(entry.digest), []byte(digest)) != 1 {
		return signoffEntry{}, errors.New("the one-way answer changed after the challenge")
	}
	if now.Before(entry.verifiedAt.Add(signoffUndoHold)) {
		return signoffEntry{}, errors.New("the 15-second Undo hold is still active")
	}
	if !now.Before(signoffEntryExpiry(entry)) {
		delete(l.signoff.entries, nonce)
		return signoffEntry{}, errors.New("passkey challenge expired")
	}
	delete(l.signoff.entries, nonce)
	return entry, nil
}

func (l *Live) handleSignoffVerify(w http.ResponseWriter, r *http.Request, host string) {
	if r.Method != http.MethodPost || !l.signoffAuthorized(w, r, host) {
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
	key, refused := l.signoffKey(r.Context())
	if refused != "" {
		writeSignoffError(w, http.StatusForbidden, refused)
		return
	}
	binding, err := l.signoffDigest(r.Context(), wire.request(), key.CredentialID)
	if err != nil {
		writeSignoffError(w, http.StatusConflict, err.Error())
		return
	}
	entry, err := l.beginSignoffVerification(wire.Nonce, binding.Digest, l.Now())
	if err != nil {
		writeSignoffError(w, http.StatusForbidden, err.Error())
		return
	}
	if wire.CredentialID != entry.credential {
		l.dropSignoff(wire.Nonce)
		writeSignoffError(w, http.StatusForbidden, "the assertion used a different credential")
		return
	}
	originOK := func(origin string) bool { return origin == "http://"+host }
	var approval *passkey.BoardSignoff
	if wire.Action == ActionDialogAnswer {
		proof, verifyErr := passkey.VerifyBoardSignoff(entry.key, entry.challenge, originOK, wire.Authenticator, wire.ClientData, wire.Signature,
			binding.RequestID, binding.ToolCallID, binding.Digest, binding.Digest, binding.ToolDigest)
		if verifyErr != nil {
			l.dropSignoff(wire.Nonce)
			writeSignoffError(w, http.StatusForbidden, "passkey verification failed; use the terminal or phone answer path")
			return
		}
		approval = &proof
	} else if err := passkey.VerifyAssertion(entry.key, entry.challenge, originOK, wire.Authenticator, wire.ClientData, wire.Signature); err != nil {
		l.dropSignoff(wire.Nonce)
		writeSignoffError(w, http.StatusForbidden, "passkey verification failed; use the terminal or phone answer path")
		return
	}
	if err := l.markSignoffVerified(wire.Nonce, l.Now(), approval); err != nil {
		writeSignoffError(w, http.StatusForbidden, err.Error())
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"nonce": wire.Nonce})
}

func (l *Live) handleSignoffCancel(w http.ResponseWriter, r *http.Request, host string) {
	if r.Method != http.MethodPost || !l.signoffAuthorized(w, r, host) {
		if r.Method != http.MethodPost {
			writeSignoffError(w, http.StatusMethodNotAllowed, "use POST")
		}
		return
	}
	var body map[string]string
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	if err := decoder.Decode(&body); err != nil || len(body) != 1 || body["nonce"] == "" {
		writeSignoffError(w, http.StatusBadRequest, "invalid signoff cancellation")
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeSignoffError(w, http.StatusBadRequest, "invalid signoff cancellation")
		return
	}
	l.signoffMu.Lock()
	delete(l.signoff.entries, body["nonce"])
	l.signoffMu.Unlock()
	_ = json.NewEncoder(w).Encode(map[string]bool{"cancelled": true})
}

func (l *Live) handleSignoffAnswer(w http.ResponseWriter, r *http.Request, host string) {
	if r.Method != http.MethodPost || !l.signoffAuthorized(w, r, host) {
		if r.Method != http.MethodPost {
			writeSignoffError(w, http.StatusMethodNotAllowed, "use POST")
		}
		return
	}
	wire, refused := decodeSignoff(w, r, "invalid signed answer")
	if refused == "" && wire.Nonce == "" {
		refused = "invalid signed answer"
	}
	if refused != "" {
		writeSignoffError(w, http.StatusBadRequest, refused)
		return
	}
	key, refused := l.signoffKey(r.Context())
	if refused == "" && wire.Action == ActionDialogAnswer && (l.Dialog == nil || l.DialogSignoff == nil) {
		refused = "dialog approval state is unavailable; update the board"
	}
	if refused == "" && wire.Action != ActionDialogAnswer && l.Submit == nil {
		refused = "passkey unavailable; use the terminal or phone answer path"
	}
	if refused != "" {
		writeSignoffError(w, http.StatusForbidden, refused)
		return
	}
	binding, err := l.signoffDigest(r.Context(), wire.request(), key.CredentialID)
	if err != nil {
		writeSignoffError(w, http.StatusConflict, err.Error())
		return
	}
	entry, err := l.completeSignoff(wire.Nonce, binding.Digest, l.Now())
	if err != nil {
		writeSignoffError(w, http.StatusForbidden, err.Error())
		return
	}
	q := wire.request()
	q.SetSignoffProof(binding.Digest, entry.credential)
	q.SetSignoffDeadline(signoffEntryExpiry(entry))
	if entry.approval != nil {
		q.SetBoardApproval(*entry.approval)
	}
	q.SetSignoffGuard(func(ctx context.Context) error {
		if _, refused := l.signoffKey(ctx); refused != "" {
			return errors.New(refused)
		}
		return nil
	})
	var result AnswerResult
	if wire.Action == ActionDialogAnswer {
		result = l.Dialog(r.Context(), q)
	} else {
		result = l.Submit(r.Context(), q)
	}
	if result.ID != "" && !result.Indeterminate && l.Logf != nil {
		fingerprint, _ := passkey.Fingerprint(entry.key)
		l.Logf("board signoff receipt=%s item_digest=%s option=%s credential=%s spki=%s at=%s", result.ID, binding.Digest, q.Option, entry.credential, fingerprint, l.Now().UTC().Format(time.RFC3339))
	}
	status := http.StatusOK
	if result.forbidden || result.Outcome == "owner_proof_refused" {
		status = http.StatusForbidden
	} else if result.Indeterminate || result.CheckThread != "" {
		status = http.StatusBadGateway
	} else if !result.OK && result.ID == "" {
		status = http.StatusConflict
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(result)
}
