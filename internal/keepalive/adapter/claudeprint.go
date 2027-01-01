package adapter

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/keepalive/registry"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

const (
	claudePrintName                = "claude-print"
	claudePrintTargetSessionPrefix = "claude-print:session:"
	// The child passes no permission-mode flag, so the turn uses the mode that
	// Claude Code resolves from its settings. A mode chosen by flag when the
	// interactive session started is not carried over. In default mode, a call
	// that needs approval is denied headless unless this rule or the user's own
	// allow rules cover it. In dontAsk mode, Claude Code 2.1.246 denied Bash even
	// with --allowedTools.
	claudePrintAllowedTools = "Bash(amq *)"
	claudePrintAckWait      = 60 * time.Second
	claudePrintJSONLCwdTail = 1 << 20
)

// ClaudeRateLimitRecorder receives the probed home and transcript separately
// from the stream. The event itself cannot establish the session's identity.
type ClaudeRateLimitRecorder func(home, transcript string, events iter.Seq2[time.Time, []byte]) error

// ClaudePrint is the honest submitted seat into an existing Claude Code
// session. It spawns `claude -p --resume <uuid>` with stream-json replay ack,
// never raises a GUI (ActivationNone), and never claims the turn finished —
// the first matching isReplay user event is submitted.
//
// Claude CLI does not enforce a one-owner mutex (a second -p --resume appends
// to the same jsonl). AMQ takes flock on inject.lock before the owner scan.
// Probe refuses unreadable/malformed/non-positive/pid-mismatched owner files, or a matching
// uuid whose filename pid is alive. Stale pid files are ignored, never deleted.
type ClaudePrint struct {
	Runner   CommandRunner
	LookPath func(string) (string, error)
	Spawner  processSpawner
	// Lock takes an exclusive non-blocking lock on path. Tests swap in an
	// in-process locker because flock/fcntl are per-process. Production is
	// flock LOCK_EX|LOCK_NB.
	Lock func(path string) (unlock func(), err error)
	// ConfigDir is CLAUDE_CONFIG_DIR (default ~/.claude). Ambient, not part of
	// injector identity (docs/wake-operations.md#injector-identity).
	ConfigDir string
	StateDir  string
	AckWait   time.Duration
	Now       func() time.Time
	// Recording is best-effort and never changes submission or turn handling.
	RecordRateLimitEvent ClaudeRateLimitRecorder
}

func (ClaudePrint) Name() string { return claudePrintName }

// ReportsProviderAcceptance marks Claude Print as an application-level
// acceptance reporter. Inject waits for the matching isReplay user event in
// the Claude stream before returning nil.
func (ClaudePrint) ReportsProviderAcceptance() {}

func (ClaudePrint) Capability() Capability {
	return Capability{
		Activation:    ActivationNone,
		Delivery:      DeliverySubmitted,
		Session:       SessionExistingExact,
		RequiresHuman: false,
	}
}

func (c ClaudePrint) CapabilityForTarget(target string) (Capability, error) {
	if _, err := parseClaudePrintSessionUUID(target); err != nil {
		return Capability{}, err
	}
	return c.Capability(), nil
}

func (ClaudePrint) NormalizeTarget(target string) (string, error) {
	id, err := parseClaudePrintSessionUUID(target)
	if err != nil {
		return "", err
	}
	return claudePrintTargetSessionPrefix + id, nil
}

func (c ClaudePrint) Probe(ctx context.Context, target string) error {
	_, _, _, _, err := c.probe(ctx, target)
	return err
}

