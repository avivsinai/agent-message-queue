package passkey

import (
	"encoding/hex"
	"errors"
	"strings"
)

// BoardSignoff is proof of one verified board assertion. Its fields are
// private so callers cannot construct approval evidence without verification.
type BoardSignoff struct {
	requestID      string
	toolCallID     string
	receipt        string
	signedDigest   string
	toolDigest     string
	credentialID   string
	ownerKeyDigest string
}

// Request returns the gate request and tool call this assertion approves.
func (p BoardSignoff) Request() (requestID, toolCallID string) { return p.requestID, p.toolCallID }

// Values returns the public identifiers bound to this verified assertion.
func (p BoardSignoff) Values() (receipt, signedDigest, toolDigest, credentialID, ownerKeyDigest string) {
	return p.receipt, p.signedDigest, p.toolDigest, p.credentialID, p.ownerKeyDigest
}

// VerifyBoardSignoff verifies an assertion before returning its public action
// and registered-key bindings. The caller supplies the pinned key and exact
// challenge; no metadata store is read here.
func VerifyBoardSignoff(key Key, challenge []byte, originOK func(string) bool, authDataB64, clientDataB64, sigB64 string, requestID, toolCallID, receipt, signedDigest, toolDigest string) (BoardSignoff, error) {
	if err := VerifyAssertion(key, challenge, originOK, authDataB64, clientDataB64, sigB64); err != nil {
		return BoardSignoff{}, err
	}
	ownerKeyDigest, err := Fingerprint(key)
	if err != nil {
		return BoardSignoff{}, err
	}
	if requestID == "" || toolCallID == "" || receipt == "" || !validSignoffDigest(signedDigest) || !validSignoffDigest(toolDigest) || key.CredentialID == "" {
		return BoardSignoff{}, errors.New("board signoff binding is incomplete")
	}
	return BoardSignoff{requestID: requestID, toolCallID: toolCallID, receipt: receipt, signedDigest: signedDigest, toolDigest: toolDigest,
		credentialID: key.CredentialID, ownerKeyDigest: ownerKeyDigest}, nil
}

func validSignoffDigest(value string) bool {
	if len(value) != 64 || value != strings.ToLower(value) {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}
