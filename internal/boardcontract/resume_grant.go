package boardcontract

import (
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/passkey"
)

const ownerActionRecordLimit = 16 << 10

// SignoffKeys reads the registered passkeys of one page host.
type SignoffKeys func(host string) ([]passkey.Registered, error)

type resumeGrantVerifier struct {
	baseRoot, baseRootID string
	keys                 SignoffKeys
}

// NewResumeGrantVerifier builds the launch-facing verifier from board state
// and a live registered-key reader.
func NewResumeGrantVerifier(baseRoot, baseRootID string, keys SignoffKeys) launch.ResumeGrantVerifier {
	return resumeGrantVerifier{baseRoot: baseRoot, baseRootID: baseRootID, keys: keys}
}

type resumeOwnerAction struct {
	Version     int    `json:"version"`
	ActionID    string `json:"action_id"`
	Fingerprint string `json:"fingerprint"`
	State       string `json:"state"`
	Result      struct {
		Outcome string `json:"outcome"`
	} `json:"result"`
	Terminal    bool `json:"terminal"`
	TeamRequest *struct {
		Request    json.RawMessage `json:"request"`
		PlanDigest string          `json:"plan_digest"`
		ExpiresAt  time.Time       `json:"expires_at"`
	} `json:"team_request"`
}

func (v resumeGrantVerifier) VerifyResumeGrant(grant launch.ResumeGrant, now time.Time) (bool, error) {
	if !ValidOwnerActionID(grant.ActionID) || v.baseRootID == "" {
		return false, nil
	}
	path := filepath.Join(v.baseRoot, "extensions", "board", "owner-actions", grant.ActionID+".json")
	raw, err := fsq.ReadRegularNoFollowBounded(path, ownerActionRecordLimit)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var record resumeOwnerAction
	if err := json.Unmarshal(raw, &record); err != nil {
		return false, err
	}
	outcome := record.Result.Outcome
	if (outcome == "" || outcome == "done") && record.State == "complete" {
		outcome = "created"
	}
	if !record.Terminal || record.State != "complete" || outcome != "created" || record.TeamRequest == nil ||
		record.Version != 1 || record.ActionID != grant.ActionID || !ValidSHA256Digest(record.TeamRequest.PlanDigest) ||
		record.TeamRequest.ExpiresAt.IsZero() || !now.Before(record.TeamRequest.ExpiresAt.Add(launch.ResumeGrantLifetime)) {
		return false, nil
	}
	if len(record.Fingerprint) != 64 {
		return false, nil
	}
	if _, err := hex.DecodeString(record.Fingerprint); err != nil {
		return false, nil
	}
	var request struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(record.TeamRequest.Request, &request); err != nil || request.Name != grant.Session {
		return false, nil
	}
	canonical, err := json.Marshal(struct {
		Version    string
		ActionID   string
		Decision   string
		Request    json.RawMessage
		PlanDigest string
	}{"amq-team-request-signoff-v1", grant.ActionID, "Approve", record.TeamRequest.Request, record.TeamRequest.PlanDigest})
	if err != nil {
		return false, err
	}
	signedDigest := SignoffRootDigest(v.baseRootID, canonical)
	if subtle.ConstantTimeCompare([]byte(signedDigest), []byte(grant.SignedDigest)) != 1 {
		return false, nil
	}
	option, origin := grant.Assertion.Option, grant.Assertion.Origin
	host := SignoffHost(origin)
	if option != "Approve" && option != "Check again" || host == "" || v.keys == nil {
		return false, nil
	}
	keys, err := v.keys(host)
	if err != nil {
		return false, fmt.Errorf("read resume approval passkeys: %w", err)
	}
	for _, registered := range keys {
		if registered.CredentialID != grant.CredentialID || registered.Host != host {
			continue
		}
		fingerprint, err := passkey.Fingerprint(registered.Key())
		if err != nil {
			return false, err
		}
		if subtle.ConstantTimeCompare([]byte(fingerprint), []byte(grant.KeyFingerprint)) != 1 {
			return false, nil
		}
		challenge := SignoffChallenge(grant.ActionID, option, grant.SignedDigest, grant.Assertion.Nonce)
		savedChallenge, err := base64.RawURLEncoding.DecodeString(grant.Assertion.Challenge)
		if err != nil || subtle.ConstantTimeCompare(challenge, savedChallenge) != 1 {
			return false, nil
		}
		if err := passkey.VerifyAssertion(registered.Key(), challenge, func(signed string) bool { return signed == origin },
			grant.Assertion.Authenticator, grant.Assertion.ClientData, grant.Assertion.Signature); err != nil {
			return false, nil
		}
		return true, nil
	}
	return false, nil
}
