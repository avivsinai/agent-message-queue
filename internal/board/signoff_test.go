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
	f.live.SetSignoffKey(&f.key, func(context.Context) *passkey.Key { return &f.key })
	f.live.Submit = func(ctx context.Context, q AnswerRequest) AnswerResult {
		if err := q.CheckSignoffGuard(ctx); err != nil {
			result := AnswerResult{Reason: err.Error()}
			result.MarkOwnerIdentityRefusal()
			return result
		}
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

// signoffBody writes the browser's lowercase JSON fields.
func signoffBody(wire signoffWire) []byte {
	fields := map[string]string{"action": wire.Action, "item": wire.Item, "option": wire.Option}
	for key, value := range map[string]string{"text": wire.Text, "expect": wire.Expect, "action_id": wire.ActionID, "payload": wire.Payload, "nonce": wire.Nonce, "credential_id": wire.CredentialID,
		"client_data_json": wire.ClientData, "authenticator_data": wire.Authenticator, "signature": wire.Signature} {
		if value != "" {
			fields[key] = value
		}
	}
	raw, _ := json.Marshal(fields)
	return raw
}

func signoffPOST(live *Live, path string, wire signoffWire, host, origin, token string) *httptest.ResponseRecorder {
	raw := signoffBody(wire)
	if path == "signoff/cancel" {
		raw, _ = json.Marshal(map[string]string{"nonce": wire.Nonce})
	}
	req := httptest.NewRequest(http.MethodPost, "http://"+host+"/token/"+path, bytes.NewReader(raw))
	req.Host = host
	req.Header.Set("Origin", origin)
	req.Header.Set("X-AMQ-Write-Token", token)
	response := httptest.NewRecorder()
	switch path {
	case "signoff/challenge":
		live.handleSignoffChallenge(response, req, host)
	case "signoff/verify":
		live.handleSignoffVerify(response, req, host)
	case "signoff/cancel":
		live.handleSignoffCancel(response, req, host)
	default:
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

func (f *signoffFixture) verify(issued signoffIssued, option, credential string, private ed25519.PrivateKey, origin, rpid string, flags byte) *httptest.ResponseRecorder {
	challenge, _ := base64.RawURLEncoding.DecodeString(issued.Challenge)
	clientData, authData, signature := signoffAssertion(private, challenge, origin, rpid, flags)
	wire := signoffWire{Action: "answer", Item: "item", Option: option, Nonce: issued.Nonce, CredentialID: credential,
		ClientData: clientData, Authenticator: authData, Signature: signature}
	return signoffPOST(f.live, "signoff/verify", wire, "localhost:1234", "http://localhost:1234", "write-token")
}

func (f *signoffFixture) commit(issued signoffIssued, option string) *httptest.ResponseRecorder {
	wire := signoffWire{Action: "answer", Item: "item", Option: option, Nonce: issued.Nonce}
	return signoffPOST(f.live, "signoff/answer", wire, "localhost:1234", "http://localhost:1234", "write-token")
}

func (f *signoffFixture) answer(issued signoffIssued, option, credential string, private ed25519.PrivateKey, origin, rpid string, flags byte) *httptest.ResponseRecorder {
	response := f.verify(issued, option, credential, private, origin, rpid, flags)
	if response.Code != http.StatusOK {
		return response
	}
	f.now = f.now.Add(signoffUndoHold)
	return f.commit(issued, option)
}

func (f *signoffFixture) issueText(t *testing.T, text string) signoffIssued {
	t.Helper()
	response := signoffPOST(f.live, "signoff/challenge", signoffWire{Action: "answer", Item: "item", Text: text}, "localhost:1234", "http://localhost:1234", "write-token")
	if response.Code != http.StatusOK {
		t.Fatalf("text challenge HTTP %d: %s", response.Code, response.Body.String())
	}
	var fields map[string]string
	if err := json.NewDecoder(response.Body).Decode(&fields); err != nil {
		t.Fatal(err)
	}
	return signoffIssued{Nonce: fields["nonce"], Challenge: fields["challenge"], CredentialID: fields["credential_id"], RPID: fields["rp_id"]}
}

func (f *signoffFixture) verifyText(issued signoffIssued, text string) *httptest.ResponseRecorder {
	challenge, _ := base64.RawURLEncoding.DecodeString(issued.Challenge)
	clientData, authData, signature := signoffAssertion(f.private, challenge, "http://localhost:1234", "localhost", 0x05)
	wire := signoffWire{Action: "answer", Item: "item", Text: text, Nonce: issued.Nonce, CredentialID: f.key.CredentialID,
		ClientData: clientData, Authenticator: authData, Signature: signature}
	return signoffPOST(f.live, "signoff/verify", wire, "localhost:1234", "http://localhost:1234", "write-token")
}

func (f *signoffFixture) answerText(issued signoffIssued, text string) *httptest.ResponseRecorder {
	response := f.verifyText(issued, text)
	if response.Code != http.StatusOK {
		return response
	}
	f.now = f.now.Add(signoffUndoHold)
	wire := signoffWire{Action: "answer", Item: "item", Text: text, Nonce: issued.Nonce}
	return signoffPOST(f.live, "signoff/answer", wire, "localhost:1234", "http://localhost:1234", "write-token")
}

func TestSignoffFreeTextBindsExactBytes(t *testing.T) {
	f := newSignoffFixture(t)
	issued := f.issueText(t, "Ship it")
	f.now = f.now.Add(15 * time.Second)
	if response := f.answerText(issued, "Ship it"); response.Code != http.StatusOK || f.count() != 1 {
		t.Fatalf("exact text HTTP %d submissions=%d", response.Code, f.count())
	}
	if f.submissions[0].Text != "Ship it" || f.submissions[0].Option != "" {
		t.Fatalf("submitted text = %+v", f.submissions[0])
	}
	changed := newSignoffFixture(t)
	issued = changed.issueText(t, "Ship it")
	changed.now = changed.now.Add(15 * time.Second)
	if response := changed.answerText(issued, "ship it"); response.Code != http.StatusForbidden || changed.count() != 0 {
		t.Fatalf("changed text HTTP %d submissions=%d", response.Code, changed.count())
	}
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

func TestSignoffFailedVerificationConsumesChallenge(t *testing.T) {
	f := newSignoffFixture(t)
	issued := f.issue(t, "go")
	f.now = f.now.Add(15 * time.Second)
	if response := f.answer(issued, "go", f.key.CredentialID, f.private, "http://attacker.test", "localhost", 0x05); response.Code != http.StatusForbidden || f.count() != 0 {
		t.Fatalf("bad assertion HTTP %d submissions=%d", response.Code, f.count())
	}
	if response := f.answer(issued, "go", f.key.CredentialID, f.private, "http://localhost:1234", "localhost", 0x05); response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "already used") || f.count() != 0 {
		t.Fatalf("consumed retry HTTP %d body=%q submissions=%d", response.Code, response.Body.String(), f.count())
	}
}

func TestSignoffHoldExpiryReplayAndConcurrentConsume(t *testing.T) {
	f := newSignoffFixture(t)
	issued := f.issue(t, "go")
	if response := f.verify(issued, "go", f.key.CredentialID, f.private, "http://localhost:1234", "localhost", 0x05); response.Code != http.StatusOK {
		t.Fatalf("verify HTTP %d body=%q", response.Code, response.Body.String())
	}
	f.now = f.now.Add(14900 * time.Millisecond)
	if response := f.commit(issued, "go"); response.Code != http.StatusForbidden || f.count() != 0 {
		t.Fatalf("early answer HTTP %d submissions=%d", response.Code, f.count())
	}
	f.now = f.now.Add(100 * time.Millisecond)
	if response := f.commit(issued, "go"); response.Code != http.StatusOK || f.count() != 1 {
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
	if response := concurrent.verify(issued, "go", concurrent.key.CredentialID, concurrent.private, "http://localhost:1234", "localhost", 0x05); response.Code != http.StatusOK {
		t.Fatalf("concurrent verify HTTP %d", response.Code)
	}
	concurrent.now = concurrent.now.Add(15 * time.Second)
	start := make(chan struct{})
	responses := make(chan int, 2)
	for range 2 {
		go func() {
			<-start
			responses <- concurrent.commit(issued, "go").Code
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

func TestSignoffDelayedConfirmationGetsFullServerHold(t *testing.T) {
	f := newSignoffFixture(t)
	issued := f.issue(t, "go")
	// Maintainer #2549: a slow authenticator gets a full post-verification hold.
	f.now = f.now.Add(50 * time.Second)
	if response := f.verify(issued, "go", f.key.CredentialID, f.private, "http://localhost:1234", "localhost", 0x05); response.Code != http.StatusOK {
		t.Fatalf("delayed verify HTTP %d body=%q", response.Code, response.Body.String())
	}
	f.now = f.now.Add(14900 * time.Millisecond)
	if response := f.commit(issued, "go"); response.Code != http.StatusForbidden || f.count() != 0 {
		t.Fatalf("delayed early answer HTTP %d submissions=%d", response.Code, f.count())
	}
	f.now = f.now.Add(100 * time.Millisecond)
	if response := f.commit(issued, "go"); response.Code != http.StatusOK || f.count() != 1 {
		t.Fatalf("delayed answer at boundary HTTP %d submissions=%d", response.Code, f.count())
	}
	// Maintainer #2549 12:07 UTC: final dispatch carries the verified deadline.
	q := f.submissions[0]
	if q.CheckSignoffDeadline(time.Date(2026, 12, 15, 1, 1, 49, 0, time.UTC)) != nil || q.CheckSignoffDeadline(time.Date(2026, 12, 15, 1, 1, 50, 0, time.UTC)) == nil {
		t.Fatal("final dispatch lost the verified deadline")
	}
}

func TestSignoffVerifiedChallengeExpires(t *testing.T) {
	for _, tc := range []struct {
		name string
		age  time.Duration
	}{{name: "after verified lifetime", age: 61 * time.Second}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSignoffFixture(t)
			issued := f.issue(t, "go")
			if response := f.verify(issued, "go", f.key.CredentialID, f.private, "http://localhost:1234", "localhost", 0x05); response.Code != http.StatusOK {
				t.Fatalf("verify HTTP %d", response.Code)
			}
			f.now = f.now.Add(tc.age)
			if response := f.commit(issued, "go"); response.Code != http.StatusForbidden || f.count() != 0 {
				t.Fatalf("expired verified answer HTTP %d submissions=%d", response.Code, f.count())
			}
		})
	}
}

func TestSignoffCancelMakesVerifiedChallengeUnusable(t *testing.T) {
	f := newSignoffFixture(t)
	issued := f.issue(t, "go")
	if response := f.verify(issued, "go", f.key.CredentialID, f.private, "http://localhost:1234", "localhost", 0x05); response.Code != http.StatusOK {
		t.Fatalf("verify HTTP %d", response.Code)
	}
	if response := signoffPOST(f.live, "signoff/cancel", signoffWire{Action: "answer", Item: "item", Option: "go", Nonce: issued.Nonce}, "localhost:1234", "http://localhost:1234", "write-token"); response.Code != http.StatusOK {
		t.Fatalf("cancel HTTP %d body=%q", response.Code, response.Body.String())
	}
	f.now = f.now.Add(30 * time.Second)
	if response := f.commit(issued, "go"); response.Code != http.StatusForbidden || f.count() != 0 {
		t.Fatalf("answer after Undo HTTP %d submissions=%d", response.Code, f.count())
	}
}

func TestSignoffFinalDispatchRechecksKey(t *testing.T) {
	f := newSignoffFixture(t)
	issued := f.issue(t, "go")
	if response := f.verify(issued, "go", f.key.CredentialID, f.private, "http://localhost:1234", "localhost", 0x05); response.Code != http.StatusOK {
		t.Fatalf("verify HTTP %d", response.Code)
	}
	f.now = f.now.Add(signoffUndoHold)
	reads := 0
	f.live.SetSignoffKey(&f.key, func(context.Context) *passkey.Key {
		reads++
		if reads == 1 {
			return &f.key
		}
		return nil
	})
	if response := f.commit(issued, "go"); response.Code != http.StatusForbidden || f.count() != 0 {
		t.Fatalf("revoked final dispatch HTTP %d submissions=%d", response.Code, f.count())
	}
}

func TestSignoffFinalRouteRequiresAuthority(t *testing.T) {
	f := newSignoffFixture(t)
	issued := f.issue(t, "go")
	if response := f.verify(issued, "go", f.key.CredentialID, f.private, "http://localhost:1234", "localhost", 0x05); response.Code != http.StatusOK {
		t.Fatalf("verify HTTP %d", response.Code)
	}
	f.now = f.now.Add(signoffUndoHold)
	for _, tc := range []struct {
		name   string
		origin string
		token  string
	}{
		{name: "IPv4 origin", origin: "http://127.0.0.1:1234", token: "write-token"},
		{name: "wrong token", origin: "http://localhost:1234", token: "wrong-token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if response := signoffPOST(f.live, "signoff/answer", signoffWire{Action: "answer", Item: "item", Option: "go", Nonce: issued.Nonce}, "localhost:1234", tc.origin, tc.token); response.Code != http.StatusForbidden || f.count() != 0 {
				t.Fatalf("HTTP %d submissions=%d", response.Code, f.count())
			}
		})
	}
	if response := f.commit(issued, "go"); response.Code != http.StatusOK || f.count() != 1 {
		t.Fatalf("correct authority HTTP %d submissions=%d", response.Code, f.count())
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
	other.live.SetSignoffKey(&f.key, func(context.Context) *passkey.Key { return &f.key })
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
	raw := signoffBody(signoffWire{Action: "answer", Item: "item", Option: "go"})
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

func TestIPv4OnlyBoardExplainsSignedAnswerUnavailable(t *testing.T) {
	f := newSignoffFixture(t)
	f.live.model.Inbox.Items = append(f.live.model.Inbox.Items, OwnerItem{ID: "peer", Door: DoorOneWay, NoAnswer: "the requester's project is not a configured peer"})
	cached := f.live.model.Inbox.Items
	older := &OlderObligations{Owner: []OwnerItem{{ID: "older-page", Door: DoorOneWay, question: &QuestionPlan{}}, {ID: "older-peer", Door: DoorOneWay, NoAnswer: "older answer unavailable"}}}
	f.live.model.Inbox.Older = older
	SetSignoffUnavailable(&f.live.model, SignoffIPv4OnlyReason)
	if cached[0].NoAnswer != "" || f.live.model.Inbox.Items[1].NoAnswer != cached[1].NoAnswer {
		t.Errorf("IPv4-only reason rewrote the cached model or a card without a page answer: %q, %q", cached[0].NoAnswer, f.live.model.Inbox.Items[1].NoAnswer)
	}
	gotOlder := f.live.model.Inbox.Older
	if gotOlder == older || !gotOlder.Owner[0].signoffUnavailable || gotOlder.Owner[0].NoAnswer != SignoffIPv4OnlyReason || gotOlder.Owner[1].NoAnswer != "older answer unavailable" {
		t.Errorf("older cards were not copied and scoped: %#v", gotOlder)
	}
	if older.Owner[0].NoAnswer != "" || older.Owner[0].signoffUnavailable || older.Owner[1].NoAnswer != "older answer unavailable" {
		t.Errorf("caller's older cards were rewritten: %#v", older.Owner)
	}
	item := f.live.model.Inbox.Items[0]
	item.Read = &Action{Command: "amq read --id opener"}
	card := buildInboxItem(item, f.now)
	if card.QuestionKey != "" || card.NoAnswer != SignoffIPv4OnlyReason {
		t.Errorf("IPv4-only card question key = %q, reason = %q", card.QuestionKey, card.NoAnswer)
	}
	response := signoffPOST(f.live, "signoff/challenge", signoffWire{Action: "answer", Item: "item", Option: "go"}, "127.0.0.1:1234", "http://127.0.0.1:1234", "write-token")
	if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), SignoffIPv4OnlyReason) || len(f.live.signoff.entries) != 0 {
		t.Fatalf("IPv4-only signoff HTTP %d entries=%d body=%q", response.Code, len(f.live.signoff.entries), response.Body.String())
	}
}

func TestOrdinaryAnswerAcceptsLegacyLoopbackHost(t *testing.T) {
	f := newSignoffFixture(t)
	f.live.model.Inbox.Items[0].Door = ""
	handler := f.live.Handler("token", "localhost:1234")
	raw := signoffBody(signoffWire{Action: "answer", Item: "item", Option: "go"})
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:1234/token/actions", bytes.NewReader(raw))
	req.Host = "127.0.0.1:1234"
	req.Header.Set("Origin", "http://127.0.0.1:1234")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-AMQ-Write-Token", "write-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	if response.Code != http.StatusOK || f.count() != 1 {
		t.Fatalf("legacy ordinary answer HTTP %d submissions=%d body=%q", response.Code, f.count(), response.Body.String())
	}
	req.URL.Path = "/token/signoff/challenge"
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "signed answers need the page opened on localhost; change 127.0.0.1 to localhost in the address bar and answer again") || strings.Contains(response.Body.String(), "http://") {
		t.Fatalf("legacy signoff origin HTTP %d body=%q", response.Code, response.Body.String())
	}
	for _, pair := range [][2]string{{"localhost:1234", "http://127.0.0.1:1234"}, {"127.0.0.1:1234", "http://localhost:1234"}} {
		mixed := httptest.NewRequest(http.MethodPost, "http://"+pair[0]+"/token/actions", bytes.NewReader(raw))
		mixed.Host = pair[0]
		mixed.Header.Set("Origin", pair[1])
		mixed.Header.Set("Content-Type", "application/json")
		mixed.Header.Set("X-AMQ-Write-Token", "write-token")
		response = httptest.NewRecorder()
		handler.ServeHTTP(response, mixed)
		if response.Code != http.StatusForbidden || f.count() != 1 {
			t.Fatalf("mixed Host %s Origin %s: HTTP %d submissions=%d", pair[0], pair[1], response.Code, f.count())
		}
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
	f.live.SetSignoffKey(nil, nil)
	if response := signoffPOST(f.live, "signoff/challenge", signoffWire{Action: "answer", Item: "item", Option: "go"}, "localhost:1234", "http://localhost:1234", "write-token"); response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "terminal or phone") {
		t.Fatalf("missing key HTTP %d body=%q", response.Code, response.Body.String())
	}
}

func TestOneWayAnswerDigestLeavesSharedItemsUnchanged(t *testing.T) {
	f := newSignoffFixture(t)
	backing := []OwnerItem{f.live.model.Inbox.Items[0], {ID: "sentinel"}}
	inbox := Inbox{Items: backing[:1], Older: &OlderObligations{Owner: []OwnerItem{{ID: "older"}}}}
	if _, oneWay, err := OneWayAnswerDigest(AnswerRequest{Action: "answer", Item: "item", Option: "go"}, inbox, f.key.CredentialID); err != nil || !oneWay {
		t.Fatalf("oneWay=%v err=%v", oneWay, err)
	}
	if backing[1].ID != "sentinel" {
		t.Fatalf("the digest wrote into the live model's items array: %q", backing[1].ID)
	}
}

func TestSignoffRefusesRemovedOrReplacedKey(t *testing.T) {
	f := newSignoffFixture(t)
	issued := f.issue(t, "go")
	f.now = f.now.Add(15 * time.Second)
	f.live.SetSignoffKey(&f.key, func(context.Context) *passkey.Key { return nil })
	if response := f.answer(issued, "go", f.key.CredentialID, f.private, "http://localhost:1234", "localhost", 0x05); response.Code != http.StatusForbidden || f.count() != 0 {
		t.Fatalf("removed key: HTTP %d submissions=%d", response.Code, f.count())
	}
	replaced := f.key
	replaced.CredentialID = "credential-new"
	f.live.SetSignoffKey(&f.key, func(context.Context) *passkey.Key { return &replaced })
	if response := signoffPOST(f.live, "signoff/challenge", signoffWire{Action: "answer", Item: "item", Option: "go"}, "localhost:1234", "http://localhost:1234", "write-token"); response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "restart the board") {
		t.Fatalf("replaced key: HTTP %d body=%q", response.Code, response.Body.String())
	}
}

func TestSignoffAssertionCoversTheActionDigest(t *testing.T) {
	f := newSignoffFixture(t)
	issued := f.issue(t, "go")
	f.now = f.now.Add(15 * time.Second)
	// Same nonce, item and option; only the action digest differs.
	other := SignoffChallenge("item", "go", strings.Repeat("0", 64), issued.Nonce)
	clientData, authData, signature := signoffAssertion(f.private, other, "http://localhost:1234", "localhost", 0x05)
	wire := signoffWire{Action: "answer", Item: "item", Option: "go", Nonce: issued.Nonce, CredentialID: f.key.CredentialID,
		ClientData: clientData, Authenticator: authData, Signature: signature}
	if response := signoffPOST(f.live, "signoff/verify", wire, "localhost:1234", "http://localhost:1234", "write-token"); response.Code != http.StatusForbidden || f.count() != 0 {
		t.Fatalf("assertion for another digest: HTTP %d submissions=%d", response.Code, f.count())
	}
}

func TestSignoffFreeTextUsesTheAnswerLimit(t *testing.T) {
	f := newSignoffFixture(t)
	text := strings.Repeat("a", answerTextMaxBytes-400)
	issued := f.issueText(t, text)
	f.now = f.now.Add(15 * time.Second)
	if response := f.answerText(issued, text); response.Code != http.StatusOK || f.count() != 1 {
		t.Fatalf("text under the page limit: HTTP %d body=%q submissions=%d", response.Code, response.Body.String(), f.count())
	}
	response := signoffPOST(f.live, "signoff/challenge", signoffWire{Action: "answer", Item: "item", Text: strings.Repeat("a", 70*1024)}, "localhost:1234", "http://localhost:1234", "write-token")
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "the limit is 64 KiB") {
		t.Fatalf("70 KB text: HTTP %d body=%q", response.Code, response.Body.String())
	}
}
