package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/passkey"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
	"github.com/creack/pty"
)

type fakePasskeyStore struct {
	metadata   passkey.Metadata
	err        error
	saves      int
	creates    int
	deletes    int
	loads      int
	onSave     func()
	onCreate   func()
	afterLoad  func()
	loadCtx    context.Context
	loadCtxErr error
}

func (f *fakePasskeyStore) Load(ctx context.Context) (passkey.Metadata, error) {
	f.loads++
	f.loadCtx = ctx
	f.loadCtxErr = ctx.Err()
	m, err := f.metadata, f.err
	if err == nil {
		err = m.Validate()
	}
	if f.afterLoad != nil {
		f.afterLoad()
	}
	if err != nil {
		return passkey.Metadata{}, err
	}
	return m, nil
}
func (f *fakePasskeyStore) Create(_ context.Context, m passkey.Metadata) error {
	f.creates++
	if f.err == nil {
		return passkey.ErrItemExists
	}
	if !errors.Is(f.err, passkey.ErrNoKey) {
		return f.err
	}
	f.metadata, f.err = m, nil
	if f.onCreate != nil {
		f.onCreate()
	}
	return nil
}

func (f *fakePasskeyStore) Save(_ context.Context, m passkey.Metadata) error {
	f.saves++
	f.metadata, f.err = m, nil
	if f.onSave != nil {
		f.onSave()
	}
	return nil
}
func (f *fakePasskeyStore) Delete(context.Context) error {
	f.deletes++
	f.metadata, f.err = passkey.Metadata{}, passkey.ErrNoKey
	return nil
}

func passkeyTestEnv(t *testing.T) board.Env {
	t.Helper()
	return passkeyTestEnvForBase(t, t.TempDir())
}

func passkeyTestEnvForBase(t *testing.T, baseRoot string) board.Env {
	t.Helper()
	raw := `{"root":"` + t.TempDir() + `","root_id":"root","base_root":"` + baseRoot + `","base_root_id":"base","me":"user"}`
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

func TestPasskeyStatusJSONSanitizesStoreErrors(t *testing.T) {
	clearPasskeyOwnerEnv(t)
	const raw = "raw OS error /private/keychain/path"
	store := &fakePasskeyStore{err: errors.New(raw)}
	var out bytes.Buffer
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })
	if _, err := runPasskeyWithEnv(context.Background(), []string{"status", "--json"}, strings.NewReader(""), &out, store, passkeyTestEnv(t)); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), raw) || strings.Contains(logs.String(), raw) || !strings.Contains(out.String(), `"state":"unavailable"`) || !strings.Contains(out.String(), "Passkey metadata is unavailable.") {
		t.Fatalf("status JSON = %q, logs = %q", out.String(), logs.String())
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
	clearPasskeyOwnerEnv(t)
	t.Setenv(sessionguard.ClaudeSessionEnv, "agent-session")
	t.Setenv(sessionpin.EnvMe, "alpha")
	store := &fakePasskeyStore{err: passkey.ErrNoKey}
	env := passkeyTestEnv(t)
	raw := `{"root":"` + t.TempDir() + `","root_id":"root","base_root":"` + t.TempDir() + `","base_root_id":"base","me":"alpha"}`
	env.Run = ownerSendFunc(func([]string) ([]byte, error) { return []byte(raw), nil })
	if _, err := runPasskeyWithEnv(context.Background(), []string{"remove", "--lost"}, strings.NewReader("LOST\n"), ioDiscard{}, store, env); err == nil || store.deletes != 0 {
		t.Fatalf("pinned agent seat passed owner guard: err=%v deletes=%d", err, store.deletes)
	}
}

type ioDiscard struct{}

func (ioDiscard) Write(p []byte) (int, error) { return len(p), nil }

func passkeyTestTerminal(t *testing.T, input string) (master, slave *os.File) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("pseudo-terminal is unavailable on Windows")
	}
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(master, input); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = master.Close(); _ = slave.Close() })
	return master, slave
}

type passkeyTerminalCapture struct {
	master *os.File
	slave  *os.File
	buffer bytes.Buffer
	done   chan struct{}
}

func passkeyTestTerminalCapture(t *testing.T, input string) *passkeyTerminalCapture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("pseudo-terminal is unavailable on Windows")
	}
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	capture := &passkeyTerminalCapture{master: master, slave: slave, done: make(chan struct{})}
	go func() {
		_, _ = io.Copy(&capture.buffer, master)
		close(capture.done)
	}()
	if _, err := io.WriteString(master, input); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = master.Close(); _ = slave.Close() })
	return capture
}

func passkeyTerminalOutput(t *testing.T, capture *passkeyTerminalCapture) string {
	t.Helper()
	if err := capture.slave.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-capture.done:
		return capture.buffer.String()
	case <-time.After(5 * time.Second):
		t.Fatal("timed out reading passkey terminal output")
		return ""
	}
}

func runPasskeyWithTestDeadline(t *testing.T, args []string, stdin io.Reader, stdout io.Writer, store passkey.Store, env board.Env) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := runPasskeyWithEnv(ctx, args, stdin, stdout, store, env)
		result <- err
	}()
	select {
	case err := <-result:
		if errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("passkey command reached its 5-second deadline")
		}
		return err
	case <-ctx.Done():
		t.Fatal("passkey command did not finish within 5 seconds")
		return nil
	}
}

func TestPasskeyRegistrationNeedsCLIChallenge(t *testing.T) {
	store := &fakePasskeyStore{err: passkey.ErrNoKey}
	p := &passkeyPage{store: store, token: "token", origin: "http://localhost:43777", challenge: bytes.Repeat([]byte{1}, 32), deadline: time.Now(), now: time.Now, done: make(chan error, 1)}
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
	return passkeyTestRegistrationSeed(t, "amq-board passkey CLI test", challenge, origin)
}

