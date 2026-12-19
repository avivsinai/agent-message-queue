package board

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	dialogSignoffID      = "d-11111111111111111111111111111111"
	dialogSignoffDigest  = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	dialogSignoffRequest = "g-22222222222222222222222222222222"
	dialogSignoffTool    = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

type dialogSignoffFixture struct {
	*signoffFixture
	current    InboxDialog
	toolDigest string
}

func newDialogSignoffFixture(t *testing.T) *dialogSignoffFixture {
	t.Helper()
	f := &dialogSignoffFixture{signoffFixture: newSignoffFixture(t), toolDigest: dialogSignoffTool}
	f.current = InboxDialog{ID: dialogSignoffID, Binding: "binding-one", Digest: dialogSignoffDigest,
		Options: map[string]int{"1": 1, "2": 2}, OptionNumbers: []int{1, 2}, Permission: true,
		ApprovalRequest: dialogSignoffRequest, ToolCallID: "tool-call-one", ApprovalOption: "1", ApprovalLabel: "Allow once",
		ApprovalTool: "Bash", ApprovalText: "Review exact tool input",
		ApprovalRoute: &ToolApprovalRoute{RootID: "root-one"}}
	f.live.model.Inbox.Items = []OwnerItem{{ID: "agent-dialog/" + dialogSignoffID, dialog: &f.current}}
	f.live.DialogSignoff = func(_ Model, q AnswerRequest, credentialID string) (DialogSignoffBinding, error) {
		return DialogAnswerBinding(q, f.current, f.toolDigest, credentialID)
	}
	f.live.Dialog = func(_ context.Context, q AnswerRequest) AnswerResult {
		f.mu.Lock()
		f.submissions = append(f.submissions, q)
		f.mu.Unlock()
		return AnswerResult{ID: dialogSignoffID, OK: true}
	}
	return f
}

func (f *dialogSignoffFixture) issueDialog(t *testing.T) signoffIssued {
	t.Helper()
	wire := signoffWire{Action: ActionDialogAnswer, Item: "agent-dialog/" + dialogSignoffID, Option: "1", Expect: dialogSignoffDigest}
	response := signoffPOST(f.live, "signoff/challenge", wire, "localhost:1234", "http://localhost:1234", "write-token")
	if response.Code != http.StatusOK {
		t.Fatalf("challenge HTTP %d: %s", response.Code, response.Body.String())
	}
	var fields map[string]string
	if err := json.Unmarshal(response.Body.Bytes(), &fields); err != nil {
		t.Fatal(err)
	}
	return signoffIssued{Nonce: fields["nonce"], Challenge: fields["challenge"], CredentialID: fields["credential_id"], RPID: fields["rp_id"]}
}

func (f *dialogSignoffFixture) verifyDialog(issued signoffIssued, expect, credential string) *httptest.ResponseRecorder {
	challenge, _ := base64.RawURLEncoding.DecodeString(issued.Challenge)
	clientData, authData, signature := signoffAssertion(f.private, challenge, "http://localhost:1234", "localhost", 0x05)
	wire := signoffWire{Action: ActionDialogAnswer, Item: "agent-dialog/" + dialogSignoffID, Option: "1", Expect: expect, Nonce: issued.Nonce,
		CredentialID: credential, ClientData: clientData, Authenticator: authData, Signature: signature}
	return signoffPOST(f.live, "signoff/verify", wire, "localhost:1234", "http://localhost:1234", "write-token")
}

func (f *dialogSignoffFixture) commitDialog(issued signoffIssued, expect string) *httptest.ResponseRecorder {
	wire := signoffWire{Action: ActionDialogAnswer, Item: "agent-dialog/" + dialogSignoffID, Option: "1", Expect: expect, Nonce: issued.Nonce}
	return signoffPOST(f.live, "signoff/answer", wire, "localhost:1234", "http://localhost:1234", "write-token")
}

