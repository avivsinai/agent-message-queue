// Package passkey verifies WebAuthn registrations and assertions for public
// keys trusted by local AMQ approval surfaces.
package passkey

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
)

var b64 = base64.RawURLEncoding

// Key is one passkey public key this machine trusts.
type Key struct {
	CredentialID   string `json:"credential_id"`
	SPKI           string `json:"spki"`
	Alg            int    `json:"alg"`
	RPID           string `json:"rp_id"`
	Origin         string `json:"origin"`
	BackupEligible bool   `json:"backup_eligible"`
}

const (
	webauthnFlagUP       = 0x01
	webauthnFlagUV       = 0x04
	webauthnFlagBE       = 0x08
	authenticatorDataMin = 37

	rsaMinBits = 2048
	rsaMaxBits = 8192
)

// COSE algorithm numbers of the accepted keys.
const (
	AlgES256 = -7
	AlgEdDSA = -8
	AlgRS256 = -257
)

// VerifyRegistration checks a WebAuthn registration
// (navigator.credentials.create): type webauthn.create, the challenge the
// page was given, the exact origin, the relying party, UP and UV, and an
// attested ES256 (P-256), Ed25519 or RS256 key. Attestation is "none".
func VerifyRegistration(challenge []byte, rpid, origin string, clientDataJSON, attestationObject []byte) (Key, error) {
	var cd struct {
		Type        string          `json:"type"`
		Challenge   string          `json:"challenge"`
		Origin      string          `json:"origin"`
		CrossOrigin bool            `json:"crossOrigin"`
		TopOrigin   json.RawMessage `json:"topOrigin"`
	}
	if err := json.Unmarshal(clientDataJSON, &cd); err != nil {
		return Key{}, errors.New("clientDataJSON does not decode")
	}
	switch {
	case cd.Type != "webauthn.create":
		return Key{}, errors.New("not a webauthn.create")
	case cd.Challenge != b64.EncodeToString(challenge):
		return Key{}, errors.New("the registration answers another challenge")
	case cd.Origin != origin || cd.CrossOrigin || len(cd.TopOrigin) != 0:
		return Key{}, errors.New("the registration did not come from this endpoint's page")
	}
	att, err := cborDecode(attestationObject)
	if err != nil {
		return Key{}, fmt.Errorf("attestationObject: %w", err)
	}
	m, ok := att.(map[any]any)
	if !ok {
		return Key{}, errors.New("attestationObject is not a map")
	}
	authData, ok := m["authData"].([]byte)
	rpHash := sha256.Sum256([]byte(rpid))
	if !ok || len(authData) < 55 || string(authData[:32]) != string(rpHash[:]) {
		return Key{}, fmt.Errorf("the key is not for the %s relying party", rpid)
	}
	flags := authData[32]
	if flags&webauthnFlagUP == 0 || flags&webauthnFlagUV == 0 || flags&0x40 == 0 {
		return Key{}, errors.New("the user was not verified, or no key was attested")
	}
	// authData: rpIdHash(32) flags(1) counter(4) aaguid(16) idLen(2) id cosePublicKey
	idLen := int(binary.BigEndian.Uint16(authData[53:55]))
	if len(authData) < 55+idLen+1 {
		return Key{}, errors.New("truncated attested credential data")
	}
	credID := authData[55 : 55+idLen]
	cose, err := cborDecode(authData[55+idLen:])
	if err != nil {
		return Key{}, fmt.Errorf("credential public key: %w", err)
	}
	spki, alg, err := coseToSPKI(cose)
	if err != nil {
		return Key{}, err
	}
	return Key{
		CredentialID: b64.EncodeToString(credID), SPKI: b64.EncodeToString(spki), Alg: alg,
		RPID: rpid, Origin: origin, BackupEligible: flags&webauthnFlagBE != 0,
	}, nil
}

