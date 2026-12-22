// Package usage reads the tokens each harness session spent and the limits
// each harness account reports, from the harnesses' own local records, read
// in place. Spent is per harness session, so it can be shown per worker;
// left is per account (one login, one Codex home), so it is never shown on a
// worker. Only session files are opened, by explicit pattern: no harness
// home is walked, so credential files beside the data are never read. Only
// numeric usage fields, ids and timestamps are kept; no transcript text.
package usage

import (
	"bufio"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

// Harness names.
const (
	Claude = "claude"
	Codex  = "codex"
	Pi     = "pi"
	Agy    = "agy"
)

// The windows every total is computed for.
const (
	Window5h = "5h"
	Window7d = "7d"
)

// span is how far back a file must have been written to be read: the
// longest window.
const span = 7 * 24 * time.Hour

// Default per-run budget: the reader stops at a line boundary once either is
// spent and marks the totals it could not finish as "at least". Bytes are the
// bound: the same files in the same order read the same lines. The wall
// clock only backstops a slow disk, so it is set well past what the byte
// budget takes to read, and a busy machine does not read less.
const (
	DefaultBudgetWall  = 5 * time.Second
	DefaultBudgetBytes = 512 << 20
)

// maxLine bounds one transcript line; a longer one is skipped and counted.
const maxLine = 16 << 20

// maxRecordedSessionFileBytes bounds a seat-recorded session_file path.
const maxRecordedSessionFileBytes = 4096

// RemoteKey returns an opaque provider-scoped account identifier. The
// version and length prefixes prevent cross-provider encoding collisions.
func RemoteKey(provider, id string) string {
	h := sha256.New()
	for _, part := range []string{"usage-remote-v1", provider, id} {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(part)))
		_, _ = h.Write(n[:])
		_, _ = h.Write([]byte(part))
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

type AccountKind string

const (
	KindSubscription AccountKind = "subscription"
	KindMetered      AccountKind = "metered"
	KindInternal     AccountKind = "internal"
	KindUnknown      AccountKind = "unknown"
)

type KindSource string

const (
	KindSourceDeclared   KindSource = "declared"
	KindSourceHarness    KindSource = "harness"
	KindSourceStatusline KindSource = "statusline"
	KindSourceHomeLogin  KindSource = "home-login"
	KindSourceUnknown    KindSource = "unknown"
)

type AccountConfig struct {
	Kind  AccountKind `json:"kind"`
	Label string      `json:"label,omitempty"`
}

type IdentityMark struct {
	At        time.Time
	RemoteKey string
	OrgKey    string
}

// Config says which homes to read and how much a run may spend.
type Config struct {
	// Homes lists, per harness, the home directories to read; each home is
	// its own account.
	Homes map[string][]string
	// SessionFiles lists explicit session file paths recorded by ready seats
	// (for example, a pi build whose home is not configured in Homes), keyed
	// by harness. Each path is verified fail-closed before reading.
	SessionFiles map[string][]string
	BudgetWall   time.Duration
	BudgetBytes  int64
	// Prices gives each counted event a list-price equivalent.
	Prices   Prices
	Accounts map[string]AccountConfig
}

// DefaultConfig reads the default home of each harness under home.
func DefaultConfig(home string) Config {
	return Config{
		Homes: map[string][]string{
			Claude: {harness.ClaudeConfigDir(home)},
			Codex:  {harness.CodexHome(home)},
			Pi:     {filepath.Join(home, ".pi")},
			Agy:    {harness.AgyAppDataDir(home)},
		},
		BudgetWall:  DefaultBudgetWall,
		BudgetBytes: DefaultBudgetBytes,
		Prices:      shipped,
	}
}

// Counts are one event's tokens, normalized: In is uncached input.
type Counts struct {
	In, CacheRead, CacheWrite, Out int64
	// CacheWrite5m is the part of CacheWrite the harness recorded as
	// 5-minute cache writes.
	CacheWrite5m int64
	// CacheWrite1h is the part of CacheWrite the harness recorded as
	// 1-hour cache writes.
	CacheWrite1h int64
	// CacheWriteUnknownTTL is the part of CacheWrite whose cache-write TTL
	// was not recorded by the harness.
	CacheWriteUnknownTTL int64
	// Cost is the harness-reported amount when present, or the established
	// table-derived amount otherwise. Kind follows the selected figure.
	Cost     *float64
	CostKind string
	// ListPrice is the independent table-derived public comparison figure.
	ListPrice     *float64
	ListPriceKind string
	// CacheWrite5mListPrice and CacheWrite1hListPrice are the independent
	// table-derived costs for the recorded 5m and 1h cache-write subsets.
	CacheWrite5mListPrice *float64
	CacheWrite1hListPrice *float64
	// CacheWrite5mUnpriced and CacheWrite1hUnpriced count explicitly recorded
	// 5m and 1h cache-write tokens whose events had no list-price table row.
	CacheWrite5mUnpriced int64
	CacheWrite1hUnpriced int64
	// Unpriced retains its native meaning: tokens with neither a recorded
	// cost nor a table price.
	Unpriced int64
	// ListPriceUnpriced tokens have no table price, independently of any
	// recorded amount.
	ListPriceUnpriced int64
}

// ListPriceValue returns the table comparison independently of a raw pi
// cost. Its CostKind fallback accepts legacy computed figures only.
func (c Counts) ListPriceValue() *float64 {
	if c.ListPrice != nil {
		return c.ListPrice
	}
	if c.CostKind == "" || c.CostKind == ListPrice {
		return c.Cost
	}
	return nil
}

// ListPriceUnpricedTokens preserves the legacy untagged count when the new
// count is absent. A recorded-cost kind must not supply a table-price count.
func (c Counts) ListPriceUnpricedTokens() int64 {
	if c.ListPriceUnpriced == 0 && (c.CostKind == "" || c.CostKind == ListPrice) {
		return c.Unpriced
	}
	return c.ListPriceUnpriced
}

// Fresh is the headline figure: uncached input, cache writes and output.
// Cache reads dominate and are shown beside it, never summed into it.
func (c Counts) Fresh() int64 { return c.In + c.CacheWrite + c.Out }

// event is one counted event of a harness session. model is the model
// that served it, "" when the record names none. prompt is the prompt size
// of the request the harness recorded for the event; 0 means the event is
// one request and its prompt is its input, cache reads and cache writes.
type event struct {
	at        time.Time
	model     string
	prompt    int64
	nonNative bool
	// incrementInput is the whole prompt-token increase when the legacy
	// counter cannot establish the sizes of all contributing requests.
	incrementInput int64
	Counts
}

// promptClass says who typed a turn's opening prompt. Empty is not a
// prompt event. doorbell and owner carry the two TurnClass columns; other
// is a turn-starting row no person typed and the wake did not send, which
// no column counts. The values are the class names themselves.
type promptClass string

const (
	promptOwner    promptClass = "owner"
	promptDoorbell promptClass = "doorbell"
	promptOther    promptClass = "other"
)

// prompt is one turn-starting row of a session: its time, who typed it,
// and — for an other row — how many typed rows of the same turn it began.
// The text is never kept: the class is decided inside the reader, from the
// line the harness already holds in memory.
type prompt struct {
	at    time.Time
	class promptClass
}

// Session is what one harness session (with its subagents or child
// threads rolled up into it) spent inside the read span.
type Session struct {
	Harness string
	// ID is the root session id: a Claude sessionId, the root Codex thread,
	// or a pi session id. A mapping from it to a worker is structural. It is
	// empty for pi entries a fork copied whose origin file went unread.
	ID              string
	Provider        string
	AccountKey      string
	RemoteKey       string
	OrgKey          string
	FilePath        string
	IdentityMarks   []IdentityMark
	CoveragePartial bool `json:"-"`
	// Unknown is set when a record of this session has a format version
	// the reader was not checked against: that record is not counted, so
	// the session's spend is unknown, or at least its counted events.
	Unknown string
	// prompts holds the typed prompts read for the session, in read order:
	// each turn's opening prompt, owner- or doorbell-typed. It is empty for
	// a session whose records hold no readable prompt rows.
	prompts []prompt
	events  []event
	// A turn belongs to the native session. When its responses span accounts,
	// one part carries all prompts and responses for Turns. The other parts
	// report that their prompts are elsewhere.
	turnEvents       []event
	promptsElsewhere bool
}

// SessionFormatUnknown is the public plan reason for unreadable native session formats.
const SessionFormatUnknown = "limit unknown (session format is not verified)"

// Limit is one account fact about what is left. It is never per worker.
type Limit struct {
	Kind     string     `json:"kind"` // "window" | "credits" | "cap" | "reached" | "unknown"
	Name     string     `json:"name,omitempty"`
	Balance  string     `json:"balance,omitempty"`
	ResetsAt *time.Time `json:"resets_at,omitempty"`
	AsOf     time.Time  `json:"as_of,omitzero"`
	Source   string     `json:"source"`
	Reason   string     `json:"reason,omitempty"`
	// Bucket names the metered bucket when it is not the account's main one.
	Bucket string `json:"bucket,omitempty"`
	// UsedPercent and WindowMinutes describe a plan window as reported.
	UsedPercent   *float64 `json:"used_percent,omitempty"`
	WindowMinutes int64    `json:"window_minutes,omitempty"`
	// Unlimited marks unlimited credits.
	Unlimited bool `json:"unlimited,omitempty"`
	// Used and Cap are a spend cap's exact decimals as reported, in a unit
	// the source does not name; RemainingPercent is what it reports left.
	Used             string   `json:"used,omitempty"`
	Cap              string   `json:"cap,omitempty"`
	RemainingPercent *float64 `json:"remaining_percent,omitempty"`
	// Status is the reading's derived status: fresh, stale or partial.
	Status string `json:"status,omitempty"`
	// Past marks a reached limit its account spent tokens after: it was
	// reached, and requests were served since.
	Past            bool       `json:"past,omitempty"`
	ProjectedRunout *time.Time `json:"projected_runout,omitempty"`
}

// Account is one harness home: its limits and the sessions of this project
// it spent tokens in.
type LimitObservation struct {
	Provider  string
	RemoteKey string
	Limit     Limit
	Cleared   bool
}

type Account struct {
	Key     string
	Harness string
	// Home is the harness home the account was read from.
	Home           string
	Provider       string
	Homes          []string
	TranscriptPath string `json:"transcript_path,omitempty"`
	RemoteKey      string
	OrgKey         string
	// SoleClaudeOwner is set only when the native files of this home were fully examined and named one account.
	SoleClaudeOwner string
	Label           string
	Kind            AccountKind
	KindSource      KindSource
	Plan            string
	Active          bool
	ActiveHomes     []string
	Unattributed    bool
	LastIdentityAt  time.Time
	Limits          []Limit
	Sessions        []Session
	// Nil belongs to a legacy in-process report; empty is a newly read home.
	LimitObservations []LimitObservation `json:"-"`
	CoveragePartial   bool               `json:"-"`
	// Files is the number of session files in the read span; Read is how
	// many were read to the end and counted. Fewer means the totals are "at
	// least": a file the budget stopped, one that could not be opened or
	// identified, and one of an unverified version all count as unread.
	Files, Read int
	// Unverified counts files with a record of an unverified version.
	Unverified int
	// Unresolved counts spend events whose request cost could not be established.
	Unresolved int
	// Skipped counts lines over maxLine, which were not counted.
	Skipped int
	// Unlisted is set when the budget or a directory error stopped the
	// listing of session files, so Files itself is a lower bound.
	Unlisted bool
	Detail   string
	// ListedIDs holds the native session ids of the files the listing saw
	// in this home, whether or not rows came back from them. Reason (a)
	// of the Floor's not-measured read compares a seat's ready record
	// against this list. Claude and pi take the id from the file's name,
	// codex from the rollout meta every file already reads.
	ListedIDs []string
	// Listed records that the listing ran, even when it saw no files: an
	// empty listing is a fact, not the absence of one.
	Listed bool
}

// Partial reports whether the account's totals miss anything: a file, a
// line, or part of the file list.
func (a Account) Partial() bool {
	return a.Read < a.Files || a.Skipped > 0 || a.Unlisted || a.Unresolved > 0 || a.CoveragePartial
}

// Report is one run of every reader.
type Report struct {
	// PiModelStops contains only files read to a final assistant error.
	PiModelStops map[string]PiModelStop
	Now          time.Time
	Accounts     []Account
	Declared     map[string]AccountConfig
	// PricesAsOf dates the price table the costs were computed with.
	PricesAsOf string
}

// RosterKey names the worker a harness session runs as.
type RosterKey struct{ Session, Handle string }

// SessionRef names one root harness session: the harness and its session id.
type SessionRef struct{ Harness, ID string }

// Mapping maps a root harness session to its worker. It comes only from
// structural records (a launch conversation, a Codex thread record, an exec
// pid join); a guess from a working directory never attributes spend.
type Mapping map[SessionRef]RosterKey

// Eligible reports whether a harness session's recorded working directory
// belongs to this project. A session that is not eligible is read no further
// than that directory.
type Eligible func(cwd string) bool

// budget is one run's shared allowance.
type budget struct {
	deadline   time.Time
	bytes      int64
	clock      func() time.Time
	head, body *bufio.Reader
}

func (b *budget) spent() bool {
	if b.bytes <= 0 {
		return true
	}
	return !b.clock().Before(b.deadline)
}

// header reuses the reader across probes and headers within this budget.
func (b *budget) header(f *os.File) *bufio.Reader {
	if b.head == nil {
		b.head = bufio.NewReaderSize(f, 1<<16)
	} else {
		b.head.Reset(f)
	}
	return b.head
}

func (b *budget) scanner(f *os.File) *bufio.Reader {
	if b.body == nil {
		b.body = bufio.NewReaderSize(f, 1<<20)
	} else {
		b.body.Reset(f)
	}
	return b.body
}

// file is one session file in the read span. For a seat-recorded session file,
// opened holds the already-validated file descriptor so the reader never
// reopens the path.
type file struct {
	path     string
	mtime    time.Time
	info     os.FileInfo
	opened   *os.File
	recorded bool
	// recordedPaths are the validated Pi conversation paths for this physical file.
	recordedPaths []string
}

// open returns fl's pre-opened descriptor when present, otherwise opens
// fl.path. Callers always close the returned file.
func (fl *file) open() (*os.File, error) {
	if fl.opened != nil {
		f := fl.opened
		fl.opened = nil
		return f, nil
	}
	if fl.recorded {
		f, _, reason := openRecordedSessionFile(fl.path)
		if reason != "" {
			return nil, errors.New(reason)
		}
		return f, nil
	}
	return os.Open(fl.path)
}

// listShare is the part of the wall budget listing may spend: listing
// stops there, so reading always keeps the rest.
const listShare = 4

// Read runs every reader over the configured homes for the project whose
// roots (its worktrees, or the project directory outside Git) are given.
// now dates the windows. Every home is listed first, inside a quarter of
// the wall budget; reading then has the rest. Inside a home, mapped session
// files and their subagents' are read first, then files in the project's
// own session directories, then the rest; newest first inside each.
func Read(cfg Config, now time.Time, roots []string, mapping Mapping) Report {
	return read(cfg, now, roots, mapping, time.Now)
}

func read(cfg Config, now time.Time, roots []string, mapping Mapping, clock func() time.Time) Report {
	return readWithCheckpoints(cfg, now, roots, mapping, clock, nil)
}

func readWithCheckpoints(cfg Config, now time.Time, roots []string, mapping Mapping, clock func() time.Time, reader *Reader) Report {
	if cfg.BudgetWall <= 0 {
		cfg.BudgetWall = DefaultBudgetWall
	}
	if cfg.BudgetBytes <= 0 {
		cfg.BudgetBytes = DefaultBudgetBytes
	}
	eligible := projectEligible(roots)
	if reader != nil {
		match := eligible
		matches := map[string]bool{}
		eligible = func(cwd string) bool {
			if value, ok := matches[cwd]; ok {
				return value
			}
			value := match(cwd)
			matches[cwd] = value
			return value
		}
	}
	type home struct {
		harness, path, canonical string
		first                    func(string) bool
		files                    []file
		unlisted                 bool
		notes                    []string
	}
	var homes []home
	defer func() {
		for i := range homes {
			for j := range homes[i].files {
				if homes[i].files[j].opened != nil {
					_ = homes[i].files[j].opened.Close()
					homes[i].files[j].opened = nil
				}
			}
		}
	}()
	for _, harness := range []string{Claude, Codex, Pi, Agy} {
		for _, h := range cfg.Homes[harness] {
			path := CanonicalHome(h)
			duplicate := false
			for _, previous := range homes {
				if previous.harness == harness && (previous.canonical == path || sameDirectory(previous.canonical, path)) {
					duplicate = true
					break
				}
			}
			if !duplicate {
				homes = append(homes, home{harness: harness, path: h, canonical: path, first: projectFirst(harness, h, roots)})
			}
		}
	}
	// Each home gets an equal share of what is left of a phase, so a large
	// home cannot starve a small one; what a home leaves unspent passes on.
	share := func(until time.Time, left int) time.Time {
		return clock().Add(until.Sub(clock()) / time.Duration(left))
	}
	start := clock()
	listed := start.Add(cfg.BudgetWall / listShare)
	for i := range homes {
		h := &homes[i]
		b := &budget{deadline: share(listed, len(homes)-i), bytes: cfg.BudgetBytes, clock: clock}
		h.files, h.unlisted = sessionFiles(h.harness, h.path, now.Add(-span), h.first, b)
	}
	since := now.Add(-span)
	for _, harness := range []string{Claude, Codex, Pi, Agy} {
		recorded := cfg.SessionFiles[harness]
		if len(recorded) == 0 {
			continue
		}
		first, configuredHomes := -1, 0
		fallback := -1
		var candidates []home
		sources := map[int]map[string]int{}
		for i := range homes {
			if homes[i].harness != harness {
				continue
			}
			if first < 0 {
				first = i
			}
			candidates = append(candidates, homes[i])
			configuredHomes++
			paths := make(map[string]int, len(homes[i].files))
			for j, f := range homes[i].files {
				paths[filepath.Clean(f.path)] = j
			}
			sources[i] = paths
		}
		independent := func() int {
			if fallback < 0 {
				homes = append(homes, home{harness: harness, first: func(string) bool { return false }})
				fallback = len(homes) - 1
				sources[fallback] = make(map[string]int)
			}
			return fallback
		}
		target := func(path string) int {
			if configuredHomes == 1 {
				return first
			}
			containing := -1
			for i := range candidates {
				rel, err := filepath.Rel(candidates[i].canonical, CanonicalHome(path))
				if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
					if containing >= 0 {
						return independent()
					}
					containing = i
				}
			}
			if containing < 0 {
				return independent()
			}
			h := candidates[containing]
			for i := range homes {
				if homes[i].harness == harness && homes[i].canonical == h.canonical {
					return i
				}
			}
			return independent()
		}
		for _, p := range recorded {
			var f *os.File
			var info os.FileInfo
			var reason string
			if reader != nil && reader.hasVersion(harness, p, clock()) {
				info, reason = recordedPath(p)
			} else {
				f, info, reason = openRecordedSessionFile(p)
			}
			if reason != "" {
				note := "recorded session_file skipped (" + reason + ")"
				diagnosticHome := first
				if diagnosticHome < 0 {
					diagnosticHome = independent()
				}
				if !slices.Contains(homes[diagnosticHome].notes, note) {
					homes[diagnosticHome].notes = append(homes[diagnosticHome].notes, note)
				}
				continue
			}
			// Physical deduplication precedes routing: a supplemental
			// alias of a listed file must not move its counted usage.
			deduplicated := false
			for i, paths := range sources {
				j, found := paths[p]
				if !found {
					j = slices.IndexFunc(homes[i].files, func(f file) bool { return os.SameFile(info, f.info) })
				}
				if j >= 0 {
					if harness == Pi {
						listed := &homes[i].files[j]
						listed.recordedPaths = append(listed.recordedPaths, p)
					}
					deduplicated = true
					break
				}
			}
			if deduplicated || info.ModTime().Before(since) {
				if f != nil {
					_ = f.Close()
				}
				continue
			}
			i := target(p)
			sources[i][p] = len(homes[i].files)
			fl := file{path: p, mtime: info.ModTime(), info: info, opened: f, recorded: true}
			if harness == Pi {
				fl.recordedPaths = []string{p}
			}
			homes[i].files = append(homes[i].files, fl)
		}
	}
	if reader != nil {
		listed := map[string]bool{}
		incomplete := map[string]bool{}
		for _, h := range homes {
			incomplete[h.harness] = incomplete[h.harness] || h.unlisted
			for _, f := range h.files {
				listed[f.path] = true
			}
		}
		if !incomplete[Claude] {
			dropMissing(reader.claude, listed)
		}
		if !incomplete[Codex] {
			dropMissing(reader.codex, listed)
		}
		if !incomplete[Pi] {
			dropMissing(reader.pi, listed)
		}
		if !incomplete[Agy] {
			dropMissing(reader.agy, listed)
		}
	}
	// Homes with fewer files read first, so the budget a small home leaves
	// passes on to the large ones.
	order := make([]int, len(homes))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool { return len(homes[order[i]].files) < len(homes[order[j]].files) })
	deadline := start.Add(cfg.BudgetWall)
	bytesLeft := cfg.BudgetBytes
	accounts := make([]Account, len(homes))
	stops := make(map[string]PiModelStop)
	for k, i := range order {
		h, left := homes[i], len(order)-k
		b := &budget{deadline: share(deadline, left), bytes: bytesLeft / int64(left), clock: clock}
		given := b.bytes
		acct := readHome(h.harness, h.path, h.files, now, eligible, mapping, h.first, b, reader, stops)
		cfg.Prices.normalizeSessions(acct.Sessions)
		for i := range acct.Sessions {
			s := &acct.Sessions[i]
			evs := s.events
			for j := range evs {
				counts, unresolved := cfg.Prices.price(evs[j])
				evs[j].Counts = counts
				if unresolved {
					acct.Unresolved++
					s.CoveragePartial = true
				}
			}
			for j := range s.turnEvents {
				s.turnEvents[j].Counts, _ = cfg.Prices.price(s.turnEvents[j])
			}
		}
		acct.Unlisted = h.unlisted
		acct.CoveragePartial = h.unlisted || acct.Read != acct.Files || acct.Skipped > 0
		accounts[i] = withDetail(acct, h.notes)
		bytesLeft -= given - max(b.bytes, 0)
	}
	if reader != nil {
		reader.trimCacheBytes(transcriptCacheByteLimit)
	}
	return Report{Now: now, PiModelStops: stops, Accounts: accounts, Declared: cfg.Accounts, PricesAsOf: cfg.Prices.AsOf}
}

