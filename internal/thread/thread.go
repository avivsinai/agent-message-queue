package thread

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Entry is a thread message entry.
type Entry struct {
	ID           string         `json:"id"`
	From         string         `json:"from"`
	To           []string       `json:"to"`
	Thread       string         `json:"thread"`
	Subject      string         `json:"subject"`
	Created      string         `json:"created"`
	Body         string         `json:"body,omitempty"`
	Priority     string         `json:"priority,omitempty"`
	Kind         string         `json:"kind,omitempty"`
	Labels       []string       `json:"labels,omitempty"`
	Refs         []string       `json:"refs,omitempty"`
	ReplyTo      string         `json:"reply_to,omitempty"`
	ReplyProject string         `json:"reply_project,omitempty"`
	FromProject  string         `json:"from_project,omitempty"`
	ReplyBy      string         `json:"reply_by,omitempty"`
	NewsBy       string         `json:"news_by,omitempty"`
	Context      map[string]any `json:"context,omitempty"`
	// Notify is the message's delivery intent, wake or passive; empty is
	// the wake default.
	Notify string `json:"notify,omitempty"`
	// ContextError records the first repeated context key the message's raw
	// frontmatter held, empty when none; the read that decoded the header
	// from file bytes recorded it. Additive JSON: older readers ignore it.
	ContextError string    `json:"context_error,omitempty"`
	RawTime      time.Time `json:"-"`
	// Occurrences lists every copy of the message that a scan saw. Only
	// CollectAll fills it.
	Occurrences []Occurrence `json:"-"`
}

// CachedHeader is one previously decoded message header and the complete
// file version from which it was read. It is advisory data, not authority.
type CachedHeader struct {
	Header  format.Header
	Version fsq.FileVersion
}

// HeaderCache supplies turn-advice headers by root-relative message path.
// A missing entry falls back to the ordinary reader. CollectAll preserves
// its duplicate-filename shortcut before consulting the cache.
type HeaderCache interface {
	Header(path string) (CachedHeader, bool)
}

// CollectAllCached is CollectAll with advisory cached headers for first
// copies. Every cache hit still requires a matching settled current version.
func CollectAllCached(roots []ScanRoot, cutoff time.Time, cache HeaderCache, onError func(path string, err error) error) (ScanResult, error) {
	return collectAll(roots, cutoff, nil, cache, onError)
}

// KnownEntry contains the immutable header fields used to list and order threads.
type KnownEntry struct {
	ID      string `json:"id"`
	Thread  string `json:"thread"`
	Created string `json:"created"`
}

// Valid reports whether the entry names an exact message file and a thread.
func (k KnownEntry) Valid() bool {
	return k.ID != "" && strings.TrimSpace(k.ID) == k.ID &&
		fsq.ValidateMessageFilename(k.ID+".md") == nil && strings.TrimSpace(k.Thread) != ""
}

// Occurrence is one copy of a message in a mailbox directory.
type Occurrence struct {
	Session string          // session of the queue root that holds the copy; empty for a base root
	Agent   string          // agent handle that owns the mailbox
	Dir     fsq.MailboxLeaf // inbox/new, inbox/cur, or outbox/sent
	Path    string
	// Version is the settled file identity observed before the first copy
	// was read. Later duplicate copies do not read the file and have no version.
	Version fsq.FileVersion
}

// ScanRoot names one queue root for CollectAll and ReadByID. Session is
// empty for a base root.
type ScanRoot struct {
	Session string
	Root    string
	// Agents limits the scan when non-nil. Nil scans every mailbox.
	Agents []string
	// CountReads enables the HeaderReads operational count.
	CountReads bool `json:"-"`
	// SkipUnread gives a mailbox folder that cannot be listed to onError,
	// as a file whose header cannot be read, and scans the others. Without it
	// such a folder aborts the scan: only a caller that reports the gap, and
	// never takes a missing message as proof, sets it.
	SkipUnread bool `json:"-"`
}

// ScanResult is the result of CollectAll.
type ScanResult struct {
	// Entries holds one record per message id, ordered by created then id.
	Entries []Entry
	// Pruned counts, per session, the files skipped unread because their
	// name stamp is older than the cutoff.
	Pruned map[string]int
	// HeaderReads counts message files actually opened for a header read
	// when the scan root enables CountReads.
	HeaderReads int `json:"-"`
}

