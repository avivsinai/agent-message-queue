package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/passkey"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
)

type fakePasskeyStore struct {
	metadata passkey.Metadata
	err      error
	saves    int
	deletes  int
}

func (f *fakePasskeyStore) Load(context.Context) (passkey.Metadata, error) {
	if f.err != nil {
		return passkey.Metadata{}, f.err
	}
	return f.metadata, nil
}
func (f *fakePasskeyStore) Save(_ context.Context, m passkey.Metadata) error {
	f.saves++
	f.metadata, f.err = m, nil
	return nil
}
func (f *fakePasskeyStore) Delete(context.Context) error {
	f.deletes++
	f.metadata, f.err = passkey.Metadata{}, passkey.ErrNoKey
	return nil
}

func passkeyTestEnv(t *testing.T) board.Env {
	t.Helper()
	raw := `{"root":"` + t.TempDir() + `","root_id":"root","base_root":"` + t.TempDir() + `","base_root_id":"base","me":"user"}`
	return board.Env{Dir: t.TempDir(), LookPath: func(string) (string, error) { return "/bin/amq", nil },
		Run: ownerSendFunc(func([]string) ([]byte, error) { return []byte(raw), nil })}
}

func clearPasskeyOwnerEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{sessionguard.ClaudeSessionEnv, sessionguard.ClaudeHostSessionEnv, sessionguard.ClaudeEnv,
		sessionguard.ClaudeChildSessionEnv, sessionguard.AIAgentEnv, sessionguard.CodexThreadEnv, sessionguard.PiSessionEnv, sessionguard.ManagedSessionEnv} {
		t.Setenv(key, "")
	}
	for _, key := range []string{sessionpin.EnvMe, sessionpin.EnvRoot, sessionpin.EnvRootID, sessionpin.EnvBaseRoot, sessionpin.EnvBaseRootID} {
		t.Setenv(key, "")
		_ = os.Unsetenv(key)
	}
}

func TestPasskeyAgentSessionCannotWrite(t *testing.T) {
	clearPasskeyOwnerEnv(t)
	t.Setenv(sessionguard.ClaudeSessionEnv, "agent-session")
	for _, args := range [][]string{{"register"}, {"remove"}, {"remove", "--lost"}} {
		store := &fakePasskeyStore{err: passkey.ErrNoKey}
		_, err := runPasskeyWithEnv(context.Background(), args, strings.NewReader("LOST\n"), ioDiscard{}, store, passkeyTestEnv(t))
		if err == nil || !strings.Contains(err.Error(), "outside an agent session") || store.saves != 0 || store.deletes != 0 {
			t.Fatalf("%v: err=%v saves=%d deletes=%d", args, err, store.saves, store.deletes)
		}
	}
}

type ioDiscard struct{}

func (ioDiscard) Write(p []byte) (int, error) { return len(p), nil }

func TestPasskeyRegistrationNeedsCLIChallenge(t *testing.T) {
	store := &fakePasskeyStore{err: passkey.ErrNoKey}
	p := &passkeyPage{store: store, token: "token", origin: "http://localhost:43777", deadline: time.Now().Add(time.Minute), now: time.Now}
	req := httptest.NewRequest(http.MethodPost, "http://localhost:43777/token/done", strings.NewReader(`{"client_data_json":"","attestation_object":""}`))
	req.Host = "localhost:43777"
	req.Header.Set("Origin", "http://localhost:43777")
	response := httptest.NewRecorder()
	p.ServeHTTP(response, req)
	if response.Code != http.StatusForbidden || store.saves != 0 || store.deletes != 0 {
		t.Fatalf("POST without CLI challenge: HTTP %d saves=%d deletes=%d", response.Code, store.saves, store.deletes)
	}
}