func readHome(harness, home string, files []file, now time.Time, eligible Eligible, mapping Mapping, first func(string) bool, b *budget, reader *Reader, stops map[string]PiModelStop) Account {
	key := AccountKey(harness, "", home, "")
	acct := Account{Key: key, Harness: harness, Home: home}
	acct.Files = len(files)
	type keyed struct {
		f             file
		mapped, first bool
	}
	keys := make([]keyed, len(files))
	for i, f := range files {
		keys[i] = keyed{f: f, mapped: mappedPath(harness, f.path, mapping), first: first(f.path)}
	}
	sort.SliceStable(keys, func(i, j int) bool {
		if keys[i].mapped != keys[j].mapped {
			return keys[i].mapped
		}
		if keys[i].first != keys[j].first {
			return keys[i].first
		}
		return keys[i].f.mtime.After(keys[j].f.mtime)
	})
	for i, k := range keys {
		files[i] = k.f
	}
	if reader == nil {
		reader = &Reader{}
	}
	switch harness {
	case Claude:
		readClaude(&acct, files, now, eligible, b, reader.claude)
	case Codex:
		readCodex(&acct, files, now, eligible, b, reader.codex)
	case Pi:
		readPi(&acct, files, now, eligible, b, reader.pi, stops)
	case Agy:
		readAgy(&acct, files, now, mapping, b, reader.agy)
	}
	acct.ListedIDs = fileIDs(harness, files)
	acct.Listed = true
	return acct
}

