package cli

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// restoreSubjectPromiseCache restores only cached promise evidence omitted by
// the obligation cutoff or unread in this scan. A live follow is small; with no
// cached follow this opens no files and never walks another session.
func restoreSubjectPromiseCache(root *fsq.DeliveryRoot, me, session string, cache *turnOwedHeaderCache, scan *thread.ScanResult, skipped []thread.Skipped) []thread.Skipped {
	candidates := cachedSubjectPromiseRecords(cache, me)
	paths := make([]string, 0, len(candidates))
	for path := range candidates {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	byID := make(map[string]int, len(scan.Entries))
	knownPaths := map[string]bool{}
	for i, entry := range scan.Entries {
		byID[entry.ID] = i
		for _, copy := range entry.Occurrences {
			knownPaths[filepath.Clean(copy.Path)] = true
		}
	}
	skippedPaths := map[string]bool{}
	for _, gap := range skipped {
		skippedPaths[filepath.Clean(gap.Path)] = true
	}
	for _, path := range paths {
		if knownPaths[filepath.Clean(filepath.Join(root.Base(), path))] {
			continue
		}
		record := candidates[path]
		parts := strings.Split(path, "/")
		occurrence := thread.Occurrence{Session: session, Agent: parts[1], Dir: fsq.MailboxLeaf(parts[2] + "/" + parts[3]), Path: filepath.Join(root.Base(), path)}
		cached := thread.EntryFromHeader(record.Header)
		cached.ContextError = record.ContextError
		cached.Occurrences = []thread.Occurrence{occurrence}
		header, err := format.ReadHeaderFileRoot(root, path)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) && !skippedPaths[filepath.Clean(occurrence.Path)] {
				skipped = append(skipped, thread.Skipped{Path: occurrence.Path, Error: err.Error()})
			}
		} else {
			current, stable, versionErr := fsq.LstatVersion(occurrence.Path, time.Now())
			if stable && versionErr == nil && reflect.DeepEqual(header, record.Header) {
				cached.Occurrences[0].Version = current
			} else {
				cached.Occurrences[0].Version, _ = fsq.FileVersionFromFields(record.Version)
			}
		}
		if i, ok := byID[cached.ID]; ok {
			if !slices.ContainsFunc(scan.Entries[i].Occurrences, func(copy thread.Occurrence) bool {
				return filepath.Clean(copy.Path) == filepath.Clean(occurrence.Path)
			}) {
				scan.Entries[i].Occurrences = append(scan.Entries[i].Occurrences, occurrence)
			}
			continue
		}
		byID[cached.ID] = len(scan.Entries)
		scan.Entries = append(scan.Entries, cached)
	}
	format.SortByTimestamp(scan.Entries)
	return skipped
}

func cachedSubjectPromiseRecords(cache *turnOwedHeaderCache, me string) map[string]turnOwedCacheRecord {
	followIDs := map[string]bool{}
	candidates := map[string]turnOwedCacheRecord{}
	for path, record := range cache.records {
		parts := strings.Split(path, "/")
		if len(parts) != 5 || parts[1] != me || parts[2] != "outbox" || parts[3] != "sent" || record.Header.From != me {
			continue
		}
		object, _ := record.Header.Context["follow"].(map[string]any)
		forHandle, _ := object["for"].(string)
		subject, _ := object["subject"].(string)
		if forHandle == thread.HumanHandle && strings.TrimSpace(subject) != "" {
			followIDs[record.Header.ID] = true
			candidates[path] = record
		}
	}
	for path, record := range cache.records {
		if _, ok := candidates[path]; ok {
			continue
		}
		parts := strings.Split(path, "/")
		ownerSent := len(parts) == 5 && parts[1] == thread.HumanHandle && parts[2] == "outbox" && parts[3] == "sent"
		if len(parts) != 5 || parts[1] != me && !ownerSent {
			continue
		}
		object, _ := record.Header.Context["follow"].(map[string]any)
		end, _ := object["end"].(string)
		ownerCopy := ownerSent || parts[2] == "inbox" && (parts[3] == "new" || parts[3] == "cur")
		if ownerCopy && record.Header.From == thread.HumanHandle && followIDs[end] &&
			len(record.Header.To) == 1 && record.Header.To[0] == me {
			candidates[path] = record
			continue
		}
		refs := record.Header.Refs
		if len(refs) == 0 || !followIDs[refs[len(refs)-1]] {
			continue
		}
		if parts[2] == "outbox" && parts[3] == "sent" && record.Header.From == me &&
			(slices.Contains(record.Header.Labels, "done") || slices.Contains(record.Header.Labels, "withdrawn")) {
			candidates[path] = record
		}
	}
	return candidates
}