// EntryFromHeader is the entry of one message header, with no copies.
func EntryFromHeader(header format.Header) Entry {
	entry := Entry{
		ID:           header.ID,
		Refs:         header.Refs,
		From:         header.From,
		To:           header.To,
		Thread:       header.Thread,
		Subject:      header.Subject,
		Created:      header.Created,
		Priority:     header.Priority,
		Kind:         header.Kind,
		Labels:       header.Labels,
		ReplyTo:      header.ReplyTo,
		ReplyProject: header.ReplyProject,
		FromProject:  header.FromProject,
		Context:      header.Context,
		Notify:       header.Notify,
		ContextError: header.ContextError,
		ReplyBy:      header.ReplyBy,
		NewsBy:       header.NewsBy,
	}
	if ts, err := time.Parse(time.RFC3339Nano, header.Created); err == nil {
		entry.RawTime = ts
	}
	return entry
}

func (e Entry) GetCreated() string {
	return e.Created
}

func (e Entry) GetID() string {
	return e.ID
}

func (e Entry) GetRawTime() time.Time {
	return e.RawTime
}

// Collect scans agent mailboxes and returns messages for a thread.
// onError is called when a message cannot be parsed; returning a non-nil error aborts the scan.
func Collect(root, threadID string, agents []string, includeBody bool, onError func(path string, err error) error) ([]Entry, error) {
	listed, err := listCollect(root, agents)
	if err != nil {
		return nil, err
	}
	return readCollect(listed, threadID, includeBody, onError)
}

type listedCopy struct {
	root       string
	occurrence Occurrence
}

func listCollect(root string, agents []string) ([]listedCopy, error) {
	leaves := []fsq.MailboxLeaf{fsq.MailboxInboxNew, fsq.MailboxInboxCur, fsq.MailboxOutboxSent}
	var listed []listedCopy
	for _, agent := range agents {
		for _, leaf := range leaves {
			dir := fsq.AgentMailboxPath(root, agent, leaf)
			files, err := os.ReadDir(dir)
			if err != nil {
				if os.IsNotExist(err) {
					continue
				}
				return nil, err
			}
			for _, file := range files {
				if file.IsDir() {
					continue
				}
				name := file.Name()
				if strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".md") {
					continue
				}
				listed = append(listed, listedCopy{
					root:       root,
					occurrence: Occurrence{Agent: agent, Dir: leaf, Path: filepath.Join(dir, name)},
				})
			}
		}
	}
	return listed, nil
}

func readCollect(listed []listedCopy, threadID string, includeBody bool, onError func(path string, err error) error) ([]Entry, error) {
	entries := []Entry{}
	settled := make(map[string]struct{})
	var chains [][]listedCopy
	chainByName := make(map[string]int, len(listed))
	for _, item := range listed {
		filenameID := strings.TrimSuffix(filepath.Base(item.occurrence.Path), ".md")
		if idx, ok := chainByName[filenameID]; ok {
			chains[idx] = append(chains[idx], item)
			continue
		}
		chainByName[filenameID] = len(chains)
		chains = append(chains, []listedCopy{item})
	}
	readPath := func(path string) (bool, error) {
		header, err := format.ReadHeaderFile(path)
		if err != nil {
			return false, err
		}
		if _, ok := settled[header.ID]; ok {
			return true, nil
		}
		if header.Thread != threadID {
			settled[header.ID] = struct{}{}
			return true, nil
		}
		entry := EntryFromHeader(header)
		// Only messages in the thread have their bodies read.
		if includeBody {
			msg, err := format.ReadMessageFile(path)
			if err != nil {
				return false, err
			}
			entry = EntryFromHeader(msg.Header)
			entry.Body = msg.Body
		}
		settled[header.ID] = struct{}{}
		entries = append(entries, entry)
		return true, nil
	}
	for _, chain := range chains {
		err := resolveListedCopies(
			chain,
			func(item listedCopy) (string, Occurrence) { return item.root, item.occurrence },
			func(_ int, item listedCopy) (bool, error) {
				filenameID := strings.TrimSuffix(filepath.Base(item.occurrence.Path), ".md")
				if _, ok := settled[filenameID]; ok {
					return true, nil
				}
				return readPath(item.occurrence.Path)
			},
			func(_ string, cur Occurrence) (bool, error) {
				return readPath(cur.Path)
			},
			onError,
		)
		if err != nil {
			return nil, err
		}
	}

	format.SortByTimestamp(entries)

	return entries, nil
}

