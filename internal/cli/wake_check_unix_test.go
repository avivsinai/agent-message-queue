//go:build darwin || linux

package cli

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"golang.org/x/sys/unix"
)

type wakeCheckWire struct {
	SeatLocation *wakeSeatLocation `json:"seat_location"`

	Schema                   int    `json:"schema"`
	Agent                    string `json:"agent"`
	Root                     string `json:"root"`
	CanStartHere             bool   `json:"can_start_here"`
	StartMode                string `json:"start_mode"`
	StartReason              string `json:"start_reason"`
	LiveWake                 bool   `json:"live_wake"`
	StartedAt                string `json:"started_at"`
	BaselineAt               string `json:"baseline_at"`
	WakeStatus               string `json:"wake_status"`
	WakePID                  int    `json:"wake_pid"`
	WakeMode                 string `json:"wake_mode"`
	OwnerBound               bool   `json:"owner_bound"`
	RunningImagePath         string `json:"running_image_path"`
	RunningVersion           string `json:"running_version"`
	CurrentImagePath         string `json:"current_image_path"`
	CurrentVersion           string `json:"current_version"`
	ImageStatus              string `json:"image_status"`
	CanRepairInjectVia       bool   `json:"can_repair_inject_via"`
	RepairReason             string `json:"repair_reason"`
	RestartCapability        string `json:"restart_capability"`
	OperatorTerminalRequired bool   `json:"operator_terminal_required"`
	NextAction               string `json:"next_action"`
}

// Issue #3232: the owning-terminal remedy omitted how an external Claude
// Code chat joins. Review found that even the queue owner's default session
// must be explicit when the chat runs in a project with another default.
// A base mailbox cannot be joined at all.
func TestWakeCheckOffersClaudeJoinOnlyForExternalHandles(t *testing.T) {
	setupProjectFixture(t, "claude")
	args := []string{"-y", "--agents", "claude", "--external", "mayor", "--default-session", "work", "--launcher-preference", "commands"}
	setupOutput, err := captureEnvStdout(t, func() error { return runSetup(args) })
	if err != nil {
		t.Fatal(err)
	}
	doctorOutput, err := captureEnvStdout(t, func() error { return runDoctor([]string{"--json"}) })
	if err != nil {
		t.Fatal(err)
	}
	// Issue #3232: setup and doctor named neither step.
	for command, output := range map[string]string{"setup": setupOutput, "doctor": doctorOutput} {
		for _, hint := range []string{"amq coop install-hooks", "amq coop join --me mayor --session", "named session"} {
			if !strings.Contains(output, hint) {
				t.Fatalf("%s: missing %q: %s", command, hint, output)
			}
		}
		if strings.Contains(output, "amq coop join --me claude") {
			t.Fatalf("%s: guidance for an ordinary seat: %s", command, output)
		}
	}
	stubWakeCheckRuntime(t, false, "0.49.14")
	for _, tc := range []struct{ handle, session string }{
		{"claude", "work"}, {"mayor", "work"}, {"claude", ""}, {"mayor", ""},
	} {
		handle := tc.handle
		check := []string{"check", "--me", handle, "--json"}
		if tc.session != "" {
			check = append(check, "--session", tc.session)
		}
		out, err := captureEnvStdout(t, func() error {
			return runWake(check)
		})
		if err != nil {
			t.Fatal(err)
		}
		var got wakeCheckWire
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatal(err)
		}
		if got.RestartCapability != "operator_only" || !got.OperatorTerminalRequired || !strings.HasPrefix(got.NextAction, "from the owning terminal, run ") {
			t.Fatalf("%s: lost the operator remedy: %s", handle, out)
		}
		hints := []string{"Claude Code", "amq coop install-hooks", "new session", "amq coop join --me mayor --session work"}
		if tc.session == "" {
			if strings.Contains(got.NextAction, "amq coop join") {
				t.Fatalf("cannot join a base mailbox: %s", got.NextAction)
			}
			hints = []string{"Claude Code", "the operator", "named session", "amq wake check --me mayor --session <name>"}
		}
		for _, hint := range hints {
			if strings.Contains(got.NextAction, hint) != (handle == "mayor") {
				t.Fatalf("%s: unexpected guidance for %q: %s", handle, hint, got.NextAction)
			}
		}
	}
}