// sessionFileID turns a session file path into the native session id of its
// harness: Claude Code files carry the session id directly (and a subagent
// file sits under <session-id>/subagents/), while Codex and pi put a time
// prefix before the id. Both listed ids and read-priority mapping use it.
func sessionFileID(harness, path string) string {
	if harness == Claude {
		if id := claudeSessionFileID(path); id != "" {
			return id
		}
		return strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}
	stem := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	switch harness {
	case Codex:
		return stripCodexTimePrefix(strings.TrimPrefix(stem, "rollout-"))
	case Pi:
		return stripPiTimePrefix(stem)
	case Agy:
		if filepath.Base(path) != "transcript.jsonl" {
			return ""
		}
		logsDir := filepath.Dir(path)
		sysDir := filepath.Dir(logsDir)
		convDir := filepath.Dir(sysDir)
		if filepath.Base(logsDir) != "logs" || filepath.Base(sysDir) != ".system_generated" || filepath.Base(filepath.Dir(convDir)) != "brain" {
			return ""
		}
		return filepath.Base(convDir)
	}
	return stem
}

// claudeSessionFileID returns the owning session for a Claude subagent
// transcript, or an empty string for a native session file.
func claudeSessionFileID(path string) string {
	return edge.ClaudeSubagentSession(path)
}

