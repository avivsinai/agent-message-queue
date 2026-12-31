package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/loginservice"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

const floodEnv = "AMQ_BOARD_TEST_FLOOD"
const parentExitEnv = "AMQ_BOARD_TEST_PARENT_EXIT"
const parentModeEnv = "AMQ_BOARD_TEST_PARENT_MODE"
const stdinChildEnv = "AMQ_BOARD_TEST_STDIN_CHILD"

var testLabelKey = bytes.Repeat([]byte{0x5a}, 32)

// historyFixtureEnv carries the base_root for the empty-history enumerator the
// watch fixture runs via the shared test binary (see TestMain).
const historyFixtureEnv = "AMQ_BOARD_TEST_HISTORY_FIXTURE"
const historyInstructionEnv = "AMQ_BOARD_TEST_HISTORY_INSTRUCTION"
const historyUnrecordedCountEnv = "AMQ_BOARD_TEST_UNRECORDED_COUNT"

// The CLI owns .amqrc resolution for both a quiet check and a notify pass;
// Check stays pure and its default claim remedy remains backward-compatible.
func TestFloorDispatchNextReadsProjectLead(t *testing.T) {
	project := t.TempDir()
	base := filepath.Join(project, ".agent-mail")
	if err := os.Mkdir(base, 0700); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(base, identity, "00112233445566778899aabbccddeeff")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(project, ".amqrc")
	for _, tc := range []struct {
		name string
		body []byte
		want bool
	}{
		{name: "configured", body: []byte(`{"dispatch":{"lead":"claude"}}`), want: true},
		{name: "unset", body: []byte(`{"root":".agent-mail"}`)},
		{name: "missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if len(tc.body) > 0 {
				if err := os.WriteFile(path, tc.body, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if enabled, err := floorDispatchNext(store); err != nil || enabled != tc.want {
				t.Fatalf("project dispatch lead: enabled=%v want=%v err=%v", enabled, tc.want, err)
			}
		})
	}
}

// amqTestExe is the one amq binary the package builds for the run; every
// test that needs the real CLI uses the same built file. The build is lazy:
// a focused run of one unrelated test pays no build.
var (
	amqTestOnce sync.Once
	amqTestExe  string
	amqTestDir  string
	// Capture the private tool path and shared Go caches before individual
	// tests install fake providers or change their own environment.
	amqTestBuildEnv []string
)

func amqBoardTestPackageDir() string {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		panic("amq-board test package source path unavailable")
	}
	return filepath.Dir(file)
}

func amqTestBuildCommandEnv() []string {
	env := append([]string(nil), amqTestBuildEnv...)
	return append(env, "GOTMPDIR="+os.Getenv("GOTMPDIR"), "TMPDIR="+os.Getenv("TMPDIR"), "TMP="+os.Getenv("TMP"), "TEMP="+os.Getenv("TEMP"))
}

func assertAMQTestBuildTemp(env []string) {
	check := exec.Command("go", "env", "GOTMPDIR")
	check.Dir = amqBoardTestPackageDir()
	check.Env = env
	out, err := check.CombinedOutput()
	if err != nil {
		fmt.Fprintf(os.Stderr, "check amq test build temp: %v: %s\n", err, out)
		os.Exit(1)
	}
	if got, want := strings.TrimSpace(string(out)), os.Getenv("GOTMPDIR"); got != want {
		fmt.Fprintf(os.Stderr, "amq test build GOTMPDIR = %q, want private %q\n", got, want)
		os.Exit(1)
	}
}

func buildAMQTestBinary() {
	amqTestOnce.Do(func() {
		dir, err := os.MkdirTemp(os.Getenv("GOTMPDIR"), "amq-board-test-bin")
		if err != nil {
			fmt.Fprintf(os.Stderr, "amq test binary dir: %v\n", err)
			os.Exit(1)
		}
		amqTestDir = dir
		// Name the binary amq so PATH resolution finds it directly; parallel
		// callers put filepath.Dir(amqTestExe) on PATH instead of writing a
		// wrapper script, which races concurrent fork/exec (ETXTBSY).
		name := "amq"
		if runtime.GOOS == "windows" {
			name = "amq.exe"
		}
		exe := filepath.Join(dir, name)
		env := amqTestBuildCommandEnv()
		assertAMQTestBuildTemp(env)
		if err := testenv.BuildGoProgram(context.Background(), testenv.GoBuildOptions{
			Dir: amqBoardTestPackageDir(), Env: env, Output: exe, Packages: []string{"../amq"},
		}); err != nil {
			fmt.Fprintf(os.Stderr, "build amq for tests in %s: %v\n", amqBoardTestPackageDir(), err)
			os.Exit(1)
		}
		amqTestExe = exe
	})
}

