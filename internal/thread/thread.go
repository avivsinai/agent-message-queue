package thread

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
}

// ScanRoot names one queue root for CollectAll and ReadByID. Session is
// empty for a base root.
type ScanRoot struct {
	Session string
	Root    string
}

// ScanResult is the result of CollectAll.
type ScanResult struct {
	// Entries holds one record per message id, ordered by created then id.
	Entries []Entry
	// Pruned counts, per session, the files skipped unread because their
	// name stamp is older than the cutoff.
	Pruned map[string]int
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
	entries := []Entry{}
	settled := make(map[string]struct{})
	for _, agent := range agents {
		dirs := []string{
			fsq.AgentInboxNew(root, agent),
			fsq.AgentInboxCur(root, agent),
			fsq.AgentOutboxSent(root, agent),
		}
		for _, dir := range dirs {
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
				if _, ok := settled[strings.TrimSuffix(name, ".md")]; ok {
					continue
				}
				path := filepath.Join(dir, name)
				header, err := format.ReadHeaderFile(path)
				if err != nil {
					if onError == nil {
						return nil, fmt.Errorf("parse message %s: %w", path, err)
					}
					if cbErr := onError(path, err); cbErr != nil {
						return nil, cbErr
					}
					continue
				}
				if _, ok := settled[header.ID]; ok {
					continue
				}
				if header.Thread != threadID {
					settled[header.ID] = struct{}{}
					continue
				}
				entry := EntryFromHeader(header)
				// Only messages in the thread have their bodies read.
				if includeBody {
					msg, err := format.ReadMessageFile(path)
					if err != nil {
						if onError == nil {
							return nil, fmt.Errorf("parse message %s: %w", path, err)
						}
						if cbErr := onError(path, err); cbErr != nil {
							return nil, cbErr
						}
						continue
					}
					entry = EntryFromHeader(msg.Header)
					entry.Body = msg.Body
				}
				settled[header.ID] = struct{}{}
				entries = append(entries, entry)
			}
		}
	}

	format.SortByTimestamp(entries)

	return entries, nil
}

// CollectAll reads the header of every message under roots, in every thread
// and every agent mailbox, and returns one record per message id with every
// copy it saw. A file whose name starts with an id stamp older than cutoff is
// counted in Pruned and never opened; a zero cutoff reads every file. Bodies
// are never decoded. onError is called for a file whose header cannot be
// read; returning a non-nil error aborts the scan.
// With known entries, standard-named regular copies supply just the listing
// fields. Only observed copies enter the result. Full-header consumers pass nil.
func CollectAll(roots []ScanRoot, cutoff time.Time, known map[string]KnownEntry, onError func(path string, err error) error) (ScanResult, error) {
	result := ScanResult{Entries: []Entry{}, Pruned: map[string]int{}}
	byID := make(map[string]int)
	leaves := []fsq.MailboxLeaf{fsq.MailboxInboxNew, fsq.MailboxInboxCur, fsq.MailboxOutboxSent}
	for _, scanRoot := range roots {
		agents, err := fsq.ListAgents(scanRoot.Root)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return ScanResult{}, err
		}
		for _, agent := range agents {
			for _, leaf := range leaves {
				dir := fsq.AgentMailboxPath(scanRoot.Root, agent, leaf)
				files, err := os.ReadDir(dir)
				if err != nil {
					if os.IsNotExist(err) {
						continue
					}
					return ScanResult{}, err
				}
				for _, file := range files {
					name := file.Name()
					if file.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".md") {
						continue
					}
					if stamp, ok := format.IDTime(name); ok && !cutoff.IsZero() && stamp.Before(cutoff) {
						result.Pruned[scanRoot.Session]++
						continue
					}
					path := filepath.Join(dir, name)
					occurrence := Occurrence{Session: scanRoot.Session, Agent: agent, Dir: leaf, Path: path}
					// Every copy of a message is named <id>.md, so a copy of an
					// id already read is recorded without opening it again.
					filenameID := strings.TrimSuffix(name, ".md")
					if idx, ok := byID[filenameID]; ok {
						result.Entries[idx].Occurrences = append(result.Entries[idx].Occurrences, occurrence)
						continue
					}
					var header format.Header
					var err error
					if k, ok := known[filenameID]; ok && file.Type().IsRegular() {
						header = format.Header{ID: k.ID, Thread: k.Thread, Created: k.Created}
					} else {
						header, err = format.ReadHeaderFile(path)
					}
					if err != nil {
						if onError == nil {
							return ScanResult{}, fmt.Errorf("parse message %s: %w", path, err)
						}
						if cbErr := onError(path, err); cbErr != nil {
							return ScanResult{}, cbErr
						}
						continue
					}
					if idx, ok := byID[header.ID]; ok {
						result.Entries[idx].Occurrences = append(result.Entries[idx].Occurrences, occurrence)
						continue
					}
					entry := EntryFromHeader(header)
					entry.Occurrences = []Occurrence{occurrence}
					byID[header.ID] = len(result.Entries)
					result.Entries = append(result.Entries, entry)
				}
			}
		}
	}
	format.SortByTimestamp(result.Entries)
	return result, nil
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
