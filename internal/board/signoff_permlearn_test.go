package board

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func issueSignoffAction(t *testing.T, f *signoffFixture, action string) signoffIssued {
	t.Helper()
	wire := signoffWire{Action: action, Item: "item", Option: "go"}
	if action == "answer" {
		wire.Expect = f.displayedExpect()
	}
	response := signoffPOST(f.live, "signoff/challenge", wire, "localhost:1234", "http://localhost:1234", "write-token")
	if response.Code != http.StatusOK {
		t.Fatalf("challenge HTTP %d: %s", response.Code, response.Body.String())
	}
	var fields map[string]string
	if err := json.NewDecoder(response.Body).Decode(&fields); err != nil {
		t.Fatal(err)
	}
	return signoffIssued{Nonce: fields["nonce"], Challenge: fields["challenge"], CredentialID: fields["credential_id"], RPID: fields["rp_id"]}
}

func answerSignoffAction(f *signoffFixture, issued signoffIssued, action string) *httptest.ResponseRecorder {
	challenge, _ := base64.RawURLEncoding.DecodeString(issued.Challenge)
	clientData, authData, signature := signoffAssertion(f.private, challenge, "http://localhost:1234", "localhost", 0x05)
	wire := signoffWire{Action: action, Item: "item", Option: "go", Nonce: issued.Nonce, CredentialID: f.key.CredentialID,
		ClientData: clientData, Authenticator: authData, Signature: signature}
	if action == "answer" {
		wire.Expect = f.displayedExpect()
	}
	return signoffPOST(f.live, "signoff/answer", wire, "localhost:1234", "http://localhost:1234", "write-token")
}

func TestSignoffDigestsCannotCrossPermissionWriteAndAnswer(t *testing.T) {
	f := newSignoffFixture(t)
	f.live.PermlearnDigest = func(context.Context, AnswerRequest, string) (string, error) { return "permission-write-proof", nil }
	for _, test := range []struct {
		issueAction  string
		commitAction string
	}{
		{issueAction: ActionPermlearnWrite, commitAction: "answer"},
		{issueAction: "answer", commitAction: ActionPermlearnWrite},
	} {
		issued := issueSignoffAction(t, f, test.issueAction)
		if response := answerSignoffAction(f, issued, test.commitAction); response.Code != http.StatusForbidden {
			t.Fatalf("cross-action commit %s -> %s = %d %s", test.issueAction, test.commitAction, response.Code, response.Body.String())
		}
		if f.count() != 0 {
			t.Fatalf("cross-action commit reached dispatch: %+v", f.submissions)
		}
	}
}
