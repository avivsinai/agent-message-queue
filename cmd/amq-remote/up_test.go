package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/keepalive/registry"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
)

// fakeProc is a process that exits with a configured code after a delay.
type fakeProc struct {
	code    int
	delay   time.Duration
	started chan struct{}
	// onWait, when set, runs at Wait() time INSTEAD of sleeping. Tests use
	// it to advance an injected clock (611.13.2 review P2-2) so uptime
	// scenarios are instant.
	onWait func()
}

func (p *fakeProc) Wait() (int, error) {
	if p.onWait != nil {
		p.onWait()
	} else {
		time.Sleep(p.delay)
	}
	return p.code, nil
}
func (p *fakeProc) Signal(os.Signal) error { return nil }

// fakeSpawner returns a sequence of processes from a queue.
type fakeSpawner struct {
	mu     sync.Mutex
	args   []string
	procs  []fakeProc
	spawns int
}

func (s *fakeSpawner) Spawn(ctx context.Context, args []string) (process, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.args = append([]string(nil), args...)
	idx := s.spawns
	s.spawns++
	if idx >= len(s.procs) {
		// Should not happen in the test; return a clean exit.
		return &fakeProc{code: 0, delay: 0}, nil
	}
	p := s.procs[idx]
	if p.started != nil {
		close(p.started)
	}
	return &p, nil
}

// TestUpRespawnsOnceAfterNonZeroExit (611.13 PR2) pins that up respawns serve
// after a non-zero exit, then stops on a clean exit 0. Uses an injected
// spawner (no real process). The backoff is bypassed via a short base.
func TestUpRespawnsOnceAfterNonZeroExit(t *testing.T) {
	// Injected spawner: first serve exits 1 (crash), second exits 0 (clean).
	sp := &fakeSpawner{
		procs: []fakeProc{
			{code: 1, delay: 5 * time.Millisecond},
			{code: 0, delay: 5 * time.Millisecond},
		},
	}

	// Build the up command manually (bypass flag parsing for the spawner).
	// We test the supervision loop directly, not the flag wiring.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	upCfg := upConfig{
		maxRestarts: 5,
		backoffBase: time.Millisecond, // short for the test
		backoffMax:  10 * time.Millisecond,
		serveArgs:   []string{"serve"},
	}
	code, err := runUpLoop(ctx, upCfg, sp, io.Discard)
	if err != nil {
		t.Fatalf("runUpLoop: %v", err)
	}
	if code != 0 {
		t.Fatalf("up exited %d, want 0", code)
	}
	if sp.spawns != 2 {
		t.Fatalf("spawns=%d, want 2 (one crash + one clean)", sp.spawns)
	}
}

// blockingProc blocks in Wait until released, then exits with its code.
type blockingProc struct {
	release chan struct{}
	code    int
}

func (p *blockingProc) Wait() (int, error) {
	<-p.release
	return p.code, nil
}
func (p *blockingProc) Signal(os.Signal) error { return nil }

// upEntryFakeSpawner adapts the spawner hook to run the REAL up() entry point
// without a real serve child: it records the forwarded args and blocks in
// Wait until the test releases it. Release is idempotent (safe from both the
// test body and cleanup).
type upEntryFakeSpawner struct {
	mu         sync.Mutex
	args       []string
	proc       *blockingProc
	releaseOne sync.Once
	spawned    chan struct{}
	released   chan struct{}
}

func newUpEntryFakeSpawner(exitCode int) *upEntryFakeSpawner {
	return &upEntryFakeSpawner{
		spawned:  make(chan struct{}),
		released: make(chan struct{}),
		proc:     &blockingProc{release: make(chan struct{}), code: exitCode},
	}
}

func (s *upEntryFakeSpawner) Spawn(ctx context.Context, args []string) (process, error) {
	s.mu.Lock()
	s.args = append([]string(nil), args...)
	s.mu.Unlock()
	close(s.spawned)
	return s.proc, nil
}

func (s *upEntryFakeSpawner) forwardedArgs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.args
}

// releaseProc unblocks the serve child exactly once; calling it again (test
// body after cleanup, or double cleanup) is a no-op.
func (s *upEntryFakeSpawner) releaseProc() {
	s.releaseOne.Do(func() { close(s.proc.release) })
}

