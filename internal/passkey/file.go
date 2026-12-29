package passkey

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/jsonkeys"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/ownedfile"
)

const (
	keyFileName   = "passkeys.json"
	keyLockName   = "passkeys.lock"
	keyFileSchema = 1
	keyFileMax    = 256 << 10
	keyNameMax    = 40
)

var (
	// ErrNameInUse reports that a registered key already has the name.
	ErrNameInUse = errors.New("the passkey name is in use")
	// ErrNoSuchKey reports that no registered key has the name.
	ErrNoSuchKey = errors.New("no passkey has this name")
)

// Registered is one registered owner passkey. It holds public data only: the
// private key never leaves the authenticator.
type Registered struct {
	Name         string `json:"name"`
	Host         string `json:"host"`
	CredentialID string `json:"credential_id"`
	PublicKey    string `json:"public_key"`
	Algorithm    int    `json:"algorithm"`
	// BackupEligible is fixed when the authenticator creates the key, and
	// every signature must repeat it.
	BackupEligible bool      `json:"backup_eligible"`
	Created        time.Time `json:"created"`
}

// Register names a verified key for the host whose page created it.
func Register(name string, key Key, created time.Time) Registered {
	return Registered{Name: name, Host: key.RPID, CredentialID: key.CredentialID, PublicKey: key.SPKI,
		Algorithm: key.Alg, BackupEligible: key.BackupEligible, Created: created.UTC().Truncate(time.Second)}
}

// Key returns the verification key. It carries no origin: a board accepts
// only the exact address of its own listener.
func (r Registered) Key() Key {
	return Key{CredentialID: r.CredentialID, SPKI: r.PublicKey, Alg: r.Algorithm, RPID: r.Host, BackupEligible: r.BackupEligible}
}

// ShortFingerprint names the public key in a list or a log line.
func (r Registered) ShortFingerprint() string {
	fingerprint, err := Fingerprint(r.Key())
	if err != nil {
		return ""
	}
	return fingerprint[:16]
}

func (r Registered) validate() error {
	if err := ValidateName(r.Name); err != nil {
		return err
	}
	if r.Host == "" || r.Created.IsZero() {
		return fmt.Errorf("passkey %q has no host or no creation time", r.Name)
	}
	if id, err := b64.DecodeString(r.CredentialID); err != nil || len(id) == 0 {
		return fmt.Errorf("passkey %q has no valid credential ID", r.Name)
	}
	if _, err := publicKey(r.Key()); err != nil {
		return fmt.Errorf("passkey %q: %w", r.Name, err)
	}
	return nil
}

// ValidateName accepts a short name that prints safely and types easily.
func ValidateName(name string) error {
	for _, char := range name {
		if !unicode.IsLetter(char) && !unicode.IsDigit(char) && !strings.ContainsRune(" ._-", char) {
			return fmt.Errorf("passkey name %q: use letters, digits, spaces, dots, dashes and underscores", name)
		}
	}
	if name == "" || strings.TrimSpace(name) != name || strings.HasPrefix(name, "-") || len(name) > keyNameMax {
		return fmt.Errorf("passkey name %q: use 1 to %d bytes, with no space at the ends and no dash at the start", name, keyNameMax)
	}
	return nil
}

// File is the key file of one computer account. Every board and every project
// of the account reads the same file.
type File struct{ dir string }

// OwnerFile is ~/.amq/passkeys.json.
func OwnerFile() (File, error) {
	dir, err := amqhome.Dir()
	return File{dir: dir}, err
}

// Path returns the path of the key file.
func (f File) Path() string { return filepath.Join(f.dir, keyFileName) }

type keyFileDocument struct {
	Schema int          `json:"schema"`
	Keys   []Registered `json:"keys"`
}

// Keys returns the registered keys. A missing file holds no keys. A damaged
// file, a symlink, a foreign owner or an open mode is an error with the path:
// it never reads as "no key".
func (f File) Keys() ([]Registered, error) {
	raw, err := f.read()
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("passkey file %s: %w", f.Path(), err)
	}
	keys, err := decodeKeys(raw)
	if err != nil {
		return nil, fmt.Errorf("passkey file %s: %w", f.Path(), err)
	}
	return keys, nil
}

// HostKeys returns the registered keys of one page host.
func (f File) HostKeys(host string) ([]Registered, error) {
	keys, err := f.Keys()
	return slices.DeleteFunc(keys, func(key Registered) bool { return key.Host != host }), err
}

