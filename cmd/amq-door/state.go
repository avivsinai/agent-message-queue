package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/ownedfile"
)

const (
	loginCodeLife = 15 * time.Minute
	authCodeLife  = time.Minute
	accessLife    = time.Hour
	refreshLife   = 90 * 24 * time.Hour
	// refreshGrace lets a client that lost the answer to a refresh, or that
	// refreshed twice at once, get the same successor again.
	refreshGrace = time.Minute
	maxTokens    = 8
)

var (
	errNoSeat  = errors.New("no such mailbox")
	errRevoked = errors.New("the login is not valid")
)

// expiring is a one-use or short-lived credential. Only its hash is stored.
type expiring struct {
	Hash    string    `json:"hash"`
	Expires time.Time `json:"expires"`
}

func (e *expiring) matches(hash string, now time.Time) bool {
	return e != nil && equalHash(e.Hash, hash) && now.Before(e.Expires)
}

// authCode is one authorization that waits for its token request.
type authCode struct {
	expiring
	Client    string `json:"client"`
	Redirect  string `json:"redirect"`
	Challenge string `json:"challenge"`
}

// grant is the one OAuth login of a mailbox. Its refresh tokens are one chain:
// each token has one successor, and only the last token is current.
type grant struct {
	Client string     `json:"client"`
	Access []expiring `json:"access"`
	// Login is the hash of the random id that each refresh token of this login
	// holds. A token that names another login does not touch this one.
	Login string `json:"login"`
	// Key derives the successor of a refresh token from the token itself.
	Key     []byte   `json:"key"`
	Refresh expiring `json:"refresh"`
	// Previous is the token before Refresh, which replaced it at Rotated.
	Previous string    `json:"previous,omitempty"`
	Rotated  time.Time `json:"rotated,omitzero"`
}

// newGrant starts the login of one client and returns its first refresh token.
func newGrant(name, client string, now time.Time) (*grant, string) {
	id, key := rand.Text(), make([]byte, 32)
	_, _ = rand.Read(key)
	first := newSecret(name + "." + id)
	return &grant{
		Client: client, Login: hashSecret(id), Key: key,
		Refresh: expiring{Hash: hashSecret(first), Expires: now.Add(refreshLife)},
	}, first
}

// addAccess adds one access token to the login.
func (g *grant) addAccess(name string, now time.Time) string {
	access := newSecret(name)
	g.Access = append(g.Access, expiring{Hash: hashSecret(access), Expires: now.Add(accessLife)})
	g.Access = g.Access[max(0, len(g.Access)-maxTokens):]
	return access
}

// refresh returns the successor of the refresh token that client presents. A
// token that names the live login and is neither the current one nor, for
// refreshGrace, the one before it has a second holder: it ends the login.
func (s *seat) refresh(presented, client string, now time.Time) (successor string, ended bool, err error) {
	g, name := s.Grant, s.Name
	id, _, _ := strings.Cut(strings.TrimPrefix(presented, name+"."), ".")
	if g == nil || !equalHash(g.Login, hashSecret(id)) || !now.Before(g.Refresh.Expires) {
		return "", false, errRevoked
	}
	hash := hashSecret(presented)
	current := equalHash(g.Refresh.Hash, hash)
	if !current && (!equalHash(g.Previous, hash) || now.Sub(g.Rotated) >= refreshGrace) {
		s.Grant = nil
		return "", true, nil
	}
	if g.Client != client {
		return "", false, errRevoked
	}
	mac := hmac.New(sha256.New, g.Key)
	mac.Write([]byte(presented))
	successor = name + "." + id + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if current {
		g.Previous, g.Rotated = hash, now
		g.Refresh = expiring{Hash: hashSecret(successor), Expires: now.Add(refreshLife)}
	}
	return successor, false, nil
}

// seat is the door's record of one mailbox. It holds every credential of the
// mailbox, so one write revokes all of them. A login counts only for the queue
// root and the address that it was made for. An inactive record grants nothing
// and says that the door made the mailbox.
type seat struct {
	Name      string    `json:"name"`
	Root      string    `json:"root"`
	Resource  string    `json:"resource"`
	Active    bool      `json:"active"`
	Webhook   string    `json:"webhook,omitempty"`
	Token     string    `json:"token,omitempty"`
	LoginCode *expiring `json:"login_code,omitempty"`
	AuthCode  *authCode `json:"auth_code,omitempty"`
	Grant     *grant    `json:"grant,omitempty"`
}

// serves reports whether the seat has a login for the queue and address of cfg.
func (s *seat) serves(cfg *config) bool {
	return s.Active && s.Root == cfg.Root && s.Resource == cfg.resource()
}

