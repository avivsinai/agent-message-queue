package cli

import (
	"fmt"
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
	id := "2026-12-10T12-00-00.000Z_pid1_abcdef"
	path := filepath.Join(root, "agents", "amit4", "inbox", "cur", id+".md")
	write := func(subject string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		data, err := (format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: id, From: "claude", To: []string{"amit4"}, Thread: "p2p/amit4__claude", Subject: subject, Created: now.Add(-time.Hour).Format(time.RFC3339Nano), Kind: format.KindQuestion}, Body: "work"}).Marshal()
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
	first, err := turnOwed(delivery, "amit4", "", now)
	if err != nil || len(first) != 1 {
		t.Fatalf("first turnOwed = %v, %v", first, err)
	}
	if _, err := os.Stat(filepath.Join(root, "extensions", "thread-turn-cache", "amit4", "v1.json")); err != nil {
		t.Fatal(err)
	}

	// A malicious or damaged cache must not outrank the changed message.
	cachePath := filepath.Join(root, "extensions", "thread-turn-cache", "amit4", "v1.json")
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
	second, err := turnOwed(delivery, "amit4", "", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 1 || second[0].Subject != "open req-fix" {
		t.Fatalf("turnOwed reused a stale cached header: %v", second)
	}
}

func TestTurnOwedCacheSeparatesSeatState(t *testing.T) {
	root := setupReceiptsTestRoot(t)
	now := time.Now().UTC()
	delivery := openDeliveryRootForCLITest(t, root)
	for index, handle := range []string{"amit4", "claude"} {
		id := fmt.Sprintf("2026-12-10T12-00-0%d.000Z_pid1_abcdef", index)
		data, err := (format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: id, From: "claude", To: []string{handle}, Thread: "p2p/amit4__claude", Subject: handle, Created: now.Add(-time.Hour).Format(time.RFC3339Nano), Kind: format.KindQuestion}, Body: "work"}).Marshal()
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
	for _, handle := range []string{"amit4", "claude"} {
		if _, err := turnOwed(delivery, handle, "", now); err != nil {
			t.Fatal(err)
		}
	}
	for _, handle := range []string{"amit4", "claude"} {
		if _, err := os.Stat(filepath.Join(root, "extensions", "thread-turn-cache", handle, "v1.json")); err != nil {
			t.Fatal(err)
		}
	}
}
