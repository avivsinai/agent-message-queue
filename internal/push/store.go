// Package push sends empty Web Push signals for new owner requests.
package push

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/ownedfile"
)

const (
	maxSubscriptions = 20
	maxStateBytes    = 4 << 20
)

type state struct {
	RootID, Origin, Board, Secret string
	Key                           []byte
	Subscriptions                 []string
	Pending                       map[string]string // opener ID to session holding a copy
}

// Store binds a subscription set to one queue and pair of private origins.
// Only serve writes it, under a lifetime lock. Other commands read snapshots.
type Store struct {
	dir  string
	key  *ecdsa.PrivateKey
	mu   sync.Mutex
	data state
}

func privateDir() (string, error) {
	home, err := amqhome.EnsureDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, "push")
	if err = os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return "", errors.New("push needs a private directory (0700)")
	}
	return dir, ownedfile.ValidatePathOwnership("push", dir, info)
}

func validOrigin(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && raw == "https://"+u.Host && strings.ToLower(raw) == raw && !strings.HasSuffix(raw, ":")
}

// Load reads an existing subscription set without changing it.
func Load() (*Store, error) {
	dir, err := privateDir()
	if err != nil {
		return nil, err
	}
	return load(dir)
}

func load(dir string) (*Store, error) {
	raw, err := privateRead(dir, "state.json", maxStateBytes)
	if err != nil {
		return nil, err
	}
	s := &Store{dir: dir}
	d := &s.data
	if json.Unmarshal(raw, d) != nil || !validOrigin(d.Origin) || !validOrigin(d.Board) || d.RootID == "" || len(d.Secret) < 26 || strings.ContainsAny(d.Secret, "/?#") || len(d.Subscriptions) > maxSubscriptions {
		return nil, errors.New("invalid push state")
	}
	s.key, err = x509.ParseECPrivateKey(d.Key)
	if err != nil || s.key.Curve != elliptic.P256() {
		return nil, errors.New("invalid push key")
	}
	return s, nil
}

func open(dir, id, origin, board string) (*Store, error) {
	s, err := load(dir)
	if errors.Is(err, os.ErrNotExist) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, err
		}
		raw, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			return nil, err
		}
		s = &Store{dir: dir, key: key}
		return s, s.commit(state{RootID: id, Origin: origin, Board: board, Key: raw, Secret: rand.Text()})
	}
	if err != nil {
		return nil, err
	}
	if s.data.Origin != origin || s.data.Board != board || !fsq.SamePersistedTreeIdentity(s.data.RootID, id) {
		return nil, errors.New("push state belongs to a different queue or origin")
	}
	return s, nil
}

// commit publishes a change only after its atomic write succeeds. Caller holds mu.
func (s *Store) commit(next state) error {
	raw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if len(raw) > maxStateBytes {
		return errors.New("push state too large")
	}
	if _, err = fsq.WriteStateFile(s.dir, "state.json", raw, 0600); err == nil {
		s.data = next
	}
	return err
}

func (s *Store) snapshot() state {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data
}

func (s *Store) subscribe(endpoint string, add bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.data
	i := slices.Index(next.Subscriptions, endpoint)
	if add == (i >= 0) {
		return nil
	}
	subs := slices.Clone(next.Subscriptions)
	if add {
		if len(subs) >= maxSubscriptions {
			return errors.New("device limit reached")
		}
		next.Subscriptions = append(subs, endpoint)
	} else {
		next.Subscriptions = slices.Delete(subs, i, i+1)
	}
	return s.commit(next)
}

func (s *Store) publicKey() string {
	raw, _ := s.key.PublicKey.Bytes()
	return base64.RawURLEncoding.EncodeToString(raw)
}

func (s *Store) Link(show bool) string {
	d := s.snapshot()
	if show {
		return d.Origin + "/" + d.Secret + "/"
	}
	return d.Origin + " (use --show-secret for the private link)"
}

func (s *Store) Status() string {
	d := s.snapshot()
	status := fmt.Sprintf("Registered browsers %d", len(d.Subscriptions))
	if d.Pending == nil {
		return status + ", no complete scan yet"
	}
	return status + fmt.Sprintf(", requests at last complete scan %d", len(d.Pending))
}
