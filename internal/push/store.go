// Package push sends empty Web Push signals for new owner requests.
package push

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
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
	Pending                       map[string]sessions // opener ID to the sessions holding a copy
	Problem                       string              `json:",omitempty"` // why the last scan may miss a request
	Owed                          map[string]signal   `json:",omitempty"` // subscription to the push it did not get yet
}

type sessions []string

// UnmarshalJSON also accepts the one session name of an earlier state file.
func (s *sessions) UnmarshalJSON(raw []byte) error {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		*s = sessions{one}
		return nil
	}
	return json.Unmarshal(raw, (*[]string)(s))
}

// signal counts the sends that started and names the time of the next one.
type signal struct {
	Tries int
	Next  time.Time
}

const (
	firstPause = 10 * time.Second
	longPause  = time.Hour
	maxTries   = 20 // about as long as a push service keeps one push
)

func (o signal) pause() time.Duration {
	return min(firstPause<<min(o.Tries-1, maxTries), longPause)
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

// checkOrigin refuses an address that no browser sends as its Host or Origin.
func checkOrigin(flag, raw string) error {
	if !validOrigin(raw) {
		return fmt.Errorf("%s: write one lowercase https:// origin without credentials, path, query or fragment", flag)
	}
	if strings.ContainsFunc(raw, func(r rune) bool { return r > unicode.MaxASCII }) {
		return fmt.Errorf("%s: write the host in ASCII, as browsers send it, for example https://xn--bcher-kva.example for https://bücher.example", flag)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if port, err := strconv.Atoi(u.Port()); err == nil && port == 443 {
		return fmt.Errorf("%s: browsers leave out the default port, so write %s", flag, strings.TrimSuffix(raw, ":"+u.Port()))
	}
	return nil
}

// Load reads an existing subscription set without changing it.
func Load() (*Store, error) {
	dir, err := privateDir()
	if err != nil {
		return nil, err
	}
	return loadServed(dir)
}

func loadServed(dir string) (*Store, error) {
	s, err := load(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("run amq-push serve first")
	}
	return s, err
}

// Remove forgets the browser with this ID from Status. It takes the lock of
// serve, because a running serve would write its own copy back.
func Remove(id string) error {
	dir, err := privateDir()
	if err != nil {
		return err
	}
	release, ok, err := lock.TryExclusive(filepath.Join(dir, "serve.lock"))
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("stop amq-push serve first, then run remove again")
	}
	defer release()
	s, err := loadServed(dir)
	if err != nil {
		return err
	}
	return s.remove(id)
}

func (s *Store) remove(id string) error {
	for _, endpoint := range s.snapshot().Subscriptions {
		if browserID(endpoint) == id {
			return s.subscribe(endpoint, false)
		}
	}
	return errors.New("no browser has this ID, see amq-push status")
}

// browserID names a subscription without its address, which is a secret.
func browserID(endpoint string) string {
	sum := sha256.Sum256([]byte(endpoint))
	return hex.EncodeToString(sum[:4])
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
		next.Owed = maps.Clone(next.Owed)
		delete(next.Owed, endpoint)
	}
	return s.commit(next)
}

// record saves a scan. A new request owes each browser a signal, in the same
// write, so neither a failed send nor a restart can lose it or announce the
// request twice. When nothing waits, nothing is owed.
func (s *Store) record(pending map[string]sessions, problem string, fresh bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.data
	next.Pending, next.Problem = pending, problem
	if len(pending) == 0 {
		next.Owed = nil
	} else if fresh {
		next.Owed = make(map[string]signal, len(next.Subscriptions))
		for _, endpoint := range next.Subscriptions {
			next.Owed[endpoint] = signal{}
		}
	}
	return s.commit(next)
}

// claim returns the subscriptions whose signal is due. It saves each try
// before the send, so a send whose result cannot be saved is not repeated on
// every scan.
func (s *Store) claim(now time.Time) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.data
	next.Owed = maps.Clone(next.Owed)
	var due []string
	for _, endpoint := range next.Subscriptions {
		owed, ok := next.Owed[endpoint]
		if !ok || owed.Next.After(now) {
			continue
		}
		owed.Tries++
		owed.Next = now.Add(owed.pause())
		next.Owed[endpoint] = owed
		due = append(due, endpoint)
	}
	if len(due) == 0 {
		return nil, nil
	}
	return due, s.commit(next)
}

// settle ends the signal of one subscription after a send. A failed send
// stays owed until its last try.
func (s *Store) settle(endpoint string, sendErr error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	owed, ok := s.data.Owed[endpoint]
	if !ok {
		return sendErr
	}
	if sendErr != nil {
		if owed.Tries < maxTries {
			return fmt.Errorf("%w, next try in %s", sendErr, owed.pause())
		}
		sendErr = fmt.Errorf("%w, no more tries for this notice", sendErr)
	}
	next := s.data
	next.Owed = maps.Clone(next.Owed)
	delete(next.Owed, endpoint)
	return errors.Join(sendErr, s.commit(next))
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
		status += ", no scan yet"
	} else {
		status += fmt.Sprintf(", known requests %d", len(d.Pending))
	}
	if d.Problem != "" {
		status += "\nLast scan: " + d.Problem
	}
	for _, endpoint := range d.Subscriptions {
		status += "\n" + browserID(endpoint) + " at " + pushService(endpoint)
		if owed, ok := d.Owed[endpoint]; ok {
			status += fmt.Sprintf(", notice not delivered yet, tries %d", owed.Tries)
		}
	}
	return status
}
