package linkio

import (
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/passkey"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
)

// A binding whose consent is local runs a signed task only after the user
// confirms it on this machine: amq-remote serves a page on localhost that
// shows the exact text, and the user's local passkey
// (relying party "localhost") signs a challenge bound to the digest shown.
// An agent can run commands as the user; it cannot press Touch ID.

// LocalRPID is the relying party of the local confirmation passkey.
const LocalRPID = "localhost"

// ConfirmPathPrefix is the URL path prefix the local pages are served under.
// The browser extension of the linked server denies exactly this prefix.
const ConfirmPathPrefix = "/amq-remote/confirm/"

const (
	localKeyFile = "local_key.json"
	maxHeld      = 16
)

// ConfirmChallenge is what the local passkey signs to confirm one held task:
// SHA-256 of "amq.remote.link/1\0confirm\0" and the digest shown.
func ConfirmChallenge(digest string) []byte {
	sum := sha256.Sum256([]byte("amq.remote.link/1\x00confirm\x00" + digest))
	return sum[:]
}

// WriteLocalKey stores a link's local confirmation passkey (public key only).
func WriteLocalKey(stateDir, name string, k ConsentKey) error {
	return writeJSON(LinkDir(stateDir, name), localKeyFile, k)
}

// LoadLocalKey reads a link's local confirmation passkey.
func LoadLocalKey(stateDir, name string) (ConsentKey, error) {
	var k ConsentKey
	err := readJSON(filepath.Join(LinkDir(stateDir, name), localKeyFile), &k)
	return k, err
}

// HasLocalKey reports whether a link has a local confirmation passkey.
func HasLocalKey(stateDir, name string) bool {
	_, err := os.Stat(filepath.Join(LinkDir(stateDir, name), localKeyFile))
	return err == nil
}

// VerifyLocalRegistration checks a WebAuthn registration (navigator.
// credentials.create) for the local passkey: type webauthn.create, the
// challenge the page was given, the exact origin of the endpoint's own page
// server, the localhost relying party, UP and UV, and an attested ES256
// (P-256) or Ed25519 key. Attestation is "none": what counts is that the
// user, at this machine, created it on the endpoint's page. The key keeps
// that origin, and every confirmation must come from it.
func VerifyLocalRegistration(challenge []byte, origin string, clientDataJSON, attestationObject []byte) (ConsentKey, error) {
	key, err := passkey.VerifyRegistration(challenge, LocalRPID, origin, clientDataJSON, attestationObject)
	if err == nil {
		err = consentAlgorithm(key)
	}
	if err != nil {
		return ConsentKey{}, err
	}
	return key, nil
}

// VerifyLocalConfirm checks the local passkey's assertion over the confirm
// challenge of digest, made on the page origin the key was registered on: a
// look-alike page on another port fails.
func VerifyLocalConfirm(key ConsentKey, digest, authenticatorData, clientDataJSON, signature string) error {
	originOK := func(o string) bool { return key.Origin != "" && o == key.Origin }
	return verifyWebAuthnGet(key, ConfirmChallenge(digest), originOK, authenticatorData, clientDataJSON, signature)
}

// HeldTask is a signed task on a local binding, waiting for the user's
// confirmation. It is immutable and lives only in this process: a restart
// loses it, and the next hello no longer lists its digest.
type HeldTask struct {
	ID         string    `json:"id"` // the first 8 hex of the request id
	Digest     string    `json:"digest"`
	Binding    string    `json:"binding"`
	Session    string    `json:"session"` // the binding's label
	Text       string    `json:"-"`       // shown only on the endpoint's own page
	NotAfter   time.Time `json:"not_after"`
	verified   *Verified
	credential string
}

// held is the bounded set of tasks waiting for a local confirmation, keyed by
// digest, outside the store's executable states.
type held struct {
	mu    sync.Mutex
	tasks map[string]*HeldTask
	// confirmed remembers, until each one's deadline (or a restart), the
	// digests already confirmed and handed to core: an identical resend is not
	// held again, and hello never lists a digest whose request has a record.
	confirmed map[string]time.Time
}

// errConfirmed answers add for a digest already confirmed and handed to core:
// the caller hands the resend to core again instead of holding it.
var errConfirmed = errors.New("already confirmed")

func (h *held) add(t *HeldTask, now time.Time) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.expireLocked(now)
	if _, ok := h.confirmed[t.Digest]; ok { // checked under the same lock as the add: no window
		return errConfirmed
	}
	if _, dup := h.tasks[t.Digest]; dup {
		return nil
	}
	if len(h.tasks) >= maxHeld {
		return refuse(string(protocol.CodeBusy), "%d tasks already wait for a local confirmation", maxHeld)
	}
	h.tasks[t.Digest] = t
	return nil
}

func (h *held) expireLocked(now time.Time) {
	for d, t := range h.tasks {
		if !now.Before(t.NotAfter) {
			delete(h.tasks, d)
		}
	}
	for d, deadline := range h.confirmed {
		if !now.Before(deadline) {
			delete(h.confirmed, d)
		}
	}
}

// list returns the held tasks, oldest deadline first.
func (h *held) list(now time.Time) []HeldTask {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.expireLocked(now)
	out := make([]HeldTask, 0, len(h.tasks))
	for _, t := range h.tasks {
		out = append(out, *t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].NotAfter.Before(out[j].NotAfter) })
	return out
}

// digests lists the held digests for hello.
func (h *held) digests(now time.Time) []string {
	out := []string{}
	for _, t := range h.list(now) {
		out = append(out, t.Digest)
	}
	return out
}

// take removes and returns the held task with that id and digest, so a
// confirmation moves it into the store at most once.
func (h *held) take(id, digest string, now time.Time) (*HeldTask, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.expireLocked(now)
	t := h.tasks[digest]
	if t == nil || t.ID != id {
		return nil, refuse(string(protocol.CodeNotFound), "no task %s waits for confirmation with that text; it may have expired", id)
	}
	delete(h.tasks, digest)
	h.confirmed[digest] = t.NotAfter // bounded: one per held task, gone at its deadline
	return t, nil
}

// forget drops a confirmed digest whose handoff core refused, so a resend is
// held and shown again instead of running on that press.
func (h *held) forget(digest string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.confirmed, digest)
}

// find returns the one held task with that id. Two tasks sharing the first
// 8 hex digits (a server chooses request ids) are refused, never guessed.
func (h *held) find(id string, now time.Time) (*HeldTask, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.expireLocked(now)
	var found *HeldTask
	for _, t := range h.tasks {
		if t.ID != id {
			continue
		}
		if found != nil {
			return nil, refuse(string(protocol.CodeInvalid), "two waiting tasks share id %s; wait for one to expire", id)
		}
		found = t
	}
	if found == nil {
		return nil, refuse(string(protocol.CodeNotFound), "no task %s waits for confirmation (it may have expired)", id)
	}
	return found, nil
}

// heldID is the short id a person types: the first 8 hex of the request id.
func heldID(requestID string) string {
	return strings.ReplaceAll(requestID, "-", "")[:8]
}