func (c ClaudePrint) Inject(ctx context.Context, target string, payload string) error {
	uuid, err := parseClaudePrintSessionUUID(target)
	if err != nil {
		return fmt.Errorf("inject Claude print: %w", err)
	}
	unlock, err := c.lockInject(uuid)
	if err != nil {
		return err
	}
	defer unlock()
	transcript, claudePath, cwd, configDir, err := c.probe(ctx, target)
	if err != nil {
		return fmt.Errorf("inject Claude print: %w", err)
	}
	logPath, err := c.prepareStreamLog(uuid, configDir, transcript)
	if err != nil {
		return fmt.Errorf("inject Claude print: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		return fmt.Errorf("inject Claude print: create log dir: %w", err)
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("inject Claude print: open log: %w", err)
	}
	if err := logFile.Close(); err != nil {
		return fmt.Errorf("inject Claude print: close log: %w", err)
	}
	stdin, err := encodeClaudePrintUserMessage(payload)
	if err != nil {
		return fmt.Errorf("inject Claude print: encode payload: %w", err)
	}
	spec := processSpec{
		Path:    claudePath,
		Args:    claudePrintArgv(uuid),
		Dir:     cwd,
		Stdin:   stdin,
		LogPath: logPath,
	}
	proc, err := c.spawner().Start(ctx, spec)
	if err != nil {
		return fmt.Errorf("inject Claude print: spawn: %w", err)
	}
	wait := c.ackWait()
	deadline := time.Now().Add(wait)
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	waitCh := make(chan error, 1)
	processDone := make(chan struct{})
	go func() {
		waitCh <- proc.Wait()
		close(processDone)
	}()
	go c.followRateLimitEvents(logPath, configDir, transcript, processDone)
	var waitErr error
	exited := false
	for {
		matched, parseErr := claudePrintAckSeen(logPath, payload)
		if parseErr != nil {
			_ = proc.KillGroup()
			return fmt.Errorf("inject Claude print: read ack log: %w", parseErr)
		}
		if matched {
			// Submitted: leave the child running; the turn is its concern.
			return nil
		}
		if !exited {
			select {
			case waitErr = <-waitCh:
				exited = true
			default:
			}
		}
		if exited {
			tail := lastLogLines(logPath, 20)
			return fmt.Errorf("inject Claude print: child exited before ack: %v: %s", waitErr, tail)
		}
		if time.Now().After(deadline) {
			return abortAfterKill(proc, logPath, payload, "ack timeout")
		}
		select {
		case <-ctx.Done():
			err := abortAfterKill(proc, logPath, payload, "context canceled")
			if errors.Is(err, ErrInjectUncertain) {
				return err
			}
			return fmt.Errorf("inject Claude print: %w", ctx.Err())
		case waitErr = <-waitCh:
			exited = true
		case <-ticker.C:
		}
	}
}

func claudePrintArgv(uuid string) []string {
	return []string{
		"-p",
		"--verbose",
		"--output-format", "stream-json",
		"--input-format", "stream-json",
		"--replay-user-messages",
		"--resume", uuid,
		"--allowedTools", claudePrintAllowedTools,
	}
}

func encodeClaudePrintUserMessage(payload string) ([]byte, error) {
	msg := map[string]any{
		"type": "user",
		"message": map[string]any{
			"role": "user",
			"content": []map[string]string{
				{"type": "text", "text": payload},
			},
		},
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(msg); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (c ClaudePrint) probe(ctx context.Context, target string) (transcript, claudePath, cwd, configDir string, err error) {
	normalized, err := c.NormalizeTarget(target)
	if err != nil {
		return "", "", "", "", err
	}
	claudePath, err = c.pinExecutable(ctx)
	if err != nil {
		return "", "", "", "", err
	}
	uuid, err := parseClaudePrintSessionUUID(normalized)
	if err != nil {
		return "", "", "", "", err
	}
	configDir, err = c.configDir()
	if err != nil {
		return "", "", "", "", err
	}
	transcript, err = findClaudePrintJSONL(configDir, uuid)
	if err != nil {
		return "", "", "", "", err
	}
	cwd, err = lastJSONLCwd(transcript)
	if err != nil {
		return "", "", "", "", err
	}
	if st, statErr := os.Stat(cwd); statErr != nil || !st.IsDir() {
		return "", "", "", "", fmt.Errorf("session %s recorded cwd %s is gone; resume that session from a live checkout or pick another uuid", uuid, cwd)
	}
	if err := c.refuseLiveOwner(configDir, uuid); err != nil {
		return "", "", "", "", err
	}
	return transcript, claudePath, cwd, configDir, nil
}

func (c ClaudePrint) pinExecutable(ctx context.Context) (string, error) {
	return pinExecutable(ctx, c.LookPath, c.runner(), providerExecutable{
		provider:  launch.ClaudeProvider,
		helpArgs:  []string{"--help"},
		helpFlags: []string{"--resume", "--output-format", "--replay-user-messages"},
		lacks:     "print/resume stream-json",
		hint:      "put claude on PATH",
	})
}

func (c ClaudePrint) configDir() (string, error) {
	if strings.TrimSpace(c.ConfigDir) != "" {
		return c.ConfigDir, nil
	}
	dir, err := harness.UserClaudeConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve CLAUDE_CONFIG_DIR: %w", err)
	}
	return dir, nil
}

// claudePrintKeepLogs is how many stream logs of earlier injects stay in a
// session directory; older ones are removed before a new inject starts.
const claudePrintKeepLogs = 8

func (c ClaudePrint) stateDir() (string, error) {
	if strings.TrimSpace(c.StateDir) != "" {
		return c.StateDir, nil
	}
	home, err := registry.DefaultHome()
	if err != nil {
		return "", fmt.Errorf("resolve keepalive state dir: %w", err)
	}
	return home, nil
}

// prepareStreamLog runs under the session's inject lock. ReadDir sorts
// names by their UTC start time. Even an unusable newest log rules out
// looking farther back for a reading.
func (c ClaudePrint) prepareStreamLog(uuid, home, transcript string) (string, error) {
	root, err := c.stateDir()
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()
	if c.Now != nil {
		now = c.Now().UTC()
	}
	dir := filepath.Join(root, "claude-print", uuid)
	const extension = ".stream.jsonl"
	const layout = "20060102T150405.000000000Z"
	suffix := extension
	var since time.Time
	if c.RecordRateLimitEvent != nil {
		binding, first := claudePrintQuotaBinding(home, transcript, uuid, now)
		if binding != "" {
			since = first
			suffix = "." + binding + extension
		}
	}
	logPath := filepath.Join(dir, now.Format(layout)+suffix)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return logPath, nil
	}
	var newest string
	var logs []string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), extension) {
			newest = entry.Name()
			if entry.Type().IsRegular() {
				logs = append(logs, newest)
			}
		}
	}
	if stamp, ok := strings.CutSuffix(newest, suffix); ok && !since.IsZero() {
		if start, err := time.Parse(layout, stamp); err == nil && !start.Before(since) && start.Before(now) {
			c.recoverClaudeQuota(filepath.Join(dir, newest), home, transcript, uuid, since, start, now)
		}
	}
	for len(logs) >= claudePrintKeepLogs {
		_ = os.Remove(filepath.Join(dir, logs[0]))
		logs = logs[1:]
	}
	return logPath, nil
}

