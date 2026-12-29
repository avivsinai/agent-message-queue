package passkey

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"time"
)

// ErrNoKey reports that no board passkey is registered.
var ErrNoKey = errors.New("no passkey registered")

// ErrUnsupported reports that this platform has no macOS Keychain metadata store.
var ErrUnsupported = errors.New("passkey registration requires macOS Keychain")

// Fixed error classes keep raw OS and decode text out of the CLI and logs.
var (
	ErrItemExists      = errors.New("keychain item exists")
	ErrKeychainRefused = errors.New("keychain refused")
	ErrDecodeFailed    = errors.New("passkey metadata decode failed")
)

// Metadata is the public credential state kept in macOS Keychain.
// Private keys never leave the authenticator.
type Metadata struct {
	Key          Key       `json:"key"`
	RegisteredAt time.Time `json:"registered_at"`
}

// Store persists passkey metadata. CI uses fakes; production uses Keychain.
type Store interface {
	Load(context.Context) (Metadata, error)
	Create(context.Context, Metadata) error
	Save(context.Context, Metadata) error
	Delete(context.Context) error
}

// KeychainStore returns the metadata store for one owner profile.
func KeychainStore(profileID string) Store { return platformStore(profileID) }

// NoKeyStep is the owner's next step for a one-way answer when the board has
// no passkey. A computer that cannot keep one never gets the register command.
func NoKeyStep() string { return noKeyStep(platformStore("")) }

func noKeyStep(store Store) string {
	if _, unsupported := store.(unsupportedStore); unsupported {
		return "this computer cannot keep one: answer in your terminal or on your phone"
	}
	return "if you have none, run `amq-board passkey register` in your terminal, then restart the board"
}

type unsupportedStore struct{}

func (unsupportedStore) Load(context.Context) (Metadata, error) { return Metadata{}, ErrUnsupported }
func (unsupportedStore) Create(context.Context, Metadata) error { return ErrUnsupported }
func (unsupportedStore) Save(context.Context, Metadata) error   { return ErrUnsupported }
func (unsupportedStore) Delete(context.Context) error           { return ErrUnsupported }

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

// DetailUnsupported is the unavailable detail of a computer without the
// macOS Keychain, so readers can tell it from unreadable metadata.
const DetailUnsupported = "Passkey requires macOS Keychain."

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
	status, _ := ReadStatusWithKey(ctx, store)
	return status
}

// ReadStatusWithKey returns the sanitized status and, only when ready, the
// registered public key for server-side assertion checks. It performs one read.
func ReadStatusWithKey(ctx context.Context, store Store) (Status, *Key) {
	m, err := store.Load(ctx)
	switch {
	case err == nil:
		fingerprint, ferr := Fingerprint(m.Key)
		if m.Validate() != nil || ferr != nil {
			return Status{State: "unavailable", Detail: "Passkey metadata is invalid."}, nil
		}
		key := m.Key
		return Status{State: "ready", Fingerprint: fingerprint, RegisteredAt: m.RegisteredAt.UTC().Format(time.RFC3339)}, &key
	case errors.Is(err, ErrNoKey):
		return Status{State: "unregistered", Detail: "No passkey is registered."}, nil
	case errors.Is(err, ErrUnsupported):
		return Status{State: "unavailable", Detail: DetailUnsupported}, nil
	default:
		return Status{State: "unavailable", Detail: "Passkey metadata is unavailable."}, nil
	}
}