func (f File) read() ([]byte, error) {
	info, err := os.Lstat(f.dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a plain directory", f.dir)
	}
	if err := ownerOnly("directory", f.dir, info); err != nil {
		return nil, err
	}
	identity, err := fsq.SnapshotDeliveryRoot(f.dir)
	if err != nil {
		return nil, err
	}
	root, err := fsq.OpenDeliveryRoot(f.dir, identity)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	file, info, err := root.OpenRegularNoFollow(keyFileName)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	if err := ownerOnly("file", f.Path(), info); err != nil {
		return nil, err
	}
	// Windows has no mode bits.
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		return nil, fmt.Errorf("mode is %04o, want 0600", info.Mode().Perm())
	}
	raw, err := io.ReadAll(io.LimitReader(file, keyFileMax+1))
	if err == nil && len(raw) > keyFileMax {
		err = fmt.Errorf("the file is over %d bytes", keyFileMax)
	}
	return raw, err
}

func ownerOnly(label, path string, info os.FileInfo) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	return ownedfile.ValidatePathOwnership(label, path, info)
}

func decodeKeys(raw []byte) ([]Registered, error) {
	policy := jsonkeys.JSONKeyPolicy{Path: "$", FoldKey: strings.ToLower}
	if err := jsonkeys.WalkJSONKeys(json.NewDecoder(bytes.NewReader(raw)), policy); err != nil {
		return nil, fmt.Errorf("the file is damaged: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var document keyFileDocument
	if err := decoder.Decode(&document); err != nil {
		return nil, fmt.Errorf("the file is damaged: %w", err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("the file is damaged: data after the document")
	}
	if document.Schema != keyFileSchema {
		return nil, fmt.Errorf("schema %d is not %d", document.Schema, keyFileSchema)
	}
	return document.Keys, validateKeys(document.Keys)
}

func validateKeys(keys []Registered) error {
	names, ids := map[string]bool{}, map[[2]string]bool{}
	for _, key := range keys {
		if err := key.validate(); err != nil {
			return err
		}
		name, id := strings.ToLower(key.Name), [2]string{key.Host, key.CredentialID}
		if names[name] || ids[id] {
			return fmt.Errorf("passkey %q is in the file twice", key.Name)
		}
		names[name], ids[id] = true, true
	}
	return nil
}

// Add registers a key. Its name must be free.
func (f File) Add(key Registered) error {
	return f.change(func(keys []Registered) ([]Registered, error) {
		if err := NameFree(keys, key.Name); err != nil {
			return nil, err
		}
		return append(keys, key), nil
	})
}

// Remove forgets the key with this name and returns it.
func (f File) Remove(name string) (Registered, error) {
	var removed Registered
	err := f.change(func(keys []Registered) ([]Registered, error) {
		index := slices.IndexFunc(keys, func(key Registered) bool { return strings.EqualFold(key.Name, name) })
		if index < 0 {
			return nil, fmt.Errorf("%w: %q", ErrNoSuchKey, name)
		}
		removed = keys[index]
		return slices.Delete(keys, index, index+1), nil
	})
	return removed, err
}

// NameFree refuses a name that differs from a registered one at most by case.
func NameFree(keys []Registered, name string) error {
	if slices.ContainsFunc(keys, func(key Registered) bool { return strings.EqualFold(key.Name, name) }) {
		return fmt.Errorf("%w: %q", ErrNameInUse, name)
	}
	return nil
}

// change reads the file again, applies edit and replaces the file, all under
// the one write lock of the account.
func (f File) change(edit func([]Registered) ([]Registered, error)) error {
	if _, err := amqhome.EnsureDir(); err != nil {
		return err
	}
	return lock.WithExclusiveFileLock(filepath.Join(f.dir, keyLockName), func() error {
		keys, err := f.Keys()
		if err != nil {
			return err
		}
		if keys, err = edit(keys); err != nil {
			return err
		}
		if err := validateKeys(keys); err != nil {
			return err
		}
		if keys == nil {
			keys = []Registered{}
		}
		raw, err := json.MarshalIndent(keyFileDocument{Schema: keyFileSchema, Keys: keys}, "", "  ")
		if err != nil {
			return err
		}
		if len(raw) >= keyFileMax {
			return errors.New("the passkey file is full; remove a passkey first")
		}
		_, err = fsq.WriteStateFile(f.dir, keyFileName, append(raw, '\n'), 0o600)
		return err
	})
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

// Status is the passkey state of one host.
type Status struct {
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
	// Proxy is the state for the private HTTPS address of the board, and
	// empty when the board has none.
	Proxy string `json:"proxy,omitempty"`
}

// StatusOf maps the read result of the keys of one host to its state. The board
// publishes it, so it names no key, no path and no operating-system error text.
func StatusOf(keys []Registered, err error) Status {
	switch {
	case err != nil:
		return Status{State: "unavailable", Detail: "The passkey file could not be read."}
	case len(keys) == 0:
		return Status{State: "unregistered", Detail: "No passkey is registered."}
	}
	return Status{State: "ready"}
}
