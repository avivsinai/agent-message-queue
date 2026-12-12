package thread

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Regression: PR 2261 review found that a failed first read discarded later
// intact copies of the same message instead of recovering as the serial scan did.
func TestCollectAllFallsBackToReadableDuplicate(t *testing.T) {
	for _, mismatchedID := range []bool{false, true} {
		name := "matching filename and header ID"
		if mismatchedID {
			name = "filename differs from header ID"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			if err := fsq.EnsureAgentDirs(root, "alice"); err != nil {
				t.Fatal(err)
			}
			filenameID := "2026-01-02T03-04-05.000Z_pid1_abcd1234"
			headerID := filenameID
			if mismatchedID {
				headerID = "different-header-id"
			}
			data, err := (format.Message{Header: format.Header{
				Schema: format.CurrentSchema, ID: headerID, From: "bob", To: []string{"alice"},
				Thread: "work/recovery", Created: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC).Format(time.RFC3339Nano),
			}}).Marshal()
			if err != nil {
				t.Fatal(err)
			}
			first := filepath.Join(fsq.AgentInboxNew(root, "alice"), filenameID+".md")
			second := filepath.Join(fsq.AgentInboxCur(root, "alice"), filenameID+".md")
			third := filepath.Join(fsq.AgentOutboxSent(root, "alice"), filenameID+".md")
			if err := os.WriteFile(first, []byte("corrupt first copy"), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{second, third} {
				if err := os.WriteFile(path, data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var errorPaths []string
			got, err := CollectAll([]ScanRoot{{Root: root}}, time.Time{}, nil, func(path string, err error) error {
				errorPaths = append(errorPaths, path)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(errorPaths) != 1 || errorPaths[0] != first {
				t.Fatalf("onError paths = %v, want only %s", errorPaths, first)
			}
			if len(got.Entries) != 1 || got.Entries[0].ID != headerID {
				t.Fatalf("entries = %+v, want recovered %s", got.Entries, headerID)
			}
			occurrences := got.Entries[0].Occurrences
			if len(occurrences) != 2 || occurrences[0].Path != second || occurrences[1].Path != third {
				t.Fatalf("occurrences = %+v, want readable inbox/cur and outbox/sent copies", occurrences)
			}
		})
	}
}
