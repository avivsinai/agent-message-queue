package board

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/passkey"
)

// signoffKeysOf reads the given keys as a key file of localhost would.
func signoffKeysOf(keys ...*passkey.Key) SignoffKeys {
	return func(host string) ([]passkey.Registered, error) {
		var registered []passkey.Registered
		for _, key := range keys {
			if key.RPID == host {
				registered = append(registered, passkey.Registered{Name: "laptop", Host: key.RPID, CredentialID: key.CredentialID, PublicKey: key.SPKI, Algorithm: key.Alg})
			}
		}
		return registered, nil
	}
}

// signoffFields is a challenge reply. The browser signs with one of the
// offered keys; the fixtures sign with the first.
type signoffFields map[string]string

func (f *signoffFields) UnmarshalJSON(raw []byte) error {
	var reply struct {
		Nonce, Challenge string
		CredentialIDs    []string `json:"credential_ids"`
		RPID             string   `json:"rp_id"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		return err
	}
	if len(reply.CredentialIDs) == 0 {
		return errors.New("the challenge offers no key")
	}
	*f = signoffFields{"nonce": reply.Nonce, "challenge": reply.Challenge, "credential_id": reply.CredentialIDs[0], "rp_id": reply.RPID}
	return nil
}

// The browser chooses one of the account's keys, and the answer names it.
func TestSignoffAcceptsEveryKeyOfTheHost(t *testing.T) {
	f := newSignoffFixture(t)
	second := f.key
	second.CredentialID = "credential-two"
	f.live.SetSignoffKeys(signoffKeysOf(&second, &f.key))
	issued := f.issue(t, "go")
	if issued.CredentialID != "credential-two" {
		t.Fatalf("the challenge offers %q first", issued.CredentialID)
	}
	if response := f.answer(issued, "go", "credential-one", f.private, "http://localhost:1234", "localhost", 0x05); response.Code != http.StatusOK || f.count() != 1 {
		t.Fatalf("second key HTTP %d: %s", response.Code, response.Body.String())
	}
	if name, fingerprint := f.submissions[0].SignoffKey(); name != "laptop" || len(fingerprint) != 16 {
		t.Fatalf("the answer names key %q %q", name, fingerprint)
	}
}

// Review finding of e4lw.2: a page that was open before a board update reads
// only credential_id, and its passkey prompt failed without that field.
func TestSignoffChallengeServesThePageOfTheEarlierRelease(t *testing.T) {
	f := newSignoffFixture(t)
	wire := signoffWire{Action: "answer", Item: "item", Option: "go", Expect: f.displayedExpect()}
	response := signoffPOST(f.live, "signoff/challenge", wire, "localhost:1234", "http://localhost:1234", "write-token")
	var reply struct {
		CredentialID string `json:"credential_id"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &reply); err != nil || reply.CredentialID != f.key.CredentialID {
		t.Fatalf("challenge HTTP %d offers %q, %v", response.Code, reply.CredentialID, err)
	}
}

// Review finding on the passkey design: a key belongs to one page host, and
// a signature belongs to the queue of the page that asked for it.
func TestSignoffBindsHostAndQueue(t *testing.T) {
	f := newSignoffFixture(t)
	issued := f.issue(t, "go")
	f.live.RootID = "root-two"
	if response := f.answer(issued, "go", f.key.CredentialID, f.private, "http://localhost:1234", "localhost", 0x05); response.Code != http.StatusForbidden || f.count() != 0 {
		t.Fatalf("signature of another queue HTTP %d submissions=%d", response.Code, f.count())
	}
	foreign := f.key
	foreign.RPID = "board.example"
	f.live.SetSignoffKeys(signoffKeysOf(&foreign))
	response := signoffPOST(f.live, "signoff/challenge", signoffWire{Action: "answer", Item: "item", Option: "go"}, "localhost:1234", "http://localhost:1234", "write-token")
	if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "amq-board passkey add") {
		t.Fatalf("key of another host HTTP %d: %s", response.Code, response.Body.String())
	}
}

// Review finding of e4lw.2: the redirect also caught the background fetch of
// an open page, and connect-src 'self' then blocked its new data.
func TestServeRedirectsLoopbackPageLoadToLocalhost(t *testing.T) {
	live := &Live{Now: time.Now, page: []byte("page")}
	for mode, want := range map[string]int{"": http.StatusFound, "navigate": http.StatusFound, "cors": http.StatusOK} {
		request := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:1234/token/?view=inbox", nil)
		if mode != "" {
			request.Header.Set("Sec-Fetch-Mode", mode)
		}
		response := httptest.NewRecorder()
		live.Handler("token", "localhost:1234").ServeHTTP(response, request)
		location := ""
		if want == http.StatusFound {
			location = "http://localhost:1234/token/?view=inbox"
		}
		if got := response.Header().Get("Location"); response.Code != want || got != location {
			t.Errorf("mode %q HTTP %d Location %q", mode, response.Code, got)
		}
	}
}