// claudeSubagentTranscript reports whether path is a direct or workflow child.
func claudeSubagentTranscript(path string) bool {
	return claudeSessionFileID(path) != ""
}

// stripCodexTimePrefix strips "YYYY-MM-DDTHH-MM-SS-" from a Codex rollout stem.
func stripCodexTimePrefix(s string) string {
	if len(s) > 20 && isStampDateTime(s[:19]) && s[19] == '-' {
		return s[20:]
	}
	return s
}

// stripPiTimePrefix strips "YYYY-MM-DDTHH-MM-SS[-mmm]Z_" from a pi session stem.
func stripPiTimePrefix(s string) string {
	prefix, rest, ok := strings.Cut(s, "_")
	if !ok || rest == "" || len(prefix) < 20 || prefix[len(prefix)-1] != 'Z' || !isStampDateTime(prefix[:19]) {
		return s
	}
	frac := prefix[19 : len(prefix)-1]
	if frac != "" && (frac[0] != '-' || len(frac) < 2 || !isASCIIAllDigits(frac[1:])) {
		return s
	}
	return rest
}

func isStampDateTime(s string) bool {
	return len(s) == 19 &&
		isASCIIAllDigits(s[0:4]) && s[4] == '-' &&
		isASCIIAllDigits(s[5:7]) && s[7] == '-' &&
		isASCIIAllDigits(s[8:10]) && s[10] == 'T' &&
		isASCIIAllDigits(s[11:13]) && s[13] == '-' &&
		isASCIIAllDigits(s[14:16]) && s[16] == '-' &&
		isASCIIAllDigits(s[17:19])
}

func isASCIIAllDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return len(s) > 0
}

// fileIDs lists the distinct native session ids of files, in listing order.
func fileIDs(harness string, files []file) []string {
	out := make([]string, 0, len(files))
	seen := make(map[string]bool, len(files))
	for _, f := range files {
		id := sessionFileID(harness, f.path)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// openRecordedSessionFile verifies a seat-recorded session_file fail-closed and
// opens it once with no-follow and non-blocking flags. Exact guarantee:
//   - By descriptor: the opened file is a regular file owned by the current
//     user and its leaf is not a symlink (O_NOFOLLOW + fstat on the open fd).
//   - By path check: the path is bounded (<=4096 bytes), clean, absolute, ends
//     in .jsonl, and a symlink anywhere else in the path or an unowned parent
//     directory is refused when seen at check time (EvalSymlinks + Lstat).
//   - Out of scope: a same-user process that swaps a parent directory during
//     the read is outside the guarantee, and such a process can already read
//     every file of the user.
func openRecordedSessionFile(p string) (*os.File, os.FileInfo, string) {
	if reason := recordedPathShape(p); reason != "" {
		return nil, nil, reason
	}
	f, reason := openRecordedNoFollow(p)
	if reason != "" {
		return nil, nil, reason
	}
	fail := func(why string) (*os.File, os.FileInfo, string) {
		_ = f.Close()
		return nil, nil, why
	}
	info, err := f.Stat()
	if err != nil {
		return fail("unreadable")
	}
	if !info.Mode().IsRegular() {
		return fail("not a regular file")
	}
	if !ownedByCurrentUser(info) {
		return fail("not owned by user")
	}
	linfo, reason := recordedPath(p)
	if reason != "" {
		return fail(reason)
	}
	if !os.SameFile(info, linfo) {
		return fail("file changed during check")
	}
	return f, info, ""
}

func recordedPathShape(p string) string {
	if len(p) > maxRecordedSessionFileBytes {
		return "path exceeds 4096 bytes"
	}
	if !filepath.IsAbs(p) {
		return "not an absolute path"
	}
	if filepath.Clean(p) != p {
		return "path is not clean"
	}
	if !strings.HasSuffix(p, ".jsonl") {
		return "not a .jsonl file"
	}
	return ""
}

func recordedPath(p string) (os.FileInfo, string) {
	if reason := recordedPathShape(p); reason != "" {
		return nil, reason
	}
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return nil, "unreadable"
	}
	if resolved != p {
		return nil, "symlink in path"
	}
	dirInfo, err := os.Lstat(filepath.Dir(p))
	if err != nil {
		return nil, "directory unreadable"
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 {
		return nil, "directory is a symlink"
	}
	if !dirInfo.IsDir() {
		return nil, "parent is not a directory"
	}
	if !ownedByCurrentUser(dirInfo) {
		return nil, "parent directory not owned by user"
	}
	info, err := os.Lstat(p)
	if err != nil {
		return nil, "file changed during check"
	}
	if !info.Mode().IsRegular() {
		return nil, "not a regular file"
	}
	if !ownedByCurrentUser(info) {
		return nil, "not owned by user"
	}
	return info, ""
}

func sameDirectory(a, b string) bool {
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	return err == nil && os.SameFile(ai, bi)
}

// withDetail says what an account's totals miss.
func withDetail(acct Account, notes []string) Account {
	acct.Detail = ""
	if acct.Read < acct.Files {
		acct.Detail = "partial: " + itoa(acct.Read) + " of " + itoa(acct.Files) + " files"
	}
	if acct.Unverified > 0 {
		acct.Detail = joinDetail(acct.Detail, itoa(acct.Unverified)+" files of an unverified version not counted")
	}
	if acct.Skipped > 0 {
		acct.Detail = joinDetail(acct.Detail, itoa(acct.Skipped)+" lines over 16 MiB not counted")
	}
	if acct.Unresolved > 0 {
		acct.Detail = joinDetail(acct.Detail, itoa(acct.Unresolved)+" usage events with unresolved request cost")
	}
	if acct.Unlisted {
		acct.Detail = joinDetail(acct.Detail, "session files not all listed")
	}
	for _, note := range notes {
		acct.Detail = joinDetail(acct.Detail, note)
	}
	return acct
}

// sessionFiles lists the account's session files written inside the span,
// by explicit pattern only: a literal segment is joined, never listed, so
// only the session directories are read. It reports unlisted when the
// budget stopped the listing or a directory or file could not be read.
// Directories first reports true for are listed first, so a listing the
// budget stops still holds the project's sessions.
func sessionFiles(harness, home string, since time.Time, first func(string) bool, b *budget) (out []file, unlisted bool) {
	var patterns [][]string
	switch harness {
	case Claude:
		patterns = [][]string{
			{"projects", "*", "*.jsonl"},
			{"projects", "*", "*", "subagents", "agent-*.jsonl"},
			{"projects", "*", "*", "subagents", "workflows", "*", "agent-*.jsonl"},
		}
	case Codex:
		patterns = [][]string{{"sessions", "*", "*", "*", "rollout-*.jsonl"}, {"archived_sessions", "rollout-*.jsonl"}}
	case Pi:
		patterns = [][]string{{"agent", "sessions", "*", "*.jsonl"}}
	case Agy:
		patterns = [][]string{{"brain", "*", ".system_generated", "logs", "transcript.jsonl"}}
	}
	for _, segs := range patterns {
		files, incomplete := listPattern(home, segs, since, first, b)
		out = append(out, files...)
		unlisted = unlisted || incomplete
		if b.spent() {
			return out, true
		}
	}
	return out, unlisted
}

// listBatch bounds how many directory entries are read between two budget
// checks, so one large directory cannot outrun the budget.
const listBatch = 256

// listPattern expands segs below root one directory level at a time,
// checking the budget before each directory, between batches of its
// entries, and before each file. A directory or file that exists but cannot
// be read or stat'ed leaves the listing incomplete. At each level the
// directories first reports true for go first, then the rest by name from
// the highest, so dated directories (Codex's year/month/day) go newest
// first. Directory mtimes do not order or skip anything: appending to a
// session file does not change its directory's mtime.
func listPattern(root string, segs []string, since time.Time, first func(string) bool, b *budget) ([]file, bool) {
	var out []file
	incomplete := false
	addFile := func(p string) {
		f, ok, err := spanFile(p, since)
		switch {
		case err != nil:
			incomplete = true
		case ok:
			out = append(out, f)
		}
	}
	type directory struct {
		path  string
		first bool
	}
	dirs := []directory{{path: root}}
	for i, seg := range segs {
		last := i == len(segs)-1
		var next []directory
		for _, entry := range dirs {
			d := entry.path
			if b.spent() {
				return out, true
			}
			if !strings.ContainsAny(seg, "*?[") {
				p := filepath.Join(d, seg)
				if last {
					addFile(p)
				} else {
					next = append(next, directory{path: p, first: first(p)})
				}
				continue
			}
			dir, err := os.Open(d)
			if err != nil {
				if !errors.Is(err, fs.ErrNotExist) {
					incomplete = true
				}
				continue
			}
			for {
				entries, err := dir.ReadDir(listBatch)
				for _, e := range entries {
					if ok, _ := filepath.Match(seg, e.Name()); !ok {
						continue
					}
					p := filepath.Join(d, e.Name())
					if !last {
						if e.IsDir() {
							next = append(next, directory{path: p, first: first(p)})
						}
						continue
					}
					if b.spent() {
						_ = dir.Close()
						return out, true
					}
					addFile(p)
				}
				if err != nil {
					if !errors.Is(err, io.EOF) {
						incomplete = true
					}
					break
				}
				if b.spent() {
					_ = dir.Close()
					return out, true
				}
			}
			_ = dir.Close()
		}
		sort.SliceStable(next, func(i, j int) bool {
			if next[i].first != next[j].first {
				return next[i].first
			}
			return next[i].path > next[j].path
		})
		dirs = next
	}
	return out, incomplete
}

// projectFirst reports whether a path lies in the session directory of one
// of this project's roots, so its sessions are listed and read before other
// projects'. Claude Code names a session directory after the working
// directory, with every character other than an ASCII letter or digit
// replaced by '-'; so the directory of a folder inside a root and that of a
// sibling folder named root plus "-" and more look alike, and only a root's
// own name matches. The name only orders the work: eligibility still comes
// from each file's recorded working directory, and a session under another
// name (a subfolder, a symlinked alias) is read after the others, never
// dropped. Other harnesses' session paths do not name the project.
func projectFirst(harness, home string, roots []string) func(string) bool {
	if harness != Claude || len(roots) == 0 {
		return func(string) bool { return false }
	}
	names := make(map[string]bool, 2*len(roots))
	for _, r := range roots {
		names[claudeDirName(r)] = true
		names[claudeDirName(canonical(r))] = true
	}
	projects := filepath.Join(home, "projects")
	return func(p string) bool {
		rel, err := filepath.Rel(projects, p)
		if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
			return false
		}
		dir, _, _ := strings.Cut(rel, string(filepath.Separator))
		return names[dir]
	}
}

func claudeDirName(p string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, p)
}

