package board

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/passkey"
)

func TestTeamRequestSignoffBindsTheSavedPlanAndDecision(t *testing.T) {
	s, _ := acquisitionTestStore(t)
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	request := TeamCreateRequest{SchemaVersion: 1, Name: "alpha", Repository: "demo", Mission: "Do the work.", Coders: []TeamCreateCoder{{Model: "standard"}}}
	publicRequest, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	q := AnswerRequest{Action: ActionTeamCreate, ActionID: ownerSendStoreActionID("0123456789ab"), Payload: string(publicRequest)}
	requester := TeamRequester{Handle: "claude", Root: s.BaseRoot, RootID: s.BaseRootID}
	record, _, err := s.RequestTeamCreate(q, requester, "sha256:"+strings.Repeat("a", 64), now.Add(time.Hour), json.RawMessage(`{"version":2}`), now)
	if err != nil {
		t.Fatal(err)
	}
	signed := AnswerRequest{Action: ActionTeamCreate, ActionID: q.ActionID, Item: q.ActionID, Option: TeamRequestApprove, Expect: record.TeamRequest.PlanDigest}
	digest, err := s.TeamRequestSignoffDigest(signed, "board-root", now)
	if err != nil || digest == "" {
		t.Fatalf("digest = %q, %v", digest, err)
	}
	declined := signed
	declined.Option = TeamRequestDecline
	otherDecision, err := s.TeamRequestSignoffDigest(declined, "board-root", now)
	if err != nil || otherDecision == digest {
		t.Fatal("Approve and Decline have the same digest")
	}
	otherRoot, err := s.TeamRequestSignoffDigest(signed, "other-root", now)
	if err != nil || otherRoot == digest {
		t.Fatal("board root is not bound")
	}
	tampered := signed
	tampered.Payload = `{"mission":"different"}`
	if _, err := s.TeamRequestSignoffDigest(tampered, "board-root", now); err == nil {
		t.Fatal("browser payload was accepted")
	}
	wrongPlan := signed
	wrongPlan.Expect = "sha256:" + strings.Repeat("b", 64)
	if _, err := s.TeamRequestSignoffDigest(wrongPlan, "board-root", now); err == nil {
		t.Fatal("wrong displayed plan digest was accepted")
	}
	record.TeamRequest.Request.Mission = "changed after display"
	if err := s.writeOwnerAction(record); err != nil {
		t.Fatal(err)
	}
	changed, err := s.TeamRequestSignoffDigest(signed, "board-root", now)
	if err != nil || changed == digest {
		t.Fatal("saved request is not bound into the digest")
	}
	record.Terminal = true
	if err := s.writeOwnerAction(record); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TeamRequestSignoffDigest(signed, "board-root", now); !errors.Is(err, ErrQuestionClosed) {
		t.Fatalf("terminal request error = %v", err)
	}
}

func TestTeamRequestSignoffRoundTripCarriesActionID(t *testing.T) {
	testTeamRequestSignoffRoundTrip(t, OwnerActionPending, TeamRequestApprove)
}

func TestTeamRequestCheckAgainSignoffRoundTrip(t *testing.T) {
	testTeamRequestSignoffRoundTrip(t, TeamRequestLaunchPrepared, TeamRequestCheckAgain)
}

func TestTeamRequestStartingCheckAgainSignoffRoundTrip(t *testing.T) {
	testTeamRequestSignoffRoundTrip(t, TeamRequestStarting, TeamRequestCheckAgain)
}

func testTeamRequestSignoffRoundTrip(t *testing.T, state, option string) {
	s, _ := acquisitionTestStore(t)
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	request := TeamCreateRequest{SchemaVersion: 1, Name: "alpha", Repository: "demo", Mission: "Do the work.", Coders: []TeamCreateCoder{{Model: "standard"}}}
	publicRequest, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	q := AnswerRequest{Action: ActionTeamCreate, ActionID: ownerSendStoreActionID("0123456789ab"), Payload: string(publicRequest)}
	requester := TeamRequester{Handle: "claude", Root: s.BaseRoot, RootID: s.BaseRootID}
	record, _, err := s.RequestTeamCreate(q, requester, "sha256:"+strings.Repeat("a", 64), now.Add(time.Hour), json.RawMessage(`{"version":2}`), now)
	if err != nil {
		t.Fatal(err)
	}
	if state != OwnerActionPending {
		if err := s.CommitOwnerAction(q, OwnerActionPending, state, AnswerResult{Indeterminate: true}, record.Payload, false); err != nil {
			t.Fatal(err)
		}
	}
	fixture := newSignoffFixture(t)
	fixture.live.TeamCreateDigest = func(_ context.Context, q AnswerRequest) (string, error) {
		return s.TeamRequestSignoffDigest(q, s.BaseRootID, now)
	}
	wire := signoffWire{Action: ActionTeamCreate, ActionID: q.ActionID, Item: q.ActionID, Option: option, Expect: record.TeamRequest.PlanDigest}
	response := signoffPOST(fixture.live, "signoff/challenge", wire, "localhost:1234", "http://localhost:1234", "write-token")
	if response.Code != http.StatusOK {
		t.Fatalf("challenge HTTP %d: %s", response.Code, response.Body.String())
	}
	var fields signoffFields
	if err := json.NewDecoder(response.Body).Decode(&fields); err != nil {
		t.Fatal(err)
	}
	challenge, err := base64.RawURLEncoding.DecodeString(fields["challenge"])
	if err != nil {
		t.Fatal(err)
	}
	clientData, authenticator, signature := signoffAssertion(fixture.private, challenge, "http://localhost:1234", "localhost", 0x05)
	wire.Nonce, wire.CredentialID, wire.ClientData, wire.Authenticator, wire.Signature = fields["nonce"], fixture.key.CredentialID, clientData, authenticator, signature
	response = signoffPOST(fixture.live, "signoff/answer", wire, "localhost:1234", "http://localhost:1234", "write-token")
	if response.Code != http.StatusOK || fixture.count() != 1 {
		t.Fatalf("answer HTTP %d submissions=%d: %s", response.Code, fixture.count(), response.Body.String())
	}
	submitted := fixture.submissions[0]
	if submitted.ActionID != q.ActionID || submitted.Item != q.ActionID || submitted.Option != option || submitted.Expect != record.TeamRequest.PlanDigest {
		t.Fatalf("submitted request = %+v", submitted)
	}
	assertion, ok := submitted.SignoffAssertion()
	if !ok || assertion.Challenge != fields["challenge"] || assertion.Nonce != fields["nonce"] || assertion.Origin != "http://localhost:1234" ||
		assertion.ClientData != clientData || assertion.Authenticator != authenticator || assertion.Signature != signature || assertion.Option != option {
		t.Fatalf("submitted assertion = %+v, %t", assertion, ok)
	}
	fingerprint, err := passkey.Fingerprint(fixture.key)
	if err != nil || submitted.SignoffKeyFingerprint() != fingerprint {
		t.Fatalf("submitted key fingerprint = %q, want %q (%v)", submitted.SignoffKeyFingerprint(), fingerprint, err)
	}
}