// inboxCurFallback returns the inbox/cur occurrence for a vanished inbox/new
// copy of the same agent, or false when the copy was not in inbox/new.
func inboxCurFallback(root string, occ Occurrence) (Occurrence, bool) {
	if occ.Dir != fsq.MailboxInboxNew {
		return Occurrence{}, false
	}
	cur := occ
	cur.Dir = fsq.MailboxInboxCur
	cur.Path = filepath.Join(fsq.AgentInboxCur(root, occ.Agent), filepath.Base(occ.Path))
	cur.Version = fsq.FileVersion{}
	return cur, true
}

// resolveListedCopies visits listed copies of one message filename in order.
// When opening a listed copy fails solely because the file no longer exists
// (os.ErrNotExist), it tries any other listed copies first; if none resolve
// the message, it tries the matching inbox/cur path for each vanished
// inbox/new copy not already listed; if still absent, the message is omitted
// without error. Any other error is reported through onError (or returned when
// onError is nil).
func resolveListedCopies[T any](
	chain []T,
	metaOf func(T) (root string, occ Occurrence),
	visit func(idx int, item T) (resolved bool, err error),
	visitCurFallback func(root string, cur Occurrence) (resolved bool, err error),
	onError func(path string, err error) error,
) error {
	type vanished struct {
		root string
		occ  Occurrence
	}
	var vanishedNew []vanished
	listedPaths := make(map[string]struct{}, len(chain))
	for _, item := range chain {
		_, occ := metaOf(item)
		listedPaths[occ.Path] = struct{}{}
	}
	anyResolved := false
	for i, item := range chain {
		resolved, err := visit(i, item)
		if err != nil {
			root, occ := metaOf(item)
			if errors.Is(err, os.ErrNotExist) {
				if occ.Dir == fsq.MailboxInboxNew {
					vanishedNew = append(vanishedNew, vanished{root: root, occ: occ})
				}
				continue
			}
			if onError == nil {
				return fmt.Errorf("parse message %s: %w", occ.Path, err)
			}
			if cbErr := onError(occ.Path, err); cbErr != nil {
				return cbErr
			}
			continue
		}
		if resolved {
			anyResolved = true
		}
	}
	if anyResolved {
		return nil
	}
	for _, v := range vanishedNew {
		cur, ok := inboxCurFallback(v.root, v.occ)
		if !ok {
			continue
		}
		if _, alreadyListed := listedPaths[cur.Path]; alreadyListed {
			continue
		}
		listedPaths[cur.Path] = struct{}{}
		resolved, err := visitCurFallback(v.root, cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if onError == nil {
				return fmt.Errorf("parse message %s: %w", cur.Path, err)
			}
			if cbErr := onError(cur.Path, err); cbErr != nil {
				return cbErr
			}
			continue
		}
		if resolved {
			return nil
		}
	}
	return nil
}

// scanReadConcurrency bounds the concurrent header reads in one CollectAll
// scan. The scan is I/O-bound (open, read, lstat per message file), so a
// small pool overlaps syscall latency without exhausting file descriptors
// on large fleets.
const scanReadConcurrency = 16

// CollectAll reads the header of every message under roots, in every thread
// and every agent mailbox, and returns one record per message id with every
// copy it saw. A file whose name starts with an id stamp older than cutoff is
// counted in Pruned and never opened; a zero cutoff reads every file. Bodies
// are never decoded. onError is called for a file whose header cannot be
// read, and for a folder that cannot be listed in a root with SkipUnread;
// returning a non-nil error aborts the scan.
// With known entries, standard-named regular copies supply just the listing
// fields. Only observed copies enter the result. Full-header consumers pass nil.
func CollectAll(roots []ScanRoot, cutoff time.Time, known map[string]KnownEntry, onError func(path string, err error) error) (ScanResult, error) {
	return collectAll(roots, cutoff, known, nil, onError)
}

type pendingRead struct {
	root       string
	occurrence Occurrence
	dupes      []*pendingRead
	path       string
	rel        string
	isRegular  bool
	known      KnownEntry
	knownOK    bool
	prepared   bool
	countReads bool
	cached     CachedHeader
	cachedOK   bool
	header     format.Header
	err        error
}

type listedScan struct {
	pending []*pendingRead
	pruned  map[string]int
}

func collectAll(roots []ScanRoot, cutoff time.Time, known map[string]KnownEntry, cache HeaderCache, onError func(path string, err error) error) (ScanResult, error) {
	listed, err := listAll(roots, cutoff, onError)
	if err != nil {
		return ScanResult{}, err
	}
	return readAll(listed, known, cache, onError)
}