func (c ClaudePrint) ackWait() time.Duration {
	if c.AckWait > 0 {
		return c.AckWait
	}
	return claudePrintAckWait
}

func (c ClaudePrint) runner() CommandRunner {
	if c.Runner != nil {
		return c.Runner
	}
	return ExecRunner{}
}

func (c ClaudePrint) spawner() processSpawner {
	if c.Spawner != nil {
		return c.Spawner
	}
	return platformProcessSpawner{}
}

func (c ClaudePrint) lockInject(uuid string) (func(), error) {
	root, err := c.stateDir()
	if err != nil {
		return nil, fmt.Errorf("inject Claude print: %w", err)
	}
	path := filepath.Join(root, "claude-print", uuid, "inject.lock")
	locker := c.Lock
	if locker == nil {
		locker = tryFlockExclusive
	}
	unlock, err := locker(path)
	if err != nil {
		if errors.Is(err, errInjectBusy) {
			return nil, fmt.Errorf("%w: another claude-print inject for session %s is in progress; retry after it acks", ErrTargetDegraded, uuid)
		}
		return nil, fmt.Errorf("inject Claude print: lock %s: %w", path, err)
	}
	return unlock, nil
}

var errInjectBusy = errors.New("inject lock busy")

func tryFlockExclusive(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	release, ok, err := lock.TryExclusive(path)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errInjectBusy
	}
	return release, nil
}

func abortAfterKill(proc startedProcess, logPath, payload, why string) error {
	_ = proc.KillGroup()
	matched, err := claudePrintAckSeen(logPath, payload)
	if err != nil {
		return fmt.Errorf("inject Claude print: read ack log: %w", err)
	}
	if matched {
		return fmt.Errorf("%w: inject Claude print: %s after the payload was accepted", ErrInjectUncertain, why)
	}
	tail := lastLogLines(logPath, 20)
	return fmt.Errorf("inject Claude print: %s: %s", why, tail)
}

