package thread

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

type fixedHeaderCache struct {
	header  format.Header
	version fsq.FileVersion
	calls   int
}

func (c *fixedHeaderCache) Header(string) (CachedHeader, bool) {
	c.calls++
	return CachedHeader{Header: c.header, Version: c.version}, true
}

func TestCollectAllCachedPreservesEntriesAndDuplicateCallbacks(t *testing.T) {
	root := t.TempDir()
	id := "2026-12-10T12-00-00.000Z_pid1_abcdef"
	header := format.Header{Schema: format.CurrentSchema, ID: id, From: "claude", To: []string{"amit4"}, Thread: "p2p/amit4__claude", Subject: "work", Created: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano), Kind: format.KindQuestion}
	data, err := (format.Message{Header: header, Body: "body"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(root, "agents", "amit4", "inbox", "cur", id+".md")
	second := filepath.Join(root, "agents", "claude", "outbox", "sent", id+".md")
	for _, path := range []string{first, second} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(first, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(second, []byte("malformed later copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(fsq.FileVersionSettle + 100*time.Millisecond)
	var directErrors []string
	direct, err := CollectAll([]ScanRoot{{Root: root}}, time.Time{}, nil, func(path string, err error) error {
		directErrors = append(directErrors, path)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	version, stable, err := fsq.LstatVersion(first, time.Now())
	if err != nil || !stable {
		t.Fatalf("LstatVersion: %v, stable=%v", err, stable)
	}
	cache := &fixedHeaderCache{header: header, version: version}
	var cachedErrors []string
	cached, err := CollectAllCached([]ScanRoot{{Root: root}}, time.Time{}, cache, func(path string, err error) error {
		cachedErrors = append(cachedErrors, path)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	directJSON, _ := json.Marshal(direct)
	cachedJSON, _ := json.Marshal(cached)
	if string(directJSON) != string(cachedJSON) {
		t.Fatalf("cached scan differs\ndirect: %s\ncached: %s", directJSON, cachedJSON)
	}
	if len(directErrors) != 0 || len(cachedErrors) != 0 {
		t.Fatalf("later duplicate changed callbacks: direct=%v cached=%v", directErrors, cachedErrors)
	}
	if cache.calls != 1 {
		t.Fatalf("cache consulted %d times, want only the first occurrence", cache.calls)
	}
}
