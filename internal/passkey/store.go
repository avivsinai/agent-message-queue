package passkey

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// ErrNoKey reports that no board passkey is registered.
var ErrNoKey = errors.New("no passkey registered")

// ErrUnsupported reports that this platform has no OS-protected metadata store.
var ErrUnsupported = errors.New("passkey registration requires macOS Keychain")

// Metadata is the public credential state kept in the OS-protected store.
// Private keys never leave the authenticator.
type Metadata struct {
	Key          Key       `json:"key"`
	RegisteredAt time.Time `json:"registered_at"`
}

// Store persists passkey metadata. CI uses fakes; production uses Keychain.
type Store interface {
	Load(context.Context) (Metadata, error)
	Save(context.Context, Metadata) error
	Delete(context.Context) error
}

// KeychainStore returns the OS-protected metadata store for this platform.
func KeychainStore() Store { return platformStore() }

// Validate refuses incomplete or malformed public credential state.
func (m Metadata) Validate() error {
	if m.Key.CredentialID == "" || m.Key.RPID == "" || m.Key.Origin == "" || (m.Key.Alg != -7 && m.Key.Alg != -8) {
		return errors.New("passkey metadata is incomplete")
	}
	if m.RegisteredAt.IsZero() {
		return errors.New("passkey registration time is missing")
	}
	raw, err := b64.DecodeString(m.Key.SPKI)
	if err != nil || len(raw) == 0 {
		return errors.New("passkey SPKI is not base64url")
	}
	if _, err := x509.ParsePKIXPublicKey(raw); err != nil {
		return errors.New("passkey SPKI does not parse")
	}
	return nil
}

// Fingerprint is the SHA-256 digest of the registered SPKI DER.
func Fingerprint(key Key) (string, error) {
	raw, err := b64.DecodeString(key.SPKI)
	if err != nil || len(raw) == 0 {
		return "", errors.New("passkey SPKI is not base64url")
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// Status is the sanitized, non-secret passkey state shown by the CLI and board.
type Status struct {
	State        string `json:"state"`
	Fingerprint  string `json:"fingerprint,omitempty"`
	RegisteredAt string `json:"registered_at,omitempty"`
	Detail       string `json:"detail,omitempty"`
}

// ReadStatus maps every store failure to a fail-closed state without exposing
// Keychain paths or operating-system error text on a public board.
func ReadStatus(ctx context.Context, store Store) Status {
	m, err := store.Load(ctx)
	switch {
	case err == nil:
		fingerprint, ferr := Fingerprint(m.Key)
		if m.Validate() != nil || ferr != nil {
			return Status{State: "unavailable", Detail: "Passkey metadata is invalid; Allow and one-way answers are disabled."}
		}
		return Status{State: "ready", Fingerprint: fingerprint, RegisteredAt: m.RegisteredAt.UTC().Format(time.RFC3339)}
	case errors.Is(err, ErrNoKey):
		return Status{State: "unregistered", Detail: "No passkey is registered; Allow and one-way answers are disabled."}
	case errors.Is(err, ErrUnsupported):
		return Status{State: "unavailable", Detail: "Passkey requires macOS Keychain; Allow and one-way answers are disabled."}
	default:
		return Status{State: "unavailable", Detail: "Passkey metadata is unavailable; Allow and one-way answers are disabled."}
	}
}

func decodeMetadata(raw []byte) (Metadata, error) {
	var m Metadata
	if err := json.Unmarshal(raw, &m); err != nil {
		return Metadata{}, fmt.Errorf("passkey metadata does not decode: %w", err)
	}
	if err := m.Validate(); err != nil {
		return Metadata{}, err
	}
	return m, nil
}