func (c ClaudePrint) refuseLiveOwner(configDir, uuid string) error {
	dir := filepath.Join(configDir, "sessions")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read Claude sessions index: %w", err)
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || (!isPIDJSON(name) && !isSignedPIDJSON(name)) {
			continue
		}
		raw, readErr := os.ReadFile(filepath.Join(dir, name))
		filePath := filepath.Join(dir, name)
		if readErr != nil {
			return fmt.Errorf("%w: inspect or remove %s if the process is gone (%v)", ErrTargetDegraded, filePath, readErr)
		}
		var rec claudeSessionOwner
		if json.Unmarshal(raw, &rec) != nil {
			return fmt.Errorf("%w: inspect or remove %s if the process is gone (malformed owner record)", ErrTargetDegraded, filePath)
		}
		if rec.SessionID != uuid {
			continue
		}
		filePID, convErr := strconv.Atoi(strings.TrimSuffix(name, ".json"))
		if convErr != nil || !isPIDJSON(name) || rec.PID <= 0 || filePID <= 0 || rec.PID != filePID {
			return fmt.Errorf("%w: inspect or remove %s if the process is gone (pid field %d does not match filename)", ErrTargetDegraded, filePath, rec.PID)
		}
		alive, aliveErr := pidAlive(filePID)
		if aliveErr != nil {
			return fmt.Errorf("inspect live owner pid %d: %w", filePID, aliveErr)
		}
		if !alive {
			continue
		}
		kind := strings.TrimSpace(rec.Kind)
		if kind == "" {
			kind = "unknown"
		}
		ep := strings.TrimSpace(rec.Entrypoint)
		if ep == "" {
			ep = "unknown"
		}
		return fmt.Errorf("%w: session %s has a live owner pid %d (%s/%s); use the TTY seat for a live terminal, or wait for the turn to finish", ErrTargetDegraded, uuid, filePID, kind, ep)
	}
	return nil
}

func isPIDJSON(name string) bool {
	base, ok := strings.CutSuffix(name, ".json")
	if !ok || base == "" {
		return false
	}
	for i := 0; i < len(base); i++ {
		if base[i] < '0' || base[i] > '9' {
			return false
		}
	}
	return true
}

func isSignedPIDJSON(name string) bool {
	base, ok := strings.CutSuffix(name, ".json")
	if !ok || len(base) < 2 {
		return false
	}
	if base[0] != '-' && base[0] != '+' {
		return false
	}
	for i := 1; i < len(base); i++ {
		if base[i] < '0' || base[i] > '9' {
			return false
		}
	}
	return true
}

type claudeSessionOwner struct {
	PID        int    `json:"pid"`
	SessionID  string `json:"sessionId"`
	Kind       string `json:"kind"`
	Entrypoint string `json:"entrypoint"`
}

func findClaudePrintJSONL(configDir, uuid string) (string, error) {
	// Scan projects/*/<uuid>.jsonl rather than decoding the escaped directory
	// name: slash-to-dash escaping is lossy (cannot round-trip).
	matches, err := filepath.Glob(filepath.Join(configDir, "projects", "*", uuid+".jsonl"))
	if err != nil {
		return "", err
	}
	if len(matches) == 0 {
		return "", fmt.Errorf("%w: no Claude session jsonl for %s under %s", ErrTargetNotFound, uuid, configDir)
	}
	if len(matches) != 1 {
		return "", fmt.Errorf("%w: want exactly one session jsonl for %s under %s, found %d", ErrTargetNotFound, uuid, configDir, len(matches))
	}
	return matches[0], nil
}

func lastJSONLCwd(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if info.Size() > claudePrintJSONLCwdTail {
		if _, err := f.Seek(-claudePrintJSONLCwdTail, io.SeekEnd); err != nil {
			return "", err
		}
		cwd, err := scanJSONLCwd(f, true)
		if err != nil {
			return "", err
		}
		if cwd != "" {
			return cwd, nil
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return "", err
		}
	}
	cwd, err := scanJSONLCwd(f, false)
	if err != nil {
		return "", err
	}
	if cwd == "" {
		return "", fmt.Errorf("session jsonl %s has no cwd field", path)
	}
	return cwd, nil
}

func scanJSONLCwd(r io.Reader, dropPartialFirstLine bool) (string, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	skip := dropPartialFirstLine
	var cwd string
	for scanner.Scan() {
		if skip {
			skip = false
			continue
		}
		var rec struct {
			Cwd string `json:"cwd"`
		}
		if json.Unmarshal(scanner.Bytes(), &rec) != nil {
			continue
		}
		if rec.Cwd != "" {
			cwd = rec.Cwd
		}
	}
	return cwd, scanner.Err()
}