func TestWakeCheckReportsAgentSafeDirectStartFromTTYWithoutMutation(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
		t.Fatal(err)
	}
	stubWakeCheckRuntime(t, true, "0.49.14")
	before := snapshotWakeCheckTree(t, root)

	output, err := captureEnvStdout(t, func() error {
		return runWake([]string{"check", "--root", root, "--me", "codex", "--json", "--locate-seat"})
	})
	if err != nil {
		t.Fatalf("wake check: %v", err)
	}
	var got wakeCheckWire
	if err := json.Unmarshal([]byte(output), &got); err != nil {
		t.Fatalf("decode wake check JSON: %v\n%s", err, output)
	}
	if loc := got.SeatLocation; loc == nil || loc.Status != "unknown" || loc.Reason != "no managed launch binding" || loc.Agent != "codex" || loc.DeliveryHoldReported {
		t.Fatalf("unmanaged seat location = %+v", loc)
	}
	if got.Schema != 1 || got.Agent != "codex" || got.Root != canonicalWakeRoot(root) {
		t.Fatalf("identity = %#v", got)
	}
	if !got.CanStartHere || got.StartMode != wakeInjectModeRaw || got.LiveWake {
		t.Fatalf("direct start capability = %#v", got)
	}
	// Review finding H4: with no live wake, doorbell read "none", the token
	// of a live notify-only or attended wake.
	if strings.Contains(output, `"doorbell"`) {
		t.Fatalf("wake check with no live wake reports a doorbell: %s", output)
	}
	if got.RestartCapability != "agent_safe" || got.OperatorTerminalRequired {
		t.Fatalf("restart capability = %#v", got)
	}
	wantAction := "amq wake --root " + shellQuoteArg(canonicalWakeRoot(root)) + " --me codex"
	if got.NextAction != wantAction {
		t.Fatalf("next_action = %q, want %q", got.NextAction, wantAction)
	}
	assertWakeCheckTreeUnchanged(t, root, before)
}

