package board

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/passkey"
)

type signoffFixture struct {
	live        *Live
	key         passkey.Key
	private     ed25519.PrivateKey
	now         time.Time
	mu          sync.Mutex
	submissions []AnswerRequest
}

func newSignoffFixture(t *testing.T) *signoffFixture {
	t.Helper()
	seed := sha256.Sum256([]byte("board signoff fixture"))
	private := ed25519.NewKeyFromSeed(seed[:])
	der, err := x509.MarshalPKIXPublicKey(private.Public())
	if err != nil {
		t.Fatal(err)
	}
	key := passkey.Key{CredentialID: "credential-one", SPKI: base64.RawURLEncoding.EncodeToString(der), Alg: -8, RPID: "localhost", Origin: "http://localhost:9999"}
	plan := &QuestionPlan{Obligation: ObligationFacts{OpenerID: "opener", Thread: "thread", Destination: &Destination{Handle: "worker"}}}
	f := &signoffFixture{key: key, private: private, now: time.Date(2026, 12, 15, 1, 0, 0, 0, time.UTC)}
	f.live = &Live{WriteToken: "write-token", Now: func() time.Time { return f.now }}
	f.live.model.Inbox.Items = []OwnerItem{{ID: "item", messageKey: "raw-item", Door: DoorOneWay, Options: []OwnerOption{{Label: "go"}, {Label: "stop"}}, question: plan}}
	f.live.SetSignoffKey(&f.key)
	f.live.Submit = func(_ context.Context, q AnswerRequest) AnswerResult {
		f.mu.Lock()
		f.submissions = append(f.submissions, q)
		f.mu.Unlock()
		return AnswerResult{ID: "receipt", OK: true}
	}
	return f
}

func (f *signoffFixture) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.submissions)
}

type signoffIssued struct {
	Nonce        string
	Challenge    string
	CredentialID string
	RPID         string
}

func signoffPOST(live *Live, path string, wire signoffWire, host, origin, token string) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(wire)
	req := httptest.NewRequest(http.MethodPost, "http://"+host+"/token/"+path, bytes.NewReader(raw))
	req.Host = host
	req.Header.Set("Origin", origin)
	req.Header.Set("X-AMQ-Write-Token", token)
	response := httptest.NewRecorder()
	if path == "signoff/challenge" {
		live.handleSignoffChallenge(response, req, host)
	} else {
		live.handleSignoffAnswer(response, req, host)
	}
	return response
}

func (f *signoffFixture) issue(t *testing.T, option string) signoffIssued {
	t.Helper()
	response := signoffPOST(f.live, "signoff/challenge", signoffWire{Action: "answer", Item: "item", Option: option}, "localhost:1234", "http://localhost:1234", "write-token")
	if response.Code != http.StatusOK {
		t.Fatalf("challenge HTTP %d: %s", response.Code, response.Body.String())
	}
	var fields map[string]string
	if err := json.NewDecoder(response.Body).Decode(&fields); err != nil {
		t.Fatal(err)
	}
	return signoffIssued{Nonce: fields["nonce"], Challenge: fields["challenge"], CredentialID: fields["credential_id"], RPID: fields["rp_id"]}
}

func signoffAssertion(private ed25519.PrivateKey, challenge []byte, origin, rpid string, flags byte) (clientData, authData, signature string) {
	client := []byte(`{"type":"webauthn.get","challenge":"` + base64.RawURLEncoding.EncodeToString(challenge) + `","origin":"` + origin + `","crossOrigin":false}`)
	rp := sha256.Sum256([]byte(rpid))
	authenticator := binary.BigEndian.AppendUint32(append(rp[:], flags), 0)
	clientSum := sha256.Sum256(client)
	signed := append(append([]byte{}, authenticator...), clientSum[:]...)
	return base64.RawURLEncoding.EncodeToString(client), base64.RawURLEncoding.EncodeToString(authenticator), base64.RawURLEncoding.EncodeToString(ed25519.Sign(private, signed))
}