func (c ClaudePrint) followRateLimitEvents(logPath, configDir, transcript string, done <-chan struct{}) {
	if c.RecordRateLimitEvent == nil {
		return
	}
	f, err := os.Open(logPath)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	reader := bufio.NewReader(f)
	var pending []byte
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		if readClaudeRateLimitEvents(reader, &pending, false, configDir, transcript, c.RecordRateLimitEvent) != nil {
			return
		}
		select {
		case <-done:
			// Wait has finished, so the child's last writes are visible.
			_ = readClaudeRateLimitEvents(reader, &pending, true, configDir, transcript, c.RecordRateLimitEvent)
			return
		case <-ticker.C:
		}
	}
}

func readClaudeRateLimitEvents(reader *bufio.Reader, pending *[]byte, final bool, configDir, transcript string, record ClaudeRateLimitRecorder) error {
	for {
		chunk, err := reader.ReadBytes('\n')
		*pending = append(*pending, chunk...)
		if err == nil {
			recordClaudeRateLimitEventLine(*pending, configDir, transcript, record)
			*pending = (*pending)[:0]
			continue
		}
		if errors.Is(err, io.EOF) {
			if final && len(*pending) > 0 {
				recordClaudeRateLimitEventLine(*pending, configDir, transcript, record)
				*pending = nil
			}
			return nil
		}
		return err
	}
}

func recordClaudeRateLimitEventLine(line []byte, configDir, transcript string, record ClaudeRateLimitRecorder) {
	line = bytes.TrimSpace(line)
	var event struct {
		Type string `json:"type"`
	}
	if len(line) == 0 || json.Unmarshal(line, &event) != nil || event.Type != "rate_limit_event" {
		return
	}
	if record != nil {
		_ = record(configDir, transcript, func(yield func(time.Time, []byte) bool) {
			yield(time.Now(), bytes.Clone(line))
		})
	}
}

func claudePrintAckSeen(logPath, payload string) (bool, error) {
	// Submitted = the post-init isReplay echo of THIS child's stdin line.
	// Verified live on Claude Code 2.1.246: resume a session whose jsonl
	// already contained text T, then stdin the same T with
	// --replay-user-messages. stdout had exactly one isReplay user event (the
	// stdin line), not a replay of the historical turn. Post-init payload
	// match is enough; we do not snapshot jsonl uuids.
	f, err := os.Open(logPath)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	defer func() { _ = f.Close() }()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	seenInit := false
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var ev claudeStreamEvent
		if json.Unmarshal(line, &ev) != nil {
			continue
		}
		if ev.Type == "system" && ev.Subtype == "init" {
			seenInit = true
			continue
		}
		if !seenInit {
			continue
		}
		if ev.Type != "user" || !ev.IsReplay {
			continue
		}
		if claudeStreamUserText(ev) == payload {
			return true, nil
		}
	}
	return false, scanner.Err()
}

type claudeStreamEvent struct {
	Type     string          `json:"type"`
	Subtype  string          `json:"subtype"`
	IsReplay bool            `json:"isReplay"`
	Message  json.RawMessage `json:"message"`
}

func claudeStreamUserText(ev claudeStreamEvent) string {
	var msg struct {
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(ev.Message, &msg) != nil {
		return ""
	}
	var asString string
	if json.Unmarshal(msg.Content, &asString) == nil {
		return asString
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(msg.Content, &blocks) != nil {
		return ""
	}
	for _, b := range blocks {
		if b.Type == "text" {
			return b.Text
		}
	}
	return ""
}

func lastLogLines(path string, n int) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	lines := bytes.Split(bytes.TrimRight(raw, "\n"), []byte("\n"))
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return string(bytes.Join(lines, []byte("\n")))
}

func parseClaudePrintSessionUUID(target string) (string, error) {
	return parseTargetUUID(target, claudePrintTargetSessionPrefix, "Claude print", "session", claudePrintTargetSessionPrefix+"<uuid>")
}

type processSpec struct {
	Path    string
	Args    []string
	Dir     string
	Stdin   []byte
	LogPath string
}

type startedProcess interface {
	PID() int
	Wait() error
	KillGroup() error
}

type processSpawner interface {
	Start(ctx context.Context, spec processSpec) (startedProcess, error)
}