func passkeyTestRegistration(t *testing.T, challenge []byte, origin string) (clientData, attestation []byte, priv ed25519.PrivateKey) {
	t.Helper()
	seed := sha256.Sum256([]byte("amq-board passkey CLI test"))
	priv = ed25519.NewKeyFromSeed(seed[:])
	clientData = []byte(`{"type":"webauthn.create","challenge":"` + base64.RawURLEncoding.EncodeToString(challenge) + `","origin":"` + origin + `","crossOrigin":false}`)
	rp := sha256.Sum256([]byte("localhost"))
	auth := append(rp[:], 0x01|0x04|0x40)
	auth = binary.BigEndian.AppendUint32(auth, 0)
	auth = append(auth, make([]byte, 16)...)
	auth = binary.BigEndian.AppendUint16(auth, 1)
	auth = append(auth, 'k')
	cose := []byte{0xa4, 0x01, 0x01, 0x03, 0x27, 0x20, 0x06, 0x21, 0x58, 0x20}
	auth = append(auth, append(cose, priv.Public().(ed25519.PublicKey)...)...)
	attestation = []byte{0xa3, 0x63, 'f', 'm', 't', 0x64, 'n', 'o', 'n', 'e', 0x67, 'a', 't', 't', 'S', 't', 'm', 't', 0xa0,
		0x68, 'a', 'u', 't', 'h', 'D', 'a', 't', 'a', 0x59}
	attestation = binary.BigEndian.AppendUint16(attestation, uint16(len(auth)))
	return clientData, append(attestation, auth...), priv
}

func TestPasskeyPageReportsVerificationFailure(t *testing.T) {
	store := &fakePasskeyStore{err: passkey.ErrNoKey}
	challenge := bytes.Repeat([]byte{1}, 32)
	cd, att, _ := passkeyTestRegistration(t, challenge, "http://attacker.test")
	p := &passkeyPage{store: store, challenge: challenge, origin: "http://localhost:43777", token: "token",
		deadline: time.Now().Add(time.Minute), now: time.Now, done: make(chan error, 1)}
	body := `{"client_data_json":"` + base64.RawURLEncoding.EncodeToString(cd) + `","attestation_object":"` + base64.RawURLEncoding.EncodeToString(att) + `"}`
	req := httptest.NewRequest(http.MethodPost, "http://localhost:43777/token/done", strings.NewReader(body))
	req.Host = "localhost:43777"
	req.Header.Set("Origin", "http://localhost:43777")
	response := httptest.NewRecorder()
	p.ServeHTTP(response, req)
	if response.Code != http.StatusForbidden || store.saves != 0 || !strings.Contains(response.Body.String(), "did not come from this endpoint") {
		t.Fatalf("verification failure: HTTP %d body=%q saves=%d", response.Code, response.Body.String(), store.saves)
	}
}

func TestPasskeyRegisterAndRemoveWithCurrentKey(t *testing.T) {
	store := &fakePasskeyStore{err: passkey.ErrNoKey}
	now := time.Date(2026, 12, 13, 22, 0, 0, 0, time.UTC)
	challenge := bytes.Repeat([]byte{1}, 32)
	cd, att, priv := passkeyTestRegistration(t, challenge, "http://localhost:43777")
	p := &passkeyPage{store: store, challenge: challenge, origin: "http://localhost:43777", now: func() time.Time { return now }}
	if err := p.finish(base64.RawURLEncoding.EncodeToString(cd), base64.RawURLEncoding.EncodeToString(att), "", ""); err != nil {
		t.Fatal(err)
	}
	if store.saves != 1 || store.metadata.Key.Origin != "http://localhost:43777" || !store.metadata.RegisteredAt.Equal(now) {
		t.Fatalf("registered metadata = %+v, saves=%d", store.metadata, store.saves)
	}

	challenge = bytes.Repeat([]byte{2}, 32)
	clientGet := []byte(`{"type":"webauthn.get","challenge":"` + base64.RawURLEncoding.EncodeToString(challenge) + `","origin":"http://localhost:43777","crossOrigin":false}`)
	rp := sha256.Sum256([]byte("localhost"))
	authData := binary.BigEndian.AppendUint32(append(rp[:], 0x01|0x04), 0)
	clientSum := sha256.Sum256(clientGet)
	signature := ed25519.Sign(priv, append(append([]byte{}, authData...), clientSum[:]...))
	key := store.metadata.Key
	p = &passkeyPage{store: store, key: &key, challenge: challenge, origin: "http://localhost:43777", now: func() time.Time { return now }}
	if err := p.finish(base64.RawURLEncoding.EncodeToString(clientGet), "", base64.RawURLEncoding.EncodeToString(authData), base64.RawURLEncoding.EncodeToString(signature)); err != nil {
		t.Fatal(err)
	}
	if store.deletes != 1 || !errors.Is(store.err, passkey.ErrNoKey) {
		t.Fatalf("current-key removal: deletes=%d err=%v", store.deletes, store.err)
	}
}

