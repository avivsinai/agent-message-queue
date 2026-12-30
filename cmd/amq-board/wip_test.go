package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
)

func TestPublishWIPFactsFollowsTheProjectSetting(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	base := filepath.Join(home, "proj")
	store := board.Store{BaseRoot: base, Dir: filepath.Join(base, "extensions", "board")}
	if err := os.MkdirAll(store.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		setting   string
		wantErr   bool
		published bool
	}{
		{setting: ``},
		{setting: `,"wip_profile":"fast"`, wantErr: true},
		{setting: `,"wip_profile":"max"`, published: true},
	} {
		if err := os.WriteFile(filepath.Join(base, ".amqrc"), []byte(`{"root":".","dispatch":{"lead":"lead"`+row.setting+`}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := publishWIPFacts(store, board.Snapshot{}, board.DefaultConfig(), now); (err != nil) != row.wantErr {
			t.Fatalf("%q: %v", row.setting, err)
		}
		_, err := os.Stat(filepath.Join(base, filepath.FromSlash(boardcontract.WIPFactsPath)))
		if row.published != (err == nil) || err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%q: published %t, stat %v", row.setting, row.published, err)
		}
	}
}
