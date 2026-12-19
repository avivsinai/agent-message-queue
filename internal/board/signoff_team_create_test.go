package board

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"
)

func teamCreateSignoffWire(t *testing.T, actionID, previewedAt, confirmation string) signoffWire {
	t.Helper()
	request := TeamCreateRequest{SchemaVersion: 2, Name: "mixed", Repository: "alpha", Mission: "Read.\nReport.", Launcher: "tmux",
		Seats: []TeamCreateSeat{{Type: "lead", Harness: "claude", Model: "claude-opus-5-5"}}}
	rawRequest, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(TeamCreateBrowserStart{Version: 1, ActionID: actionID, PreviewedAt: previewedAt,
		ConfirmationDigest: confirmation, Request: string(rawRequest)})
	if err != nil {
		t.Fatal(err)
	}
	return signoffWire{Action: ActionTeamCreate, ActionID: actionID, Payload: string(payload)}
}

func issueTeamCreateSignoff(t *testing.T, fixture *signoffFixture, wire signoffWire) signoffIssued {
	t.Helper()
	response := signoffPOST(fixture.live, "signoff/challenge", wire, "localhost:1234", "http://localhost:1234", "write-token")
	if response.Code != http.StatusOK {
		t.Fatalf("team challenge HTTP %d: %s", response.Code, response.Body.String())
	}
	var fields map[string]string
	if err := json.NewDecoder(response.Body).Decode(&fields); err != nil {
		t.Fatal(err)
	}
	return signoffIssued{Nonce: fields["nonce"], Challenge: fields["challenge"], CredentialID: fields["credential_id"], RPID: fields["rp_id"]}
}

func TestSignoffTeamCreateBindsCredentialActionConfirmationAndNonce(t *testing.T) {
	fixture := newSignoffFixture(t)
	actionID := fmt.Sprintf("A-%08x-%012x", fixture.now.Unix()/60, 1)
	confirmation := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	wire := teamCreateSignoffWire(t, actionID, fixture.now.Format(time.RFC3339Nano), confirmation)
	digest := TeamCreateSignoffDigest(fixture.key.CredentialID, actionID, confirmation)
	calls := 0
	fixture.live.TeamCreateDigest = func(_ context.Context, query AnswerRequest, credential string) (string, error) {
		calls++
		if query.Action != ActionTeamCreate || query.ActionID != actionID || query.Payload != wire.Payload || credential != fixture.key.CredentialID {
			t.Fatalf("team digest request = %+v, credential = %q", query, credential)
		}
		return digest, nil
	}
	issued := issueTeamCreateSignoff(t, fixture, wire)
	challenge, err := base64.RawURLEncoding.DecodeString(issued.Challenge)
	if err != nil {
		t.Fatal(err)
	}
	if want := SignoffChallenge(actionID, confirmation, digest, issued.Nonce); !bytes.Equal(challenge, want) {
		t.Fatalf("team challenge = %x, want %x", challenge, want)
	}
	clientData, authenticator, signature := signoffAssertion(fixture.private, challenge, "http://localhost:1234", "localhost", 0x05)
	wire.Nonce, wire.CredentialID = issued.Nonce, fixture.key.CredentialID
	wire.ClientData, wire.Authenticator, wire.Signature = clientData, authenticator, signature
	if response := signoffPOST(fixture.live, "signoff/verify", wire, "localhost:1234", "http://localhost:1234", "write-token"); response.Code != http.StatusOK {
		t.Fatalf("team verify HTTP %d: %s", response.Code, response.Body.String())
	}
	fixture.now = fixture.now.Add(signoffUndoHold)
	wire.ClientData, wire.Authenticator, wire.Signature = "", "", ""
	response := signoffPOST(fixture.live, "signoff/answer", wire, "localhost:1234", "http://localhost:1234", "write-token")
	if response.Code != http.StatusOK || fixture.count() != 1 || calls != 3 {
		t.Fatalf("team answer HTTP %d: %s; submissions = %d, digest calls = %d", response.Code, response.Body.String(), fixture.count(), calls)
	}
	query := fixture.submissions[0]
	proof, credential := query.SignoffProof()
	if query.Action != ActionTeamCreate || query.ActionID != actionID || query.Payload != wire.Payload || proof != digest || credential != fixture.key.CredentialID {
		t.Fatalf("submitted team proof = %+v, digest = %q, credential = %q", query, proof, credential)
	}
	if err := query.CheckSignoffDeadline(fixture.now); err != nil {
		t.Fatalf("submitted team deadline: %v", err)
	}
}

