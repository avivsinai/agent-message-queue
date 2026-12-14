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
	Version   int                            `json:"version"`
	Root      string                         `json:"root"`
	RootID    string                         `json:"root_id"`
	Session   string                         `json:"session"`
	Handle    string                         `json:"handle"`
	ScannedAt string                         `json:"scanned_at,omitempty"`
	Records   map[string]turnOwedCacheRecord `json:"records"`
}

type turnOwedCacheRecord struct {
	Header       format.Header         `json:"header"`
	ContextError string                `json:"context_error,omitempty"`
	Version      fsq.FileVersionFields `json:"version"`
}

type turnOwedHeaderCache struct {
	root            *fsq.DeliveryRoot
	path            string
	rootPath        string
	rootID          string
	session         string
	handle          string
	records         map[string]turnOwedCacheRecord
	loaded          bool
	scannedAt       string
	storedScannedAt string
	forceWrite      bool
}

func loadTurnOwedHeaderCache(root *fsq.DeliveryRoot, rootPath, session, handle string) *turnOwedHeaderCache {
	return loadTurnOwedHeaderCacheFile(root, rootPath, session, handle, "v1.json")
}

func loadStandingOrderHeaderCache(root *fsq.DeliveryRoot, rootPath string) *turnOwedHeaderCache {
	return loadTurnOwedHeaderCacheFile(root, rootPath, "", thread.HumanHandle, "standing-orders-v2.json")
}

func loadTurnOwedHeaderCacheFile(root *fsq.DeliveryRoot, rootPath, session, handle, name string) *turnOwedHeaderCache {
	cache := &turnOwedHeaderCache{root: root, rootPath: rootPath, session: session, handle: handle, records: map[string]turnOwedCacheRecord{}}
	if fsq.ValidateHandle(handle) != nil {
		return cache
	}
	cache.path = filepath.ToSlash(filepath.Join("extensions", "thread-turn-cache", handle, name))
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
	if document.ScannedAt != "" {
		if _, err := time.Parse(time.RFC3339Nano, document.ScannedAt); err != nil {
			return cache
		}
	}
	for path, record := range document.Records {
		if !validTurnOwedCachePath(path) || record.Header.ID == "" || record.Header.ID != strings.TrimSuffix(filepath.Base(path), ".md") || !record.Version.Complete() || !record.Version.Exists {
			return cache
		}
		record.Header.ContextError = record.ContextError
		document.Records[path] = record
	}
	cache.records = document.Records
	cache.scannedAt = document.ScannedAt
	cache.storedScannedAt = document.ScannedAt
	cache.loaded = true
	return cache
}

func validTurnOwedCachePath(path string) bool {
	if path == "" || filepath.IsAbs(path) || path != filepath.ToSlash(filepath.Clean(path)) || strings.HasPrefix(path, "../") {
		return false
	}
	parts := strings.Split(path, "/")
	if len(parts) != 5 || fsq.ValidateHandle(parts[1]) != nil || fsq.ValidateMessageFilename(parts[4]) != nil {
		return false
	}
	dir := strings.Join(parts[:4], "/")
	for _, leaf := range []fsq.MailboxLeaf{fsq.MailboxInboxNew, fsq.MailboxInboxCur, fsq.MailboxOutboxSent} {
		if dir == filepath.ToSlash(fsq.MailboxRootRelativePath(parts[1], leaf)) {
			return true
		}
	}
	return false
}

func (c *turnOwedHeaderCache) Header(path string) (thread.CachedHeader, bool) {
	record, ok := c.records[path]
	if !ok {
		return thread.CachedHeader{}, false
	}
	version, ok := fsq.FileVersionFromFields(record.Version)
	if !ok {
		return thread.CachedHeader{}, false
	}
	record.Header.ContextError = record.ContextError
	return thread.CachedHeader{Header: record.Header, Version: version}, true
}

func (c *turnOwedHeaderCache) Store(scan thread.ScanResult) {
	if c.rootID == "" || c.path == "" || len(scan.Entries) > turnOwedCacheMaxRecords {
		return
	}
	records := make(map[string]turnOwedCacheRecord, len(scan.Entries))
	changed := c.forceWrite
	for _, entry := range scan.Entries {
		if len(entry.Occurrences) == 0 {
			continue
		}
		occurrence := entry.Occurrences[0]
		if occurrence.Session != c.session {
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
		if !occurrence.Version.Fields().Complete() || !occurrence.Version.Fields().Exists {
			continue
		}
		previous, existed := c.records[path]
		previousVersion, previousVersionOK := fsq.FileVersionFromFields(previous.Version)
		if !existed || previous.Header.ID != entry.ID || previous.ContextError != entry.ContextError || !previousVersionOK || previousVersion != occurrence.Version {
			changed = true
		}
		records[path] = turnOwedCacheRecord{Header: headerFromEntry(entry), ContextError: entry.ContextError, Version: occurrence.Version.Fields()}
	}
	if len(records) == 0 && c.scannedAt == "" && !c.forceWrite || len(records) > turnOwedCacheMaxRecords {
		return
	}
	if len(records) != len(c.records) {
		changed = true
	}
	if c.scannedAt != c.storedScannedAt {
		changed = true
	}
	if !changed {
		return
	}
	document := turnOwedCacheDocument{Version: turnOwedCacheVersion, Root: c.rootPath, RootID: c.rootID, Session: c.session, Handle: c.handle, ScannedAt: c.scannedAt, Records: records}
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
	return format.Header{ID: entry.ID, From: entry.From, To: entry.To, Thread: entry.Thread, Subject: entry.Subject, Created: entry.Created, Priority: entry.Priority, Kind: entry.Kind, Labels: entry.Labels, Refs: entry.Refs, ReplyTo: entry.ReplyTo, ReplyProject: entry.ReplyProject, FromProject: entry.FromProject, ReplyBy: entry.ReplyBy, NewsBy: entry.NewsBy, Context: entry.Context, Notify: entry.Notify}
}

var _ thread.HeaderCache = (*turnOwedHeaderCache)(nil)