// accepts reports whether hash is a bearer token of the seat.
func (s *seat) accepts(hash string, now time.Time, cfg *config) bool {
	if !s.serves(cfg) {
		return false
	}
	if s.Token != "" && equalHash(s.Token, hash) {
		return true
	}
	if s.Grant != nil {
		for i := range s.Grant.Access {
			if s.Grant.Access[i].matches(hash, now) {
				return true
			}
		}
	}
	return false
}

// state is the private directory of the door, outside the queue.
type state struct{ dir string }

func openState() (*state, error) {
	home, err := amqhome.EnsureDir()
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(home)
	if err != nil {
		return nil, err
	}
	if err := ownedfile.ValidatePathOwnership("directory", home, info); err != nil {
		return nil, err
	}
	s := &state{dir: filepath.Join(home, "door")}
	for _, dir := range []string{s.dir, filepath.Join(s.dir, "seats"), filepath.Join(s.dir, "locks"), filepath.Join(s.dir, "results")} {
		if err := privateDir(dir); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func privateDir(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s must be a directory with mode 0700", dir)
	}
	return ownedfile.ValidatePathOwnership("directory", dir, info)
}

type lockKind string

const (
	// lockCalls orders every tool call that changes the mailbox.
	lockCalls lockKind = "calls"
	// lockRecord orders the writers of the seat record.
	lockRecord lockKind = "record"
	// lockRing is held while the webhook is called.
	lockRing lockKind = "ring"
)

func (s *state) lockPath(name string, kind lockKind) string {
	return filepath.Join(s.dir, "locks", name+"."+string(kind))
}

func (s *state) withLock(ctx context.Context, name string, kind lockKind, fn func() error) error {
	return lock.WithExclusiveFileLockUntil(s.lockPath(name, kind), func() bool { return ctx.Err() != nil }, fn)
}

func (s *state) readSeat(name string) (seat, error) {
	data, err := readOwned(filepath.Join(s.dir, "seats", name+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return seat{}, errNoSeat
	}
	if err != nil {
		return seat{}, err
	}
	var out seat
	if err := decodeStrict(data, &out); err != nil {
		return seat{}, fmt.Errorf("the door record of %s: %w", name, err)
	}
	if out.Name != name {
		return seat{}, fmt.Errorf("the door record of %s names another mailbox", name)
	}
	return out, nil
}

func (s *state) writeSeat(record seat) error {
	return writePrivate(filepath.Join(s.dir, "seats"), record.Name+".json", record)
}

// updateSeat changes the record of an active seat under its lock. A refused
// change is not written.
func (s *state) updateSeat(ctx context.Context, name string, cfg *config, change func(*seat) error) error {
	// A stranger can present any name. A lock file stays, so only a mailbox
	// with a record gets one.
	if _, err := s.readSeat(name); errors.Is(err, errNoSeat) {
		return errRevoked
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return s.withLock(ctx, name, lockRecord, func() error {
		record, err := s.readSeat(name)
		if errors.Is(err, errNoSeat) || err == nil && !record.serves(cfg) {
			return errRevoked
		}
		if err != nil {
			return err
		}
		if err := change(&record); err != nil {
			return err
		}
		return s.writeSeat(record)
	})
}

// seatNames lists the mailboxes that have a record.
func (s *state) seatNames() ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(s.dir, "seats"))
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if name, ok := strings.CutSuffix(entry.Name(), ".json"); ok && validateName(name) == nil {
			names = append(names, name)
		}
	}
	return names, nil
}

// login is a bearer token that was accepted for one mailbox.
type login struct {
	name string
	hash string
}

// check accepts a login only while the record of its mailbox still holds it.
func (s *state) check(l login, cfg *config) error {
	record, err := s.readSeat(l.name)
	if errors.Is(err, errNoSeat) {
		return errRevoked
	}
	if err != nil {
		return err
	}
	if !record.accepts(l.hash, time.Now(), cfg) {
		return errRevoked
	}
	return nil
}

func writePrivate(dir, name string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = fsq.WriteFileAtomicFollowLinks(dir, name, data, 0o600)
	return err
}

// newSecret returns a random credential that starts with the name of its
// mailbox, so the door finds the record without an index.
func newSecret(name string) string {
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	return name + "." + base64.RawURLEncoding.EncodeToString(raw)
}

// newLoginCode returns 100 random bits in a form that a person can type.
func newLoginCode(name string) string {
	text := strings.ToLower(rand.Text())[:20]
	return fmt.Sprintf("%s.%s-%s-%s-%s", name, text[:5], text[5:10], text[10:15], text[15:])
}

// secretName is the mailbox that a presented credential claims.
func secretName(secret string) (string, bool) {
	name, rest, ok := strings.Cut(secret, ".")
	return name, ok && rest != "" && len(secret) <= 256 && validateName(name) == nil
}

func hashSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func equalHash(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
