package ownerask

import (
	"path/filepath"
	"sync"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// Cache keeps the headers that the last Open read, by file path, so the next
// Open reads again only the files that changed. A kept header is used only
// while its file has the same settled version. The zero value is empty.
// Two Opens on one cache run one after the other.
type Cache struct {
	mu      sync.Mutex
	headers map[string]thread.CachedHeader
}

// rootHeaders looks the cache up by a path relative to one root.
type rootHeaders struct {
	headers map[string]thread.CachedHeader
	root    string
}

func (r rootHeaders) Header(path string) (thread.CachedHeader, bool) {
	header, ok := r.headers[filepath.Join(r.root, filepath.FromSlash(path))]
	return header, ok
}

// keep adds the header of each first copy that scan read with a settled
// version.
func keep(headers map[string]thread.CachedHeader, scan thread.ScanResult) {
	for _, entry := range scan.Entries {
		if len(entry.Occurrences) == 0 || !entry.Occurrences[0].Version.Fields().Exists {
			continue
		}
		headers[entry.Occurrences[0].Path] = thread.CachedHeader{Header: format.Header{
			ID: entry.ID, From: entry.From, To: entry.To,
			Thread: entry.Thread, Subject: entry.Subject, Created: entry.Created,
			Priority: entry.Priority, Kind: entry.Kind, Labels: entry.Labels, Refs: entry.Refs,
			ReplyTo: entry.ReplyTo, ReplyProject: entry.ReplyProject, FromProject: entry.FromProject,
			ReplyBy: entry.ReplyBy, NewsBy: entry.NewsBy, Context: entry.Context, Notify: entry.Notify,
			ContextError: entry.ContextError,
		}, Version: entry.Occurrences[0].Version}
	}
}