// TestUpFreshRootStableIdentityRealEntryPath reproduces the observed defect
// (codex #815 r3 P1): up derived and persisted the registry identity from a
// NOT-YET-EXISTING root, which canonicalizes lexically (/tmp/...); once the
// supervised serve created the root, the same path resolved through its
// symlink (/private/tmp/... on macOS) and the persisted entry ID no longer
// matched its identity — a second identical up exited 1 "registry file is
// corrupt / entry id does not match identity" instead of the ownership
// refusal. The fix prepares + canonicalizes the root BEFORE deriving the
// lifetime key or persisting the entry. The regression drives the REAL up()
// with an injected spawner (no real child process). The second up also pins
// codex P1 (the lifetime flock, not the per-write registry lock, refuses a
// second up on the root) and the registry directory starts absent, which
// pins codex P2 (a fresh registry directory was mislabeled "another owner").
//
// The relative row is from the review of PR #2959: a refused project move
// prints the queue below the project folder, and up refused that path.
func TestUpFreshRootStableIdentityRealEntryPath(t *testing.T) {
	t.Run("absolute", func(t *testing.T) {
		base := t.TempDir()
		testUpFreshRoot(t, base, filepath.Join(base, "link", ".amq", "remote", "root"))
	})
	t.Run("relative", func(t *testing.T) {
		base := t.TempDir()
		t.Chdir(base)
		testUpFreshRoot(t, base, filepath.Join("link", ".amq", "remote", "root"))
	})
}

// testUpFreshRoot runs up with the option --root typed, which names the
// machine root of the home base/link, the one root that up makes itself.
func testUpFreshRoot(t *testing.T, base, typed string) {
	// A symlinked fresh path makes the lexical/canonical divergence
	// deterministic on every platform (on macOS any /tmp path diverges the
	// same way via /private/tmp): the fresh root is reached through a
	// symlink, so before up creates it the only possible spelling is the
	// lexical one, and after creation CanonicalRoot resolves the link.
	if err := os.Mkdir(filepath.Join(base, "real"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "real"), filepath.Join(base, "link")); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "link")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	// Deliberately NOT created: up must prepare the root itself.
	root := filepath.Join(home, ".amq", "remote", "root")
	regPath := filepath.Join(base, "fresh-registry", "registry.json")

	sp := newUpEntryFakeSpawner(0)
	spawnFake := func(string) spawner { return sp }

	firstDone := make(chan error, 1)
	go func() {
		code, err := up([]string{
			"--root", typed,
			"--registry", regPath,
			"--fake",
		}, io.Discard, io.Discard, spawnFake)
		if code != 0 {
			firstDone <- fmt.Errorf("first up: code %d err %v", code, err)
			return
		}
		firstDone <- err
	}()

	// Idempotent release-and-join BEFORE any assertion (codex r4): an
	// assertion failure between spawn and the clean-stop section used to
	// leave the first up blocked in Wait, holding its lifetime lock and
	// registry entry while temp-root cleanup ran. The cleanup releases the
	// child and joins the goroutine (bounded); joinOnce makes the join a
	// no-op when the test body already consumed the result.
	var joinOnce sync.Once
	var joinMu sync.Mutex
	var joinSet bool
	var joinRes error
	join := func(fail string) error {
		joinOnce.Do(func() {
			select {
			case err := <-firstDone:
				joinMu.Lock()
				joinSet, joinRes = true, err
				joinMu.Unlock()
			case <-time.After(5 * time.Second):
				t.Error(fail)
			}
		})
		joinMu.Lock()
		defer joinMu.Unlock()
		if joinSet {
			return joinRes
		}
		return fmt.Errorf("up goroutine result unknown (join not completed)")
	}
	t.Cleanup(func() {
		sp.releaseProc()
		_ = join("first up goroutine did not exit within 5s of release")
	})

	// Wait for the spawn OR an early up failure — an unconditional <-sp.spawned
	// never observed an early error and hung the test until package timeout
	// (codex r4).
	select {
	case <-sp.spawned:
	case err := <-firstDone:
		// Record the consumed result in the SAME idempotent join state
		// before failing, so cleanup's join sees it instead of reporting a
		// false 5s join timeout for an up that already returned (codex r5).
		joinOnce.Do(func() {
			joinMu.Lock()
			joinSet, joinRes = true, err
			joinMu.Unlock()
		})
		t.Fatalf("first up exited before spawning: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for first up to spawn serve")
	}
	if _, err := os.Stat(root); err != nil {
		t.Fatalf("up did not prepare fresh root: %v", err)
	}
	stored, err := registry.New(regPath).LoadSnapshot()
	if err != nil {
		t.Fatalf("load registry after first up spawn: %v", err)
	}
	if len(stored.Entries) != 1 {
		t.Fatalf("entries=%d, want exactly the first up's companion", len(stored.Entries))
	}
	entry := stored.Entries[0]
	canonical, err := registry.CanonicalRoot(root)
	if err != nil {
		t.Fatalf("canonicalize root now that it exists: %v", err)
	}
	if entry.Root != canonical {
		t.Fatalf("persisted root %q != canonical %q — identity derived from the lexical fresh path", entry.Root, canonical)
	}
	if entry.ID != registry.EntryID(canonical, "remote", "remote", canonical) {
		t.Fatalf("persisted entry id %q does not match canonical identity — second up would see corrupt registry", entry.ID)
	}

	if args := sp.forwardedArgs(); len(args) < 3 || args[1] != "--root" || args[2] != canonical {
		t.Fatalf("serve args %q, want the root %q", args, canonical)
	}

	// The persisted identity stays valid while the first up lives: a second
	// identical up must refuse with the ownership code, never a corrupt-
	// registry error.
	secondCode, secondErr := up([]string{
		"--root", typed,
		"--registry", regPath,
		"--fake",
	}, io.Discard, io.Discard, spawnFake)
	if secondCode != protocol.ExitActionRequired {
		t.Fatalf("second up: code %d err %v, want %d (endpoint_already_running)", secondCode, secondErr, protocol.ExitActionRequired)
	}
	if protocol.RefusalCode(secondErr) != protocol.CodeEndpointAlreadyRunning {
		t.Fatalf("second up err = %v, want endpoint_already_running refusal", secondErr)
	}

	// Clean stop of the first up must remove its registration — and a
	// cleanup failure must not be silent. Bounded join: the child returns
	// once released, so a hang here is a defect, not patience (codex r4).
	sp.releaseProc()
	if err := join("timed out waiting for first up to exit after release"); err != nil {
		t.Fatalf("first up did not exit cleanly: %v", err)
	}
	after, err := registry.New(regPath).LoadSnapshot()
	if err != nil {
		t.Fatalf("load registry after clean stop: %v", err)
	}
	for _, e := range after.Entries {
		if e.ID == entry.ID {
			t.Fatalf("registration %s survived clean stop of its owner", e.ID)
		}
	}
}

