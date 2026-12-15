package passkey

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"testing"
)

func registrationVector(challenge []byte, rpid, origin string, flags byte) (clientData, attestation []byte) {
	seed := sha256.Sum256([]byte("internal/passkey registration test"))
	priv := ed25519.NewKeyFromSeed(seed[:])
	credID := []byte("credential-1")
	clientData = []byte(`{"type":"webauthn.create","challenge":"` + b64.EncodeToString(challenge) + `","origin":"` + origin + `","crossOrigin":false}`)
	rp := sha256.Sum256([]byte(rpid))
	auth := append(rp[:], flags)
	auth = binary.BigEndian.AppendUint32(auth, 0)
	auth = append(auth, make([]byte, 16)...)
	auth = binary.BigEndian.AppendUint16(auth, uint16(len(credID)))
	auth = append(auth, credID...)
	cose := []byte{0xa4, 0x01, 0x01, 0x03, 0x27, 0x20, 0x06, 0x21, 0x58, 0x20}
	auth = append(auth, append(cose, priv.Public().(ed25519.PublicKey)...)...)
	att := []byte{0xa3, 0x63, 'f', 'm', 't', 0x64, 'n', 'o', 'n', 'e', 0x67, 'a', 't', 't', 'S', 't', 'm', 't', 0xa0,
		0x68, 'a', 'u', 't', 'h', 'D', 'a', 't', 'a', 0x59}
	att = binary.BigEndian.AppendUint16(att, uint16(len(auth)))
	return clientData, append(att, auth...)
}

func TestFingerprintLiteral(t *testing.T) {
	cd, att := registrationVector([]byte("registration challenge"), "localhost", "http://localhost:51234", webauthnFlagUP|webauthnFlagUV|0x40)
	key, err := VerifyRegistration([]byte("registration challenge"), "localhost", "http://localhost:51234", cd, att)
	if err != nil {
		t.Fatal(err)
	}
	fingerprint, err := Fingerprint(key)
	if err != nil || fingerprint != "39e884196a380e511feed293a1ce9fb9b1ece16d27410d251789acb90e82bb5e" {
		t.Fatalf("Fingerprint = %q, %v", fingerprint, err)
	}
}

func TestUnsupportedStoreRefusesAllOperations(t *testing.T) {
	store := unsupportedStore{}
	if _, err := store.Load(t.Context()); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Load error = %v", err)
	}
	if err := store.Create(t.Context(), Metadata{}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Create error = %v", err)
	}
	if err := store.Save(t.Context(), Metadata{}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Save error = %v", err)
	}
	if err := store.Delete(t.Context()); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Delete error = %v", err)
	}
}