func TestProductionAMQChildIgnoresTestWalkCeiling(t *testing.T) {
	buildAMQTestBinary()
	outer := filepath.Join(t.TempDir(), "outer")
	project := filepath.Join(outer, "repo", "nested")
	if out, err := exec.Command("git", "init", "-q", outer).CombinedOutput(); err != nil {
		t.Fatalf("git init outer: %v: %s", err, out)
	}
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	invalid := filepath.Join(outer, ".amqrc")
	if err := os.WriteFile(invalid, []byte("not-json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(ceiling string) []byte {
		t.Helper()
		cmd := exec.Command(amqTestExe, "env", "--json")
		cmd.Dir = project
		cmd.Env = append(os.Environ(), "AM_ROOT=", "AM_ME=", "AMQ_NO_UPDATE_CHECK=1", "AMQ_TEST_WALK_CEILING="+ceiling)
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("production child accepted ancestor state with ceiling %q: %s", ceiling, out)
		}
		return out
	}
	withoutCeiling := run("")
	withCeiling := run(filepath.Join(outer, "repo"))
	if !bytes.Equal(withCeiling, withoutCeiling) || !strings.Contains(string(withCeiling), invalid) {
		t.Fatalf("test-only ceiling changed production discovery:\nwithout: %s\nwith: %s", withoutCeiling, withCeiling)
	}
}

// Owner-action tests start with the environment of a plain owner terminal.
// Individual tests add a named harness marker when that is the case under test.
var boardOwnerIdentityEnvironment = []string{
	"AM_ME", "AM_ROOT", "AM_BASE_ROOT", "AM_SESSION", "AM_ROOT_ID", "AM_BASE_ROOT_ID",
	sessionguard.ClaudeSessionEnv, sessionguard.ClaudeHostSessionEnv, sessionguard.ClaudeEnv,
	sessionguard.ClaudeChildSessionEnv, sessionguard.AIAgentEnv,
	sessionguard.CodexThreadEnv, sessionguard.PiSessionEnv, sessionguard.ManagedSessionEnv,
}

func clearOwnerActionTestEnvironment() {
	for _, name := range sessionguard.AgentSessionMarkers() {
		_ = os.Unsetenv(name)
	}
}

