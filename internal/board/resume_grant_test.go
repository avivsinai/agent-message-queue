package board

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/passkey"
)

func signedResumeGrantFixture(t *testing.T, option string) (Store, launch.ResumeGrant, *signoffFixture) {
	t.Helper()
	store, _ := acquisitionTestStore(t)
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	request := TeamCreateRequest{SchemaVersion: 1, Name: "alpha", Repository: "demo", Mission: "Do the work.", Coders: []TeamCreateCoder{{Model: "standard"}}}
	publicRequest, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	actionID := ownerSendStoreActionID("0123456789ab")
	q := AnswerRequest{Action: ActionTeamCreate, ActionID: actionID, Payload: string(publicRequest)}
	record, _, err := store.RequestTeamCreate(q, TeamRequester{Handle: "claude", Root: store.BaseRoot, RootID: store.BaseRootID},
		"sha256:"+strings.Repeat("a", 64), now.Add(time.Hour), json.RawMessage(`{"version":2}`), now)
	if err != nil {
		t.Fatal(err)
	}
	if option == TeamRequestCheckAgain {
		record.State = TeamRequestLaunchPrepared
		if err := store.writeOwnerAction(record); err != nil {
			t.Fatal(err)
		}
	}
	fixture := newSignoffFixture(t)
	fixture.live.TeamCreateDigest = func(_ context.Context, q AnswerRequest) (string, error) {
		return store.TeamRequestSignoffDigest(q, store.BaseRootID, now)
	}
	wire := signoffWire{Action: ActionTeamCreate, ActionID: actionID, Item: actionID, Option: option, Expect: record.TeamRequest.PlanDigest}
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
	signedDigest, credentialID := submitted.SignoffProof()
	assertion, ok := submitted.SignoffAssertion()
	if !ok {
		t.Fatal("verified assertion did not reach the server request")
	}
	grant := launch.ResumeGrant{CurrentDigest: "sha256:" + strings.Repeat("d", 64), Session: request.Name,
		ActionID: actionID, SignedDigest: signedDigest, CredentialID: credentialID,
		KeyFingerprint: submitted.SignoffKeyFingerprint(), Assertion: assertion, CreatedAt: now}
	record.State, record.Terminal, record.Result.Outcome = "complete", true, "created"
	if err := store.writeOwnerAction(record); err != nil {
		t.Fatal(err)
	}
	return store, grant, fixture
}

func TestResumeGrantVerifierChecksCompleteProof(t *testing.T) {
	store, grant, fixture := signedResumeGrantFixture(t, TeamRequestApprove)
	verifier := boardcontract.NewResumeGrantVerifier(store.BaseRoot, store.BaseRootID, signoffKeysOf(&fixture.key))
	ok, err := verifier.VerifyResumeGrant(grant, fixture.now)
	if !ok || err != nil {
		t.Fatalf("VerifyResumeGrant = %t, %v", ok, err)
	}
	for _, test := range []struct {
		name   string
		mutate func(*launch.ResumeGrant)
	}{
		{name: "missing board record", mutate: func(g *launch.ResumeGrant) { g.ActionID = "A-11234567-89abcdefabcd" }},
		{name: "wrong signed digest", mutate: func(g *launch.ResumeGrant) { g.SignedDigest = strings.Repeat("0", 64) }},
		{name: "wrong fingerprint", mutate: func(g *launch.ResumeGrant) { g.KeyFingerprint = strings.Repeat("0", 64) }},
		{name: "other team", mutate: func(g *launch.ResumeGrant) { g.Session = "beta" }},
		{name: "wrong challenge", mutate: func(g *launch.ResumeGrant) { g.Assertion.Nonce = strings.Repeat("0", 64) }},
		{name: "wrong assertion", mutate: func(g *launch.ResumeGrant) { g.Assertion.Signature = "AA" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			changed := grant
			test.mutate(&changed)
			ok, err := verifier.VerifyResumeGrant(changed, fixture.now)
			if ok || err != nil {
				t.Fatalf("VerifyResumeGrant = %t, %v", ok, err)
			}
		})
	}
	ok, err = boardcontract.NewResumeGrantVerifier(store.BaseRoot, store.BaseRootID, signoffKeysOf()).VerifyResumeGrant(grant, fixture.now)
	if ok || err != nil {
		t.Fatalf("revoked credential = %t, %v", ok, err)
	}
	seed := sha256.Sum256([]byte("replacement key"))
	private := ed25519.NewKeyFromSeed(seed[:])
	der, err := x509.MarshalPKIXPublicKey(private.Public())
	if err != nil {
		t.Fatal(err)
	}
	replacement := passkey.Key{CredentialID: fixture.key.CredentialID, SPKI: base64.RawURLEncoding.EncodeToString(der), Alg: -8, RPID: "localhost"}
	ok, err = boardcontract.NewResumeGrantVerifier(store.BaseRoot, store.BaseRootID, signoffKeysOf(&replacement)).VerifyResumeGrant(grant, fixture.now)
	if ok || err != nil {
		t.Fatalf("changed credential = %t, %v", ok, err)
	}
}

func TestResumeGrantVerifierAcceptsCheckAgain(t *testing.T) {
	store, grant, fixture := signedResumeGrantFixture(t, TeamRequestCheckAgain)
	ok, err := boardcontract.NewResumeGrantVerifier(store.BaseRoot, store.BaseRootID, signoffKeysOf(&fixture.key)).VerifyResumeGrant(grant, fixture.now)
	if !ok || err != nil {
		t.Fatalf("Check again proof = %t, %v", ok, err)
	}
}

func TestResumeGrantVerifierLimitsAgeByBoardRequestExpiry(t *testing.T) {
	store, grant, fixture := signedResumeGrantFixture(t, TeamRequestApprove)
	record, found, err := store.ReadOwnerAction(grant.ActionID)
	if err != nil || !found {
		t.Fatalf("ReadOwnerAction = %t, %v", found, err)
	}
	record.TeamRequest.ExpiresAt = grant.CreatedAt.Add(-8 * 24 * time.Hour)
	if err := store.writeOwnerAction(record); err != nil {
		t.Fatal(err)
	}
	ok, err := boardcontract.NewResumeGrantVerifier(store.BaseRoot, store.BaseRootID, signoffKeysOf(&fixture.key)).VerifyResumeGrant(grant, grant.CreatedAt.Add(time.Hour))
	if ok || err != nil {
		t.Fatalf("grant beyond board expiry window = %t, %v", ok, err)
	}
}

func TestResumeGrantVerifierRequiresCompletedBoardRecord(t *testing.T) {
	store, grant, fixture := signedResumeGrantFixture(t, TeamRequestApprove)
	record, found, err := store.ReadOwnerAction(grant.ActionID)
	if err != nil || !found {
		t.Fatalf("ReadOwnerAction = %t, %v", found, err)
	}
	record.Terminal = false
	if err := store.writeOwnerAction(record); err != nil {
		t.Fatal(err)
	}
	ok, err := boardcontract.NewResumeGrantVerifier(store.BaseRoot, store.BaseRootID, signoffKeysOf(&fixture.key)).VerifyResumeGrant(grant, fixture.now)
	if ok || err != nil {
		t.Fatalf("incomplete board record = %t, %v", ok, err)
	}
}
