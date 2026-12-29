package board

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The page on the private HTTPS address takes a signature of its own host's
// key, made on exactly that address, and offers no key of localhost.
func TestProxyPageTakesSignedAnswersOfItsOwnKeys(t *testing.T) {
	const proxy = "https://mac.example.ts.net:8443"
	f := newSignoffFixture(t)
	phone := f.key
	phone.CredentialID, phone.RPID = "credential-phone", "mac.example.ts.net"
	f.live.ProxyOrigin = proxy
	handler := f.live.Handler("token", "localhost:1234")
	post := func(path, origin string, wire signoffWire) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, proxy+"/token/signoff/"+path, bytes.NewReader(signoffBody(wire)))
		request.Header.Set("Origin", origin)
		request.Header.Set("X-AMQ-Write-Token", "write-token")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	question := signoffWire{Action: "answer", Item: "item", Option: "go", Expect: f.displayedExpect()}
	if response := post("challenge", proxy, question); response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "amq-board passkey add --address "+proxy) {
		t.Fatalf("without a phone key HTTP %d: %s", response.Code, response.Body.String())
	}
	f.live.SetSignoffKeys(signoffKeysOf(&f.key, &phone))
	if response := post("challenge", "http://localhost:1234", question); response.Code != http.StatusForbidden {
		t.Fatalf("challenge for a localhost page HTTP %d", response.Code)
	}
	sign := func(origin string) *httptest.ResponseRecorder {
		response := post("challenge", proxy, question)
		var issued struct {
			Nonce, Challenge string
			CredentialIDs    []string `json:"credential_ids"`
			RPID             string   `json:"rp_id"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &issued); err != nil || response.Code != http.StatusOK || issued.RPID != phone.RPID || len(issued.CredentialIDs) != 1 || issued.CredentialIDs[0] != phone.CredentialID {
			t.Fatalf("challenge HTTP %d: %s", response.Code, response.Body.String())
		}
		challenge, err := base64.RawURLEncoding.DecodeString(issued.Challenge)
		if err != nil {
			t.Fatal(err)
		}
		signed := question
		signed.Nonce, signed.CredentialID = issued.Nonce, phone.CredentialID
		signed.ClientData, signed.Authenticator, signed.Signature = signoffAssertion(f.private, challenge, origin, phone.RPID, 0x05)
		return post("answer", proxy, signed)
	}
	if response := sign("https://mac.example.ts.net"); response.Code != http.StatusForbidden || f.count() != 0 {
		t.Fatalf("signature of another port HTTP %d submissions=%d", response.Code, f.count())
	}
	if response := sign(proxy); response.Code != http.StatusOK || f.count() != 1 {
		t.Fatalf("signature on the address HTTP %d submissions=%d: %s", response.Code, f.count(), response.Body.String())
	}
}