func serveInstructionHistoryFixture(root string) {
	if len(os.Args) > 2 && os.Args[1] == "instruction" && os.Args[2] == "list" {
		mode := os.Getenv(historyInstructionEnv)
		if !strings.Contains(strings.Join(os.Args, " "), "--state open") {
			if path := os.Getenv(historyUnrecordedCountEnv); path != "" {
				if file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
					_, _ = fmt.Fprintln(file, "read")
					_ = file.Close()
				}
			}
		}
		if mode == "5" && !strings.Contains(strings.Join(os.Args, " "), "--state open") {
			fmt.Fprintln(os.Stderr, "unrecorded read failed")
			os.Exit(1)
		}
		if (mode == "3" || mode == "4" || mode == "7" || mode == "9") && !strings.Contains(strings.Join(os.Args, " "), "--state open") {
			id := "capture-1"
			if mode == "7" {
				id = "capture-2"
			}
			sum := sha256.Sum256([]byte("watch order"))
			fmt.Printf(`[{"record":{"message_id":%q,"type":"terminal_capture","words":"watch order","created":"2026-01-02T03:04:05Z","capture":{"schema":1,"type":"terminal_prompt","captured_at":"2026-01-02T03:04:05Z","body_sha256":%q,"source":{"channel":"terminal","harness":"claude","native_session":"native","seat":"lead","target_id":"target","instance":"instance","event_id":%q,"method":"UserPromptSubmit"}}},"lifecycle":{"state":"unpromoted"}}]`, id, hex.EncodeToString(sum[:]), id)
			return
		}
		fmt.Print(`[{"record":{"message_id":"capture-1","type":"instruction","words":"watch order","created":"2026-01-02T03:04:05Z"},"lifecycle":{"type":"instruction","state":"open","current_id":"promote-1","promotion_id":"promote-1","promoted_at":"2026-01-02T03:04:05Z","assignee":"coder"}}]`)
		return
	}
	if len(os.Args) < 2 {
		return
	}
	switch os.Args[1] {
	case "env":
		fmt.Printf("{\"base_root\":%q}\n", root)
	case "session":
		fmt.Print("{\"sessions\":[]}\n")
	case "who":
		if os.Getenv(historyInstructionEnv) == "9" {
			fmt.Fprintln(os.Stderr, "who failed")
			os.Exit(1)
		}
		fmt.Print("[]\n")
	case "thread":
		if len(os.Args) < 3 {
			return
		}
		switch os.Args[2] {
		case "open":
			fmt.Print("{\"schema\":\"amq/thread-open/v1\"}\n")
		case "list":
			mode := os.Getenv(historyInstructionEnv)
			if mode == "6" {
				fmt.Fprintln(os.Stderr, "history failed")
				os.Exit(1)
			}
			if mode == "2" || mode == "3" || mode == "5" || mode == "9" {
				fmt.Printf("{\"schema\":\"amq/thread-list/v1\",\"base_root\":%q,\"threads\":[],\"coverage\":{\"complete\":true,\"skipped\":[]}}\n", root)
				return
			}
			id := "promote-1"
			if mode == "4" || mode == "7" {
				id = "capture-1"
				if mode == "7" {
					id = "capture-2"
				}
			}
			fmt.Printf("{\"schema\":\"amq/thread-list/v1\",\"base_root\":%q,\"threads\":[{\"thread_id\":\"owner-instructions\",\"roots\":[{\"root\":%q,\"session\":\"\",\"agents\":[\"lead\",\"user\"],\"message_ids\":[%q]}]}],\"coverage\":{\"complete\":true,\"skipped\":[]}}\n", root, root, id)
		case "--id":
			mode := os.Getenv(historyInstructionEnv)
			if mode == "2" || mode == "3" || mode == "5" || mode == "9" {
				fmt.Print("[]\n")
				return
			}
			if mode == "4" || mode == "7" {
				id := "capture-1"
				if mode == "7" {
					id = "capture-2"
				}
				fmt.Printf(`[{"id":%q,"thread":"owner-instructions","from":"user","to":["user"],"kind":"event","created":"2026-01-02T03:04:05Z","context":{"owner_input":{"schema":1}}}]`, id)
				return
			}
			fmt.Print(`[{"id":"promote-1","thread":"owner-instructions","from":"lead","to":["user"],"kind":"event","created":"2026-01-02T03:04:05Z","refs":["capture-1"],"context":{"instruction_lifecycle":{"schema":1,"operation":"promote","actor":"lead","channel":"agent_session","instruction_id":"capture-1","kind":"instruction","assignee":"coder"}}}]`)
		}
	}
}

func isolateBoardTestPATH() {
	tools, err := os.MkdirTemp("", "amq-board-test-path-")
	if err != nil {
		panic(err)
	}
	suffix := ""
	if runtime.GOOS == "windows" {
		suffix = ".exe"
	}
	for _, name := range []string{"go", "node", "git", "tmux"} {
		path, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		target := filepath.Join(tools, name+suffix)
		if err := os.Symlink(path, target); err != nil {
			if linkErr := os.Link(path, target); linkErr != nil {
				panic(fmt.Sprintf("isolate %s on test PATH: %v; hard link: %v", name, err, linkErr))
			}
		}
	}
	base := "/usr/bin:/bin:/usr/sbin:/sbin"
	if runtime.GOOS == "windows" {
		base = os.Getenv("SystemRoot") + `\System32`
	}
	if err := os.Setenv("PATH", tools+string(os.PathListSeparator)+base); err != nil {
		panic(err)
	}
}