// spanFile is p when it is a regular file written inside the span. A file
// that vanished is not an error; one that cannot be stat'ed is.
func spanFile(p string, since time.Time) (file, bool, error) {
	info, err := os.Lstat(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return file{}, false, nil
		}
		return file{}, false, err
	}
	if !info.Mode().IsRegular() || info.ModTime().Before(since) {
		return file{}, false, nil
	}
	return file{path: p, mtime: info.ModTime(), info: info}, true, nil
}

// mappedPath reports whether a session file belongs to a mapped worker, so
// mapped workers' files and their subagents' are read first. A miss only
// changes the order.
func mappedPath(harness, path string, mapping Mapping) bool {
	if len(mapping) == 0 {
		return false
	}
	id := sessionFileID(harness, path)
	if id == "" {
		return false
	}
	_, ok := mapping[SessionRef{Harness: harness, ID: id}]
	return ok
}

// CanonicalHome resolves an existing home alias. Keep an absent configured
// home at its cleaned path, and a recorded-file-only source at the empty path.
func CanonicalHome(home string) string {
	if home == "" {
		return ""
	}
	return canonical(home)
}

func ProviderForHarness(harness string) string {
	switch harness {
	case Claude:
		return "anthropic"
	case Codex:
		return "openai"
	default:
		return harness
	}
}

