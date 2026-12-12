//go:build darwin || linux

package usagecache

import (
	"os"
	"path/filepath"
	"testing"
)

func TestVersionRecordRejectsDirectory(t *testing.T) {
	s := HistoryStore{dir: t.TempDir()}
	const p = "/work/record.jsonl"
	if err := os.Mkdir(filepath.Join(s.dir, historyRecordName(p)), 0700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.StatRecord(p); err == nil {
		t.Fatal("StatRecord accepted directory")
	}
	if v, err := s.VersionRecord(p); err == nil {
		t.Fatalf("VersionRecord accepted directory with raw mode %#o", v.Mode)
	}
}
