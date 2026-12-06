package usage

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Regression for x36b.28: a second watch read of an unchanged transcript
// reopened the same bytes. The opener counts actual transcript opens.
func TestUnchangedTranscriptIsNotOpenedAgain(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("stable file versions require Darwin or Linux")
	}
	path := filepath.Join(t.TempDir(), "session.jsonl")
	writeFile(t, path, claudeLineJSON("2.1.300", "msg_a"))
	clock := time.Now().Add(2 * fsq.FileVersionSettle)
	since := testNow.Add(-span)
	match := projectEligible(demoRoots)
	checkpoints := map[string]transcript[claudeFile]{}
	opens := 0
	open := func() (*os.File, error) {
		opens++
		return os.Open(path)
	}
	read := func() claudeFile {
		b := &budget{
			deadline: clock.Add(DefaultBudgetWall),
			bytes:    DefaultBudgetBytes,
			clock:    func() time.Time { return clock },
		}
		return loadTranscript(checkpoints, path, since, match, b, open, func(f *os.File, previous *transcript[claudeFile]) transcript[claudeFile] {
			return readClaudeFile(f, since, match, b, previous, true)
		}).facts
	}
	first := read()
	if first.outcome != readDone || len(first.rows) != 1 || opens != 1 {
		t.Fatalf("priming read: outcome=%v rows=%d opens=%d", first.outcome, len(first.rows), opens)
	}
	if second := read(); opens != 1 || !reflect.DeepEqual(first, second) {
		t.Fatalf("second read: opens=%d, same facts=%v", opens, reflect.DeepEqual(first, second))
	}
}

// These are the observed ways a transcript stops being an append to the
// prior checkpoint. The next read must match a fresh parser's facts.
func TestChangedTranscriptIsReadAgain(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("stable file versions require Darwin or Linux")
	}
	header := claudeLineJSON("2.1.300", "msg_a")
	// Put the changed usage before the last 4 KiB of the complete line.
	tail := strings.TrimSuffix(claudeLineJSON("2.1.300", "msg_b"), "}") +
		`,"padding":"` + strings.Repeat("x", 8192) + `"}`
	newTail := strings.Replace(tail, `"output_tokens":650`, `"output_tokens":150`, 1)
	added := claudeLineJSON("2.1.300", "msg_c")
	for _, tc := range []struct {
		name   string
		change func(*testing.T, string)
		want   int64
	}{
		{"append", func(t *testing.T, path string) {
			f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				t.Fatal(err)
			}
			_, writeErr := f.WriteString(added + "\n")
			closeErr := f.Close()
			if writeErr != nil || closeErr != nil {
				t.Fatalf("append transcript: write=%v close=%v", writeErr, closeErr)
			}
		}, 1950},
		{"replacement", func(t *testing.T, path string) {
			writeFile(t, path+".new", header, newTail)
			if err := os.Rename(path+".new", path); err != nil {
				t.Fatal(err)
			}
		}, 800},
		{"shortening", func(t *testing.T, path string) {
			writeFile(t, path, header)
		}, 650},
		{"changed last line before growth", func(t *testing.T, path string) {
			writeFile(t, path, header, newTail, added)
		}, 1450},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			path := filepath.Join(home, "projects", "-work-demo", "session.jsonl")
			writeFile(t, path, header, tail)
			mtime := time.Now().Add(-time.Minute)
			if err := os.Chtimes(path, mtime, mtime); err != nil {
				t.Fatal(err)
			}
			cfg := Config{Homes: map[string][]string{Claude: {home}}}
			reader := &Reader{claude: map[string]transcript[claudeFile]{}}
			clock := func() time.Time { return time.Now().Add(2 * fsq.FileVersionSettle) }
			first := readWithCheckpoints(cfg, testNow, demoRoots, nil, clock, reader)
			if len(first.Accounts[0].Sessions) != 1 {
				t.Fatal("priming read did not find the transcript")
			}
			tc.change(t, path)
			got := readWithCheckpoints(cfg, testNow, demoRoots, nil, clock, reader)
			want := read(cfg, testNow, demoRoots, nil, clock)
			if !reflect.DeepEqual(got, want) {
				t.Fatal("checkpoint disagrees with a fresh usage read")
			}
			counts, _ := got.Accounts[0].Sessions[0].Totals(testNow.Add(-span), testNow)
			if counts.Out != tc.want {
				t.Fatalf("output tokens=%d, want %d", counts.Out, tc.want)
			}
		})
	}
}
