//go:build darwin || linux

package cli

// Purpose: guards the co-op waiter, the doorbell of a session no wake
// rings. The decision test breaks if held or already announced mail rings,
// or if due mail does not. The ring test breaks if new mail does not ring
// with the fixed doorbell and the ring code, if the ring is not recorded,
// or if a later waiter rings again for the same mail. The presence test
// breaks if an agent whose waiter runs reads as stale to its peers, as a
// joined desktop-app session did, or if looking creates the waiter's lock;
// pre-merge review added that a lock path that is a link is not followed.
// The last two tests come from a measurement of the hooks' cost: a waiter
// read the header of every unread message again at each poll, for as long
// as the mail stayed unread, and a waiter whose Claude Code process was
// killed kept running, because the shell of its hook survives that process.
// The Codex test breaks if a joined Codex chat's waiter does not queue the
// fixed doorbell to its thread for due mail, or if a thread with no binding
// starts a waiter or rings.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

type coopWaitFileTime struct {
	os.FileInfo
	at time.Time
}

func (f coopWaitFileTime) ModTime() time.Time { return f.at }

func TestCoopWaitRingsOnlyForDueMailNoHookAnnounced(t *testing.T) {
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	arrived := coopWaitFileTime{at: now.Add(-time.Minute)}
	policy := wakeHoldPolicy{normal: 5 * time.Minute, low: 30 * time.Minute}
	pending := []coopStopMessage{
		{ID: "urgent", Priority: format.PriorityUrgent, File: arrived},
		{ID: "normal", Priority: format.PriorityNormal, File: arrived},
		{ID: "low", Priority: format.PriorityLow, File: arrived},
		{ID: "passive", Priority: format.PriorityLow, File: arrived, Passive: true},
		{ID: "reported", Priority: format.PriorityUrgent, File: arrived},
	}

	announced := map[string]time.Time{"reported": now}
	due, next, urgent := decideCoopWait(pending, announced, policy, now)
	if !urgent || !slices.Equal(due, []string{"urgent"}) || !next.Equal(now.Add(4*time.Minute)) {
		t.Fatalf("due = %v next = %v, want urgent now and normal in 4m", due, next)
	}
	due, next, _ = decideCoopWait(pending, announced, wakeHoldPolicy{}, now)
	if !slices.Equal(due, []string{"low", "normal", "urgent"}) || !next.IsZero() {
		t.Fatalf("without holds: due = %v next = %v, want all three and nothing held", due, next)
	}
}