// TestUpForwardedServeArgsThroughRealEntryPoint pins the forwarded serve
// arguments as observed at the spawner boundary of the REAL up() entry point:
// the supervision loop must receive serve + root + me + the user's flags with
// parsed values preserved, including an explicit false (a bare --fake once
// flipped an opt-out into an opt-in). One FlagSet registers up's and serve's
// flags (a redefinition once panicked every real up); a flag neither defines
// is a usage error.
func TestUpForwardedServeArgsThroughRealEntryPoint(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "args-root")
	regPath := filepath.Join(base, "args-registry", "registry.json")
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatalf("ensure root: %v", err)
	}

	if code, err := up([]string{"--root", root, "--registry", regPath, "--no-such-flag"}, io.Discard, io.Discard, newExecSpawner); code != protocol.ExitUsage {
		t.Fatalf("up --no-such-flag: code %d err %v, want %d (usage)", code, err, protocol.ExitUsage)
	}

	sp := newUpEntryFakeSpawner(0)
	done := make(chan error, 1)
	go func() {
		code, err := up([]string{
			"--root", root,
			"--registry", regPath,
			"--fake=false",
			"--poll", "2s",
		}, io.Discard, io.Discard, func(string) spawner { return sp })
		if code != 0 {
			done <- fmt.Errorf("up: code %d err %v", code, err)
			return
		}
		done <- err
	}()

	// Idempotent release-and-join cleanup before assertions (codex r4),
	// same contract as the fresh-root test above; joinOnce makes the join a
	// no-op when the body already consumed the result.
	var joinOnce sync.Once
	var joinMu sync.Mutex
	var joinSet bool
	var joinRes error
	join := func(fail string) error {
		joinOnce.Do(func() {
			select {
			case err := <-done:
				joinMu.Lock()
				joinSet, joinRes = true, err
				joinMu.Unlock()
			case <-time.After(5 * time.Second):
				t.Error(fail)
			}
		})
		joinMu.Lock()
		defer joinMu.Unlock()
		if joinSet {
			return joinRes
		}
		return fmt.Errorf("up goroutine result unknown (join not completed)")
	}
	t.Cleanup(func() {
		sp.releaseProc()
		_ = join("up goroutine did not exit within 5s of release")
	})

	// Spawn OR early failure, never an unconditional wait (codex r4).
	select {
	case <-sp.spawned:
	case err := <-done:
		// Record the consumed result in the SAME idempotent join state
		// before failing, so cleanup's join sees it instead of reporting a
		// false 5s join timeout for an up that already returned (codex r5).
		joinOnce.Do(func() {
			joinMu.Lock()
			joinSet, joinRes = true, err
			joinMu.Unlock()
		})
		t.Fatalf("up exited before spawning: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for up to spawn serve")
	}
	sp.releaseProc()
	if err := join("timed out waiting for up to exit after release"); err != nil {
		t.Fatalf("up did not exit cleanly: %v", err)
	}

	canonical, err := registry.CanonicalRoot(root)
	if err != nil {
		t.Fatalf("canonicalize root: %v", err)
	}
	got := sp.forwardedArgs()
	want := []string{"serve", "--root", canonical, "--me", "remote", "--fake=false", "--poll=2s"}
	if !slices.Equal(got, want) {
		t.Fatalf("serve args = %v, want %v (canonical root, verbatim values)", got, want)
	}
}

