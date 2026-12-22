//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/chatwatch"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/update"
	"github.com/avivsinai/agent-message-queue/internal/usagetransport/command"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

func TestAddFlagsPreserveSenderAndCursorFilters(t *testing.T) {
	var stderr bytes.Buffer
	flags, err := parseFlags("add", []string{"--conv", "C123456", "--thread", "100.000004", "--since", "99.999999", "--from", " Alice  Example ", "--exclude-self", "systembot", "--notify", "worker", "--json"}, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if flags.from != " Alice  Example " || flags.self != "systembot" || flags.thread != "100.000004" || flags.since != "99.999999" || flags.notify != "worker" || !flags.json {
		t.Fatalf("lost add filters: %+v", flags)
	}
	if _, err := parseFlags("tick", []string{"--conv", "C123456"}, &stderr); err == nil {
		t.Fatal("tick accepted an add-only filter")
	}
	remove, err := parseFlags("remove", []string{"--json", "0123456789abcdef"}, &stderr)
	if err != nil || !remove.json || remove.watchID != "0123456789abcdef" {
		t.Fatalf("remove did not preserve its watch ID: %+v (%v)", remove, err)
	}
}

func TestConfigureRetainsLastGoodReaderOnInvalidJSON(t *testing.T) {
	base := filepath.Join(t.TempDir(), "queue")
	if err := fsq.EnsureRootDirs(base); err != nil {
		t.Fatal(err)
	}
	baseID, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	route := chatwatch.Route{Root: base, RootID: baseID, BaseRoot: base, BaseRootID: baseID}
	r := chatwatch.Registry{BaseRoot: base, BaseRootID: baseID}
	before := chatwatch.Config{Schema: chatwatch.Schema, BaseRoot: base, BaseRootID: baseID, Reader: chatwatch.ReaderConfig{Command: []string{filepath.Join(base, "last-good-reader")}}, Alert: chatwatch.Recipient{Handle: "worker", Route: route}}
	if err := r.WriteConfig(before); err != nil {
		t.Fatal(err)
	}
	cc := commandContext{registry: r, selected: route}
	var stdout, stderr bytes.Buffer
	code := executeConfigure(context.Background(), cc, strings.NewReader(""), &stdout, &stderr, cliFlags{readerJSON: `{"command":[],"raw_reply":"is not configuration"}`})
	if code != 2 {
		t.Fatalf("invalid configuration exit %d: %s", code, stderr.String())
	}
	after, err := r.ReadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if after.Reader.Command[0] != before.Reader.Command[0] || after.BaseRootID != before.BaseRootID || after.Alert != before.Alert {
		t.Fatalf("last good configuration changed: %+v", after)
	}
}

func TestRunConfigReloadRetainsLastGoodAndRequiresRestart(t *testing.T) {
	base := filepath.Join(t.TempDir(), "queue")
	if err := fsq.EnsureRootDirs(base); err != nil {
		t.Fatal(err)
	}
	baseID, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	registry := chatwatch.Registry{BaseRoot: base, BaseRootID: baseID}
	route := chatwatch.Route{Root: base, RootID: baseID, BaseRoot: base, BaseRootID: baseID}
	cfg := chatwatch.Config{Schema: chatwatch.Schema, BaseRoot: base, BaseRootID: baseID,
		Reader: chatwatch.ReaderConfig{Command: []string{"/bin/echo"}},
		Alert:  chatwatch.Recipient{Handle: "worker", Route: route}}
	if err := registry.WriteConfig(cfg); err != nil {
		t.Fatal(err)
	}
	logs := map[string]string{}
	entries := 0
	logChanged := func(key, text string) {
		if text == "" {
			delete(logs, key)
			return
		}
		if key == "config" && text != logs[key] {
			entries++
			logs[key] = text
		}
	}
	path := filepath.Join(base, chatwatch.DirName, "config.json")
	if err := os.WriteFile(path, []byte("{malformed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := reloadRunConfig(registry, cfg, logChanged); err != nil || entries != 1 {
		t.Fatalf("malformed reload = %v, log entries %d", err, entries)
	}
	if err := registry.WriteConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if err := reloadRunConfig(registry, cfg, logChanged); err != nil || logs["config"] != "" {
		t.Fatalf("recovered config retained a stale log: %v, %v", err, logs)
	}
	if err := os.WriteFile(path, []byte("{malformed again"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := reloadRunConfig(registry, cfg, logChanged); err != nil || entries != 2 {
		t.Fatalf("new incident was suppressed after recovery: %v, entries %d", err, entries)
	}
	changed := cfg
	changed.Reader.Command = []string{"/bin/echo", "changed-identity"}
	if err := registry.WriteConfig(changed); err != nil {
		t.Fatal(err)
	}
	if err := reloadRunConfig(registry, cfg, logChanged); !errors.Is(err, errRestartRequired) {
		t.Fatalf("changed reader identity did not require restart: %v", err)
	}
}

func TestChatWatchEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess and command-line proof")
	}
	if os.Getenv("HOME") == "" {
		t.Fatal("HOME is required for a private command-line fixture")
	}
	home, err := os.MkdirTemp(os.Getenv("HOME"), ".amq-chatwatch-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv(update.EnvNoUpdateCheck, "1")
	t.Setenv(update.EnvCacheDir, filepath.Join(home, "cache"))
	bin := filepath.Join(home, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	repo, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	build := func(packageName, name string, errCh chan<- error) {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "go", "build", "-o", filepath.Join(bin, name), "./"+packageName)
		cmd.Dir = repo
		output, err := cmd.CombinedOutput()
		if err != nil {
			errCh <- fmt.Errorf("build %s: %v\n%s", packageName, err, output)
			return
		}
		errCh <- nil
	}
	// Build the three binaries concurrently: sequential go build invocations
	// dominated this end-to-end test's wall time.
	bins := []struct{ pkg, name string }{
		{"cmd/amq", "amq"},
		{"cmd/amq-chatwatch", "amq-chatwatch"},
		{"cmd/amq-chatwatch/testdata/fake-reader", "fake-reader"},
	}
	errCh := make(chan error, len(bins))
	for _, b := range bins {
		go build(b.pkg, b.name, errCh)
	}
	for range bins {
		if err := <-errCh; err != nil {
			t.Fatal(err)
		}
	}
	amqBin := filepath.Join(bin, "amq")
	chatBin := filepath.Join(bin, "amq-chatwatch")
	readerBin := filepath.Join(bin, "fake-reader")
	queue := filepath.Join(home, "queue")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CHATWATCH_TEST_CANARY", filepath.Join(home, "must-not-execute"))
	t.Setenv("AM_ROOT", queue)
	t.Setenv("AM_BASE_ROOT", queue)
	t.Setenv("AM_SESSION", "")
	t.Setenv("AM_ME", "user")
	t.Setenv("AMQ_GLOBAL_ROOT", "")
	for _, key := range []string{"AM_ROOT_ID", "AM_BASE_ROOT_ID"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("AMQ_WAKE_OWNER", "")
	// This CLI fixture is the owner terminal, even when the test process runs
	// inside a managed seat. Do not leak the parent's harness identity into it.
	for _, key := range sessionguard.AgentSessionMarkers() {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("AMQ_NO_SELF_UPGRADE", "1")
	setMode := func(mode string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bin, "mode"), []byte(mode), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	setMode("ok")
	run := func(name string, want int, args ...string) ([]byte, []byte) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Dir = repo
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		code := 0
		if err != nil {
			if ctx.Err() != nil {
				t.Fatalf("%s timed out: %v\n%s\n%s", name, err, stdout.String(), stderr.String())
			}
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				t.Fatalf("%s: %v\n%s\n%s", name, err, stdout.String(), stderr.String())
			}
			code = exit.ExitCode()
		}
		if code != want {
			t.Fatalf("%s exit %d, expected %d:\n%s\n%s", name, code, want, stdout.String(), stderr.String())
		}
		return stdout.Bytes(), stderr.Bytes()
	}
	if _, errOut := run(amqBin, 0, "init", "--root", queue, "--agents", "user"); strings.TrimSpace(string(errOut)) != "" {
		t.Logf("queue setup: %s", errOut)
	}
	envOut, _ := run(amqBin, 0, "env", "--root", queue, "--json")
	var queueEnv struct {
		RootID     string `json:"root_id"`
		BaseRootID string `json:"base_root_id"`
	}
	if err := json.Unmarshal(envOut, &queueEnv); err != nil || queueEnv.RootID == "" || queueEnv.BaseRootID == "" {
		t.Fatalf("queue did not provide authenticated IDs: %s (%v)", envOut, err)
	}
	t.Setenv("AM_ROOT_ID", queueEnv.RootID)
	t.Setenv("AM_BASE_ROOT_ID", queueEnv.BaseRootID)
	if _, envErr := run(amqBin, 0, "env", "--json"); len(envErr) != 0 {
		t.Fatalf("fixture context returned unexpected diagnostics: %s", envErr)
	}
	run(chatBin, 2, "add", "--conv", "NOT VALID", "--notify", "user", "--json")
	unsafeConfig, _ := json.Marshal(map[string]any{
		"command":      []string{readerBin, "--profile", "scratch"},
		"archive_host": "https://operator@archive.example.invalid",
	})
	run(chatBin, 2, "configure", "--reader-json", string(unsafeConfig), "--alert", "user", "--json")
	whoOut, _ := run(amqBin, 0, "who", "--root", queue, "--strict", "--json")
	var roster []struct {
		Agents []struct {
			Handle string `json:"handle"`
		} `json:"agents"`
	}
	if err := json.Unmarshal(whoOut, &roster); err != nil {
		t.Fatal(err)
	}
	for _, scope := range roster {
		for _, agent := range scope.Agents {
			if agent.Handle == "chat-watch" {
				t.Fatal("invalid archive host registered the sender before rejecting configuration")
			}
		}
	}
	readerConfig, _ := json.Marshal(map[string]any{
		"command":      []string{readerBin, "--profile", "scratch"},
		"archive_host": "https://archive.example.invalid/",
	})
	run(chatBin, 0, "configure", "--reader-json", string(readerConfig), "--alert", "user", "--json")
	add := func(extra ...string) string {
		t.Helper()
		args := []string{"add", "--conv", "C123456", "--from", " Alice  Example ", "--exclude-self", "systembot", "--notify", "user", "--json"}
		args = append(args, extra...)
		out, _ := run(chatBin, 0, args...)
		var response struct {
			Watch struct {
				ID            string `json:"id"`
				LastTS        string `json:"last_ts"`
				LastMessageID string `json:"last_message_id"`
			} `json:"watch"`
		}
		if err := json.Unmarshal(out, &response); err != nil || len(response.Watch.ID) != 16 {
			t.Fatalf("invalid add result: %s (%v)", out, err)
		}
		return response.Watch.ID
	}
	watchID := add("--since", "100.000000")
	first, _ := run(chatBin, 0, "tick", "--json")
	var summary chatwatch.TickSummary
	if err := json.Unmarshal(first, &summary); err != nil || summary.Notices != 1 || summary.Reads != 1 {
		t.Fatalf("first tick did not deliver exactly one notice: %s (%v)", first, err)
	}
	stateOut, _ := run(chatBin, 0, "list", "--json")
	var state chatwatch.State
	if err := json.Unmarshal(stateOut, &state); err != nil {
		t.Fatal(err)
	}
	if len(state.Watches) != 1 || state.Watches[0].LastTS != "100.000003" || state.Watches[0].Delivered != 1 || state.Watches[0].LastMessageID == "" {
		t.Fatalf("unexpected first cursor: %+v", state.Watches)
	}
	lastMessageID := state.Watches[0].LastMessageID
	mail, _ := run(amqBin, 0, "read", "--root", queue, "--me", "user", "--id", lastMessageID, "--json")
	// The cursor passes the filtered 100.000003 reply. A permalink belongs
	// to the delivered reply, not that later excluded timestamp.
	if !bytes.Contains(mail, []byte("Fake provider reply second line; $(touch")) ||
		!bytes.Contains(mail, []byte("thread `100.000000`")) ||
		!bytes.Contains(mail, []byte("https://archive.example.invalid/archives/C123456/p100000002?cid=C123456")) ||
		bytes.Contains(mail, []byte("old reply must not arrive")) || bytes.Contains(mail, []byte("sender filter must exclude this")) {
		t.Fatalf("wrong notice or filters: %s", mail)
	}
	if _, err := os.Stat(os.Getenv("CHATWATCH_TEST_CANARY")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("reply text executed as a command: %v", err)
	}
	out, _ := run(chatBin, 0, "tick", "--json")
	if err := json.Unmarshal(out, &summary); err != nil || summary.Notices != 0 {
		t.Fatalf("repeat tick duplicated reply: %s (%v)", out, err)
	}
	setMode("auth")
	authOut, authErr := run(chatBin, 6, "tick", "--json")
	if !bytes.Contains(authOut, []byte("sign_in_required")) || bytes.Contains(authOut, []byte("private provider")) || bytes.Contains(authErr, []byte("private provider")) {
		t.Fatalf("authentication failure exposed provider data or lacked its type: %s / %s", authOut, authErr)
	}
	deferred, _ := run(chatBin, 0, "tick", "--json")
	if err := json.Unmarshal(deferred, &summary); err != nil || summary.Skipped != 1 || summary.Reads != 0 {
		t.Fatalf("immediate retry ignored backoff: %s (%v)", deferred, err)
	}
	stateOut, _ = run(chatBin, 0, "list", "--json")
	if err := json.Unmarshal(stateOut, &state); err != nil || state.Watches[0].Delivered != 1 || state.Watches[0].LastTS != "100.000003" || state.Watches[0].LastError != "sign_in_required" {
		t.Fatalf("failed reader advanced or hid status: %s (%v)", stateOut, err)
	}
	listText, _ := run(chatBin, 0, "list")
	if !bytes.Contains(listText, []byte("sign_in_required; retry ")) {
		t.Fatalf("list did not show the saved per-group retry time: %s", listText)
	}
	metadata, err := os.ReadFile(filepath.Join(queue, chatwatch.DirName, "watches.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"Fake provider reply", "auth-only body", "must not arrive after removal"} {
		if strings.Contains(string(metadata), text) {
			t.Fatalf("durable watch state contains reply text %q", text)
		}
	}
	waitingID := add("--thread", "200.000000", "--since", "200.000000")
	setMode("waiting")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	pending := exec.CommandContext(ctx, chatBin, "tick", "--json")
	pending.Dir = repo
	var pendingOut, pendingErr bytes.Buffer
	pending.Stdout, pending.Stderr = &pendingOut, &pendingErr
	if err := pending.Start(); err != nil {
		t.Fatal(err)
	}
	pendingWaited := false
	t.Cleanup(func() {
		if !pendingWaited {
			_ = os.WriteFile(filepath.Join(bin, "allow-return"), nil, 0o600)
			_ = pending.Process.Kill()
			_ = pending.Wait()
		}
	})
	if err := waitForReaderCalls(bin, 4, 5*time.Second); err != nil {
		_ = pending.Process.Kill()
		_ = pending.Wait()
		t.Fatal(err)
	}
	busyOut, _ := run(chatBin, 0, "tick", "--json")
	if !bytes.Contains(busyOut, []byte(`"busy": true`)) {
		t.Fatalf("overlapping passes both started: %s", busyOut)
	}
	run(chatBin, 0, "remove", "--json", waitingID)
	if err := os.WriteFile(filepath.Join(bin, "allow-return"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err = pending.Wait()
	pendingWaited = true
	if err != nil {
		t.Fatalf("released reader: %v\n%s\n%s", err, pendingOut.String(), pendingErr.String())
	}
	if err := json.Unmarshal(pendingOut.Bytes(), &summary); err != nil || !summary.Active || summary.Notices != 0 {
		t.Fatalf("a removed watch claimed a notice: %s (%v)", pendingOut.Bytes(), err)
	}
	lateMail, _ := run(amqBin, 0, "drain", "--root", queue, "--me", "user", "--include-body", "--json")
	if bytes.Contains(lateMail, []byte("must not arrive after removal")) {
		t.Fatalf("removed watch delivered a pending reply: %s", lateMail)
	}
	run(chatBin, 0, "remove", "--json", watchID)
	stateOut, _ = run(chatBin, 0, "list", "--json")
	state = chatwatch.State{}
	if err := json.Unmarshal(stateOut, &state); err != nil || len(state.Watches) != 0 || len(state.Reads) != 0 {
		t.Fatalf("removal did not clear its watch and retry state: %s (%v)", stateOut, err)
	}
	setMode("ok")
	run(chatBin, 0, "tick", "--json")
	callData, err := os.ReadFile(filepath.Join(bin, "reader_calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(bytes.Split(bytes.TrimSpace(callData), []byte("\n"))) != 4 {
		t.Fatalf("reader ran after removal or during backoff: %s", callData)
	}
	for _, text := range []string{"Fake provider reply", "Alice Example", "must-not-execute"} {
		if strings.Contains(string(callData), text) {
			t.Fatalf("reply data entered reader argv: %s", callData)
		}
	}
	// The documented no-option forms must work, not require --json.
	run(chatBin, 0, "list")
	run(chatBin, 0, "tick")
	// Start one supervised-style foreground process and prove the second
	// process cannot take over its base. Only this test's process is signalled.
	running := exec.Command(chatBin, "run", "--no-self-upgrade")
	running.Dir = repo
	runningOut, err := running.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var runningErr bytes.Buffer
	running.Stderr = &runningErr
	if err := running.Start(); err != nil {
		t.Fatal(err)
	}
	runningDone := make(chan error, 1)
	runningFinished := false
	go func() { runningDone <- running.Wait() }()
	t.Cleanup(func() {
		if !runningFinished {
			_ = running.Process.Kill()
			<-runningDone
		}
	})
	started := make(chan error, 1)
	go func() {
		buf := make([]byte, 256)
		_, err := runningOut.Read(buf)
		started <- err
	}()
	select {
	case err := <-started:
		if err != nil {
			t.Fatalf("foreground start: %v\n%s", err, runningErr.String())
		}
	case <-time.After(5 * time.Second):
		_ = running.Process.Kill()
		<-runningDone
		runningFinished = true
		t.Fatal("foreground companion did not start")
	}
	_, secondErr := run(chatBin, 1, "run", "--no-self-upgrade")
	if !bytes.Contains(secondErr, []byte("already runs")) {
		t.Fatalf("second companion took the same base: %s", secondErr)
	}
	if err := running.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-runningDone:
		runningFinished = true
		if err != nil {
			t.Fatalf("foreground stop: %v\n%s", err, runningErr.String())
		}
	case <-time.After(5 * time.Second):
		_ = running.Process.Kill()
		<-runningDone
		runningFinished = true
		t.Fatal("foreground companion did not stop")
	}
	presence, _ := run(amqBin, 0, "who", "--root", queue, "--strict", "--json")
	if !bytes.Contains(presence, []byte("chat reply watcher stopped")) {
		t.Fatalf("stopped companion did not report idle presence: %s", presence)
	}
	// The ordinary deadline classification stays independent of readiness.
	setMode("hang")
	reader := chatwatch.Reader{Command: []string{readerBin, "--profile", "scratch"}, Timeout: 50 * time.Millisecond}
	start := time.Now()
	_, err = reader.Read(context.Background(), "C123456", "", "0.000000")
	var readErr *chatwatch.ReadError
	if !errors.As(err, &readErr) || readErr.Kind != "read_timeout" || time.Since(start) > 3*time.Second {
		t.Fatalf("reader deadline was not enforced: %v (%s)", err, time.Since(start))
	}
	// A hung reader must not leave a descendant holding the output pipe when
	// cancelled. Wait for the fixture's real stdout readiness record before
	// cancelling; no PID assertion can precede child.Start and WriteFile.
	_ = os.Remove(filepath.Join(bin, "provider_child.pid"))
	ctx, cancelRead := context.WithCancel(context.Background())
	ready := make(chan struct{})
	readerDone := make(chan error, 1)
	go func() {
		reader := chatwatch.Reader{Command: []string{readerBin, "--profile", "scratch"}, Run: func(ctx context.Context, cmd edge.Command) edge.CommandReply {
			var once sync.Once
			cmd.Done = func(stdout []byte) bool {
				if bytes.Contains(stdout, []byte("fake-reader: hung reader ready\n")) {
					once.Do(func() { close(ready) })
				}
				return false
			}
			return command.Run(ctx, cmd)
		}}
		_, err := reader.Read(ctx, "C123456", "", "0.000000")
		readerDone <- err
	}()
	select {
	case <-ready:
	case err := <-readerDone:
		t.Fatalf("reader ended before fixture readiness: %v", err)
	case <-time.After(3 * time.Second):
		cancelRead()
		<-readerDone
		t.Fatal("hung reader did not publish readiness")
	}
	pidData, err := os.ReadFile(filepath.Join(bin, "provider_child.pid"))
	if err != nil {
		cancelRead()
		<-readerDone
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(string(pidData))
	if err != nil {
		cancelRead()
		<-readerDone
		t.Fatal(err)
	}
	start = time.Now()
	cancelRead()
	select {
	case err = <-readerDone:
		if !errors.As(err, &readErr) || readErr.Kind != "read_timeout" || time.Since(start) > 3*time.Second {
			t.Fatalf("reader cancellation was not enforced: %v (%s)", err, time.Since(start))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("reader did not return after cancellation")
	}
	deadline := time.Now().Add(2 * time.Second)
	for syscall.Kill(pid, 0) == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if err := syscall.Kill(pid, 0); err == nil {
		t.Fatalf("reader descendant %d survived group cancellation", pid)
	}
}

func waitForReaderCalls(bin string, count int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(filepath.Join(bin, "reader_calls.jsonl"))
		if err == nil && len(bytes.Split(bytes.TrimSpace(data), []byte("\n"))) >= count {
			return nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	return fmt.Errorf("reader did not record %d calls before the deadline", count)
}