// AccountKey names a known login, a physical provider home, or an explicit
// recorded-file source for which no harness home is configured.
func AccountKey(harness, provider, home, remote string) string {
	if provider == "" {
		provider = ProviderForHarness(harness)
	}
	if remote != "" {
		return provider + ":" + remote[:min(8, len(remote))]
	}
	if home == "" {
		return harness + ":recorded"
	}
	return provider + "@" + CanonicalHome(home)
}

// Counted reports whether any record of the session was counted.
func (s Session) Counted() bool { return len(s.events) > 0 }

// HasPrompts reports whether the session's records held any typed prompt.
func (s Session) HasPrompts() bool { return len(s.prompts) > 0 || s.promptsElsewhere }

// Totals sums events in the inclusive window [from, to].
func (s Session) Totals(from, to time.Time) (Counts, time.Time) {
	var c Counts
	var asOf time.Time
	for _, e := range s.events {
		if e.at.Before(from) || e.at.After(to) {
			continue
		}
		c = add(c, e.Counts)
		if e.at.After(asOf) {
			asOf = e.at
		}
	}
	return c, asOf
}

// ByModel sums events inside the inclusive window per model; "" holds the events
// whose record names no model.
func (s Session) ByModel(from, to time.Time) map[string]Counts {
	out := map[string]Counts{}
	for _, e := range s.events {
		if !e.at.Before(from) && !e.at.After(to) {
			out[e.model] = add(out[e.model], e.Counts)
		}
	}
	return out
}

// Last is the newest counted event of the session: the prompt size of its
// latest response, with its time. A session whose records were not counted
// has none.
func (s Session) Last() (Counts, time.Time) {
	if len(s.events) == 0 {
		return Counts{}, time.Time{}
	}
	last := s.events[0]
	for _, e := range s.events[1:] {
		if e.at.After(last.at) {
			last = e
		}
	}
	return last.Counts, last.at
}

// TurnPromptLimit bounds the prompts aggregated for one session and window.
// Totals and ByModel are not truncated.
const TurnPromptLimit = 10000

// Turns is what the session's typed prompts and the responses between them
// spent, from: doorbell turns and their cost, owner turns and their cost,
// and the median cost of one turn of each class. A turn is one prompt and
// every counted response of the session from that prompt's time up to the
// next prompt's time; responses before the first prompt belong to no turn
// and are counted in neither class. From is the oldest prompt read inside
// the window, so a face can say what the figures cover; it is zero when
// the session has no prompts. Prompts after to open no turn, and responses
// after to belong to no turn. Turns is nil when the window has no typed
// prompts: an old record with no prompt rows is not measured, not zero.
func (s Session) Turns(from, to time.Time) *Turns {
	if len(s.prompts) == 0 {
		return nil
	}
	out := &Turns{}
	sort.SliceStable(s.prompts, func(i, j int) bool { return s.prompts[i].at.Before(s.prompts[j].at) })
	start := sort.Search(len(s.prompts), func(i int) bool { return !s.prompts[i].at.Before(from) })
	end := sort.Search(len(s.prompts), func(i int) bool { return s.prompts[i].at.After(to) })
	if n := end - start; n > TurnPromptLimit {
		out.Truncated = n - TurnPromptLimit
		start = end - TurnPromptLimit
	}
	if start >= end {
		return nil
	}
	oldest := time.Time{}
	if s.turnEvents != nil {
		s.events = s.turnEvents
	}
	// Sort events once: they arrive in file order, which is timestamp
	// order in practice, and the single walk needs it.
	sort.SliceStable(s.events, func(i, j int) bool { return s.events[i].at.Before(s.events[j].at) })
	ei := sort.Search(len(s.events), func(i int) bool { return !s.events[i].at.Before(s.prompts[start].at) })
	for i := start; i < end; i++ {
		p := s.prompts[i]
		// From names what the two counted columns cover: an other row
		// bounds turns but starts no figure, so it moves From no more
		// than an uncounted response would.
		if p.class != promptOther && oldest.IsZero() {
			oldest = p.at
		}
		end := time.Time{}
		if i+1 < len(s.prompts) {
			end = s.prompts[i+1].at
		}
		var turn Turn
		for ; ei < len(s.events); ei++ {
			e := s.events[ei]
			if e.at.Before(p.at) {
				continue
			}
			if !end.IsZero() && !e.at.Before(end) {
				break
			}
			if !e.at.After(to) {
				turn.Counts = add(turn.Counts, e.Counts)
			}
		}
		switch p.class {
		case promptDoorbell:
			out.Doorbell.Turns++
			out.Doorbell.add(turn)
			out.DoorbellTurns = append(out.DoorbellTurns, turn)
		case promptOther:
			out.OtherTurns++
		default:
			out.Owner.Turns++
			out.Owner.add(turn)
			out.OwnerTurns = append(out.OwnerTurns, turn)
		}
	}
	if oldest.IsZero() && out.Truncated == 0 {
		return nil
	}
	if !oldest.IsZero() {
		out.From = oldest.UTC()
	}
	return out
}

