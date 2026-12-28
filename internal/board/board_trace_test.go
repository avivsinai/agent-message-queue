package board

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// BoardTrace finds every sign of an earlier board, and only a queue with no
// sign may get a new board.
func TestBoardTraceFindsEverySignOfAnEarlierBoard(t *testing.T) {
	for _, test := range []struct{ name, sign string }{
		{"none", ""},
		{"board folder", "extensions/board"},
		{"board marker", "extensions/" + BoardMarkerFile},
		{"Team records", "extensions/amq-team"},
		{"team session", "alpha/extensions/teams"},
	} {
		t.Run(test.name, func(t *testing.T) {
			// A new queue with a coordinator session, as AMQ makes them.
			base := t.TempDir()
			for _, root := range []string{base, filepath.Join(base, "office")} {
				if err := fsq.EnsureRootDirs(root); err != nil {
					t.Fatal(err)
				}
			}
			want := ""
			if test.sign != "" {
				want = filepath.Join(base, filepath.FromSlash(test.sign))
				if err := os.MkdirAll(want, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if got := BoardTrace(base); got != want {
				t.Fatalf("BoardTrace = %q, want %q", got, want)
			}
		})
	}
	// A queue that cannot be read counts as one with a sign.
	if got := BoardTrace(filepath.Join(t.TempDir(), "missing")); got == "" {
		t.Fatal("BoardTrace of an unreadable queue is empty")
	}
	// So does a session folder whose team records cannot be checked.
	if os.Geteuid() == 0 {
		t.Skip("a folder with no permissions does not stop root")
	}
	base := t.TempDir()
	if err := fsq.EnsureRootDirs(base); err != nil {
		t.Fatal(err)
	}
	session := filepath.Join(base, "alpha")
	if err := os.Mkdir(session, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(session, 0o700) })
	if got := BoardTrace(base); !strings.Contains(got, "permission denied") {
		t.Fatalf("BoardTrace with an unreadable session folder = %q", got)
	}
}
