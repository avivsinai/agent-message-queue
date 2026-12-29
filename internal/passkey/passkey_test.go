package passkey

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"strings"
	"testing"
	"time"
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

type statusMetadataStore struct {
	metadata Metadata
	loads    int
}

func (s *statusMetadataStore) Load(context.Context) (Metadata, error) {
	s.loads++
	return s.metadata, nil
}
func (*statusMetadataStore) Create(context.Context, Metadata) error { return nil }
func (*statusMetadataStore) Save(context.Context, Metadata) error   { return nil }
func (*statusMetadataStore) Delete(context.Context) error           { return nil }

func TestReadStatusWithKeyReadsOnce(t *testing.T) {
	challenge := []byte("status challenge")
	clientData, attestation := registrationVector(challenge, "localhost", "http://localhost:51234", webauthnFlagUP|webauthnFlagUV|0x40)
	key, err := VerifyRegistration(challenge, "localhost", "http://localhost:51234", clientData, attestation)
	if err != nil {
		t.Fatal(err)
	}
	store := &statusMetadataStore{metadata: Metadata{Key: key, RegisteredAt: time.Unix(1, 0).UTC()}}
	status, publicKey := ReadStatusWithKey(t.Context(), store)
	if store.loads != 1 || status.State != "ready" || publicKey == nil || *publicKey != key {
		t.Fatalf("loads=%d status=%+v key=%+v", store.loads, status, publicKey)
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

// Review finding: on Linux the refusal sent the owner to a command that can
// only succeed with a macOS Keychain.
func TestNoKeyStepNamesRegistrationOnlyWhereItWorks(t *testing.T) {
	if step := noKeyStep(unsupportedStore{}); strings.Contains(step, "register") || !strings.Contains(step, "terminal") {
		t.Fatalf("step without a key store = %q", step)
	}
	if step := noKeyStep(&statusMetadataStore{}); !strings.Contains(step, "`amq-board passkey register` in your terminal") {
		t.Fatalf("step with a key store = %q", step)
	}
}