func passkeyTestRegistrationSeed(t *testing.T, name string, challenge []byte, origin string) (clientData, attestation []byte, priv ed25519.PrivateKey) {
	t.Helper()
	seed := sha256.Sum256([]byte(name))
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

func passkeyPageRequest(t *testing.T, p *passkeyPage, clientData, attestation, authData, signature []byte, origin, host string) *httptest.ResponseRecorder {
	t.Helper()
	body := `{"client_data_json":"` + base64.RawURLEncoding.EncodeToString(clientData) + `","attestation_object":"` + base64.RawURLEncoding.EncodeToString(attestation) + `","authenticator_data":"` + base64.RawURLEncoding.EncodeToString(authData) + `","signature":"` + base64.RawURLEncoding.EncodeToString(signature) + `"}`
	req := httptest.NewRequest(http.MethodPost, "http://localhost:43777/"+p.token+"/done", strings.NewReader(body))
	req.Host = host
	req.Header.Set("Origin", origin)
	response := httptest.NewRecorder()
	p.ServeHTTP(response, req)
	return response
}

func passkeyTestAssertion(priv ed25519.PrivateKey, challenge []byte, origin string) (clientData, authData, signature []byte) {
	clientData = []byte(`{"type":"webauthn.get","challenge":"` + base64.RawURLEncoding.EncodeToString(challenge) + `","origin":"` + origin + `","crossOrigin":false}`)
	rp := sha256.Sum256([]byte("localhost"))
	authData = binary.BigEndian.AppendUint32(append(rp[:], 0x01|0x04), 0)
	clientSum := sha256.Sum256(clientData)
	signature = ed25519.Sign(priv, append(append([]byte{}, authData...), clientSum[:]...))
	return clientData, authData, signature
}

func TestPasskeyReplacementBindsOldAssertionToNewKey(t *testing.T) {
	const origin = "http://localhost:43777"
	oldCD, oldAtt, oldPriv := passkeyTestRegistrationSeed(t, "old passkey", []byte("old enrollment"), origin)
	oldKey, err := passkey.VerifyRegistration([]byte("old enrollment"), "localhost", origin, oldCD, oldAtt)
	if err != nil {
		t.Fatal(err)
	}
	store := &fakePasskeyStore{metadata: passkey.Metadata{Key: oldKey, RegisteredAt: time.Now()}}
	now := time.Date(2026, 12, 14, 13, 0, 0, 0, time.UTC)
	p := &passkeyPage{store: store, replaceKey: &oldKey, token: "token", origin: origin, challenge: bytes.Repeat([]byte{9}, 32),
		deadline: now.Add(time.Minute), now: func() time.Time { return now }, done: make(chan error, 1)}
	newChallenge := bytes.Repeat([]byte{9}, 32)
	newCD, newAtt, _ := passkeyTestRegistrationSeed(t, "new passkey", newChallenge, origin)
	first := passkeyPageRequest(t, p, newCD, newAtt, nil, nil, origin, "localhost:43777")
	if first.Code != http.StatusOK || store.saves != 0 {
		t.Fatalf("first replacement step = HTTP %d saves=%d", first.Code, store.saves)
	}
	var replacement map[string]string
	if err := json.NewDecoder(first.Body).Decode(&replacement); err != nil {
		t.Fatal(err)
	}
	challenge, err := base64.RawURLEncoding.DecodeString(replacement["replace_challenge"])
	if err != nil || replacement["allow_credential"] != oldKey.CredentialID {
		t.Fatalf("replacement response = %+v, %v", replacement, err)
	}
	clientData, authData, signature := passkeyTestAssertion(oldPriv, challenge, origin)
	second := passkeyPageRequest(t, p, clientData, nil, authData, signature, origin, "localhost:43777")
	if second.Code != http.StatusOK || store.saves != 1 {
		t.Fatalf("second replacement step = HTTP %d saves=%d", second.Code, store.saves)
	}
	wantKey, err := passkey.VerifyRegistration(newChallenge, "localhost", origin, newCD, newAtt)
	if err != nil {
		t.Fatal(err)
	}
	if store.metadata.Key.SPKI != wantKey.SPKI || !store.metadata.RegisteredAt.Equal(now) {
		t.Fatalf("installed metadata = %+v", store.metadata)
	}
	third := passkeyPageRequest(t, p, clientData, nil, authData, signature, origin, "localhost:43777")
	if third.Code != http.StatusConflict || store.saves != 1 {
		t.Fatalf("replacement replay = HTTP %d saves=%d", third.Code, store.saves)
	}
}

func TestPasskeyReplacementRejectsAssertionForDifferentNewKey(t *testing.T) {
	const origin = "http://localhost:43777"
	oldCD, oldAtt, oldPriv := passkeyTestRegistrationSeed(t, "old passkey", []byte("old enrollment"), origin)
	oldKey, err := passkey.VerifyRegistration([]byte("old enrollment"), "localhost", origin, oldCD, oldAtt)
	if err != nil {
		t.Fatal(err)
	}
	newPage := func(seed string, challengeByte byte) (*passkeyPage, *fakePasskeyStore, string) {
		store := &fakePasskeyStore{metadata: passkey.Metadata{Key: oldKey, RegisteredAt: time.Now()}}
		challenge := bytes.Repeat([]byte{challengeByte}, 32)
		p := &passkeyPage{store: store, replaceKey: &oldKey, token: "token", origin: origin, challenge: challenge,
			deadline: time.Now().Add(time.Minute), now: time.Now, done: make(chan error, 1)}
		cd, att, _ := passkeyTestRegistrationSeed(t, seed, challenge, origin)
		response := passkeyPageRequest(t, p, cd, att, nil, nil, origin, "localhost:43777")
		if response.Code != http.StatusOK {
			t.Fatalf("first replacement step = HTTP %d", response.Code)
		}
		var replacement map[string]string
		if err := json.NewDecoder(response.Body).Decode(&replacement); err != nil {
			t.Fatal(err)
		}
		return p, store, replacement["replace_challenge"]
	}
	_, _, challengeB := newPage("new key B", 1)
	pageC, storeC, challengeC := newPage("new key C", 1)
	if challengeB == challengeC {
		t.Fatal("different new keys produced the same replacement challenge")
	}
	decodedB, err := base64.RawURLEncoding.DecodeString(challengeB)
	if err != nil {
		t.Fatal(err)
	}
	clientData, authData, signature := passkeyTestAssertion(oldPriv, decodedB, origin)
	response := passkeyPageRequest(t, pageC, clientData, nil, authData, signature, origin, "localhost:43777")
	if response.Code != http.StatusForbidden || storeC.saves != 0 {
		t.Fatalf("assertion for key B installed key C: HTTP %d saves=%d", response.Code, storeC.saves)
	}
}

func TestPasskeyReplacementRejectsAssertionFromAnotherRun(t *testing.T) {
	const origin = "http://localhost:43777"
	oldCD, oldAtt, oldPriv := passkeyTestRegistrationSeed(t, "old passkey", []byte("old enrollment"), origin)
	oldKey, err := passkey.VerifyRegistration([]byte("old enrollment"), "localhost", origin, oldCD, oldAtt)
	if err != nil {
		t.Fatal(err)
	}
	newPage := func(challengeByte byte) (*passkeyPage, *fakePasskeyStore, string) {
		store := &fakePasskeyStore{metadata: passkey.Metadata{Key: oldKey, RegisteredAt: time.Now()}}
		challenge := bytes.Repeat([]byte{challengeByte}, 32)
		p := &passkeyPage{store: store, replaceKey: &oldKey, token: "token", origin: origin, challenge: challenge,
			deadline: time.Now().Add(time.Minute), now: time.Now, done: make(chan error, 1)}
		cd, att, _ := passkeyTestRegistrationSeed(t, "same new key", challenge, origin)
		response := passkeyPageRequest(t, p, cd, att, nil, nil, origin, "localhost:43777")
		if response.Code != http.StatusOK {
			t.Fatalf("first replacement step = HTTP %d", response.Code)
		}
		var replacement map[string]string
		if err := json.NewDecoder(response.Body).Decode(&replacement); err != nil {
			t.Fatal(err)
		}
		return p, store, replacement["replace_challenge"]
	}
	_, _, firstChallenge := newPage(1)
	secondPage, secondStore, secondChallenge := newPage(2)
	if firstChallenge == secondChallenge {
		t.Fatal("different CLI runs produced the same replacement challenge")
	}
	decoded, err := base64.RawURLEncoding.DecodeString(firstChallenge)
	if err != nil {
		t.Fatal(err)
	}
	clientData, authData, signature := passkeyTestAssertion(oldPriv, decoded, origin)
	response := passkeyPageRequest(t, secondPage, clientData, nil, authData, signature, origin, "localhost:43777")
	if response.Code != http.StatusForbidden || secondStore.saves != 0 {
		t.Fatalf("cross-run replay = HTTP %d saves=%d", response.Code, secondStore.saves)
	}
}

func TestPasskeyReplacementRechecksStoredOldKey(t *testing.T) {
	const origin = "http://localhost:43777"
	oldCD, oldAtt, oldPriv := passkeyTestRegistrationSeed(t, "old passkey", []byte("old enrollment"), origin)
	oldKey, err := passkey.VerifyRegistration([]byte("old enrollment"), "localhost", origin, oldCD, oldAtt)
	if err != nil {
		t.Fatal(err)
	}
	newCD, newAtt, _ := passkeyTestRegistrationSeed(t, "new passkey", []byte("new enrollment"), origin)
	newKey, err := passkey.VerifyRegistration([]byte("new enrollment"), "localhost", origin, newCD, newAtt)
	if err != nil {
		t.Fatal(err)
	}
	otherCD, otherAtt, _ := passkeyTestRegistrationSeed(t, "concurrent passkey", []byte("other enrollment"), origin)
	otherKey, err := passkey.VerifyRegistration([]byte("other enrollment"), "localhost", origin, otherCD, otherAtt)
	if err != nil {
		t.Fatal(err)
	}
	challenge := bytes.Repeat([]byte{3}, 32)
	p := &passkeyPage{replaceKey: &oldKey, replacementChallenge: challenge,
		pendingNew: &passkey.Metadata{Key: newKey, RegisteredAt: time.Now()}, now: time.Now}
	store := &fakePasskeyStore{metadata: passkey.Metadata{Key: otherKey, RegisteredAt: time.Now()}}
	p.store = store
	clientData, authData, signature := passkeyTestAssertion(oldPriv, challenge, origin)
	_, err = p.finishReplacement(map[string]string{
		"client_data_json":   base64.RawURLEncoding.EncodeToString(clientData),
		"authenticator_data": base64.RawURLEncoding.EncodeToString(authData),
		"signature":          base64.RawURLEncoding.EncodeToString(signature),
	})
	if err == nil || !strings.Contains(err.Error(), "changed during replacement") || store.saves != 0 {
		t.Fatalf("concurrent replacement: err=%v saves=%d", err, store.saves)
	}
}

func TestPasskeyFirstRegistrationRefusesItemCreatedAfterRead(t *testing.T) {
	const origin = "http://localhost:43777"
	challenge := []byte("new enrollment")
	clientData, attestation, _ := passkeyTestRegistrationSeed(t, "new passkey", challenge, origin)
	otherCD, otherAtt, _ := passkeyTestRegistrationSeed(t, "other passkey", []byte("other enrollment"), origin)
	otherKey, err := passkey.VerifyRegistration([]byte("other enrollment"), "localhost", origin, otherCD, otherAtt)
	if err != nil {
		t.Fatal(err)
	}
	store := &fakePasskeyStore{err: passkey.ErrNoKey}
	store.afterLoad = func() {
		store.metadata = passkey.Metadata{Key: otherKey, RegisteredAt: time.Now()}
		store.err = nil
	}
	p := &passkeyPage{store: store, challenge: challenge, origin: origin, now: time.Now}
	err = p.finish(base64.RawURLEncoding.EncodeToString(clientData), base64.RawURLEncoding.EncodeToString(attestation), "", "")
	if !errors.Is(err, passkey.ErrItemExists) || store.creates != 1 || store.saves != 0 || store.metadata.Key.SPKI != otherKey.SPKI {
		t.Fatalf("create-only race: err=%v creates=%d saves=%d", err, store.creates, store.saves)
	}
}

func TestPasskeyReportRejectsDifferentReadBackKey(t *testing.T) {
	const origin = "http://localhost:43777"
	cd, att, _ := passkeyTestRegistrationSeed(t, "saved key", []byte("enrollment"), origin)
	savedKey, err := passkey.VerifyRegistration([]byte("enrollment"), "localhost", origin, cd, att)
	if err != nil {
		t.Fatal(err)
	}
	otherCD, otherAtt, _ := passkeyTestRegistrationSeed(t, "other key", []byte("enrollment"), origin)
	otherKey, err := passkey.VerifyRegistration([]byte("enrollment"), "localhost", origin, otherCD, otherAtt)
	if err != nil {
		t.Fatal(err)
	}
	saved := passkey.Metadata{Key: savedKey, RegisteredAt: time.Now()}
	store := &fakePasskeyStore{metadata: passkey.Metadata{Key: otherKey, RegisteredAt: time.Now()}}
	p := &passkeyPage{store: store, saved: &saved}
	if err := p.report(context.Background(), nil, ioDiscard{}); err == nil || !strings.Contains(err.Error(), "duplicate Keychain item") {
		t.Fatalf("read-back error = %v", err)
	}
}

func TestPasskeyReportUsesFreshBoundedContextAfterCancellation(t *testing.T) {
	const origin = "http://localhost:43777"
	cd, att, _ := passkeyTestRegistrationSeed(t, "saved key", []byte("enrollment"), origin)
	key, err := passkey.VerifyRegistration([]byte("enrollment"), "localhost", origin, cd, att)
	if err != nil {
		t.Fatal(err)
	}
	saved := passkey.Metadata{Key: key, RegisteredAt: time.Now()}
	store := &fakePasskeyStore{metadata: saved}
	p := &passkeyPage{store: store, saved: &saved}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := p.report(ctx, nil, ioDiscard{}); err != nil {
		t.Fatal(err)
	}
	deadline, bounded := store.loadCtx.Deadline()
	if store.loadCtxErr != nil || !bounded || time.Until(deadline) <= 0 || time.Until(deadline) > 5*time.Second {
		t.Fatalf("read-back context: err=%v deadline=%v", store.loadCtxErr, deadline)
	}
}

func TestPasskeyRemovalReportsFingerprintOnce(t *testing.T) {
	const origin = "http://localhost:43777"
	cd, att, _ := passkeyTestRegistrationSeed(t, "removed key", []byte("enrollment"), origin)
	key, err := passkey.VerifyRegistration([]byte("enrollment"), "localhost", origin, cd, att)
	if err != nil {
		t.Fatal(err)
	}
	p := &passkeyPage{key: &key}
	fingerprint, err := passkey.Fingerprint(key)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := p.report(context.Background(), nil, &out); err != nil {
		t.Fatal(err)
	}
	want := "Removed the board passkey. Fingerprint: " + fingerprint + "\n"
	if out.String() != want {
		t.Fatalf("removal output = %q; want %q", out.String(), want)
	}
}

func TestPasskeyRegistrationPrintsFingerprintAndTimeAfterSaveCancellation(t *testing.T) {
	store := &fakePasskeyStore{err: passkey.ErrNoKey}
	reader, writer := io.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store.onCreate = cancel
	result := make(chan error, 1)
	go func() { result <- runPasskeyPage(ctx, store, nil, writer) }()
	buffered := bufio.NewReader(reader)
	line, err := buffered.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(line)
	if len(fields) < 2 {
		t.Fatalf("registration prompt = %q", line)
	}
	pageURL, err := url.Parse(fields[1])
	if err != nil {
		t.Fatal(err)
	}
	origin := pageURL.Scheme + "://" + pageURL.Host
	response, err := http.Get(pageURL.String())
	if err != nil {
		t.Fatal(err)
	}
	page, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	const marker = "challenge:d(\""
	_, encoded, found := strings.Cut(string(page), marker)
	if !found {
		t.Fatal("registration page has no challenge")
	}
	encoded, _, _ = strings.Cut(encoded, "\"")
	challenge, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	cd, att, _ := passkeyTestRegistration(t, challenge, origin)
	body := `{"client_data_json":"` + base64.RawURLEncoding.EncodeToString(cd) + `","attestation_object":"` + base64.RawURLEncoding.EncodeToString(att) + `"}`
	req, err := http.NewRequest(http.MethodPost, pageURL.String()+"done", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", origin)
	response, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("registration HTTP %d", response.StatusCode)
	}
	outputResults := make(chan string, 1)
	go func() {
		registeredLine, readErr := buffered.ReadString('\n')
		if readErr != nil {
			outputResults <- ""
			return
		}
		fingerprintLine, readErr := buffered.ReadString('\n')
		if readErr != nil {
			outputResults <- ""
			return
		}
		outputResults <- registeredLine + fingerprintLine
	}()
	runErr := <-result
	_ = writer.Close()
	output := <-outputResults
	if runErr != nil {
		t.Fatal(runErr)
	}
	fingerprint, err := passkey.Fingerprint(store.metadata.Key)
	if err != nil {
		t.Fatal(err)
	}
	registered := store.metadata.RegisteredAt.UTC().Format(time.RFC3339)
	if !strings.Contains(string(output), "Fingerprint: "+fingerprint) || !strings.Contains(string(output), "Registered: "+registered) {
		t.Fatalf("registration output = %q", output)
	}
	deadline, bounded := store.loadCtx.Deadline()
	if store.loadCtxErr != nil || !bounded || time.Until(deadline) <= 0 || time.Until(deadline) > 5*time.Second {
		t.Fatalf("read-back context: err=%v deadline=%v", store.loadCtxErr, deadline)
	}
}

func TestPasskeyPageBindsBothLoopbacksAndPreservesRemovalOrigin(t *testing.T) {
	listeners, origin, err := listenPasskeyPage(nil)
	if err != nil {
		t.Skipf("dual loopback unavailable: %v", err)
	}
	if len(listeners) != 2 {
		for _, listener := range listeners {
			_ = listener.Close()
		}
		t.Skip("IPv6 loopback unavailable")
	}
	v4 := listeners[0].Addr().(*net.TCPAddr).Port
	v6 := listeners[1].Addr().(*net.TCPAddr).Port
	for _, listener := range listeners {
		_ = listener.Close()
	}
	if v4 == 0 || v4 != v6 {
		t.Fatalf("listener ports = %d and %d", v4, v6)
	}
	key := &passkey.Key{Origin: origin}
	listeners, removalOrigin, err := listenPasskeyPage(key)
	if err != nil {
		t.Fatal(err)
	}
	for _, listener := range listeners {
		_ = listener.Close()
	}
	if removalOrigin != origin {
		t.Fatalf("removal origin = %q; want %q", removalOrigin, origin)
	}
}

func TestPasskeyPageRefusesIPv6Takeover(t *testing.T) {
	v4, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := v4.Addr().(*net.TCPAddr).Port
	_ = v4.Close()
	attacker, err := net.Listen("tcp6", fmt.Sprintf("[::1]:%d", port))
	if err != nil {
		t.Skipf("IPv6 unavailable: %v", err)
	}
	defer func() { _ = attacker.Close() }()
	key := &passkey.Key{Origin: fmt.Sprintf("http://localhost:%d", port)}
	if listeners, _, err := listenPasskeyPage(key); err == nil {
		for _, listener := range listeners {
			_ = listener.Close()
		}
		t.Fatal("passkey page started with a foreign IPv6 listener")
	}
}

type passkeyCloseOnRead struct {
	p    *passkeyPage
	body io.Reader
	done bool
}

func (r *passkeyCloseOnRead) Read(b []byte) (int, error) {
	if !r.done {
		r.done = true
		r.p.closePage()
	}
	return r.body.Read(b)
}

func passkeyStalledRequest(t *testing.T, readTimeout time.Duration) (*http.Server, net.Conn, *fakePasskeyStore) {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	origin := "http://" + listener.Addr().String()
	store := &fakePasskeyStore{err: passkey.ErrNoKey}
	p := &passkeyPage{store: store, token: "token", origin: origin, challenge: bytes.Repeat([]byte{1}, 32),
		deadline: time.Now().Add(time.Minute), now: time.Now, done: make(chan error, 1)}
	srv := newPasskeyHTTPServer(p)
	if srv.ReadTimeout != 5*time.Second {
		t.Fatalf("passkey page read timeout = %v", srv.ReadTimeout)
	}
	srv.ReadTimeout = readTimeout
	active := make(chan struct{}, 1)
	srv.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateActive {
			select {
			case active <- struct{}{}:
			default:
			}
		}
	}
	go func() { _ = srv.Serve(listener) }()
	conn, err := net.Dial("tcp4", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(); _ = srv.Close(); _ = listener.Close() })
	_, err = fmt.Fprintf(conn, "POST /token/done HTTP/1.1\r\nHost: %s\r\nOrigin: %s\r\nContent-Length: 1024\r\nConnection: close\r\n\r\n{", listener.Addr().String(), origin)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-active:
	case <-time.After(time.Second):
		t.Fatal("stalled request did not become active")
	}
	return srv, conn, store
}

