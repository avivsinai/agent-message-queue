package ownerask

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// After an Open with a cache, a read through the cache opens no file that
// did not change, in any root, and opens again a file that changed.
func TestOpenCacheKeepsTheHeadersOfUnchangedFiles(t *testing.T) {
	base := t.TempDir()
	var roots []thread.ScanRoot
	var paths []string
	for _, session := range []string{"", "s1"} {
		root := filepath.Join(base, session)
		if err := fsq.EnsureAgentDirs(root, thread.HumanHandle); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		id, err := format.NewMessageID(now)
		if err != nil {
			t.Fatal(err)
		}
		h := format.Header{Schema: format.CurrentSchema, ID: id, From: "builder", To: []string{thread.HumanHandle},
			Thread: "p2p/builder__user", Kind: format.KindQuestion, Subject: "Ship?", Created: now.UTC().Format(time.RFC3339Nano)}
		raw, err := (format.Message{Header: h, Body: "Ship?"}).Marshal()
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(fsq.AgentInboxNew(root, thread.HumanHandle), id+".md")
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		roots = append(roots, thread.ScanRoot{Session: session, Root: root, Agents: []string{thread.HumanHandle}})
		paths = append(paths, path)
	}
	time.Sleep(fsq.FileVersionSettle + 100*time.Millisecond)
	cache := &Cache{}
	if found := Open(roots, time.Time{}, cache); len(found.Owed) != 2 {
		t.Fatalf("owed = %d, want 2", len(found.Owed))
	}
	reads := func() int {
		total := 0
		for _, root := range roots {
			root.CountReads = true
			scan, err := thread.CollectAllCached([]thread.ScanRoot{root}, time.Time{}, rootHeaders{headers: cache.headers, root: root.Root}, nil)
			if err != nil {
				t.Fatal(err)
			}
			total += scan.HeaderReads
		}
		return total
	}
	if n := reads(); n != 0 {
		t.Fatalf("header reads = %d with nothing changed, want 0", n)
	}
	raw, err := os.ReadFile(paths[1])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths[1], raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if n := reads(); n != 1 {
		t.Fatalf("header reads = %d after one file changed, want 1", n)
	}
}
