package launch

import (
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"time"
)

const (
	resumeGrantVersion   = 1
	ResumeGrantLifetime  = 7 * 24 * time.Hour
	resumeGrantFilename  = "resume-grant.json"
	resumeGrantFileLimit = 256 << 10
)

// SavedAssertion is the public WebAuthn evidence of one owner approval.
// It contains no authenticator private key or launch trust token.
type SavedAssertion struct {
	Option        string `json:"option"`
	Challenge     string `json:"challenge"`
	Nonce         string `json:"nonce"`
	Origin        string `json:"origin"`
	ClientData    string `json:"client_data"`
	Authenticator string `json:"authenticator"`
	Signature     string `json:"signature"`
}

// ResumeGrant binds one exact declaration digest to one board approval.
type ResumeGrant struct {
	Version         int            `json:"version"`
	CurrentDigest   string         `json:"current_digest"`
	Session         string         `json:"session"`
	ProjectIdentity string         `json:"project_identity"`
	ActionID        string         `json:"action_id"`
	SignedDigest    string         `json:"signed_digest"`
	CredentialID    string         `json:"credential_id"`
	KeyFingerprint  string         `json:"key_fingerprint"`
	Assertion       SavedAssertion `json:"assertion"`
	CreatedAt       time.Time      `json:"created_at"`
}

// ResumeGrantVerifier checks the board record and passkey evidence without
// giving the launch package a dependency on the board package.
type ResumeGrantVerifier interface {
	VerifyResumeGrant(ResumeGrant, time.Time) (bool, error)
}

// ReplaceResumeGrant atomically replaces the prior approval for this session.
func (store *TrustStore) ReplaceResumeGrant(grant ResumeGrant) error {
	if store == nil {
		return fmt.Errorf("missing trust store")
	}
	grant.Version = resumeGrantVersion
	grant.ProjectIdentity = store.projectIdentity
	grant.CreatedAt = grant.CreatedAt.UTC()
	if err := validateResumeGrant(grant); err != nil {
		return err
	}
	return store.writeStateJSON(resumeGrantFilename, grant)
}

// AuthorizeResumeGrant accepts an exact, unexpired grant with independently
// verified board and passkey proof. It never changes trust or grant state.
func (store *TrustStore) AuthorizeResumeGrant(currentDigest, session string, now time.Time, verifier ResumeGrantVerifier) (bool, string, error) {
	if store == nil {
		return false, "could not be read", fmt.Errorf("missing trust store")
	}
	raw, err := store.readStateFile(store.dir, resumeGrantFilename)
	if errors.Is(err, os.ErrNotExist) {
		return false, "", nil
	}
	if err != nil {
		return false, "could not be read", err
	}
	var grant ResumeGrant
	if err := decodeStrict(raw, &grant); err != nil {
		return false, "could not be read", fmt.Errorf("decode resume grant: %w", err)
	}
	if err := validateResumeGrant(grant); err != nil {
		return false, "could not be read", err
	}
	if subtle.ConstantTimeCompare([]byte(grant.CurrentDigest), []byte(currentDigest)) != 1 {
		return false, "digest does not match", nil
	}
	if grant.Session != session {
		return false, "session does not match", nil
	}
	if grant.ProjectIdentity != store.projectIdentity {
		return false, "project identity does not match", nil
	}
	if now.Before(grant.CreatedAt) {
		return false, "creation time is in the future", nil
	}
	if !now.Before(grant.CreatedAt.Add(ResumeGrantLifetime)) {
		return false, "approval is at least 7 days old", nil
	}
	if verifier == nil {
		return false, "verification is unavailable", nil
	}
	verified, err := verifier.VerifyResumeGrant(grant, now)
	if err != nil {
		return false, "proof could not be checked", err
	}
	if !verified {
		return false, "board approval proof does not match", nil
	}
	log.Printf("launch: resume grant accepted action_id=%s", grant.ActionID)
	return true, "", nil
}

func validateResumeGrant(grant ResumeGrant) error {
	if grant.Version != resumeGrantVersion {
		return fmt.Errorf("unsupported resume grant version %d", grant.Version)
	}
	if !validDigest(grant.CurrentDigest) || !validResumeHex(grant.SignedDigest) || !validResumeHex(grant.KeyFingerprint) || !validResumeHex(grant.Assertion.Nonce) {
		return fmt.Errorf("resume grant has an invalid digest, fingerprint, or nonce")
	}
	if !canonicalSessionPattern.MatchString(grant.Session) || strings.HasPrefix(grant.Session, "-") {
		return fmt.Errorf("resume grant has an invalid session")
	}
	if strings.TrimSpace(grant.ProjectIdentity) == "" || strings.TrimSpace(grant.ActionID) == "" || strings.TrimSpace(grant.CredentialID) == "" || grant.CreatedAt.IsZero() {
		return fmt.Errorf("resume grant is incomplete")
	}
	for name, value := range map[string]string{
		"option": grant.Assertion.Option, "challenge": grant.Assertion.Challenge, "origin": grant.Assertion.Origin, "client data": grant.Assertion.ClientData,
		"authenticator": grant.Assertion.Authenticator, "signature": grant.Assertion.Signature,
	} {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("resume grant assertion has no %s", name)
		}
	}
	return nil
}

func validResumeHex(value string) bool {
	if len(value) != 64 || value != strings.ToLower(value) {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}