func passkeyTestSPKI(t *testing.T, name string) string {
	t.Helper()
	seed := sha256.Sum256([]byte(name))
	der, err := x509.MarshalPKIXPublicKey(ed25519.NewKeyFromSeed(seed[:]).Public())
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(der)
}

func TestPasskeyServePinRefusesOutOfBandChange(t *testing.T) {
	metadata := passkey.Metadata{Key: passkey.Key{CredentialID: "id", SPKI: passkeyTestSPKI(t, "one"), Alg: -8,
		RPID: "localhost", Origin: "http://localhost:43777"}, RegisteredAt: time.Now()}
	original := metadata
	store := &fakePasskeyStore{metadata: metadata}
	pin := &passkeyPin{store: store}
	if status := pin.status(context.Background()); status.State != "ready" || status.Fingerprint == "" {
		t.Fatalf("initial pin = %+v", status)
	}
	metadata.Key.SPKI = passkeyTestSPKI(t, "two")
	store.metadata = metadata
	if status := pin.status(context.Background()); status.State != "unavailable" || !strings.Contains(status.Detail, "restarted from an owner terminal") {
		t.Fatalf("changed pin = %+v", status)
	}
	store.err = passkey.ErrNoKey
	if status := pin.status(context.Background()); status.State != "unavailable" || !strings.Contains(status.Detail, "restarted from an owner terminal") {
		t.Fatalf("deleted pin = %+v", status)
	}
	store.err, store.metadata = nil, original
	if status := pin.status(context.Background()); status.State != "unavailable" || !strings.Contains(status.Detail, "restarted from an owner terminal") {
		t.Fatalf("reverted pin was silently re-enabled = %+v", status)
	}
	store.err = errors.New("read failed")
	if status := (&passkeyPin{store: store}).status(context.Background()); status.State != "unavailable" || !strings.Contains(status.Detail, "metadata is unavailable") {
		t.Fatalf("read failure = %+v", status)
	}
}

func TestPasskeyLostRecoveryNeedsTypedConfirmation(t *testing.T) {
	clearPasskeyOwnerEnv(t)
	store := &fakePasskeyStore{metadata: passkey.Metadata{Key: passkey.Key{SPKI: base64.RawURLEncoding.EncodeToString([]byte{1, 2, 3})}}}
	if _, err := runPasskeyWithEnv(context.Background(), []string{"remove", "--lost"}, strings.NewReader("no\n"), ioDiscard{}, store, passkeyTestEnv(t)); err == nil || store.deletes != 0 {
		t.Fatalf("unconfirmed recovery: err=%v deletes=%d", err, store.deletes)
	}
	var out bytes.Buffer
	if _, err := runPasskeyWithEnv(context.Background(), []string{"remove", "--lost"}, strings.NewReader("LOST\n"), &out, store, passkeyTestEnv(t)); err != nil || store.deletes != 1 {
		t.Fatalf("confirmed recovery: err=%v deletes=%d", err, store.deletes)
	}
	if !errors.Is(store.err, passkey.ErrNoKey) || !strings.Contains(out.String(), "Deny and terminal answers remain available") {
		t.Fatalf("recovery output=%q store err=%v", out.String(), store.err)
	}
}