func TestPasskeyPageBodyReadTimesOut(t *testing.T) {
	_, conn, store := passkeyStalledRequest(t, 50*time.Millisecond)
	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := io.Copy(io.Discard, conn); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("stalled body ended after %v", elapsed)
	}
	if store.loads != 0 || store.creates != 0 || store.saves != 0 || store.deletes != 0 {
		t.Fatalf("stalled body reached the store: %+v", store)
	}
}

func TestPasskeyPageShutdownForceClosesStalledRequest(t *testing.T) {
	srv, conn, store := passkeyStalledRequest(t, time.Minute)
	start := time.Now()
	shutdownPasskeyHTTPServer(srv, 50*time.Millisecond)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("shutdown took %v", elapsed)
	}
	if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, conn); err != nil {
		t.Fatal(err)
	}
	if store.loads != 0 || store.creates != 0 || store.saves != 0 || store.deletes != 0 {
		t.Fatalf("shutdown reached the store: %+v", store)
	}
}

type passkeyExpiringBody struct {
	body    *strings.Reader
	advance func()
	done    bool
}

func (r *passkeyExpiringBody) Read(buffer []byte) (int, error) {
	if !r.done {
		r.done = true
		r.advance()
	}
	return r.body.Read(buffer)
}

func TestPasskeyPageRechecksExpiryAfterBodyRead(t *testing.T) {
	const origin = "http://localhost:43777"
	start := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	now := start.Add(119 * time.Second)
	challenge := bytes.Repeat([]byte{1}, 32)
	cd, att, _ := passkeyTestRegistration(t, challenge, origin)
	store := &fakePasskeyStore{err: passkey.ErrNoKey}
	p := &passkeyPage{store: store, token: "token", origin: origin, challenge: challenge,
		deadline: start.Add(2 * time.Minute), now: func() time.Time { return now }, done: make(chan error, 1)}
	body := `{"client_data_json":"` + base64.RawURLEncoding.EncodeToString(cd) + `","attestation_object":"` + base64.RawURLEncoding.EncodeToString(att) + `"}`
	req := httptest.NewRequest(http.MethodPost, origin+"/token/done", &passkeyExpiringBody{body: strings.NewReader(body), advance: func() { now = start.Add(120 * time.Second) }})
	req.Host = "localhost:43777"
	req.Header.Set("Origin", origin)
	response := httptest.NewRecorder()
	p.ServeHTTP(response, req)
	if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "no live CLI-issued challenge") || store.creates != 0 || store.saves != 0 {
		t.Fatalf("expired body = HTTP %d body=%q creates=%d saves=%d", response.Code, response.Body.String(), store.creates, store.saves)
	}
}