func TestWakeCheckReportsLiveStaleRawImageAndRequiresOwningTerminal(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
		t.Fatal(err)
	}
	const (
		pid            = 4242
		runningPath    = "/opt/homebrew/Cellar/amq/0.49.12/bin/amq"
		runningVersion = "0.49.12"
	)
	writeWakeLockForTest(t, root, "codex", wakeLock{
		PID:          pid,
		TTY:          "/dev/ttys005",
		Root:         canonicalWakeRoot(root),
		Agent:        "codex",
		Started:      "2026-07-31T01:00:00Z",
		ProcessStart: "12345",
		BootID:       "11111111-1111-1111-1111-111111111111",
		Executable:   "amq",
		WakeMode:     wakeInjectModeRaw,
		Generation:   "live-raw-generation",
		ImagePath:    runningPath,
		ImageVersion: runningVersion,
	})
	stubInspectWakeProcess(t, func(gotPID int) wakeProcessInfo {
		return wakeProcessInfo{
			PID:        gotPID,
			Running:    true,
			StartToken: "12345",
			BootID:     "11111111-1111-1111-1111-111111111111",
			Executable: "amq",
			Args:       []string{"amq", "wake", "--root", root, "--me", "codex"},
		}
	})
	preparedAt := time.Date(2026, 7, 31, 1, 0, 2, 0, time.UTC)
	if err := os.WriteFile(wakePreparedPath(root, "codex"),
		[]byte(`{"schema":1,"generation":"live-raw-generation"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(wakePreparedPath(root, "codex"), preparedAt, preparedAt); err != nil {
		t.Fatal(err)
	}
	stubWakeCheckRuntime(t, false, "0.49.14")
	stubWakeBinaryStaleness(t, func(wakeLockInspection) (wakeBinaryStaleness, error) {
		return wakeBinaryStaleness{
			Stale:    true,
			Method:   wakeBinaryComparisonStartedMTime,
			Evidence: stableWakeBinaryEvidenceForTest(),
		}, nil
	})
	before := snapshotWakeCheckTree(t, root)

	output, err := captureEnvStdout(t, func() error {
		return runWake([]string{"check", "--root", root, "--me", "codex", "--json"})
	})
	if err != nil {
		t.Fatalf("wake check: %v", err)
	}
	var got wakeCheckWire
	if err := json.Unmarshal([]byte(output), &got); err != nil {
		t.Fatalf("decode wake check JSON: %v\n%s", err, output)
	}
	if got.CanStartHere || !got.LiveWake || got.WakeStatus != "unverified" ||
		got.WakePID != pid || got.WakeMode != wakeInjectModeRaw || got.OwnerBound {
		t.Fatalf("live wake = %#v", got)
	}
	// The Stop hook blocks only for mail created at or before the prepared
	// marker, which the wake writes after its --baseline-existing snapshot;
	// the lock start precedes that snapshot (PR #1152).
	if got.StartedAt != "2026-07-31T01:00:00Z" || got.BaselineAt != preparedAt.Format(time.RFC3339Nano) {
		t.Fatalf("started_at = %q baseline_at = %q, want the lock start and the prepared marker time",
			got.StartedAt, got.BaselineAt)
	}
	if got.RunningImagePath != runningPath || got.RunningVersion != runningVersion ||
		got.CurrentVersion != "0.49.14" || got.ImageStatus != "outdated" {
		t.Fatalf("image evidence = %#v", got)
	}
	if got.RestartCapability != "operator_only" || !got.OperatorTerminalRequired {
		t.Fatalf("restart capability = %#v", got)
	}
	for _, want := range []string{"leave the live wake running", "owning terminal"} {
		if !strings.Contains(got.NextAction, want) {
			t.Fatalf("next_action missing %q: %q", want, got.NextAction)
		}
	}
	assertWakeCheckTreeUnchanged(t, root, before)
}

// Observed case: right after a new wake took its lock, the observations of
// one check differed while the lock inspection said valid, and the check
// still reported wake_status "valid" and live_wake true beside its retry
// action. Here the process evidence of the valid lock changes between reads.
func TestWakeCheckUnstableInspectionOfValidLockIsUnverifiedAndNotLive(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
		t.Fatal(err)
	}
	writeWakeLockForTest(t, root, "codex", wakeLock{
		PID:          4242,
		TTY:          "/dev/ttys005",
		ProcessStart: "12345",
		BootID:       "same-boot",
		Executable:   "amq",
		WakeMode:     wakeInjectModeRaw,
		Generation:   "new-generation",
	})
	reads := 0
	stubInspectWakeProcess(t, func(pid int) wakeProcessInfo {
		reads++
		return wakeProcessInfo{
			PID: pid, Running: true, StartToken: "12345", BootID: "same-boot",
			Executable:     "amq",
			ExecutablePath: fmt.Sprintf("/opt/amq/%d/amq", reads),
			Args:           []string{"amq", "wake", "--root", root, "--me", "codex"},
		}
	})
	stubWakeCheckRuntime(t, false, "0.49.14")

	for _, schema := range []string{"1", "2"} {
		output, err := captureEnvStdout(t, func() error {
			return runWake([]string{"check", "--root", root, "--me", "codex", "--json", "--json-schema=" + schema})
		})
		if err != nil {
			t.Fatalf("wake check schema %s: %v", schema, err)
		}
		var status string
		var live bool
		if schema == "1" {
			var got wakeCheckWire
			if err := json.Unmarshal([]byte(output), &got); err != nil {
				t.Fatalf("decode schema 1: %v\n%s", err, output)
			}
			status, live = got.WakeStatus, got.LiveWake
			if got.NextAction != "wake state changed during inspection; retry amq wake check" ||
				got.RestartCapability != wakeRestartUnavailable {
				t.Fatalf("schema 1 action = %q restart = %q", got.NextAction, got.RestartCapability)
			}
		} else {
			var got struct {
				Wake struct {
					Status string `json:"status"`
					Live   bool   `json:"live"`
				} `json:"wake"`
				Action struct {
					Kind       string `json:"kind"`
					ReasonCode string `json:"reason_code"`
				} `json:"action"`
			}
			if err := json.Unmarshal([]byte(output), &got); err != nil {
				t.Fatalf("decode schema 2: %v\n%s", err, output)
			}
			status, live = got.Wake.Status, got.Wake.Live
			if got.Action.Kind != wakeActionRetryCheck || got.Action.ReasonCode != wakeReasonObservationChanged {
				t.Fatalf("schema 2 action = %#v", got.Action)
			}
		}
		if status != string(wakeLockUnverified) || live {
			t.Fatalf("schema %s wake_status = %q live = %t, want unverified and not live\n%s", schema, status, live, output)
		}
	}
}

func TestWakeCheckReportsEligibleInjectViaRepairAsAgentSafe(t *testing.T) {
	root := secureTempDirForTest(t)
	if err := fsq.EnsureAgentDirs(root, "codex"); err != nil {
		t.Fatal(err)
	}
	injector := writeExecutableForTest(t, "injector")
	target := mustNewWakeTargetForTest(t, root, "codex", injector, []string{"exec"})
	targetDigest, err := wakeTargetDigest(target)
	if err != nil {
		t.Fatal(err)
	}
	writeWakeLockForTest(t, root, "codex", wakeLock{
		PID:          4242,
		Root:         canonicalWakeRoot(root),
		Agent:        "codex",
		Started:      "2026-07-31T01:00:00Z",
		ProcessStart: "12345",
		BootID:       wakeRepairTestBootID,
		Executable:   "amq",
		WakeMode:     wakeTargetInjectVia,
		TargetDigest: targetDigest,
		Generation:   "stale-inject-via-generation",
	})
	if err := writeWakeTarget(root, "codex", target); err != nil {
		t.Fatal(err)
	}
	writeWakeRepairFloorForTest(t, root, "codex", target, nil)
	stubInspectWakeProcess(t, func(gotPID int) wakeProcessInfo {
		return wakeProcessInfo{PID: gotPID}
	})
	stubWakeCheckRuntime(t, false, "0.49.14")
	before := snapshotWakeCheckTree(t, root)

	output, err := captureEnvStdout(t, func() error {
		return runWake([]string{"check", "--root", root, "--me", "codex", "--json"})
	})
	if err != nil {
		t.Fatalf("wake check: %v", err)
	}
	var got wakeCheckWire
	if err := json.Unmarshal([]byte(output), &got); err != nil {
		t.Fatalf("decode wake check JSON: %v\n%s", err, output)
	}
	if !got.CanRepairInjectVia || got.RestartCapability != wakeRestartAgentSafe {
		t.Fatalf("repair capability = %#v", got)
	}
	wantAction := wakeRepairCommand(canonicalWakeRoot(root), "codex")
	if got.NextAction != wantAction {
		t.Fatalf("next_action = %q, want %q", got.NextAction, wantAction)
	}
	assertWakeCheckTreeUnchanged(t, root, before)
}

func stubWakeCheckRuntime(t *testing.T, tty bool, version string) {
	t.Helper()
	oldAvailable := wakeTIOCSTIAvailable
	oldTTY := wakeInputIsTTY
	oldRead := readTIOCSTILegacySysctl
	oldVersion := cliVersion
	oldResolve := resolveWakeExecutablePath
	currentPath := filepath.Join(t.TempDir(), "amq")
	if err := os.WriteFile(currentPath, []byte("current"), 0o700); err != nil {
		t.Fatal(err)
	}
	wakeTIOCSTIAvailable = func() bool { return true }
	wakeInputIsTTY = func() bool { return tty }
	readTIOCSTILegacySysctl = func() ([]byte, error) { return nil, os.ErrNotExist }
	cliVersion = version
	resolveWakeExecutablePath = func() (string, string, error) {
		return currentPath, currentPath, nil
	}
	t.Cleanup(func() {
		wakeTIOCSTIAvailable = oldAvailable
		wakeInputIsTTY = oldTTY
		readTIOCSTILegacySysctl = oldRead
		cliVersion = oldVersion
		resolveWakeExecutablePath = oldResolve
	})
}

type wakeCheckTreeEntry struct {
	RelativePath       string
	Type               os.FileMode
	Mode               os.FileMode
	Identity           wakeFileIdentity
	UID                uint32
	GID                uint32
	OwnerKnown         bool
	Size               int64
	ModTimeUnixNano    int64
	SymlinkTarget      string
	ContentDigest      [sha256.Size]byte
	ContentDigestKnown bool
}

var wakeCheckSnapshotAfterRootOpen = func() error { return nil }

func snapshotWakeCheckTree(t *testing.T, root string) map[string]wakeCheckTreeEntry {
	t.Helper()
	var pathBefore unix.Stat_t
	if err := unix.Lstat(root, &pathBefore); err != nil {
		t.Fatal(err)
	}
	if uint32(pathBefore.Mode)&unix.S_IFMT != unix.S_IFDIR {
		t.Fatalf("wake check snapshot root %s is not a directory", root)
	}
	rootFD, err := unix.Open(
		root,
		unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW,
		0,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(rootFD) }()

	var openedBefore, pathAfter unix.Stat_t
	if err := unix.Fstat(rootFD, &openedBefore); err != nil {
		t.Fatal(err)
	}
	if err := unix.Lstat(root, &pathAfter); err != nil {
		t.Fatal(err)
	}
	if !sameWakeCheckTreeStat(&pathBefore, &openedBefore) ||
		!sameWakeCheckTreeStat(&openedBefore, &pathAfter) {
		t.Fatalf("wake check snapshot root %s changed while it was opened", root)
	}
	if err := wakeCheckSnapshotAfterRootOpen(); err != nil {
		t.Fatal(err)
	}

	// From this point forward the retained descriptor, rather than the canonical
	// pathname, is the tree capability. A test hook may deliberately rename the
	// directory after the secure open; capture the post-hook metadata so the
	// final stability check permits that rename but rejects later mutation.
	var retainedBefore unix.Stat_t
	if err := unix.Fstat(rootFD, &retainedBefore); err != nil {
		t.Fatal(err)
	}
	if !sameWakeCheckTreeObject(&openedBefore, &retainedBefore) {
		t.Fatalf("wake check snapshot root %s changed identity after it was opened", root)
	}

	snapshot := map[string]wakeCheckTreeEntry{}
	snapshot["."] = fingerprintWakeCheckTreeStat(".", &retainedBefore)
	err = snapshotWakeCheckDirAt(rootFD, ".", snapshot)
	if err != nil {
		t.Fatal(err)
	}
	var retainedAfter unix.Stat_t
	if err := unix.Fstat(rootFD, &retainedAfter); err != nil {
		t.Fatal(err)
	}
	if !sameWakeCheckTreeStat(&retainedBefore, &retainedAfter) {
		t.Fatalf("wake check snapshot root %s changed during traversal", root)
	}
	return snapshot
}

func snapshotWakeCheckDirAt(
	dirfd int,
	rel string,
	snapshot map[string]wakeCheckTreeEntry,
) error {
	scanFD, err := unix.Dup(dirfd)
	if err != nil {
		return fmt.Errorf("duplicate retained directory %s: %w", rel, err)
	}
	unix.CloseOnExec(scanFD)
	scan := os.NewFile(uintptr(scanFD), "wake-check-snapshot:"+rel)
	if scan == nil {
		_ = unix.Close(scanFD)
		return fmt.Errorf("wrap retained directory %s", rel)
	}
	entries, readErr := scan.ReadDir(-1)
	closeErr := scan.Close()
	if readErr != nil {
		return fmt.Errorf("enumerate retained directory %s: %w", rel, readErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close retained directory scan %s: %w", rel, closeErr)
	}

	for _, directoryEntry := range entries {
		name := directoryEntry.Name()
		if name == "" || name == "." || name == ".." || strings.Contains(name, "/") {
			return fmt.Errorf("invalid entry name %q under %s", name, rel)
		}
		childRel := name
		if rel != "." {
			childRel = rel + "/" + name
		}
		if err := snapshotWakeCheckChildAt(dirfd, name, childRel, snapshot); err != nil {
			return err
		}
	}
	return nil
}

func snapshotWakeCheckChildAt(
	dirfd int,
	name, rel string,
	snapshot map[string]wakeCheckTreeEntry,
) error {
	var before unix.Stat_t
	if err := unix.Fstatat(dirfd, name, &before, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return fmt.Errorf("stat %s without following symlinks: %w", rel, err)
	}
	entry := fingerprintWakeCheckTreeStat(rel, &before)

	switch uint32(before.Mode) & unix.S_IFMT {
	case unix.S_IFREG:
		digest, err := digestWakeCheckRegularFileAt(dirfd, name, rel, &before)
		if err != nil {
			return err
		}
		entry.ContentDigest = digest
		entry.ContentDigestKnown = true
	case unix.S_IFDIR:
		childFD, err := unix.Openat(
			dirfd,
			name,
			unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW,
			0,
		)
		if err != nil {
			return fmt.Errorf("open retained directory %s: %w", rel, err)
		}
		var opened unix.Stat_t
		if err := unix.Fstat(childFD, &opened); err != nil {
			_ = unix.Close(childFD)
			return fmt.Errorf("stat retained directory %s: %w", rel, err)
		}
		if !sameWakeCheckTreeStat(&before, &opened) {
			_ = unix.Close(childFD)
			return fmt.Errorf("directory %s changed before traversal", rel)
		}
		snapshot[rel] = entry
		walkErr := snapshotWakeCheckDirAt(childFD, rel, snapshot)
		var openedAfter unix.Stat_t
		statErr := unix.Fstat(childFD, &openedAfter)
		closeErr := unix.Close(childFD)
		if walkErr != nil {
			return walkErr
		}
		if statErr != nil {
			return fmt.Errorf("re-stat retained directory %s: %w", rel, statErr)
		}
		if closeErr != nil {
			return fmt.Errorf("close retained directory %s: %w", rel, closeErr)
		}
		var namedAfter unix.Stat_t
		if err := unix.Fstatat(dirfd, name, &namedAfter, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return fmt.Errorf("re-stat directory %s without following symlinks: %w", rel, err)
		}
		if !sameWakeCheckTreeStat(&opened, &openedAfter) ||
			!sameWakeCheckTreeStat(&openedAfter, &namedAfter) {
			return fmt.Errorf("directory %s changed during traversal", rel)
		}
		return nil
	case unix.S_IFLNK:
		target, err := readWakeCheckSymlinkAt(dirfd, name, rel)
		if err != nil {
			return err
		}
		entry.SymlinkTarget = target
	}

	var after unix.Stat_t
	if err := unix.Fstatat(dirfd, name, &after, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return fmt.Errorf("re-stat %s without following symlinks: %w", rel, err)
	}
	if !sameWakeCheckTreeStat(&before, &after) {
		return fmt.Errorf("entry %s changed during snapshot", rel)
	}
	snapshot[rel] = entry
	return nil
}

func fingerprintWakeCheckTreeStat(rel string, stat *unix.Stat_t) wakeCheckTreeEntry {
	mode := wakeCheckSnapshotFileMode(uint32(stat.Mode))
	mtimeSec, mtimeNsec, ctimeSec, ctimeNsec := wakeCheckSnapshotStatTimes(stat)
	return wakeCheckTreeEntry{
		RelativePath: rel,
		Type:         mode.Type(),
		Mode:         mode,
		Identity: wakeFileIdentity{
			Device:    uint64(stat.Dev),
			Inode:     uint64(stat.Ino),
			CTimeSec:  ctimeSec,
			CTimeNsec: ctimeNsec,
		},
		UID:             stat.Uid,
		GID:             stat.Gid,
		OwnerKnown:      true,
		Size:            stat.Size,
		ModTimeUnixNano: mtimeSec*int64(1e9) + mtimeNsec,
	}
}

func wakeCheckSnapshotFileMode(raw uint32) os.FileMode {
	mode := os.FileMode(raw & 0o777)
	if raw&unix.S_ISUID != 0 {
		mode |= os.ModeSetuid
	}
	if raw&unix.S_ISGID != 0 {
		mode |= os.ModeSetgid
	}
	if raw&unix.S_ISVTX != 0 {
		mode |= os.ModeSticky
	}
	switch raw & unix.S_IFMT {
	case unix.S_IFDIR:
		mode |= os.ModeDir
	case unix.S_IFLNK:
		mode |= os.ModeSymlink
	case unix.S_IFIFO:
		mode |= os.ModeNamedPipe
	case unix.S_IFSOCK:
		mode |= os.ModeSocket
	case unix.S_IFBLK:
		mode |= os.ModeDevice
	case unix.S_IFCHR:
		mode |= os.ModeDevice | os.ModeCharDevice
	}
	return mode
}

func digestWakeCheckRegularFileAt(
	dirfd int,
	name, rel string,
	before *unix.Stat_t,
) ([sha256.Size]byte, error) {
	var zero [sha256.Size]byte
	fd, err := unix.Openat(
		dirfd,
		name,
		unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK,
		0,
	)
	if err != nil {
		return zero, fmt.Errorf("open regular file %s without following symlinks: %w", rel, err)
	}
	file := os.NewFile(uintptr(fd), "wake-check-snapshot:"+rel)
	if file == nil {
		_ = unix.Close(fd)
		return zero, fmt.Errorf("wrap regular file %s", rel)
	}
	var opened unix.Stat_t
	if err := unix.Fstat(fd, &opened); err != nil {
		_ = file.Close()
		return zero, fmt.Errorf("stat opened regular file %s: %w", rel, err)
	}
	if uint32(opened.Mode)&unix.S_IFMT != unix.S_IFREG ||
		!sameWakeCheckTreeStat(before, &opened) {
		_ = file.Close()
		return zero, fmt.Errorf("regular file %s changed before content read", rel)
	}
	hasher := sha256.New()
	if _, err := io.Copy(hasher, file); err != nil {
		_ = file.Close()
		return zero, fmt.Errorf("digest regular file %s: %w", rel, err)
	}
	var openedAfter unix.Stat_t
	if err := unix.Fstat(fd, &openedAfter); err != nil {
		_ = file.Close()
		return zero, fmt.Errorf("re-stat opened regular file %s: %w", rel, err)
	}
	if err := file.Close(); err != nil {
		return zero, fmt.Errorf("close regular file %s: %w", rel, err)
	}
	var namedAfter unix.Stat_t
	if err := unix.Fstatat(dirfd, name, &namedAfter, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return zero, fmt.Errorf("re-stat regular file %s without following symlinks: %w", rel, err)
	}
	if !sameWakeCheckTreeStat(&opened, &openedAfter) ||
		!sameWakeCheckTreeStat(&openedAfter, &namedAfter) {
		return zero, fmt.Errorf("regular file %s changed during content read", rel)
	}
	var digest [sha256.Size]byte
	copy(digest[:], hasher.Sum(nil))
	return digest, nil
}

func readWakeCheckSymlinkAt(dirfd int, name, rel string) (string, error) {
	for size := 256; size <= 1<<20; size *= 2 {
		buffer := make([]byte, size)
		n, err := unix.Readlinkat(dirfd, name, buffer)
		if err != nil {
			return "", fmt.Errorf("read symlink %s: %w", rel, err)
		}
		if n < len(buffer) {
			return string(buffer[:n]), nil
		}
	}
	return "", fmt.Errorf("symlink %s target exceeds snapshot limit", rel)
}

func sameWakeCheckTreeObject(first, second *unix.Stat_t) bool {
	return first != nil && second != nil &&
		uint64(first.Dev) == uint64(second.Dev) &&
		uint64(first.Ino) == uint64(second.Ino)
}

func wakeCheckSnapshotStatTimes(stat *unix.Stat_t) (
	mtimeSec, mtimeNsec, ctimeSec, ctimeNsec int64,
) {
	return int64(stat.Mtim.Sec), int64(stat.Mtim.Nsec),
		int64(stat.Ctim.Sec), int64(stat.Ctim.Nsec)
}

func sameWakeCheckTreeStat(first, second *unix.Stat_t) bool {
	if !sameWakeCheckTreeObject(first, second) ||
		uint32(first.Mode) != uint32(second.Mode) ||
		first.Uid != second.Uid ||
		first.Gid != second.Gid ||
		first.Size != second.Size {
		return false
	}
	firstMTimeSec, firstMTimeNsec, firstCTimeSec, firstCTimeNsec := wakeCheckSnapshotStatTimes(first)
	secondMTimeSec, secondMTimeNsec, secondCTimeSec, secondCTimeNsec := wakeCheckSnapshotStatTimes(second)
	return firstMTimeSec == secondMTimeSec &&
		firstMTimeNsec == secondMTimeNsec &&
		firstCTimeSec == secondCTimeSec &&
		firstCTimeNsec == secondCTimeNsec
}

func assertWakeCheckTreeUnchanged(
	t *testing.T,
	root string,
	before map[string]wakeCheckTreeEntry,
) {
	t.Helper()
	after := snapshotWakeCheckTree(t, root)
	if len(after) != len(before) {
		t.Fatalf("wake check changed file count: before=%d after=%d", len(before), len(after))
	}
	for path, want := range before {
		got, ok := after[path]
		if !ok || got != want {
			t.Fatalf("wake check changed %s: before=%#v after=%#v present=%t", path, want, got, ok)
		}
	}
}
