package cli

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestTurnOwedCacheRereadsAChangedMessage(t *testing.T) {
	root := setupReceiptsTestRoot(t)
	now := time.Now().UTC()
	id, err := format.NewMessageID(now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "agents", "alice", "inbox", "cur", id+".md")
	write := func(subject string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		data, err := (format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: id, From: "bob", To: []string{"alice"}, Thread: "p2p/alice__bob", Subject: subject, Created: now.Add(-time.Hour).Format(time.RFC3339Nano), Kind: format.KindQuestion}, Body: "work"}).Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("open request")
	originalInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(fsq.FileVersionSettle + 100*time.Millisecond)
	delivery := openDeliveryRootForCLITest(t, root)
	first, err := turnOwed(delivery, "alice", "", now)
	if err != nil || len(first) != 1 {
		t.Fatalf("first turnOwed = %v, %v", first, err)
	}
	if _, err := os.Stat(filepath.Join(root, "extensions", "thread-turn-cache", "alice", "v1.json")); err != nil {
		t.Fatal(err)
	}

	// A malicious or damaged cache must not outrank the changed message.
	cachePath := filepath.Join(root, "extensions", "thread-turn-cache", "alice", "v1.json")
	cache, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	replacement := path + ".replacement"
	write("open req-fix")
	replacementData, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(replacement, replacementData, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, originalInfo.ModTime(), originalInfo.ModTime()); err != nil {
		t.Fatal(err)
	}
	replacementInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if replacementInfo.Size() != originalInfo.Size() || !replacementInfo.ModTime().Equal(originalInfo.ModTime()) || os.SameFile(replacementInfo, originalInfo) {
		t.Fatalf("replacement fixture did not preserve size/mtime while changing identity: old size=%d mtime=%v new size=%d mtime=%v same=%v", originalInfo.Size(), originalInfo.ModTime(), replacementInfo.Size(), replacementInfo.ModTime(), os.SameFile(replacementInfo, originalInfo))
	}
	time.Sleep(fsq.FileVersionSettle + 100*time.Millisecond)
	if err := os.WriteFile(cachePath, cache, 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := turnOwed(delivery, "alice", "", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 1 || second[0].Subject != "open req-fix" {
		t.Fatalf("turnOwed reused a stale cached header: %v", second)
	}
}

func TestTurnOwedCacheSkipsUnchangedWriteAndPreservesContextError(t *testing.T) {
	root := setupReceiptsTestRoot(t)
	now := time.Now().UTC()
	id, err := format.NewMessageID(now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "agents", "alice", "inbox", "cur", id+".md")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	header := format.Header{Schema: format.CurrentSchema, ID: id, From: "bob", To: []string{"alice"}, Thread: "p2p/alice__bob", Subject: "work", Created: now.Add(-time.Hour).Format(time.RFC3339Nano), Kind: format.KindQuestion, Context: map[string]any{"x": "y"}}
	data, err := (format.Message{Header: header, Body: "work"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(fsq.FileVersionSettle + 100*time.Millisecond)
	delivery := openDeliveryRootForCLITest(t, root)
	if _, err := turnOwed(delivery, "alice", "", now); err != nil {
		t.Fatal(err)
	}
	cachePath := filepath.Join(root, "extensions", "thread-turn-cache", "alice", "v1.json")
	firstInfo, err := os.Stat(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	if _, err := turnOwed(delivery, "alice", "", now); err != nil {
		t.Fatal(err)
	}
	secondInfo, err := os.Stat(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	if !secondInfo.ModTime().Equal(firstInfo.ModTime()) {
		t.Fatal("unchanged scan rewrote the cache")
	}
	loaded := loadTurnOwedHeaderCache(delivery, root, "", "alice")
	cached, ok := loaded.Header("agents/alice/inbox/cur/" + id + ".md")
	if !ok {
		t.Fatal("cache did not load")
	}
	loaded.records["agents/alice/inbox/cur/"+id+".md"] = turnOwedCacheRecord{Header: cached.Header, ContextError: "x", Version: cached.Version.Fields()}
	cached, ok = loaded.Header("agents/alice/inbox/cur/" + id + ".md")
	if !ok || cached.Header.ContextError != "x" {
		t.Fatalf("ContextError was not preserved: %#v, %v", cached.Header, ok)
	}
}

func TestTurnOwedCacheSeparatesSeatState(t *testing.T) {
	root := setupReceiptsTestRoot(t)
	now := time.Now().UTC()
	delivery := openDeliveryRootForCLITest(t, root)
	for _, handle := range []string{"alice", "bob"} {
		id, err := format.NewMessageID(now.Add(-time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		data, err := (format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: id, From: "bob", To: []string{handle}, Thread: "p2p/alice__bob", Subject: handle, Created: now.Add(-time.Hour).Format(time.RFC3339Nano), Kind: format.KindQuestion}, Body: "work"}).Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(root, "agents", handle, "inbox", "cur"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "agents", handle, "inbox", "cur", id+".md"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(fsq.FileVersionSettle + 100*time.Millisecond)
	for _, handle := range []string{"alice", "bob"} {
		if _, err := turnOwed(delivery, handle, "", now); err != nil {
			t.Fatal(err)
		}
	}
	for _, handle := range []string{"alice", "bob"} {
		if _, err := os.Stat(filepath.Join(root, "extensions", "thread-turn-cache", handle, "v1.json")); err != nil {
			t.Fatal(err)
		}
	}
}
