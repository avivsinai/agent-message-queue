package gatelog

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

func readRecords(t *testing.T, path string) []record {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	var records []record
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var row record
		if err := json.Unmarshal(scanner.Bytes(), &row); err != nil {
			t.Fatalf("corrupt log line %q: %v", scanner.Text(), err)
		}
		if _, err := time.Parse(time.RFC3339Nano, row.Time); err != nil {
			t.Errorf("invalid decision time %q: %v", row.Time, err)
		}
		records = append(records, row)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return records
}

func TestAppendRecordsOnlyDecisionFieldsWithPrivateMode(t *testing.T) {
	home := t.TempDir()
	secret := "secret-argument"
	result := gate.Result{Decision: gate.Ask, Action: "pr_merge", Target: secret, Reason: secret}
	if err := Append(home, "Bash", result); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".amq", Filename)
	records := readRecords(t, path)
	if len(records) != 1 || records[0].Decision != gate.Ask || records[0].RuleID != "pr_merge" || records[0].ToolName != "Bash" {
		t.Fatalf("decision record = %+v", records)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), secret) {
		t.Fatalf("log exposed a target or reason: %s", data)
	}
	for _, name := range []string{Filename, lockName} {
		info, err := os.Stat(filepath.Join(home, ".amq", name))
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Errorf("%s mode = %04o, want 0600", name, info.Mode().Perm())
		}
	}
}

func TestAppendRotatesAtTheBoundAndKeepsRecordsReadable(t *testing.T) {
	home := t.TempDir()
	const capBytes = 128
	for i := 0; i < 4; i++ {
		if err := appendWithLimit(home, "Bash", gate.Result{Decision: gate.Allow}, capBytes); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{Filename, rotatedName} {
		path := filepath.Join(home, ".amq", name)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() > capBytes || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Errorf("%s size/mode = %d/%04o", name, info.Size(), info.Mode().Perm())
		}
		if records := readRecords(t, path); len(records) == 0 {
			t.Errorf("%s has no readable records", name)
		}
	}
}

func TestAppendSanitizesToolNameAndCapsBytes(t *testing.T) {
	for _, test := range []struct {
		name, input, want string
	}{
		{name: "control", input: "Bash\nsecret", want: "Bash?secret"},
		{name: "long ASCII", input: strings.Repeat("x", 200), want: strings.Repeat("x", maxToolBytes)},
		{name: "UTF-8 boundary", input: "a" + strings.Repeat("é", 81), want: "a" + strings.Repeat("é", 79)},
	} {
		t.Run(test.name, func(t *testing.T) {
			home := t.TempDir()
			if err := Append(home, test.input, gate.Result{Decision: gate.Allow}); err != nil {
				t.Fatal(err)
			}
			records := readRecords(t, filepath.Join(home, ".amq", Filename))
			if len(records) != 1 || records[0].ToolName != test.want {
				t.Fatalf("records = %+v, want tool name %q", records, test.want)
			}
			if len(records[0].ToolName) > maxToolBytes {
				t.Fatalf("tool name is %d bytes, cap is %d", len(records[0].ToolName), maxToolBytes)
			}
		})
	}
}

func appendForConcurrency(home, toolName string, result gate.Result, maxBytes int64) error {
	var err error
	for attempt := 0; attempt < 20; attempt++ {
		err = appendWithLimit(home, toolName, result, maxBytes)
		if !errors.Is(err, lock.ErrStopped) {
			return err
		}
	}
	return fmt.Errorf("append did not acquire the lock after retries: %w", err)
}

func TestLogFailureIsPrivateOnceAndDoesNotReturnAnError(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".amq", Filename), 0o700); err != nil {
		t.Fatal(err)
	}
	failureOnce = sync.Once{}
	t.Cleanup(func() { failureOnce = sync.Once{} })
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = write
	t.Cleanup(func() {
		os.Stderr = old
		_ = read.Close()
		_ = write.Close()
	})
	for i := 0; i < 2; i++ {
		Log(home, "Bash", gate.Result{Decision: gate.Deny})
	}
	os.Stderr = old
	if err := write.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(read)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), "gate decision log:"); got != 1 {
		t.Fatalf("private failure reports = %d, want 1: %q", got, data)
	}
}
