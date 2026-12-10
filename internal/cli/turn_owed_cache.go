package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const (
	turnOwedCacheVersion    = 1
	turnOwedCacheMaxBytes   = 16 << 20
	turnOwedCacheMaxRecords = 32768
)

type turnOwedCacheDocument struct {
	Version int                            `json:"version"`
	Root    string                         `json:"root"`
	RootID  string                         `json:"root_id"`
	Session string                         `json:"session"`
	Handle  string                         `json:"handle"`
	Records map[string]turnOwedCacheRecord `json:"records"`
}

type turnOwedCacheRecord struct {
	Header  format.Header         `json:"header"`
	Version fsq.FileVersionFields `json:"version"`
	Mailbox fsq.FileVersionFields `json:"mailbox"`
}

type turnOwedHeaderCache struct {
	root     *fsq.DeliveryRoot
	path     string
	rootPath string
	rootID   string
	session  string
	handle   string
	records  map[string]turnOwedCacheRecord
}

func loadTurnOwedHeaderCache(root *fsq.DeliveryRoot, rootPath, session, handle string) *turnOwedHeaderCache {
	cache := &turnOwedHeaderCache{root: root, rootPath: rootPath, session: session, handle: handle, records: map[string]turnOwedCacheRecord{}}
	if fsq.ValidateHandle(handle) != nil {
		return cache
	}
	cache.path = filepath.ToSlash(filepath.Join("extensions", "thread-turn-cache", handle, "v1.json"))
	cache.rootID, _ = resolveTreeIdentityToken(rootPath)
	if cache.rootID == "" || verifyTreeIdentityToken(rootPath, cache.rootID) != TreeRelationSame {
		cache.rootID = ""
		return cache
	}
	file, info, err := root.OpenRegularNoFollow(cache.path)
	if err != nil {
		return cache
	}
	defer func() { _ = file.Close() }()
	if info.Size() > turnOwedCacheMaxBytes {
		return cache
	}
	data, err := io.ReadAll(io.LimitReader(file, turnOwedCacheMaxBytes+1))
	if err != nil || len(data) > turnOwedCacheMaxBytes {
		return cache
	}
	var document turnOwedCacheDocument
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&document); err != nil || decoder.Decode(&struct{}{}) != io.EOF {
		return cache
	}
	if document.Version != turnOwedCacheVersion || document.Root != rootPath || document.RootID != cache.rootID || document.Session != session || document.Handle != handle || len(document.Records) > turnOwedCacheMaxRecords {
		return cache
	}
	for path, record := range document.Records {
		if !validTurnOwedCachePath(path) || record.Header.ID == "" || record.Header.ID != strings.TrimSuffix(filepath.Base(path), ".md") || !record.Version.Complete() || !record.Mailbox.Complete() || !record.Version.Exists || !record.Mailbox.Exists {
			return cache
		}
	}
	cache.records = document.Records
	return cache
}

func validTurnOwedCachePath(path string) bool {
	if path == "" || filepath.IsAbs(path) || path != filepath.ToSlash(filepath.Clean(path)) || strings.HasPrefix(path, "../") {
		return false
	}
	parts := strings.Split(path, "/")
	return len(parts) == 5 && parts[0] == "agents" && fsq.ValidateHandle(parts[1]) == nil && (parts[2] == "inbox" && (parts[3] == "new" || parts[3] == "cur") || parts[2] == "outbox" && parts[3] == "sent") && fsq.ValidateMessageFilename(parts[4]) == nil
}

func (c *turnOwedHeaderCache) Header(path string) (thread.CachedHeader, bool) {
	record, ok := c.records[path]
	if !ok {
		return thread.CachedHeader{}, false
	}
	mailboxPath := filepath.Dir(path)
	version, stable, err := fsq.LstatVersion(filepath.Join(c.rootPath, filepath.FromSlash(mailboxPath)), time.Now())
	cachedMailbox, mailboxOK := fsq.FileVersionFromFields(record.Mailbox)
	cachedVersion, versionOK := fsq.FileVersionFromFields(record.Version)
	if err != nil || !stable || !mailboxOK || !versionOK || cachedMailbox != version {
		return thread.CachedHeader{}, false
	}
	return thread.CachedHeader{Header: record.Header, Version: cachedVersion}, true
}

func (c *turnOwedHeaderCache) Store(scan thread.ScanResult) {
	if c.rootID == "" || c.path == "" || len(scan.Entries) > turnOwedCacheMaxRecords {
		return
	}
	records := make(map[string]turnOwedCacheRecord, len(scan.Entries))
	for _, entry := range scan.Entries {
		for index, occurrence := range entry.Occurrences {
			// Only the first occurrence supplies the decoded entry. Later
			// copies retain CollectAll's no-open duplicate shortcut.
			if index > 0 || occurrence.Session != c.session {
				continue
			}
			rel, err := filepath.Rel(c.rootPath, occurrence.Path)
			if err != nil {
				continue
			}
			path := filepath.ToSlash(rel)
			if !validTurnOwedCachePath(path) || filepath.Base(path) != entry.ID+".md" {
				continue
			}
			version, stable, err := fsq.LstatVersion(occurrence.Path, time.Now())
			if err != nil || !stable {
				continue
			}
			mailboxPath := filepath.Dir(path)
			mailbox, mailboxStable, err := fsq.LstatVersion(filepath.Join(c.rootPath, filepath.FromSlash(mailboxPath)), time.Now())
			if err != nil || !mailboxStable {
				continue
			}
			records[path] = turnOwedCacheRecord{Header: headerFromEntry(entry), Version: version.Fields(), Mailbox: mailbox.Fields()}
		}
	}
	if len(records) == 0 || len(records) > turnOwedCacheMaxRecords {
		return
	}
	document := turnOwedCacheDocument{Version: turnOwedCacheVersion, Root: c.rootPath, RootID: c.rootID, Session: c.session, Handle: c.handle, Records: records}
	data, err := json.Marshal(document)
	if err != nil || len(data) > turnOwedCacheMaxBytes {
		return
	}
	// Derived data never changes command success. Atomic replacement leaves
	// the previous valid cache intact on failure; concurrent writers both
	// produce complete snapshots and the last rename wins.
	_, _ = c.root.WriteFileAtomic(filepath.Dir(c.path), filepath.Base(c.path), data, 0o600)
}

func headerFromEntry(entry thread.Entry) format.Header {
	return format.Header{ID: entry.ID, From: entry.From, To: entry.To, Thread: entry.Thread, Subject: entry.Subject, Created: entry.Created, Priority: entry.Priority, Kind: entry.Kind, Labels: entry.Labels, Refs: entry.Refs, ReplyTo: entry.ReplyTo, ReplyProject: entry.ReplyProject, FromProject: entry.FromProject, ReplyBy: entry.ReplyBy, NewsBy: entry.NewsBy, Context: entry.Context, Notify: entry.Notify, ContextError: entry.ContextError}
}

var _ thread.HeaderCache = (*turnOwedHeaderCache)(nil)