func TestDialogSignoffSuccessHoldsProofUntilCommit(t *testing.T) {
	f := newDialogSignoffFixture(t)
	issued := f.issueDialog(t)
	if response := f.verifyDialog(issued, dialogSignoffDigest, f.key.CredentialID); response.Code != http.StatusOK {
		t.Fatalf("verify HTTP %d", response.Code)
	}
	f.live.signoffMu.Lock()
	entry := f.live.signoff.entries[issued.Nonce]
	f.live.signoffMu.Unlock()
	if entry.approval == nil {
		t.Fatal("verified proof is not held in the server entry")
	}
	if response := f.commitDialog(issued, dialogSignoffDigest); response.Code != http.StatusForbidden || f.count() != 0 {
		t.Fatalf("early commit HTTP %d submissions=%d", response.Code, f.count())
	}
	f.now = f.now.Add(signoffUndoHold)
	if response := f.commitDialog(issued, dialogSignoffDigest); response.Code != http.StatusOK || f.count() != 1 {
		t.Fatalf("commit HTTP %d submissions=%d: %s", response.Code, f.count(), response.Body.String())
	}
	proof, ok := f.submissions[0].BoardApproval()
	requestID, toolCallID := proof.Request()
	_, _, toolDigest, _, _ := proof.Values()
	if !ok || requestID != dialogSignoffRequest || toolCallID != "tool-call-one" || toolDigest != dialogSignoffTool {
		t.Fatalf("released proof = %t %q %q %q", ok, requestID, toolCallID, toolDigest)
	}
	if response := f.commitDialog(issued, dialogSignoffDigest); response.Code != http.StatusForbidden || f.count() != 1 {
		t.Fatalf("replay HTTP %d submissions=%d", response.Code, f.count())
	}
}

// Review finding: permission-learning and dialog approvals must not share proof.
func TestDialogSignoffRejectsCrossDomainReplay(t *testing.T) {
	for _, direction := range []string{"write to dialog", "dialog to write"} {
		t.Run(direction, func(t *testing.T) {
			f := newDialogSignoffFixture(t)
			f.live.PermlearnDigest = func(context.Context, AnswerRequest, string) (string, error) {
				return strings.Repeat("d", 64), nil
			}
			wire := signoffWire{Action: ActionPermlearnWrite, Item: "agent-dialog/" + dialogSignoffID, Option: "Remember and write user rule"}
			if direction == "dialog to write" {
				wire = signoffWire{Action: ActionDialogAnswer, Item: "agent-dialog/" + dialogSignoffID, Option: "1", Expect: dialogSignoffDigest}
			}
			response := signoffPOST(f.live, "signoff/challenge", wire, "localhost:1234", "http://localhost:1234", "write-token")
			if response.Code != http.StatusOK {
				t.Fatalf("challenge HTTP %d: %s", response.Code, response.Body.String())
			}
			var fields map[string]string
			if err := json.Unmarshal(response.Body.Bytes(), &fields); err != nil {
				t.Fatal(err)
			}
			challenge, _ := base64.RawURLEncoding.DecodeString(fields["challenge"])
			clientData, authData, signature := signoffAssertion(f.private, challenge, "http://localhost:1234", "localhost", 0x05)
			wire.Nonce, wire.CredentialID = fields["nonce"], f.key.CredentialID
			wire.ClientData, wire.Authenticator, wire.Signature = clientData, authData, signature
			if direction == "write to dialog" {
				wire.Action, wire.Option, wire.Expect = ActionDialogAnswer, "1", dialogSignoffDigest
			} else {
				wire.Action, wire.Option, wire.Expect = ActionPermlearnWrite, "Remember and write user rule", ""
			}
			response = signoffPOST(f.live, "signoff/verify", wire, "localhost:1234", "http://localhost:1234", "write-token")
			if response.Code == http.StatusOK || f.count() != 0 {
				t.Fatalf("cross-domain verify HTTP %d submissions=%d", response.Code, f.count())
			}
		})
	}
}