func TestPasskeyPageCloseInsideDeadlineWindowRefusesPOST(t *testing.T) {
	const origin = "http://localhost:43777"
	challenge := bytes.Repeat([]byte{1}, 32)
	cd, att, _ := passkeyTestRegistration(t, challenge, origin)
	store := &fakePasskeyStore{err: passkey.ErrNoKey}
	p := &passkeyPage{store: store, token: "token", origin: origin, challenge: challenge,
		deadline: time.Now().Add(time.Minute), now: time.Now, done: make(chan error, 1)}
	body := `{"client_data_json":"` + base64.RawURLEncoding.EncodeToString(cd) + `","attestation_object":"` + base64.RawURLEncoding.EncodeToString(att) + `"}`
	req := httptest.NewRequest(http.MethodPost, origin+"/token/done", &passkeyCloseOnRead{p: p, body: strings.NewReader(body)})
	req.Host = "localhost:43777"
	req.Header.Set("Origin", origin)
	response := httptest.NewRecorder()
	p.ServeHTTP(response, req)
	if response.Code != http.StatusConflict || store.saves != 0 {
		t.Fatalf("POST after close = HTTP %d saves=%d", response.Code, store.saves)
	}
}

func TestPasskeyServeHTTPGates(t *testing.T) {
	start := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	const origin = "http://localhost:43777"
	for _, tc := range []struct {
		name         string
		age          time.Duration
		origin, host string
		want         int
	}{
		{name: "119 seconds", age: 119 * time.Second, origin: origin, host: "localhost:43777", want: http.StatusOK},
		{name: "120 seconds", age: 120 * time.Second, origin: origin, host: "localhost:43777", want: http.StatusForbidden},
		{name: "121 seconds", age: 121 * time.Second, origin: origin, host: "localhost:43777", want: http.StatusForbidden},
		{name: "wrong Origin", age: time.Second, origin: "http://attacker.test", host: "localhost:43777", want: http.StatusForbidden},
		{name: "wrong Host", age: time.Second, origin: origin, host: "attacker.test", want: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &fakePasskeyStore{err: passkey.ErrNoKey}
			challenge := bytes.Repeat([]byte{1}, 32)
			cd, att, _ := passkeyTestRegistration(t, challenge, origin)
			p := &passkeyPage{store: store, token: "token", origin: origin, challenge: challenge,
				deadline: start.Add(2 * time.Minute), now: func() time.Time { return start.Add(tc.age) }, done: make(chan error, 1)}
			response := passkeyPageRequest(t, p, cd, att, nil, nil, tc.origin, tc.host)
			wantCreates := 0
			if tc.want == http.StatusOK {
				wantCreates = 1
			}
			if response.Code != tc.want || store.creates != wantCreates {
				t.Fatalf("HTTP %d creates=%d; want HTTP %d creates=%d", response.Code, store.creates, tc.want, wantCreates)
			}
		})
	}
}