func TestCoopWaitRingsOnceForNewMail(t *testing.T) {
	clearSendMailboxTestEnv(t)
	root := filepath.Join(t.TempDir(), "queue")
	if err := runInit([]string{"--root", root, "--agents", "claude,codex"}); err != nil {
		t.Fatal(err)
	}
	root = canonicalWakeRoot(root)
	const claudeSession = "7c29e148-77eb-47c0-8984-10c13b4700b1"
	// wait runs one waiter for at most limit. A waiter scans at once and
	// rings one debounce later, so a short limit shows that it does not ring.
	wait := func(limit time.Duration) error {
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		return waitCoopMail(ctx, root, "claude", claudeWaiter(claudeSession, os.Getppid(), launch.HolderIdentity{}))
	}
	quiet := 2 * defaultWakeDebounce
	if err := wait(quiet); err != nil {
		t.Fatalf("empty inbox: %v, want no ring", err)
	}
	if _, err := captureStdout(t, func() error {
		return runSend([]string{"--root", root, "--me", "codex", "--to", "claude", "--body", "hi"})
	}); err != nil {
		t.Fatal(err)
	}

	// Under a live wake, only the generation's published channel permits
	// the waiter to ring for this message.
	process := inspectWakeProcess(os.Getpid())
	process.Executable = "/opt/amq"
	process.Args = []string{"amq", "wake"}
	stubInspectWakeProcess(t, func(int) wakeProcessInfo { return process })
	stopWake, err := acquireWakeLockWithOptions(root, "claude", wakeLockAcquireOptions{wakeMode: wakeInjectModeRaw})
	if err != nil {
		t.Fatal(err)
	}
	defer stopWake()
	dir, err := openExistingWakeAgentDir(root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	inspection := inspectWakeLock(root, "claude")
	publish := func(channel wakeChannel) {
		t.Helper()
		if err := recordWakeSettingsApplied(dir, inspection, wakeSettingsAppliedStatus{doorbell: channel}, wakeSettingsGuardTimeout); err != nil {
			t.Fatal(err)
		}
	}
	publish(wakeChannelTyped)
	if err := wait(quiet); err != nil {
		t.Fatalf("typed wake: %v, want silence", err)
	}
	publish(wakeChannelHook)
	err = wait(4 * time.Second)
	if !errors.Is(err, errCoopWaitRing) || GetExitCode(err) != harness.ClaudeRewakeRingExit || err.Error() != harness.Doorbell {
		t.Fatalf("new mail: %v (exit %d), want the doorbell with the ring code", err, GetExitCode(err))
	}
	agentDir := filepath.Join(root, "agents", "claude")
	statePath := filepath.Join(agentDir, coopWaitStateFile)
	rang := coopAnnounced(agentDir, claudeSession, false).rang
	if len(rang.RangIDs) != 1 {
		t.Fatalf("rang ids = %v, want the one message", rang.RangIDs)
	}
	// A ring is what one session heard: another session that takes the
	// handle must not inherit it.
	if other := coopAnnounced(agentDir, "0c29e148-77eb-47c0-8984-10c13b4700b2", false).rang; len(other.RangIDs) != 0 {
		t.Fatalf("another session reads rang ids %v, want none", other.RangIDs)
	}
	if err := wait(quiet); err != nil {
		t.Fatalf("same mail again: %v, want no second ring", err)
	}

	// Commit 90080c7e: a rang record over 64 KiB read as empty, so the
	// waiter rang the whole backlog again at each turn end.
	large := coopWaitState{Schema: 1, ClaudeSession: claudeSession, RangIDs: slices.Clone(rang.RangIDs)}
	for i := 0; i < 4000; i++ {
		large.RangIDs = append(large.RangIDs, fmt.Sprintf("2026-11-23T00-00-00.%06dZ_pid1_backlog", i))
	}
	if err := writeCoopHookState(statePath, large); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(statePath); err != nil || info.Size() <= 64*1024 {
		t.Fatalf("rang record = %v, %v; want one over 64 KiB", info, err)
	}
	if err := wait(quiet); err != nil {
		t.Fatalf("a rang record over 64 KiB that names the mail: %v, want no ring", err)
	}

	// Review finding H7: a ring the waiter undoes (its queue failed) left a
	// fresh rang record, which the wake read as a recent ring and so held
	// its typed doorbell for the whole grace.
	aged := time.Now().Add(-2 * hookRingGrace)
	if err := os.Chtimes(statePath, aged, aged); err != nil {
		t.Fatal(err)
	}
	if _, err := captureStdout(t, func() error {
		return runSend([]string{"--root", root, "--me", "codex", "--to", "claude", "--body", "again"})
	}); err != nil {
		t.Fatal(err)
	}
	undone := claudeWaiter(claudeSession, os.Getppid(), launch.HolderIdentity{})
	undone.ring = func(func() error) (bool, error) { return true, nil }
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	if err := waitCoopMail(ctx, root, "claude", undone); err != nil {
		t.Fatalf("undone ring: %v", err)
	}
	pending, err := coopStopPending(root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, msg := range pending {
		ids = append(ids, msg.ID)
	}
	yield := &wakeConfig{root: root, me: "claude", publishedChannel: wakeChannelHook}
	if wait, held := yield.hookYield(time.Now(), ids); held {
		t.Fatalf("the wake yields %s after an undone ring, want it to type", wait)
	}

	// Review finding H12: no test covered the lock mode that H1 passes to
	// publishedWakeChannel. A notify-only wake with no applied record types
	// nothing, so its waiter is the seat's ringer and must ring.
	if err := fsq.EnsureAgentDirs(root, "notifyring"); err != nil {
		t.Fatal(err)
	}
	stopNotify, err := acquireWakeLockWithOptions(root, "notifyring", wakeLockAcquireOptions{wakeMode: wakeInjectModeNone})
	if err != nil {
		t.Fatal(err)
	}
	defer stopNotify()
	if _, err := captureStdout(t, func() error {
		return runSend([]string{"--root", root, "--me", "codex", "--to", "notifyring", "--body", "notify-only"})
	}); err != nil {
		t.Fatal(err)
	}
	notifyCtx, notifyCancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer notifyCancel()
	if err := waitCoopMail(notifyCtx, root, "notifyring", claudeWaiter(claudeSession, os.Getppid(), launch.HolderIdentity{})); !errors.Is(err, errCoopWaitRing) {
		t.Fatalf("notify-only wake with no record: %v, want the doorbell", err)
	}

	// Review finding H10: under a live wake whose record has no doorbell
	// value (an older wake image), the hooks took attended only from that
	// record, so a seat whose settings file says attended was rung.
	if err := fsq.EnsureAgentDirs(root, "olderwake"); err != nil {
		t.Fatal(err)
	}
	stopOlder, err := acquireWakeLockWithOptions(root, "olderwake", wakeLockAcquireOptions{wakeMode: wakeInjectModeRaw})
	if err != nil {
		t.Fatal(err)
	}
	defer stopOlder()
	if err := os.WriteFile(filepath.Join(fsq.AgentBase(root, "olderwake"), wakeSettingsFileName), []byte(`{"schema":1,"settings":{"attended":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readSeatDoorbell(root, "olderwake").ringer; got != doorbellNone {
		t.Fatalf("live wake with no record, attended in the settings file: doorbell = %v, want none", got)
	}

	// Review finding H3: the Stop guard keeps the baseline cut of #1152 under
	// every live wake that is not attended, whatever channel it published:
	// mail after the baseline does not block the stop.
	for _, seat := range []struct {
		me, mode string
		channel  wakeChannel
	}{
		{"hookseat", wakeInjectModeRaw, wakeChannelHook},
		{"notifyseat", wakeInjectModeNone, ""},
	} {
		if err := fsq.EnsureAgentDirs(root, seat.me); err != nil {
			t.Fatal(err)
		}
		stop, err := acquireWakeLockWithOptions(root, seat.me, wakeLockAcquireOptions{wakeMode: seat.mode})
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		live := inspectWakeLock(root, seat.me)
		if err := writeWakePreparedFile(root, seat.me, live); err != nil {
			t.Fatal(err)
		}
		// A message's created time has whole seconds: the baseline is set a
		// minute back so the next mail is plainly after it.
		started := time.Now().Add(-time.Minute)
		if err := os.Chtimes(wakePreparedPath(root, seat.me), started, started); err != nil {
			t.Fatal(err)
		}
		if seat.channel != "" {
			seatDir, err := openExistingWakeAgentDir(root, seat.me)
			if err != nil {
				t.Fatal(err)
			}
			err = recordWakeSettingsApplied(seatDir, live, wakeSettingsAppliedStatus{doorbell: seat.channel}, wakeSettingsGuardTimeout)
			_ = seatDir.Close()
			if err != nil {
				t.Fatal(err)
			}
		}
		if _, err := captureStdout(t, func() error {
			return runSend([]string{"--root", root, "--me", "codex", "--to", seat.me, "--body", "after the baseline"})
		}); err != nil {
			t.Fatal(err)
		}
		t.Setenv(envRoot, root)
		t.Setenv(envMe, seat.me)
		var out bytes.Buffer
		if err := writeCoopStop(strings.NewReader(`{"stop_hook_active":false}`), &out); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), `"decision"`) {
			t.Fatalf("%s: stop = %q, want no block for mail after the baseline", seat.me, out.String())
		}
	}
}

// Review of 912dcf71: a waiter slept its whole debounce (4 s by setting)
// before it looked at the owner file, so a newer waiter got the lock only
// after that, and a wake that scanned in between typed for mail the newer
// waiter then rang.
func TestCoopWaitLeavesItsDebounceForANewerWaiter(t *testing.T) {
	clearSendMailboxTestEnv(t)
	root := filepath.Join(t.TempDir(), "queue")
	if err := runInit([]string{"--root", root, "--agents", "claude,codex"}); err != nil {
		t.Fatal(err)
	}
	root = canonicalWakeRoot(root)
	if _, err := captureStdout(t, func() error {
		return runWakeConfig([]string{"--root", root, "--me", "claude", "--debounce", "4s"})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := captureStdout(t, func() error {
		return runSend([]string{"--root", root, "--me", "codex", "--to", "claude", "--body", "hi"})
	}); err != nil {
		t.Fatal(err)
	}
	older := claudeWaiter("7c29e148-77eb-47c0-8984-10c13b4700b1", os.Getppid(), launch.HolderIdentity{})
	rang := false
	older.ring = func(func() error) (bool, error) { rang = true; return false, errCoopWaitRing }
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	done := make(chan error, 1)
	started := time.Now()
	go func() { done <- waitCoopMail(ctx, root, "claude", older) }()
	time.Sleep(300 * time.Millisecond)
	if err := writeCoopHookState(filepath.Join(fsq.AgentBase(root, "claude"), coopWaitOwnerFile), "newer-waiter"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil || rang {
		t.Fatalf("older waiter: %v (rang %t), want it to leave with no ring", err, rang)
	}
	if took := time.Since(started); took > 300*time.Millisecond+2*coopWaitPoll {
		t.Fatalf("older waiter left after %v, want within two polls of the newer waiter", took)
	}
}

func TestAnAgentWhoseWaiterRunsIsActive(t *testing.T) {
	clearSendMailboxTestEnv(t)
	root := filepath.Join(t.TempDir(), "queue")
	if err := runInit([]string{"--root", root, "--agents", "claude,codex"}); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(fsq.AgentBase(root, "claude"), coopWaitLockFile)
	if got := resolvePresenceSource(root, "claude", false); got != "" {
		t.Fatalf("an agent no waiter ran for has presence source %q, want none", got)
	}
	if _, err := os.Lstat(lockPath); !os.IsNotExist(err) {
		t.Fatalf("looking at presence created the waiter lock: %v", err)
	}
	release, ok, err := lock.TryExclusive(lockPath)
	if err != nil || !ok {
		t.Fatalf("take the waiter lock: ok=%v err=%v", ok, err)
	}
	if got := resolvePresenceSource(root, "claude", false); got != presenceSourceHookLive {
		t.Fatalf("an agent whose waiter runs has presence source %q, want %q", got, presenceSourceHookLive)
	}
	release()
	if got := resolvePresenceSource(root, "claude", false); got != "" {
		t.Fatalf("an agent whose waiter ended has presence source %q, want none", got)
	}

	// A lock path that is a link names a file outside the root. Looking
	// must not create or lock it.
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, lockPath); err != nil {
		t.Fatal(err)
	}
	if got := resolvePresenceSource(root, "claude", false); got != "" {
		t.Fatalf("a lock path that is a link gives presence source %q, want none", got)
	}
	if _, err := os.Lstat(outside); !os.IsNotExist(err) {
		t.Fatalf("looking at presence created the link's target: %v", err)
	}
}

func TestCoopInboxReadsEachUnreadMessageOnce(t *testing.T) {
	clearSendMailboxTestEnv(t)
	root := filepath.Join(t.TempDir(), "queue")
	if err := runInit([]string{"--root", root, "--agents", "claude,codex"}); err != nil {
		t.Fatal(err)
	}
	if _, err := captureStdout(t, func() error {
		return runSend([]string{"--root", root, "--me", "codex", "--to", "claude", "--body", "hi"})
	}); err != nil {
		t.Fatal(err)
	}
	var inbox coopInbox
	first, err := inbox.pending(root, "claude")
	if err != nil || len(first) != 1 {
		t.Fatalf("pending = %v %v, want the one message", first, err)
	}
	files, err := filepath.Glob(filepath.Join(fsq.AgentInboxNew(root, "claude"), "*.md"))
	if err != nil || len(files) != 1 {
		t.Fatalf("inbox files = %v %v", files, err)
	}
	// A message file never changes, so a second look that read it again
	// would see this as a corrupt file and drop the message.
	if err := os.WriteFile(files[0], []byte("not a message"), 0o600); err != nil {
		t.Fatal(err)
	}
	if again, err := inbox.pending(root, "claude"); err != nil || len(again) != 1 || again[0].ID != first[0].ID {
		t.Fatalf("second look = %v %v, want the same message with no second read", again, err)
	}
	if err := os.Remove(files[0]); err != nil {
		t.Fatal(err)
	}
	if gone, err := inbox.pending(root, "claude"); err != nil || len(gone) != 0 {
		t.Fatalf("after the message left = %v %v, want none", gone, err)
	}

	// A file that cannot be read at one look is read at a later one.
	if _, err := captureStdout(t, func() error {
		return runSend([]string{"--root", root, "--me", "codex", "--to", "claude", "--body", "again"})
	}); err != nil {
		t.Fatal(err)
	}
	files, err = filepath.Glob(filepath.Join(fsq.AgentInboxNew(root, "claude"), "*.md"))
	if err != nil || len(files) != 1 {
		t.Fatalf("inbox files = %v %v", files, err)
	}
	if err := os.Chmod(files[0], 0); err != nil {
		t.Fatal(err)
	}
	if hidden, err := inbox.pending(root, "claude"); err != nil || len(hidden) != 0 {
		t.Fatalf("a file that cannot be read = %v %v, want none", hidden, err)
	}
	if err := os.Chmod(files[0], 0o600); err != nil {
		t.Fatal(err)
	}
	if back, err := inbox.pending(root, "claude"); err != nil || len(back) != 1 {
		t.Fatalf("after the file can be read = %v %v, want the message", back, err)
	}
}

func TestCoopWaitEndsWhenItsClaudeProcessIsGone(t *testing.T) {
	clearSendMailboxTestEnv(t)
	root := filepath.Join(t.TempDir(), "queue")
	if err := runInit([]string{"--root", root, "--agents", "claude,codex"}); err != nil {
		t.Fatal(err)
	}
	root = canonicalWakeRoot(root)
	// A process stands for the session's Claude Code. The waiter is not
	// its child here, as the hook's shell is not after that process dies.
	claude := exec.Command("sleep", "60")
	if err := claude.Start(); err != nil {
		t.Fatal(err)
	}
	identity, err := launch.HolderOf(claude.Process.Pid)
	if err != nil {
		_ = claude.Process.Kill()
		t.Fatal(err)
	}
	_ = claude.Process.Kill()
	_ = claude.Wait()

	const limit = 10 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	start := time.Now()
	if err := waitCoopMail(ctx, root, "claude", claudeWaiter("7c29e148-77eb-47c0-8984-10c13b4700b1", os.Getppid(), identity)); err != nil {
		t.Fatalf("waiter of a dead Claude process: %v, want a quiet end", err)
	}
	if waited := time.Since(start); waited > limit/2 {
		t.Fatalf("the waiter ran %s after its Claude process was gone, want it to end at once", waited)
	}
}

// codexQueueRecorder stands for the codex binary: it answers the queue help
// probe and records every queue call.
type codexQueueRecorder struct{ queued [][]string }

func (r *codexQueueRecorder) Run(_ context.Context, _ string, args ...string) ([]byte, error) {
	if slices.Equal(args, []string{"queue", "--help"}) {
		return []byte("Usage: codex queue --thread <ID> --message <TEXT>"), nil
	}
	r.queued = append(r.queued, args)
	return []byte(fmt.Sprintf("Queued message m1 for thread %s.", args[2])), nil
}

// Review of PR 1585: a Codex started from the shell tool of a joined Claude
// Code session inherits CLAUDE_CODE_SESSION_ID. amq adopted the Claude
// seat before the receiver read its input, so a Codex chat that is not
// joined got the Claude seat's unread line and a joined one got nothing.
func TestCodexHookReceiverIgnoresAnInheritedClaudeSession(t *testing.T) {
	const claudeSession = "7c29e148-77eb-47c0-8984-10c13b4700d1"
	const joined, unbound = "019a1166-dd8e-77c0-bc3b-a4b7e24e91f1", "019a1166-dd8e-77c0-bc3b-a4b7e24e91f2"
	joinCodexThread(t, joined)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	claudeSessionRecord(t, os.Getppid(), claudeSession)
	t.Setenv(envClaudeSession, claudeSession)
	if _, err := captureStdout(t, func() error { return runCoopJoin([]string{"--me", "claude"}) }); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(defaultCoopRoot, defaultSessionName)
	for to, from := range map[string]string{"claude": "codex", "codex": "claude"} {
		if _, err := captureStdout(t, func() error {
			return runSend([]string{"--root", root, "--me", from, "--to", to, "--body", "hi"})
		}); err != nil {
			t.Fatal(err)
		}
	}
	clearIdentity := func() {
		for _, key := range append([]string{"CODEX_THREAD_ID"}, identityEnvKeys...) {
			_ = os.Unsetenv(key)
		}
	}
	prompt := func(sessionID string) string {
		t.Helper()
		clearIdentity()
		defer clearIdentity()
		defer withStdin(t, fmt.Sprintf(`{"session_id":%q,"hook_event_name":"UserPromptSubmit","prompt":"hello"}`, sessionID))()
		out, err := captureStdout(t, func() error {
			return Run([]string{"--no-update-check", "coop", "hook", "codex-prompt"}, "test")
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := prompt(unbound); got != "" {
		t.Fatalf("a Codex chat that is not joined got %q, want nothing", got)
	}
	if got := prompt(joined); !strings.Contains(got, "You have 1 unread AMQ message(s)") {
		t.Fatalf("the joined Codex chat got %q, want its own unread context", got)
	}
}

// joinCodexThread makes a co-op project with the agents claude and codex
// in the working directory and joins thread as codex, the way a chat of the
// Codex desktop app does. It leaves the environment a Codex hook has: no
// CODEX_THREAD_ID and no AMQ identity.
func joinCodexThread(t *testing.T, thread string) {
	t.Helper()
	clearJoinTestEnv(t)
	t.Setenv("HOME", t.TempDir())
	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)
	t.Chdir(t.TempDir())
	if _, err := captureStdout(t, func() error { return runCoopInit([]string{"--agents", "claude,codex", "--no-gitignore"}) }); err != nil {
		t.Fatal(err)
	}
	bindCodexThread(t, codexHome, thread, "codex")
}

// bindCodexThread joins a loaded thread of codexHome as me.
func bindCodexThread(t *testing.T, codexHome, thread, me string) {
	t.Helper()
	holdCodexThread(t, codexHome, thread)
	rollout := filepath.Join(codexHome, "sessions", "2026", "11", "13", "rollout-2026-11-13T10-00-00-"+thread+".jsonl")
	if err := os.MkdirAll(filepath.Dir(rollout), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rollout, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_THREAD_ID", thread)
	if _, err := captureStdout(t, func() error { return runCoopJoin([]string{"--me", me}) }); err != nil {
		t.Fatal(err)
	}
	setOptionalEnv(t, "CODEX_THREAD_ID", "", false)
}

// Review of PR 1585: a Codex started from a Codex shell tool inherits its
// parent's CODEX_THREAD_ID. amq adopted the parent's identity before the
// hook receiver read its input, so a permission dialog of the child marked
// the parent's mailbox.
func TestCodexHookReceiverTakesItsThreadFromTheHookInput(t *testing.T) {
	const parent, child = "019a1166-dd8e-77c0-bc3b-a4b7e24e91f1", "019a1166-dd8e-77c0-bc3b-a4b7e24e91f3"
	joinCodexThread(t, parent)
	bindCodexThread(t, os.Getenv("CODEX_HOME"), child, "claude")
	root := absPath(filepath.Join(defaultCoopRoot, defaultSessionName))
	t.Setenv("CODEX_THREAD_ID", parent)
	t.Cleanup(func() {
		for _, key := range identityEnvKeys {
			_ = os.Unsetenv(key)
		}
	})
	defer withStdin(t, fmt.Sprintf(`{"session_id":%q,"turn_id":"t-1","hook_event_name":"PermissionRequest","tool_name":"Bash","tool_input":{"command":"touch hello.txt"}}`, child))()
	if err := Run([]string{"--no-update-check", "wake", "dialog", "--harness", "codex", "open"}, "test"); err != nil {
		t.Fatal(err)
	}
	held := func(me string) bool {
		_, err := os.Lstat(filepath.Join(fsq.AgentBase(root, me), wakeDialogFileName))
		return err == nil
	}
	if !held("claude") || held("codex") {
		t.Fatalf("the child's dialog marked claude=%v codex=%v, want only the child's mailbox (claude)", held("claude"), held("codex"))
	}
}

func TestCodexPromptAddsUnreadContextToAJoinedChat(t *testing.T) {
	const thread, unbound = "019a1166-dd8e-77c0-bc3b-a4b7e24e91f1", "019a1166-dd8e-77c0-bc3b-a4b7e24e91f2"
	joinCodexThread(t, thread)
	if _, err := captureStdout(t, func() error {
		return runSend([]string{"--root", filepath.Join(defaultCoopRoot, defaultSessionName), "--me", "claude", "--to", "codex", "--body", "hi"})
	}); err != nil {
		t.Fatal(err)
	}
	prompt := func(sessionID, text string) string {
		t.Helper()
		// The receiver adopts the thread's identity into its own process.
		defer func() {
			for _, key := range append([]string{"CODEX_THREAD_ID"}, identityEnvKeys...) {
				_ = os.Unsetenv(key)
			}
		}()
		var out bytes.Buffer
		input := fmt.Sprintf(`{"session_id":%q,"hook_event_name":"UserPromptSubmit","prompt":%q}`, sessionID, text)
		if err := runCoopPromptCodex(strings.NewReader(input), &out); err != nil {
			t.Fatalf("prompt hook of %s: %v, want exit 0", sessionID, err)
		}
		return out.String()
	}
	got := prompt(thread, "hello")
	if !strings.Contains(got, `"hookEventName":"UserPromptSubmit"`) || !strings.Contains(got, "You have 1 unread AMQ message(s). Run amq drain --for-turn.") {
		t.Fatalf("a person's prompt in the joined chat got %q, want the unread context", got)
	}
	if got := prompt(thread, harness.Doorbell); got != "" {
		t.Fatalf("the doorbell got %q, want nothing", got)
	}
	if got := prompt(unbound, "hello"); got != "" {
		t.Fatalf("a chat with no binding got %q, want nothing", got)
	}

	// Review of PR 1585: the receiver spoke for a thread other than its
	// input's, and for input it could not decode.
	run := func(input string) string {
		t.Helper()
		var out bytes.Buffer
		if err := runCoopPromptCodex(strings.NewReader(input), &out); err != nil {
			t.Fatalf("prompt hook: %v, want exit 0", err)
		}
		return out.String()
	}
	if got := run(fmt.Sprintf(`{"session_id":%q,"prompt":5}`, thread)); got != "" {
		t.Fatalf("input with a prompt that is not text got %q, want nothing", got)
	}
	for _, key := range append([]string{"CODEX_THREAD_ID"}, identityEnvKeys...) {
		_ = os.Unsetenv(key)
	}
	t.Setenv("CODEX_THREAD_ID", thread)
	if got := run(fmt.Sprintf(`{"session_id":%q,"prompt":"hello"}`, unbound)); got != "" {
		t.Fatalf("an environment that names another thread than the input got %q, want nothing", got)
	}
	for _, key := range append([]string{"CODEX_THREAD_ID"}, identityEnvKeys...) {
		_ = os.Unsetenv(key)
	}
	// The process is another seat, and the input's thread has its own record.
	root := absPath(filepath.Join(defaultCoopRoot, defaultSessionName))
	if _, err := captureStdout(t, func() error {
		return runSend([]string{"--root", root, "--me", "codex", "--to", "claude", "--body", "hi"})
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_ROOT", root)
	t.Setenv("AM_ME", "claude")
	if got := run(fmt.Sprintf(`{"session_id":%q,"prompt":"hello"}`, thread)); got != "" {
		t.Fatalf("a thread recorded for codex in a process that is claude got %q, want nothing", got)
	}
	// A Codex started from a Codex shell tool inherits its parent's thread
	// id; the seat of its own process stands.
	t.Setenv("CODEX_THREAD_ID", thread)
	if got := run(fmt.Sprintf(`{"session_id":%q,"prompt":"hello"}`, unbound)); !strings.Contains(got, "You have 1 unread AMQ message(s)") {
		t.Fatalf("a thread with no record in a process that is claude got %q, want the seat's unread context", got)
	}

	// The queue was made again at the same path: the thread's record pinned
	// the earlier one, so the thread does not speak for the new one. The
	// earlier tree is moved away, not removed: a root's identity is its
	// file-system identity, and a removed directory can give its inode to
	// the next one (CI run of PR 1587 on Linux).
	_ = os.Unsetenv("CODEX_THREAD_ID")
	if err := os.Rename(defaultCoopRoot, defaultCoopRoot+".earlier"); err != nil {
		t.Fatal(err)
	}
	if _, err := captureStdout(t, func() error { return runCoopInit([]string{"--agents", "claude,codex", "--no-gitignore"}) }); err != nil {
		t.Fatal(err)
	}
	if _, err := captureStdout(t, func() error {
		return runSend([]string{"--root", root, "--me", "claude", "--to", "codex", "--body", "hi"})
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_ME", "codex")
	if got := run(fmt.Sprintf(`{"session_id":%q,"prompt":"hello"}`, thread)); got != "" {
		t.Fatalf("a thread recorded for an earlier queue at this path got %q, want nothing", got)
	}
}

// Review of team close: a sleeping Codex waiter held the submission lock
// even when there was no delivery in flight.
func TestIdleCodexWaiterSharesLockUntilEnqueue(t *testing.T) {
	root := coopWaitRootForTest(t, "")
	sendToClaudeForTest(t, root, "hi")
	const me = "claude"
	shared := func() bool {
		f, _, err := fsq.OpenRegularNoFollow(filepath.Join(fsq.AgentBase(root, me), coopWaitLockFile))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		ok, err := lock.TryLockShared(f)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	w := codexWaiter(t.Context(), "019a1166-dd8e-77c0-bc3b-a4b7e24e91f1", t.TempDir(), func() bool { return true })
	var idle, queued bool
	w.gone = func() bool {
		if coopWaitRuns(root, me) {
			idle = shared()
		}
		return false
	}
	w.ring = func(check func() error) (bool, error) {
		queued = !shared()
		return false, check()
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := waitCoopMail(ctx, root, me, w); err != nil || !idle || !queued {
		t.Fatalf("idle waiter shared = %t, enqueue exclusive = %t, err = %v", idle, queued, err)
	}
}

func TestCodexWaitQueuesTheDoorbellToItsThread(t *testing.T) {
	const thread, unbound = "019a1166-dd8e-77c0-bc3b-a4b7e24e91f1", "019a1166-dd8e-77c0-bc3b-a4b7e24e91f2"
	joinCodexThread(t, thread)
	// The desktop app names its own codex in the hook environment.
	app := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(app, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envCodexAppCLI, app)
	recorder := &codexQueueRecorder{}
	codexWaitRunner = recorder
	t.Cleanup(func() { codexWaitRunner = nil })

	// A hook has no CODEX_THREAD_ID; the thread is the input's session_id.
	wait := func(sessionID string) (string, time.Duration) {
		t.Helper()
		defer func() {
			for _, key := range append([]string{"CODEX_THREAD_ID"}, identityEnvKeys...) {
				_ = os.Unsetenv(key)
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		input := fmt.Sprintf(`{"session_id":%q,"hook_event_name":"Stop","last_assistant_message":"session_id: %s"}`, sessionID, thread)
		start := time.Now()
		out, err := captureStdout(t, func() error { return runCoopWaitCodex(ctx, strings.NewReader(input)) })
		if err != nil {
			t.Fatalf("waiter of %s: %v, want exit 0", sessionID, err)
		}
		return out, time.Since(start)
	}

	if out, took := wait(unbound); out != "" || took > time.Second || len(recorder.queued) != 0 {
		t.Fatalf("a thread with no binding waited %s, printed %q, queued %v; want an exit at once and no ring", took, out, recorder.queued)
	}
	if _, err := captureStdout(t, func() error {
		return runSend([]string{"--root", filepath.Join(defaultCoopRoot, defaultSessionName), "--me", "claude", "--to", "codex", "--body", "hi"})
	}); err != nil {
		t.Fatal(err)
	}
	if out, took := wait(thread); out != "" || took >= 4*time.Second {
		t.Fatalf("the joined thread's waiter printed %q after %s, want a quiet ring before its limit", out, took)
	}
	want := []string{"queue", "--thread", thread, "--message", harness.Doorbell}
	if len(recorder.queued) != 1 || !slices.Equal(recorder.queued[0], want) {
		t.Fatalf("queued %v, want one call %v", recorder.queued, want)
	}
}

func TestTerminalWaitHookRequiresOptIn(t *testing.T) {
	clearJoinTestEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	const session = "7c29e148-77eb-47c0-8984-10c13b4700b1"
	t.Setenv(envClaudeSession, session)
	pid := os.Getppid()
	path := claudeSessionRecord(t, pid, session)
	raw, err := json.Marshal(claudeNativeRegistry{PID: pid, SessionID: session, Version: "2.1.330", Entrypoint: "cli"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	root := secureTempDirForTest(t)
	if err := fsq.EnsureAgentDirs(root, "claude"); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envRoot, root)
	t.Setenv(envMe, "claude")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := runCoopWait(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(fsq.AgentBase(root, "claude"), coopWaitOwnerFile)); !os.IsNotExist(err) {
		t.Fatalf("waiter owner with hook doorbell off: %v", err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentBase(root, "claude"), wakeSettingsFileName), []byte(`{"schema":1,"settings":{"hook_doorbell":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if !coopWaitRunsInBackground(readSeatDoorbell(root, "claude").optIn) {
		t.Fatal("the same terminal should admit a waiter when the setting is enabled")
	}
	// Review finding H2: with the setting on, no live wake and no wait hook
	// installed, nothing rings, so the preamble must not tell the agent a
	// hook wakes it.
	var preamble bytes.Buffer
	if err := writeCoopSessionStart(&preamble, strings.NewReader("{}"), time.Now()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(preamble.String(), "No wake: run amq drain --for-turn between tasks.") {
		t.Fatalf("preamble with no wake and no wait hook = %q, want No wake", preamble.String())
	}
}
