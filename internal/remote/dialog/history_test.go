package dialog

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
)

func TestHistoryReportsCoverage(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "remote", "binding.json")
	t.Setenv(binding.EnvPath, path)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	for i, entry := range []HistoryEntry{
		{ID: "d-old", Binding: "seat", At: at},
		{ID: "d-current", Binding: "seat", Kind: HistoryKindQuestion, At: at.Add(time.Hour)},
	} {
		if err := AppendHistory(entry); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	dir, err := Root()
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(filepath.Join(dir, currentHistory), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("bad-line\n"); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, currentHistory), filepath.Join(dir, previousHistory)); err != nil {
		t.Fatal(err)
	}
	if err := AppendHistory(HistoryEntry{ID: "d-new", Binding: "seat", Kind: HistoryKindPermission, At: at.Add(2 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	report, err := History(at.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Entries) != 2 || report.Entries[0].ID != "d-current" || report.Entries[1].ID != "d-new" ||
		!report.OldestRetained.Equal(at) || !report.Rotated || report.SkippedLines != 1 {
		t.Fatalf("history coverage = %+v", report)
	}
}