func listAll(roots []ScanRoot, cutoff time.Time, onError func(path string, err error) error) (listedScan, error) {
	listed := listedScan{pruned: map[string]int{}}
	leaves := []fsq.MailboxLeaf{fsq.MailboxInboxNew, fsq.MailboxInboxCur, fsq.MailboxOutboxSent}
	byName := make(map[string]*pendingRead)
	for _, scanRoot := range roots {
		agents := scanRoot.Agents
		if agents == nil {
			var err error
			agents, err = fsq.ListAgents(scanRoot.Root)
			if err != nil {
				if os.IsNotExist(err) {
					continue
				}
				return listedScan{}, err
			}
		}
		for _, agent := range agents {
			for _, leaf := range leaves {
				dir := fsq.AgentMailboxPath(scanRoot.Root, agent, leaf)
				files, err := os.ReadDir(dir)
				if err != nil {
					if os.IsNotExist(err) {
						continue
					}
					if !scanRoot.SkipUnread || onError == nil {
						return listedScan{}, err
					}
					if cbErr := onError(dir, err); cbErr != nil {
						return listedScan{}, cbErr
					}
					continue
				}
				for _, file := range files {
					name := file.Name()
					if file.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".md") {
						continue
					}
					if stamp, ok := format.IDTime(name); ok && !cutoff.IsZero() && stamp.Before(cutoff) {
						listed.pruned[scanRoot.Session]++
						continue
					}
					path := filepath.Join(dir, name)
					occurrence := Occurrence{Session: scanRoot.Session, Agent: agent, Dir: leaf, Path: path}
					// Every copy of a message is named <id>.md, so a copy of an
					// id already read is recorded without opening it again.
					filenameID := strings.TrimSuffix(name, ".md")
					pr := &pendingRead{root: scanRoot.Root, occurrence: occurrence, path: path, isRegular: file.Type().IsRegular(), countReads: scanRoot.CountReads}
					pr.rel, _ = filepath.Rel(scanRoot.Root, path)
					if slot, ok := byName[filenameID]; ok {
						slot.dupes = append(slot.dupes, pr)
						continue
					}
					byName[filenameID] = pr
					listed.pending = append(listed.pending, pr)
				}
			}
		}
	}
	return listed, nil
}