// TestMain doubles as a command that floods stdout, so the runner is tested
// against a real child process.
func TestMain(m *testing.M) {
	if mode := os.Getenv(stdinChildEnv); mode != "" {
		_, _ = io.Copy(io.Discard, os.Stdin)
		if mode == "late" {
			_, _ = fmt.Fprint(os.Stdout, "late output")
		}
		os.Exit(0)
	}
	if ready := os.Getenv(parentExitEnv); ready != "" {
		mode := os.Getenv(parentModeEnv)
		childMode := "late"
		if mode == "prefix" {
			_, _ = fmt.Fprint(os.Stdout, "prefix")
			childMode = "hold"
		}
		child := exec.Command(os.Args[0])
		child.Env = append(os.Environ(), stdinChildEnv+"="+childMode)
		child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := child.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if err := os.WriteFile(ready, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	clearOwnerActionTestEnvironment()
	boardRunFromStore = func(string) error { return nil }
	if amq := os.Getenv("AMQ_BOARD_TEST_FORWARD_TO"); amq != "" {
		notify := func(endpoint string) {
			client := http.Client{Timeout: 5 * time.Second}
			resp, err := client.Get(endpoint)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			_ = resp.Body.Close()
		}
		if endpoint := os.Getenv("AMQ_BOARD_TEST_REPLY_STARTED"); endpoint != "" && os.Args[1] == "reply" {
			notify(endpoint)
		}
		if endpoint := os.Getenv("AMQ_BOARD_TEST_QUESTION_OPEN"); endpoint != "" && os.Args[1] == "thread" && os.Args[2] == "open" {
			notify(endpoint)
		}
		if marker := os.Getenv("AMQ_BOARD_TEST_VERSION_FAILS"); marker != "" && os.Args[1] == "--version" {
			if _, err := os.Stat(marker); err == nil {
				os.Exit(1)
			}
		}
		cmd := exec.Command(amq, os.Args[1:]...)
		if replace := os.Getenv("AMQ_BOARD_TEST_SEAT_REPLACE"); replace != "" && len(os.Args) > 3 && slices.Equal(os.Args[1:4], []string{"launch", "seat", "replace"}) {
			cmd = exec.Command("/bin/sh", append([]string{"-c", replace, "amq"}, os.Args[1:]...)...)
		}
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
	if root, ok := os.LookupEnv(historyFixtureEnv); ok {
		// The shared binary avoids ETXTBSY races from parallel watch tests.
		if os.Getenv(historyInstructionEnv) != "" {
			serveInstructionHistoryFixture(root)
		} else {
			fmt.Printf("{\"schema\":\"amq/thread-list/v1\",\"base_root\":%q,\"threads\":[],\"coverage\":{\"complete\":true,\"skipped\":[]}}\n", root)
		}
		os.Exit(0)
	}
	// This fake CLI is an ordinary selected test in a child process. Its parent
	// prepares AM_ROOT and the other queue pins for each individual invocation.
	if os.Getenv("AMQ_TEST_TEAM_CONTROL") == "1" {
		os.Exit(m.Run())
	}
	loginservice.Run = func(string, ...string) error { return errors.New("tests run no service manager") }
	loginservice.RunOutput = func(string, ...string) (string, error) { return "", errors.New("tests run no service manager") }
	realHome, err := os.UserHomeDir()
	if err != nil {
		panic(err)
	}
	realKey := filepath.Join(realHome, ".amq", "board-label-key")
	before, beforeErr := os.Stat(realKey)
	if beforeErr != nil && !os.IsNotExist(beforeErr) {
		panic(beforeErr)
	}
	// Child modes above re-exec before this point and keep the parent's
	// environment. Tests that need a different home set their own serially.
	testenv.RunWithPrivateHomeAndSetup(m, func() {
		// exec.Command resolves providers before child Env applies. Isolate
		// PATH here so the tool links share the private tree's cleanup (#3140).
		isolateBoardTestPATH()
		amqTestBuildEnv = os.Environ()
		// The real test runner starts without owner identity. Clear the
		// private queue pins too; owner-action fixtures must look like a
		// plain owner terminal, while AMQ_GLOBAL_ROOT stays isolated.
		for _, name := range boardOwnerIdentityEnvironment {
			_ = os.Unsetenv(name)
		}
		home, err := os.UserHomeDir()
		if err != nil {
			panic(err)
		}
		if err := os.MkdirAll(filepath.Join(home, ".amq"), 0o700); err != nil {
			panic(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".amq", "board-label-key"), testLabelKey, 0o600); err != nil {
			panic(err)
		}
	}, func() {
		after, afterErr := os.Stat(realKey)
		switch {
		case afterErr != nil && !os.IsNotExist(afterErr):
			panic(afterErr)
		case beforeErr == nil && afterErr != nil,
			beforeErr != nil && afterErr == nil,
			beforeErr == nil && afterErr == nil && (before.Size() != after.Size() || before.ModTime() != after.ModTime() || !os.SameFile(before, after)):
			panic("test touched the real board label key")
		}
		if amqTestDir != "" {
			_ = os.RemoveAll(amqTestDir)
		}
		if boardTestDir != "" {
			_ = os.RemoveAll(boardTestDir)
		}
	})
}

// Codex review of PR #1200: provider stdout was buffered in full before the
// 1 MiB check, so a noisy provider could exhaust memory.
func TestProviderOutputStopsAtLimit(t *testing.T) {
	t.Setenv(floodEnv, "1")
	out, err := execRunner{}.RunLimited(context.Background(), t.TempDir(), []string{os.Args[0]}, 1<<20)
	if err == nil || !strings.Contains(err.Error(), "output over 1048576 bytes") || out != nil {
		t.Fatalf("RunLimited = %d bytes, %v; want an output-limit error and no output", len(out), err)
	}
	var limit *board.OutputLimitError
	if !errors.As(err, &limit) || limit.Program != os.Args[0] || limit.Max != 1<<20 {
		t.Fatalf("RunLimited error type = %#v", err)
	}
}

// Regression: owner route checks lost a completed amq command's output when
// full-package load delayed the pipe copy beyond exec.WaitDelay.
func TestRunLimitedReadsOutputAfterProcessExit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX sh")
	}
	stdinR, stdinW := io.Pipe()
	defer func() { _ = stdinR.Close() }()
	defer func() { _ = stdinW.Close() }()
	ready := filepath.Join(t.TempDir(), "ready")
	t.Setenv(parentExitEnv, ready)
	t.Setenv(parentModeEnv, "late")
	type result struct {
		out []byte
		err error
	}
	results := make(chan result, 1)
	go func() {
		out, err := (execRunner{stdin: stdinR}).RunLimited(context.Background(), t.TempDir(), []string{os.Args[0]}, 1<<20)
		results <- result{out: out, err: err}
	}()
	readyDeadline := time.Now().Add(5 * time.Second)
	leaderPID := 0
	for leaderPID == 0 {
		raw, _ := os.ReadFile(ready)
		leaderPID, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
		if leaderPID == 0 {
			if time.Now().After(readyDeadline) {
				t.Fatal("the command did not reach its exit gate")
			}
			runtime.Gosched()
		}
	}
	for pidAlive(leaderPID) {
		if time.Now().After(readyDeadline) {
			t.Fatal("the command leader did not exit")
		}
		runtime.Gosched()
	}

	// The parent has exited but its child cannot write until stdin closes.
	// Wait past the old bound to prove the runner itself is still reading.
	delay := time.NewTimer(2 * pipeCloseDelay)
	defer delay.Stop()
	var got result
	early := false
	select {
	case got = <-results:
		early = true
	case <-delay.C:
	}
	_ = stdinW.Close()
	if !early {
		select {
		case got = <-results:
		case <-time.After(5 * time.Second):
			t.Fatal("the released output was not read")
		}
	}
	if early {
		t.Fatalf("RunLimited returned before the gated output: out=%q err=%v", got.out, got.err)
	}
	if got.err != nil || string(got.out) != "late output" {
		t.Fatalf("RunLimited = %q, %v; want late output", got.out, got.err)
	}
}

// Commit 760c6da4a: a closed stdin after early exit is not a command error.
func TestRunLimitedIgnoresClosedStdinAfterSuccessfulExit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX sh")
	}
	input := strings.Repeat("x", 4<<20)
	for range 40 {
		out, err := (execRunner{stdin: strings.NewReader(input)}).RunLimited(context.Background(), t.TempDir(), []string{"sh", "-c", "exit 0"}, 1<<20)
		if err != nil || len(out) != 0 {
			t.Fatalf("RunLimited = %q, %v; want successful empty output", out, err)
		}
	}
}