func (f *signoffFixture) answer(issued signoffIssued, option, credential string, private ed25519.PrivateKey, origin, rpid string, flags byte) *httptest.ResponseRecorder {
	challenge, _ := base64.RawURLEncoding.DecodeString(issued.Challenge)
	clientData, authData, signature := signoffAssertion(private, challenge, origin, rpid, flags)
	wire := signoffWire{Action: "answer", Item: "item", Option: option, Nonce: issued.Nonce, CredentialID: credential,
		ClientData: clientData, Authenticator: authData, Signature: signature}
	return signoffPOST(f.live, "signoff/answer", wire, "localhost:1234", "http://localhost:1234", "write-token")
}

func TestSignoffAssertionFailureMatrixWritesNothing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		origin string
		rpid   string
		flags  byte
	}{
		{name: "wrong origin", origin: "http://attacker.test", rpid: "localhost", flags: 0x05},
		{name: "wrong relying party", origin: "http://localhost:1234", rpid: "attacker.test", flags: 0x05},
		{name: "absent user presence", origin: "http://localhost:1234", rpid: "localhost", flags: 0x04},
		{name: "absent user verification", origin: "http://localhost:1234", rpid: "localhost", flags: 0x01},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSignoffFixture(t)
			issued := f.issue(t, "go")
			f.now = f.now.Add(15 * time.Second)
			if response := f.answer(issued, "go", f.key.CredentialID, f.private, tc.origin, tc.rpid, tc.flags); response.Code != http.StatusForbidden || f.count() != 0 {
				t.Fatalf("HTTP %d submissions=%d", response.Code, f.count())
			}
		})
	}
}

func TestSignoffHoldExpiryReplayAndConcurrentConsume(t *testing.T) {
	f := newSignoffFixture(t)
	issued := f.issue(t, "go")
	f.now = f.now.Add(14900 * time.Millisecond)
	if response := f.answer(issued, "go", f.key.CredentialID, f.private, "http://localhost:1234", "localhost", 0x05); response.Code != http.StatusForbidden || f.count() != 0 {
		t.Fatalf("early answer HTTP %d submissions=%d", response.Code, f.count())
	}
	f.now = f.now.Add(100 * time.Millisecond)
	if response := f.answer(issued, "go", f.key.CredentialID, f.private, "http://localhost:1234", "localhost", 0x05); response.Code != http.StatusOK || f.count() != 1 {
		t.Fatalf("answer at hold boundary HTTP %d submissions=%d", response.Code, f.count())
	}
	if response := f.answer(issued, "go", f.key.CredentialID, f.private, "http://localhost:1234", "localhost", 0x05); response.Code != http.StatusForbidden || f.count() != 1 {
		t.Fatalf("replay HTTP %d submissions=%d", response.Code, f.count())
	}

	expired := newSignoffFixture(t)
	issued = expired.issue(t, "go")
	expired.now = expired.now.Add(60 * time.Second)
	if response := expired.answer(issued, "go", expired.key.CredentialID, expired.private, "http://localhost:1234", "localhost", 0x05); response.Code != http.StatusForbidden || expired.count() != 0 {
		t.Fatalf("expired answer HTTP %d submissions=%d", response.Code, expired.count())
	}

	concurrent := newSignoffFixture(t)
	issued = concurrent.issue(t, "go")
	concurrent.now = concurrent.now.Add(15 * time.Second)
	start := make(chan struct{})
	responses := make(chan int, 2)
	for range 2 {
		go func() {
			<-start
			responses <- concurrent.answer(issued, "go", concurrent.key.CredentialID, concurrent.private, "http://localhost:1234", "localhost", 0x05).Code
		}()
	}
	close(start)
	ok, refused := 0, 0
	for range 2 {
		switch <-responses {
		case http.StatusOK:
			ok++
		case http.StatusForbidden:
			refused++
		}
	}
	if ok != 1 || refused != 1 || concurrent.count() != 1 {
		t.Fatalf("concurrent answers: ok=%d refused=%d submissions=%d", ok, refused, concurrent.count())
	}
}

