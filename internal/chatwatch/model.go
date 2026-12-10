// Package chatwatch polls an operator-supplied chat reader and delivers
// bounded reply notices through the AMQ command line. Watch state stores
// metadata, not reply history. It owns no credentials or provider processes
// outside an individual call.
package chatwatch

import (
	"errors"
	"fmt"
	"math/big"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const (
	Schema = "amq/chat-watch/v1"
	// MaxRepliesPerNotice keeps an individual AMQ notice small. Normal AMQ
	// mailbox retention applies to each bounded notice, never to raw read output.
	MaxRepliesPerNotice = 10
	previewRunes        = 200
	maxMetadataBytes    = 1 << 20
)

var (
	convPattern = regexp.MustCompile(`^[CDG][A-Z0-9]{6,31}$`)
	tsPattern   = regexp.MustCompile(`^[0-9]+\.[0-9]+$`)
	idPattern   = regexp.MustCompile(`^[0-9a-f]{16}$`)
)

// Route is the authenticated AMQ location at registration time. IDs, rather
// than handles or lexical paths alone, prevent a replacement session receiving
// a reply intended for an earlier one.
type Route struct {
	Root       string `json:"root"`
	RootID     string `json:"root_id"`
	BaseRoot   string `json:"base_root"`
	BaseRootID string `json:"base_root_id"`
	Session    string `json:"session,omitempty"`
}

type Recipient struct {
	Handle string `json:"handle"`
	Route  Route  `json:"route"`
}

type Watch struct {
	ID            string    `json:"id"`
	Conversation  string    `json:"conversation"`
	ThreadTS      string    `json:"thread_ts,omitempty"`
	From          string    `json:"from,omitempty"`
	ExcludeSelf   string    `json:"exclude_self,omitempty"`
	Notify        string    `json:"notify"`
	Route         Route     `json:"route"`
	LastTS        string    `json:"last_ts"`
	CreatedAt     time.Time `json:"created_at"`
	LastReadAt    time.Time `json:"last_read_at,omitempty"`
	LastError     string    `json:"last_error,omitempty"`
	LastMessageID string    `json:"last_message_id,omitempty"`
	Delivered     uint64    `json:"delivered"`
}

type WatchSpec struct {
	Conversation string
	ThreadTS     string
	From         string
	ExcludeSelf  string
	Notify       string
	Route        Route
	Since        string
}

type ReaderConfig struct {
	Command     []string `json:"command"`
	ArchiveHost string   `json:"archive_host,omitempty"`
}

type Config struct {
	Schema     string       `json:"schema"`
	BaseRoot   string       `json:"base_root"`
	BaseRootID string       `json:"base_root_id"`
	Reader     ReaderConfig `json:"reader"`
	Alert      Recipient    `json:"alert"`
}

type ReadBackoff struct {
	Failures int       `json:"failures"`
	Reason   string    `json:"reason,omitempty"`
	NextAt   time.Time `json:"next_at,omitempty"`
	Outage   *Outage   `json:"outage,omitempty"`
}

type Outage struct {
	Since         time.Time `json:"since"`
	NotifiedAt    time.Time `json:"notified_at,omitempty"`
	RecoveredAt   time.Time `json:"recovered_at,omitempty"`
	LastError     string    `json:"last_error,omitempty"`
	LastMessageID string    `json:"last_message_id,omitempty"`
}

type State struct {
	Schema  string                 `json:"schema"`
	Watches []Watch                `json:"watches"`
	Reads   map[string]ReadBackoff `json:"reads"`
}

func newState() State {
	return State{Schema: Schema, Watches: []Watch{}, Reads: map[string]ReadBackoff{}}
}

var ErrUsage = errors.New("usage")

func usageError(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrUsage, fmt.Sprintf(format, args...))
}

func validTS(ts string) bool {
	return len(ts) > 0 && len(ts) <= 64 && tsPattern.MatchString(ts)
}

// compareTS compares complete exact decimal strings. Callers have already
// validated both timestamps; no float conversion or precision loss is allowed.
func compareTS(a, b string) int {
	left, lok := new(big.Rat).SetString(a)
	right, rok := new(big.Rat).SetString(b)
	if !validTS(a) || !validTS(b) || !lok || !rok {
		return 0
	}
	return left.Cmp(right)
}

func validateRoute(route Route) error {
	if !filepath.IsAbs(route.Root) || !filepath.IsAbs(route.BaseRoot) {
		return errors.New("AMQ route roots must be absolute")
	}
	if strings.TrimSpace(route.RootID) == "" || strings.TrimSpace(route.BaseRootID) == "" {
		return errors.New("AMQ authenticated route IDs are required")
	}
	if len(route.Root) > 4096 || len(route.BaseRoot) > 4096 ||
		len(route.RootID) > 512 || len(route.BaseRootID) > 512 || len(route.Session) > 255 {
		return errors.New("AMQ route metadata is too large")
	}
	if route.Session != "" && fsq.ValidateHandle(route.Session) != nil {
		return errors.New("AMQ session must be a canonical lower-case name")
	}
	if route.Session == "" {
		if route.Root != route.BaseRoot {
			return errors.New("base AMQ route must use the base root")
		}
	} else if filepath.Join(route.BaseRoot, route.Session) != route.Root {
		return errors.New("named AMQ route must be a direct child of its base")
	}
	return nil
}

func validateWatch(w Watch, expectedBaseRoot, expectedBaseRootID string) error {
	if !idPattern.MatchString(w.ID) {
		return errors.New("invalid watch id")
	}
	if !convPattern.MatchString(w.Conversation) {
		return usageError("conversation must use a C, D or G provider ID")
	}
	if w.ThreadTS != "" && !validTS(w.ThreadTS) || !validTS(w.LastTS) {
		return usageError("timestamp must be an integer and fractional part")
	}
	if w.Notify == "" || len(w.Notify) > 255 || fsq.ValidateHandle(w.Notify) != nil {
		return errors.New("notification recipient must be a valid agent handle")
	}
	if err := validateRoute(w.Route); err != nil {
		return err
	}
	if w.Route.BaseRoot != expectedBaseRoot || w.Route.BaseRootID != expectedBaseRootID {
		return errors.New("watch belongs to another AMQ base")
	}
	if len(w.From) > 512 || len(w.ExcludeSelf) > 512 {
		return errors.New("sender filter is too long")
	}
	return nil
}

func newWatch(spec WatchSpec, id string, now time.Time) (Watch, error) {
	last := spec.Since
	if last == "" {
		last = fmt.Sprintf("%d.%09d", now.Unix(), now.Nanosecond())
	}
	w := Watch{ID: id, Conversation: spec.Conversation, ThreadTS: spec.ThreadTS,
		From: normalizer(spec.From), ExcludeSelf: normalizer(spec.ExcludeSelf), Notify: spec.Notify,
		Route: spec.Route, LastTS: last, CreatedAt: now.UTC()}
	if err := validateWatch(w, spec.Route.BaseRoot, spec.Route.BaseRootID); err != nil {
		return Watch{}, err
	}
	return w, nil
}

func groupKey(w Watch) string { return w.Conversation + "/" + w.ThreadTS }

func normalizer(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Bidi_Control, r) {
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
}