// Commit 760c6da4a: a closed stdin after early exit is not a command error.
func TestRunStreamIgnoresClosedStdinAfterSuccessfulExit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX sh")
	}
	input := strings.Repeat("x", 4<<20)
	for range 40 {
		err := (execRunner{stdin: strings.NewReader(input)}).RunStream(context.Background(), t.TempDir(), []string{"sh", "-c", "exit 0"}, 1<<20, func(r io.Reader) error {
			_, err := io.Copy(io.Discard, r)
			return err
		})
		if err != nil {
			t.Fatalf("RunStream: %v", err)
		}
	}
}

// Maintainer review 20:07Z: finite input must not keep cmd.Wait blocked.
func TestRunStreamBoundsInheritedStdinAfterProcessExit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX sh")
	}
	input := strings.Repeat("x", 4<<20)
	gate := filepath.Join(t.TempDir(), "release")
	defer func() { _ = os.WriteFile(gate, []byte("release\n"), 0o600) }()
	argv := []string{"sh", "-c", `exec 3<&0; (n=0; while [ "$n" -lt 30 ] && [ ! -f "$1" ] && [ -d "${1%/*}" ]; do sleep 1; n=$((n+1)); done) <&3 >/dev/null 2>&1 & printf ok; exit 0`, "sh", gate}
	var out []byte
	done := make(chan error, 1)
	go func() {
		done <- (execRunner{stdin: strings.NewReader(input)}).RunStream(context.Background(), t.TempDir(), argv, 1<<20, func(r io.Reader) error {
			var err error
			out, err = io.ReadAll(r)
			return err
		})
	}()
	select {
	case err := <-done:
		if err != nil || string(out) != "ok" {
			t.Fatalf("RunStream = %q, %v; want ok", out, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RunStream waited for a descendant that holds stdin")
	}
}

// Maintainer review 07:07Z: nonempty stderr must not hide an incomplete drain.
func TestRunStreamPreservesIncompleteOutputWithStderr(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX sh")
	}
	gate := filepath.Join(t.TempDir(), "release")
	argv := []string{"sh", "-c", `(n=0; while [ "$n" -lt 30 ] && [ ! -f "$1" ] && [ -d "${1%/*}" ]; do sleep 1; n=$((n+1)); done) >/dev/null &
printf 'prefix'
printf 'drain-warning' >&2
exit 0`, "sh", gate}
	defer func() { _ = os.WriteFile(gate, []byte("release\n"), 0o600) }()
	var out []byte
	done := make(chan error, 1)
	go func() {
		done <- (execRunner{}).RunStream(context.Background(), t.TempDir(), argv, 1<<20, func(r io.Reader) error {
			var readErr error
			out, readErr = io.ReadAll(r)
			return readErr
		})
	}()
	var err error
	select {
	case err = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("RunStream waited for a descendant that holds stderr")
	}
	if err == nil || !strings.Contains(err.Error(), "incomplete output") || string(out) != "prefix" {
		t.Fatalf("output = %q, error = %v; want prefix with incomplete-output error", out, err)
	}
}