func TestSignoffChangedDigestAndCredentialWriteNothing(t *testing.T) {
	f := newSignoffFixture(t)
	issued := f.issue(t, "go")
	f.now = f.now.Add(15 * time.Second)
	if response := f.answer(issued, "stop", f.key.CredentialID, f.private, "http://localhost:1234", "localhost", 0x05); response.Code != http.StatusForbidden || f.count() != 0 {
		t.Fatalf("changed digest HTTP %d submissions=%d", response.Code, f.count())
	}

	other := newSignoffFixture(t)
	otherSeed := sha256.Sum256([]byte("other board credential"))
	other.private = ed25519.NewKeyFromSeed(otherSeed[:])
	otherDER, err := x509.MarshalPKIXPublicKey(other.private.Public())
	if err != nil {
		t.Fatal(err)
	}
	other.key.CredentialID = "credential-two"
	other.key.SPKI = base64.RawURLEncoding.EncodeToString(otherDER)
	other.live.SetSignoffKey(&f.key)
	issued = other.issue(t, "go")
	other.now = other.now.Add(15 * time.Second)
	if response := other.answer(issued, "go", other.key.CredentialID, other.private, "http://localhost:1234", "localhost", 0x05); response.Code != http.StatusForbidden || other.count() != 0 {
		t.Fatalf("different credential HTTP %d submissions=%d", response.Code, other.count())
	}

	changed := newSignoffFixture(t)
	issued = changed.issue(t, "go")
	changed.live.model.Inbox.Items[0].Options[1].Label = "wait"
	changed.now = changed.now.Add(15 * time.Second)
	if response := changed.answer(issued, "go", changed.key.CredentialID, changed.private, "http://localhost:1234", "localhost", 0x05); response.Code != http.StatusForbidden || changed.count() != 0 {
		t.Fatalf("changed options HTTP %d submissions=%d", response.Code, changed.count())
	}
}

func TestSignoffRouteUsesExactLocalhost(t *testing.T) {
	f := newSignoffFixture(t)
	handler := f.live.Handler("token", "localhost:1234")
	raw, _ := json.Marshal(signoffWire{Action: "answer", Item: "item", Option: "go"})
	req := httptest.NewRequest(http.MethodPost, "http://localhost:1234/token/signoff/challenge", bytes.NewReader(raw))
	req.Host = "localhost:1234"
	req.Header.Set("Origin", "http://localhost:1234")
	req.Header.Set("X-AMQ-Write-Token", "write-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	if response.Code != http.StatusOK || len(f.live.signoff.entries) != 1 {
		t.Fatalf("localhost route HTTP %d entries=%d", response.Code, len(f.live.signoff.entries))
	}
	req.Header.Set("Origin", "http://127.0.0.1:1234")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	if response.Code != http.StatusForbidden || len(f.live.signoff.entries) != 1 {
		t.Fatalf("other origin HTTP %d entries=%d", response.Code, len(f.live.signoff.entries))
	}
}

func TestSignoffBoundsAndAuthority(t *testing.T) {
	f := newSignoffFixture(t)
	if response := signoffPOST(f.live, "signoff/challenge", signoffWire{Action: "answer", Item: "item", Option: "go"}, "localhost:1234", "http://attacker.test", "write-token"); response.Code != http.StatusForbidden || len(f.live.signoff.entries) != 0 {
		t.Fatalf("wrong origin HTTP %d", response.Code)
	}
	for range signoffMaxLive {
		_ = f.issue(t, "go")
	}
	if response := signoffPOST(f.live, "signoff/challenge", signoffWire{Action: "answer", Item: "item", Option: "go"}, "localhost:1234", "http://localhost:1234", "write-token"); response.Code != http.StatusTooManyRequests || len(f.live.signoff.entries) != signoffMaxLive {
		t.Fatalf("full map HTTP %d entries=%d", response.Code, len(f.live.signoff.entries))
	}
	f.now = f.now.Add(signoffLifetime)
	_ = f.issue(t, "go")
	if len(f.live.signoff.entries) != 1 {
		t.Fatalf("expired entries were not swept: %d", len(f.live.signoff.entries))
	}
	f.live.SetSignoffKey(nil)
	if response := signoffPOST(f.live, "signoff/challenge", signoffWire{Action: "answer", Item: "item", Option: "go"}, "localhost:1234", "http://localhost:1234", "write-token"); response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "terminal or phone") {
		t.Fatalf("missing key HTTP %d body=%q", response.Code, response.Body.String())
	}
}