func TestPasskeyServeHTTPSingleUseAndExistingKey(t *testing.T) {
	const origin = "http://localhost:43777"
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	challenge := bytes.Repeat([]byte{1}, 32)
	cd, att, _ := passkeyTestRegistration(t, challenge, origin)
	store := &fakePasskeyStore{err: passkey.ErrNoKey}
	p := &passkeyPage{store: store, token: "token", origin: origin, challenge: challenge,
		deadline: now.Add(time.Minute), now: func() time.Time { return now }, done: make(chan error, 1)}
	if response := passkeyPageRequest(t, p, cd, att, nil, nil, origin, "localhost:43777"); response.Code != http.StatusOK {
		t.Fatalf("first response = %d", response.Code)
	}
	if response := passkeyPageRequest(t, p, cd, att, nil, nil, origin, "localhost:43777"); response.Code != http.StatusConflict || store.creates != 1 {
		t.Fatalf("reuse = HTTP %d creates=%d", response.Code, store.creates)
	}

	existing := &fakePasskeyStore{metadata: store.metadata}
	p = &passkeyPage{store: existing, token: "other", origin: origin, challenge: bytes.Repeat([]byte{2}, 32),
		deadline: now.Add(time.Minute), now: func() time.Time { return now }, done: make(chan error, 1)}
	cd, att, _ = passkeyTestRegistration(t, p.challenge, origin)
	if response := passkeyPageRequest(t, p, cd, att, nil, nil, origin, "localhost:43777"); response.Code != http.StatusForbidden || existing.saves != 0 {
		t.Fatalf("existing key = HTTP %d saves=%d", response.Code, existing.saves)
	}
}