// Review of PR #2476 at a56723e: the runners returned while the stdin copy
// was still inside the caller's Read, so streamHistoryList closed its
// iter.Pull reader concurrently with next (a -race report in 4 of 20 runs).
type blockedInputReader struct {
	entered chan struct{}
	release chan struct{}
	inRead  atomic.Bool
}

func (r *blockedInputReader) Read([]byte) (int, error) {
	r.inRead.Store(true)
	close(r.entered)
	<-r.release
	r.inRead.Store(false)
	return 0, io.EOF
}

func TestRunnersFinishInputBeforeReturn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX sh")
	}
	for _, runner := range []string{"limited", "stream"} {
		t.Run(runner, func(t *testing.T) {
			input := &blockedInputReader{entered: make(chan struct{}), release: make(chan struct{})}
			pidFile := filepath.Join(t.TempDir(), "pid")
			argv := []string{"sh", "-c", `printf '%s\n' "$$" > "$1"; exit 0`, "sh", pidFile}
			done := make(chan bool, 1)
			go func() {
				if runner == "limited" {
					_, _ = (execRunner{stdin: input}).RunLimited(context.Background(), t.TempDir(), argv, 1<<20)
				} else {
					_ = (execRunner{stdin: input}).RunStream(context.Background(), t.TempDir(), argv, 1<<20, func(r io.Reader) error {
						_, err := io.Copy(io.Discard, r)
						return err
					})
				}
				done <- input.inRead.Load()
			}()
			<-input.entered
			deadline := time.Now().Add(5 * time.Second)
			pid := 0
			for pid == 0 || pidAlive(pid) {
				if time.Now().After(deadline) {
					t.Fatal("the command did not exit")
				}
				raw, _ := os.ReadFile(pidFile)
				pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
				runtime.Gosched()
			}
			select {
			case <-done:
				t.Fatal("runner returned while its stdin copy was inside Read")
			case <-time.After(2 * pipeCloseDelay):
			}
			close(input.release)
			if stillReading := <-done; stillReading {
				t.Fatal("runner returned while its stdin copy was inside Read")
			}
		})
	}
}

type syntheticErrorReader struct{ err error }

func (r syntheticErrorReader) Read([]byte) (int, error) { return 0, r.err }

