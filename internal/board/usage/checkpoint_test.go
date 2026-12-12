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

// Regression for agent-message-queue-2677: transcript cache compaction and
// byte-budget eviction must release oversized backing arrays, keep byte-limited
// partial checkpoints until they converge, preserve out-of-project stubs, and
// match a fresh read's attribution and totals.
func TestTranscriptCacheByteBudgetPreservesByteLimitedConvergence(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("stable file versions require Darwin or Linux")
	}
	// Verify shrinkSlice copies to a smaller backing array rather than pinning
	// the oversized allocation like slices.Clip.
	oversized := make([]int, 20, 200)
	oversized[0] = 7
	shrunk := shrinkSlice(oversized)
	if cap(shrunk) != len(oversized) || &shrunk[0] == &oversized[0] {
		t.Fatalf("shrinkSlice did not copy off oversized backing array: cap=%d sameAddr=%v", cap(shrunk), &shrunk[0] == &oversized[0])
	}

	home := t.TempDir()
	projDir := filepath.Join(home, "projects", "-work-demo")
	oldPath := filepath.Join(projDir, "old.jsonl")
	newPath := filepath.Join(projDir, "new.jsonl")
	bigPath := filepath.Join(projDir, "big.jsonl")
	outPath := filepath.Join(projDir, "out.jsonl")

	writeFile(t, oldPath, claudeLineJSON("2.1.300", "msg_old_1"), claudeLineJSON("2.1.300", "msg_old_2"))
	writeFile(t, newPath, claudeLineJSON("2.1.300", "msg_new_1"))
	outLine := strings.Replace(claudeLineJSON("2.1.300", "msg_out_1"), `"/work/demo"`, `"/work/other"`, 1)
	writeFile(t, outPath, outLine)

	// Build bigPath large enough to require two passes under a small BudgetBytes.
	pad := strings.Repeat("p", 4096)
	var bigLines []string
	for i := 0; i < 6; i++ {
		line := strings.TrimSuffix(claudeLineJSON("2.1.300", "msg_big_"+string(rune('a'+i))), "}") + `,"pad":"` + pad + `"}`
		bigLines = append(bigLines, line)
	}
	writeFile(t, bigPath, bigLines...)

	baseTime := time.Now().Add(-10 * time.Minute)
	for path, offset := range map[string]time.Duration{
		bigPath: 0,
		oldPath: time.Minute,
		newPath: 2 * time.Minute,
		outPath: 3 * time.Minute,
	} {
		mt := baseTime.Add(offset)
		if err := os.Chtimes(path, mt, mt); err != nil {
			t.Fatal(err)
		}
	}

	clock := func() time.Time { return time.Now().Add(2 * fsq.FileVersionSettle) }
	reader := &Reader{claude: map[string]transcript[claudeFile]{}}
	// First pass with tight byte budget stops bigPath mid-file (byteLimited=true).
	tight := Config{Homes: map[string][]string{Claude: {home}}, BudgetBytes: 12000}
	_ = readWithCheckpoints(tight, testNow, demoRoots, nil, clock, reader)

	bigEntry, ok := reader.claude[bigPath]
	if !ok || !bigEntry.byteLimited {
		t.Fatalf("expected bigPath to hold a byteLimited checkpoint after pass 1: ok=%v entry=%+v", ok, bigEntry.byteLimited)
	}
	if _, ok := reader.claude[outPath]; !ok {
		t.Fatal("expected out-of-project stub in cache")
	}

	// Trim to 1 byte: must keep bigPath (byteLimited) and outPath (!inProject),
	// while evicting settled in-project entries.
	reader.trimCacheBytes(1)
	if _, ok := reader.claude[bigPath]; !ok {
		t.Fatal("trimCacheBytes evicted a byteLimited checkpoint")
	}
	if _, ok := reader.claude[outPath]; !ok {
		t.Fatal("trimCacheBytes evicted an out-of-project stub")
	}
	if _, ok := reader.claude[oldPath]; ok {
		t.Fatal("trimCacheBytes did not evict settled oldPath under 1-byte limit")
	}

	// Subsequent passes under the same tight budget must converge bigPath to EOF
	// and match a fresh unlimited read.
	var got Report
	for pass := 0; pass < 6; pass++ {
		got = readWithCheckpoints(tight, testNow, demoRoots, nil, clock, reader)
		if !reader.claude[bigPath].byteLimited && got.Accounts[0].Read == got.Accounts[0].Files {
			break
		}
	}
	want := read(Config{Homes: map[string][]string{Claude: {home}}}, testNow, demoRoots, nil, clock)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("converged report under tight budget disagrees with fresh read:\ngot:  %+v\nwant: %+v", got.Accounts[0].Read, want.Accounts[0].Read)
	}
}
