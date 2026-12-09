package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/loginservice"
)

const floodEnv = "AMQ_BOARD_TEST_FLOOD"

// amqTestExe is the one amq binary the package builds for the run; every
// test that needs the real CLI uses the same built file. The build is lazy:
// a focused run of one unrelated test pays no build.
var (
	amqTestOnce sync.Once
	amqTestExe  string
	amqTestDir  string
)

func buildAMQTestBinary() {
	amqTestOnce.Do(func() {
		dir, err := os.MkdirTemp("", "amq-board-test-bin")
		if err != nil {
			fmt.Fprintf(os.Stderr, "amq test binary dir: %v\n", err)
			os.Exit(1)
		}
		amqTestDir = dir
		exe := filepath.Join(dir, "amq.exe")
		if out, err := exec.Command("go", "build", "-o", exe, "../amq").CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "build amq for tests: %v: %s\n", err, out)
			os.Exit(1)
		}
		amqTestExe = exe
	})
}

// TestMain doubles as a command that floods stdout, so the runner is tested
// against a real child process.
func TestMain(m *testing.M) {
	boardRunFromStore = func(string) error { return nil }
	if amq := os.Getenv("AMQ_BOARD_TEST_FORWARD_TO"); amq != "" {
		if notify := os.Getenv("AMQ_BOARD_TEST_REPLY_STARTED"); notify != "" && os.Args[1] == "reply" {
			client := http.Client{Timeout: 5 * time.Second}
			resp, err := client.Get(notify)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			_ = resp.Body.Close()
		}
		cmd := exec.Command(amq, os.Args[1:]...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				os.Exit(exit.ExitCode())
			}
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if os.Getenv(floodEnv) == "1" {
		_, _ = os.Stdout.Write(bytes.Repeat([]byte("x"), 2<<20))
		os.Exit(0)
	}
	loginservice.Run = func(string, ...string) error { return errors.New("tests run no service manager") }
	loginservice.RunOutput = func(string, ...string) (string, error) { return "", errors.New("tests run no service manager") }
	code := m.Run()
	if amqTestDir != "" {
		_ = os.RemoveAll(amqTestDir)
	}
	os.Exit(code)
}

// Codex review of PR #1200: provider stdout was buffered in full before the
// 1 MiB check, so a noisy provider could exhaust memory.
func TestProviderOutputStopsAtLimit(t *testing.T) {
	t.Setenv(floodEnv, "1")
	out, err := execRunner{}.RunLimited(context.Background(), t.TempDir(), []string{os.Args[0]}, 1<<20)
	if err == nil || !strings.Contains(err.Error(), "output over 1048576 bytes") || out != nil {
		t.Fatalf("RunLimited = %d bytes, %v; want an output-limit error and no output", len(out), err)
	}
}

// Codex review of PR #1200: stdout was read until EOF before Wait, so a
// provider whose child kept the pipe open outlived its deadline (a 50 ms
// context with sh launching sleep 2 returned after 2.07 s).
func TestCancelledProviderDoesNotWaitForItsChildren(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX sh")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := execRunner{}.RunLimited(ctx, t.TempDir(), []string{"sh", "-c", "sleep 2; echo late"}, 1<<20)
	if elapsed := time.Since(start); err == nil || elapsed > 500*time.Millisecond {
		t.Fatalf("RunLimited returned after %v with %v; want an error within 500ms", elapsed, err)
	}
}

type noGit struct{}

func (noGit) Run(context.Context, string, []string) ([]byte, error) {
	return nil, errors.New("not a git repository")
}

func (noGit) RunLimited(context.Context, string, []string, int) ([]byte, error) {
	return nil, errors.New("not a git repository")
}

// The "usage" key of ~/.amq/board.json turns usage off, picks the homes and
// sets the budget. Regression for Codex review of PR #1203 (P2: amq-board
// always read the default homes with the default budget).
func TestBoardReadsUsageSettings(t *testing.T) {
	// The default homes come from the environment; they must name an empty
	// temporary home, never the real one or an inherited CLAUDE_CONFIG_DIR.
	userHome := t.TempDir()
	t.Setenv("HOME", userHome)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(userHome, ".claude"))
	t.Setenv("CODEX_HOME", filepath.Join(userHome, ".codex"))
	claude, err := filepath.Abs("../../internal/board/usage/testdata/claude")
	if err != nil {
		t.Fatal(err)
	}
	env := board.Env{Dir: "/work/demo", Now: func() time.Time { return time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC) }, Run: noGit{}}
	read := func(t *testing.T, settings string) *board.UsageView {
		t.Helper()
		home := t.TempDir()
		if err := os.MkdirAll(filepath.Join(home, ".amq"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".amq", "board.json"), []byte(settings), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, warnings := loadConfigFiles(t.TempDir(), home)
		if len(warnings) > 0 {
			t.Fatal(warnings)
		}
		return withUsage(context.Background(), board.Model{}, env, cfg.Usage, nil, nil).Usage
	}

	if u := read(t, `{"usage":{"enabled":false}}`); u != nil {
		t.Errorf("usage disabled still read: %+v", u)
	}
	// A listed home is read in addition to the default home.
	claudeJSON := filepath.ToSlash(claude)
	u := read(t, `{"usage":{"homes":{"claude":["`+claudeJSON+`"]},"budget":{"wall":"5s","bytes":"1B"}}}`)
	if u == nil {
		t.Fatal("usage not read")
	}
	var keys []string
	partial := false
	for _, a := range u.Accounts {
		if a.Harness == boardusage.Claude {
			keys = append(keys, a.Key)
			partial = partial || (strings.Contains(a.Key, "testdata") && a.Partial)
		}
	}
	if len(keys) != 2 || !strings.HasSuffix(keys[0], ".claude") || !strings.Contains(keys[1], "testdata") {
		t.Fatalf("claude accounts = %v, want the default home and the listed one", keys)
	}
	if !partial {
		t.Errorf("a 1 byte budget read the whole listed home: %+v", u.Accounts)
	}
}

// Regression: `amq-board dismiss` with no --message reported "message not
// found" instead of naming the missing flag (seen by the owner 2026-11-01).
func TestConfiguredPagesRejectHiddenCLIViews(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("HOME", t.TempDir())
	if err := os.MkdirAll(filepath.Join(dir, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	body := `{"pages":["home"],"landing_view":"home","nav_layout":"sidebar"}`
	if err := os.WriteFile(filepath.Join(dir, ".amq", board.ConfigFile), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := run([]string{"--view", "inbox"}); got != exitUsage {
		t.Fatalf("hidden --view exit = %d, want %d", got, exitUsage)
	}
	if got := run([]string{"--help"}); got != 0 {
		t.Fatalf("configured --help exit = %d", got)
	}
}

func TestOwnerCommandWithoutMessageIsAUsageError(t *testing.T) {
	if got := runOwner("dismiss", nil); got != exitUsage {
		t.Fatalf("runOwner(dismiss) = %d, want usage exit %d", got, exitUsage)
	}
}
