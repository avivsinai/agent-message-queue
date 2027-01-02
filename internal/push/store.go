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
	Pending                       map[string]sessions  // opener ID to the sessions holding a copy
	Followed                      map[string]bool      `json:",omitempty"` // follow ID to a proved result not yet ended
	Problem                       string               `json:",omitempty"` // why the last scan may miss a request
	Owed                          map[string]signal    `json:",omitempty"` // subscription to the push it did not get yet
	GaveUp                        map[string]time.Time `json:",omitempty"`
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
	IDs    map[string]bool `json:",omitempty"`
	Legacy bool            `json:",omitempty"` // an older signal had no request IDs
	Tries  int
	Next   time.Time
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
	dir    string
	key    *ecdsa.PrivateKey
	mu     sync.Mutex
	data   state
	active map[string]*signal // claimed sends, nil if the subscription was removed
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
	return s.subscribeLocked(endpoint, add)
}

func (s *Store) subscribeLocked(endpoint string, add bool) error {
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
		if len(next.Pending)+len(next.Followed) > 0 {
			ids := make(map[string]bool, len(next.Pending)+len(next.Followed))
			for id := range next.Pending {
				ids[id] = true
			}
			for id := range next.Followed {
				ids[id] = true
			}
			next.Owed = make(map[string]signal, len(s.data.Owed)+1)
			maps.Copy(next.Owed, s.data.Owed)
			next.Owed[endpoint] = signal{IDs: ids}
		}
	} else {
		next.Subscriptions = slices.Delete(subs, i, i+1)
		next.Owed = maps.Clone(next.Owed)
		delete(next.Owed, endpoint)
		next.GaveUp = maps.Clone(next.GaveUp)
		delete(next.GaveUp, endpoint)
	}
	if err := s.commit(next); err != nil {
		return err
	}
	if !add && s.active[endpoint] != nil {
		// Reserve the slot until the old send ends, but ignore its result
		// even if the browser registers the same address again.
		s.active[endpoint] = nil
	}
	return nil
}

// record saves pending requests, followed results and their notices together.
// Previously published maps are immutable, including those held by a send.
func (s *Store) record(pending map[string]sessions, followed map[string]bool, problem string, fresh map[string]bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.data
	next.Pending, next.Followed, next.Problem = pending, followed, problem
	next.Owed = make(map[string]signal)
	if len(pending)+len(followed) == 0 {
		return s.commit(next)
	}
	for _, endpoint := range next.Subscriptions {
		owed, ok := s.data.Owed[endpoint]
		// Keep an untracked notice even if a newer request comes and goes.
		if ok && len(owed.IDs) == 0 {
			owed.Legacy = true
		}
		ids := make(map[string]bool, len(owed.IDs)+len(fresh))
		for id := range owed.IDs {
			if _, waits := pending[id]; waits || followed[id] {
				ids[id] = true
			}
		}
		if len(fresh) > 0 {
			maps.Copy(ids, fresh)
			owed.Tries, owed.Next = 0, time.Time{}
		}
		if len(ids) > 0 || owed.Legacy {
			owed.IDs = ids
			next.Owed[endpoint] = owed
		}
	}
	return s.commit(next)
}

// Save each try before sending. Removed browsers still occupy a slot while
// their requests finish, so churn cannot grow the number of active sends.
func (s *Store) claim(now time.Time) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.data
	next.Owed = maps.Clone(next.Owed)
	var due []string
	for _, endpoint := range next.Subscriptions {
		if len(s.active)+len(due) >= maxSubscriptions {
			break
		}
		owed, ok := next.Owed[endpoint]
		if _, busy := s.active[endpoint]; busy || !ok || owed.Next.After(now) {
			continue
		}
		if next.Problem != "" && !owed.Legacy {
			requestOwed := false
			for id := range owed.IDs {
				if _, ok := next.Pending[id]; ok {
					requestOwed = true
					break
				}
			}
			// A partial scan can carry known requests, but cannot confirm a
			// follow-only notice. Keep its debt unchanged until coverage returns.
			if !requestOwed {
				continue
			}
		}
		owed.Tries++
		owed.Next = now.Add(owed.pause())
		next.Owed[endpoint] = owed
		due = append(due, endpoint)
	}
	if len(due) == 0 {
		return nil, nil
	}
	if err := s.commit(next); err != nil {
		return nil, err
	}
	if s.active == nil {
		s.active = make(map[string]*signal)
	}
	for _, endpoint := range due {
		sent := next.Owed[endpoint]
		s.active[endpoint] = &sent
	}
	return due, nil
}

// A send can finish after a scan added requests and reset the retry budget.
// Only the requests in that send can be delivered or given up.
func (s *Store) settle(endpoint string, gone, cancelled bool, sendErr error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sent := s.active[endpoint]
	delete(s.active, endpoint)
	if sent == nil {
		return nil
	}
	if gone {
		return s.subscribeLocked(endpoint, false)
	}
	next := s.data
	owed, ok := next.Owed[endpoint]
	if sendErr != nil {
		if !ok {
			return nil
		}
		// Shutdown is not a delivery failure, even on the last try.
		if cancelled {
			if owed.Tries == 0 {
				return nil
			}
			next.Owed = maps.Clone(next.Owed)
			owed.Tries--
			owed.Next = time.Time{}
			next.Owed[endpoint] = owed
			return s.commit(next)
		}
		if sent.Tries < maxTries {
			if owed.Tries == 0 {
				return sendErr
			}
			return fmt.Errorf("%w, next try in %s", sendErr, sent.pause())
		}
		sendErr = fmt.Errorf("%w, no more tries for this notice", sendErr)
	}
	next.GaveUp = maps.Clone(next.GaveUp)
	if sendErr == nil {
		delete(next.GaveUp, endpoint)
	} else {
		if next.GaveUp == nil {
			next.GaveUp = make(map[string]time.Time)
		}
		next.GaveUp[endpoint] = time.Now().UTC()
	}
	next.Owed = maps.Clone(next.Owed)
	owed.IDs = maps.Clone(owed.IDs)
	for id := range sent.IDs {
		delete(owed.IDs, id)
	}
	if len(owed.IDs) == 0 {
		delete(next.Owed, endpoint)
	} else {
		owed.Legacy = false
		next.Owed[endpoint] = owed
	}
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
		status += fmt.Sprintf(", known requests %d, followed results %d", len(d.Pending), len(d.Followed))
	}
	if d.Problem != "" {
		status += "\nLast scan: " + d.Problem
	}
	for _, endpoint := range d.Subscriptions {
		status += "\n" + browserID(endpoint) + " at " + pushService(endpoint)
		if at, ok := d.GaveUp[endpoint]; ok {
			status += fmt.Sprintf(", gave up at %s after %d tries", at.UTC().Format(time.RFC3339), maxTries)
		}
		if owed, ok := d.Owed[endpoint]; ok {
			status += fmt.Sprintf(", notice not delivered yet, tries %d", owed.Tries)
		}
	}
	return status
}