// VerifyAssertion checks a WebAuthn assertion (WebAuthn Level 3 §7.2)
// whose challenge must be challenge, made on an origin originOK accepts.
// There is no counter check: synced passkeys report 0.
func VerifyAssertion(key Key, challenge []byte, originOK func(string) bool, authDataB64, clientDataB64, sigB64 string) error {
	authData, err1 := b64.DecodeString(authDataB64)
	clientData, err2 := b64.DecodeString(clientDataB64)
	sig, err3 := b64.DecodeString(sigB64)
	if err := errors.Join(err1, err2, err3); err != nil {
		return errors.New("the assertion is not base64url")
	}
	var cd struct {
		Type        string          `json:"type"`
		Challenge   string          `json:"challenge"`
		Origin      string          `json:"origin"`
		CrossOrigin bool            `json:"crossOrigin"`
		TopOrigin   json.RawMessage `json:"topOrigin"`
	}
	if err := json.Unmarshal(clientData, &cd); err != nil {
		return errors.New("clientDataJSON does not decode")
	}
	rpHash := sha256.Sum256([]byte(key.RPID))
	switch {
	case cd.Type != "webauthn.get":
		return errors.New("the assertion is not a webauthn.get")
	case cd.Challenge != b64.EncodeToString(challenge):
		return errors.New("the passkey signed other bytes")
	case !originOK(cd.Origin) || cd.CrossOrigin || len(cd.TopOrigin) != 0:
		return errors.New("the passkey was used on another origin")
	case len(authData) < authenticatorDataMin || !bytes.Equal(authData[:32], rpHash[:]):
		return errors.New("the assertion is for another relying party")
	}
	flags := authData[32]
	if flags&webauthnFlagUP == 0 || flags&webauthnFlagUV == 0 {
		return errors.New("the passkey did not verify the user")
	}
	if (flags&webauthnFlagBE != 0) != key.BackupEligible {
		return errors.New("the passkey's backup eligibility differs from enrollment")
	}
	clientSum := sha256.Sum256(clientData)
	signed := append(append([]byte{}, authData...), clientSum[:]...)
	pub, err := publicKey(key)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(signed)
	verified := false
	switch pub := pub.(type) {
	case *ecdsa.PublicKey:
		verified = ecdsa.VerifyASN1(pub, sum[:], sig)
	case ed25519.PublicKey:
		verified = ed25519.Verify(pub, signed, sig)
	case *rsa.PublicKey:
		verified = rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig) == nil
	}
	if !verified {
		return errors.New("the signature does not verify")
	}
	return nil
}

// publicKey parses a stored key and refuses one that does not match its
// algorithm.
func publicKey(key Key) (any, error) {
	spki, err := b64.DecodeString(key.SPKI)
	if err != nil {
		return nil, errors.New("the stored key is not base64url")
	}
	pub, err := x509.ParsePKIXPublicKey(spki)
	if err != nil {
		return nil, errors.New("the stored key does not parse")
	}
	matches := false
	switch key.Alg {
	case AlgES256:
		ec, ok := pub.(*ecdsa.PublicKey)
		matches = ok && ec.Curve == elliptic.P256()
	case AlgEdDSA:
		_, matches = pub.(ed25519.PublicKey)
	case AlgRS256:
		rsaKey, ok := pub.(*rsa.PublicKey)
		matches = ok && rsaSizeOK(rsaKey)
	default:
		return nil, fmt.Errorf("algorithm %d is not accepted", key.Alg)
	}
	if !matches {
		return nil, errors.New("the stored key does not match its algorithm")
	}
	return pub, nil
}

func rsaSizeOK(key *rsa.PublicKey) bool {
	return key.N.BitLen() >= rsaMinBits && key.N.BitLen() <= rsaMaxBits
}

// coseToSPKI converts a COSE_Key (EC2 P-256 / ES256, OKP Ed25519, or RSA /
// RS256) to SPKI DER.
func coseToSPKI(v any) ([]byte, int, error) {
	m, ok := v.(map[any]any)
	if !ok {
		return nil, 0, errors.New("the credential public key is not a COSE map")
	}
	switch kty, alg := m[int64(1)], m[int64(3)]; {
	case kty == int64(2) && alg == int64(AlgES256) && m[int64(-1)] == int64(1):
		x, okx := m[int64(-2)].([]byte)
		y, oky := m[int64(-3)].([]byte)
		if !okx || !oky || len(x) != 32 || len(y) != 32 {
			return nil, 0, errors.New("malformed P-256 key")
		}
		pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), append(append([]byte{4}, x...), y...))
		if err != nil {
			return nil, 0, errors.New("the P-256 point is not on the curve")
		}
		der, err := x509.MarshalPKIXPublicKey(pub)
		return der, AlgES256, err
	case kty == int64(1) && alg == int64(AlgEdDSA) && m[int64(-1)] == int64(6):
		x, okx := m[int64(-2)].([]byte)
		if !okx || len(x) != ed25519.PublicKeySize {
			return nil, 0, errors.New("malformed Ed25519 key")
		}
		der, err := x509.MarshalPKIXPublicKey(ed25519.PublicKey(x))
		return der, AlgEdDSA, err
	case kty == int64(3) && alg == int64(AlgRS256):
		n, okn := m[int64(-1)].([]byte)
		e, oke := m[int64(-2)].([]byte)
		if !okn || !oke || len(e) == 0 || len(e) > 3 {
			return nil, 0, errors.New("malformed RSA key")
		}
		pub := &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
		if !rsaSizeOK(pub) {
			return nil, 0, fmt.Errorf("the RSA key has %d bits; %d to %d are accepted", pub.N.BitLen(), rsaMinBits, rsaMaxBits)
		}
		if pub.N.Bit(0) == 0 || pub.E < 3 || pub.E%2 == 0 {
			return nil, 0, errors.New("malformed RSA key")
		}
		der, err := x509.MarshalPKIXPublicKey(pub)
		return der, AlgRS256, err
	}
	return nil, 0, errors.New("the passkey uses an algorithm other than ES256, Ed25519 or RS256")
}