// TestPrepareSecureDirTightensExistingDirectory pins review-b5 N6 (611.13.3):
// the chmod ran only on the creation branch, so a pre-existing 0755
// ~/.amq-keepalive stayed loose and the later registry refusal pointed at
// the registry instead of the directory the caller must fix.
func TestPrepareSecureDirTightensExistingDirectory(t *testing.T) {
	dir := t.TempDir()
	loose := filepath.Join(dir, "keepalive")
	if err := os.MkdirAll(loose, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := prepareSecureDir(loose); err != nil {
		t.Fatalf("prepareSecureDir(existing): %v", err)
	}
	info, err := os.Lstat(loose)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		t.Fatalf("existing dir mode = %v, want 0700 (N6)", perm)
	}
	// The creation branch still tightens too.
	created := filepath.Join(dir, "created")
	if err := prepareSecureDir(created); err != nil {
		t.Fatalf("prepareSecureDir(creation): %v", err)
	}
	info, err = os.Lstat(created)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		t.Fatalf("created dir mode = %v, want 0700", perm)
	}
	// A file where the directory belongs is refused, never chmod'ed.
	filePath := filepath.Join(dir, "notadir")
	if err := os.WriteFile(filePath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := prepareSecureDir(filePath); err == nil {
		t.Fatal("prepareSecureDir(file) succeeded, want a not-a-directory refusal")
	}
}