func TestDialogSignoffBindsAssertionToNonce(t *testing.T) {
	// Review finding: an assertion for one challenge must not verify with a new nonce.
	f := newDialogSignoffFixture(t)
	first, second := f.issueDialog(t), f.issueDialog(t)
	challenge, err := base64.RawURLEncoding.DecodeString(first.Challenge)
	if err != nil {
		t.Fatal(err)
	}
	clientData, authData, signature := signoffAssertion(f.private, challenge, "http://localhost:1234", "localhost", 0x05)
	response := signoffPOST(f.live, "signoff/verify", signoffWire{
		Action: ActionDialogAnswer, Item: "agent-dialog/" + dialogSignoffID, Option: "1", Expect: dialogSignoffDigest,
		Nonce: second.Nonce, CredentialID: first.CredentialID, ClientData: clientData, Authenticator: authData, Signature: signature,
	}, "localhost:1234", "http://localhost:1234", "write-token")
	if response.Code != http.StatusForbidden {
		t.Fatalf("old assertion with new nonce = %d: %s", response.Code, response.Body)
	}
	if len(f.submissions) != 0 {
		t.Fatal("old assertion entered the commit window")
	}
}

func TestDialogSignoffRefusalTableWritesNothing(t *testing.T) {
	for _, change := range []string{"expect", "body", "tool", "request", "tool call", "dialog", "route", "credential", "expired", "cancelled", "non-once"} {
		t.Run(change, func(t *testing.T) {
			f := newDialogSignoffFixture(t)
			if change == "non-once" {
				f.current.ApprovalOption = ""
				wire := signoffWire{Action: ActionDialogAnswer, Item: "agent-dialog/" + dialogSignoffID, Option: "1", Expect: dialogSignoffDigest}
				if response := signoffPOST(f.live, "signoff/challenge", wire, "localhost:1234", "http://localhost:1234", "write-token"); response.Code == http.StatusOK || f.count() != 0 {
					t.Fatalf("non-once challenge HTTP %d submissions=%d", response.Code, f.count())
				}
				return
			}
			issued := f.issueDialog(t)
			expect := dialogSignoffDigest
			credential := f.key.CredentialID
			if change == "expect" {
				expect = "sha256:9999999999999999999999999999999999999999999999999999999999999999"
			}
			if change == "credential" {
				credential = "credential-two"
			}
			response := f.verifyDialog(issued, expect, credential)
			if change == "expect" || change == "credential" {
				if response.Code == http.StatusOK || f.count() != 0 {
					t.Fatalf("verify HTTP %d submissions=%d", response.Code, f.count())
				}
				return
			}
			if response.Code != http.StatusOK {
				t.Fatalf("verify HTTP %d: %s", response.Code, response.Body.String())
			}
			switch change {
			case "body":
				f.current.Digest = "sha256:9999999999999999999999999999999999999999999999999999999999999999"
			case "tool":
				f.toolDigest = strings.Repeat("b", 64)
			case "request":
				f.current.ApprovalRequest = "g-33333333333333333333333333333333"
			case "tool call":
				f.current.ToolCallID = "tool-call-two"
			case "dialog":
				f.current.ID = "d-33333333333333333333333333333333"
			case "route":
				f.current.ApprovalRoute = &ToolApprovalRoute{RootID: "root-two"}
			case "cancelled":
				signoffPOST(f.live, "signoff/cancel", signoffWire{Nonce: issued.Nonce}, "localhost:1234", "http://localhost:1234", "write-token")
			}
			f.now = f.now.Add(signoffUndoHold)
			if change == "expired" {
				f.now = f.now.Add(signoffLifetime)
			}
			if response := f.commitDialog(issued, dialogSignoffDigest); response.Code == http.StatusOK || f.count() != 0 {
				t.Fatalf("commit HTTP %d submissions=%d", response.Code, f.count())
			}
			if change == "expired" || change == "cancelled" {
				f.live.signoffMu.Lock()
				_, found := f.live.signoff.entries[issued.Nonce]
				f.live.signoffMu.Unlock()
				if found {
					t.Fatal("proof survived expiry or cancellation")
				}
			}
		})
	}
}
