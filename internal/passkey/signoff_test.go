package passkey

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"testing"
)

func signoffTestAssertion(t *testing.T, key Key, private ed25519.PrivateKey, challenge []byte, origin string) (authData, clientData, signature string) {
	t.Helper()
	client := []byte(`{"type":"webauthn.get","challenge":"` + b64.EncodeToString(challenge) + `","origin":"` + origin + `","crossOrigin":false}`)
	rp := sha256.Sum256([]byte(key.RPID))
	auth := append(rp[:], webauthnFlagUP|webauthnFlagUV)
	auth = binary.BigEndian.AppendUint32(auth, 0)
	clientSum := sha256.Sum256(client)
	signed := append(append([]byte(nil), auth...), clientSum[:]...)
	return b64.EncodeToString(auth), b64.EncodeToString(client), b64.EncodeToString(ed25519.Sign(private, signed))
}

func TestVerifyBoardSignoffRequiresVerifiedAssertion(t *testing.T) {
	seed := sha256.Sum256([]byte("board signoff test"))
	private := ed25519.NewKeyFromSeed(seed[:])
	der, err := x509.MarshalPKIXPublicKey(private.Public())
	if err != nil {
		t.Fatal(err)
	}
	key := Key{CredentialID: "credential-one", SPKI: b64.EncodeToString(der), Alg: -8, RPID: "localhost", Origin: "http://localhost:1234"}
	challenge := []byte("exact action challenge")
	authData, clientData, signature := signoffTestAssertion(t, key, private, challenge, key.Origin)
	signedDigest := "1111111111111111111111111111111111111111111111111111111111111111"
	toolDigest := "2222222222222222222222222222222222222222222222222222222222222222"
	originOK := func(origin string) bool { return origin == key.Origin }
	proof, err := VerifyBoardSignoff(key, challenge, originOK, authData, clientData, signature, "request-one", "call-one", "receipt-one", signedDigest, toolDigest)
	if err != nil {
		t.Fatal(err)
	}
	boundRequest, boundCall := proof.Request()
	if boundRequest != "request-one" || boundCall != "call-one" {
		t.Fatalf("proof request = %q %q", boundRequest, boundCall)
	}
	receipt, signed, tool, credential, owner := proof.Values()
	ownerWant := "d87d13e354d737e65ce2a2198239ee4e349ed850696305c186bc8bee4f35cfa8"
	if receipt != "receipt-one" || signed != signedDigest || tool != toolDigest || credential != key.CredentialID || owner != ownerWant {
		t.Fatalf("proof values = %q %q %q %q %q", receipt, signed, tool, credential, owner)
	}
	badSignature := signature[:len(signature)-2] + "AA"
	invalid, err := VerifyBoardSignoff(key, challenge, originOK, authData, clientData, badSignature, "request-one", "call-one", "receipt-one", signedDigest, toolDigest)
	if err == nil {
		t.Fatal("invalid assertion succeeded")
	}
	if receipt, signed, tool, credential, owner := invalid.Values(); receipt != "" || signed != "" || tool != "" || credential != "" || owner != "" {
		t.Fatal("invalid assertion returned proof values")
	}
	if receipt, signed, tool, credential, owner := (BoardSignoff{}).Values(); receipt != "" || signed != "" || tool != "" || credential != "" || owner != "" {
		t.Fatal("zero proof has values")
	}
}