func TestPasskeyServeHTTPBadRemovalSignatureKeepsKey(t *testing.T) {
	const origin = "http://localhost:43777"
	challenge := bytes.Repeat([]byte{1}, 32)
	cd, att, priv := passkeyTestRegistration(t, challenge, origin)
	key, err := passkey.VerifyRegistration(challenge, "localhost", origin, cd, att)
	if err != nil {
		t.Fatal(err)
	}
	store := &fakePasskeyStore{metadata: passkey.Metadata{Key: key, RegisteredAt: time.Now()}}
	challenge = bytes.Repeat([]byte{2}, 32)
	p := &passkeyPage{store: store, key: &key, token: "token", origin: origin, challenge: challenge,
		deadline: time.Now().Add(time.Minute), now: time.Now, done: make(chan error, 1)}
	clientData := []byte(`{"type":"webauthn.get","challenge":"` + base64.RawURLEncoding.EncodeToString(challenge) + `","origin":"` + origin + `","crossOrigin":false}`)
	rp := sha256.Sum256([]byte("localhost"))
	authData := binary.BigEndian.AppendUint32(append(rp[:], 0x01|0x04), 0)
	badSignature := ed25519.Sign(priv, []byte("wrong signed payload"))
	response := passkeyPageRequest(t, p, clientData, nil, authData, badSignature, origin, "localhost:43777")
	if response.Code != http.StatusForbidden || store.deletes != 0 {
		t.Fatalf("bad removal signature = HTTP %d deletes=%d", response.Code, store.deletes)
	}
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
	if response.Code != http.StatusForbidden || store.saves != 0 || !strings.Contains(response.Body.String(), "see the terminal for details") || strings.Contains(response.Body.String(), "did not come from this endpoint") {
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
	if store.creates != 1 || store.saves != 0 || store.metadata.Key.Origin != "http://localhost:43777" || !store.metadata.RegisteredAt.Equal(now) {
		t.Fatalf("registered metadata = %+v, creates=%d saves=%d", store.metadata, store.creates, store.saves)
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

func TestPasskeyMutationLockFailsFastBeforeRead(t *testing.T) {
	clearPasskeyOwnerEnv(t)
	for _, tc := range []struct {
		name, word string
		args       []string
	}{
		{name: "register", word: "REGISTER", args: []string{"register"}},
		{name: "lost remove", word: "LOST", args: []string{"remove", "--lost"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			baseRoot := t.TempDir()
			release, err := lockPasskeyMutation(baseRoot)
			if err != nil {
				t.Fatal(err)
			}
			env := passkeyTestEnv(t)
			raw := `{"root":"` + t.TempDir() + `","root_id":"root","base_root":"` + baseRoot + `","base_root_id":"base","me":"user"}`
			env.Run = ownerSendFunc(func([]string) ([]byte, error) { return []byte(raw), nil })
			store := &fakePasskeyStore{err: passkey.ErrNoKey}
			_, terminal := passkeyTestTerminal(t, tc.word+"\n")
			if _, err := runPasskeyWithEnv(context.Background(), tc.args, terminal, terminal, store, env); err == nil || !strings.Contains(err.Error(), "another passkey change is running") || store.loads != 0 {
				t.Fatalf("second mutation: err=%v loads=%d", err, store.loads)
			}
			release()
			second, err := lockPasskeyMutation(baseRoot)
			if err != nil {
				t.Fatal(err)
			}
			second()
			info, err := os.Stat(filepath.Join(baseRoot, "meta", "passkey-mutation.lock"))
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Fatalf("lock mode = %v", info.Mode())
			}
		})
	}
}

// A session route requires the on-disk session layout and preserves inspection errors.
func TestPasskeyStatusSessionLayout(t *testing.T) {
	for _, test := range []struct {
		name       string
		root       func(*testing.T) string
		wantLoads  int
		wantError  string
		permission bool
	}{
		{name: "missing agents", root: func(t *testing.T) string {
			root := filepath.Join(t.TempDir(), "crew")
			if err := os.Mkdir(root, 0o700); err != nil {
				t.Fatal(err)
			}
			return root
		}, wantError: "no session named"},
		{name: "real session", root: func(t *testing.T) string {
			root := filepath.Join(t.TempDir(), "crew")
			if err := os.MkdirAll(filepath.Join(root, "agents"), 0o700); err != nil {
				t.Fatal(err)
			}
			return root
		}, wantLoads: 1},
		{name: "symlinked session", root: func(t *testing.T) string {
			base := t.TempDir()
			target := filepath.Join(base, "target")
			if err := os.MkdirAll(filepath.Join(target, "agents"), 0o700); err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(base, "crew")
			if err := os.Symlink(target, root); err != nil {
				t.Fatal(err)
			}
			return root
		}, wantError: "not a direct directory"},
		{name: "unreadable parent", root: func(t *testing.T) string {
			if runtime.GOOS == "windows" {
				t.Skip("chmod does not create an unreadable parent on Windows")
			}
			base := t.TempDir()
			root := filepath.Join(base, "crew")
			if err := os.Mkdir(root, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(base, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(base, 0o700) })
			return root
		}, permission: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			clearPasskeyOwnerEnv(t)
			root := test.root(t)
			raw, err := json.Marshal(map[string]string{"root": root, "root_id": "root", "base_root": filepath.Dir(root),
				"base_root_id": "base", "session_name": "crew", "me": "user"})
			if err != nil {
				t.Fatal(err)
			}
			env := passkeyTestEnv(t)
			env.Run = ownerSendFunc(func([]string) ([]byte, error) { return raw, nil })
			store := &fakePasskeyStore{err: passkey.ErrNoKey}
			_, err = runPasskeyWithEnv(context.Background(), []string{"status", "--session", "crew"}, strings.NewReader(""), ioDiscard{}, store, env)
			if store.loads != test.wantLoads || (test.wantLoads == 0) != (err != nil) {
				t.Fatalf("status: err=%v loads=%d, want loads=%d", err, store.loads, test.wantLoads)
			}
			if test.wantLoads == 0 {
				if test.permission && (!errors.Is(err, os.ErrPermission) || strings.Contains(err.Error(), "no session named")) {
					t.Fatalf("inspection error = %v", err)
				}
				if !test.permission && !strings.Contains(err.Error(), test.wantError) {
					t.Fatalf("refusal = %v", err)
				}
			}
		})
	}
}

func TestPasskeyStatusDoesNotTakeMutationLock(t *testing.T) {
	clearPasskeyOwnerEnv(t)
	baseRoot := t.TempDir()
	release, err := lockPasskeyMutation(baseRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	sessionRoot := filepath.Join(baseRoot, "crew")
	if err := os.MkdirAll(filepath.Join(sessionRoot, "agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	env := passkeyTestEnv(t)
	raw := `{"root":"` + sessionRoot + `","root_id":"root","base_root":"` + baseRoot + `","base_root_id":"base","me":"user"}`
	var routeArgs []string
	env.Run = ownerSendFunc(func(args []string) ([]byte, error) { routeArgs = args; return []byte(raw), nil })
	store := &fakePasskeyStore{err: passkey.ErrNoKey}
	if _, err := runPasskeyWithEnv(context.Background(), []string{"status", "--session", "crew"}, strings.NewReader(""), ioDiscard{}, store, env); err != nil || store.loads != 1 {
		t.Fatalf("read-only status: err=%v loads=%d", err, store.loads)
	}
	if !strings.Contains(strings.Join(routeArgs, " "), "--session crew") {
		t.Fatalf("status route args = %q", routeArgs)
	}
}

func TestPasskeyRegisterRefusesIPv4OnlyBoardBeforeConsent(t *testing.T) {
	for _, otherStore := range []bool{false, true} {
		t.Run(map[bool]string{false: "matching store", true: "another store"}[otherStore], func(t *testing.T) {
			clearPasskeyOwnerEnv(t)
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			token := strings.Repeat("a", 32)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/"+token+"/model.json" {
					w.WriteHeader(http.StatusOK)
					return
				}
				w.WriteHeader(http.StatusNotFound)
			}))
			defer server.Close()
			baseRoot := t.TempDir()
			realBase, err := filepath.EvalSymlinks(baseRoot)
			if err != nil {
				t.Fatal(err)
			}
			digest := storeDigest(filepath.Join(realBase, "extensions", "board"))
			if otherStore {
				digest = storeDigest("another-store")
			}
			if err := writeServeFile(serveRecord{URL: server.URL, Token: token, PID: os.Getpid(), StoreDigest: digest}); err != nil {
				t.Fatal(err)
			}
			store := &fakePasskeyStore{err: passkey.ErrNoKey}
			code, err := runPasskeyWithEnv(context.Background(), []string{"register"}, strings.NewReader(""), io.Discard, store, passkeyTestEnvForBase(t, baseRoot))
			if otherStore {
				if code != exitGeneral || err == nil || !strings.Contains(err.Error(), "interactive owner terminal") || store.loads != 0 {
					t.Fatalf("another store's board blocked registration: code=%d err=%v Keychain reads=%d", code, err, store.loads)
				}
				return
			}
			if code != exitGeneral || err == nil || err.Error() != board.SignoffIPv4OnlyReason || store.loads != 0 {
				t.Fatalf("IPv4-only registration code=%d err=%v Keychain reads=%d", code, err, store.loads)
			}
		})
	}
}

