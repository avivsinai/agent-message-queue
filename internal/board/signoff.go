package board

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/passkey"
)

const (
	signoffLifetime = 60 * time.Second
	signoffUndoHold = 15 * time.Second
	signoffMaxLive  = 16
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

type signoffDigestDocument struct {
	Request      AnswerRequest `json:"request"`
	Question     QuestionPlan  `json:"question"`
	Door         string        `json:"door"`
	Options      []OwnerOption `json:"options"`
	CredentialID string        `json:"credential_id"`
}

// OneWayAnswerDigest binds the current question snapshot to the requested
// answer. oneWay is false for every ordinary two-way answer.
func OneWayAnswerDigest(q AnswerRequest, inbox Inbox, credentialID string) (digest string, oneWay bool, err error) {
	if q.Action != "answer" {
		return "", false, nil
	}
	items := inbox.Items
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
	if q.Text != "" || q.Option == "" {
		return "", true, errors.New("one-way answers require a named option")
	}
	plan, selected, err := q.Select(inbox)
	if err != nil || selected != q.Option {
		if err == nil {
			err = errors.New("answer does not match the current options")
		}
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

type signoffEntry struct {
	digest     string
	challenge  []byte
	issuedAt   time.Time
	key        passkey.Key
	credential string
}

type signoffState struct {
	key     *passkey.Key
	entries map[string]signoffEntry
}

// SetSignoffKey installs only the registered public key. The authenticator
// retains the private key. Serve sets this once with its startup status.
func (l *Live) SetSignoffKey(key *passkey.Key) {
	l.signoff.key = key
}

type signoffWire struct {
	Action        string `json:"action"`
	Item          string `json:"item"`
	Option        string `json:"option"`
	Nonce         string `json:"nonce,omitempty"`
	CredentialID  string `json:"credential_id,omitempty"`
	ClientData    string `json:"client_data_json,omitempty"`
	Authenticator string `json:"authenticator_data,omitempty"`
	Signature     string `json:"signature,omitempty"`
}

func (wire signoffWire) request() AnswerRequest {
	return AnswerRequest{Action: wire.Action, Item: wire.Item, Option: wire.Option}
}

func decodeSignoff(w http.ResponseWriter, r *http.Request) (signoffWire, bool) {
	var wire signoffWire
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil {
		return signoffWire{}, false
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return signoffWire{}, false
	}
	if wire.Action != "answer" || wire.Item == "" || wire.Option == "" {
		return signoffWire{}, false
	}
	return wire, true
}

func (l *Live) signoffAuthorized(w http.ResponseWriter, r *http.Request, host string) bool {
	parsed, err := url.Parse("http://" + host)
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

func (l *Live) signoffDigest(q AnswerRequest, credentialID string) (string, error) {
	l.mu.Lock()
	inbox := l.model.Inbox
	l.mu.Unlock()
	digest, oneWay, err := OneWayAnswerDigest(q, inbox, credentialID)
	if err != nil {
		return "", err
	}
	if !oneWay {
		return "", errors.New("this answer is not a one-way door")
	}
	return digest, nil
}

func (l *Live) handleSignoffChallenge(w http.ResponseWriter, r *http.Request, host string) {
	if r.Method != http.MethodPost || !l.signoffAuthorized(w, r, host) {
		if r.Method != http.MethodPost {
			writeSignoffError(w, http.StatusMethodNotAllowed, "use POST")
		}
		return
	}
	wire, ok := decodeSignoff(w, r)
	if !ok {
		writeSignoffError(w, http.StatusBadRequest, "invalid one-way answer")
		return
	}
	if l.signoff.key == nil {
		writeSignoffError(w, http.StatusForbidden, "passkey unavailable; use the terminal or phone answer path")
		return
	}
	key := *l.signoff.key
	digest, err := l.signoffDigest(wire.request(), key.CredentialID)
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
	challenge := SignoffChallenge(wire.Item, wire.Option, digest, nonce)
	if l.signoff.entries == nil {
		l.signoff.entries = map[string]signoffEntry{}
	}
	l.signoff.entries[nonce] = signoffEntry{digest: digest, challenge: challenge, issuedAt: now, key: key, credential: key.CredentialID}
	// Public, non-secret WebAuthn inputs. Assertions and signatures never
	// enter the journal, model, or challenge response.
	_ = json.NewEncoder(w).Encode(map[string]string{
		"nonce": nonce, "challenge": base64.RawURLEncoding.EncodeToString(challenge),
		"credential_id": key.CredentialID, "rp_id": key.RPID,
	})
}

func (l *Live) sweepSignoff(now time.Time) {
	for nonce, entry := range l.signoff.entries {
		if !now.Before(entry.issuedAt.Add(signoffLifetime)) {
			delete(l.signoff.entries, nonce)
		}
	}
}

func (l *Live) consumeSignoff(nonce, digest string, now time.Time) (signoffEntry, error) {
	l.signoffMu.Lock()
	defer l.signoffMu.Unlock()
	entry, ok := l.signoff.entries[nonce]
	if !ok {
		return signoffEntry{}, errors.New("passkey challenge is unknown or already used")
	}
	if !now.Before(entry.issuedAt.Add(signoffLifetime)) {
		delete(l.signoff.entries, nonce)
		return signoffEntry{}, errors.New("passkey challenge expired")
	}
	if now.Before(entry.issuedAt.Add(signoffUndoHold)) {
		return signoffEntry{}, errors.New("the 15-second Undo hold is still active")
	}
	delete(l.signoff.entries, nonce)
	if subtle.ConstantTimeCompare([]byte(entry.digest), []byte(digest)) != 1 {
		return signoffEntry{}, errors.New("the one-way answer changed after the challenge")
	}
	return entry, nil
}

func (l *Live) handleSignoffAnswer(w http.ResponseWriter, r *http.Request, host string) {
	if r.Method != http.MethodPost || !l.signoffAuthorized(w, r, host) {
		if r.Method != http.MethodPost {
			writeSignoffError(w, http.StatusMethodNotAllowed, "use POST")
		}
		return
	}
	wire, ok := decodeSignoff(w, r)
	if !ok || wire.Nonce == "" || wire.CredentialID == "" {
		writeSignoffError(w, http.StatusBadRequest, "invalid signed answer")
		return
	}
	if l.signoff.key == nil || l.Submit == nil {
		writeSignoffError(w, http.StatusForbidden, "passkey unavailable; use the terminal or phone answer path")
		return
	}
	digest, err := l.signoffDigest(wire.request(), l.signoff.key.CredentialID)
	if err != nil {
		writeSignoffError(w, http.StatusConflict, err.Error())
		return
	}
	entry, err := l.consumeSignoff(wire.Nonce, digest, l.Now())
	if err != nil {
		writeSignoffError(w, http.StatusForbidden, err.Error())
		return
	}
	if wire.CredentialID != entry.credential {
		writeSignoffError(w, http.StatusForbidden, "the assertion used a different credential")
		return
	}
	originOK := func(origin string) bool { return origin == "http://"+host }
	if err := passkey.VerifyAssertion(entry.key, entry.challenge, originOK, wire.Authenticator, wire.ClientData, wire.Signature); err != nil {
		writeSignoffError(w, http.StatusForbidden, "passkey verification failed; use the terminal or phone answer path")
		return
	}
	q := wire.request()
	q.SignoffDigest = digest
	q.SignoffCredential = entry.credential
	result := l.Submit(r.Context(), q)
	if result.ID != "" && !result.Indeterminate && l.Logf != nil {
		fingerprint, _ := passkey.Fingerprint(entry.key)
		l.Logf("board signoff receipt=%s item_digest=%s option=%s credential=%s spki=%s at=%s", result.ID, digest, q.Option, entry.credential, fingerprint, l.Now().UTC().Format(time.RFC3339))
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