// Maintainer review 07:07Z: nonempty stderr must not hide a stdin reader error.
func TestRunnersPreserveStdinReaderErrorWithStderr(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX sh")
	}
	for _, source := range []struct {
		name string
		err  error
	}{{name: "synthetic", err: errors.New("synthetic reader failure")}, {name: "closed source", err: os.ErrClosed}} {
		t.Run(source.name, func(t *testing.T) {
			for _, runner := range []string{"limited", "stream"} {
				t.Run(runner, func(t *testing.T) {
					for range 10 {
						input := io.MultiReader(strings.NewReader("payload"), syntheticErrorReader{err: source.err})
						argv := []string{"sh", "-c", "cat >/dev/null; printf 'reader-warning' >&2"}
						var err error
						if runner == "limited" {
							_, err = (execRunner{stdin: input}).RunLimited(context.Background(), t.TempDir(), argv, 1<<20)
						} else {
							err = (execRunner{stdin: input}).RunStream(context.Background(), t.TempDir(), argv, 1<<20, func(r io.Reader) error {
								_, copyErr := io.Copy(io.Discard, r)
								return copyErr
							})
						}
						if !errors.Is(err, source.err) {
							t.Fatalf("error = %v; want source error %v", err, source.err)
						}
					}
				})
			}
		})
	}
}