// TestLifetimeOwnerPidReadsSelfRegisteredPid pins review-828-r1 P1: the
// lifetime flock holder self-registers its pid in the lock file body
// (kernel discovery is impossible — flock and fcntl are separate lock
// namespaces), and lifetimeOwnerPid reads it back. With no recorded pid
// the answer is 0 (unknown), never a guess, never an error. Mutation
// (delete the Fprintf self-registration in acquireLifetimeLock) makes
// this RED: the held case then reports 0.
func TestLifetimeOwnerPidReadsSelfRegisteredPid(t *testing.T) {
	root := t.TempDir()
	regPath := filepath.Join(root, "registry.json")
	entryID := registry.EntryID(root, "amq-remote", "remote", root)
	if pid := lifetimeOwnerPid(regPath, entryID); pid != 0 {
		t.Fatalf("lifetimeOwnerPid without lock file = %d, want 0 (unknown)", pid)
	}
	first, err := acquireLifetimeLock(regPath, entryID)
	if err != nil {
		t.Fatal(err)
	}
	if pid := lifetimeOwnerPid(regPath, entryID); pid != os.Getpid() {
		_ = first.Close()
		t.Fatalf("lifetimeOwnerPid with live holder = %d, want self-registered pid %d", pid, os.Getpid())
	}
	// Release before the reused-file scenario: flock is per open-file-
	// description, so a second acquire while first is held would refuse.
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	// A garbage body stays unknown, never an error or a guess.
	lockPath := lockFilePath(regPath, entryID)
	if err := os.WriteFile(lockPath, []byte("not-a-pid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if pid := lifetimeOwnerPid(regPath, entryID); pid != 0 {
		t.Fatalf("lifetimeOwnerPid with garbage body = %d, want 0 (unknown)", pid)
	}
	// Reused-file case (codex review of 8efabf4): a REUSED lock file whose
	// body holds a longer pid from a previous run must not leave a suffix —
	// a fresh holder re-acquires and its shorter pid must read back exactly,
	// not "123\n56\n" → unknown.
	if err := os.WriteFile(lockPath, []byte("123456\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := acquireLifetimeLock(regPath, entryID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close() }()
	body, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(body), strconv.Itoa(os.Getpid())+"\n"; got != want {
		t.Fatalf("lock body after re-acquire = %q, want exactly %q (no stale suffix)", got, want)
	}
}

// TestUpTargetOwnedByAnotherRegistryEntryExitsActionRequired pins review-b5
// N2 (611.13.3): a target owned by ANOTHER registry entry is the same
// one-up-per-root condition the lifetime flock enforces, so the refusal
// must carry the same positive shape — exit 6 / endpoint_already_running —
// not an untyped exit-1 error surface that scripts reading exit 6 miss.
func TestUpTargetOwnedByAnotherRegistryEntryExitsActionRequired(t *testing.T) {
	base, err0 := secureTestDir(t)
	if err0 != nil {
		t.Fatal(err0)
	}
	root := mkQueue(t, filepath.Join(base, "real-root"))
	canonical, err := registry.CanonicalRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	regPath := filepath.Join(base, "registry.json")

	// Pre-register the target owned by a DIFFERENT entry id whose lifetime
	// lock IS held (a live other supervisor), so up's phantom reclaim
	// correctly leaves the row alone and Upsert hits ErrTargetOwned.
	otherID := registry.EntryID(canonical, "other-agent", "remote", canonical)
	if _, err := registry.New(regPath).Upsert(registry.Entry{
		ID:      otherID,
		Root:    canonical,
		Agent:   "other-agent",
		Adapter: "remote",
		Target:  canonical,
		State:   registry.StateActive,
	}); err != nil {
		t.Fatalf("seed conflicting owner row: %v", err)
	}
	otherLock, err := acquireLifetimeLock(regPath, otherID)
	if err != nil {
		t.Fatalf("hold other row lifetime lock: %v", err)
	}
	defer func() { _ = otherLock.Close() }()

	sp := newUpEntryFakeSpawner(0)
	code, upErr := up([]string{
		"--root", root,
		"--registry", regPath,
		"--fake",
	}, io.Discard, io.Discard, func(string) spawner { return sp })
	if code != protocol.ExitActionRequired {
		t.Fatalf("target-owned up: code %d err %v, want %d (N2: same refusal shape as the lifetime path)", code, upErr, protocol.ExitActionRequired)
	}
	if protocol.RefusalCode(upErr) != protocol.CodeEndpointAlreadyRunning {
		t.Fatalf("target-owned up err = %v, want endpoint_already_running refusal", upErr)
	}
	if len(sp.forwardedArgs()) != 0 && sp.wasSpawned() {
		t.Fatalf("spawned with args %v — a refused up must not spawn serve", sp.forwardedArgs())
	}
}

// wasSpawned reports whether the fake spawner ever spawned (non-blocking).
func (s *upEntryFakeSpawner) wasSpawned() bool {
	select {
	case <-s.spawned:
		return true
	default:
		return false
	}
}

// secureTestDir returns a mode-0700 temp directory the registry accepts.
func secureTestDir(t *testing.T) (string, error) {
	t.Helper()
	dir, err := os.MkdirTemp("", "amqup-secure-")
	if err != nil {
		return "", err
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

// Only a refused configuration or another endpoint stops up; a refusal that
// may pass exits 1, so up respawns serve.
func TestServeExitCodeKeepsTransientRefusalsRespawnable(t *testing.T) {
	for code, want := range map[protocol.Code]int{
		protocol.CodeEndpointAlreadyRunning: protocol.ExitActionRequired,
		protocol.CodeStorageFull:            protocol.ExitError,
		protocol.CodeStoreClosed:            protocol.ExitError,
		protocol.CodeDraining:               protocol.ExitError,
	} {
		if got := serveExitCode(protocol.Refuse(code, "x")); got != want {
			t.Errorf("%s: exit %d, want %d", code, got, want)
		}
	}
}