func TestPasskeyRegisterConsentPrecedesRead(t *testing.T) {
	clearPasskeyOwnerEnv(t)
	for _, input := range []string{"\n", "WRONG\n"} {
		store := &fakePasskeyStore{err: passkey.ErrNoKey}
		_, terminal := passkeyTestTerminal(t, input)
		if _, err := runPasskeyWithEnv(context.Background(), []string{"register"}, terminal, terminal, store, passkeyTestEnv(t)); err == nil || store.loads != 0 || store.saves != 0 {
			t.Fatalf("input %q: err=%v loads=%d saves=%d", input, err, store.loads, store.saves)
		}
	}
}

func TestPasskeyLostFromNonOwnerTerminalRefused(t *testing.T) {
	clearPasskeyOwnerEnv(t)
	t.Setenv(sessionguard.ClaudeSessionEnv, "agent-session")
	t.Setenv(sessionpin.EnvMe, "alpha")
	env := passkeyTestEnv(t)
	raw := `{"root":"` + t.TempDir() + `","root_id":"root","base_root":"` + t.TempDir() + `","base_root_id":"base","me":"alpha"}`
	env.Run = ownerSendFunc(func([]string) ([]byte, error) { return []byte(raw), nil })
	store := &fakePasskeyStore{metadata: passkey.Metadata{Key: passkey.Key{CredentialID: "id", SPKI: passkeyTestSPKI(t, "lost"), Alg: -8,
		RPID: "localhost", Origin: "http://localhost:43777"}, RegisteredAt: time.Now()}}
	var out bytes.Buffer
	if _, err := runPasskeyWithEnv(context.Background(), []string{"remove", "--lost"}, strings.NewReader("LOST\n"), &out, store, env); err == nil || store.deletes != 0 || out.Len() != 0 {
		t.Fatalf("non-owner --lost: err=%v deletes=%d output=%q", err, store.deletes, out.String())
	}
}