// Review #2476: an inherited stdin whose writer stays open must not keep
// cmd.Wait blocked before the successful-output grace starts.
// Maintainer review 20:07Z: finite input must not keep cmd.Wait blocked.
func TestRunLimitedBoundsInheritedStdinAfterProcessExit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX sh")
	}
	input := strings.Repeat("x", 4<<20)
	gate := filepath.Join(t.TempDir(), "release")
	defer func() { _ = os.WriteFile(gate, []byte("release\n"), 0o600) }()
	argv := []string{"sh", "-c", `exec 3<&0; (n=0; while [ "$n" -lt 30 ] && [ ! -f "$1" ] && [ -d "${1%/*}" ]; do sleep 1; n=$((n+1)); done) <&3 >/dev/null 2>&1 & printf ok; exit 0`, "sh", gate}
	type result struct {
		out []byte
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := (execRunner{stdin: strings.NewReader(input)}).RunLimited(context.Background(), t.TempDir(), argv, 1<<20)
		done <- result{out, err}
	}()
	select {
	case got := <-done:
		if got.err != nil || string(got.out) != "ok" {
			t.Fatalf("RunLimited = %q, %v; want ok", got.out, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RunLimited waited for a descendant that holds stdin")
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
	return nil, errors.New("git: fatal: not a git repository (or any of the parent directories): .git")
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

// A project that sets no GitHub repository is not set up. Review of bead
// agent-message-queue-olnb found the same answer for a setting that the board
// refuses, so the owner of that setting read that nothing failed.
func TestBoardReportsARefusedGitHubRepositorySetting(t *testing.T) {
	for _, test := range []struct {
		name, project string
		absent        bool
	}{
		{name: "nothing set", project: `{}`, absent: true},
		{name: "entry is a URL", project: `{"forges":{"github":{"repos":["https://github.com/acme/app"]}}}`},
		{name: "not a list", project: `{"forges":{"github":{"repos":"acme/app"}}}`},
		{name: "file is not JSON", project: `{"forges":`},
	} {
		t.Run(test.name, func(t *testing.T) {
			home, dir := t.TempDir(), t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
			t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
			for folder, body := range map[string]string{home: `{"usage":{"enabled":false}}`, dir: test.project} {
				if err := os.Mkdir(filepath.Join(folder, ".amq"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(folder, ".amq", "board.json"), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cfg, _ := loadConfigFiles(dir, home)
			env := board.Env{Dir: dir, Now: time.Now, Run: noGit{}, LabelKey: testLabelKey, LookPath: func(string) (string, error) { return "", os.ErrNotExist }}
			for _, got := range acquireBoard(t.Context(), env, cfg, sourceOptions{}).Input.Results {
				if got.Name == "github" && (got.Result.Status != board.StatusUnavailable || got.Result.HomeAbsent != test.absent) {
					t.Fatalf("GitHub source = %+v, want unavailable with absent %v", got.Result, test.absent)
				}
			}
		})
	}
}

func legacyAccountAliasForTest(provider, home string) string {
	sum := sha256.Sum256([]byte("container\x00account-home\x00" + provider + "\x00" + boardusage.CanonicalHome(home)))
	return provider + "@container:" + hex.EncodeToString(sum[:6])
}

func writeLegacyAccountAliasConfig(t *testing.T, provider, accountHome string) string {
	t.Helper()
	home := os.Getenv("HOME")
	if err := os.MkdirAll(filepath.Join(home, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".amq", "board-label-key"), testLabelKey, 0o600); err != nil {
		t.Fatal(err)
	}
	legacy := legacyAccountAliasForTest(provider, accountHome)
	body := fmt.Sprintf(`{"usage":{"accounts":{%q:{"kind":"internal","label":"Lab"}}}}`, legacy)
	if err := os.WriteFile(filepath.Join(home, ".amq", "board.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return legacy
}

func TestLegacyAccountHomeAliasWarnsAndIsIgnored(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	if err := os.Mkdir(filepath.Join(home, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".amq", "board-label-key"), testLabelKey, 0o600); err != nil {
		t.Fatal(err)
	}
	codexHome := boardusage.CanonicalHome(filepath.Join(home, ".codex"))
	legacy := legacyAccountAliasForTest("openai", codexHome)
	current := board.AccountHomeAlias(testLabelKey, "openai", codexHome)
	unrelated := "openai@container:deadbeefcafe"
	body := fmt.Sprintf(`{"usage":{"accounts":{%q:{"kind":"internal","label":"Lab"},%q:{"kind":"metered"},%q:{"kind":"internal"}}}}`, legacy, current, unrelated)
	configPath := filepath.Join(home, ".amq", "board.json")
	if err := os.WriteFile(configPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, warnings := loadConfigFiles(t.TempDir(), home)
	if len(warnings) != 0 {
		t.Fatalf("legacy alias became a fatal warning: %q", warnings)
	}
	if len(cfg.Deprecations) != 1 || !strings.Contains(cfg.Deprecations[0], "from an older board version") || !strings.Contains(cfg.Deprecations[0], current) || !strings.Contains(cfg.Deprecations[0], "ignored") {
		t.Fatalf("legacy alias deprecations = %q, want keyed replacement %q", cfg.Deprecations, current)
	}
	if _, ok := cfg.Usage.Config.Accounts[legacy]; ok {
		t.Fatal("retired account declaration was not ignored")
	}
	if got := cfg.Usage.Config.Accounts[current].Kind; got != boardusage.KindMetered {
		t.Fatalf("current keyed declaration was dropped: %q", got)
	}
	if got := cfg.Usage.Config.Accounts[unrelated].Kind; got != boardusage.KindInternal {
		t.Fatalf("unrelated opaque declaration was dropped: %q", got)
	}
	stderr := captureStderr(t, func() { printDeprecations(cfg) })
	if strings.Count(stderr, "from an older board version") != 1 || !strings.Contains(stderr, current) {
		t.Fatalf("deprecation output = %q, want one keyed replacement", stderr)
	}
}

func TestLegacyAccountHomeAliasUsesDeclaredProvider(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.Mkdir(filepath.Join(home, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".amq", "board-label-key"), testLabelKey, 0o600); err != nil {
		t.Fatal(err)
	}
	piHome := "/opt/containers/agent-1/.pi"
	legacy := legacyAccountAliasForTest("anthropic", piHome)
	body := fmt.Sprintf(`{"usage":{"homes":{"pi":[%q]},"accounts":{%q:{"kind":"internal"}}}}`, piHome, legacy)
	if err := os.WriteFile(filepath.Join(home, ".amq", "board.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, warnings := loadConfigFiles(t.TempDir(), home)
	current := board.AccountHomeAlias(testLabelKey, "anthropic", piHome)
	if len(warnings) != 0 || len(cfg.Deprecations) != 1 || !strings.Contains(cfg.Deprecations[0], current) {
		t.Fatalf("Pi provider retirement: warnings=%q deprecations=%q, want %q", warnings, cfg.Deprecations, current)
	}
	if _, ok := cfg.Usage.Config.Accounts[legacy]; ok {
		t.Fatal("Pi home legacy declaration was not ignored")
	}
}

// Regression: `amq-board dismiss` with no --message reported "message not
// found" instead of naming the missing flag (seen by the owner 2026-11-01).
func TestOwnerCommandWithoutMessageIsAUsageError(t *testing.T) {
	if got := runOwner("dismiss", nil); got != exitUsage {
		t.Fatalf("runOwner(dismiss) = %d, want usage exit %d", got, exitUsage)
	}
}