func readAll(listed listedScan, known map[string]KnownEntry, cache HeaderCache, onError func(path string, err error) error) (ScanResult, error) {
	result := ScanResult{Entries: []Entry{}, Pruned: listed.pruned}
	if result.Pruned == nil {
		result.Pruned = map[string]int{}
	}
	var headerReads atomic.Int64
	byID := make(map[string]int, len(listed.pending))
	// The walk is serial and deterministic: roots, agents, leaves, files in
	// the same order as a serial read, so occurrence order and the
	// duplicate-filename shortcut are unchanged. Only the per-file header
	// reads run concurrently: each read is pure I/O with no shared state,
	// and its result lands in an indexed slot. Assembly replays the slots
	// in walk order. If a first copy fails, its duplicates are read lazily
	// until one succeeds, preserving the serial scan's recovery behavior.
	read := func(pr *pendingRead) {
		if !pr.prepared {
			pr.prepared = true
			filenameID := strings.TrimSuffix(filepath.Base(pr.path), ".md")
			if k, ok := known[filenameID]; ok && pr.isRegular {
				pr.known, pr.knownOK = k, true
			} else if cached, ok := cachedHeader(cache, pr.rel, pr.path); ok && pr.isRegular {
				pr.cached, pr.cachedOK = cached, true
			}
		}
		switch {
		case pr.knownOK:
			pr.header = format.Header{ID: pr.known.ID, Thread: pr.known.Thread, Created: pr.known.Created}
		case pr.cachedOK:
			pr.header = pr.cached.Header
			// The cache hit was validated against the current settled
			// version by cachedHeader; retain it for persistence.
			pr.occurrence.Version = pr.cached.Version
		default:
			if pr.countReads {
				headerReads.Add(1)
			}
			version, stable, versionErr := fsq.LstatVersion(pr.path, time.Now())
			if stable && versionErr == nil && pr.isRegular {
				pr.occurrence.Version = version
			}
			pr.header, pr.err = format.ReadHeaderFile(pr.path)
		}
	}
	readHeaderSlots := func(slots []*pendingRead) {
		// Bounded worker pool: header reads are independent pure I/O, so
		// concurrency only overlaps syscall latency (the dominant cost on
		// a loaded or scanned filesystem); results stay in walk order.
		workers := scanReadConcurrency
		if len(slots) < workers {
			workers = len(slots)
		}
		if workers <= 1 {
			for _, pr := range slots {
				read(pr)
			}
			return
		}
		var wg sync.WaitGroup
		next := make(chan *pendingRead)
		wg.Add(workers)
		for i := 0; i < workers; i++ {
			go func() {
				defer wg.Done()
				for pr := range next {
					read(pr)
				}
			}()
		}
		for _, pr := range slots {
			next <- pr
		}
		close(next)
		wg.Wait()
	}
	recordEntry := func(pr *pendingRead) {
		if idx, ok := byID[pr.header.ID]; ok {
			result.Entries[idx].Occurrences = append(result.Entries[idx].Occurrences, pr.occurrence)
			return
		}
		entry := EntryFromHeader(pr.header)
		entry.Occurrences = []Occurrence{pr.occurrence}
		byID[pr.header.ID] = len(result.Entries)
		result.Entries = append(result.Entries, entry)
	}
	readHeaderSlots(listed.pending)
	for _, first := range listed.pending {
		chain := append([]*pendingRead{first}, first.dupes...)
		err := resolveListedCopies(
			chain,
			func(pr *pendingRead) (string, Occurrence) { return pr.root, pr.occurrence },
			func(i int, pr *pendingRead) (bool, error) {
				filenameID := strings.TrimSuffix(filepath.Base(pr.path), ".md")
				// Once this filename has produced an entry, later copies were
				// never opened by the serial scan: record them without errors
				// or file versions, even if a speculative read was attempted.
				if idx, ok := byID[filenameID]; ok {
					occurrence := pr.occurrence
					occurrence.Version = fsq.FileVersion{}
					result.Entries[idx].Occurrences = append(result.Entries[idx].Occurrences, occurrence)
					return true, nil
				}
				if i > 0 {
					read(pr)
				}
				if pr.err != nil {
					return false, pr.err
				}
				recordEntry(pr)
				return true, nil
			},
			func(root string, cur Occurrence) (bool, error) {
				info, lstatErr := os.Lstat(cur.Path)
				curPR := &pendingRead{
					root:       root,
					occurrence: cur,
					path:       cur.Path,
					isRegular:  lstatErr == nil && info.Mode().IsRegular(),
					countReads: first.countReads,
				}
				curPR.rel, _ = filepath.Rel(root, cur.Path)
				read(curPR)
				if curPR.err != nil {
					return false, curPR.err
				}
				recordEntry(curPR)
				return true, nil
			},
			onError,
		)
		if err != nil {
			return ScanResult{}, err
		}
	}
	format.SortByTimestamp(result.Entries)
	result.HeaderReads = int(headerReads.Load())
	return result, nil
}

func cachedHeader(cache HeaderCache, rel, path string) (CachedHeader, bool) {
	if cache == nil || relErrInvalid(rel) {
		return CachedHeader{}, false
	}
	cached, ok := cache.Header(filepath.ToSlash(rel))
	if !ok {
		return CachedHeader{}, false
	}
	version, stable, err := fsq.LstatVersion(path, time.Now())
	return cached, stable && err == nil && version == cached.Version && version.Fields().Exists
}

func relErrInvalid(rel string) bool {
	return rel == "" || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel)
}

// ReadByID reads the header of message id by its file name, <id>.md, from
// the inbox and sent directories of agents in each root. It lists no
// directory and ignores the cutoff. It returns one record with every copy it
// found; ok is false when no readable copy exists. An invalid id or handle
// is never joined into a path.
func ReadByID(roots []ScanRoot, agents []string, id string) (Entry, bool) {
	name := id + ".md"
	if fsq.ValidateMessageFilename(name) != nil {
		return Entry{}, false
	}
	leaves := []fsq.MailboxLeaf{fsq.MailboxInboxNew, fsq.MailboxInboxCur, fsq.MailboxOutboxSent}
	var entry Entry
	found := false
	for _, scanRoot := range roots {
		for _, agent := range agents {
			if fsq.ValidateHandle(agent) != nil {
				continue
			}
			for _, leaf := range leaves {
				path := filepath.Join(fsq.AgentMailboxPath(scanRoot.Root, agent, leaf), name)
				occurrence := Occurrence{Session: scanRoot.Session, Agent: agent, Dir: leaf, Path: path}
				if found {
					if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
						entry.Occurrences = append(entry.Occurrences, occurrence)
					}
					continue
				}
				header, err := format.ReadHeaderFile(path)
				if err != nil || header.ID != id {
					continue
				}
				entry = EntryFromHeader(header)
				entry.Occurrences = []Occurrence{occurrence}
				found = true
			}
		}
	}
	return entry, found
}