func TestPasskeyLostRecoveryReadsOneLineFromOpenInput(t *testing.T) {
	clearPasskeyOwnerEnv(t)
	store := &fakePasskeyStore{metadata: passkey.Metadata{Key: passkey.Key{CredentialID: "id", SPKI: passkeyTestSPKI(t, "lost"), Alg: -8,
		RPID: "localhost", Origin: "http://localhost:43777"}, RegisteredAt: time.Now()}}
	master, slave := passkeyTestTerminal(t, "LOST\n")
	defer func() { _ = master.Close() }()
	if _, err := runPasskeyWithEnv(context.Background(), []string{"remove", "--lost"}, slave, slave, store, passkeyTestEnv(t)); err != nil || store.deletes != 1 {
		t.Fatalf("open terminal line: err=%v deletes=%d", err, store.deletes)
	}
}

func TestPasskeyLostRecoveryRefusesNonTerminalFile(t *testing.T) {
	clearPasskeyOwnerEnv(t)
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	store := &fakePasskeyStore{err: passkey.ErrNoKey}
	_, output := passkeyTestTerminal(t, "")
	if _, err := runPasskeyWithEnv(context.Background(), []string{"remove", "--lost"}, reader, output, store, passkeyTestEnv(t)); err == nil || !strings.Contains(err.Error(), "interactive owner terminal") || store.deletes != 0 {
		t.Fatalf("nonterminal recovery: err=%v deletes=%d", err, store.deletes)
	}
}

func TestPasskeyLostRecoveryNeedsTypedConfirmation(t *testing.T) {
	clearPasskeyOwnerEnv(t)
	store := &fakePasskeyStore{metadata: passkey.Metadata{Key: passkey.Key{SPKI: base64.RawURLEncoding.EncodeToString([]byte{1, 2, 3})}}}
	_, wrong := passkeyTestTerminal(t, "no\n")
	if err := runPasskeyWithTestDeadline(t, []string{"remove", "--lost"}, wrong, wrong, store, passkeyTestEnv(t)); err == nil || store.deletes != 0 {
		t.Fatalf("unconfirmed recovery: err=%v deletes=%d", err, store.deletes)
	}
	capture := passkeyTestTerminalCapture(t, "LOST\n")
	if err := runPasskeyWithTestDeadline(t, []string{"remove", "--lost"}, capture.slave, capture.slave, store, passkeyTestEnv(t)); err != nil || store.deletes != 1 {
		t.Fatalf("confirmed recovery: err=%v deletes=%d", err, store.deletes)
	}
	out := passkeyTerminalOutput(t, capture)
	if !errors.Is(store.err, passkey.ErrNoKey) || !strings.Contains(out, "WARNING: --lost skips the old-key check") || !strings.Contains(out, "Deny and terminal answers remain available") {
		t.Fatalf("recovery output=%q store err=%v", out, store.err)
	}
}

func TestPasskeyProfileSurvivesDiskRenumbering(t *testing.T) {
	const base = "/roots/project/.agent-mail"
	first := passkeyProfile(base, "v1:darwin:1000010:2a")
	if first != "key1:darwin:2a:/roots/project/.agent-mail" {
		t.Fatalf("profile = %q", first)
	}
	if renumbered := passkeyProfile(base, "v1:darwin:1000011:2a"); renumbered != first {
		t.Fatalf("a renumbered disk changed the profile: %q != %q", renumbered, first)
	}
	for _, other := range [][2]string{{base, "v1:darwin:1000010:2b"}, {"/roots/other/.agent-mail", "v1:darwin:1000010:2a"}} {
		if passkeyProfile(other[0], other[1]) == first {
			t.Fatalf("%v shares the profile of %s", other, base)
		}
	}
}

func TestPasskeyConsentRefusalLeavesNoLock(t *testing.T) {
	clearPasskeyOwnerEnv(t)
	reader, pipe, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close(); _ = pipe.Close() }()
	for _, tc := range []struct {
		name, input, want string
		piped             bool
	}{
		{name: "piped output", input: "LOST\n", want: "interactive owner terminal", piped: true},
		{name: "wrong word", input: "WRONG\n", want: "not confirmed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			baseRoot := t.TempDir()
			env := passkeyTestEnv(t)
			raw := `{"root":"` + t.TempDir() + `","root_id":"root","base_root":"` + baseRoot + `","base_root_id":"base","me":"user"}`
			env.Run = ownerSendFunc(func([]string) ([]byte, error) { return []byte(raw), nil })
			store := &fakePasskeyStore{metadata: passkey.Metadata{Key: passkey.Key{CredentialID: "id", SPKI: passkeyTestSPKI(t, "lost"), Alg: -8,
				RPID: "localhost", Origin: "http://localhost:43777"}, RegisteredAt: time.Now()}}
			_, terminal := passkeyTestTerminal(t, tc.input)
			var output io.Writer = terminal
			if tc.piped {
				output = pipe
			}
			if _, err := runPasskeyWithEnv(context.Background(), []string{"remove", "--lost"}, terminal, output, store, env); err == nil || !strings.Contains(err.Error(), tc.want) || store.loads != 0 || store.deletes != 0 {
				t.Fatalf("err=%v loads=%d deletes=%d", err, store.loads, store.deletes)
			}
			if _, err := os.Stat(filepath.Join(baseRoot, "meta", "passkey-mutation.lock")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("lock file exists after refused consent: %v", err)
			}
		})
	}
}

func TestPasskeyRemovalRechecksStoredKey(t *testing.T) {
	const origin = "http://localhost:43777"
	oldCD, oldAtt, oldPriv := passkeyTestRegistrationSeed(t, "old passkey", []byte("old enrollment"), origin)
	oldKey, err := passkey.VerifyRegistration([]byte("old enrollment"), "localhost", origin, oldCD, oldAtt)
	if err != nil {
		t.Fatal(err)
	}
	otherCD, otherAtt, _ := passkeyTestRegistrationSeed(t, "concurrent passkey", []byte("other enrollment"), origin)
	otherKey, err := passkey.VerifyRegistration([]byte("other enrollment"), "localhost", origin, otherCD, otherAtt)
	if err != nil {
		t.Fatal(err)
	}
	challenge := bytes.Repeat([]byte{4}, 32)
	store := &fakePasskeyStore{metadata: passkey.Metadata{Key: otherKey, RegisteredAt: time.Now()}}
	p := &passkeyPage{store: store, key: &oldKey, challenge: challenge, origin: origin, now: time.Now}
	clientData, authData, signature := passkeyTestAssertion(oldPriv, challenge, origin)
	err = p.finish(base64.RawURLEncoding.EncodeToString(clientData), "", base64.RawURLEncoding.EncodeToString(authData), base64.RawURLEncoding.EncodeToString(signature))
	if err == nil || !strings.Contains(err.Error(), "changed during removal") || store.deletes != 0 {
		t.Fatalf("changed key removal: err=%v deletes=%d", err, store.deletes)
	}
}