// Turn is one turn-starting row and every counted response of the same
// session from its time up to the next row's time.
type Turn struct {
	Counts
}

// Turns reports what a session's turns spent per class, over one window.
// Doorbell turns are turns an AMQ wake line opened; owner turns are the
// rest a person typed. OtherTurns counts turn-starting rows the harness
// wrote itself (task notices, hook rows): they open turns whose spend
// stays in Total, and neither column counts them. Total holds the class's
// counts and cost. DoorbellMedian is the median cost of one doorbell turn,
// over the turns that have a price, and DoorbellPriced how many of them
// did. From is the oldest prompt read in the window: the figures cover
// nothing before it.
type Turns struct {
	Doorbell TurnClass
	Owner    TurnClass
	// OtherTurns is the count of other turn-starting rows in the window.
	OtherTurns int
	// Truncated is the number of older prompts omitted at the per-session
	// bound. These figures cover only the retained newest prompts.
	Truncated int
	// DoorbellTurns and OwnerTurns hold one entry per turn, its cost or
	// nil where no response in the turn had a price, for the medians.
	DoorbellTurns []Turn
	OwnerTurns    []Turn
	From          time.Time
}

// TurnClass is one prompt class's turns and what they spent.
type TurnClass struct {
	Turns int
	Counts
}

// Median keeps the native-cost meaning: harness cost when reported, or
// the established table-derived amount otherwise.
func (c TurnClass) Median(turns []Turn) (float64, bool) {
	return medianTurnCost(turns, func(t Counts) *float64 { return t.Cost })
}

// ListPriceMedian uses only the independent public comparison figure.
func (c TurnClass) ListPriceMedian(turns []Turn) (float64, bool) {
	return medianTurnCost(turns, Counts.ListPriceValue)
}

func medianTurnCost(turns []Turn, value func(Counts) *float64) (float64, bool) {
	var priced []float64
	for _, t := range turns {
		if cost := value(t.Counts); cost != nil {
			priced = append(priced, *cost)
		}
	}
	if len(priced) == 0 {
		return 0, false
	}
	sort.Float64s(priced)
	return (priced[(len(priced)-1)/2] + priced[len(priced)/2]) / 2, true
}

func (t *TurnClass) add(turn Turn) {
	t.Counts = add(t.Counts, turn.Counts)
}

func splitCacheWrite(total int64, fiveMin, oneHour *int64) (w5m, w1h, wUnk int64) {
	if total <= 0 {
		return 0, 0, 0
	}
	if oneHour != nil {
		w1h = min(max(*oneHour, 0), total)
	}
	if fiveMin != nil {
		w5m = min(max(*fiveMin, 0), total-w1h)
	}
	return w5m, w1h, total - w5m - w1h
}

// AddOptFloat sums two optional float64 pointers, returning nil when both are nil.
func AddOptFloat(a, b *float64) *float64 {
	if b == nil {
		return a
	}
	sum := *b
	if a != nil {
		sum += *a
	}
	return &sum
}

func add(a, b Counts) Counts {
	a.In += b.In
	a.CacheRead += b.CacheRead
	a.CacheWrite += b.CacheWrite
	a.CacheWrite5m += b.CacheWrite5m
	a.CacheWrite1h += b.CacheWrite1h
	a.CacheWriteUnknownTTL += b.CacheWriteUnknownTTL
	a.CacheWrite5mUnpriced += b.CacheWrite5mUnpriced
	a.CacheWrite1hUnpriced += b.CacheWrite1hUnpriced
	a.Out += b.Out
	a.Unpriced += b.Unpriced
	a.ListPriceUnpriced += b.ListPriceUnpriced
	if b.Cost != nil {
		sum := *b.Cost
		if a.Cost != nil {
			sum += *a.Cost
		}
		a.Cost = &sum
		a.CostKind = mergeKind(a.CostKind, b.CostKind)
	}
	if b.ListPrice != nil {
		sum := *b.ListPrice
		if a.ListPrice != nil {
			sum += *a.ListPrice
		}
		a.ListPrice = &sum
		a.ListPriceKind = mergeKind(a.ListPriceKind, b.ListPriceKind)
	}
	a.CacheWrite5mListPrice = AddOptFloat(a.CacheWrite5mListPrice, b.CacheWrite5mListPrice)
	a.CacheWrite1hListPrice = AddOptFloat(a.CacheWrite1hListPrice, b.CacheWrite1hListPrice)
	return a
}

// Add sums two totals, merging their cost kinds.
func Add(a, b Counts) Counts { return add(a, b) }

func mergeKind(a, b string) string {
	switch {
	case a == "" || a == b:
		return b
	case b == "":
		return a
	}
	return "mixed estimates and billed"
}

func joinDetail(a, b string) string {
	if a == "" {
		return b
	}
	return a + "; " + b
}

func itoa(n int) string { return strconv.Itoa(n) }

// sortedSessions lists sessions by id, so every face is deterministic.
func sortedSessions(m map[string]*Session) []Session {
	out := make([]Session, 0, len(m))
	for _, s := range m {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