func TestSignoffTeamCreateChallengeExpiresBeforeAssertion(t *testing.T) {
	fixture := newSignoffFixture(t)
	actionID := fmt.Sprintf("A-%08x-%012x", fixture.now.Unix()/60, 1)
	confirmation := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	wire := teamCreateSignoffWire(t, actionID, fixture.now.Format(time.RFC3339Nano), confirmation)
	digest := TeamCreateSignoffDigest(fixture.key.CredentialID, actionID, confirmation)
	fixture.live.TeamCreateDigest = func(context.Context, AnswerRequest, string) (string, error) { return digest, nil }
	issued := issueTeamCreateSignoff(t, fixture, wire)
	fixture.now = fixture.now.Add(signoffLifetime)
	challenge, _ := base64.RawURLEncoding.DecodeString(issued.Challenge)
	clientData, authenticator, signature := signoffAssertion(fixture.private, challenge, "http://localhost:1234", "localhost", 0x05)
	wire.Nonce, wire.CredentialID = issued.Nonce, fixture.key.CredentialID
	wire.ClientData, wire.Authenticator, wire.Signature = clientData, authenticator, signature
	response := signoffPOST(fixture.live, "signoff/verify", wire, "localhost:1234", "http://localhost:1234", "write-token")
	if response.Code != http.StatusForbidden || fixture.count() != 0 {
		t.Fatalf("expired team verify HTTP %d: %s; submissions = %d", response.Code, response.Body.String(), fixture.count())
	}
}

func TestSignoffDecodeRefusesCrossDomainFields(t *testing.T) {
	fixture := newSignoffFixture(t)
	team := teamCreateSignoffWire(t, fmt.Sprintf("A-%08x-%012x", fixture.now.Unix()/60, 1), fixture.now.Format(time.RFC3339Nano), "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd")
	for _, test := range []struct {
		name string
		wire signoffWire
	}{
		{name: "answer action id", wire: signoffWire{Action: "answer", Item: "item", Option: "go", ActionID: "A-1"}},
		{name: "answer payload", wire: signoffWire{Action: "answer", Item: "item", Option: "go", Payload: `{}`}},
		{name: "dialog action id", wire: signoffWire{Action: ActionDialogAnswer, Item: "agent-dialog/" + dialogSignoffID, Option: "1", Expect: dialogSignoffDigest, ActionID: "A-1"}},
		{name: "dialog payload", wire: signoffWire{Action: ActionDialogAnswer, Item: "agent-dialog/" + dialogSignoffID, Option: "1", Expect: dialogSignoffDigest, Payload: `{}`}},
		{name: "team expect", wire: func() signoffWire {
			wire := team
			wire.Expect = dialogSignoffDigest
			return wire
		}()},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := signoffPOST(fixture.live, "signoff/challenge", test.wire, "localhost:1234", "http://localhost:1234", "write-token")
			if response.Code != http.StatusBadRequest || len(fixture.live.signoff.entries) != 0 {
				t.Fatalf("cross-field signoff HTTP %d: %s; entries = %d", response.Code, response.Body.String(), len(fixture.live.signoff.entries))
			}
		})
	}
}

func TestSignoffTeamCreateChangedConfirmationConsumesChallenge(t *testing.T) {
	fixture := newSignoffFixture(t)
	actionID := fmt.Sprintf("A-%08x-%012x", fixture.now.Unix()/60, 1)
	confirmation := "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	wire := teamCreateSignoffWire(t, actionID, fixture.now.Format(time.RFC3339Nano), confirmation)
	digest := TeamCreateSignoffDigest(fixture.key.CredentialID, actionID, confirmation)
	fixture.live.TeamCreateDigest = func(context.Context, AnswerRequest, string) (string, error) { return digest, nil }
	issued := issueTeamCreateSignoff(t, fixture, wire)
	fixture.live.TeamCreateDigest = func(context.Context, AnswerRequest, string) (string, error) { return "changed", nil }
	challenge, _ := base64.RawURLEncoding.DecodeString(issued.Challenge)
	clientData, authenticator, signature := signoffAssertion(fixture.private, challenge, "http://localhost:1234", "localhost", 0x05)
	wire.Nonce, wire.CredentialID = issued.Nonce, fixture.key.CredentialID
	wire.ClientData, wire.Authenticator, wire.Signature = clientData, authenticator, signature
	response := signoffPOST(fixture.live, "signoff/verify", wire, "localhost:1234", "http://localhost:1234", "write-token")
	if response.Code != http.StatusForbidden || fixture.count() != 0 {
		t.Fatalf("changed team verify HTTP %d: %s; submissions = %d", response.Code, response.Body.String(), fixture.count())
	}
}
